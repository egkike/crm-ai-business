# Demo reproducible — el ciclo de valor de F1

> Guion verificable de lo que la fase 1 entrega: un contacto de cliente se convierte
> en un ticket auditado que el equipo atiende, con el catálogo respondiendo por
> **contenido**, no por coincidencia de nombres.
>
> Todo se ejecuta contra el binario real; no hay mocks en el camino.

## 0. Preparación

```bash
# base de datos de la demo (fuera del repo)
export MCP_DB_PATH="$(mktemp -d)/demo.db"
export MCP_REGISTRATION_RATE_LIMIT=10
# Optional: the in-process scheduler cadence (Go duration, fail-closed on invalid values).
# Unset means the 60s default. The scheduler only inserts rows in `alerts`; Hermes delivers.
export MCP_SCHEDULER_TICK=60s

# compilar y arrancar
go build -o /tmp/crm-ai-business ./cmd/server
/tmp/crm-ai-business &
```

Comprobación de arranque:

```bash
curl -s 127.0.0.1:3001/healthz          # {"status":"ok"}
curl -s -o /dev/null -w '%{http_code}\n' 127.0.0.1:3001/mcp   # 405 (POST-only)
```

Las llamadas MCP son JSON-RPC por POST a `/mcp` con el header de identidad:

```bash
mcp() { # mcp <caller-id> <json-rpc>
  curl -s 127.0.0.1:3001/mcp \
    -H "Content-Type: application/json" \
    -H "X-Caller-Id: $1" \
    -d "$2"
}
```

## 1. Un desconocido escribe → no se le reconoce

```bash
mcp "+5491100000001" '{"jsonrpc":"2.0","id":1,"method":"tools/list"}'
```

Esperado: error `-32000` con «no te reconozco. Por favor regístrate primero.»
y `data.code = "unknown_caller"`. **Nada se ejecuta** antes de resolver la identidad.

## 2. Se registra (el loop del gateway)

```bash
mcp "+5491100000001" '{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"register_client","arguments":{"display_name":"Ana"}}}'
```

Esperado: `created: true`, el UUID interno del cliente y el nombre guardado.
El mismo request repetido responde `created: false` (admisión idempotente).

Ahora la identidad resuelve:

```bash
mcp "+5491100000001" '{"jsonrpc":"2.0","id":3,"method":"tools/list"}'
```

Esperado: solo las herramientas del rol cliente — `search_catalog`, `create_ticket`,
`list_my_tickets`, `add_ticket_note` (+ `register_client`).

## 3. El catálogo responde por el problema, no por el nombre

Primero el equipo carga un servicio con conocimiento (rol `owner` sembrado por el
operador; en la demo se carga por SQL directo con el mismo DDL del servidor):

```bash
sqlite3 "$MCP_DB_PATH" <<'SQL'
INSERT INTO catalog_items (id, kind, name, description, use_cases, limitations, price_cents, is_active, created_at, updated_at)
VALUES ('11111111-1111-4111-8111-111111111111', 'servicio', 'Visita técnica',
        'Asistencia en el domicilio del cliente', 
        'reparación de heladeras y freezer que no enfría; instalación de equipos nuevos',
        'no cubre equipos en garantía del fabricante', 1500000, 1, datetime('now'), datetime('now'));
SQL
```

El cliente **no nombra el servicio** — describe el síntoma:

```bash
mcp "+5491100000001" '{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"search_catalog","arguments":{"query":"se me congela el freezer"}}}'
```

Esperado: la «Visita técnica» en los resultados, con sus `use_cases` y `limitations`
en el payload — el agente puede explicar qué resuelve y qué no.

## 4. El contacto se convierte en ticket auditado

```bash
mcp "+5491100000001" '{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"create_ticket","arguments":{"motive":"se me congela el freezer, necesito una visita"}}}'
```

Esperado: el ticket en estado `nuevo`, con su evento de apertura (actor, tipo,
timestamp) y el motivo **con los teléfonos enmascarados** si el cliente escribió uno.

## 5. El equipo lo atiende

Un interno (`staff`, sembrado por el operador) ve el ticket y lo transiciona:

```bash
mcp "+5491100000010" '{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"list_tickets","arguments":{}}}'
mcp "+5491100000010" '{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"transition_ticket","arguments":{"ticket_id":"<id>","state":"atendido"}}}'
```

Esperado: la transición devuelve el ticket en `atendido` y un evento nuevo con
`from: nuevo`, `to: atendido` y el actor interno. Releer el ticket muestra la
historia completa: quién, cuándo, desde y hacia qué estado.

