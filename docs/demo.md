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
- El alta de catálogo se hace hoy desde el panel interno (F4); esta demo corre por MCP, así
  que acá el equipo la hace por herramientas `owner`/`admin` o, en la demo, por SQL con el
  DDL canónico.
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

---

## Demo F3 — reservas sobre staff agendable

> La fase 3 abre RF10: el staff **agendable** (`is_bookable`) con horario semanal,
> excepciones en ambas direcciones y `buffer_min`, las tres clases de cita y la
> invariante de **no overbooking**. Este guion recorre el ciclo completo **por el mismo
> `/mcp` que usa Hermes** — cada llamada de abajo es la que el agente hace por chat, con
> la identidad en `X-Caller-Id`. Las secciones de F1 y F2 siguen siendo sus demos.
>
> La preparación base es la de §0 de F1 (binario levantado y helper `mcp()`), más el
> bootstrap de la zona horaria del negocio y dos siembras por SQL con el DDL canónico.
>
> **A diferencia de F2 §8, acá no hay captura de tráfico**: F3 no tuvo corrida de chat en
> vivo. Lo que sigue es un script reproducible; lo que lo prueba es la suite, y el paso 8
> cita el test de cada criterio.

### 0. Preparación: zona horaria, duraciones por clase y staff agendable

```bash
# base nueva de la demo (fuera del repo)
export MCP_DB_PATH="$(mktemp -d)/demo-f3.db"
export MCP_REGISTRATION_RATE_LIMIT=10

# compilar y arrancar
go build -o /tmp/crm-ai-business ./cmd/server
/tmp/crm-ai-business &          # arranca SIN zona: la resuelve al arrancar (paso 1)

curl -s 127.0.0.1:3001/healthz  # {"status":"ok"}

mcp() { # el helper de §0 de F1: <caller-id> <json-rpc>
  curl -s 127.0.0.1:3001/mcp \
    -H "Content-Type: application/json" \
    -H "X-Caller-Id: $1" \
    -d "$2"
}
call() { mcp "$1" "$2" | jq -c '.result.structuredContent'; }  # sólo el payload tipado
```

La **zona horaria** se configura primero porque es donde vive el perfil: el subcomando
crea la fila única del `business_profile` cuando no existe, y sin fila no hay dónde
sembrar las duraciones.

```bash
/tmp/crm-ai-business setup --timezone=America/Argentina/Buenos_Aires --business-name="Taller Demo"
# → crm-ai-business setup: zona horaria del negocio guardada: America/Argentina/Buenos_Aires
```

`--business-name` sólo se usa al crear el perfil; sobre un perfil existente se omite y el
nombre queda como está. La zona es **dato del negocio** (RF10), no del despliegue: no
viaja en una variable de entorno.

Lo que todavía **no tiene panel ni tool** se siembra por SQL con el DDL canónico, igual
que las cuentas de F2 §0. El panel interno existe desde F4, pero **no expone** las
duraciones por clase de cita (`service_min`/`onsite_min`/`delivery_min`): siguen sin tool y
sin campo en el panel, así que esta siembra es el único camino:

```bash
sqlite3 "$MCP_DB_PATH" <<'SQL'
-- duración default de cada clase de cita (RF10): el ítem del catálogo la sobrescribe si tiene duration_min
UPDATE business_profile SET service_min = 30, onsite_min = 45, delivery_min = 20 WHERE id = 1;

-- el equipo: dueño + Santi, el staff AGENDABLE
INSERT INTO accounts (id, phone, email, role, display_name, is_bookable) VALUES
  ('00000000-0000-4000-8000-000000000001', '+5491100000000', 'owner@demo.local', 'owner', 'Dueño Demo', 0),
  ('00000000-0000-4000-8000-000000000002', '+5491155500002', 'santi@demo.local', 'staff', 'Santi Staff', 1);
SQL
```

Si ya corriste §0 de F2 sobre esta misma base, las dos cuentas existen y el `INSERT` choca
con el índice único del email: alcanza con
`UPDATE accounts SET is_bookable = 1 WHERE id = '00000000-0000-4000-8000-000000000002';`.

> ⚠️ **Estas cuentas no pueden entrar al panel.** El `INSERT` de arriba no escribe
> `password_hash`, y el login del panel exige un hash argon2id (`internal/db/schema.go:410`):
> una fila con `password_hash` en NULL significa «todavía no puede entrar», nunca «sin
> contraseña». Sirven para el canal y para el tablero por MCP, que es todo lo que esta demo
> usa. Para encadenar F3 con el panel no se reusa este seed: la demo del panel (F4 §0) crea
> **su propio** Owner con `setup --create-owner`, y un segundo Owner no se puede crear.

Los clientes entran por el loop público de F1 §2 (no se siembran: el registro por canal es
el camino real, RF3):

```bash
call "+5491155500001" '{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"register_client","arguments":{"display_name":"Ana Demo"}}}'
call "+5491155500003" '{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"register_client","arguments":{"display_name":"Bruno Demo"}}}'
```

Esperado: `created: true` y el UUID interno de cada cliente, que es el valor que las
secciones siguientes usan donde dice `<uuid de Ana>` / `<uuid de Bruno>`.

### 1. Sin zona horaria los tools de reservas rechazan (fail-closed)

El proceso arrancado en el paso 0 leyó la zona **al arrancar**, y en ese momento la columna
estaba en NULL. Su línea de arranque lo dijo:

```text
crm-ai-business: el negocio no tiene zona horaria configurada; los tools de reservas rechazarán hasta que se ejecute `crm-ai-business setup --timezone=<IANA>`
```

Un cliente pide disponibilidad igual — el servidor **no** se cae por esto (tickets,
catálogo y alertas no dependen de la zona), pero la superficie de reservas sí rechaza:

```bash
mcp "+5491155500001" '{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"get_availability","arguments":{"kind":"servicio","staff_id":"00000000-0000-4000-8000-000000000002","from":"2026-12-09T03:00:00.000Z","to":"2026-12-10T03:00:00.000Z"}}}'
```

Esperado:

```json
{"jsonrpc":"2.0","id":3,"error":{"code":-32002,
  "message":"el negocio no tiene configurada una zona horaria válida: ejecutá `crm-ai-business setup --timezone=<IANA>` para configurarla y volvé a intentar.",
  "data":{"code":"business_timezone_missing"}}}
```

El rechazo es el mismo en los cinco tools de reserva (`get_availability`,
`create_booking`, `cancel_booking`, `reschedule_booking`, `list_agenda`): una sola frase
para los cinco, y nombra el remedio porque la única otra señal del operador es este error.
El RBAC se decide **antes**, así que un caller sin rol no aprende nada de la configuración.

El remedio ya se corrió en el paso 0, sobre la base (si no lo corriste, es este el
momento: `/tmp/crm-ai-business setup --timezone=America/Argentina/Buenos_Aires`). Lo que
falta es que el proceso lo lea: la zona es dependencia del caso de uso y se resuelve al
arrancar.

```bash
kill %1; /tmp/crm-ai-business &
# → crm-ai-business: zona horaria del negocio: America/Argentina/Buenos_Aires
```

