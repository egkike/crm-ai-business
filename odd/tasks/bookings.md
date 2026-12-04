# bookings — F3: reservas sobre staff agendable

Abre la Fase 3 (RF10). Tres decisiones de producto del owner fijadas antes del código:
duración configurable por clase de cita con override por ítem, sin overbooking, y
excepciones en ambas direcciones. PRD 1.14.

## Specs

- **S1** — *RF10 verbatim (PRD 1.14)*:

**RF10: Reservas sobre staff agendable (tres clases de cita)**
- **Descripción**: staff con `is_bookable` tiene horarios semanales, excepciones y
  `buffer_min` opcional (traslado/preparación entre reservas). Slots disponibles se calculan
  contra duración, horarios, excepciones, buffer y reservas activas. **Clases de cita**
  (`bookings.kind`): **servicio** presencial, **domicilio** (asistencia técnica, con
  `address` obligatoria) y **delivery** (ventana del negocio, ítem vendido como contexto, con
  `address`). **Duración del agendamiento**: el negocio configura la duración de cada clase
  (`service_min`, `onsite_min`, `delivery_min`); cuando el ítem del catálogo lleva
  `duration_min`, ese valor **sobrescribe** la duración de su clase (el ítem manda si está
  cargado; sin él, manda la clase). Búsqueda de disponibilidad por **staff específico o por
  área** (cualquier staff agendable del área; el sistema elige por earliest-slot o round-robin
  configurado). Dirección: `bookings.address` con pre-carga opcional desde
  `clients.default_address` (+ coordenadas si el Cliente compartió su ubicación por WhatsApp;
  la live location nunca se almacena). **Excepciones en ambas direcciones**:
  `hours_exceptions` declara **bloqueos** (cierran un rango que el horario semanal abría —
  vacaciones, feriados) y **ventanas extra** (abren un rango que el semanal no cubría — un
  sábado especial); el disponible de un día es `horario semanal ∪ ventanas extra − bloqueos`,
  y ante solapamiento **el bloqueo gana**. **Sin overbooking**: dos reservas **activas** no
  pueden solaparse para el mismo staff agendable; el intento se rechaza con error semántico y
  no escribe nada. Crear/cancelar/reprogramar desde chat (cliente) o panel; agenda legible por
  el propio staff.
- **Prioridad**: Must (F3)
- **Criterios de Aceptación**:
  - [ ] Dado un staff agendable con horario 9–13, `service_min=30` y una reserva existente
    10–10:30, cuando se buscan slots de 30 min ese día, entonces 10:00 no aparece y 10:30 sí.
  - [ ] Dado un staff con `buffer_min=30` y una reserva hasta las 10:00, cuando se buscan
    slots ese día, entonces no se ofrece ninguno antes de las 10:30.
  - [ ] Dado un ítem del catálogo con `duration_min=45` y `service_min=30`, cuando se agenda
    una cita de clase servicio con ese ítem, entonces la reserva dura 45 y el slot se calcula
    con 45; con un ítem sin `duration_min`, la misma cita dura 30.
  - [ ] Dado un staff cuyo horario semanal no incluye el sábado y una ventana extra el sábado
    10–14, cuando se buscan slots ese sábado, entonces aparecen los de 10–14 y ninguno fuera
    de ese rango; una ventana extra solapada con un bloqueo no ofrece slots.
  - [ ] Dado un staff con una reserva activa 10–10:30, cuando otro cliente pide ese horario,
    entonces se rechaza con error semántico y no se crea ninguna reserva.
  - [ ] Dado un cliente que pide "que venga un técnico a mi casa", cuando Hermes busca
    disponibilidad por área, entonces obtiene el próximo slot de cualquier staff agendable
    del área y la reserva se crea con `kind=domicilio` y la dirección del cliente.
  - [ ] Dado un delivery de un producto vendido sin tienda online, cuando Hermes agenda
    con el repartidor (staff agendable), entonces la reserva se crea con `kind=delivery`,
    la ventana de `delivery_min` y el ítem como contexto — nunca con la duración del
    producto.
  - [ ] Dado un Cliente que comparte su ubicación por WhatsApp y pide un técnico, cuando
    Hermes agenda la visita, entonces la reserva congela dirección y coordenadas y
    confirma la dirección en texto.
  - [ ] Dado un cliente con reserva activa, cuando pide cancelarla por WhatsApp, entonces
    queda `cancelada` y el slot vuelve a estar disponible.

