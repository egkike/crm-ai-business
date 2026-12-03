package mcp_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/egkike/crm-ai-business/internal/application/usecase"
	"github.com/egkike/crm-ai-business/internal/auth"
)

// TestRegisterClientLoopOverHTTP pins the transport half of the F1 conversational
// loop: an unknown sender is told it is unknown, registers through the anonymous
// seam over the real HTTP surface, and the very next tool call resolves as a
// client — the identity chain of PRD §3.8 closes end to end.
func TestRegisterClientLoopOverHTTP(t *testing.T) {
	fixture := newFixture(t)
	const sender = "+5491100077777"

	// 1. Unknown sender: the gateway learns it must register.
	refusal := callTool(t, fixture.handler, sender, sampleClientToolName, `{}`)
	if refusal.Error == nil || refusal.Error.Code != -32000 {
		t.Fatalf("antes del registro se espera -32000, got %+v", refusal.Error)
	}
	if got := refusal.dataCode(t); got != string(auth.CodeUnknownCaller) {
		t.Fatalf("data.code = %q, se espera %q", got, auth.CodeUnknownCaller)
	}

	// 2. The sender can discover the registration seam even while unknown.
	if names := listTools(t, fixture.handler, sender); !contains(names, "register_client") {
		t.Fatalf("tools/list del desconocido = %v, se espera register_client", names)
	}

	// 3. Registration through the anonymous seam.
	registered := callTool(t, fixture.handler, sender, "register_client", `{"display_name":"Ana Pérez"}`)
	if registered.Error != nil {
		t.Fatalf("register_client = %+v, se espera éxito", registered.Error)
	}

	var output struct {
		ClientID    string `json:"client_id"`
		DisplayName string `json:"display_name"`
		Created     bool   `json:"created"`
	}
	decodeStructured(t, registered, &output)
	if !output.Created {
		t.Fatalf("created = false, se espera true en el primer registro")
	}
	if output.ClientID == "" {
		t.Fatal("client_id vacío: el contrato pide el UUID interno")
	}
	if output.DisplayName != "Ana Pérez" {
		t.Fatalf("display_name = %q, se espera el nombre enviado", output.DisplayName)
	}

	// 4. The sender now resolves as a client and reaches the client tool.
	after := callTool(t, fixture.handler, sender, sampleClientToolName, `{}`)
	if after.Error != nil {
		t.Fatalf("después del registro se espera éxito, error: %+v", after.Error)
	}
	if names := listTools(t, fixture.handler, sender); !contains(names, sampleClientToolName) {
		t.Fatalf("tools/list del cliente = %v, se espera %q", names, sampleClientToolName)
	}
}

// TestRegisterClientIsIdempotent pins RF3's retry contract at the transport
// level: repeating the call answers created=false instead of failing or
// duplicating, and the caller-id travels verbatim (no trimming).
func TestRegisterClientIsIdempotent(t *testing.T) {
	fixture := newFixture(t)
	const sender = "cliente@ejemplo.com"

	first := callTool(t, fixture.handler, sender, "register_client", `{"display_name":"Ana"}`)
	if first.Error != nil {
		t.Fatalf("primer registro = %+v", first.Error)
	}
	second := callTool(t, fixture.handler, sender, "register_client", `{"display_name":"Ana"}`)
	if second.Error != nil {
		t.Fatalf("segundo registro = %+v", second.Error)
	}
	if createdOf(t, second) {
		t.Fatal("created = true en el segundo registro; el reintento no debe duplicar")
	}

	calls := fixture.register.recordedCalls()
	if len(calls) != 2 {
		t.Fatalf("llamadas al caso de uso = %d, se esperan 2", len(calls))
	}
	for _, call := range calls {
		if call.CallerID != sender {
			t.Fatalf("caller-id entregado = %q, se espera %q verbatim", call.CallerID, sender)
		}
	}
}