La misma clienta, ahora con la superficie operativa (su agenda del día, todavía vacía):

```bash
call "+5491155500001" '{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"list_agenda","arguments":{"from":"2026-12-09T03:00:00.000Z","to":"2026-12-10T03:00:00.000Z"}}}'
# → {"from":"2026-12-09T03:00:00.000Z","to":"2026-12-10T03:00:00.000Z","entries":[]}
```

Los dos extremos son **medianoches del negocio**, no del UTC: la ventana que se lee son los
días que el negocio vive (`2026-12-09` en `America/Argentina/Buenos_Aires` = `03:00Z`).

### 2. El staff agendable y su horario semanal (owner)

`set_staff_schedule` recibe la semana **completa**: lo que no está en la lista se borra, y
el payload entero se valida antes de escribir. Los minutos son desde la medianoche
(9:00 = 540, 13:00 = 780) y el buffer es el traslado/preparación entre turnos:

```bash
call "+5491100000000" '{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"set_staff_schedule","arguments":{
  "staff_id":"00000000-0000-4000-8000-000000000002",
  "buffer_min":30,
  "windows":[
    {"weekday":1,"start_min":540,"end_min":780},
    {"weekday":2,"start_min":540,"end_min":780},
    {"weekday":3,"start_min":540,"end_min":780},
    {"weekday":4,"start_min":540,"end_min":780},
    {"weekday":5,"start_min":540,"end_min":780}]}}}'
```

Esperado (forma del wire):

```json
{"staff_id":"00000000-0000-4000-8000-000000000002","buffer_min":30,
 "windows":[{"weekday":1,"start_min":540,"end_min":780},{"weekday":2,"start_min":540,"end_min":780},
            {"weekday":3,"start_min":540,"end_min":780},{"weekday":4,"start_min":540,"end_min":780},
            {"weekday":5,"start_min":540,"end_min":780}],
 "exceptions":[]}
```

La lectura devuelve exactamente la semana, el buffer y las excepciones vigentes:

```bash
call "+5491100000000" '{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"list_staff_schedule","arguments":{"staff_id":"00000000-0000-4000-8000-000000000002"}}}'
# → la misma forma, con "exceptions":[] hasta el paso 7
```

Estos cuatro tools de administración son de **owner/admin** y de nadie más: el staff que
trabaja la agenda no ve `set_staff_schedule` en su `tools/list`, y si la llama igual el
transporte la rechaza antes de ejecutar el handler:

```bash
mcp "+5491155500002" '{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"set_staff_schedule","arguments":{"staff_id":"00000000-0000-4000-8000-000000000002","windows":[]}}}'
# → -32000, data.code = "role_not_allowed", "tu rol no permite usar esta herramienta."
```

El buffer de 30 no toca la grilla de un día vacío (los slots del paso 3 lo confirman): infla
**cada reserva** 30 minutos de cada lado, lo que da exactamente **un** buffer entre dos
turnos consecutivos. Su efecto se mide en el paso 3 con una reserva que termina a las
10:00.

### 3. La disponibilidad: la grilla, el ítem que manda y el buffer

Primero el ítem del catálogo que **sobrescribe** la duración de su clase (RF10: «el ítem
manda si está cargado; sin él, manda la clase»):

```bash
call "+5491100000000" '{"jsonrpc":"2.0","id":8,"method":"tools/call","params":{"name":"create_catalog_item","arguments":{"kind":"servicio","name":"Reparación de heladera","description":"Asistencia en el domicilio del cliente","use_cases":"heladeras y freezers que no enfrían","limitations":"no cubre equipos en garantía del fabricante","price_cents":1500000,"duration_min":45}}}'
```

Esperado: el ítem con `"duration_min":45` y su `id` — el valor de `<ítem de 45>` abajo.

Día de la demo: **miércoles 2026-12-09**, ventana `03:00Z` → `03:00Z` del día siguiente
(medianoche local con `America/Argentina/Buenos_Aires`, UTC−3).

```bash
# sin ítem: la duración es la de la clase (service_min = 30)
call "+5491155500001" '{"jsonrpc":"2.0","id":9,"method":"tools/call","params":{"name":"get_availability","arguments":{"kind":"servicio","staff_id":"00000000-0000-4000-8000-000000000002","from":"2026-12-09T03:00:00.000Z","to":"2026-12-10T03:00:00.000Z"}}}'
```

Esperado (forma del wire): `"duration_min":30` y la grilla cada 30 minutos desde el
inicio de la ventana semanal, de 9:00 a 12:30 local:

```json
{"duration_min":30,"from":"2026-12-09T03:00:00.000Z","to":"2026-12-10T03:00:00.000Z",
 "staff":[{"account_id":"00000000-0000-4000-8000-000000000002",
           "slots":["2026-12-09T12:00:00.000Z","2026-12-09T12:30:00.000Z","2026-12-09T13:00:00.000Z",
                    "2026-12-09T13:30:00.000Z","2026-12-09T14:00:00.000Z","2026-12-09T14:30:00.000Z",
                    "2026-12-09T15:00:00.000Z","2026-12-09T15:30:00.000Z"]}],
 "next_slot":"2026-12-09T12:00:00.000Z","account_id":"00000000-0000-4000-8000-000000000002"}
```

```bash
# con el ítem: 45 minutos, y la grilla arranca cada 45
call "+5491155500001" '{"jsonrpc":"2.0","id":10,"method":"tools/call","params":{"name":"get_availability","arguments":{"kind":"servicio","catalog_item_id":"<ítem de 45>","staff_id":"00000000-0000-4000-8000-000000000002","from":"2026-12-09T03:00:00.000Z","to":"2026-12-10T03:00:00.000Z"}}}'
# → "duration_min":45 y slots 9:00, 9:45, 10:30, 11:15, 12:00 locales (12:00Z, 12:45Z, 13:30Z, 14:15Z, 15:00Z):
#   12:45 no entra, porque terminaría 13:30, después del cierre
```

Ahora el buffer, con una reserva que **termina a las 10:00**. Bruno toma las 9:00 (la
llamada es la del paso 4; acá se ejecuta para tener qué medir):

```bash
call "+5491155500003" '{"jsonrpc":"2.0","id":11,"method":"tools/call","params":{"name":"create_booking","arguments":{"kind":"servicio","starts_at":"2026-12-09T12:00:00.000Z","staff_id":"00000000-0000-4000-8000-000000000002","notes":"primer turno"}}}'
call "+5491155500001" '{"jsonrpc":"2.0","id":12,"method":"tools/call","params":{"name":"get_availability","arguments":{"kind":"servicio","staff_id":"00000000-0000-4000-8000-000000000002","from":"2026-12-09T03:00:00.000Z","to":"2026-12-10T03:00:00.000Z"}}}'
```

Esperado: `"slots":["2026-12-09T13:30:00.000Z","2026-12-09T14:00:00.000Z","2026-12-09T14:30:00.000Z","2026-12-09T15:00:00.000Z","2026-12-09T15:30:00.000Z"]`
— **ningún turno antes de las 10:30** (criterio 2; el vector está pineado en
`internal/domain/slots_test.go:154` con la misma reserva 9:00–10:00 y `buffer_min=30`).