- **S2** — *Modelo de datos (§3, verbatim)*: las filas que esta feature activa.

| `bookings` | Reservas | client + staff agendable + datetime + estado (activa/cancelada/reprogramada); `kind` (servicio\|domicilio\|delivery) + `address` (obligatoria en domicilio/delivery) + `lat`/`lng` opcionales (congeladas de la ubicación del Cliente); duración: configurada por clase de cita (`service_min`/`onsite_min`/`delivery_min` en `business_profile`); `catalog_items.duration_min` del ítem **sobrescribe** la de su clase cuando está cargado (el ítem es contexto, no la única fuente) |



| `catalog_items` | Catálogo unificado | `kind` (producto\|servicio), nombre, `description` (qué es, corto), `use_cases` **nullable** (qué problemas resuelve, para quién — alimenta el `[RESULTADO]` de RF23 y el FTS), `limitations` **nullable** (qué NO cubre — honestidad pre-venta), precio, `sales_url` nullable (deep-link de compra online), `duration_min` opcional solo para servicios — cuando está cargado **sobrescribe** la duración de su clase de cita al agendar (RF10); no es requisito para ser reservable |

| `business_profile` | Perfil del negocio | nombre, descripción, canales (`messenger_platform`, `messenger_id`), **`phone` (llamadas, distinto del `messenger_id`) + `email` + `website_url` + `social_links` (mapa red→URL, ej. Instagram/Facebook) — datos de contacto y web que Hermes comparte al Cliente que los pide**, **`address` + `lat`/`lng` opcionales + `maps_url`** (ubicación compartible: Hermes la pasa al Cliente que la pide, conduciendo hacia el turno), `online_store_url` opcional (fallback de venta online), `service_min`/`onsite_min`/`delivery_min` (duración por clase de cita — el default del agendamiento, RF10; `default_delivery_min` queda como alias de compatibilidad de `delivery_min`), config de fidelización (umbral de inactividad, umbral de seguimiento de leads) |

## Tasks

