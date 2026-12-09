# loyalty-alerts — F5

Fase 5 del PRD (`docs/PRD.md` §7, «Fase 5: loyalty-alerts», Estimación M): el sistema recupera
clientes inactivos y reporta la salud del negocio. Los `S#` de abajo citan el PRD **verbatim**;
no se parafrasea ni se agrega nada que el PRD no pida.

## Specs

### S1 — RF12, descripción (`docs/PRD.md:555-558`)

> reportes de reincidencia, clientes inactivos y ranking de consumo;
> recordatorio automático de inactividad (umbral configurable en `business_profile`)
> genera una alerta pendiente que Hermes entrega al cliente por su canal.

### S2 — RF12, criterio de aceptación (`docs/PRD.md:562-564`)

> Dado un cliente sin actividad por encima del umbral configurado, cuando corre el
> scheduler, entonces se genera una única alerta de inactividad (sin spam: no repite
> hasta que haya actividad nueva y vuelva a cruzar el umbral).

Es el **único** criterio Gherkin de RF12: los reportes de reincidencia/inactivos/ranking de S1
no traen criterios propios; su contrato observable se pineará por lo que S3 enumera.

### S3 — RF17, descripción (`docs/PRD.md:592-595`)

> dashboard operativo (tickets abiertos/overdue por tipo, área y SLA,
> actividad de clientes, reincidencia, inactivos, ranking) + export CSV/JSON por
> reporte + gráficos simples de tendencia semanal.

### S4 — RF17, prioridad (`docs/PRD.md:596`)

> Must (F4 base / F5 fidelización + export)

### S5 — Fase 5, entregable 1 (`docs/PRD.md:851`)

> Recordatorios automáticos de inactividad (umbral configurable) como alertas pendientes.

### S6 — Fase 5, entregable 2 (`docs/PRD.md:852-853`)

> Seguimiento de leads: alerta `seguimiento-lead` al vendedor asignado si no hay compra
> confirmada tras el umbral configurable.

### S7 — Fase 5, entregable 3 (`docs/PRD.md:854-855`)

> Reportes de fidelización (reincidencia, inactivos, ranking) + export CSV/JSON + gráficos
> simples en el panel.

### S8 — Fase 5, Definition of Done (`docs/PRD.md:859`)

> RF12 y RF17 completos verificados (incluido no-spam del recordatorio).

### S9 — RF23, criterio de aceptación del seguimiento de leads (`docs/PRD.md:700-702`)

> Dado un ticket 'venta' con link enviado y sin compra confirmada pasado el umbral,
> cuando corre el scheduler, entonces genera una única alerta `seguimiento-lead` al
> vendedor asignado (sin repetir hasta nueva actividad).

### S10 — RF23, prioridad, parte que cae en F5 (`docs/PRD.md:689`)

> Must (F1 doctrina en skill base, F2 plantilla 'venta', F5 seguimiento-lead)

### S11 — §3.7, tipos de alerta (`docs/PRD.md:273`)

> tipo (overdue/on-enter/on-exit/inactividad/nuevo-ticket/posible-duplicado/seguimiento-lead),
> target (cliente o account), estado (pending/sent), payload

### S12 — §3.7, perfil del negocio, config de fidelización (`docs/PRD.md:264`)

> config de fidelización (umbral de inactividad, umbral de seguimiento de leads)

### S13 — Contrato de entrega de alertas (ya implementado en F2; lo consumen S2 y S9)

Prioridad del RF que define las alertas pendientes (`docs/PRD.md:551`):

> Must (F2 esqueleto, F5 inactividad)

Criterios de aceptación (`docs/PRD.md:553-559`):

> Dada una alerta pendiente, cuando Hermes consulta y entrega, entonces queda
> `sent` y no se re-entrega en la siguiente pasada.
>
> Dado Hermes caído 2 horas, cuando vuelve, entonces recibe todas las alertas
> acumuladas en orden, sin duplicados.