// TestRegisterClientWithoutArguments pins the optional argument: the tool runs
// and lets the use case decide the default name.
func TestRegisterClientWithoutArguments(t *testing.T) {
	fixture := newFixture(t)
	const sender = "+5491100066666"

	for _, arguments := range []string{"", `{}`, `null`} {
		t.Run("args="+arguments, func(t *testing.T) {
			response := callTool(t, fixture.handler, sender, "register_client", arguments)
			if response.Error != nil {
				t.Fatalf("register_client = %+v, se espera éxito", response.Error)
			}
		})
	}

	for _, call := range fixture.register.recordedCalls() {
		if call.DisplayName != "" {
			t.Fatalf("display_name = %q, se espera vacío para que el caso de uso aplique el default", call.DisplayName)
		}
	}
}

// TestRegisterClientRejectsInjectedArguments pins the input schema of the
// anonymous seam: the only accepted key is display_name. A role-ish key is
// REFUSED, not ignored — ignoring it would let a caller believe a role or
// identifier was accepted (PRD §3.8 anti-injection), and the use case must never
// see the attempt.
func TestRegisterClientRejectsInjectedArguments(t *testing.T) {
	cases := []struct {
		name      string
		arguments string
	}{
		{name: "rol", arguments: `{"display_name":"Ana","role":"owner"}`},
		{name: "identificador ajeno", arguments: `{"client_id":"33333333-3333-4333-8333-333333333333"}`},
		{name: "modo admin", arguments: `{"mode":"admin"}`},
		{name: "display_name no textual", arguments: `{"display_name":42}`},
		{name: "display_name demasiado largo", arguments: `{"display_name":"` + strings.Repeat("a", 121) + `"}`},
		{name: "argumentos que no son objeto", arguments: `["role"]`},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			fixture := newFixture(t)

			response := callTool(t, fixture.handler, "+5491100055555", "register_client", testCase.arguments)

			if response.Error == nil {
				t.Fatalf("se espera error JSON-RPC, result: %s", response.Result)
			}
			if response.Error.Code != -32602 {
				t.Fatalf("code = %d, se espera -32602", response.Error.Code)
			}
			if got := response.dataCode(t); got != "invalid_arguments" {
				t.Fatalf("data.code = %q, se espera invalid_arguments", got)
			}
			if calls := fixture.register.recordedCalls(); len(calls) != 0 {
				t.Fatalf("el caso de uso se ejecutó pese a los argumentos inválidos: %+v", calls)
			}
		})
	}
}

// TestRegisterClientSemanticErrorIsMapped pins the -32002 class: a business
// rejection keeps the Spanish message the use case phrased and its code, and
// nothing is retried or rewritten on the way out.
func TestRegisterClientSemanticErrorIsMapped(t *testing.T) {
	fixture := newFixture(t)
	fixture.register.setFailure(usecase.ErrIdentifierTaken)

	response := callTool(t, fixture.handler, "+5491100044444", "register_client", `{}`)

	if response.Error == nil {
		t.Fatalf("se espera error JSON-RPC, result: %s", response.Result)
	}
	if response.Error.Code != -32002 {
		t.Fatalf("code = %d, se espera -32002", response.Error.Code)
	}
	if want := "ya existe un cliente con ese dato. Contactá al negocio."; response.Error.Message != want {
		t.Fatalf("message = %q, se espera %q", response.Error.Message, want)
	}
	if got := response.dataCode(t); got != string(usecase.CodeIdentifierTaken) {
		t.Fatalf("data.code = %q, se espera %q", got, usecase.CodeIdentifierTaken)
	}
}

// TestRegisterClientInternalErrorIsCollapsed pins AGENTS.md boundary contract 2
// on the registration path: a driver failure inside the use case reaches the wire
// as the generic Spanish message, and the fake driver text is nowhere in the
// payload.
func TestRegisterClientInternalErrorIsCollapsed(t *testing.T) {
	fixture := newFixture(t)
	fixture.register.setFailure(errFakeDriver)

	response := callTool(t, fixture.handler, "+5491100033333", "register_client", `{}`)

	if response.Error == nil {
		t.Fatalf("se espera error JSON-RPC, result: %s", response.Result)
	}
	if response.Error.Code != -32603 {
		t.Fatalf("code = %d, se espera -32603", response.Error.Code)
	}
	if want := "error interno del servidor"; response.Error.Message != want {
		t.Fatalf("message = %q, se espera %q", response.Error.Message, want)
	}
	assertNoInternals(t, response)
	if got := response.dataCode(t); got != "" {
		t.Fatalf("data.code = %q, se espera vacío en un error interno", got)
	}
}

