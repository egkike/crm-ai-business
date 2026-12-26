// Command crm-ai-business is the composition root of the CRM-AI-Business
// backend. Phase 1 (core-mcp) grows the MCP server here; the internal panel
// (Phase 4) joins later on its own loopback listener.
//
// Binding invariant (AGENTS.md): every listener is loopback-only. The port is
// configurable; the address is not.
package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	// The zone database is embedded in the binary on purpose: the business timezone
	// (RF10) is loaded with time.LoadLocation, and time.LoadLocation reads the HOST's
	// zoneinfo when the runtime has no embedded copy. A scratch/distroless container
	// has none, so every booking would fail there with "unknown time zone" — the
	// product must not depend on the host's tzdata.
	_ "time/tzdata"

	"github.com/egkike/crm-ai-business/internal/application/usecase"
	crmauth "github.com/egkike/crm-ai-business/internal/auth"
	"github.com/egkike/crm-ai-business/internal/db"
	"github.com/egkike/crm-ai-business/internal/domain"
	"github.com/egkike/crm-ai-business/internal/mcp"
	"github.com/egkike/crm-ai-business/internal/repository"
	"github.com/egkike/crm-ai-business/internal/scheduler"
	"github.com/egkike/crm-ai-business/internal/web"
	"github.com/egkike/crm-ai-business/internal/webassets"
)

const (
	defaultPort = 3001
	mcpPortEnv  = "MCP_PORT"

	// The panel is its own listener (F4 T2, C8 item 7): same loopback invariant, its own
	// port, default 3002 — the mirror of MCP_PORT above.
	panelPortEnv     = "PANEL_PORT"
	defaultPanelPort = 3002

	// registrationLimitEnv bounds anonymous registrations per identifier
	// (the T5 usecase owns the window semantics; this is only wiring).
	registrationLimitEnv     = "MCP_REGISTRATION_RATE_LIMIT"
	defaultRegistrationLimit = 10

	// tickEnv is the interval of the in-process alert scheduler (RF11: "scheduler
	// in-process (tick configurable)"). It is a Go duration; unset means
	// scheduler.DefaultTick, and a value the clock cannot read refuses to start
	// (AGENTS.md: fail-closed configuration).
	tickEnv = "MCP_SCHEDULER_TICK"

	shutdownTimeout = 5 * time.Second
)

func main() {
	// The first (and, for now, only) subcommand is the bootstrap of RF10's business
	// timezone. Everything else keeps the server behavior unchanged: no arguments
	// means "run the backend", exactly as before this subcommand existed.
	if len(os.Args) > 1 && os.Args[1] == "setup" {
		if err := runSetup(os.Args[2:], os.Stdin, os.Stdout); err != nil {
			log.Fatalf("crm-ai-business: %v", err)
		}
		return
	}
	if err := run(); err != nil {
		log.Fatalf("crm-ai-business: %v", err)
	}
}

func run() error {
	port, err := resolvePort(os.Getenv(mcpPortEnv))
	if err != nil {
		return err
	}

	panelPort, err := resolvePanelPort(os.Getenv(panelPortEnv))
	if err != nil {
		return err
	}

	// The scheduler's cadence is validated with the rest of the configuration, before
	// anything listens: an interval the clock cannot read refuses to start instead of
	// running a loop the deployment did not ask for.
	tick, err := resolveTickInterval(os.Getenv(tickEnv))
	if err != nil {
		return err
	}

	// Composition root: DB + adapters + usecases + transport. No business
	// rules live here — each piece refuses its own invalid configuration
	// (fail-closed) and run() propagates.
	app, err := buildMCPHandler(tick)
	if err != nil {
		return err
	}

	srv := newServer(port, app.handler)
	panelSrv := newPanelServer(panelPort, app.panel)

	// Two listeners, one budget: a buffered slot per server, so neither goroutine can block
	// forever after the select below has already taken the other one's error.
	errCh := make(chan error, 2)
	go func() { errCh <- srv.ListenAndServe() }()
	go func() { errCh <- panelSrv.ListenAndServe() }()

	// The alert scheduler lives exactly as long as the listener: one goroutine
	// beside errCh, its context cancelled by the same SIGINT/SIGTERM that stops the
	// server (and by the deferred cancel when the listener fails first). RF11 keeps
	// its state in SQLite, so stopping it loses no alert: the backlog is whatever the
	// next process sweeps.
	schedulerCtx, stopScheduler := context.WithCancel(context.Background())
	alertLoop, err := scheduler.RunAlertSweeper(schedulerCtx, tick, app.sweeper)
	if err != nil {
		stopScheduler() // the context must not outlive its only consumer
		return fmt.Errorf("iniciar el scheduler: %w", err)
	}
	defer func() {
		// Cancel first, then wait: the loop stops at its next select (or when the pass
		// in flight returns), and the wait is what makes the last error a fact of a
		// finished loop instead of a snapshot of a running one.
		stopScheduler()
		if alertLoop == nil {
			return
		}
		alertLoop.Wait()
		if err := alertLoop.LastError(); err != nil {
			log.Printf("crm-ai-business: último error del barrido de alertas: %v", err)
		}
	}()

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGINT, syscall.SIGTERM)

	select {
	case sig := <-stop:
		log.Printf("crm-ai-business: señal %s, cerrando", sig)
		// Cancel the tick loop before draining the listener: a sweep that starts
		// during the shutdown window would race the database close below it.
		stopScheduler()
		ctx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
		defer cancel()
		if err := shutdownServers(ctx, srv, panelSrv); err != nil {
			return err
		}
		// DeadlineExceeded means some connections outlived the window; the
		// listeners are closed either way — exit clean, not as a failure.
		return nil
	case err := <-errCh:
		// One listener failed: stop the other and the tick loop before reporting, so a
		// single failed bind never leaves half a process accepting requests.
		stopScheduler()
		ctx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
		defer cancel()
		_ = shutdownServers(ctx, srv, panelSrv)
		// ErrServerClosed only means Shutdown won the race — never a failure.
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	}
}

