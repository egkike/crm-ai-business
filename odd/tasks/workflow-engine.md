# F2 — workflow-engine: configuración conversacional del negocio

> Phase 2 of the roadmap (docs/PRD.md §7, PRD v1.12). Goal: the Owner configures the
> business by conversation — ticket types, states, transitions, declarative rules — and
> the engine executes them with deadlines and alerts. `internal/domain` is BORN here
> (it does not exist today). Authorized by owner conversation 2026-11-27 ("Arrancar F2
> workflow-engine"); work-unit issue follows the standing grant after owner approval.

## Specs

Quotes are VERBATIM from docs/PRD.md v1.12 — the RF text is the spec; never paraphrase.

- **S1** (RF5 — Tickets con historial auditable, parte F2 configurable): "todo contacto
  con motivo de negocio genera un ticket — también las consultas que no terminan en
  compra ni solicitud (alimentan el funnel, el seguimiento y las estadísticas); la
  excepción es el mensaje sin motivo (off-topic puro). Política de **re-engagement**: si
  el Cliente vuelve sobre lo mismo con un ticket abierto de ese tipo, sus mensajes se
  agregan como eventos al ticket existente y no se crea uno nuevo; ticket nuevo solo
  cuando el anterior está cerrado. Toda transición, nota, mensaje de re-engagement y
  cambio de asignación queda en `ticket_events` con actor y timestamp;
  **estados/deadlines computan desde la config del tipo**." — **Prioridad**: "Must (F1
  tipo fijo → F2 configurable)". F2: tipos/estados/transiciones dejan de ser fijos y
  pasan por el motor configurable.
- **S2** (RF6 — Motor de workflows configurable, reglas declarativas): "el Owner define
  por UI (panel) o conversacionalmente (Hermes, con confirmaciones de doble gate para
  operaciones destructivas): tipos de ticket, estados, transiciones válidas y reglas
  declarativas — notificación on-enter/on-exit, `deadline` por estado con aviso overdue,
  auto-asignación round-robin del área, rol autorizado por transición. Sin scripting ni
  condiciones libres. La config inválida se rechaza con error semántico (fail-closed)."
  — Criterios: "Dado un estado con `deadline_hours=48`, cuando el scheduler corre pasada
  la fecha, entonces se genera una alerta `overdue` pendiente para el área asignada." /
  "Dada una transición que exige rol `staff`+, cuando un `client` intenta ejecutarla por
  chat, entonces es rechazada con `FORBIDDEN` semántico." / "Dada una config con
  transición a un estado inexistente, cuando el Owner la guarda, entonces se rechaza la
  config completa y nada queda parcialmente escrito." — **Prioridad**: "Must (F2)".
- **S3** (RF7 — Áreas configurables): "el Owner crea/renombra/elimina áreas y les asigna
  staff; cada tipo de ticket declara su área por defecto." — Criterio: "Dado un staff en
  las áreas 'Ventas' y 'Soporte', cuando entra al board, entonces ve los tickets no
  asignados de ambas áreas." — **Prioridad**: "Must (F2)".
- **S4** (RF8 — Visibilidad de tickets): "staff ve sus asignados + los no asignados de
  sus áreas; admin/owner ven todo; la misma regla aplica a las tools MCP de listado." —
  Criterio: "Dado un ticket asignado a otro staff de otra área, cuando un staff lista
  tickets, entonces ese ticket no aparece." — **Prioridad**: "Must (F2)".
- **S5** (RF9 — Operación conversacional de tickets): "internos operan tickets por el
  bot de Telegram: listar, consultar, transicionar, comentar, tomar un ticket no
  asignado de su área — cada acción pasa por tools MCP con su identidad y permisos." —
  Criterio: "Dado un staff autenticado por `request_contact`, cuando pide 'pasá el
  ticket 23 a en_proceso', entonces la transición se ejecuta con su identidad y el
  evento queda auditado a su nombre." — **Prioridad**: "Must (F2)".
- **S6** (RF11 — Notificaciones como alertas pendientes): "scheduler in-process (tick
  configurable) inserta alertas pendientes por: deadlines vencidos (overdue), reglas
  on-enter/on-exit, recordatorios de inactividad, tickets nuevos por área; Hermes las
  recoge con `get_pending_alerts` y las marca con `mark_alert_as_sent`. El backend jamás
  envía mensajes por sí mismo; si Hermes cae, las alertas se acumulan y se entregan a su
  vuelta." — Criterios: "Dada una alerta pendiente, cuando Hermes consulta y entrega,
  entonces queda `sent` y no se re-entrega en la siguiente pasada." / "Dado Hermes caído
  2 horas, cuando vuelve, entonces recibe todas las alertas acumuladas en orden, sin
  duplicados." — **Prioridad**: "Must (F2 esqueleto, F5 inactividad)". F2: overdue,
  on-enter/on-exit, nuevo-ticket por área; inactividad es F5.