Con el buffer ya medido, el dueño lo baja a 0 para ver la **grilla pura** del criterio 1
(las mismas cinco ventanas, `buffer_min: 0`), y Ana toma las 10:00:

```bash
call "+5491100000000" '{"jsonrpc":"2.0","id":13,"method":"tools/call","params":{"name":"set_staff_schedule","arguments":{
  "staff_id":"00000000-0000-4000-8000-000000000002","buffer_min":0,
  "windows":[{"weekday":1,"start_min":540,"end_min":780},{"weekday":2,"start_min":540,"end_min":780},
             {"weekday":3,"start_min":540,"end_min":780},{"weekday":4,"start_min":540,"end_min":780},
             {"weekday":5,"start_min":540,"end_min":780}]}}}'

call "+5491155500001" '{"jsonrpc":"2.0","id":14,"method":"tools/call","params":{"name":"create_booking","arguments":{"kind":"servicio","starts_at":"2026-12-09T13:00:00.000Z","staff_id":"00000000-0000-4000-8000-000000000002","notes":"heladera en el patio"}}}'

call "+5491155500001" '{"jsonrpc":"2.0","id":15,"method":"tools/call","params":{"name":"get_availability","arguments":{"kind":"servicio","staff_id":"00000000-0000-4000-8000-000000000002","from":"2026-12-09T03:00:00.000Z","to":"2026-12-10T03:00:00.000Z"}}}'
```

Esperado: `"slots":["2026-12-09T13:30:00.000Z","2026-12-09T14:00:00.000Z","2026-12-09T14:30:00.000Z","2026-12-09T15:00:00.000Z","2026-12-09T15:30:00.000Z"]`
— **10:00 no aparece y 10:30 sí** (criterio 1). La lista coincide con la del buffer por
casualidad del día: Bruno ocupa 9:00–10:00 y Ana 10:00–10:30, así que el primer hueco es
10:30 en los dos casos. Los dos hechos son distintos y el paso 8 cita el vector exacto de
cada uno.

### 4. El alta: la duración la decide el negocio, el fin no se envía

`create_booking` recibe el **inicio** y nada más del horario: el fin se deriva de la
duración resuelta (ítem si lo tiene, si no la clase). La clase decide además la dirección
(obligatoria en `domicilio` y `delivery`, prohibida en `servicio`) y el cliente no manda
`client_id`: su identidad es la reserva.

Las altas del paso 3 tienen esta forma (la de Ana, la de las 10:00):

```json
{"id":"<reserva de Ana>","client_id":"<uuid de Ana>","account_id":"00000000-0000-4000-8000-000000000002",
 "kind":"servicio","starts_at":"2026-12-09T13:00:00.000Z","ends_at":"2026-12-09T13:30:00.000Z",
 "state":"activa","address":"","lat":null,"lng":null,"catalog_item_id":"","notes":"heladera en el patio",
 "duration_min":30}
```

`state: "activa"` es lo que ocupa el horario; `address` vacía y `lat`/`lng` en `null` porque
un `servicio` se atiende en el negocio. `duration_min` es la duración resuelta, la misma con
la que se calculó el slot.

Y el mismo horario pedido por **otro cliente** — Bruno, que ya tiene su turno de las 9:00 —
se rechaza sin escribir nada:

```bash
mcp "+5491155500003" '{"jsonrpc":"2.0","id":16,"method":"tools/call","params":{"name":"create_booking","arguments":{"kind":"servicio","starts_at":"2026-12-09T13:00:00.000Z","staff_id":"00000000-0000-4000-8000-000000000002"}}}'
```

Esperado:

```json
{"jsonrpc":"2.0","id":16,"error":{"code":-32002,
  "message":"ese horario ya está tomado: elegí otro horario disponible.",
  "data":{"code":"booking_slot_taken"}}}
```

Nada quedó escrito: la verificación de solapamiento **es** la sentencia de inserción
(`INSERT … WHERE NOT EXISTS` sobre las filas `activa` de ese staff, en
`internal/repository/bookings.go`), así que no hay lectura previa que perder una carrera:
dos requests concurrentes del mismo slot dejan una fila y un error semántico. La agenda de
§6 muestra las mismas filas antes y después del rechazo.

### 5. Cancelar libera el slot; reprogramar deja historia

```bash
# Ana cancela su turno de las 10:00
mcp "+5491155500001" '{"jsonrpc":"2.0","id":17,"method":"tools/call","params":{"name":"cancel_booking","arguments":{"booking_id":"<reserva de Ana>"}}}'
# → la misma reserva con "state":"cancelada"; cancelar una ya cancelada devuelve la misma fila (reintento seguro)

# el slot vuelve a estar disponible
call "+5491155500001" '{"jsonrpc":"2.0","id":18,"method":"tools/call","params":{"name":"get_availability","arguments":{"kind":"servicio","staff_id":"00000000-0000-4000-8000-000000000002","from":"2026-12-09T03:00:00.000Z","to":"2026-12-10T03:00:00.000Z"}}}'
# → 13:00Z (10:00 local) vuelve a estar en "slots" (criterio 9)
```

Reprogramar **no edita** la fila: la supersede y crea una nueva activa, con la misma
identidad (cliente, staff, clase, dirección, ítem) y la misma duración.

```bash
# Bruno mueve su turno de las 9:00 a las 11:00
mcp "+5491155500003" '{"jsonrpc":"2.0","id":19,"method":"tools/call","params":{"name":"reschedule_booking","arguments":{"booking_id":"<reserva de Bruno>","starts_at":"2026-12-09T14:00:00.000Z"}}}'
# → fila NUEVA, "state":"activa", 14:00Z–14:30Z, con las notas del turno original

# la agenda del dueño muestra la historia completa del día
call "+5491100000000" '{"jsonrpc":"2.0","id":20,"method":"tools/call","params":{"name":"list_agenda","arguments":{"from":"2026-12-09T03:00:00.000Z","to":"2026-12-10T03:00:00.000Z"}}}'
```

Esperado (compactado): tres filas ordenadas por inicio — cada entrada trae además los
campos de una reserva (§4); acá se muestran los que distinguen a las tres:

```json
{"from":"2026-12-09T03:00:00.000Z","to":"2026-12-10T03:00:00.000Z",
 "entries":[
  {"starts_at":"2026-12-09T12:00:00.000Z","ends_at":"2026-12-09T13:00:00.000Z","state":"reprogramada","day":"2026-12-09"},
  {"starts_at":"2026-12-09T13:00:00.000Z","ends_at":"2026-12-09T13:30:00.000Z","state":"cancelada","day":"2026-12-09"},
  {"starts_at":"2026-12-09T14:00:00.000Z","ends_at":"2026-12-09T14:30:00.000Z","state":"activa","day":"2026-12-09"}]}
```