| ID | Specs | Work unit | Commit |
|---|---|---|---|
| T1 | S1, S2 | migración v6 + dominio: `bookings`, `schedules`, `hours_exceptions` (bloqueo/extra), minutos por clase en `business_profile`; entidades con `Validate`, ports de repositorio | 4 slices: `a81cf79` (PRD 1.14 + este doc) · `b00f4b1` (migración v6) · `aecf9eb` (entidad `Booking`) · `3d44319` (schedules, excepciones, duración efectiva, ports) |
| T2 | S1 | cálculo de slots (dominio puro): `semanal ∪ extra − bloqueos`, `buffer_min`, duración efectiva (clase, con override del ítem); tabla de casos de borde | 3 slices: `dcc991d` (changelog 1.14 en orden) · `4766f06` (instante canónico + bound único) · `7cdc15a` (slots) |
| T3 | S1 | use cases: crear/cancelar/reprogramar con la invariante de no-solapamiento (rechazo semántico, sin escritura), resolución por staff o por área (earliest-slot / round-robin), doble RBAC | 4 slices: `635a543` (adapter de reservas, guard en el write) · `1d60aae` (horarios y excepciones) · `b93a48c` (use cases) · `554a854` (corrección CRITICAL del review) |
| T4 | S1, S2 | tools MCP de reservas **en tres slices**: **T4a** zona horaria del negocio en `business_profile` (migración v7, port `BusinessTimezoneStore`, adapter con upsert de la fila única, `time/tzdata` embebido, subcomando `setup --timezone=<IANA>` y resolución al arrancar) · **T4b** `get_availability`, `create_booking`, `cancel_booking`, `reschedule_booking` + wiring y `Access` por tool + `R3-cancel-readback-race` · **T4c** `list_agenda` (use case nuevo: cliente → las suyas, staff → su agenda, admin/owner → todas) + tool + RBAC | 3 slices: `6561d03` (T4a, #110) · `709468b` (T4b, #112) · `4bed359` (T4c, #114) |
| T5 | S1 | tools de administración del staff agendable **en dos unidades**: **T5a** `usecase.ScheduleAdmin` (semana, excepciones con dirección explícita, orden canónico) + guard de `buffer_min` al guardar + `SaveBufferMin` + rotación por área contando sólo `activa` · **T5b** los cuatro tools MCP (Owner/Admin, doble barrera) + `R3-area-off-grid-false-slot-taken` | 2 units: `a488070` (T5a, #119) · `c48a616` (T5b, #118) |
| T6 | S1 | docs (`docs/demo.md` §F3) + DoD verificado end-to-end + cierre de la fase | issue #122 (+ los tests de las rutas fusionadas en `32dd238`, #123) |
| T7 | S1 | **pre-carga de dirección de RF10** (reabre un requisito opcional que había quedado declarado como brecha): migración v8 con `clients.default_address/default_lat/default_lng`, `register_client` acepta la dirección opcional del propio cliente (seam anónimo: hay que actualizar su contrato en `AGENTS.md`), y `CreateBooking` completa `address`/coordenadas desde el cliente cuando la reserva es `domicilio` o `delivery` y no vinieron en el request | `ddc5d54` (#131) + advisories `8c3ac20` (#133) |

## Log

- **L1** — Pedido del owner (verbatim): «1. configurable por clase de cita. 2. sin overbooking.
  3. ambas» y, ante la elección entre dos lecturas de (1): «Hagamos la B) Clase es el default,
  duration_min del ítem sobreescribe si está cargado. Más flexible, dos lugares.»
- **L2** — Registro de la decisión (PRD 1.14): (a) `service_min`/`onsite_min`/`delivery_min`
  son el default del agendamiento y `catalog_items.duration_min` **sobreescribe** cuando está
  cargado; (b) dos reservas activas no pueden solaparse para el mismo staff — el PRD era mudo
  y ahora lo dice, con rechazo semántico y sin escritura parcial; (c) `hours_exceptions`
  declara bloqueos **y** ventanas extra, con `semanal ∪ extra − bloqueos` y el bloqueo ganando.
- **L3** — Riesgo declarado de F3: `Risk: item 1 (migración v6: crea tablas, toca
  `business_profile` y agrega FKs desde `bookings`) + item 3 (los tools MCP de reservas son
  contrato que Hermes consume)`. Verificación: migración testeada sobre DB v5 real, tests por
  capa, verifier independiente y review nativo por work unit.
- **L4** — T1 entregado en **4 slices** (2.336 líneas autoradas en total: el unit de
  migración + dominio no entra en un slice de ~400 líneas, y separar cada concepto de sus
  tests dejaría commits sin evidencia). Cortes: (1) PRD 1.14 + este documento; (2) migración
  v6 (schema + invariantes de tabla + migración sobre archivo v5 real + la aserción del head
  vuelta head-proof); (3) entidad `Booking` con sus validaciones y tabla de casos; (4)
  `ScheduleEntry`/`HoursException`/`EffectiveDuration` y los tres ports de repositorio. RED
  observado en cada slice: `falta la tabla "schedules"/"hours_exceptions"/"bookings"`,
  `no such table: bookings`, `no such column: default_delivery_min`, y el paquete `domain`
  fallando el build con `undefined: Booking`. GREEN del bar completo: `gofmt` limpio,
  `go vet` limpio, `golangci-lint 0 issues`, `go build` ok, `go test -race ./...` verde en los
  8 paquetes (319 PASS, 0 FAIL).
- **L5** — Dos hallazgos del worker que cambiaron el alcance, confirmados por el parent antes
  de aceptar: (a) `accounts.is_bookable` y `accounts.buffer_min` **no existían** en el schema
  (solo estaban documentados como diferidos a F3), así que se pliegan en **v6** en lugar de
  arrastrar una v7; (b) `schema_workflow_test.go` pinneaba el head de migraciones al literal
  `5` — se volvió head-proof (`migrations[len(migrations)-1].version`) conservando la
  intención de F2. `default_delivery_min` tampoco existía: se crea en v6 como alias de
  compatibilidad de `delivery_min` (se lee sólo cuando `delivery_min` es NULL).
- **L6** — Contratos que T3 hereda y debe implementar en el adapter, no re-decidir: el
  no-solapamiento se enforca en el write (sólo filas `activa` colisionan) y reprogramar
  supersede la fila vieja a `reprogramada` e inserta una nueva `activa`, de modo que
  cancelar libera el slot y la historia no se reutiliza. `buffer_min` acepta hasta 1440, lo
  que por configuración haría inalcanzable un día entero: es política de T2/T5, no de schema.
- **L7** — T2 entregado en 3 slices (1.399 líneas). El bloqueante que el review de T1 marcó
  (`R3-mixed-instant-precision`) se cerró primero: `NormalizeInstant` acepta cualquier
  precisión u offset RFC3339 y emite la forma exacta que guarda el schema (UTC,
  milisegundos, `Z` = `strftime('%Y-%m-%dT%H:%M:%fZ')`), y `Booking.Validate` ahora **exige**
  esa forma en vez de tolerar fragmentos. Verificado contra el repositorio: todas las marcas
  de tiempo se escriben con ese `strftime`, así que el endurecimiento no rompe ninguna
  lectura. Los dígitos sub-milisegundo se truncan (nunca se redondean) y el lector tolerante
  queda para filas ya en disco.
- **L8** — Lectura del buffer, confirmada con aritmética antes de aceptarla: cada reserva se
  infla `buffer_min` de **ambos lados**, y eso da exactamente **un** buffer entre dos turnos
  consecutivos (la reserva candidata también necesita su buffer de cada lado). No duplica la
  espera. Corolario documentado: antes del primer turno del día hay buffer, que es lo que
  corresponde si el buffer representa traslado/preparación del staff.
- **L9** — Evidencia de T2: RED observado en cada pieza (`undefined: InstantLayout` /
  `NormalizeInstant`, build fail de `slots_test` por `undefined: SlotQuery`, y 7 subtests de
  `Booking` rojos por el formato laxo). GREEN: **335 PASS, 0 FAIL** con `-race` en los 8
  paquetes (`gofmt`/`vet`/`golangci-lint 0 issues`/`build` limpios). Primer verde de slots
  destapó dos defectos en los fixtures del propio worker (comparación nil vs vacío y una fila
  que omitía 10:30 teniendo razón la implementación) — corregidos.
- **L10** — Deudas registradas para el próximo touch: DST de *fall-back* (hora repetida) no
  está pinneado (el dedupe lo cubre, falta el test); `buffer_min=1440` sigue siendo aceptado
  por la config (política de T5, no aritmética de slots); y el contrato de filtrado por rango
  de `BookingStore.BookingsByAccount`/`ScheduleStore.ListExceptions` no está probado en T2
  (slots re-verifica por día, así que un input más ancho es correcto pero más lento).
- **L11** — T3 entregado (issue **#92**; el issue de la fase #88 queda como umbrella, no se
  cierra). El review `review-69e9947ad3130528` levantó un **CRITICAL** que corregí antes de
  aprobar: un request con `StaffID` **y** `Area` tomaba el staff y descartaba el área en
  silencio (el carrier lo documentaba y nadie lo enforceaba). Guard aplicado en los dos
  resolvers, con test que asegura que el rechazo no escribe. Evidencia: 1013 PASS / 0 FAIL con
  `-race` en los 8 paquetes; el test de dos inserts concurrentes del mismo slot corre 5×
  estable (una fila, un error semántico).
- **L12** — Error de proceso propio, registrado: usé el issue de la fase (#88) para T1, T2 y
  T3 en lugar de abrir uno por work unit, y #88 se cerró con el PR de T1 — así que el PR de T3
  quedó sin linkage válido y el gate no podía validarlo. Desde T3 en adelante cada work unit
  abre su propio issue (`type:*` + `status:approved`) y el de la fase se referencia sin
  keyword de cierre.
- **L13** — Incidente de CI (2026-12-02): tres runs `pull_request_target` (`pr-gate` ×2 y
  `close-unsolicited-prs`) terminaron en `startup_failure` con **cero jobs** para el SHA
  `554a854`, y GitHub **se niega a reintentarlos** (`cannot be retried`). El `ci` real del
  mismo commit pasó. Se resolvió empujando un commit nuevo (un `startup_failure` no se
  re-ejecuta; un push/edición genera un run nuevo). Si reaparece en un SHA ya congelado, la
  ruta del canon es revisar el run antes de tocar el ruleset.

- **L14** — T4 se parte en tres slices (2026-12-03, issue **#110** para el primero) porque el
  unit original mezclaba tres superficies que se revisan distinto: `T4a` (datos + bootstrap de
  la zona horaria), `T4b` (cuatro tools de reservas) y `T4c` (`list_agenda`, que necesita un use
  case que todavía no existe). Decisiones del owner que fijan el alcance de `T4a`:
  - **La zona horaria es dato del negocio, no del despliegue**: vive en `business_profile` y se
    configura desde el panel interno. Pero el panel es la fase 4 y no existe todavía
    (`internal/web` y `web/` no están en el árbol), así que el canon de bootstrap
    —*"bootstrap is a minimal CLI (`setup --create-owner`); everything else is configured from
    the internal panel"*— se cumple creando el subcomando `setup --timezone=<IANA>`: cuando
    llegue F4, el form del panel escribe la misma columna y el subcomando queda como bootstrap.
  - Un servidor **no** se niega a arrancar por este campo: tickets, catálogo y alerts no tienen
    nada que ver. Arranca con un warning y son los tools de reservas los que rechazan con error
    semántico hasta que alguien corra `setup --timezone`.
  - El fail-closed es de la escritura: un nombre que `time.LoadLocation` no puede cargar se
    rechaza sin escribir, y la fila única se crea con nombre de negocio (sin perfil no hay dónde
    guardar, y nada en el producto crea ese perfil todavía).
  - Rotación por área (para T5): una reserva **cancelada no cuenta** como "recibir una reserva".

- **L15** — T4a entregado en **dos slices** (~500 líneas cada uno) porque el unit completo daba
  ~1.145 líneas contra la guía de ~400: slice 1 = doc + migración v7 + port + adapter, slice 2 =
  `cmd/server` (tzdata, subcomando, resolución al arrancar). Defecto de repo que apareció acá y
  que conviene tener presente: `.gitignore:38` tenía un `server` pelado que matcheaba el
  **directorio** `cmd/server/`, así que los dos archivos nuevos del slice quedaban ignorados —
  `git status` se veía limpio y `git add` los rechazaba en silencio. Corregido a `/server`
  (binario suelto en la raíz). Corolario operativo: con archivos nuevos, `git status` limpio no
  prueba que el cambio esté entero; se verifica con `git status --ignored` o `git add -n`.
  Evidencia de T4a: 8/8 paquetes con `-race`, `golangci-lint` 0 issues, `gofmt`/`vet`/`build`
  limpios; la fila T4 estrena SHAs cuando T4b toque este doc.

- **L16** — T4b entregado (issue **#112**) en **tres slices** de commits, porque el unit completo
  dio ~2.294 líneas: (1) `5fc84f4` atomicidad del cancel, (2) `ed7b616` `BookingDeps.Zone` como
  `BusinessZone{Location, Configured}`, (3) `c07c087` los cuatro tools + wiring + composición.
  Decisiones que quedan fijadas acá:
  - **Horizonte de disponibilidad** (confirmado por el owner, 2026-12-03): default **7 días**
    cuando el cliente no acota, tope duro **60 días** por request, y `to` +
    `horizon_days` mutuamente excluyentes. RF10 no lo fijaba; ahora sí.
  - `R3-cancel-readback-race` cerrado: el UPDATE guardado y su lectura son una sola sentencia
    (`UPDATE … RETURNING`), y el fallback de lectura sólo corre en la rama donde **no** se
    escribió nada — por eso no reabre la carrera.
  - Un `*time.Location` pelado no distinguía "el negocio no configuró zona" de "el wiring se
    olvidó de pasarla"; el par `BusinessZone{Location, Configured}` sí, y el constructor rechaza
    combinaciones contradictorias. El RBAC se decide **antes** de la zona, así un caller no
    autorizado no aprende nada de la configuración.
  - Sin zona configurada el server arranca (contrato de T4a) y los cuatro tools rechazan con el
    mismo `business_timezone_missing` nombrando `setup --timezone`, probado sobre el handler
    compuesto, no sólo en el use case.
  - Evidencia: 9/9 paquetes con `-race`, 1.107 entradas de test, 386 top-level PASS, 0 FAIL;
    `golangci-lint` 0 issues, `gofmt`/`vet`/`build` limpios. RED observado en las cuatro piezas
    (cancel con trigger, `BusinessZone` por build, transport por build, composición por
    comportamiento).

- **L17** — T4c entregado (issue **#114**) en **tres slices** (~1.287 líneas): use case de agenda
  (`ListAgenda` + narrowing por rol), lectura de ventana ancho-negocio en el adapter, y el tool
  `list_agenda` + wiring + el cierre del advisory de `notes`. Decisiones que quedan fijadas:
  - **Narrowing por rol, antes de la zona**: cliente → sólo las suyas (pedir la de otro es
    rechazo semántico, no lista vacía); staff → la suya y no puede nombrar otro staff ni filtrar
    por cliente; owner/admin → todas, con **un** filtro opcional: `staff_id` y `client_id` juntos
    se rechazan en vez de elegir uno en silencio.
  - **Ventana en la zona del negocio**: el rango se ajusta a medianoches locales
    (`time.Date(..., day+1, 0,0,0,0, loc)`, que es la forma DST-safe de avanzar un día) y cada
    entrada lleva su día local, así una reserva cerca de medianoche cae en el día que el negocio
    vive, no en el UTC.
  - `R1-notes-schema-length` cerrado en la misma unidad (regla 11): `maxLength: 2000` se aplica
    contando runas y 2001 rechaza con `invalid_arguments` sin escribir. `R1-coordinates-unbounded`
    queda **no action (verified)**: la guarda existe en `domain.Booking.Validate`, fuera del diff
    que el lente miró.
  - `BookingReader` gana `BookingsOfBusiness` (lo exige la lectura owner/admin); los dobles de
    test lo implementan y la aserción `_ usecase.BookingReader` del adapter lo pinnea.
  - Evidencia: 8/8 paquetes con `-race`, 396 top-level PASS, 0 FAIL; `golangci-lint` 0 issues;
    RED observado en las cinco piezas (build en use case/repo/transport/composición, y 2001
    aceptado antes del fix).

- **L18** — T5 entregado en **dos unidades** (~2.96k líneas en total, partido por presupuesto de
  lente: un candidato único de ese tamaño arriesgaba `lens_context_budget_exceeded`, que es un
  stop **terminal**): T5a `a488070` (#119, #120) y T5b `c48a616` (#118, #121). Riders verificados
  contra el código **antes** de implementarlos (regla 14), con veredictos distintos en cada uno:
  - **DST fall-back**: real — estaba sin pin­near (deuda L10). Se cerró con un characterization pin;
    no hizo falta tocar producción.
  - **`appendFragmentSlots` arranca la grilla en `max(inicio, From)`**: **OBSOLETO**. Contradice la
    regla 5 documentada de T2 y su test ("el slot entero debe caer en la ventana pedida"); aplicarlo
    habría ofrecido arranques fuera de grilla y chocado con el rechazo off-grid que agrega T5b. El
    rider pedía romper el diseño: obedecerlo a ciegas era el defecto.
  - **`R3-area-off-grid-false-slot-taken`**: real — 10:15 decía "ese horario ya está tomado" y ahora
    son dos errores distintos (fuera de grilla vs ocupado).
  - **`R3-rotation-counts-cancelled`**: real — la rotación cuenta sólo reservas `activa`.
- **L19** — Cierre de F3 con **DoD verificado por un verificador independiente** (no el padre) sobre
  `c48a616`: **6 PASS / 3 PARTIAL**, cero FAIL. Los tres PARTIAL eran falta de evidencia, no
  defectos: las mitades estaban pinneadas y los caminos fusionados que RF10 describe no. Se
  cerraron con cuatro tests (#123 → `32dd238`), cada uno mostrado RED por una mutación temporal de
  producción que se revirtió, así que F3 queda en **9 PASS**. Brechas que quedan declaradas y no se
  maquillan:
  - **Pre-carga desde `clients.default_address`**: NO implementada (columnas diferidas en
    `internal/db/schema.go:334-336`, nada lee `clients` para completar una reserva). RF10 la marca
    *opcional*; va como unidad propia en el backlog.
  - **Panel interno**: F4, no existe — la configuración del negocio (minutos por clase) se siembra
    por SQL en la demo, igual que las cuentas en F2.
  - **"Confirma la dirección en texto"**: lo emite Hermes; este repo congela y ecoa la dirección, que
    es lo verificable acá.
  - **`round-robin`** es una selección por request, no una configuración persistida del negocio.
  - `R1-buffer-week-non-atomic` (advisory de T5a): buffer y semana son dos escrituras sin transacción
    común; el review lo confirmó y quedó como fila de backlog con su disposición.
- **L20** — Evidencia de los slices de cierre: los tests de las rutas fusionadas son `32dd238`
  (#123) y este commit de docs es la unidad T6 (#122).
- **L21** — **T7 entregado y sus advisories cerrados** (`ddc5d54`, PR #131, review
  `review-4752ce9307f33209`): la pre-carga desde `clients.default_address` dejó de ser brecha —
  `register_client` acepta la dirección opcional del propio cliente y `CreateBooking` completa
  `address`/coordenadas en `domicilio`/`delivery` cuando el request no las trae. Los advisories
  del review se pagaron en dos unidades: las correcciones de código (`R4-002`: una lectura
  fallida del lugar del cliente queda como error interno y nunca se lee como "no tiene lugar
  guardado"; `prefill-address-write-after-insert`: `CreateClientWithAddress` escribe la fila y
  su lugar en una sola transacción; `R3-004`: las cotas publicadas de lat/lng se validan en el
  decoder y el schema se construye desde las mismas constantes) y los dos comentarios que
  describían un diseño que el código ya no tiene (`8c3ac20`, #133). Este renglón **supersede**
  la viñeta de L19 que declaraba la pre-carga como NO implementada: L19 queda como la foto
  honesta del cierre de T6, antes de T7.