// shutdownServers stops every listener within ONE deadline: the MCP surface and the panel
// share the process lifetime, and draining one while the other keeps accepting would leave
// half a process running.
func shutdownServers(ctx context.Context, servers ...*http.Server) error {
	for _, srv := range servers {
		if err := srv.Shutdown(ctx); err != nil && !errors.Is(err, context.DeadlineExceeded) {
			return err
		}
	}
	return nil
}

// app is the composed process: the MCP handler plus the tick-driven job RF11 runs
// beside it, and the panel's own handler. They are returned together because they share one
// lifetime — the process's — and the composition is the only place that knows how to build
// any of them.
type app struct {
	// handler is the /mcp surface.
	handler http.Handler

	// panel is the internal panel's surface, served on its own loopback listener
	// (PANEL_PORT).
	panel http.Handler

	// sweeper is what the scheduler ticks (RF11): the composite of the tick's rules
	// — the overdue sweep and, since F5, the inactivity reminder. Never nil when the
	// composition succeeded; the loop only knows the scheduler.Sweeper port.
	sweeper scheduler.Sweeper
}

// buildMCPHandler composes the application: SQLite (canonical DDL + migrations), the
// identity chain (CallerLookup adapter + resolver), the anonymous registration seam
// (clients repo + rate limiter), the F2 workflow engine and its administration, the
// RF11 alert queue and its scheduler job, the MCP transport, and the internal panel's
// handler. Every constructor failure refuses to start the server.
//
// The name is F1's and is kept on purpose (the wiring tests reach for it, and a rename
// would touch them without changing a behaviour): what it composes today is the whole
// process, MCP surface and panel together.
//
// It returns the composed process (the MCP handler, the panel handler AND the tick-driven
// job) because run() hosts all three; a single handler alone would leave the caller
// guessing which one it got.
func buildMCPHandler(tick time.Duration) (app, error) {
	dbPath, err := db.ResolvePath(os.Getenv(db.EnvPath))
	if err != nil {
		return app{}, err
	}
	handle, err := db.Open(context.Background(), dbPath)
	if err != nil {
		return app{}, err
	}
	// The handle stays open only when the composition fully succeeds; every
	// intermediate failure closes it (review-f90b8b8884381ad5 R3-dbhandle-leak).
	committed := false
	defer func() {
		if !committed {
			_ = handle.Close()
		}
	}()

	// RF10 (T4a): the business timezone. The adapter is the same bookings repo the
	// booking tools use; here it only answers the stored zone, because the startup
	// decision this slice makes is "do not refuse to start". Tickets, catalog and
	// alerts have nothing to do with the business zone, and taking them down over a
	// value nobody configured yet would turn a pending configuration into an outage:
	// the log line is the operator's hint and the booking tools (T4b) are the surface
	// that rejects with a Spanish semantic error.
	bookings, err := repository.NewBookingsRepo(handle)
	if err != nil {
		return app{}, err
	}
	logBusinessTimezone(bookings)

	lookup, err := repository.NewCallerLookup(handle)
	if err != nil {
		return app{}, err
	}
	resolver, err := crmauth.NewCallerResolver(lookup)
	if err != nil {
		return app{}, err
	}

	clients, err := repository.NewClientsRepo(handle)
	if err != nil {
		return app{}, err
	}
	limit, err := resolveRegistrationLimit(os.Getenv(registrationLimitEnv))
	if err != nil {
		return app{}, err
	}
	// clients implements both ClientStore and AccountIdentifierChecker; the
	// duplicate notifier is the F2 seam (default no-op inside the usecase).
	registerClient, err := usecase.NewRegisterClient(clients, clients, usecase.NewMemoryRegistrationLimiter(limit), nil)
	if err != nil {
		return app{}, err
	}
	// RF10 (T7): the same anonymous seam, also able to store the client's OWN place.
	// clients implements ClientAddressStore, so the address lands on the row the
	// registration resolved and the appointment pre-fill reads it later. The seam is
	// unchanged in what it decides — no role, no identifier argument — and the address
	// is the caller's self-description.
	//
	// The atomic admission (usecase.ClientPlaceRegistrar) is discovered by type
	// assertion, so this assertion is where the composition states that the adapter in
	// use really can write the client and its place as one unit. Without it a store that
	// lacks the capability would silently fall back to two statements.
	var _ usecase.ClientPlaceRegistrar = (*repository.ClientsRepo)(nil)
	registerClientWithAddress, err := usecase.NewRegisterClientWithAddress(registerClient, clients)
	if err != nil {
		return app{}, err
	}

	// Catalog (T7): repo + usecases; the handler refuses partial catalog
	// wiring, so all three must be present or none.
	catalogRepo, err := repository.NewCatalogRepo(handle)
	if err != nil {
		return app{}, err
	}
	searchCatalog, err := usecase.NewSearchCatalog(catalogRepo)
	if err != nil {
		return app{}, err
	}
	createCatalogItem, err := usecase.NewCreateCatalogItem(catalogRepo)
	if err != nil {
		return app{}, err
	}
	updateCatalogItem, err := usecase.NewUpdateCatalogItem(catalogRepo)
	if err != nil {
		return app{}, err
	}

	// Tickets (T8): repo + five usecases; the handler refuses partial ticket
	// wiring, so all five must be present or none.
	ticketsRepo, err := repository.NewTicketsRepo(handle)
	if err != nil {
		return app{}, err
	}

	// The workflow engine (F2 T3): the configured pipeline of the ticket's type
	// plus the round-robin queue of its area. Both are fail-closed adapters, and
	// the use cases refuse to be built without them — the engine has no fixed
	// vocabulary to fall back to.
	workflows, err := repository.NewWorkflowConfigRepo(handle)
	if err != nil {
		return app{}, err
	}
	rotation, err := repository.NewRoundRobinRepo(handle)
	if err != nil {
		return app{}, err
	}

	// The RF11 alert queue (F2 T6). One adapter serves two very different writers —
	// the engine (event-driven alerts, enqueued inside the operation that caused them)
	// and the scheduler (the overdue sweep) — because they write the same table with
	// the same invariants, and two adapters would be two dialects of one insert.
	alertsRepo, err := repository.NewAlertsRepo(handle)
	if err != nil {
		return app{}, err
	}

	createTicket, err := usecase.NewCreateTicket(ticketsRepo, clients, workflows, usecase.WithAlertWriter(alertsRepo))
	if err != nil {
		return app{}, err
	}
	listMyTickets, err := usecase.NewListMyTickets(ticketsRepo)
	if err != nil {
		return app{}, err
	}
	listTickets, err := usecase.NewListTickets(ticketsRepo)
	if err != nil {
		return app{}, err
	}
	addTicketNote, err := usecase.NewAddTicketNote(ticketsRepo, workflows)
	if err != nil {
		return app{}, err
	}
	// The producer of RF23's 'link enviado' event (odd/tasks/loyalty-alerts.md, T5b). Its
	// sale type is the INTERNAL id of the seeded 'venta' type: the name is editable from the
	// panel, and a rename must not silently stop the event the lead follow-up rule reads.
	saleLink, err := usecase.NewRecordSaleLink(ticketsRepo, workflows, db.TicketTypeVentaID)
	if err != nil {
		return app{}, err
	}
	transitionTicket, err := usecase.NewTransitionTicket(ticketsRepo, workflows, rotation, usecase.WithAlertWriter(alertsRepo))
	if err != nil {
		return app{}, err
	}

	// The F2 administration surface (T4): the Owner configures the workflows and the
	// areas by conversation. The adapters are the same fail-closed repositories the
	// engine already reads, and each use case refuses to be built without its ports.
	areas, err := repository.NewAreasRepo(handle)
	if err != nil {
		return app{}, err
	}
	saveWorkflowConfig, err := usecase.NewSaveWorkflowConfig(workflows, ticketsRepo, areas)
	if err != nil {
		return app{}, err
	}
	getWorkflowConfig, err := usecase.NewGetWorkflowConfig(workflows, areas)
	if err != nil {
		return app{}, err
	}
	listTicketTypes, err := usecase.NewListTicketTypes(workflows, areas)
	if err != nil {
		return app{}, err
	}
	// The identity adapter answers the "does this account exist?" question of the
	// area assignment: it already owns the accounts table, and a second adapter for
	// one existence probe would be a second dialect of the same read.
	areaAdmin, err := usecase.NewAreaAdmin(areas, lookup)
	if err != nil {
		return app{}, err
	}

	// The RF11 side (F2 T6): the two tools Hermes uses and the sweep the scheduler
	// ticks. The area store is the seam the staff page is narrowed with, the same one
	// RF8 uses for tickets ("los no asignados de sus áreas").
	getPendingAlerts, err := usecase.NewGetPendingAlerts(alertsRepo, areas)
	if err != nil {
		return app{}, err
	}
	markAlertAsSent, err := usecase.NewMarkAlertAsSent(alertsRepo)
	if err != nil {
		return app{}, err
	}
	sweepAlerts, err := usecase.NewAlertSweeper(alertsRepo)
	if err != nil {
		return app{}, err
	}

	// The RF10 booking surface (F3 T4b): creation, cancellation, rescheduling and
	// availability over the same repository the startup probe already uses. The business
	// timezone is a WIRING dependency of the use case, so it is resolved here, once, from
	// the profile row.
	//
	// An unconfigured zone does NOT refuse the start (T4a): the use case is built with the
	// explicit "no zone" state and its four operations answer ONE Spanish semantic error
	// naming the setup subcommand. That is why the composition can never hand the slot
	// arithmetic a placeholder UTC — the state, not a default, is what travels.
	schedules, err := repository.NewSchedulesRepo(handle)
	if err != nil {
		return app{}, err
	}
	bookingsUseCase, err := usecase.NewBookings(usecase.BookingDeps{
		Bookings:  bookings,
		Reader:    bookings,
		Schedules: schedules,
		Profiles:  bookings,
		Staff:     bookings,
		Areas:     areas,
		Clients:   clients,
		// The address pre-fill of RF10 (T7): the same adapter that stores the place
		// answers it, so a booking and a registration cannot disagree about where a
		// client lives.
		Addresses: clients,
		Catalog:   catalogRepo,
		Zone:      resolveBookingZone(context.Background(), bookings),
	})
	if err != nil {
		return app{}, err
	}

	// The RF10 administration surface (F3 T5): the weekly hours, the exceptions in both
	// directions and the buffer of a bookable staff account. It shares the schedule adapter
	// with the booking surface (the same rows) and the bookings repo twice (the bookable-staff
	// read and the buffer write), and it is wired as its OWN dependency set because its access
	// is narrower: owner and admin only.
	scheduleAdmin, err := usecase.NewScheduleAdmin(usecase.ScheduleAdminDeps{
		Schedules: schedules,
		Staff:     bookings,
		Profiles:  bookings,
		Calendar:  schedules,
	})
	if err != nil {
		return app{}, err
	}

	handler, err := mcp.NewHandler(mcp.Dependencies{
		CallerResolver: resolver,
		RegisterClient: registerClientWithAddress,
		Catalog: &mcp.CatalogDependencies{
			Search: searchCatalog,
			Create: createCatalogItem,
			Update: updateCatalogItem,
		},
		Tickets: &mcp.TicketDependencies{
			Create:     createTicket,
			ListMine:   listMyTickets,
			ListAll:    listTickets,
			AddNote:    addTicketNote,
			Transition: transitionTicket,
			SaleLink:   saleLink,
		},
		WorkflowAdmin: &mcp.WorkflowAdminDependencies{
			Save:  saveWorkflowConfig,
			Get:   getWorkflowConfig,
			Types: listTicketTypes,
		},
		AreaAdmin: &mcp.AreaAdminDependencies{Admin: areaAdmin},
		Alerts:    &mcp.AlertDependencies{Pending: getPendingAlerts, MarkSent: markAlertAsSent},
		Bookings: &mcp.BookingDependencies{
			Availability: bookingsUseCase,
			Create:       bookingsUseCase,
			Cancel:       bookingsUseCase,
			Reschedule:   bookingsUseCase,
			Agenda:       bookingsUseCase,
		},
		ScheduleAdmin: &mcp.ScheduleAdminDependencies{
			Set:             scheduleAdmin,
			AddException:    scheduleAdmin,
			RemoveException: scheduleAdmin,
			List:            scheduleAdmin,
		},
	})
	if err != nil {
		return app{}, err
	}

	// The internal panel (F4 T2, RF13). Its own loopback listener, the session store behind
	// the cookie, the login gate over the same SQLite file, and the embedded design layer.
	//
	// The login and the lockout use cases are wired HERE although only S-C2 calls them
	// (C8 item 7): a panel composed without them could only fail on the first form
	// submission, which is exactly the failure a composition root exists to prevent.
	sessions, err := repository.NewSessionsRepo(handle)
	if err != nil {
		return app{}, err
	}
	attempts, err := repository.NewLoginAttemptsRepo(handle)
	if err != nil {
		return app{}, err
	}
	credentials, err := repository.NewCredentialsRepo(handle)
	if err != nil {
		return app{}, err
	}
	throttle, err := crmauth.NewLoginThrottle(attempts)
	if err != nil {
		return app{}, err
	}
	lockout, err := usecase.NewLockoutAdmin(attempts)
	if err != nil {
		return app{}, err
	}
	login, err := usecase.NewLogin(credentials, throttle, sessions, usecase.SystemClock{})
	if err != nil {
		return app{}, err
	}

	// The board of tickets (F4 T4, B1-B8): the four actions, the detail that owes B6's
	// confirmation flag, and the two reads the document needs. The three ticket use cases the
	// board shares with the MCP surface (list, note, transition) are already wired above and
	// serve both transports: they are the same decisions, reached from two adapters.
	//
	// The assignment reuses the ticket adapter as its account directory — the same three facts
	// the assignment precondition reads (exists, role, active) — and the take reads the area
	// membership of the same areas adapter RF8 uses. A second adapter for either question would
	// be a second dialect of one read.
	takeTicket, err := usecase.NewTakeTicket(ticketsRepo, areas)
	if err != nil {
		return app{}, err
	}
	assignTicket, err := usecase.NewAssignTicket(ticketsRepo, ticketsRepo)
	if err != nil {
		return app{}, err
	}
	getBoardTicket, err := usecase.NewGetBoardTicket(ticketsRepo, workflows)
	if err != nil {
		return app{}, err
	}
	// The internal-accounts read of the panel (F4 T6 S3a): ONE adapter answers the two reads the
	// settings need — RF16's team listing and the narrow name read the board renders instead of an
	// account UUID — because both read the same table with the same identity columns. The listing's
	// use case re-asserts its Owner/Admin rule; the name read is the narrow one every internal role's
	// board consumes, and it cannot enumerate.
	accountsRepo, err := repository.NewAccountsRepo(handle)
	if err != nil {
		return app{}, err
	}
	accountsAdmin, err := usecase.NewAccountsAdmin(accountsRepo, accountsRepo, bookings)
	if err != nil {
		return app{}, err
	}
	// El perfil del negocio (F4 T6 S5, RF16): la lectura de la fila única de business_profile y sus tres
	// escrituras POR SECCIÓN. El adaptador es propio y no un método de BookingsRepo —esa pieza es de las
	// reservas de RF10 y comparte la fila, no las reglas—, y el caso de uso re-afirma la regla de rol y
	// valida cada sección antes de escribir.
	profileRepo, err := repository.NewProfileRepo(handle)
	if err != nil {
		return app{}, err
	}
	// El recordatorio de inactividad (F5 T1, RF12): el adaptador vive junto a los otros repositories y no
	// dentro de alertas porque su LECTURA es otra pregunta —quién no ha vuelto, derivado del historial—
	// aunque escriba en la misma cola; sus dos mitades (actividad derivada y dedupe por (cliente,
	// instante)) se aplican en la sentencia que escribe, no en un round trip en medio.
	inactivityRepo, err := repository.NewInactivityRepo(handle)
	if err != nil {
		return app{}, err
	}
	// El barrido de inactividad comparte el tick con el de vencidos y lee el umbral de la fila única de
	// business_profile (`profileRepo` satisface domain.BusinessProfileStore). Un umbral NULL no es un
	// fallo: la pasada termina en cero porque el negocio no pidió recordatorios.
	inactivitySweeper, err := usecase.NewInactivitySweeper(inactivityRepo, profileRepo)
	if err != nil {
		return app{}, err
	}
	// El seguimiento de leads (F5 T5, RF23): adaptador propio —la lectura es la HISTORIA del ticket de venta
	// (tipo 'venta' por su id interno, abierto por la regla derivada de la configuración, con el evento 'link
	// enviado' y un vendedor asignado) y no la del cliente— y un barrido que lee el umbral de la MISMA fila de
	// perfil que el de inactividad. Sin umbral configurado la pasada termina en cero: no es un fallo.
	leadFollowUpRepo, err := repository.NewLeadFollowUpRepo(handle)
	if err != nil {
		return app{}, err
	}
	leadFollowUpSweeper, err := usecase.NewLeadFollowUpSweeper(leadFollowUpRepo, profileRepo)
	if err != nil {
		return app{}, err
	}
	businessProfile, err := usecase.NewBusinessProfileAdmin(profileRepo, bookings)
	if err != nil {
		return app{}, err
	}
	// La fusión de clientes duplicados (F4 T7, RF3): el caso de uso re-afirma la regla de rol (Owner/Admin) y
	// valida el pedido antes de que el adaptador abra su transacción. El adaptador es `clients`, el mismo que
	// ya resuelve un cliente por su identificador natural — una fila por su teléfono verbatim o su email
	// plegado, con el mismo predicado del resolutor—: la pantalla lee por ahí y el merge escribe por la misma
	// pieza, así que las dos mitades no pueden discrepar sobre quién es un cliente.
	mergeClients, err := usecase.NewMergeClientsAdmin(clients)
	if err != nil {
		return app{}, err
	}
	// El tablero operativo (F4 T8 S3, RF17): el modelo de lectura de S1 y el caso de uso de S2. `reportsRepo` es
	// el adaptador de sólo lectura del tablero —tres lecturas que sirven cuatro tablas, con los
	// mismos índices que declara la migración 12
	// crea—, y la zona horaria la responde `bookings`, la misma pieza que ya la lee para las reservas y el
	// log de arranque: el tablero no puede cortar la semana en una zona distinta a la del negocio.
	reportsRepo, err := repository.NewReportsRepo(handle)
	if err != nil {
		return app{}, err
	}
	operationalDashboard, err := usecase.NewDashboard(reportsRepo, bookings)
	if err != nil {
		return app{}, err
	}
	// El reporte de fidelización (F5 T2/T3, RF12): adaptador propio —reincidencia, inactivos y ranking con las
	// dos medidas de L7— y un caso de uso que re-afirma la regla de rol, corta la ventana con la MISMA regla
	// del tablero y enmascara cada identificador antes de que la vista lo vea. Tres puertos ya cableados:
	// `inactivityRepo` es domain.InactivityStore (la derivación de actividad de T1 no se duplica),
	// `profileRepo` trae el umbral de inactividad y `bookings` la zona del negocio.
	loyaltyRepo, err := repository.NewLoyaltyRepo(handle)
	if err != nil {
		return app{}, err
	}
	loyaltyReports, err := usecase.NewLoyaltyReports(loyaltyRepo, inactivityRepo, profileRepo, bookings)
	if err != nil {
		return app{}, err
	}
	// The compiled design layer, embedded in the binary. A tree without a build is a valid
	// development state (documents render without a stylesheet); an AMBIGUOUS asset set —
	// more than one CSS bundle, which is a half-published dist — refuses the start here.
	assetTree, stylesheet, err := webassets.Embedded()
	if err != nil {
		return app{}, err
	}
	panel, err := web.NewHandler(web.Dependencies{
		Sessions: sessions,
		Login:    login,
		Lockout:  lockout,
		Assets:   web.Assets{Files: assetTree, Stylesheet: stylesheet},
		// The board (F4 T4). Every one of its eight ports is required: a panel missing one
		// refuses to start here instead of failing on the first form submission.
		Board: &web.BoardDependencies{
			List:       listTickets,
			Detail:     getBoardTicket,
			Transition: transitionTicket,
			Comment:    addTicketNote,
			Take:       takeTicket,
			Assign:     assignTicket,
			// The panel's identity read: a session carries the account id, never a role, so the role
			// of a panel request is read from the rows on every request (RF13). Owned by the accounts
			// adapter, not borrowed from the assignment precondition's read (T4c).
			Accounts: accountsRepo,
			Areas:    areas,
			// The assignee column shows a person, not a UUID: the narrow read answers names for
			// the accounts the page already names, and an account no row carries stays as its id.
			AssigneeNames: accountsRepo,
		},
		// The workflow editor (F4 T5). The three use cases are the ones the MCP tools already
		// use: a second set would be a second wiring of the same reads and of the same save. The
		// save is the Owner-only use case, wired ONCE — the panel carries no role gate of its own
		// and shows the refusal this instance writes.
		Workflow: &web.WorkflowDependencies{
			Config: getWorkflowConfig,
			Types:  listTicketTypes,
			Save:   saveWorkflowConfig,
		},
		// Los settings del negocio (F4 T6). La pantalla del catálogo reusa los tres casos de uso de
		// RF4 que los tools MCP ya usan: la misma decisión, alcanzada desde dos adaptadores, con su
		// re-afirmación de rol dentro del caso de uso intacta. La pantalla de áreas (S2) reusa el
		// `areaAdmin` que los tools MCP de RF7 ya tienen: construir un segundo sería cablear dos
		// veces los mismos puertos y la misma regla de permiso.
		Settings: &web.SettingsDependencies{
			CatalogSearch:         searchCatalog,
			CatalogCreate:         createCatalogItem,
			CatalogUpdate:         updateCatalogItem,
			CatalogDurationsRead:  businessProfile,
			CatalogDurationsWrite: businessProfile,
			AreaList:              areaAdmin,
			AreaCreate:            areaAdmin,
			AreaRename:            areaAdmin,
			AreaDelete:            areaAdmin,
			// La pantalla del equipo (S3a/S3b) lee las cuentas internas y las escribe con su propio caso de
			// uso: son sus reglas, con la de rol re-afirmada adentro, y el alta hashea la contraseña con el
			// mismo helper del bootstrap del Owner.
			InternalAccounts:      accountsAdmin,
			InternalAccountCreate: accountsAdmin,
			InternalAccountUpdate: accountsAdmin,
			// La pantalla de horarios (S4) reusa el `scheduleAdmin` que los tools MCP de RF10 ya tienen: la
			// semana se valida y se escribe como un solo agregado dentro del caso de uso, y el panel no decide
			// ninguna regla de disponibilidad ni de rol.
			ScheduleRead:            scheduleAdmin,
			ScheduleSet:             scheduleAdmin,
			ScheduleExceptionAdd:    scheduleAdmin,
			ScheduleExceptionRemove: scheduleAdmin,
			// El perfil del negocio (S5) es una pantalla de lectura y TRES formularios —datos y canales,
			// dirección, fidelización—: un mismo caso de uso responde los cuatro puertos, porque una sola
			// instancia posee la validación de las tres secciones y la regla de quién escribe.
			ProfileRead:     businessProfile,
			ProfileIdentity: businessProfile,
			ProfileAddress:  businessProfile,
			ProfileLoyalty:  businessProfile,
		},
		// La pantalla de clientes (F4 T7): dos puertos y una sola pieza detrás de los dos. `clients`
		// resuelve cada lado del formulario por su identificador natural y ejecuta la fusión transaccional
		// como domain.ClientMergeStore; `mergeClients` es el caso de uso con la regla de rol adentro.
		Clients: &web.ClientsDependencies{
			Lookup: clients,
			Merge:  mergeClients,
		},
		// El tablero operativo (F4 T8 S3): un solo puerto hoy —el caso de uso que re-afirma el rol de
		// Owner/Admin, lee la zona del negocio por request y dibuja todas las semanas de la ventana—; el
		// export CSV/JSON de F5 entra en este mismo struct, no en un campo nuevo de Dependencies.
		Reports: &web.ReportsDependencies{
			Dashboard: operationalDashboard,
		},
		// El reporte de fidelización (F5 T2/T3): un solo puerto —el caso de uso que re-afirma el rol de
		// Owner/Admin, corta la ventana con la regla del tablero y enmascara los identificadores— y
		// obligatorio como el resto: la ruta se monta siempre y un panel sin él no arranca.
		Loyalty: &web.LoyaltyDependencies{
			Report: loyaltyReports,
		},
	})
	if err != nil {
		return app{}, err
	}

	// R3-003 (review-d3ae28018c6f28db): prove the scheduler CAN start before the
	// composition commits — an invalid cadence must refuse the whole start here,
	// where the deferred !committed branch still closes the handle, instead of a
	// future call site swallowing it as a log line.
	//
	// El tick único corre TODAS las reglas (F5): vencidos, inactividad y seguimiento de leads. El compuesto vive
	// en el paquete del lazo —los casos de uso nunca importan el scheduler— y garantiza que una regla rota no
	// silencie a las otras: cada una corre igual y los fallos vuelven unidos.
	sweepAll, err := scheduler.NewMultiSweeper(sweepAlerts, inactivitySweeper, leadFollowUpSweeper)
	if err != nil {
		return app{}, fmt.Errorf("armar el servidor: %w", err)
	}
	if _, err := scheduler.NewAlertSweeper(sweepAll, tick); err != nil {
		return app{}, fmt.Errorf("armar el servidor: %w", err)
	}
	committed = true
	return app{handler: handler, panel: panel, sweeper: sweepAll}, nil
}