## 6. El cliente vuelve sobre lo mismo (re-engagement)

```bash
mcp "+5491100000001" '{"jsonrpc":"2.0","id":8,"method":"tools/call","params":{"name":"add_ticket_note","arguments":{"ticket_id":"<id>","text":"sigue igual, ¿pueden venir mañana?"}}}'
```

Esperado: la nota se agrega como **evento del ticket existente** — no se crea un
ticket nuevo. Un ticket cerrado rechaza la nota con un mensaje semántico.

## 7. Lo que esta demo prueba

| Afirmación del PRD | Dónde se ve |
|---|---|
| RF1 transporte loopback POST-only | paso 0 (`405` en GET) |
| RF2 identidad por emisor + `tools/list` por rol | pasos 1 y 2 |
| RF3 registro por canal, idempotente, sin duplicar | paso 2 |
| RF4 catálogo con conocimiento del agente (v1.11) | paso 3 |
| RF5 ticket por contacto, eventos auditados, re-engagement | pasos 4 y 6 |
| S5 transición por staff con historia | paso 5 |
| Techo de escala declarado y validado | `go test -run TestScaleCeiling ./internal/db/` |

## Notas de honestidad

- El canal **e-mail** no está incluido: sigue **pendiente de verificación** contra el
  gateway real (ver `docs/pairing.md` §3).
- El alta de catálogo por panel llega en F4; en F1 el equipo la hace por herramientas
  MCP (`owner`/`admin`) o, en la demo, por SQL con el DDL canónico.
- Este guion no reemplaza la suite: es la narración de lo que la suite ya pinea.

---

## Demo F2 — el workflow configurable end-to-end

> La fase 2 reemplaza lo que la fase 1 tenía fijo: el dueño define por conversación los
> tipos, estados, transiciones y reglas, y el motor los ejecuta. Este guion recorre el
> ciclo completo **por el mismo `/mcp` que usa Hermes** — cada llamada de abajo es la que
> el agente hace por chat. Las secciones §0–§7 de arriba siguen siendo la demo de F1.
>
> La preparación es la de §0 (binario levantado y helper `mcp()`), más las cuentas del
> equipo sembradas por SQL con el DDL canónico — igual que en §3, porque
> `setup --create-owner` llega en F4.

### 0. Las cuentas de la demo

```bash
sqlite3 "$MCP_DB_PATH" <<'SQL'
INSERT INTO accounts (id, phone, email, role, display_name) VALUES
  ('00000000-0000-4000-8000-000000000001', '+5491100000000', 'owner@demo.local', 'owner', 'Dueño Demo'),
  ('00000000-0000-4000-8000-000000000002', '+5491155500002', 'santi@demo.local', 'staff', 'Santi Staff');
SQL

# el cliente entra por el loop público de §2
mcp "+5491155500001" '{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"register_client","arguments":{"display_name":"Ana Demo"}}}'
```

### 1. Una config inválida se rechaza íntegra

`save_workflow_config` recibe la config **completa**; una transición hacia un estado que
no existe rechaza la config entera:

```bash
mcp "+5491100000000" '{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"save_workflow_config","arguments":{
  "ticket_type":"demo-dod","default_area":"Ventas DoD","initial_state":"nuevo",
  "states":[{"name":"nuevo","on_enter_alert":true},{"name":"resuelto"}],
  "transitions":[{"from":"nuevo","to":"fantasma","min_role":"staff","round_robin":true}]}}}'
```

Salida real (2026-11-30):

```json
{"jsonrpc":"2.0","id":2,"error":{"code":-32002,
  "message":"el estado de destino 'fantasma' no existe en el workflow.",
  "data":{"code":"invalid_workflow_transition"}}}
```

Y nada quedó parcialmente escrito — el tipo no existe después del rechazo:

```bash
mcp "+5491100000000" '{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"get_workflow_config","arguments":{"ticket_type":"demo-dod"}}}'
```

Esperado: `-32002` con `data.code = "unknown_ticket_type"`. El error es semántico y en
español: lo lee el dueño, no un log.

### 2. El área y su staff (RF7)

```bash
mcp "+5491100000000" '{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"create_area","arguments":{"name":"Ventas DoD"}}}'
```

Salida real: `{"id":"e96fb0cc-85ac-4f9c-9efe-6c7288706538","name":"Ventas DoD","members":[]}`

```bash
mcp "+5491100000000" '{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"assign_area_staff","arguments":{"area":"Ventas DoD","account_id":"00000000-0000-4000-8000-000000000002"}}}'
```