- **S7** (RF19 — Canales, bot interno único de Telegram, parte F2): "un solo bot de
  Telegram compartido; cada interno hace `request_contact` una única vez; el teléfono
  compartido (solo el propio es compartible) resuelve contra `accounts`; desconocidos
  rechazados sin auto-registro; clientes por WhatsApp/e-mail con el canal del negocio."
  — Criterios: "Dado un teléfono que no matchea ninguna cuenta, cuando escribe al bot
  interno, entonces el rechazo ocurre en el gateway antes de cualquier tool call, con
  mensaje en español." / "Dado un staff ya resuelto, cuando escribe de nuevo días
  después, entonces no se le vuelve a pedir el contacto (resolución persistente)."
  — **Prioridad**: "Must (F1 pairing clientes / F2 bot interno)". Resolución (§3.8
  Q33b): "`request_contact` una sola vez por persona (Telegram solo permite compartir
  el propio número — no suplantable) → teléfono → match contra `accounts` → rol.
  Evolución futura documentada: binding por `telegram_user_id` con aprobación del
  Owner/Admin." — Nota: "el rechazo ocurre en el gateway" — Hermes es el gateway; el
  backend aporta la resolution seam y las tools; el bot de Telegram y su cableado de
  Hermes es documentación/pairing (D3: token del bot, owner).
- **S8** (F2 entregables + DoD, PRD §7 Fase 2 verbatim): "Entregables: entidades de
  configuración (tipos, estados, transiciones, reglas on-enter/on-exit, deadlines,
  round-robin por área) + validación íntegra fail-closed. / Tools MCP de administración
  para Owner (config de workflows por chat, doble gate en operaciones destructivas). /
  Scheduler in-process (deadlines → alertas overdue; on-enter/on-exit → alertas). /
  Áreas configurables + visibilidad de tickets + operación conversacional completa. /
  Plantillas seed **'venta'** y **'consulta'**: pipelines listos (venta: nuevo →
  contactado → presupuestado → cerrado/perdido, área Ventas con round-robin, evento
  'link enviado'; consulta: nuevo → atendido → resuelto). / Bot interno único de
  Telegram con `request_contact` + resolución per-emisor." — DoD: "Workflow configurable
  end-to-end por chat sin tocar código." / "RF6–RF9, RF11 (esqueleto), RF19 (bot interno)
  verificados." / "Tests de paridad del motor (config inválida rechazada íntegra;
  transiciones por rol)."
- **S9** (canon de schema §3.7, filas verbatim — la forma canónica acordada): "`areas`:
  Áreas de atención configurables — nombre, staff miembros (N:M con `accounts`)." /
  "`ticket_types`: Tipos de ticket configurables — nombre, `default_area_id`; plantillas
  seed **'venta'** y **'consulta'** provistas ('venta': nuevo → contactado →
  presupuestado → cerrado/perdido, área Ventas con round-robin, evento 'link enviado';
  'consulta': nuevo → atendido → resuelto, sin área fija)." / "`ticket_states`: Estados
  por tipo — nombre, `deadline_hours` opcional, reglas on-enter/on-exit declarativas." /
  "`ticket_transitions`: Transiciones válidas — estado origen → destino, rol autorizado,
  auto-assign round-robin opcional." / "`tickets`: Instancia de contacto — tipo,
  cliente, estado actual, área, asignado, deadlines computadas." / "`alerts`: Alertas
  pendientes — tipo (overdue/on-enter/on-exit/inactividad/nuevo-ticket/posible-duplicado/
  seguimiento-lead), target (cliente o account), estado (pending/sent), payload."

## Tasks