La fila vieja de Bruno queda como **historia** (`reprogramada`) y no se puede volver a
tocar: cancelarla o reprogramarla se rechaza con `booking_not_active`. Solo `activa` ocupa
el horario y solo `activa` se mueve, así que el slot anterior queda libre de verdad.

### 6. La agenda es por rol, y el wire no la ensancha

```bash
# la clienta ve sólo lo suyo: su reserva cancelada
call "+5491155500001" '{"jsonrpc":"2.0","id":21,"method":"tools/call","params":{"name":"list_agenda","arguments":{"from":"2026-12-09T03:00:00.000Z","to":"2026-12-10T03:00:00.000Z"}}}'
# → entries: 1 (la cancelada de las 10:00)

# Bruno ve también sólo lo suyo: su reprogramada y su activa
call "+5491155500003" '{"jsonrpc":"2.0","id":22,"method":"tools/call","params":{"name":"list_agenda","arguments":{"from":"2026-12-09T03:00:00.000Z","to":"2026-12-10T03:00:00.000Z"}}}'
# → entries: 2

# el staff lee su agenda completa (las tres filas de su día)
call "+5491155500002" '{"jsonrpc":"2.0","id":23,"method":"tools/call","params":{"name":"list_agenda","arguments":{"from":"2026-12-09T03:00:00.000Z","to":"2026-12-10T03:00:00.000Z"}}}'
# → entries: 3

# el dueño lee todo el negocio (acá, las mismas tres)
call "+5491100000000" '{"jsonrpc":"2.0","id":24,"method":"tools/call","params":{"name":"list_agenda","arguments":{"from":"2026-12-09T03:00:00.000Z","to":"2026-12-10T03:00:00.000Z"}}}'
# → entries: 3
```

Pedir una agenda que no es la propia es un **rechazo**, nunca una lista vacía (una lista
vacía se leería como «no tenés nada» y susurraría cómo es la agenda ajena):

```bash
# la clienta nombra a otro cliente
mcp "+5491155500001" '{"jsonrpc":"2.0","id":25,"method":"tools/call","params":{"name":"list_agenda","arguments":{"client_id":"<uuid de Bruno>","from":"2026-12-09T03:00:00.000Z","to":"2026-12-10T03:00:00.000Z"}}}'
# → -32002, data.code = "role_not_allowed", "solo podés consultar tu propia agenda."

# el staff no puede nombrar otro staff ni filtrar por cliente: la misma frase
mcp "+5491155500002" '{"jsonrpc":"2.0","id":26,"method":"tools/call","params":{"name":"list_agenda","arguments":{"client_id":"<uuid de Ana>"}}}'
# → -32002, data.code = "role_not_allowed"

# el dueño con dos filtros: no elige uno en silencio, rechaza
mcp "+5491100000000" '{"jsonrpc":"2.0","id":27,"method":"tools/call","params":{"name":"list_agenda","arguments":{"staff_id":"00000000-0000-4000-8000-000000000002","client_id":"<uuid de Ana>"}}}'
# → -32002, data.code = "invalid_booking_reference",
#   "indicá el staff o el cliente, no los dos: elegí un solo filtro para la agenda."
```

### 7. Administración del calendario y el borde del área

El horario semanal es de lunes a viernes, así que el **sábado 2026-12-12** no ofrece nada:

```bash
call "+5491155500001" '{"jsonrpc":"2.0","id":28,"method":"tools/call","params":{"name":"get_availability","arguments":{"kind":"servicio","staff_id":"00000000-0000-4000-8000-000000000002","from":"2026-12-12T03:00:00.000Z","to":"2026-12-13T03:00:00.000Z"}}}'
# → "staff":[{"account_id":"…0002","slots":[]}], "next_slot":"", "account_id":""
```

Una **ventana extra** abre un rango que el semanal no cubría (un sábado especial):

```bash
call "+5491100000000" '{"jsonrpc":"2.0","id":29,"method":"tools/call","params":{"name":"add_hours_exception","arguments":{"staff_id":"00000000-0000-4000-8000-000000000002","kind":"extra","start_date":"2026-12-12","end_date":"2026-12-12","start_min":600,"end_min":840}}}'
# → la excepción con su id: {"id":"<id del extra>","kind":"extra","start_date":"2026-12-12","end_date":"2026-12-12","start_min":600,"end_min":840}

call "+5491155500001" '{"jsonrpc":"2.0","id":30,"method":"tools/call","params":{"name":"get_availability","arguments":{"kind":"servicio","staff_id":"00000000-0000-4000-8000-000000000002","from":"2026-12-12T03:00:00.000Z","to":"2026-12-13T03:00:00.000Z"}}}'
# → 10:00 … 13:30 locales (13:00Z … 16:30Z), y nada fuera de 10–14
```

Un **bloqueo** sobre la misma ventana la cierra: el disponible de un día es
`semanal ∪ extras − bloqueos`, y ante solapamiento **el bloqueo gana**.

```bash
call "+5491100000000" '{"jsonrpc":"2.0","id":31,"method":"tools/call","params":{"name":"add_hours_exception","arguments":{"staff_id":"00000000-0000-4000-8000-000000000002","kind":"bloqueo","start_date":"2026-12-12","end_date":"2026-12-12","start_min":600,"end_min":840}}}'
call "+5491155500001" '{"jsonrpc":"2.0","id":32,"method":"tools/call","params":{"name":"get_availability","arguments":{"kind":"servicio","staff_id":"00000000-0000-4000-8000-000000000002","from":"2026-12-12T03:00:00.000Z","to":"2026-12-13T03:00:00.000Z"}}}'
# → "slots":[]

# sacar el bloqueo devuelve la ventana extra (que sigue configurada)
call "+5491100000000" '{"jsonrpc":"2.0","id":33,"method":"tools/call","params":{"name":"remove_hours_exception","arguments":{"staff_id":"00000000-0000-4000-8000-000000000002","exception_id":"<id del bloqueo>"}}}'
# → {"exception_id":"<id del bloqueo>"}

# el calendario completo del staff, tal como quedó
call "+5491100000000" '{"jsonrpc":"2.0","id":34,"method":"tools/call","params":{"name":"list_staff_schedule","arguments":{"staff_id":"00000000-0000-4000-8000-000000000002"}}}'
# → buffer_min 0, las cinco ventanas semanales y la excepción extra del sábado
```

Y el borde del **área**: cuando el cliente no nombra a nadie, un área con staff agendable
elige por él (earliest-slot, el default).

```bash
call "+5491100000000" '{"jsonrpc":"2.0","id":35,"method":"tools/call","params":{"name":"create_area","arguments":{"name":"Taller"}}}'
# → {"id":"<uuid del área>","name":"Taller","members":[]}
call "+5491100000000" '{"jsonrpc":"2.0","id":36,"method":"tools/call","params":{"name":"assign_area_staff","arguments":{"area":"Taller","account_id":"00000000-0000-4000-8000-000000000002"}}}'
# → members: [{"account_id":"00000000-0000-4000-8000-000000000002","name":"Santi Staff"}]
```