// logBusinessTimezone emits the one startup line of RF10's business timezone
// (T4a) and NEVER refuses the start: a missing value is a warning (the booking
// tools reject until `setup --timezone` runs) and a stored value this binary cannot
// load is reported as a defect of the configuration, not as a reason to take
// tickets, catalog and alerts down with it.
func logBusinessTimezone(store domain.BusinessTimezoneStore) {
	timezone, err := resolveBusinessTimezone(context.Background(), store)
	switch {
	case err != nil:
		// A defect: the file carries something this binary cannot use, and the
		// booking tools will reject on it. It is logged, not raised.
		log.Printf("crm-ai-business: defecto en la zona horaria del negocio: %v", err)
	case timezone == "":
		// Not configured yet. The wording names the remedy, because the operator's
		// only other signal is a rejected booking.
		log.Printf("crm-ai-business: el negocio no tiene zona horaria configurada; los tools de reservas rechazarán hasta que se ejecute `crm-ai-business setup --timezone=<IANA>`")
	default:
		log.Printf("crm-ai-business: zona horaria del negocio: %s", timezone)
	}
}

// resolveBusinessTimezone reads the stored business timezone and classifies it for
// the startup log: the name when it is configured AND this binary can load it, an
// empty answer with no error when the business never configured one, and an empty
// answer with an error when the stored value is unusable (unloadable name, or an
// unreadable profile).
//
// The error is a description of the defect, not a startup verdict: the caller logs
// it and continues. Both the zone-database lookup and the business's own confusion
// are handled here so the composition root stays a switch over three log lines.
func resolveBusinessTimezone(ctx context.Context, store domain.BusinessTimezoneStore) (string, error) {
	if store == nil {
		return "", errors.New("no hay repositorio para leer la zona horaria del negocio")
	}
	timezone, err := store.LoadTimezone(ctx)
	if err != nil {
		return "", fmt.Errorf("leer la zona horaria guardada: %w", err)
	}
	if strings.TrimSpace(timezone) == "" {
		// "Not configured" is an answer, not a failure: the profile row may not even
		// exist, and RF10 keeps the booking tools as the place that rejects.
		return "", nil
	}
	if _, err := time.LoadLocation(timezone); err != nil {
		return "", fmt.Errorf("la zona horaria guardada %q no se puede cargar con este binario", timezone)
	}
	return timezone, nil
}

