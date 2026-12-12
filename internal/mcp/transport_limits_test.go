package mcp_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	gomcp "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/egkike/crm-ai-business/internal/auth"
	"github.com/egkike/crm-ai-business/internal/mcp"
)

// postRaw sends one JSON-RPC message over the real HTTP surface and returns the
// raw recorder, headers included. The shared post helper asserts a 200 on the way
// out, which is exactly what a refusal test must not do.
func postRaw(t *testing.T, handler http.Handler, callerID, body string, header map[string]string) *httptest.ResponseRecorder {
	t.Helper()

	req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	// The Streamable HTTP contract requires both media types in Accept.
	req.Header.Set("Accept", "application/json, text/event-stream")
	if callerID != "" {
		req.Header.Set(mcp.CallerIDHeader, callerID)
	}
	for name, value := range header {
		req.Header.Set(name, value)
	}

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

// TestOversizedBodyIsRejected pins T14's size bound: /mcp accepts at most
// mcp.MaxRequestBodyBytes of body, and a larger one answers 413 without reaching
// any tool.
//
// The bound is ours on purpose. The SDK normalises a zero MaxRequestBodyBytes to
// its own DefaultMaxRequestBodyBytes (4 MiB, go-sdk/mcp/streamable.go:277,299-301),
// so an unset field left our exposure equal to a dependency's default that no
// commit of ours pinned: an SDK bump could raise it silently. The body here is a
// real oversized JSON-RPC message, not a truncated or fake payload — the point is
// that a caller sending one is refused, which a malformed body would not prove.
func TestOversizedBodyIsRejected(t *testing.T) {
	fixture := newFixture(t)

	// Over the cap by the JSON envelope around the padding, in a body that is otherwise
	// a well-formed tools/call: the refusal must come from the size, not from a parse
	// failure.
	oversized := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"` + sampleOwnerToolName +
		`","arguments":{"blob":"` + strings.Repeat("a", mcp.MaxRequestBodyBytes) + `"}}}`
	if len(oversized) <= mcp.MaxRequestBodyBytes {
		t.Fatalf("el cuerpo del test mide %d bytes, se esperan más de %d", len(oversized), mcp.MaxRequestBodyBytes)
	}

	rec := postRaw(t, fixture.handler, ownerCaller, oversized, nil)

	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("POST /mcp con %d bytes = %d, se espera 413 (cuerpo: %q)", len(oversized), rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), `"result"`) {
		t.Fatalf("la respuesta del 413 sirve protocolo: %q", rec.Body.String())
	}
	if got := fixture.spy.invocations(); got != 0 {
		t.Fatalf("invocaciones = %d, se espera 0: un cuerpo fuera del tope no ejecuta nada", got)
	}
}

// TestBodyUnderTheCapStillWorks is the other half of the size bound: the cap must
// never turn into a throughput limit. A tools/call whose arguments are mebibytes of
// legitimate padding is served and executed, so the 413 above is a bound and not a
// broken transport that refuses anything large.
func TestBodyUnderTheCapStillWorks(t *testing.T) {
	spy := &spyTool{}
	// A permissive schema: the point of this case is the transport size limit, so the
	// tool must accept the padding instead of failing argument validation.
	handler := newPorts().handler(t, mcp.Tool{
		Definition: &gomcp.Tool{
			Name:        sampleOwnerToolName,
			Description: "herramienta del Owner con esquema permisivo",
			InputSchema: json.RawMessage(`{"type":"object"}`),
		},
		Handler: spy.handler(),
		Access:  mcp.Access{Roles: []auth.Role{auth.RoleOwner}},
	})

	// Two mebibytes: half the cap, and orders of magnitude above any real argument.
	padding := 2 << 20
	body := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"` + sampleOwnerToolName +
		`","arguments":{"blob":"` + strings.Repeat("a", padding) + `"}}}`
	if len(body) >= mcp.MaxRequestBodyBytes {
		t.Fatalf("el cuerpo del test mide %d bytes, se espera que quepa bajo el tope de %d", len(body), mcp.MaxRequestBodyBytes)
	}

	rec := postRaw(t, handler, ownerCaller, body, nil)

	if rec.Code != http.StatusOK {
		t.Fatalf("POST /mcp con %d bytes = %d, se espera 200 (cuerpo: %q)", len(body), rec.Code, rec.Body.String())
	}
	if got := spy.invocations(); got != 1 {
		t.Fatalf("invocaciones = %d, se espera 1: un cuerpo bajo el tope se ejecuta", got)
	}
}