La clienta pide un técnico a su casa sin nombrar a nadie: la reserva se crea con
`kind=domicilio`, la dirección del cliente y el staff del área, y la ubicación compartida
queda **congelada** en la fila (la live location no se almacena):

```bash
call "+5491155500001" '{"jsonrpc":"2.0","id":37,"method":"tools/call","params":{"name":"create_booking","arguments":{"kind":"domicilio","starts_at":"2026-12-09T12:00:00.000Z","area":"Taller","address":"Av. Siempreviva 742","lat":-34.6037,"lng":-58.3816,"notes":"timbre rojo"}}}'
# → kind "domicilio", account_id el staff agendable del área, address "Av. Siempreviva 742",
#   lat/lng congeladas, ends_at 12:45Z: la duración es la de la clase (onsite_min = 45), no 30
```

Ahora las dos respuestas que **no** son la misma, y por eso `data.code` es distinto:

```bash
# 10:15 no está en la grilla de 30 minutos: no lo ocupa nadie, nunca se ofreció
mcp "+5491155500001" '{"jsonrpc":"2.0","id":38,"method":"tools/call","params":{"name":"create_booking","arguments":{"kind":"servicio","starts_at":"2026-12-09T13:15:00.000Z","area":"Taller"}}}'
```

Esperado:

```json
{"jsonrpc":"2.0","id":38,"error":{"code":-32002,
  "message":"ese horario no está en la grilla de atención del área \"Taller\": no coincide con ningún horario que el staff ofrezca. Consultá get_availability para ver los horarios disponibles y elegí uno de esa lista.",
  "data":{"code":"booking_slot_off_grid"}}}
```

```bash
# 11:00 sí está en la grilla, pero la ocupa un turno activo: otro hecho, otra respuesta
mcp "+5491155500001" '{"jsonrpc":"2.0","id":39,"method":"tools/call","params":{"name":"create_booking","arguments":{"kind":"servicio","starts_at":"2026-12-09T14:00:00.000Z","area":"Taller"}}}'
```

Esperado:

```json
{"jsonrpc":"2.0","id":39,"error":{"code":-32002,
  "message":"ese horario ya está tomado: ningún staff del área \"Taller\" está libre a esa hora.",
  "data":{"code":"booking_slot_taken"}}}
```

El primer mensaje manda a leer la disponibilidad; el segundo, a elegir otra hora. Y el
borde de grilla existe en el camino **por área**: cuando el cliente nombra al `staff_id`, la
elección es suya y el horario se acepta si está libre — el horario gobierna qué se
**ofrece**, no qué se acepta.

La dirección también puede venir de la **pre-carga del cliente** (RF10: «`bookings.address`
con pre-carga opcional desde `clients.default_address` (+ coordenadas si el Cliente
compartió su ubicación por WhatsApp)»). Un cliente que compartió su dirección al registrarse
agenda la visita sin repetirla, y la reserva se **congela** con esa dirección y esas
coordenadas:

```bash
# Bruno registra su dirección (el mismo loop público de RF3, ahora con su lugar)
call "+5491155500003" '{"jsonrpc":"2.0","id":40,"method":"tools/call","params":{"name":"register_client","arguments":{"display_name":"Bruno Demo","address":"Av. Corrientes 1234","lat":-34.6037,"lng":-58.3816}}}'
# → created: false (Bruno ya estaba registrado) y la dirección queda guardada en su fila

# pide un técnico SIN repetir la dirección: la reserva la toma del cliente
call "+5491155500003" '{"jsonrpc":"2.0","id":41,"method":"tools/call","params":{"name":"create_booking","arguments":{"kind":"domicilio","starts_at":"2026-12-10T12:00:00.000Z","staff_id":"00000000-0000-4000-8000-000000000002"}}}'
# → address "Av. Corrientes 1234" y lat/lng congeladas, sin haberlas enviado en el request

# una dirección enviada en el request SIEMPRE gana sobre la guardada
call "+5491155500003" '{"jsonrpc":"2.0","id":42,"method":"tools/call","params":{"name":"create_booking","arguments":{"kind":"domicilio","starts_at":"2026-12-10T13:00:00.000Z","staff_id":"00000000-0000-4000-8000-000000000002","address":"Av. Corrientes 9999"}}}'
# → address "Av. Corrientes 9999"

# un cliente sin dirección guardada no cambia nada: el rechazo es el de siempre
mcp "+5491155500001" '{"jsonrpc":"2.0","id":43,"method":"tools/call","params":{"name":"create_booking","arguments":{"kind":"domicilio","starts_at":"2026-12-10T14:00:00.000Z","staff_id":"00000000-0000-4000-8000-000000000002"}}}'
```

Esperado del último (nada se escribe):

```json
{"jsonrpc":"2.0","id":43,"error":{"code":-32002,
  "message":"la dirección es obligatoria para un turno de asistencia a domicilio.",
  "data":{"code":"invalid_booking_address"}}}
```

La pre-carga **sólo agrega** un dato que el propio cliente declaró: un `servicio` nunca la
usa (se atiende en el negocio) y una dirección enviada por el agente nunca se pisa. El
registro valida el lugar antes de escribir, así que una coordenada sola o fuera de rango
rechaza el registro entero con `invalid_client_address` y no crea ningún cliente.

### 8. Lo que esta demo prueba

| # | Criterio de aceptación (RF10) | Veredicto y evidencia | En la demo |
|---|---|---|---|
| 1 | 10:00 bloqueado / 10:30 sí | PASS — `internal/domain/slots_test.go:135` (vector exacto), `internal/application/usecase/bookings_test.go:1050` | paso 3 |
| 2 | buffer 30, reserva hasta 10:00 → nada antes de 10:30 | PASS — `slots_test.go:154`, `bookings_test.go:1080` | paso 3 |
| 3 | ítem 45 gana; sin duración → 30 | PASS — `bookings_test.go:426`, `:1115`; resolución en `internal/application/usecase/bookings.go:705-729` | paso 3 |
| 4 | sábado extra 10–14 sólo ahí; extra tapado por bloqueo = nada | PASS — `slots_test.go:217`, `:232` | paso 7 |
| 5 | mismo slot, otro cliente → rechazo y nada escrito | PASS — `internal/repository/bookings_test.go:239`, `:360` (race 3×), `bookings_test.go:494`, `internal/mcp/bookings_test.go:553` | paso 4 |
| 6 | área → próximo slot + `domicilio` con dirección | PASS — `internal/mcp/bookings_test.go:1500` (fusión: asigna el miembro que ofreció el slot) | paso 7 |
| 7 | delivery: `delivery_min` + ítem como contexto | PASS — `internal/mcp/bookings_test.go:1390` | — (sólo suite) |
| 8 | ubicación congelada + base para confirmar dirección | PASS en el borde de los tools — `internal/mcp/bookings_test.go:1582`, `internal/repository/bookings_test.go:160`; la frase la emite Hermes | paso 7 (la dirección y las coordenadas; la frase no es de este repo) |
| 9 | cancelar libera el slot | PASS — `slots_test.go:304`, `internal/repository/bookings_test.go:407`, `internal/mcp/bookings_test.go:740` | paso 5 |