// resolveBookingZone turns the stored business timezone into the state the booking use
// cases carry (usecase.BusinessZone, T4b).
//
// It answers "not configured" for every state that cannot drive the arithmetic: no zone
// stored, or a stored name this binary cannot load. Both are the SAME answer on purpose —
// the booking tools have one rejection, not three — and neither is a reason to refuse the
// start, which is T4a's contract. The startup log (logBusinessTimezone) is what tells the
// operator which of the two happened.
func resolveBookingZone(ctx context.Context, store domain.BusinessTimezoneStore) usecase.BusinessZone {
	timezone, err := resolveBusinessTimezone(ctx, store)
	if err != nil || timezone == "" {
		return usecase.BusinessZone{}
	}
	location, err := time.LoadLocation(timezone)
	if err != nil {
		// resolveBusinessTimezone already loaded the name to classify it; a failure here
		// would mean the zone database changed under us, so the fail-closed answer is
		// "no zone" rather than a silent UTC.
		return usecase.BusinessZone{}
	}
	return usecase.BusinessZone{Location: location, Configured: true}
}

// resolveTickInterval parses MCP_SCHEDULER_TICK: empty means the default cadence, and
// anything time.ParseDuration cannot read refuses to start (AGENTS.md: fail-closed
// configuration). The refusal matters because the alternatives are worse: a "0s" (or
// the bare "60" a deployment writes meaning sixty seconds) would spin the sweep or
// silently never run it, and RF11's overdue alerts would simply stop appearing.
func resolveTickInterval(raw string) (time.Duration, error) {
	if raw == "" {
		return scheduler.DefaultTick, nil
	}
	interval, err := time.ParseDuration(raw)
	// The floor (rider R3-002, review-d3ae28018c6f28db) keeps a mistyped knob from
	// hammering the overdue sweep: sub-second cadences pass ParseDuration fine and
	// would drive a database scan at that rate with zero meaningful gain — the
	// sweep's work is order-seconds,is order-seconds, not  milliseconds.
	if err != nil || interval <= 0 {
		return 0, fmt.Errorf("MCP_SCHEDULER_TICK inválido: %q (se espera una duración de Go positiva, por ejemplo 60s o 2m; por defecto %s)",
			raw, scheduler.DefaultTick)
	}
	if interval < time.Second {
		return 0, fmt.Errorf("MCP_SCHEDULER_TICK muy agresivo: %q (el piso es 1s; cadencias de milisegundos martillean el barrido de overdue sin ganancia; por defecto %s)",
			raw, scheduler.DefaultTick)
	}
	return interval, nil
}