No se reimplementa: se pinea como invariante de regresión de las dos alertas nuevas.

## Tasks

Cada tarea es una unidad de trabajo revisable (~≤400 líneas cambiadas) con sus tests y su
documentación en el mismo commit. La columna `Commit` se completa al entregar. La migración 13
**no** es una tarea de esta fase: va como candidata propia con su verificador (L5).

| ID | Specs | Ruta | Commit | Tarea |
|---|---|---|---|---|
| T1 | S1, S2, S5, S12, S13 | inline | — | **Regla de inactividad en el scheduler.** Puerto + adapter: lectura de clientes inactivos y alta de la alerta `inactividad` con dedupe por `(client_id, instante de actividad)` — sin columna nueva, el mismo patrón de `insertOverdueAlert`. La «actividad» se **deriva** (no hay `last_activity` en `clients`: `schema.go:460-467`) y la derivación se documenta en el contrato del puerto. Caso de uso con la regla del umbral (`business_profile.inactivity_days`, `schema.go:612`) y cableado en el tick único (`cmd/server/main.go:120`). Test observable: una sola alerta por cliente; actividad nueva + nuevo cruce del umbral ⇒ segunda alerta. Cierra la fila `inactivity-threshold-has-no-consumer` y la `dashboard-header-comment-stale` en este mismo commit. |
| T2 | S1, S3, S7 | inline | — | **Lectura de reportes de fidelización.** Puerto + adapter para reincidencia, inactivos y ranking, con la misma ventana por semanas del tablero (`domain.MaxReportWeeks`, `reports.go:214`) y el mismo `ticketIsOpen` derivado (`repository/tickets.go:70`). **Las dos medidas (L7)**: cada fila de cliente lleva su cantidad de tickets y su cantidad de turnos, y el ranking ordena por turnos con desempate por tickets y luego por id. La sección de inactivos **consume el mismo `domain.InactivityStore.ListInactiveClients` de T1** — no se duplica la derivación de actividad. Caso de uso con `requireDashboardReader` (`usecase/dashboard.go:105`). Tests en las dos capas: borde de la ventana, cliente sin actividad, y el orden del ranking con desempate determinista. |
| T3 | S3, S7 | inline | — | **Pantalla `/reportes/fidelizacion`** — **se entrega en la misma unidad que T2**, porque una lectura de reporte sin pantalla es código muerto. Ruta nueva junto a `/reportes` (`handler.go:305`), plantilla autónoma como las demás (no hay layout base), tablas + barras simples de tendencia, estados vacíos, enlace desde `/reportes`. La tabla de reincidencia y la del ranking muestran **las dos columnas** —tickets y turnos— y dicen qué mide cada una (L7). Los identificadores de cliente salen enmascarados (`auth.MaskIdentifier`), nunca verbatim. Test de handler: 200 autenticado, 302 sin sesión, y estado vacío sin filas. |
| T4 | S3, S7 | inline | — | **Export CSV/JSON por reporte.** RF17 pide export **por reporte**, así que cubre los cuatro del tablero y los tres de fidelización desde una allowlist estricta de nombres (nunca despacho por input libre). Encabezados `Content-Type`/`Content-Disposition` y guard de inyección de fórmulas en CSV (celdas que empiezan con `=`, `+`, `-`, `@`). Tests: ambos formatos por reporte, allowlist rechazando un nombre desconocido, y el guard de fórmula. |
| T5 | S6, S9, S10 | inline | — | **Alerta `seguimiento-lead`.** Tickets de tipo 'venta' con el evento 'link enviado' (`domain/workflow.go:426-430`), sin transición terminal y pasado `business_profile.lead_followup_days` (`schema.go:613`) ⇒ una alerta cuyo target es la cuenta asignada; dedupe por `(ticket_id, instante del último evento)` para el «sin repetir hasta nueva actividad». Test observable: una sola alerta; ticket reabierto con actividad nueva vuelve a poder alertar. |
| T5b | S9, S6 | inline | — | **Productor del evento `link enviado`** — hallazgo de T5: el vocabulario de eventos es abierto (`internal/application/dto/ticket.go:191`) pero **sólo se escriben `creado`, `nota`, `transicion` y `asignacion`**; ningún camino del producto registra el evento que RF23 exige («comparte el link directo del ítem y registra el evento 'link enviado' en el ticket de venta»). Sin productor, la alerta de T5 nace muerta igual que el umbral: una herramienta MCP que registre ese evento sobre un ticket de tipo 'venta' (asignado, con su RBAC y su test), definiendo `dto.TicketEventKindSaleLink = "link enviado"` como única ortografía. Es un agregado, no un cambio de contrato. |
| T6 | S8 | inline | — | **Cierre de F5.** DoD corrido end-to-end sobre el binario único (inactividad y seguimiento disparando una sola vez; los siete reportes exportando en los dos formatos), README/roadmap al día, `docs/demo.md` con la corrida, filas del backlog de la fase cerradas con evidencia `archivo:línea`. |