// TestRegisterClientWithoutCallerIDIsRejected pins that the anonymous seam is not
// an identity bypass: with no X-Caller-Id there is no identifier to register and
// the call fails closed with RF2's -32000.
func TestRegisterClientWithoutCallerIDIsRejected(t *testing.T) {
	fixture := newFixture(t)

	response := callTool(t, fixture.handler, "", "register_client", `{"display_name":"Ana"}`)

	if response.Error == nil {
		t.Fatalf("se espera error JSON-RPC, result: %s", response.Result)
	}
	if response.Error.Code != -32000 {
		t.Fatalf("code = %d, se espera -32000", response.Error.Code)
	}
	if got := response.dataCode(t); got != string(auth.CodeMissingCallerID) {
		t.Fatalf("data.code = %q, se espera %q", got, auth.CodeMissingCallerID)
	}
	if calls := fixture.register.recordedCalls(); len(calls) != 0 {
		t.Fatalf("el caso de uso se ejecutó sin identidad: %+v", calls)
	}
}

// TestRegisterClientDeclaresNoRoleInput pins the anti-injection invariant at the
// schema level: the announced input schema has exactly one property and forbids
// additional ones, so a client cannot even construct a call carrying a role.
func TestRegisterClientDeclaresNoRoleInput(t *testing.T) {
	fixture := newFixture(t)

	_, response := post(t, fixture.handler, ownerCaller, `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`)
	if response.Error != nil {
		t.Fatalf("tools/list falló: %+v", response.Error)
	}

	var listed struct {
		Tools []struct {
			Name        string `json:"name"`
			InputSchema struct {
				Type                 string                     `json:"type"`
				Properties           map[string]json.RawMessage `json:"properties"`
				AdditionalProperties bool                       `json:"additionalProperties"`
			} `json:"inputSchema"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(response.Result, &listed); err != nil {
		t.Fatalf("tools/list ilegible: %v", err)
	}

	var found bool
	for _, tool := range listed.Tools {
		if tool.Name != "register_client" {
			continue
		}
		found = true
		if tool.InputSchema.Type != "object" {
			t.Fatalf("inputSchema.type = %q, se espera object", tool.InputSchema.Type)
		}
		if tool.InputSchema.AdditionalProperties {
			t.Fatal("inputSchema.additionalProperties debe ser false")
		}
		// The seam accepts the sender's OWN description — its name and, since T7, the
		// address it shared (RF10) — and nothing else. The exact key set is pinned so
		// a future field cannot appear without this contract being rewritten on
		// purpose: no role, no client_id, no verified flag.
		want := map[string]bool{"display_name": true, "address": true, "lat": true, "lng": true}
		if len(tool.InputSchema.Properties) != len(want) {
			t.Fatalf("inputSchema acepta %d propiedades (%v), se esperan exactamente %d",
				len(tool.InputSchema.Properties), tool.InputSchema.Properties, len(want))
		}
		for property := range want {
			if _, ok := tool.InputSchema.Properties[property]; !ok {
				t.Fatalf("inputSchema.properties = %v, falta %q", tool.InputSchema.Properties, property)
			}
		}
		if _, ok := tool.InputSchema.Properties["role"]; ok {
			t.Fatal("inputSchema no puede declarar un rol: la identidad nunca es un argumento")
		}
	}
	if !found {
		t.Fatal("register_client no aparece en tools/list")
	}
}

// createdOf decodes created from a tools/call result.
func createdOf(t *testing.T, response rpcResponse) bool {
	t.Helper()

	var output struct {
		Created bool `json:"created"`
	}
	decodeStructured(t, response, &output)
	return output.Created
}

// decodeStructured decodes the structuredContent of a tools/call result into
// target. Going through structuredContent (instead of the raw result) is what
// makes the assertion meaningful: decoding the envelope into a payload struct
// would silently succeed with zero values.
func decodeStructured(t *testing.T, response rpcResponse, target any) {
	t.Helper()

	var shaped callToolResult
	if err := json.Unmarshal(response.Result, &shaped); err != nil {
		t.Fatalf("result ilegible: %v (%s)", err, response.Result)
	}
	if shaped.IsError {
		t.Fatalf("la llamada respondió isError: %+v", shaped.Content)
	}
	if len(shaped.StructuredContent) == 0 {
		t.Fatalf("la llamada no trae structuredContent: %s", response.Result)
	}
	if err := json.Unmarshal(shaped.StructuredContent, target); err != nil {
		t.Fatalf("structuredContent ilegible: %v (%s)", err, shaped.StructuredContent)
	}
}

// TestRegisterClientStoresTheClientsOwnAddress pins the T7 half of the anonymous
// seam: the sender may describe where it lives, and the tool stores it on the row
// the registration resolved — the fact the appointment pre-fill reads later.
//
// The identity is still the X-Caller-Id header, never an argument: the address is
// the caller's own SELF-DESCRIPTION, and it grants nothing.
func TestRegisterClientStoresTheClientsOwnAddress(t *testing.T) {
	fixture := newAddressFixture(t)
	const sender = "+5491100022222"

	response := callTool(t, fixture.handler, sender, "register_client",
		`{"display_name":"Ana","address":"Av. Siempreviva 742","lat":-34.6037,"lng":-58.3816}`)
	if response.Error != nil {
		t.Fatalf("register_client = %+v, se espera éxito", response.Error)
	}
	if !createdOf(t, response) {
		t.Fatal("created = false, se espera true en el primer registro")
	}

	place, found := fixture.clients.placeOf(sender)
	if !found {
		t.Fatal("la dirección no se guardó: el cliente no tiene lugar")
	}
	if place.Address != "Av. Siempreviva 742" {
		t.Fatalf("dirección = %q, se espera la enviada", place.Address)
	}
	if place.Lat == nil || place.Lng == nil || *place.Lat != -34.6037 || *place.Lng != -58.3816 {
		t.Fatalf("coordenadas = (%v, %v), se esperan las enviadas", place.Lat, place.Lng)
	}
}

// TestRegisterClientWithoutAddressStoresNoPlace pins the optional contract: the tool
// is the F1 tool when the sender says nothing about where it lives, and a client that
// never shared a place keeps none (never a place at 0,0).
func TestRegisterClientWithoutAddressStoresNoPlace(t *testing.T) {
	fixture := newAddressFixture(t)
	const sender = "+5491100023333"

	response := callTool(t, fixture.handler, sender, "register_client", `{"display_name":"Ana"}`)
	if response.Error != nil {
		t.Fatalf("register_client = %+v, se espera éxito", response.Error)
	}
	if _, found := fixture.clients.placeOf(sender); found {
		t.Fatal("se guardó una dirección que el cliente no envió")
	}
}

// TestRegisterClientRejectsAnInvalidAddressAndCreatesNothing pins the fail-closed
// half: a malformed or partial coordinate, coordinates without an address, or a
// blank address rejects the WHOLE registration with the application's Spanish
// semantic error, and no client row is created.
//
// The out-of-range coordinates live in
// TestRegisterClientRejectsOutOfRangeCoordinatesAsProtocolErrors: those are the
// protocol's business since the decoder applies the bounds the schema advertises
// (advisory R3-004, review-4752ce9307f33209).
func TestRegisterClientRejectsAnInvalidAddressAndCreatesNothing(t *testing.T) {
	cases := []struct {
		name      string
		arguments string
	}{
		{name: "coordenada sola", arguments: `{"address":"Av. Siempreviva 742","lat":-34.6037}`},
		{name: "coordenadas sin dirección", arguments: `{"lat":-34.6037,"lng":-58.3816}`},
		{name: "dirección vacía", arguments: `{"address":"   "}`},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			fixture := newAddressFixture(t)

			response := callTool(t, fixture.handler, "+5491100024444", "register_client", testCase.arguments)
			if response.Error == nil {
				t.Fatalf("se espera un rechazo, result: %s", response.Result)
			}
			if response.Error.Code != -32002 {
				t.Fatalf("code = %d, se espera -32002 (rechazo de negocio)", response.Error.Code)
			}
			if got := response.dataCode(t); got != string(usecase.CodeInvalidClientAddress) {
				t.Fatalf("data.code = %q, se espera %q", got, usecase.CodeInvalidClientAddress)
			}
			if rows := fixture.clients.rows(); len(rows) != 0 {
				t.Fatalf("se crearon %d clientes pese al rechazo: %+v", len(rows), rows)
			}
		})
	}
}

// TestRegisterClientRejectsMalformedCoordinateTypes pins the protocol boundary: a
// coordinate that is not a number never reaches the application layer, where it would
// be read as "no coordinate at all".
func TestRegisterClientRejectsMalformedCoordinateTypes(t *testing.T) {
	cases := map[string]string{
		"lat textual":        `{"address":"Av. Siempreviva 742","lat":"-34.6037","lng":-58.3816}`,
		"lng booleana":       `{"address":"Av. Siempreviva 742","lat":-34.6037,"lng":true}`,
		"address no textual": `{"address":742}`,
	}

	for name, arguments := range cases {
		t.Run(name, func(t *testing.T) {
			fixture := newAddressFixture(t)

			response := callTool(t, fixture.handler, "+5491100025555", "register_client", arguments)
			if response.Error == nil {
				t.Fatalf("se espera un error JSON-RPC, result: %s", response.Result)
			}
			if response.Error.Code != -32602 {
				t.Fatalf("code = %d, se espera -32602", response.Error.Code)
			}
			if got := response.dataCode(t); got != "invalid_arguments" {
				t.Fatalf("data.code = %q, se espera invalid_arguments", got)
			}
			if rows := fixture.clients.rows(); len(rows) != 0 {
				t.Fatalf("se crearon %d clientes pese al rechazo: %+v", len(rows), rows)
			}
		})
	}
}

// TestRegisterClientRejectsOutOfRangeCoordinatesAsProtocolErrors pins advisory
// R3-004 (review-4752ce9307f33209): the input schema advertises minimum/maximum for
// lat and lng, so an out-of-range coordinate is a PROTOCOL error at the decode layer
// (-32602 invalid_arguments) and never reaches the use case, where it used to be
// answered as the business rejection -32002 invalid_client_address.
//
// The two layers now agree instead of diverging: the schema and the decoder apply the
// same bounds, and usecase.ClientAddress.Validate keeps the pair/address rules.
func TestRegisterClientRejectsOutOfRangeCoordinatesAsProtocolErrors(t *testing.T) {
	cases := []struct {
		name      string
		arguments string
		property  string
	}{
		{name: "latitud por encima del máximo", arguments: `{"address":"Av. Siempreviva 742","lat":90.0001,"lng":-58.3816}`, property: "lat"},
		{name: "latitud por debajo del mínimo", arguments: `{"address":"Av. Siempreviva 742","lat":-90.0001,"lng":-58.3816}`, property: "lat"},
		{name: "longitud por encima del máximo", arguments: `{"address":"Av. Siempreviva 742","lat":-34.6037,"lng":180.0001}`, property: "lng"},
		{name: "longitud por debajo del mínimo", arguments: `{"address":"Av. Siempreviva 742","lat":-34.6037,"lng":-180.0001}`, property: "lng"},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			fixture := newAddressFixture(t)

			response := callTool(t, fixture.handler, "+5491100026666", "register_client", testCase.arguments)
			if response.Error == nil {
				t.Fatalf("se espera un error de protocolo, result: %s", response.Result)
			}
			if response.Error.Code != -32602 {
				t.Fatalf("code = %d, se espera -32602 (el schema publicado declara los límites)", response.Error.Code)
			}
			if got := response.dataCode(t); got != "invalid_arguments" {
				t.Fatalf("data.code = %q, se espera invalid_arguments", got)
			}
			if !strings.Contains(response.Error.Message, testCase.property) {
				t.Fatalf("message = %q, se espera que nombre %q", response.Error.Message, testCase.property)
			}
			if rows := fixture.clients.rows(); len(rows) != 0 {
				t.Fatalf("se crearon %d clientes con una coordenada fuera de rango: %+v", len(rows), rows)
			}
		})
	}
}

// TestRegisterClientAcceptsTheCoordinateBoundaries pins the inclusive edges of that
// bound: -90/90 and -180/180 are valid coordinates (the extremes of the range), so a
// registration carrying them must still be admitted AND still store the place. Without
// this half, a decoder that refused everything would pass the rejection test.
func TestRegisterClientAcceptsTheCoordinateBoundaries(t *testing.T) {
	cases := []struct {
		name      string
		sender    string
		arguments string
		lat, lng  float64
	}{
		{name: "mínimos", sender: "+5491100027771", arguments: `{"address":"Av. Siempreviva 742","lat":-90,"lng":-180}`, lat: -90, lng: -180},
		{name: "máximos", sender: "+5491100027772", arguments: `{"address":"Av. Siempreviva 742","lat":90,"lng":180}`, lat: 90, lng: 180},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			fixture := newAddressFixture(t)

			response := callTool(t, fixture.handler, testCase.sender, "register_client", testCase.arguments)
			if response.Error != nil {
				t.Fatalf("register_client = %+v, se espera éxito en el borde del rango", response.Error)
			}
			if !createdOf(t, response) {
				t.Fatal("created = false, se espera true en el primer registro")
			}

			place, found := fixture.clients.placeOf(testCase.sender)
			if !found {
				t.Fatal("la dirección no se guardó en el borde del rango")
			}
			if place.Lat == nil || place.Lng == nil || *place.Lat != testCase.lat || *place.Lng != testCase.lng {
				t.Fatalf("coordenadas = (%v, %v), se esperaban (%v, %v)", place.Lat, place.Lng, testCase.lat, testCase.lng)
			}
		})
	}
}

// TestRegisterClientSchemaDeclaresTheBoundsTheDecoderEnforces pins advisory R3-004's
// "one statement, not two": the bounds published in the input schema and the bounds
// the decoder applies are the same four numbers. A change to either side alone breaks
// this test, which is the point — an advertised bound that the wire never enforced was
// exactly the defect.
func TestRegisterClientSchemaDeclaresTheBoundsTheDecoderEnforces(t *testing.T) {
	fixture := newAddressFixture(t)

	_, response := post(t, fixture.handler, ownerCaller, `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`)
	if response.Error != nil {
		t.Fatalf("tools/list falló: %+v", response.Error)
	}

	var listed struct {
		Tools []struct {
			Name        string `json:"name"`
			InputSchema struct {
				Properties map[string]struct {
					Minimum *float64 `json:"minimum"`
					Maximum *float64 `json:"maximum"`
				} `json:"properties"`
			} `json:"inputSchema"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(response.Result, &listed); err != nil {
		t.Fatalf("tools/list ilegible: %v", err)
	}

	want := map[string][2]float64{"lat": {-90, 90}, "lng": {-180, 180}}
	for _, tool := range listed.Tools {
		if tool.Name != "register_client" {
			continue
		}
		for property, bounds := range want {
			declared, ok := tool.InputSchema.Properties[property]
			if !ok {
				t.Fatalf("inputSchema no declara %q", property)
			}
			if declared.Minimum == nil || declared.Maximum == nil {
				t.Fatalf("%s no declara minimum/maximum: %+v", property, declared)
			}
			if *declared.Minimum != bounds[0] || *declared.Maximum != bounds[1] {
				t.Fatalf("%s declara %v..%v, se esperaba %v..%v", property, *declared.Minimum, *declared.Maximum, bounds[0], bounds[1])
			}
		}
		return
	}
	t.Fatal("register_client no aparece en tools/list")
}