// resolveRegistrationLimit parses MCP_REGISTRATION_RATE_LIMIT: empty means
// the default; 0 disables anonymous registration entirely (fail-closed by
// design); anything non-numeric or negative refuses to start.
func resolveRegistrationLimit(raw string) (int, error) {
	if raw == "" {
		return defaultRegistrationLimit, nil
	}
	limit, err := strconv.Atoi(raw)
	if err != nil || limit < 0 {
		return 0, fmt.Errorf("MCP_REGISTRATION_RATE_LIMIT inválido: %q (se espera 0 o un entero positivo; 0 deshabilita el registro)", raw)
	}
	return limit, nil
}

// newServer builds the loopback HTTP server. The address is a constant
// invariant (AGENTS.md: loopback-only); only the port varies.
//
// The time bounds are set on purpose, and the one that is NOT set matters as much:
//
//   - ReadHeaderTimeout (5 s) bounds the slow-header trick, the cheapest one to exploit.
//   - ReadTimeout (30 s) bounds the whole request, body included. Tool arguments are business
//     payloads (a ticket, a workflow config), so a 10 s panel window would be tight here — but
//     leaving it unset, as this listener did before T14, is the one option with no bound at all.
//   - IdleTimeout (120 s) bounds a kept-alive connection between requests, so a client that went
//     away does not pin a slot until the process restarts.
//   - WriteTimeout is deliberately UNSET (zero). A tools/call answers when its use case does: a
//     volume report over 10k clients and 100k tickets is legitimately slow, and a deadline there
//     would cut the response mid-flight — the caller would see a broken transport instead of the
//     report, with the work already done. The panel can carry a write deadline because its largest
//     page is a few kilobytes of HTML; this surface cannot. Do not copy the panel's 30 s here.
func newServer(port int, mcpHandler http.Handler) *http.Server {
	return &http.Server{
		Addr:              fmt.Sprintf("127.0.0.1:%d", port),
		Handler:           newMux(mcpHandler),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       30 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
}

// newMux builds the HTTP surface: /healthz liveness and the MCP handler
// mounted at /mcp (the handler owns the POST-only 405 semantics — T6).
func newMux(mcpHandler http.Handler) *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", healthHandler)
	mux.Handle("/mcp", mcpHandler)
	return mux
}