Filas del backlog que esta fase **no** cierra, con su razón: `merge-closes-only-absorbed-duplicate-alerts`
(cuelga del productor de `posible-duplicado`, que F5 no cablea) y `trend-skips-non-canonical-silently`
(necesita decisión de producto antes de tocar la tendencia).

## Log

- **L1** (owner, verbatim): «Dale... luz verde para F5»
- **L2** — Autorización y alcance previos: el hand-off `crm-ai-business/handoff` (Engram obs.
  1886, rev. 18) fija «**PRÓXIMO — F5**: RF12 (fidelización: reincidencia, inactivos, ranking)
  y RF17 completo (export CSV/JSON y métricas), con la migración 13 como candidata propia y
  con su verificador. Empezar por el borrador del issue.» El owner dio luz verde sobre ese
  alcance, presentado y aceptado en la sesión de apertura.
- **L3** — Diferencia detectada al leer el PRD: la Fase 5 lista **tres** entregables y el
  hand-off nombraba dos. El tercero —«Seguimiento de leads: alerta `seguimiento-lead` al
  vendedor asignado» (S6)— es canon del PRD y su prioridad lo asigna a F5 (S10), así que entra
  al alcance; no es una decisión abierta ni un agregado del agente. Queda registrado acá
  porque agranda la fase y el owner puede partirlo en dos candidatos.
- **L4** — Decisión del owner (2026-12-08, misma sesión), ante la diferencia de L3: **«F5
  completa: inactividad + reportes/export + seguimiento-lead»**. Un solo issue y una sola rama
  para la fase; un PR por unidad de trabajo. El scheduler lleva sus dos reglas juntas
  —inactividad (S2) y `seguimiento-lead` (S9)— sobre el mismo tick y con el mismo invariante de
  no-spam pineado para las dos.
- **L5** — Alcance negativo verificado, no supuesto: **F5 no necesita migración.**
  `business_profile` ya declara los dos umbrales —`inactivity_days` (`internal/db/schema.go:612`)
  y `lead_followup_days` (`:613`)— y la tabla `alerts` ya admite los siete `kind` del PRD
  (`:992`). La migración 13 (rebuild de `accounts`/`business_profile`/`ticket_types`, UNIQUE de
  nombre de tipo, CHECK de nombre de área) sigue siendo candidata propia, fuera de este
  documento.
- **L6** — Superficies medidas antes de descomponer (exploración read-only sobre `main @ 29d4e6d`):
  el scheduler sólo produce `overdue` (`usecase/alerts.go:339`); `inactividad` y
  `seguimiento-lead` están declarados y **nunca** producidos (`domain/ports.go:328,340`); no hay
  lectura de actividad por cliente, ni puerto de reincidencia/ranking, ni handler de export en
  `internal/web`. `internal/web/dashboard.go:78` ya reserva el lugar del export de F5.