| ID | Specs | Route | Commit |
|---|---|---|---|
| T1 | S2, S9 | internal/domain birth: workflow config entities + `Validate` fail-closed + parity tests | 9117c9b (move) + 86cbf8a (workflow) |
| T2 | S9 | migration v5: `areas`, `ticket_types`, `ticket_states`, `ticket_transitions`, `alerts` + seeds 'venta'/'consulta' + ports/adapters + riders R3-1/2/3 | 0c863f9 + dbc48c8 |
| T3 | S1, S2 | engine: creation/transition/deadlines via config, round-robin, events audited, FORBIDDEN por rol | 1d042e4 (core) + 0018ef9 (transport) |
| T4 | S2, S3 | tools MCP de administración Owner: save/get config íntegro fail-closed (R4-001), doble gate destructivas, áreas CRUD + delete (R4-002), discovery de tipos | 43d874a + 9f09007 + 900b0e2 |
| T5 | S4 | visibilidad RF8 en listados MCP (staff: propios + no asignados de sus áreas) | 6fd4782 |
| T6 | S6, S2 | scheduler in-process: overdue + on-enter/on-exit + nuevo-ticket → `alerts`; `get_pending_alerts`/`mark_alert_as_sent` | chained C1/C2/C3 (this batch) |
| T7 | S7, S5 | seam de resolución Telegram (request_contact → accounts) + docs pairing bot interno (D3: token owner) | 06e2d4e (squash PR #71; seam llegó en F1, ver L25) |
| T8 | S8 | docs + demo F2 + DoD verificado + pipeline completo | — (this unit) |

Routes refined with the explorer code map (2026-11-27, evidence path:line):

- **Patterns to follow** (existing F1 conventions): use case = struct of ports +
  `New<X>(ports...)` rejecting nil ports (`usecase/tickets.go:255`); in-usecase RBAC via
  hand-written `require*` helpers (`usecase/tickets.go:213-242`) — `auth.RequireRole` does
  NOT exist despite AGENTS.md; tools = `Tool{Definition, Handler, Access{Roles}}` gated by
  `registry.gate/authorize` (`mcp/registry.go:124,168`); SQL = static constants + `?`
  placeholders, guarded transitions inside `BeginTx` (`repository/tickets.go:258`);
  migrations appended to the `migrations` slice in `internal/db/schema.go` (next: v5);
  scheduler goroutine hosted in `run()` beside `errCh` with ctx cancelled on SIGINT/SIGTERM
  (`cmd/server/main.go:45-89`).
- **Reserved seams for F2** (already documented in code): deferred columns
  `schema.go:23,351,375-381` (`ticket_states`, `ticket_transitions`, `ticket_types.default_area_id`,
  `tickets.area_id/deadline_at/closed_at`); `ticket_events.actor='system'` reserved for the
  engine (`schema.go:420`); `DuplicateNotifier` no-op (`usecase/register_client.go:54,121`);
  `tickets.updated_at` is the activity clock; `db/schema_test.go:56` asserts the F2 tables
  are absent — migration v5 flips those assertions.
- **State vocabulary is F2-replaceable**: `dto/ticket.go:17-35` (`TicketState`, `Valid`, `Open`,
  `Closed`) — T3 replaces fixed states with config-driven ones without breaking the
  closed-ticket guards.

## Log

- **L1** (2026-11-27, owner, verbatim): "Hola capo, sigamos con nuestro proyecto
  crm-ai-business desde donde quedó ayer.. dime que sigue"
- **L2** (2026-11-27, owner): Seleccionó "Arrancar F2 workflow-engine" — autoriza el
  inicio de F2 (draft de issue para su aprobación + feature doc + primer work unit).
  State at start: main @ 0e08277 (PRD v1.12 Tailcat), worktree limpio, 0 PRs/0 issues
  abiertos, CI verde, RDD sin candidatos pendientes.
- **L3** (2026-11-27, evidence): explorer code map (gentle-ai-explore, read-only). Key
  facts: `internal/domain` does not exist — ports live in `usecase` (`TicketStore`
  `usecase/tickets.go:47`), `SemanticError` lives in `usecase/errors.go:104`; no
  `internal/scheduler`, no `alerts` table, no Telegram code. Backlog riders relevant to F2:
  R1-transition-state-decode (enforce enum in `mcp/tickets.go:573` decoder — T3/T4 touch
  that file), CallerError placement + R2-sentinel-type (next internal/auth touch),
  R3-listresult-iserror (next mcp test touch). D3 (Telegram bot token) is an owner
  dependency for T7 pairing; the backend seam does not need it.
- **L4** (2026-11-27, evidence): Issue #37 created (one attempt, host permission verified
  `admin` ≥ MAINTAIN) with labels `type:feature` + `status:approved` (standing grant:
  owner approved the draft in this conversation). Read-back confirmed: OPEN, author egkike,
  labels/title/body verified — classification `confirmed`.
- **L5** (2026-11-27, decision): T1 moves `SemanticError` + error codes from
  `internal/application/usecase` to `internal/domain` (AGENTS.md layer map: domain owns
  `SemanticError` + error codes) with a type alias in usecase for compatibility; workflow
  validation errors are born as `domain.SemanticError`. The CallerError placement decision
  (internal/auth) stays separate, per backlog.
- **L6** (2026-11-27, evidence): T1 RED→GREEN observed. RED: stub `Validate`
  returned nil — every rejection subtest failed; templates failed shape assertions.
  GREEN: full rule table passes (`go test ./internal/domain/`), full suite green
  (usecase/auth/db/mcp/repository). The errors move proved behavior-neutral:
  `go test ./internal/application/... ./internal/mcp/...` green with F1 expectations
  unchanged (the mcp sanitization branch still matches the aliased type — same type,
  zero copies). Differential reasoning: F1 tests pin exact codes/messages through the
  public surface; they pass byte-identical, so no unrequested behavior changed.
  Test-fix note: the transition-cap test initially tripped the state cap first — the
  engine was right, the test construction was wrong (fixed: unique pairs within the
  50-state cap).