Esta tabla **es** la evidencia del DoD de F3: los criterios y su veredicto vienen de la
verificación independiente sobre `main` (`c48a616`) y de los tests de fusión que cerraron
los tres PARTIAL (`#124`, `32dd238`). El guion de arriba es la narración; el veredicto lo
sostiene el test que se cita, no la corrida.

### Notas de honestidad (F3)

- **La pre-carga «desde el cliente» ya existe** (T7): `clients.default_address`/`default_lat`/
  `default_lng` llegaron con la migración 8, `register_client` acepta el lugar del propio
  cliente y `create_booking` completa `address` y coordenadas en `domicilio`/`delivery`
  cuando el request no las trae (§7). Antes de T7 la brecha estaba declarada como tal: la
  dirección viajaba **siempre** como argumento.
- **Esta demo es de F3 y nada de ella es «desde el panel».** El panel interno existe desde
  F4, pero las duraciones por clase de cita (`service_min`/`onsite_min`/`delivery_min`)
  siguen sin tool **y sin campo en el panel**: se siembran por SQL con el DDL canónico,
  exactamente como las cuentas de F2 §0 (§0 de este guion). La promesa de este párrafo —que
  el formulario del panel escribiría esas columnas— **no se cumplió en F4**: el hueco queda
  anotado en el backlog como `panel-does-not-edit-catalog-durations`, no resuelto por esta
  corrección del texto.
- **«Confirmá la dirección en texto» es comportamiento de Hermes, no de este repo.** Lo que
  la CRM hace con la ubicación es congelarla en la fila (`bookings.address`, `lat`, `lng`) y
  devolverla en cada lectura; la frase que confirma con el cliente la emite el agente. La
  live location de WhatsApp no se almacena.
- **No hubo corrida de chat en vivo para F3**: no existe el equivalente de la captura de
  tráfico de F2 §8, y no se inventó una. Este guion es un **script reproducible**: cada
  respuesta de arriba está rotulada como forma del wire y los números que importan los pinea
  la suite (paso 8). Donde F2 dice «en esta corrida», F3 no puede decir nada equivalente.
- **RF10 no se barre completo en esta demo.** El camino `delivery` (criterio 7) queda
  fuera: lo pinea la suite. Y el rechazo de grilla (`booking_slot_off_grid`) sólo existe en
  el camino **por área**: el caso de uso documenta que, cuando el caller nombra el
  `staff_id`, la elección es suya y el horario se acepta si está libre. La demo no reemplaza
  la suite: `go test -race ./...` es la barra.

---

## Demo F4 — el panel interno desde el binario único

> La fase 4 abre RF18: el panel interno que hasta acá no existía. El mismo binario que
> sirve `/mcp` en `127.0.0.1:3001` sirve el panel en `127.0.0.1:3002` — sin runtime de Node
> en producción, con los assets del proyecto Astro embebidos en el ejecutable. Este guion
> recorre lo que el operador hace con un **navegador**: entrar con la cuenta Owner que creó
> el bootstrap, configurar el negocio desde el panel y leer el tablero de tickets, las
> pantallas de configuración y el tablero operativo. Las demos de F1, F2 y F3 siguen siendo
> las suyas.
>
> La preparación base es la de §0 de F1 (base temporal con `mktemp`, `go build` y el helper
> `mcp()`), más el bootstrap del producto, que ahora es un comando: dos invocaciones de
> `setup`. **Esta demo necesita un navegador**: el panel se maneja con sesión y token CSRF,
> y el repo no versiona ningún cliente HTTP de panel — los tests del paquete usan
> `httptest`, que no es un driver para una corrida manual.
>
> A diferencia de F2 §8, acá no hay captura de tráfico ni conversación de chat: lo que sigue
> es el recorrido del operador, tal como respondieron las pantallas en la corrida del
> 2026-12-08.

### 0. Preparación: la cuenta Owner y la zona del negocio

El bootstrap son **dos pasos**, no uno: la cuenta Owner y la zona horaria del negocio. El
subcomando tiene tres formas y cada una se ejecuta sola:

```bash
./crm-ai-business setup --help
```

Salida real (exit 0):

```text
Uso: crm-ai-business setup --timezone=<IANA> [--business-name=<nombre>]
     crm-ai-business setup --create-owner --phone=<teléfono> --email=<email>
                           [--display-name=<nombre>] --password-stdin
     crm-ai-business setup --clear-login-attempts=<identificador>
```

La base es la de §0 de F1 (el archivo temporal de `mktemp`) y la primera invocación crea la
cuenta con la que se entra al panel:

```bash
printf 'demo-owner-2026-ok\n' | ./crm-ai-business setup --create-owner \
  --phone=+5491100000001 --email=owner@demo.local --display-name="Duenio Demo" --password-stdin
```

Salida real (exit 0):

```text
crm-ai-business setup: cuenta Owner creada: owner@demo.local (owner, activa)
```

La contraseña entra **sólo** por la entrada estándar: como argumento queda en el historial
del shell y a la vista de cualquier proceso de la máquina. Sin `--password-stdin` el
comando no la lee y no escribe nada:

```text
crm-ai-business: setup: --create-owner lee la contraseña de la entrada estándar; agregá --password-stdin y escribila por stdin (una contraseña como argumento queda en el historial del shell y a la vista de cualquier proceso de la máquina). No se escribió nada
```

Y crea **la primera** cuenta Owner y nada más — repetir la creación se rechaza:

```text
crm-ai-business: setup: ya existe una cuenta Owner: el bootstrap del producto crea solo la primera. No se escribió nada.
```

El teléfono es la identidad con la que los canales resuelven al dueño, así que se valida
antes de escribir: sólo dígitos, con un `+` opcional adelante y entre 8 y 15 dígitos.

```text
crm-ai-business: setup: el teléfono del Owner debe ser solo dígitos, con un '+' opcional adelante y entre 8 y 15 dígitos: es la identidad con la que los canales lo resuelven, y se guarda tal cual.
```

La segunda invocación es la zona horaria del negocio. **`--create-owner` y `--timezone` no
se combinan en una invocación: son dos pasos**, y en este orden.

```bash
./crm-ai-business setup --timezone=America/Argentina/Buenos_Aires --business-name="Taller Demo"
```

Salida real (exit 0):

```text
crm-ai-business setup: zona horaria del negocio guardada: America/Argentina/Buenos_Aires
```

Un nombre que el binario no puede cargar se rechaza sin escribir nada:

```bash
./crm-ai-business setup --timezone=Marte/Olympus
```

```text
crm-ai-business: setup: "Marte/Olympus" no es un nombre de zona horaria IANA (por ejemplo America/Argentina/Buenos_Aires); no se escribió nada
```

Todos los rechazos de arriba salen con **exit 1** y ninguno escribe nada: el comando valida
la invocación entera antes de tocar el archivo de la base. Salen por el log del binario, así
que en tu terminal llevan fecha y hora adelante (`… crm-ai-business: setup: …`); acá se
transcribe el mensaje, que es la parte que importa.