- **L7** — Decisión del owner (2026-12-08) sobre la unidad de medida que RF12 no define: **«las
  dos medidas, declaradas en la pantalla»**. La reincidencia y el ranking llevan cantidad de
  tickets **y** cantidad de turnos en columnas separadas, y el orden del ranking es por turnos
  con desempate por tickets y luego por id. Motivo: tickets mide contacto (todo contacto genera
  ticket, incluida la consulta) y turnos mide uso del servicio; un reporte con una sola de las
  dos columnas deja al owner sin poder distinguir «consulta mucho» de «compra mucho».
- **L8** — **T1 entregada** en `7fd3664`: puerto `domain.InactivityStore`, adapter
  `repository.InactivityRepo`, `usecase.InactivitySweeper`, `scheduler.MultiSweeper` y el cableado en
  `cmd/server`. Tests en las tres capas (29 en total, 18 nuevos) y barrido medido en **~25,2 ms**
  sobre 2k clientes / 4k tickets / 8k eventos / 2k turnos. Cierra `inactivity-threshold-has-no-consumer`
  y `dashboard-header-comment-stale`. **Desviación registrada**: la unidad pesó **1615 líneas**
  autoradas en un commit contra la rebanada de ~400 de AGENTS.md — 790 de ellas son los dos
  archivos de test, y el resto es una sola regla de negocio. No se partió en commits artificiales:
  el candidato entra en el presupuesto de contexto del reviewer (~3,2k líneas) y la fase elige su
  forma de entrega al publicar (un PR por unidad). Si una unidad futura vuelve a pasar las ~800
  líneas, el corte es por capa (puerto+adapter / caso de uso+tick / docs) **antes** de commitear.
- **L9** — **T1 entregada a `main`**: PR #209 squash-mergeada en `2ffe45b`, issue #208 cerrado por
  el `Closes`, rama borrada. CI de `main` **verde sobre ese SHA exacto** (run 48352512344 y su run
  de `main`: gofmt, vet, lint, `go build`, `go test -race`, sonda de techo sin `-race`, self-test
  del guard de identificadores y el escaneo). Recibo `review-41a737441d4ac8aa` quemado antes del
  merge; sus tres advisories (R3-001/2/3) entran al backlog en el commit de la unidad siguiente,
  que es T2.
- **L10** — **T2+T3 entregadas como una sola unidad** (lectura + pantalla, `feat/loyalty-reports`).
  La lectura: `domain.LoyaltyStore` con `ClientActivity`, adapter con UN CTE `client_measures`
  compartido por las dos sentencias (reincidencia ≥2 tickets o ≥2 turnos; ranking acotado), ventana
  semiabierta que reusa `weeklyBounds` —una sola implementación de la regla del lunes—, `merged_into`
  excluido, turnos sólo en `activa`. La pantalla: `GET /reportes/fidelizacion` con la dependencia
  **obligatoria y validada** (16 literales de fixture tocados por decisión del padre: hacerla opcional
  habría contradicho el advisory de T7) y las dos columnas de L7 con su leyenda.
  **Desviación registrada**: 2312 líneas autoradas (1207 son tests). Se commitea **en dos capas**
  —lectura y panel— porque una lectura sin pantalla es código muerto y las dos juntas no caben en una
  rebanada de 400; el corte por capa es el que L8 dejó fijado.
  **Decisiones que el padre acepta y deja escritas**: (a) el carrier vive en `usecase.LoyaltyReport`,
  no en `dto.*` como el tablero, porque `internal/application/dto` no estaba en las superficies —
  precedente `LoginResult`; si una unidad futura toca el panel de reportes, se mueve junto. (b)
  `loyaltyBounds` reusa `weeklyBounds` y hereda su texto de rechazo, que nombra «la tendencia semanal»:
  es una frase de cableado que ninguna persona lee, y duplicar la regla del lunes costaba más que
  corregir el sustantivo en una unidad que ya toque `reports.go`. (c) El test del panel que prueba que
  un identificador crudo no aparece pina el documento actual con el carrier ya enmascarado: la prueba
  **fuerte** de la máscara es la del caso de uso, y así está declarado en la cabecera del test.