Esperado: el área con `members: [{"account_id":"…0002","name":"Santi Staff"}]`. El área
se direcciona **por nombre** (así la nombra el dueño en el chat); la persona viaja por su
UUID interno. Repetir `create_area` no duplica: es idempotente por nombre.

### 3. La config válida (RF6)

```bash
mcp "+5491100000000" '{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"save_workflow_config","arguments":{
  "ticket_type":"demo-dod","default_area":"Ventas DoD","initial_state":"nuevo",
  "states":[{"name":"nuevo","on_enter_alert":true},{"name":"resuelto"}],
  "transitions":[{"from":"nuevo","to":"resuelto","min_role":"staff","round_robin":true}]}}}'
```

Salida real (compactada):

```json
{"ticket_type":"demo-dod","default_area":"Ventas DoD","initial_state":"nuevo",
 "states":[{"name":"nuevo","deadline_hours":null,"on_enter_alert":true,"on_exit_alert":false},
           {"name":"resuelto","deadline_hours":null,"on_enter_alert":false,"on_exit_alert":false}],
 "transitions":[{"from":"nuevo","to":"resuelto","min_role":"staff","round_robin":true}],
 "created":true}
```

`get_workflow_config` la devuelve idéntica (`created: false`): lo guardado es exactamente lo
que el motor va a ejecutar.

### 4. El cliente abre un ticket y nace en el estado configurado

```bash
mcp "+5491155500001" '{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"create_ticket","arguments":{"motive":"quiere ver una demo del producto","ticket_type":"demo-dod"}}}'
```

Esperado: el ticket en `nuevo` (el `initial_state` de la config, no un estado cableado en el
código), con el `area_id` del área por defecto y su evento `creado` con actor y timestamp.
La respuesta trae el `id` del ticket: es el valor que los pasos de §5 usan donde dice `<id>`
(en la corrida real de esta demo: `b8909690-6841-4fc0-bbbe-a9b6efa2a743`).

### 5. Las transiciones respetan el rol declarado

```bash
# el cliente no transiciona: doble capa — la tool no aparece en su tools/list, y si se la llama igual, el RBAC re-assertado en el use case la rechaza (-32000, data.code = "role_not_allowed": lo produce el use case, no la mera lista filtrada)
mcp "+5491155500001" '{"jsonrpc":"2.0","id":8,"method":"tools/call","params":{"name":"transition_ticket","arguments":{"ticket_id":"<id>","state":"resuelto"}}}'
# → -32000, data.code = "role_not_allowed"

# el dueño la ejecuta: la transición está declarada y su rol alcanza el mínimo
mcp "+5491100000000" '{"jsonrpc":"2.0","id":9,"method":"tools/call","params":{"name":"transition_ticket","arguments":{"ticket_id":"<id>","state":"resuelto"}}}'
# → aplicada; 'resuelto' es terminal en esta config, así que closed_at queda seteado

# una transición que la config no declara no existe, aunque los dos estados existan
mcp "+5491100000000" '{"jsonrpc":"2.0","id":10,"method":"tools/call","params":{"name":"transition_ticket","arguments":{"ticket_id":"<id>","state":"nuevo"}}}'
```

Salida real de la última:

```json
{"jsonrpc":"2.0","id":10,"error":{"code":-32002,
  "message":"no se puede pasar el ticket del estado 'resuelto' al 'nuevo': esa transición no está declarada en el workflow del tipo 'demo-dod'."}}
```

El `closed_at` no lo decidió el código: lo decidió que `resuelto` sea estado final en la
config (en la corrida real, `2026-11-30T22:45:04.487Z`).

### 6. La visibilidad es por área y por rol (RF8)

```bash
# el staff del área ve el ticket de su área, incluido el ya cerrado
mcp "+5491155500002" '{"jsonrpc":"2.0","id":11,"method":"tools/call","params":{"name":"list_tickets","arguments":{"include_closed":true}}}'
# por defecto la lista muestra lo abierto: el cerrado no aparece
mcp "+5491155500002" '{"jsonrpc":"2.0","id":12,"method":"tools/call","params":{"name":"list_tickets","arguments":{}}}'
# el cliente no ve la cola interna
mcp "+5491155500001" '{"jsonrpc":"2.0","id":13,"method":"tools/call","params":{"name":"list_tickets","arguments":{}}}'
```

Esperado: el staff del área ve el ticket de su área —propio o pendiente en la cola del
área— con `include_closed:true`; no aparece en la lista por defecto; y la llamada del
cliente se rechaza con `-32000` (`role_not_allowed`). La regla de RF8 la aplica el caso de
uso y la re-aplica el SQL: no hay argumento de wire que ensanche la vista.