- **L7** (2026-11-27, evidence): T1 RDD closed. Native assess (baseRef
  0e08277a774c8440ca1a72ca4bdba2e4f71755d2): risk **high**, `reviewDue: true`
  (reasons: `.golangci.yml` configuration change + agent escalation item 3 —
  shared SemanticError machinery). Native review **review-8fc68db721abce52**
  ran 3 lenses (risk/readability/reliability) → **approved**, receipt burned
  (acknowledge-approved completed; verify-always-rdd-high satisfied: full
  `-race` pipeline green + native review). 7 advisory findings, all
  informational, none opened a correction → backlog entries R3-1/R3-2/R3-3
  (Pending riders into T3/T4/T6), R2-001..R2-004 (next-touch/no-action).
- **L8** (2026-11-27, evidence): T2 landed via delegated writer (gentle-ai-worker,
  task mwz99jt2-2-isbz) on branch feat/f2-t2-workflow-schema, parent-verified inline
  (quick pipeline + full `-race` PIPELINE_GREEN, ceiling 66.7s). Commits: 0c863f9
  (migration v5, internal/db) + dbc48c8 (ports/adapters/riders, domain+repository).
  Worker's 6 documented DDL deviations reviewed and accepted; one overridden by the
  parent: `alerts.area_id` born in migration 5 (RF6 verbatim: overdue "para el área
  asignada"; relaxing a CHECK later = SQLite table rebuild) — CHECK now requires at
  least one of client/account/area target. 'consulta' conversion: F1 'cerrado' maps
  to template terminal 'resuelto' (S9/§3.7 pipeline), test migrates a real v4 DB.
  Rider R2-001 NOT landed (out of the worker's scope, stays backlog). AreaStore has
  no delete method by design (RF7 'elimina' is the double-gated destructive → T4).
- **L9** (2026-11-27, evidence): T2 RDD closed. Native assess (baseRef
  867925651604f8b16d2382b15a547d8d1a963ebb): risk **high**, `reviewDue: true` (agent
  escalation item 1 — migration rewrites stored state; executable_change doc.go).
  Native review **review-facf75c0a9cacc06** ran 3 lenses (risk/reliability/resilience) →
  **approved**, receipt burned. One transport incident: the resilience reviewer's first
  result was refused at admission (unknown field "evidence"); the slot re-ran cleanly
  via lineage resume — never the refused bytes. 4 advisory findings (all informational)
  → backlog: R3-001 **T3 rider (important: post-v5 'cerrado' writes until the engine
  replaces the vocabulary)**, R3-002 next-touch, R4-001 T4 rider (save must reject
  dropping in-use states), R4-002 no-action. Independent verifier (gentle-ai-verify,
  Risk: item 1): 7/7 claims CONFIRMED, **S9: covered**, one cosmetic note on rider
  label cross-references.
- **L10** (2026-11-27, evidence): T3 RDD closed as CHAINED CANDIDATES — the full
  range (19 paths, 3186 lines) exceeded the native lens context budget
  (`lens_context_budget_exceeded`, lineage review-a6cad904505fa813 not started,
  retry-safe); split per the native's own instruction: the transport commit
  reviewed from the branch HEAD (review-fed0cbe89c459363, risk+reliability,
  APPROVED) and the engine core reviewed from a DETACHED checkout of 1d042e4 —
  the workspace projection compares the checked-out tree, so the smaller
  candidate requires checking out the smaller commit (review-3541f9c38c60e2af,
  risk+reliability, APPROVED). Both receipts burned. 7 advisory findings →
  backlog: R3-ticket-type-default (T6 rider: rotation vs updated_at churn),
  rotation-no-cursor (no action, documented contract), rotation-renamed (fold
  into T6 clock-port), ticket-type-rule (test rider), R3-1/2/3 mcp test riders.
  Worker decision points ACCEPTED by the parent: optional ticket_type wire arg
  (default 'consulta', unknown fails closed — confirm before Hermes docs; T4's
  type-discovery tool is the companion); listing median 90ms (122ms -race) at
  the 100k ceiling vs 200ms budget, real lever documented in code; closed_at
  NOT backfilled for converted rows → T6 must derive open/closed from config
  transitions, never treat closed_at IS NULL as open for pre-F2 rows.
  LESSON for T4+: candidates over ~2k changed lines will exceed the reviewer
  budget — plan work-unit commits as reviewable candidates from the start.
- **L11** (2026-11-28, evidence): T4 implemented via delegated writer (task
  mx0m4y9i-1-152m) on branch feat/f2-t4-owner-tools, parent-verified inline (gofmt/
  vet/build/lint 0 issues, full suite green). Planned CHAIN of three review
  candidates (total ~4.8k lines > reviewer budget — worker anticipated the split):
  C1 core (domain ports+codes, dto/admin, usecase workflow_admin+areas_admin,
  repository upsert/tickets/areas/callerlookup), C2 transport+wiring (9 tools,
  role maps, decoders with bounds, cmd/server), C3 tests+docs. RED-first observed
  for R4-001 (drop-state rejection), the double gate (confirmation_required), and
  the Owner-only role gate; create_area idempotency = name-identity (pre-check +
  race re-read, R4-002); the save is deliberately NOT confirm-gated (dropping an
  in-use state can NEVER be waived — R4-001) and delete_area's first gate names
  exact effects from AreaUsage. Scope addition accepted: unassign_area_staff
  (RF7 + dead-code avoidance). GetWorkflowConfig returns stored config unvalidated
  ON PURPOSE (the Owner must see a broken config to repair it; the engine keeps
  its own fail-closed loadWorkflow).

- **L12** (2026-11-29, decision): T5 reads RF8's "los no asignados de sus áreas"
  arealess-inclusive on purpose: the seeded 'consulta' template declares no default
  area (S9/§3.7), so a strict per-area reading would strand arealess new tickets in
  a void no staff could ever see or take (RF9 requires staff to operate tickets by
  chat). The unassigned pool (assigned_to IS NULL) is the shared queue of every
  internal caller; per-area membership (ListAreasByAccount) stays T6/T7 surface
  when areas become a real routing surface or the panel board is built. Owner sees
  this note on close.
- **L13** (2026-11-29, evidence): T5 implemented RED-first: dto.TicketVisibility
  (ViewerID/Unrestricted) added to dto.TicketQuery, computed by the use cases from
  the resolved caller (visibilityFor; owner/admin → unrestricted via
  Role.CanManageWorkflows, staff → ViewerID = caller.ID, empty-ID staff fails
  closed). The repository applies it as a BOUND clause
  `(? = 1 OR t.assigned_to IS NULL OR t.assigned_to = ?)` in both list statements
  (business + by-client; no SQL is built from input). Port change:
  ListTicketsByClient gains the visibility parameter (client's own list travels
  unrestricted). list_my_tickets for internal callers now narrows identically (RF8
  "la misma regla aplica a las tools MCP de listado"). Rider R3-listresult-iserror
  fixed in the same touch (ticketListCallResult fails fast on isError). Engine
  test TestSeedPipelinesThroughTheUseCases/venta now lists as owner (the
  transitioned ticket belongs to vendedor-a, a peer — RF8 hides it from staff;
  the test's subject is the transition engine, not visibility).
- **L14** (2026-11-29, evidence): T5 pipeline green: fmt/vet/lint clean, build OK,
  full `go test -race ./...` green (incl. volume 10k/100k: 68.7s). RED observed
  pre-implementation (undefined dto.TicketVisibility). New tests: repository
  TestListTicketsVisibility (6 scenarios), usecase
  TestListTicketsComputesRF8Visibility + TestListTicketsStaffQueueContents +
  TestListMyTicketsInternalQueueIsRf8Narrowed, mcp TestStaffQueueHidesPeerAssignments
  (transport contract: no wire argument can widen the view).

- **L15** (2026-11-29, evidence): T5 work-unit commit 6fd4782 on feat/f2-t5-visibility.
  Slice 656 authored lines (single commit; ~1.6x the ~400 slice target —
  the bulk is 3 new test files; production delta is 4 files). Candidate for
  native review per rule 9: use lineage chaining against 948a503.

- **L16** (2026-11-29, evidence): T5 RDD closed. Native review
  **review-66ae34a0119d47f4** (owner chose the optional full review; medium,
  2 lenses risk+reliability, materialize pi-host relay) caught a REAL
  CRITICAL regression the RED tests missed: the CLIENT branch of
  ListMyTickets left TicketVisibility at its zero value, so the new bound
  clause hid from a client every one of THEIR tickets a staff member had
  taken (findings R1-clientown-assigned-hidden, R3-client-list-narrowed,
  deterministic evidence). Correction applied within the frozen 8-line plan
  (commit fdc605d: the client page travels unrestricted — the client filter
  already binds it to the caller's identity), targeted validator CONFIRMED
  the fix, acknowledge-approved burned the receipt → **approved**. 2
  advisory findings (informational, non-blocking): R1-sql-bound-clause-ok
  (positive) and R3-visibilityf-staff-test-authority (the usecase fake
  duplicates the repo SQL semantics in page(); mitigated by real-SQL repo
  coverage). Lesson for T6+ tests: a usecase fixture that mirrors store SQL
  is not a substitute for one end-to-end redundant case at the repo layer
  when a new clause is born.

- **L17** (2026-11-29, evidence): Backlog sweep closed (issue #60, PR #61
  review-0713f4c9bdb1bf45 approved; commit 0bf1f32 + review-...). Deadline
  upper bound + DefaultAreaID shape predates this task — the T6 scheduler
  consumes BOUNDED hours. CI actions SHA-pinned (issue #62, PR #63
  review-... approved; commit 986699a).
- **L18** (2026-11-29, decision): T6 opens (issue #64). Scheduler design
  decisions to make: (a) tick loop placement — goroutine beside errCh in
  run() is the settled pattern; (b) open/closed derivation from config
  transitions ONLY (never `closed_at IS NULL` for pre-F2 rows, per L10
  closed_at-not-backfilled); (c) newly-ticket alerts: scope to the area of
  the ticket's type default; strictly-in-area visibility is the RF8-strict
  reading the owner declined for L12 — align both handlers; (d)
  CallerError placement: decides WITH the alert tools' caller resolution
  this unit (rider backlog line 28); (e) R3-ticket-type-default: rotation
  vs updated_at churn — the activity clock reads ticket_events, not
  tickets.updated_at, so a rotated assignment does not re-arm no-spam
  timers without a real event (to be verified against the schema in
  explore).
- **L19** (2026-11-29, hygiene): closed the sweep's two un-filtered
  advisories into the backlog: 2026-11-29 review-0713f4c9bdb1bf45 left two
  informational findings; actions-pin-by-SHA (review-t6ci-recovery-1) row
  marked Fixed by PR #63 (review-... approved).

- **L20** (2026-11-29, decision from the explorer code map): T6 design.
  (a) Event-driven alerts (on-enter/on-exit, nuevo-ticket) are written by the USE CASES
  (TransitionTicket / CreateTicket) inside their existing transactions through a new
  AlertWriter port — polling cannot order them; the overdue alert is the only tick-driven
  one. (b) Overdue: scan open tickets with deadline_at < now; permission comes from
  deadline_at already computed at transition by the engine (no recomputation); dedupe =
  at most one alert per (ticket, kind=overdue, deadline_at in payload) pending-or-sent,
  so a delivered overdue re-arms ONLY when the ticket's deadline changes; payload carries
  ticket_id + deadline_at, deduped via json_extract bound query. Overdue target
  precedence: ticket.area_id → assigned_to account → row skipped (never client;
  RF6 verbatim: "para el área asignada"). (c) nuevo-ticket fires only when the type
  declares a default area (the 'consulta' seed has none; skipping a targetless row is
  the CHECK's own fail-closed). (d) Activity clock stays tickets.updated_at — L18(e)'s
  premise was WRONG (explorer evidence: tickets.go:121 updateTicketStateGuarded writes
  assigned_to AND updated_at in one statement; roundrobin.go:47 documents the same
  column "the F2 scheduler reads") — rotation counts as activity by design.
  (e) Tick knob: MCP_SCHEDULER_TICK env (Go duration; fail-closed refuse-to-start on
  invalid/absent meaningful default 60s per AGENTS fail-closed config) + one goroutine
  beside errCh with its own ctx cancelled on the same stop signals.
  (f) Hermes tools: get_pending_alerts (internal roles; Owner/Admin all, Staff seeing
  area-targeted alerts of their areas + account-targeted to themselves), page
  oldest-first (alerts_pending_idx); mark_alert_as_sent sets state='sent', sent_at.
  (g) CallerError rider RESOLVED already: internal/auth/errors.go owns CallerError with
  Code()/Message() and the mcp sanitization consumes it via errors.As → -32000
  (explorer evidence :50, mcp/errors.go callerRejected) — the T6 rule is "alert tools'
  caller resolution goes through the same seam", nothing to relocate.
- **L21** (2026-11-29, evidence): scheduled-alerts implementation delegated to a
  bounded writer on this branch (RED-first, no commits; parent reviews + commits).

- **L22** (2026-11-29, evidence): T6 implemented by the bounded writer
  (task mx27hfnc-4-4isw) on feat/f2-t6-scheduler; parent verified the full
  -race pipeline itself (240 top-level tests, db volume included) and
  ACCEPTED the three deviations from the pinned L20 with their
  compensations: (1) alerts are NOT in the ticket transaction — the tx
  lives in the off-limits repository/tickets.go and the carrier would need
  dto/ticket.go; compensation: ticket/transition commits FIRST, the alert
  enqueues after, an enqueue failure surfaces to the caller and loses only
  that notification, never the state change (the reverse ordering was
  rejected: an alert written before the guarded write survives a refused
  transition as a false notification — pinned by
  TestCreateTicketEnqueuesTheNewTicketAlert/un_fallo_de_la_cola...).
  (2) WithAlertWriter is a variadic option (the off-limits mcp fixtures
  call the old arity); nil writer = legitimate "no queue" fixture.
  (3) The USE CASE owns the overdue insert (ids are application-generated),
  the adapter keeps the dedupe ATOMIC (INSERT...WHERE NOT EXISTS over
  json_extract), and Sweep returns the created count. Residual surface
  flagged by the worker and accepted for F2: mark_alert_as_sent is not
  area-scoped (RF11 names no scoping; ids only surface through the
  caller's own narrowed page) — backlog advisory added. Clock-port rider
  R3-tickets-rotation-renamed dispositioned: one time.Now() per sweep
  compared against every candidate (no port needed).
- **L23** (2026-11-29, evidence): T6 shipped as three self-compiling
  chained work-unit commits (C1 domain port+dto+alerts adapter, C2 usecase
  layer, C3 transport+scheduler+composition root+docs) because the whole
  candidate (~3.2k lines) exceeds the reviewer lens budget (L10/L11
  lesson): the native reviews them chained, commit by commit.
- **L24** (2026-11-29, docs): docs/demo.md gained MCP_SCHEDULER_TICK in the
  env block; AGENTS.md gained the runbook-first rule (item 0 of the RDD
  protocol, owner-directed: every session loads
  rdd-runbook/native-review-operational-rules before any native review
  call).
- **L25** (2026-11-30, decision + evidence): T7 channel review — the channel definition,
  not the backend, was wrong. Owner decisions (verbatim): «Inicialmente yo había pedido que
  usemos solo el canal de Whatsapp con el X-Caller-Id que es el que si funciona, el canal de
  Telegram es opcional y solo funcionaría con el Bot como el proyecto anterior. A este
  también agregamos el canal email» / «En el proyecto anterior mcp Si conectamos Whatsapp y
  lo probamos y SI funcinaba correctamente con X-Caller-Id. Luego lo desconectamos porque es
  mi nro personal y no queria dejarlo ahi. Detente y revisemos la definicion de canales en el
  PRD». Decision recorded (option A): **static `X-Caller-Id` header in the Hermes config +
  PRD corrected** — the exact mechanism the predecessor validated, single-operator gated by
  the Telegram channel's allowed-users list; per-sender stays the documented evolution.
  Root cause of the wrong record: the predecessor's «verified» WhatsApp identity was a
  STATIC header its own TUI wrote into the Hermes config
  (`internal/admin/hermes.go:37,689-690`), indistinguishable from per-sender while the only
  emitter was the owner's self-chat; the per-sender contract (ADR-0018 D2,
  `gateway-contract.md` §1) was never implemented in the Hermes runtime — v0.23.4's MCP
  client reads headers only from config (+`_bearer_auth_headers`), and upstream #91427
  (`params._meta` session user id) / #136010 (trusted Telegram transport metadata) are the
  open evolutions. Interim delivered and verified end-to-end today: binary from main @
  0608bac (CGO_ENABLED=0 linux/amd64, sha256 local == VM) under a user-level unit
  (`WantedBy=default.target`, `MCP_DB_PATH`/`MCP_REGISTRATION_RATE_LIMIT=10`/
  `MCP_SCHEDULER_TICK=60s`), orphan predecessor symlink removed; healthz `{"status":"ok"}`
  and `GET /mcp` → 405; `hermes mcp add` + static
  `mcp_servers.crm-ai-business.headers.X-Caller-Id: "+54…2740"` (double-quoted; the
  owner's phone masked to its last 4 digits per the project's PII convention — the
  recipe in `docs/pairing.md` §4.4 now uses the `${OWNER_PHONE}` placeholder) →
  `hermes mcp test` discovered **20 tools** (0 before the header: fail-closed discovery);
  allowlist hardened on the telegram platform (disabled `terminal`, `file`, `code_execution`,
  `web`, `browser`, `image_gen`, `tts`, `connections`, `vision`, `session_search`,
  `delegation`, `cronjob`, `computer_use`; remaining `skills`, `todo`, `memory`, `clarify`);
  owner account seeded by SQL into `accounts` (`setup --create-owner` is F4) and verified by
  curl; real `tcpdump -i lo -A port 3001` capture: 8 gateway requests, ALL carrying
  `X-Caller-Id: +54…2740`, agent called `search_catalog` ×6 and `list_areas` ×1 and
  answered «catálogo vacío» against the fresh DB (no predecessor-memory answers). Per-sender
  evolution recorded in the PRD (D2 corrected, 1.13) and as `telegram_user_id` binding
  (§3.8 Q33b, D6). **T7's repo deliverable is this docs+skill unit** — the resolution seam
  shipped in F1 and the backend needs no change; S7's note holds (the gateway rejects, the
  backend supplies the seam and the tools; the Telegram bot wiring is documentation/pairing,
  D3 token owner). Files: `docs/pairing.md` (§1–2 doctrine vs mechanism, §4 real recipe +
  §4.8 evolution, §6–7 aligned), `docs/PRD.md` (D2 row + changelog 1.13, no RF text
  touched), `skills/recepcionista-negocio/SKILL.md` (internal-bot section), this Log. No Go
  code changed.
- **L26** (2026-11-30, evidence): T8 — F2 closes, **DoD VERIFIED**, everything exercised
  through the public `/mcp` interface (the same calls Hermes makes) against the DEPLOYED
  binary on ubuntu-server-kike (user unit `crm-ai-business.service`, DB
  `~/.local/share/crm-ai-business/crm.db`). Evidence, 8 points: (1) **RF6 fail-closed** —
  `save_workflow_config` with a transition to the nonexistent state 'fantasma' → `-32002`
  «el estado de destino 'fantasma' no existe en el workflow.» (`invalid_workflow_transition`),
  and `get_workflow_config('demo-dod')` afterwards → `-32002 unknown_ticket_type`: nothing
  partially written. (2) **RF6 valid save + round-trip** — type 'demo-dod', default_area
  'Ventas DoD', initial 'nuevo', states [nuevo(on_enter_alert), resuelto], transitions
  [nuevo→resuelto min_role=staff round_robin]; `get_workflow_config` reads it back complete
  (`created: false`). (3) **RF7** — `create_area('Ventas DoD')` → id
  `e96fb0cc-85ac-4f9c-9efe-6c7288706538`; `assign_area_staff` (area addressed BY NAME,
  account by UUID) → members ['Santi Staff']. (4) **RF9 config-driven** — `create_ticket`
  (client Ana Demo, type 'demo-dod') born 'nuevo' in Ventas DoD; transition as client →
  `-32000 role_not_allowed`; nuevo→resuelto as owner applied; undeclared resuelto→nuevo →
  `-32002` «esa transición no está declarada en el workflow del tipo 'demo-dod'.» (5) **RF8**
  — staff Santi (member of Ventas DoD) sees the unassigned ticket of his area with
  `include_closed:true`; the default listing hides the closed one; a client calling
  `list_tickets` → `-32000 role_not_allowed`. (6) **RF11 skeleton** — ticket creation
  enqueued a 'nuevo-ticket' pending alert (`fbb6fa44-b473-4a5b-9d75-337623428df2` — full
  ids and the reproducible calls live in `docs/demo.md` §Demo F2, which this entry
  summarizes); `get_pending_alerts` showed it;
  `mark_alert_as_sent` → `sent`; the queue is empty right after — no re-delivery.
  (7) **RF19 in its PRD 1.13 INTERIM form** — single-operator Telegram bot, static
  `X-Caller-Id` header, 20 tools discovered, tcpdump 8/8 gateway requests carrying the
  caller id, real chat answered from the live CRM. (8) **THE CHAT SEAL** (DoD «workflow
  configurable end-to-end por chat sin tocar código») — the owner drove the full ticket
  cycle from his real Telegram: capture shows 8 requests with his `X-Caller-Id` calling
  `get_workflow_config`, `list_ticket_types`, `create_ticket`, `transition_ticket` and
  `list_tickets`; ticket `9246862a-7fd5-439e-bea1-c0bc30cf1a2b` born 'nuevo' 22:49:00 and
  transitioned to 'resuelto' with `closed_at` 22:49:02, plus the earlier catalog
  conversation (`search_catalog` ×6, «catálogo vacío» on a fresh DB). Parity tests (DoD 3)
  were already green on main @ 295f068 (run 46529774980: `-race` suite plus the ceiling
  probe without `-race` per issue #72) and were not rerun for this docs unit.
  **Spec S8** covered — deliverables 1–4 are the engine this DoD drives (the seed
  templates and the internal bot deliverable were evidenced in T2/T7); DoD 1 by point 8,
  DoD 2 by points 1–8 (RF19 in the 1.13 interim form), DoD 3 by the suite. Docs
  delivered by this unit: `docs/demo.md` §«Demo F2» (reproducible script with the real
  outputs, the chat-seal paragraph, playground-data cleanup note), PRD §8.2 **D3
  corrected** (bot created, paired and verified — 1.13 already carries the pairing
  evidence, so no new changelog row and no RF text touched). Hygiene: T7's commit cell
  corrected to the squash `06e2d4e` (PR #71) — `b7a4709` was the pre-amend branch SHA,
  superseded by the squash.