// TestFailClosedListWithoutCallerIDStaysEmpty pins that neither the size bound nor
// the listener time bounds loosened the identity gate: with no X-Caller-Id the
// server announces nothing at all.
//
// TestToolsListFiltersByRole (registry_test.go) already asserts that specific tool
// names stay absent for a missing caller-id; this asserts the count, because
// "no tool is announced" is a stronger and separately breakable contract — a gate
// that leaked one new tool would still pass a name-by-name check.
func TestFailClosedListWithoutCallerIDStaysEmpty(t *testing.T) {
	fixture := newFixture(t)

	names := listTools(t, fixture.handler, "")
	if len(names) != 0 {
		t.Fatalf("tools/list sin X-Caller-Id = %v, se espera una lista vacía", names)
	}
}

// TestUnsupportedProtocolVersionInMetaIsRefused pins the shape a dependency review
// asked for: a POST /mcp whose JSON-RPC params carry
// `_meta["io.modelcontextprotocol/protocolVersion"]` naming a version this server
// does not support is answered with the SDK's CodeUnsupportedProtocolVersion
// (-32022) as a JSON-RPC error — never the plain-text 400 and never a silent
// success.
//
// The shape below was observed, not assumed, against go-sdk v1.9.1. Two details of
// the transport decide which refusal a caller sees, so the request carries them
// explicitly:
//
//   - The new-protocol path is gated by headers: a body with
//     `_meta.protocolVersion` needs the Mcp-Protocol-Version header to agree with
//     it and the Mcp-Method header to name the method, or the answer is
//     CodeHeaderMismatch (-32020) before the message is dispatched.
//   - The header check runs before the body is dispatched (StreamableHTTPHandler.
//     validateProtocolVersion), and it only passes unknown versions that sort at or
//     above 2026-07-28. An unknown version that sorts below it — the versioning
//     spec's own "1900-01-01" example — is refused there with a plain-text 400.
//     Hence the version used here: unknown to this SDK AND newer than the newest
//     version it knows.
//
// v1.9.1 DOES support "2026-07-28", so it is not an example of an unsupported
// version: that same request with agreeing headers answers 200.
func TestUnsupportedProtocolVersionInMetaIsRefused(t *testing.T) {
	const unsupported = "2027-01-01"
	fixture := newFixture(t)

	body := `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{"_meta":{"io.modelcontextprotocol/protocolVersion":"` +
		unsupported + `","io.modelcontextprotocol/clientCapabilities":{}}}}`
	rec := postRaw(t, fixture.handler, ownerCaller, body, map[string]string{
		"Mcp-Protocol-Version": unsupported,
		"Mcp-Method":           "tools/list",
	})

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("POST /mcp con protocolVersion %q = %d, se espera 400 (cuerpo: %q)", unsupported, rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Content-Type"); got != "application/json" {
		t.Fatalf("Content-Type = %q, se espera application/json: el rechazo es JSON-RPC, no texto plano", got)
	}

	var response rpcResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
		t.Fatalf("la respuesta no es un mensaje JSON-RPC: %v (cuerpo: %s)", err, rec.Body.String())
	}
	if response.Error == nil {
		t.Fatalf("se espera error JSON-RPC, result: %s", response.Result)
	}
	if response.Error.Code != -32022 {
		t.Fatalf("code = %d, se espera -32022 (CodeUnsupportedProtocolVersion): %s", response.Error.Code, rec.Body.String())
	}
	if got := response.Error.Message; got != "unsupported protocol version" {
		t.Fatalf("message = %q, se espera %q", got, "unsupported protocol version")
	}

	var data struct {
		Requested string   `json:"requested"`
		Supported []string `json:"supported"`
	}
	if err := json.Unmarshal(response.Error.Data, &data); err != nil {
		t.Fatalf("error.data ilegible: %v (%s)", err, response.Error.Data)
	}
	if data.Requested != unsupported {
		t.Fatalf("data.requested = %q, se espera %q", data.Requested, unsupported)
	}
	if len(data.Supported) == 0 {
		t.Fatal("data.supported está vacío: la respuesta debe anunciar qué versión sí se negocia")
	}
	if contains(data.Supported, unsupported) {
		t.Fatalf("data.supported = %v, no debe incluir la versión rechazada %q", data.Supported, unsupported)
	}
}