- **L11** — **T2+T3 entregadas a `main`**: PR #210 squash-mergeada en `0a4531b`, CI de `main` verde
  sobre ese SHA exacto. Recibo `review-2de1e4cc9f8d048f` quemado antes del merge; sus tres advisories
  (R3-001/2/3) entran al backlog en el commit de T4.
- **L12** — **T4 entregada** (export CSV/JSON por reporte): `GET /reportes/export` con allowlist
  estricta de siete slugs resuelta ANTES de tocar un caso de uso, CSV por `encoding/csv` con citado
  RFC 4180 y guard de fórmulas, `Content-Disposition` armado sólo con el slug y el instante de la
  lectura, JSON tipado, `no-store` en los dos, y las mismas vistas que las pantallas para que el
  archivo diga exactamente lo mismo que el documento. `?semanas` se lee con el parser existente y su
  misma sentencia.
  **Evidencia del guard, por mutación y mía**: desactivar el prefijo de `guardExportCell` hace fallar
  `TestTheFormulaGuardNeutralizesEveryTrigger`; restaurar el archivo byte a byte lo vuelve a poner en
  verde (`cmp` OK).
  **Desviación registrada, no reparada**: el writer NO trabajó test-first en esta unidad
  (implementación antes que tests) y así lo declaró; no se inventó RED retroactivo. La pieza crítica
  tiene evidencia por mutación; el resto de la matriz queda con el registro honesto.
  **Defecto del padre corregido**: el brief pedía comentarios en español y el paquete los tiene en
  inglés; `export.go` quedó como el único archivo en español y se tradujo —prueba mecánica: el hash de
  las líneas ejecutables es idéntico antes y después—, dejando en español sólo la superficie de
  producto (errores semánticos, encabezados CSV, copia de pantalla).
  **Donde el writer tuvo razón contra el brief**: sin sesión el panel responde **303**, no 302; siguió
  el código. Y los estados de rechazo (400/403/409) son una decisión de transporte que el spec no
  fijaba; queda escrita acá.
  **Tamaño**: 1148 líneas autoradas en un commit (759 ejecutables). No hay corte por capa natural —código
  y tests de la misma unidad—, así que excede la guía sin partirse; queda registrado.