// newPanelServer builds the panel's own loopback listener. Same binding invariant as the MCP
// server — the address is a constant, only the port varies (PANEL_PORT, default 3002) — and
// the panel handler owns its routes, headers and cookies.
//
// Every HTTP timeout is set here, and the reason is the risk a missing one leaves open: a
// loopback connection that opens a request and then holds it (a stalled client, a half-open
// socket, a tab whose machine went to sleep mid-form) keeps the handler and its goroutine
// alive for as long as it likes. The panel serves documents and static assets and NOTHING
// streams — no SSE, no long poll, no chunked body — so a write deadline is safe: the largest
// response is a few kilobytes of HTML and a content-hashed stylesheet.
//
//   - ReadHeaderTimeout (5 s) bounds the slow-header trick, the cheapest one to exploit.
//   - ReadTimeout (10 s) bounds the whole request, body included: a login form is a few
//     hundred bytes, so ten seconds is generous rather than tight.
//   - WriteTimeout (30 s) bounds the handler plus the response, which is where a handler
//     stuck on a locked SQLite write lands; 30 s is longer than the store's own patience
//     (busy_timeout=5000) so a legitimate slow answer is never cut in half.
//   - IdleTimeout (120 s) bounds a kept-alive connection between requests, so a browser that
//     went away does not pin a slot until the process restarts.
func newPanelServer(port int, panel http.Handler) *http.Server {
	return &http.Server{
		Addr:              fmt.Sprintf("127.0.0.1:%d", port),
		Handler:           panel,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
}

// resolvePort parses MCP_PORT; empty means the default. An invalid value is a
// fail-closed startup error — the server never guesses a port.
func resolvePort(raw string) (int, error) {
	return parsePort(mcpPortEnv, raw, defaultPort)
}

// resolvePanelPort parses PANEL_PORT with the same rule as MCP_PORT: empty means 3002, and
// anything outside 1-65535 refuses to start.
func resolvePanelPort(raw string) (int, error) {
	return parsePort(panelPortEnv, raw, defaultPanelPort)
}

// parsePort is the one port rule of the process, shared by both listeners so they cannot
// diverge: an unset variable is the default, and an unreadable value never becomes a guess.
func parsePort(envName, raw string, fallback int) (int, error) {
	if raw == "" {
		return fallback, nil
	}
	port, err := strconv.Atoi(raw)
	if err != nil || port < 1 || port > 65535 {
		return 0, fmt.Errorf("%s inválido: %q (se espera 1-65535)", envName, raw)
	}
	return port, nil
}

func healthHandler(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(`{"status":"ok"}`))
}