Con los dos pasos hechos arranca **un solo** binario con las dos superficies:

```bash
MCP_DB_PATH="$MCP_DB_PATH" MCP_PORT=3001 PANEL_PORT=3002 ./crm-ai-business &
```

Quedan escuchando `127.0.0.1:3001` (MCP, el de §0 de F1 y el de las demos de F2 y F3) y
`127.0.0.1:3002` (panel), los dos en loopback y servidos por el mismo proceso.

### 1. La entrada: el correo del Owner y una sesión

En el navegador, contra el puerto del panel, la ruta `GET /login` — título de pestaña
`Acceso · Panel interno`:

- h1 «Panel interno», con el texto «Tickets, agenda, catálogo y reportes del negocio.» y
  «Sólo accesible desde este servidor.»
- h2 «Entrá al panel», con la instrucción «Usá el correo con el que te dio de alta el
  Owner.»
- los campos **Correo** y **Contraseña**, y el botón **Entrar**.
- la nota «La sesión se cierra sola a los 30 minutos sin actividad.»

Entrá con `owner@demo.local` —el correo de la cuenta que creó el paso 0— y la contraseña
que escribiste por la entrada estándar. Las pantallas de configuración son formularios: cada
uno viaja con el token CSRF de la sesión, y el servidor lo verifica antes de tocar la base.
Ninguna de las pantallas de abajo se abre sin esa sesión.

### 2. El tablero de tickets es la raíz

Tras entrar, `GET /` es el tablero (título `Tickets · Panel interno`):

- navegación con «Clientes: fusionar dos fichas duplicadas» y «Tablero operativo: abiertos,
  vencidos y tendencia semanal»;
- filtros **Estado**, **Área** y **Asignado**, la casilla **Incluir cerrados** y el botón
  **Filtrar**;
- el contador «0 tickets en esta vista · página 1»;
- las columnas «Estado · Área · Asignado · Vence · Actualizado · Acciones»;
- el estado vacío «No hay tickets en esta vista con los filtros aplicados.»

La base de la demo está recién creada, así que el tablero arranca en cero: lo que este paso
prueba es el tablero tal como lo ve el operador el primer día, no una lista con datos.

### 3. El perfil del negocio, guardado por secciones

`/settings/perfil` es la pantalla donde el negocio se describe a sí mismo, en tres
secciones:

- **Datos y canales**: Nombre del negocio —ya venía con «Taller Demo», el que escribió el
  setup—, Teléfono, Email, Sitio web, Tienda online, Descripción y Redes sociales; botón
  «Guardar datos y canales».
- **Dirección**: Dirección, Latitud, Longitud y Enlace del mapa; botón «Guardar dirección».
- **Fidelización**: Recordatorio de inactividad; botón «Guardar umbral».

Al guardar, el aviso es exactamente:

```text
listo, la operación se completó.
```

Y la pantalla declara su contrato: «Se guarda por secciones: si una se rechaza, las otras
quedan como estaban.» O sea: el guardado es por sección, y una sección rechazada no arrastra
a las que ya estaban bien.

### 4. Las demás pantallas de configuración

Todas responden **200** con la sesión abierta, y cada una se anuncia con su título:

| Ruta | Título | Qué se configura ahí |
|---|---|---|
| `/workflows` | Workflows | la config de tipos, estados y transiciones que en F2 se guardaba con `save_workflow_config` |
| `/settings/catalogo` | Catálogo | los ítems del catálogo que F1 cargaba por herramienta o por SQL |
| `/settings/areas` | Áreas | las áreas y su staff, el `create_area`/`assign_area_staff` de F2 §2 |
| `/settings/staff` | Cuentas del equipo | las cuentas internas del equipo |
| `/settings/horarios` | Horarios del staff | el horario semanal y las excepciones de F3 §2 y §7 |
| `/settings/clientes` | Clientes | las fichas de clientes y su fusión |
| `/tickets/<id>` | Ticket | el detalle de un ticket |

Lo que esta corrida registró de esas pantallas es la ruta, el 200 autenticado y el título: el
contenido de cada editor no se transcribió acá, así que este guion no lo narra (ver «Notas de
honestidad»).

### 5. El tablero operativo de reportes

`/reportes` (título `Tablero operativo · Panel interno`) es la lectura de negocio:

- «Cómo está el negocio ahora: los tickets abiertos y los vencidos, agrupados por tipo y por
  área, y la tendencia de las últimas semanas.»
- el enlace «← Volver al board de tickets».
- la línea de contexto real: «Semanas cortadas en America/Argentina/Buenos_Aires · lectura del
  2026-12-08T21:01:47.359Z · últimas 12 semanas». La zona es la que guardó el segundo
  `setup`: el corte de semanas usa la zona del negocio.
- tres tablas: **Tickets abiertos por tipo**, **Tickets vencidos por tipo** y **Tickets
  vencidos por área**.

Sobre la base de la demo, las tres tablas muestran su estado vacío:

```text
Todavía no hay tickets abiertos: cuando llegue el primero, aparece en esta tabla.
Todavía no hay tickets vencidos: ningún ticket abierto pasó su vencimiento.
```

### 6. El borde: un ticket que no existe

El detalle no se rompe con un identificador que no está:

```text
GET /tickets/00000000-0000-4000-8000-000000000000
→ 200, «Volver al board» y «no existe un ticket con ese identificador.»
```

La pantalla responde, nombra el hecho y no filtra internos: es la misma regla de
sanitización que rige en los tools.

### 7. Lo que esta demo prueba

| # | Afirmación de RF18 (panel interno) | Dónde se ve | Ruta |
|---|---|---|---|
| 1 | el panel lo sirve el binario único, en loopback y junto al MCP | paso 0 | `127.0.0.1:3002` |
| 2 | la cuenta Owner la crea el bootstrap, con la contraseña por stdin | paso 0 | `setup --create-owner` |
| 3 | un segundo Owner, una contraseña por argumento, un teléfono inválido o una zona inválida se rechazan sin escribir | paso 0 | `setup` (exit 1) |
| 4 | la zona del negocio se configura con un segundo paso, no combinado | paso 0 | `setup --timezone` |
| 5 | se entra con el correo del Owner y una sesión que vence por inactividad | paso 1 | `GET /login` |
| 6 | el tablero de tickets es la raíz, con filtros por estado, área y asignado | paso 2 | `GET /` |
| 7 | el perfil del negocio se edita desde el panel, sección por sección, y el nombre del setup ya está puesto | paso 3 | `/settings/perfil` |
| 8 | un rechazo en una sección no deja a las otras a medio guardar | paso 3 | `/settings/perfil` |
| 9 | workflows, catálogo, áreas, cuentas, horarios y clientes son pantallas autenticadas | paso 4 | `/workflows`, `/settings/catalogo`, `/settings/areas`, `/settings/staff`, `/settings/horarios`, `/settings/clientes` |
| 10 | el tablero operativo agrupa abiertos y vencidos por tipo y por área y corta las semanas en la zona del negocio | paso 5 | `/reportes` |
| 11 | un ticket inexistente responde con su sentencia, sin filtrar internos | paso 6 | `/tickets/<id>` |