### 7. Las alertas son filas pendientes, no mensajes (RF11 esqueleto)

```bash
mcp "+5491100000000" '{"jsonrpc":"2.0","id":14,"method":"tools/call","params":{"name":"get_pending_alerts","arguments":{}}}'
```

Salida real (compactada): una alerta `nuevo-ticket` pendiente, dirigida al área del ticket:

```json
{"alerts":[{"id":"fbb6fa44-b473-4a5b-9d75-337623428df2","kind":"nuevo-ticket","area_id":"e96fb0cc-85ac-4f9c-9efe-6c7288706538","state":"pending","sent_at":""}],"limit":20,"offset":0}
```

```bash
mcp "+5491100000000" '{"jsonrpc":"2.0","id":15,"method":"tools/call","params":{"name":"mark_alert_as_sent","arguments":{"alert_id":"fbb6fa44-b473-4a5b-9d75-337623428df2"}}}'
# → la misma alerta con "state":"sent" y sent_at completo

mcp "+5491100000000" '{"jsonrpc":"2.0","id":16,"method":"tools/call","params":{"name":"get_pending_alerts","arguments":{}}}'
# → {"alerts":[],"limit":20,"offset":0}
```

Esperado: el backend no envía nada; el agente recoge la cola y reporta la entrega. Una
alerta entregada no se vuelve a entregar.

### 8. El sello: el ciclo completo por chat, sin tocar código (DoD)

El dueño condujo el ciclo entero desde su Telegram real, con el bot interno pareado y el
`X-Caller-Id` en la config de Hermes (§4 de `docs/pairing.md`). La captura de tráfico
muestra 8 requests del gateway, todos con su identidad, llamando `get_workflow_config`,
`list_ticket_types`, `create_ticket`, `transition_ticket` y `list_tickets`: el ticket
`9246862a-7fd5-439e-bea1-c0bc30cf1a2b` nació en `nuevo` a las 22:49:00 y quedó en `resuelto`
con `closed_at` 22:49:02. Antes, en el mismo bot, la conversación de catálogo
(`search_catalog` ×6, «catálogo vacío» sobre una base nueva) había probado que el agente
responde con la CRM real y no con memoria.

Ese es el DoD de la fase: **workflow configurable end-to-end por chat, sin tocar código** —
ni SQL, ni un deploy, ni un reinicio.

### 9. Lo que esta demo prueba

| Afirmación del PRD | Dónde se ve |
|---|---|
| RF6 config inválida rechazada íntegra (fail-closed, error semántico) | paso 1 |
| RF6 config válida end-to-end (tipos, estados, transiciones, reglas) | pasos 3 y 4 |
| RF6 transiciones por rol (criterio del PRD) | paso 5 |
| RF7 áreas configurables + staff asignado | paso 2 |
| RF8 visibilidad de tickets (staff de su área; cliente sin cola interna) | paso 6 |
| RF9 operación config-driven (nace y cierra en los estados que declara el tipo) | pasos 4 y 5 |
| RF11 alertas pendientes → `sent`, sin re-entrega (esqueleto) | paso 7 |
| RF19 bot interno (forma interina 1.13: header estático, operador único) | paso 8 |
| DoD «workflow configurable end-to-end por chat sin tocar código» | paso 8 |

### Notas de honestidad (F2)

- Los artefactos de la corrida son **datos de playground de la VM de desarrollo**: el tipo
  `demo-dod`, el área `Ventas DoD` y las cuentas Ana Demo / Santi Staff. El dueño puede
  limpiarlos: `delete_area` es destructiva y va con doble confirmación, y un tipo se
  reemplaza con otro `save_workflow_config` completo (borrarle estados con tickets vivos se
  rechaza entero, por diseño).
- El barrido **overdue** y las reglas **on-exit** no se observaron en esta corrida manual:
  los pinea la suite (`internal/scheduler`), no un script. La alerta observada acá es la
  `nuevo-ticket` que escribe el caso de uso al abrir el ticket.
- RF19 está verificado en su **forma interina** (PRD 1.13): un solo operador con header
  estático; la inyección per-emisor con `request_contact` es la evolución documentada.
- El canal e-mail sigue pendiente de verificación contra el gateway real (notas de F1 y
  `docs/pairing.md` §3).
- Este guion no reemplaza la suite: `go test -race ./...` es la barra; la demo es la
  narración de lo que ya está pineado.
