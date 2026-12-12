package main

import (
	"bytes"
	"context"
	"errors"
	"log"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/egkike/crm-ai-business/internal/domain"
	"github.com/egkike/crm-ai-business/internal/scheduler"
)

// stubMCP lets the wiring tests observe what the composition mounts at
// /mcp without speaking MCP (the transport semantics are pinned in
// internal/mcp with its own suite).
func stubMCP() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusTeapot)
	})
}

// TestHealthz pins the liveness probe: it answers 200 with its JSON body and
// the JSON media type the agent-facing surface always declares (advisory
// R3-mcp-body-assert: the body alone would pass with a text/plain header).
func TestHealthz(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	rec := httptest.NewRecorder()

	newMux(stubMCP()).ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("healthz = %d, se espera 200", rec.Code)
	}
	if got := rec.Header().Get("Content-Type"); got != "application/json" {
		t.Fatalf("healthz Content-Type = %q, se espera application/json", got)
	}
	if got := rec.Body.String(); got != `{"status":"ok"}` {
		t.Fatalf("healthz body = %q, se espera el JSON canónico", got)
	}
}

// TestMcpRouting pins the composition: whatever handler run() builds gets
// mounted at /mcp by newMux. The POST-only 405 contract and the JSON-RPC
// protocol are the handler's own (pinned in internal/mcp).
func TestMcpRouting(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/mcp", nil)
	rec := httptest.NewRecorder()

	newMux(stubMCP()).ServeHTTP(rec, req)

	if rec.Code != http.StatusTeapot {
		t.Fatalf("POST /mcp = %d, se espera que llegue al handler montado (418 del stub)", rec.Code)
	}
}

// TestMcpPostOnly is retired with T6: the 405/Allow and protocol semantics
// moved into internal/mcp's handler (pinned by its own suite); the wiring
// only routes (TestMcpRouting).

// TestResolveRegistrationLimit pins the fail-closed wiring rule for the
// anonymous-registration limiter: empty = default, 0 = disabled, invalid
// refuses to start.
func TestResolveRegistrationLimit(t *testing.T) {
	t.Run("empty usa el default", func(t *testing.T) {
		got, err := resolveRegistrationLimit("")
		if err != nil || got != defaultRegistrationLimit {
			t.Fatalf("resolveRegistrationLimit(\"\") = %d, %v; se espera %d, nil", got, err, defaultRegistrationLimit)
		}
	})

	t.Run("cero deshabilita", func(t *testing.T) {
		got, err := resolveRegistrationLimit("0")
		if err != nil || got != 0 {
			t.Fatalf("resolveRegistrationLimit(\"0\") = %d, %v; se espera 0, nil", got, err)
		}
	})

	t.Run("válido pasa", func(t *testing.T) {
		got, err := resolveRegistrationLimit("25")
		if err != nil || got != 25 {
			t.Fatalf("resolveRegistrationLimit(\"25\") = %d, %v; se espera 25, nil", got, err)
		}
	})

	for _, raw := range []string{"no-numérico", "-1"} {
		t.Run("inválido "+raw+" falla cerrado", func(t *testing.T) {
			if _, err := resolveRegistrationLimit(raw); err == nil {
				t.Fatalf("resolveRegistrationLimit(%q) = nil error; se espera fail-closed", raw)
			}
		})
	}
}

// TestResolvePort pins the fail-closed config rule: invalid values refuse to
// start; empty falls back to the default; valid values pass through.
func TestResolvePort(t *testing.T) {
	t.Run("empty usa el default", func(t *testing.T) {
		got, err := resolvePort("")
		if err != nil || got != defaultPort {
			t.Fatalf("resolvePort(\"\") = %d, %v; se espera %d, nil", got, err, defaultPort)
		}
	})

	t.Run("válido pasa", func(t *testing.T) {
		got, err := resolvePort("3101")
		if err != nil || got != 3101 {
			t.Fatalf("resolvePort(\"3101\") = %d, %v; se espera 3101, nil", got, err)
		}
	})

	// Boundary values pin the exact accepted range (advisory R3-002): a
	// regression flipping the bounds to 2-65534 must be caught here.
	for _, raw := range []string{"1", "65535"} {
		t.Run("boundary válido "+raw, func(t *testing.T) {
			got, err := resolvePort(raw)
			want, _ := strconv.Atoi(raw)
			if err != nil || got != want {
				t.Fatalf("resolvePort(%q) = %d, %v; se espera %d, nil", raw, got, err, want)
			}
		})
	}

	for _, raw := range []string{"no-numérico", "0", "-1", "65536", "1e3"} {
		t.Run("inválido "+raw+" falla cerrado", func(t *testing.T) {
			if _, err := resolvePort(raw); err == nil {
				t.Fatalf("resolvePort(%q) = nil error; se espera fail-closed", raw)
			}
		})
	}
}