La tabla nombra la ruta de cada afirmación, no un test por criterio: la corrida de F4 fue
manual y esta vez no hay una verificación independiente que citar. La barra sigue siendo la
de siempre: `go test -race ./...`.

### Notas de honestidad (F4)

- **El panel se maneja con navegador porque el repo no tiene driver.** No hay ningún cliente
  HTTP de panel versionado: los tests de `internal/web` usan `httptest` en proceso, que
  sirve para pinear respuestas, no para que alguien recorra el panel. Por eso este guion
  narra lo que el operador vio en pantalla y no trae un script reproducible como F3.
- **La base es un archivo temporal de `mktemp`.** La corrida no toca datos de nadie: la
  cuenta Owner, el perfil y la zona viven en ese archivo y desaparecen con él.
- **`web/dist` es artefacto, nunca fuente.** Se genera con `pnpm --dir web build` y se embebe
  en el binario con `go:embed`; `.gitignore:16` lo ignora, así que no se commitea. Lo
  versionado es el placeholder que permite compilar el paquete antes del primer build.
- **Los reportes se leyeron sobre un negocio sin tickets.** Lo que la corrida prueba son los
  estados vacíos de las tres tablas —incluida la línea de contexto con la zona y el corte de
  12 semanas—, no una tabla con datos. Un negocio con tickets, vencidos y varios tipos no se
  observó acá.
- **De los editores se registró la ruta, el 200 y el título.** El contenido de
  `/workflows`, `/settings/catalogo`, `/settings/areas`, `/settings/staff` y
  `/settings/horarios` no se transcribió: no se inventa su forma.
- **F4 no tuvo corrida de chat.** El panel es la superficie del equipo; el canal de clientes
  sigue siendo el de F1–F3 y su verificación es la de esas demos.
- **Los datos de la corrida son genéricos**: `+5491100000001`, `owner@demo.local`,
  `demo-owner-2026-ok`. Ninguno es una identidad real, y ninguno va a la base de un cliente.
- La demo no reemplaza la suite: `go test -race ./...` es la barra; este guion es la
  narración de lo que el panel ya hace.

## Demo F5 — fidelización: el cliente que se fue y el lead que enfrió

**Objetivo**: ver el sistema recuperar clientes por su cuenta —el recordatorio de inactividad y la
alerta de seguimiento al vendedor— y leer los reportes que lo cuentan, todo desde el binario único.

### 0. Preparación

```bash
pnpm --dir web build                       # estilos del panel (los embebe go:embed)
go build -o /tmp/crm-ai-business ./cmd/server

export MCP_DB_PATH="$(mktemp -d)/f5.db"
export MCP_PORT=3101 PANEL_PORT=3102 MCP_SCHEDULER_TICK=2s   # tick corto: la demo no espera minutos
```

El bootstrap son **dos invocaciones** y la segunda lleva el nombre del negocio, porque en una base
recién migrada el perfil todavía no existe:

```bash
printf 'demo-owner-2026-ok\n' | /tmp/crm-ai-business setup --create-owner \
  --phone=+5491100000001 --email=owner@demo.local --display-name="Duenio Demo" --password-stdin
/tmp/crm-ai-business setup --timezone=America/Argentina/Buenos_Aires --business-name="Negocio Demo"
```

Los dos umbrales son del panel (`/settings/perfil`, sección de fidelización). Para la corrida se
fijaron en 30 días de inactividad y 1 día de seguimiento de lead.

### 1. El lead que enfrió

Un cliente abre su ticket de venta —y no manda `client_id`: **un cliente abre siempre el suyo**—, y
Hermes comparte el link y lo registra:

```bash
curl -s 127.0.0.1:3101/mcp -H 'Content-Type: application/json' -H 'X-Caller-Id: +5491100000002' \
  -d '{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"create_ticket",
       "arguments":{"ticket_type":"venta","motive":"quiere comprar el producto"}}}'

curl -s 127.0.0.1:3101/mcp -H 'Content-Type: application/json' -H 'X-Caller-Id: +5491100000001' \
  -d '{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"mark_sale_link_sent",
       "arguments":{"ticket_id":"<id del ticket>"}}}'
```

El evento queda con el literal exacto `link enviado` y el actor de quien lo registró. **El mismo tool
desde el cliente se rechaza** (`role_not_allowed`): registrar que el link viajó es una operación del
negocio, y un cliente que pudiera hacerlo reiniciaría el reloj del vendedor.

Pasado el umbral sin compra, el tick encola **una** alerta `seguimiento-lead` dirigida a la cuenta
asignada —`get_pending_alerts` la entrega—, y no la repite: cuatro ticks más tarde el conteo es el
mismo.

### 2. El cliente que se fue

Un cliente sin actividad por encima del umbral —en la corrida se backdateó su registro con SQL, porque
una demo no espera 30 días— recibe **un** recordatorio `inactividad` dirigido al cliente, con la misma
propiedad de no-spam. Las dos reglas comparten el tick y fallan por separado: una regla rota no silencia
a la otra.

### 3. Los reportes y el export

Con sesión en el panel (`127.0.0.1:3102`), `/reportes` y `/reportes/fidelizacion` traen las tablas con
**las dos medidas**: tickets (todo contacto) y turnos (uso del servicio). Cada tabla tiene su par de
enlaces de export; los siete reportes responden en los dos formatos:

```bash
curl -s -b jar -o ranking.csv '127.0.0.1:3102/reportes/export?reporte=ranking&formato=csv'
# → Content-Type: text/csv; charset=utf-8
# → Content-Disposition: attachment; filename="ranking-20261209.csv"
# → Cliente,Tickets · todo contacto,Turnos · uso del servicio
#    Cliente Demo (**********0002),1,0
```

Un nombre de reporte fuera de la allowlist responde **400** y no toca ningún caso de uso. Las celdas
que empiezan con `=`, `+`, `-`, `@`, tabulador o CR salen con comilla inicial: el archivo se abre en una
planilla y una fórmula se ejecutaría ahí.

### 4. Lo que esta demo prueba

- El recordatorio de inactividad se emite **una vez** y vuelve a armarse sólo con actividad nueva.
- La alerta de seguimiento llega **al vendedor asignado**, y sin asignado no se emite.
- El productor del evento existe: sin él la regla habría nacido inerte.
- Los reportes y los siete exports dicen **lo mismo que la pantalla**, con los identificadores
  enmascarados.
- La fase entera corre desde el **binario único**, en loopback, sin Node en producción.

### Notas de honestidad

- Las dos ventanas se forzaron **backdateando timestamps con `sqlite3`**: sin eso una demo de
treinta días no se puede narrar. El código que decide no cambió por eso.
- Los identificadores de esta corrida son genéricos (`+5491100000001`, `owner@demo.local`,
  `demo-owner-2026-ok`) y ninguno es una identidad real.
- La medición del barrido a escala (100k tickets / 50k eventos) está en
  `odd/tasks/loyalty-alerts.md`, L17: **121–148 ms**, con el tick por defecto de 60 s.