- **L13** — **T4 entregada a `main`** (`b5651af`, PR #211, CI de `main` verde sobre ese SHA) y **hallazgo
  que cambia el alcance de T5**: ningún código escribe el evento `link enviado`. Verificado por el writer
  y confirmado por el padre: el vocabulario es abierto (`internal/application/dto/ticket.go:191`) pero
  sólo se almacenan `creado`, `nota`, `transicion` y `asignacion`, y el seed del workflow no siembra
  `ticket_events`. RF23 exige que Hermes «registra el evento 'link enviado' en el ticket de venta», así
  que la alerta de T5 habría nacido muerta igual que el umbral de inactividad antes de T1. Se agrega
  **T5b**: una herramienta MCP que registra ese evento, con `dto.TicketEventKindSaleLink` como única
  ortografía. Es un agregado (no cambia contrato existente) y queda dentro del alcance que el owner
  autorizó como «F5 completa», porque sin él el DoD de la fase no se puede verificar de punta a punta.
  **Decisión de superficie registrada**: T5 necesita `internal/application/dto/business_profile.go`
  (los carriers del panel), que no estaba en sus superficies; el writer paró en vez de entregar media
  sección —guardar `fidelidad` habría puesto en NULL la otra columna— y el padre extendió la superficie.
- **L14** — **T5 entregada**: `domain.LeadFollowUpStore` + adapter `repository.lead_followup.go` +
  `usecase.LeadFollowUpSweeper` + la tercera regla en `NewMultiSweeper`, y el **umbral de punta a punta**
  (`dto` carriers, `domain.BusinessProfile/BusinessLoyalty`, `profile.go` lectura y UPDATE parcial,
  validación del caso de uso y campo nuevo en `/settings/perfil` con sus dos sentencias en español).
  El tipo 'venta' se identifica por **`db.TicketTypeVentaID`**, no por nombre editable: primer import de
  producción de `internal/db` desde `repository`, verificado acíclico con `go list` y `go build`. El
  literal del evento se lee inline como `link enviado`, con la constante reservada a T5b.
  **Decisiones escritas en el puerto**: la ventana se mide desde el **último evento de cualquier tipo**
  (un evento es actividad; un vendedor que registra una nota está trabajando el ticket), y **sin
  asignado no hay alerta** (fail-closed: el esquema exige target e inventarlo apuntaría a quien no
  corresponde). `tickets.updated_at` queda fuera de la ventana a propósito.
  **Desviación registrada**: 1789 líneas en un commit. El corte en dos capas que propuso el writer no
  reduce el candidato —la mitad de la regla sola son ~1200 líneas— y el presupuesto de contexto del
  reviewer lo cubre; se commitea entero.
  **Riesgo a medir en T6**: `selectStaleSaleTickets` agrupa toda la tabla `ticket_events` por tick; el
  volumen no lo cubre y ningún índice nuevo entra en esta fase. Y **la regla está inerte hasta T5b**.
  **Atomicidad a respetar**: los dos umbrales son una sola sentencia — un carrier de fidelidad con un
  solo campo pondría en NULL la otra columna.
- **L15** — **T5 entregada a `main`** (`5f30313`, PR #212, CI de `main` verde sobre ese SHA). Recibo
  `review-80aea524c52728dc` quemado. Sus dos advisories con destino nombrado: el **riesgo de volumen**
  del scan se mide en T6 (y si no entra, fila de índice para la migración 13) y la **inercia** de la
  regla la cierra T5b.
- **L16** — **T5b entregada**: `dto.TicketEventKindSaleLink = "link enviado"` como única ortografía, `usecase.RecordSaleLink` con **rol interno obligatorio** y la visibilidad RF8 para internos, y la herramienta MCP `mark_sale_link_sent` como puerto **obligatorio** del grupo de tickets (un puerto nil ahora impide construir el handler: es la ausencia que volvería a dejar inerte la regla). Con esto la regla de T5 es **alcanzable de punta a punta**.
  **Corrección de una instrucción del padre**: el gate del caso de uso había que espejar `add_ticket_note`, pero una nota la puede escribir un cliente sobre su propio ticket (re-engagement) mientras que registrar el link de venta es una operación del negocio; con el espejo, un cliente podía reiniciar el reloj de seguimiento del vendedor. Ahora el rol es interno y la visibilidad sigue aplicando, con **dos tests separados** (ROL y VISIBILIDAD) para que ninguno quede vacuo.
  **Evidencia de las tres RED por reversión temporal**: volver el gate a `requireTicketReader` hace fallar el test de rol; quitar el registro de la herramienta hace fallar los del transporte; renombrar la constante a `link-enviado` deja el scan sin candidatos. Todas restauradas y verificadas.
  **Deuda de prosa que esta unidad NO podía saldar y el padre corrigió en el mismo commit**: `internal/mcp/handler.go` decía «five RF5 use cases/tools»; ahora son seis.
  **Tamaño**: 964 líneas netas en un commit, 1.6× la guía; registrado, no partido (partirlo dejaría el caso de uso inalcanzable o la herramienta sin respaldo).
- **L17 — DoD de F5 corrido sobre el binario único** (release path real: `pnpm --dir web build` →
  `go:embed` → `go build`, **25.625.563 B**). Verificado: `/healthz` ok y `GET /mcp` → **405** (loopback y
  POST-only intactos); `setup --create-owner` exit 0 con un solo Owner; tipo `venta` sembrado (área
  Ventas, 5 estados); `mark_sale_link_sent` anexa `link enviado` con actor = cuenta del owner y **el mismo
  tool desde un cliente responde `role_not_allowed`**; `create_ticket` desde un cliente rechaza
  `client_id` («un cliente abre siempre su propio ticket»); **no-spam**: 4 ticks más sin tocar datos ⇒
  conteos idénticos; `inactividad` dirigida al cliente y `seguimiento-lead` a la cuenta; `/`,
  `/reportes`, `/reportes/fidelizacion`, `/settings/perfil` → 200; los **7 reportes × 2 formatos** en
  200 con `text/csv`/`application/json`, `Content-Disposition: attachment; filename="<slug>-<fecha>.csv"`
  y `nosniff`; allowlist con nombre inventado → **400**; identificadores enmascarados.
  **Medición del advisory de volumen** (R3-001 de `review-80aea524c52728dc`): **121–148 ms** por barrido
  con 100k tickets / 50k eventos / 10k clientes y **50.000 candidatos** (peor caso: todos vencidos); el plan
  usa `ticket_events_ticket_idx` para la CTE. Con el tick por defecto de 60 s es ~0,25% de ocupación: entra.
  *Honestidad de método*: la primera medición dio 0,00 s y era inválida —con todos los tickets sin asignar
  el índice cortaba en la primera condición—; se corrigió antes de reportar el número.
  **Defecto 1, encontrado y corregido en T6a**: la tabla de inactivos mostraba el **UUID crudo** del cliente
  porque `ListInactiveClients` sólo devolvía `{ClientID, ActivityAt}`. El carrier ahora lleva nombre e
  identificador crudo, el caso de uso enmascara y la pantalla y los dos formatos de export nombran a la
  persona; **re-verificado sobre el binario reconstruido desde esa rama** (`Inactivo Demo (**********0003)`,
  UUID y teléfono crudo: 0 apariciones). El dedupe del recordatorio no cambió.
  **Defecto 2, para el commit de docs**: `docs/pairing.md` §4.6 documenta «primero la cuenta, después la
  zona», pero en una base nueva `setup --timezone` sale 1 («el perfil del negocio no existe y crear la zona
  horaria requiere el nombre del negocio»). La capacidad existe (`--business-name`, sólo al crear el perfil);
  lo que falta es el flag en la receta.
- **L18 — F5 CERRADA.** Los commits que sostienen cada tarea: `T1` → `2ffe45b`, `T2+T3` → `0a4531b`,
  `T4` → `b5651af`, `T5` → `5f30313`, `T5b` → `6ec59d6`, `T6a` → `b69f6da`. Cada uno con su recibo
  quemado, y el CI de `main` verde sobre cada SHA de merge antes de landear el siguiente.
  **DoD de la fase**: la corrida está en L17 y narrada en `docs/demo.md` §Demo F5; el DoD del PRD
  («RF12 y RF17 completos verificados, incluido no-spam del recordatorio») se cumple con el no-spam
  medido en el binario, los siete reportes exportando en los dos formatos y las dos alertas llegando
  a su target.
  **Docs corregidos en este cierre**: el README (banner `F1 to F5` y la fila del roadmap) y
  `docs/pairing.md` §4.6.2, que decía que `--business-name` **es opcional** —falso en una base nueva,
  donde el comando sale 1—; ahora dice cuándo es obligatorio y muestra la salida exacta del rechazo.
  **Filas del backlog**: los cinco advisories de T5b y T6a entran con dueño nombrado (**barrido de
  deuda post-F5**), no con «la unidad que toque X».
  **Lo que queda abierto de la fase, con dueño**: el índice del barrido si alguna vez no entra en el
  tick (migración 13), y el barrido de deuda que el owner decidió correr antes de F6.