// TestLoopbackInvariant pins the AGENTS.md binding rule at the composition
// root: the server address is always loopback, whatever the port is.
func TestLoopbackInvariant(t *testing.T) {
	srv := newServer(4545, stubMCP())
	if !strings.HasPrefix(srv.Addr, "127.0.0.1:") {
		t.Fatalf("server addr = %q; se espera loopback invariante", srv.Addr)
	}
}

// TestMcpServerTimeBounds pins the time bounds of the MCP listener (T14): a
// loopback connection that opens a request and then holds it must not pin a slot
// for as long as it likes.
//
// WriteTimeout is asserted ZERO, and that zero is a decision, not an omission: a
// tools/call answers only when the use case behind it does — a volume report over
// 10k clients and 100k tickets does not fit in the panel's 30 s write window, and
// cutting it mid-response would turn a slow answer into a broken one. The call is
// instead bounded by the request context and by the store's own patience
// (busy_timeout=5000). Do not "fix" this zero into a deadline.
func TestMcpServerTimeBounds(t *testing.T) {
	srv := newServer(4545, stubMCP())

	if got := srv.ReadHeaderTimeout; got != 5*time.Second {
		t.Fatalf("ReadHeaderTimeout = %s, se espera 5s", got)
	}
	if got := srv.ReadTimeout; got != 30*time.Second {
		t.Fatalf("ReadTimeout = %s, se espera 30s", got)
	}
	if got := srv.IdleTimeout; got != 120*time.Second {
		t.Fatalf("IdleTimeout = %s, se espera 120s", got)
	}
	if got := srv.WriteTimeout; got != 0 {
		t.Fatalf("WriteTimeout = %s, se espera 0: una tools/call lenta (un reporte de volumen) no se corta como una página del panel", got)
	}
}

// TestResolveTickInterval pins the fail-closed wiring rule of the scheduler knob
// (RF11: "scheduler in-process (tick configurable)"): empty means the default, a Go
// duration passes through, and anything the clock cannot read — including a bare
// number, which is the mistake a deployment makes — refuses to start.
func TestResolveTickInterval(t *testing.T) {
	t.Run("empty usa el default", func(t *testing.T) {
		got, err := resolveTickInterval("")
		if err != nil || got != scheduler.DefaultTick {
			t.Fatalf("resolveTickInterval(\"\") = %s, %v; se espera %s, nil", got, err, scheduler.DefaultTick)
		}
	})

	for raw, want := range map[string]time.Duration{
		"90s": 90 * time.Second,
		"2m":  2 * time.Minute,
		"1h":  time.Hour,
		"1s":  time.Second,
	} {
		t.Run("válido "+raw, func(t *testing.T) {
			got, err := resolveTickInterval(raw)
			if err != nil || got != want {
				t.Fatalf("resolveTickInterval(%q) = %s, %v; se espera %s, nil", raw, got, err, want)
			}
		})
	}

	// "60" is the shape a deployment gets wrong (ParseDuration requires a unit), and
	// "0s"/negative/sub-second intervals spin or hammer the sweep: all refuse to
	// start (the sub-second floor is rider R3-002 of review-d3ae28018c6f28db).
	for _, raw := range []string{"no-es-una-duracion", "60", "0s", "-30s", " 60s", "500ms", "1ms"} {
		t.Run("inválido "+raw+" falla cerrado", func(t *testing.T) {
			if _, err := resolveTickInterval(raw); err == nil {
				t.Fatalf("resolveTickInterval(%q) = nil error; se espera fail-closed", raw)
			}
		})
	}
}

// stubTimezoneStore is a fake of the T4a port: the startup classification is
// pinned against the contract, not against SQLite (the adapter's own roundtrip is
// pinned in internal/repository).
type stubTimezoneStore struct {
	zone string
	err  error
}

func (s stubTimezoneStore) LoadTimezone(context.Context) (string, error) { return s.zone, s.err }

func (s stubTimezoneStore) SaveTimezone(context.Context, string, string) error { return nil }

var _ domain.BusinessTimezoneStore = stubTimezoneStore{}

// TestResolveBusinessTimezone pins the startup classification of the business
// timezone (T4a, L14 of odd/tasks/bookings.md): a configured zone answers its
// name, "not configured" answers empty and is NOT an error, and neither an
// unloadable name nor a read failure refuses the start — tickets, catalog and
// alerts do not depend on this value, and the booking tools are the ones that
// reject.
func TestResolveBusinessTimezone(t *testing.T) {
	ctx := context.Background()

	t.Run("configurada devuelve el nombre", func(t *testing.T) {
		zone, err := resolveBusinessTimezone(ctx, stubTimezoneStore{zone: "America/Argentina/Buenos_Aires"})
		if err != nil {
			t.Fatalf("resolveBusinessTimezone() error inesperado: %v", err)
		}
		if zone != "America/Argentina/Buenos_Aires" {
			t.Fatalf("zona = %q, se esperaba la configurada", zone)
		}
	})

	t.Run("sin configurar devuelve vacío y ningún error", func(t *testing.T) {
		zone, err := resolveBusinessTimezone(ctx, stubTimezoneStore{})
		if err != nil {
			t.Fatalf("resolveBusinessTimezone() sin zona configurada = %v, se esperaba nil (no se rechaza el arranque)", err)
		}
		if zone != "" {
			t.Fatalf("zona = %q, se esperaba vacío", zone)
		}
	})

	t.Run("un nombre que el runtime no puede cargar es un defecto, no un rechazo del arranque", func(t *testing.T) {
		zone, err := resolveBusinessTimezone(ctx, stubTimezoneStore{zone: "Marte/Olympus"})
		if err == nil {
			t.Fatal("resolveBusinessTimezone() = nil error; un nombre no cargable debe reportarse como defecto")
		}
		if zone != "" {
			t.Fatalf("zona = %q, se esperaba vacío cuando el nombre no se puede cargar", zone)
		}
	})

	t.Run("un fallo de lectura tampoco se propaga como rechazo del arranque", func(t *testing.T) {
		zone, err := resolveBusinessTimezone(ctx, stubTimezoneStore{err: errors.New("base ilegible")})
		if err == nil {
			t.Fatal("resolveBusinessTimezone() = nil error; un fallo de lectura debe reportarse")
		}
		if zone != "" {
			t.Fatalf("zona = %q, se esperaba vacío ante un fallo de lectura", zone)
		}
	})
}

// TestLogBusinessTimezone pins the three startup lines of the business timezone
// (T4a): configured names the zone, unset names the remedy, and an unloadable
// stored value is reported as a defect. None of them refuses the start — that is
// the wiring test's job — so this one only fixes what the operator reads.
//
// The log is captured by swapping its writer, which is why these subtests must not
// run in parallel with each other.
func TestLogBusinessTimezone(t *testing.T) {
	cases := []struct {
		name  string
		store stubTimezoneStore
		want  []string
	}{
		{
			name:  "configurada nombra la zona",
			store: stubTimezoneStore{zone: "America/Argentina/Buenos_Aires"},
			want:  []string{"zona horaria del negocio: America/Argentina/Buenos_Aires"},
		},
		{
			name:  "sin configurar nombra el remedio",
			store: stubTimezoneStore{},
			want:  []string{"no tiene zona horaria configurada", "setup --timezone"},
		},
		{
			name:  "un nombre no cargable se reporta como defecto",
			store: stubTimezoneStore{zone: "Marte/Olympus"},
			want:  []string{"defecto en la zona horaria del negocio", "Marte/Olympus"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var captured bytes.Buffer
			previous := log.Writer()
			log.SetOutput(&captured)
			t.Cleanup(func() { log.SetOutput(previous) })

			logBusinessTimezone(tc.store)

			line := captured.String()
			for _, want := range tc.want {
				if !strings.Contains(line, want) {
					t.Fatalf("la línea de arranque no menciona %q:\n%s", want, line)
				}
			}
		})
	}
}
