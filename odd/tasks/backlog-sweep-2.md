# backlog-sweep-2 — segundo barrido: pagar el 100% del backlog abierto

Segundo barrido de deuda del proyecto (`odd/tasks/backlog.md`, `Abiertos 74`), después de F6
(install-release) y **antes de cualquier tag de producción**. Issue paraguas #277 (aprobado,
`type:refactor` + `status:approved`); cada unidad se aterriza con su issue propio aprobado,
su review nativo y su recibo.

## Specs

**S1 — Objetivo del issue #277** (verbatim de #277, 2026-12-13)
> Pagar el **100% del backlog abierto antes de cualquier tag de producción**. Decisión del owner (2026-12-13): no se publica `1.0.0` estable con deuda conocida pendiente, y 31 de las filas abiertas son advisories de los dos subsistemas de entrega que entregó F6 (guard del release y smoke del instalador), así que sacar un tag con ellas sería justo lo que T15/T11 vinieron a prevenir.

**S2 — S1 · smoke e instalador** (verbatim de #277)
> **S1 · smoke e instalador** — las de mayor riesgo y las que este barrido tiene más frescas: `cleanup()` que no detiene el servicio systemd en Linux (`R4-001`), uninstaller sin timeout (`R4-003`), `curl` sin `--retry` (`R4-002`), `cancel-in-progress: true` que cancela evidencia nativa, el diagnóstico del feed del pty (`R3-1`, `R3-2`, `R4-002`, `R4-003`), el techo por longitud que rechaza `000010`, el literal `86400` en tres lugares, y el `printf | script` de `uninstall_test.sh` (`R3-006`) más hacerlo correr en CI.

**S3 — S2 · guard del release y contrato de nombres** (verbatim de #277)
> **S2 · guard del release y contrato de nombres** — `R1-yaml-parser-fragility`, `R2-001`, `R2-002`, `R2-003`, `R2-004`, `R2-005`, `R3-extra-formats-uncompared`, `R3-guard-dangling-symlink`, `R3-installer-regex-indent`, `R3-tag-trigger-first-match`, y los `R2-*` de la unidad T13.

**S4 — S3 · MCP y transporte** (verbatim de #277)
> **S3 · MCP y transporte** — body caps, timeouts, doble conteo, `R3-mcp-*`.

**S5 — S4 · panel y reportes** (verbatim de #277)
> **S4 · panel y reportes** — bordes de renderizado, filtros, tendencia, export.

**S6 — S5 · auth, throttle y sesiones** (verbatim de #277)
> **S5 · auth, throttle y sesiones** — `R4-001` de la escalera, reset de contraseña, identidad.

**S7 — S6 · clientes y merge** (verbatim de #277)
> **S6 · clientes y merge** — la dirección en una fusión, la sonda de existencia, el guard de concurrencia.

**S8 — S7 · Migración 13** (verbatim de #277)
> **S7 · Migración 13** — sus 4 filas con **su propio verificador** (rebuild de tablas): UNIQUE de `ticket_types.name`, CHECK del nombre de área, índice descendente del board e índice de agregados.

**S9 — S8 · las 13 decisiones** (verbatim de #277)
> **S8 · las 13 decisiones** — una sesión de decisiones **en bloque** con el owner: cada fila necesita su respuesta antes de poder pagarse, y con la respuesta se abre la unidad mínima que la paga. No se puede barrer el 100% sin esto.

**S10 — S9 · cierre del barrido** (verbatim de #277)
> **S9 · cierre del barrido** — `verify-backlog.sh` y su self-test verdes, conteos contados por fila, cero filas sin dueño, y **recién ahí** la decisión del tag `1.0.0`.

**S11 — Invariantes** (verbatim de #277)
> - Nada de "pagar" cerrando filas sin evidencia: cada fila cerrada cita test, `file:line` o refutación, como pide la regla 11.
> - Ninguna unidad entra a `main` sin su recibo; ninguna fase cierra con filas propias sin resolver.
> - El barrido **no** es una excusa para re-dueñar: `Segundo barrido post-F6` es el dueño actual y su trabajo es pagar, no volver a diferir. Si una fila resulta obsoleta, se cierra como `Obsolete` con la razón escrita.
> - El tag `1.0.0` queda congelado hasta que S9 cierre.

**S12 — Riesgo** (verbatim de #277)
> `Risk: item 5` en las unidades que tocan el instalador, el smoke o el workflow de release; `item 1` en `Migración 13` (rebuild de tablas). Cada unidad lleva el verificador que su riesgo pida.

**S13 — Inventario real verificado y aprobado por el owner** (decisión del owner, 2026-12-23)
> El ledger de partida (`odd/tasks/backlog.md`, `Abiertos 74`, `verify-backlog.sh` exit 0) tiene
> **66** filas cuyo dueño es `Segundo barrido post-F6`, **3** de `Migración 13`
> (`t6-profile-bounds-not-in-schema`, `display-name-cap-not-in-schema`,
> `reports-type-name-collision`) y **5** de decisión (`merge-does-not-carry-the-client-address`,
> `RF16-canales-no-columns`, `password-reset-flow-missing`,
> `trend-skips-non-canonical-silently`, `R4-001 (review-846a09996cf0e84e)`), no 57/4/13 como
> decía el body de #277 (el total 74 sí coincide). Las 69 técnicas se reparten en S1–S7 (S7
> absorbe las 3 de Migración 13 y los índices candidatos de S4); S8 tiene **5** decisiones.
> Además, `cancel-in-progress: true` en `smoke-installer.yml` (trampa 75, `install-release.md`
> L28) no tenía fila en el ledger: se paga en S1 y se registra en el commit de la unidad.

**S14 — Directiva del owner** (verbatim, hand-off obs 1886 rev. 35)
> lo siguiente que hacemos es **barrer el 100% del backlog abierto**, y **ningún tag de producción (`1.0.0`) se saca antes de eso**.

## Tasks

Una línea por tarea: `ID · S# · ruta · entrega · commit` (el commit se anota al aterrizar).
Cada tarea paga **todas** sus filas en el mismo commit (o las cierra `Obsolete` con razón escrita)
y actualiza `odd/tasks/backlog.md`, la línea de esta tabla y el Log.

- **T1 · S2,S13,S14** · inline/worker con verificador propio (`Risk: item 5`) ·
  **21 filas** de S1: las 11 de `review-1e8420c0e03d8abd` (R1-host-linger, R2-003, R2-004,
  R3-002 workflow_dispatch, R3-003 SMOKE_VERSION/filtro, R3-005 trap, R3-006 uninstall_test en CI,
  R4-001 cleanup systemd, R4-002 curl --retry, R4-003 uninstaller timeout, R4-004 linger revert),
  las 7 de `review-d4ebd80f67d61efe` (R2-doc-drift, R2-pty-feed-tuning, R3-1, R3-2, R4-001,
  R4-002, R4-003) y las 3 de `review-bbb4cb837e1ba1fb` (R2-001 literal 86400,
  R3-leading-zero-length-guard, R4-001 peor caso 4×86400), más `cancel-in-progress: true`
  (trampa 75) y el `printf | script` de `scripts/uninstall_test.sh` (trampa 76).
  Superficie: `scripts/install.sh`, `scripts/install_test.sh`, `scripts/uninstall.sh`,
  `scripts/uninstall_test.sh`, `scripts/install-smoke.sh`, `.github/workflows/smoke-installer.yml`,
  `.github/workflows/ci.yml`, `odd/tasks/backlog.md`, `odd/tasks/backlog-sweep-2.md`,
  `odd/tasks/install-release.md` (Log si pasa de fase). · commit: `fix(release): pagar los advisories del smoke y del instalador (S1)`
- **T2 · S3,S13** · con verificador (`Risk: item 5`) · **10 filas** de `review-846a09996cf0e84e`:
  R1-yaml-parser-fragility, R2-001, R2-002, R2-003, R2-004, R2-005, R3-extra-formats-uncompared,
  R3-guard-dangling-symlink, R3-installer-regex-indent, R3-tag-trigger-first-match. · commit: `fix(release): pagar los advisories del guard del release (S2)`
- **T3 · S4,S13** · inline · **1 fila**: R3-mcp-double-counts (`internal/mcp` dobles). · commit: `fix(test): separate create and upsert counters in the MCP workflows double`
- **T1b · S2,S13** · inline · **10 filas** de advisories de S1 (smoke/instalador/pty) con dueño
  `Segundo barrido post-F6`: `R1-dispatch-version-unvalidated` (review-bef151cd4de1f372),
  `R3-001`, `R3-002`, `R3-003` (review-bef151cd4de1f372), `R3-001`, `R3-002`, `R4-001`
  (review-f4f08358a14281f0), `R3-003`, `R3-002`, `R3-001` (review-704be6f34914f2fd).
  Superficie: `scripts/install-smoke.sh`, `scripts/install_test.sh`, `scripts/uninstall_test.sh`,
  `.github/workflows/smoke-installer.yml`, `odd/tasks/backlog.md`. · commit: `—`
- **T2b · S3,S13** · inline · **6 filas** de advisories del guard del release/parser con dueño
  `Segundo barrido post-F6`: `R3-quoted-comment-refused-as-multiline`,
  `R3-formats-count-spans-archive-blocks`, `R2-tag-block-scalar-silent`,
  `R2-splitkey-wrapper-dup` (review-0b577bdc19f712a6) y `R2-voice-unpinned`,
  `R2-s2-harness-self-invocation` (verificador S2). Superficie: `internal/releasecontract`,
  `scripts/release-guard_test.sh`, `odd/tasks/backlog.md`. · commit: `—`
- **T3b · S4,S13** · inline · **1 fila** advisory del doble MCP con dueño
  `Segundo barrido post-F6`: `R3-1` (review-72808effd2893bb0). Superficie: `internal/mcp/admin_test.go`,
  `odd/tasks/backlog.md`. · commit: `—`
- **T4 · S5,S13** · inline · **24 filas** de panel y reportes: R3-typename-unique-widened,
  R3-create-readback-unverified, R3-001/R3-002 (`review-2de1e4cc`), R3-003 (`review-41a73744`,
  índices candidatos a S7), R2-doc-1, R2-doc-2, panel-does-not-edit-catalog-durations,
  panel-is-go-templates-not-astro, R3-url-shape-tolerance,
  buffer-min-checked-against-a-stricter-bound, R4-001 (`review-af9acf0e`),
  R1-detail-visibility-window-500, R3-003 (`review-dba42455`), R3-board-assignee-shows-uuid,
  R3-001 (`review-8e517be1`), dashboard-zone-read-semantic-passthrough,
  ceiling-normalization-masks-raw, ceiling-calibration-costs-scans,
  ceiling-plan-assertion-brittle, board-page-join-must-not-drop, reports-empty-area-name-collides,
  closed-series-ignores-null-closed-at, R3-003 (`review-2a037ca5`). · commits parciales: `docs(panel): unify panel wording across README, AGENTS and PRD (T4a)` (T4a: R2-doc-1, R2-doc-2, panel-is-go-templates-not-astro); `fix(panel): editar duraciones por clase, validar enlace y buffer, y rechazar fila sobrante (T4b)` (T4b: las 4 filas de panel/catálogo y validaciones); `fix(panel): eliminar el oráculo de visibilidad y mover la identidad del panel al adaptador de cuentas (T4c)` (T4c: R1-detail-visibility-window-500, R3-board-assignee-shows-uuid, R3-003 review-2a037ca5); `fix(reports): pagar reportes, tipos, lecturas y tests; re-dueñar R3-003 a Migración 13 (T4d)` (T4d: 8 filas pagadas; R3-003 re-dueñada a Migración 13); `docs(backlog): cerrar filas condicionales de T4e y registrar advisories de T4d (T4e)` (T4e: 5 filas condicionales cerradas Obsolete con razón)
  · **T4 se ejecuta en subtareas** por áreas disjuntas (decisión registrada en L8):
  T4a docs de fraseo (3 filas) · T4b panel/catálogo y validaciones · T4c board/detalle y
  confirmación de transición · T4d reportes/tipos/lecturas y tests · T4e techo/invariantes
  condicionales (Fixes o `Obsolete` con razón).
- **T5 · S6,S13** · inline · **6 filas** de auth/throttle/sesiones: R3-sentinel-order-asserted-not-proven,
  R3-diagnostic-read-toctou, R3-read-failure-drops-sentinel, R3-001 (`review-f9a5e302`),
  R3-4 y R3-5 (`review-68f3ef68`). · commit: `—`
- **T6 · S7,S13** · inline · **4 filas** de clientes/merge: R3-clients-message-fallback-removed,
  clients-merge-existence-probe, merge-closes-only-absorbed-duplicate-alerts,
  merge-concurrency-guard-unproven. · commit: `—`
- **T7 · S8,S13** · verificador propio (`Risk: item 1`) · **4 filas** de Migración 13:
  t6-profile-bounds-not-in-schema, display-name-cap-not-in-schema, reports-type-name-collision
  y `R3-003 (review-41a737441d4ac8aa)` (re-dueñada por T4d: barrido de inactividad a ~445,6 ms
  crudos / 431,2 ms normalizados contra el presupuesto de 200 ms; índices candidatos documentados
  en `internal/repository/inactivity.go`: `tickets (client_id, updated_at)`,
  `tickets (client_id, created_at)`, `ticket_events (ticket_id, created_at)`, `tickets (id, client_id)`;
  añadir el probe «barrido de inactividad» en `internal/db/volume_test.go` (no existe hoy) como
  compuerta con el mismo presupuesto)
  (más los índices candidatos que T4/T8 identifiquen, si aplica). · commit: `—`
- **T8 · S9,S13** · sesión de decisiones con el owner · **5 filas**:
  merge-does-not-carry-the-client-address, RF16-canales-no-columns, password-reset-flow-missing,
  trend-skips-non-canonical-silently, R4-001 (`review-846a09996cf0e84e`). Cada respuesta abre la
  unidad mínima que paga su fila. · commit: `—`
- **T9 · S10,S11,S13,S14** · inline · cierre del barrido: `verify-backlog.sh` + self-test verdes,
  conteos contados por fila, cero filas sin dueño, `Closes #277` y recién ahí la decisión del
  tag `1.0.0`. · commit: `—`

## Log

- **L1** (2026-12-23, pedido del owner, verbatim):
  «Hola capo, revisa el Hand-off (crm-ai-business/handoff, obs 1886, rev. 35) de la sesión anterior para que podamos continuar. Antes de seguir asegurate de cargar y seguir las reglas y procedimientos del AGENTS.md correctamente, especialmente todo lo que tenga que ver con RDD+runbook, gopls y registro de backlogs. También asegurate de incluir los pendientes del Backlog donde correspondan. Luego avisame si estamos listos y te daré luz verde»
- **L2** (2026-12-23, respuesta del owner, verbatim): «Si me parecen bien los 3 puntos... dale»
  — Se aprueban los tres puntos: (1) abrir este documento con las 74 filas mapeadas y corregir
  el inventario real (66/3/5); (2) arrancar por S1 con issue propio aprobado, RED/GREEN,
  verificador por `Risk: item 5`, review nativo y filas pagadas en el mismo commit; (3) las 5
  decisiones en bloque en S8 y la Migración 13 con su verificador por `Risk: item 1`.
  Falta registrada: `cancel-in-progress: true` no tenía fila en el ledger; se registra y paga en
  T1.
- **L3** (2026-12-23, T1/S2 entregada — issue #278): se pagan las 21 filas de S1 más las dos
  sin fila (`cancel-in-progress` y el pty de `uninstall_test.sh`), 23 en total. El ledger pasa a
  `Abiertos 53`, `Aceptados 57`, `Cerrados 301 = 290 Fixed + 11 Obsolete` (verify-backlog exit 0).
  Evidencia por fila en `odd/tasks/backlog.md` `## Cerrados`; suites `scripts/install_test.sh`
  89/89 y `scripts/uninstall_test.sh` 33/33, `bash -n` y shellcheck limpios, `actionlint`
  limpio salvo el SC2086 preexistente de `ci.yml:43` (corregido en el mismo commit). **Corte de
  slice**: 620 líneas en el commit de la unidad (484 ins + 136 del; 741 en el rango desde
  `origin/main` con el commit del documento), por encima de la guía de ~400; la unidad paga 23
  filas cohesivas de un mismo subsistema (smoke/instalador incluyendo su ledger y Log) y partirlas
  rompería la obligación de pagar cada fila en el commit que la paga. Se registra el corte en vez
  de reescribir la historia. Verificador independiente PASS (S2/S13/S14) con advisories corregidos
  antes de quemar recibo: nombres de step del workflow con la versión resuelta, versión por env
  en `run:` y este recuento. La trampa 76 (pty de `uninstall_test.sh`) es portabilidad BSD: en
  Linux el harness viejo también pasa 33/33, así que su prueba real es el job macOS.
- **L4** (2026-12-23, S1 — fix del CI real de macOS): la corrida de `smoke-installer` en
  `macos-15` falló en el gate del pty (`the uninstaller run under a pty never reported its exit
  status`) con `script: tcgetattr/ioctl: Operation not supported on socket`: BSD `script` llama
  `tcgetattr` sobre su propio stdin y aborta cuando el fd no es pipe/archivo. Fix: `cat <FIFO |
  script ...` con fd 3 manteniendo el FIFO abierto y una sola respuesta `yes`. Se registran los 4
  advisories no bloqueantes del review `review-bef151cd4de1f372` en el ledger (`Abiertos 57`);
  el delta del fix es candidato aparte sobre el mismo PR #279.
- **L5** (2026-12-23, S1 — fix del hang de Linux en el gate pty): la corrida
  `smoke-installer` 51408050135 en Linux quedó colgada en `wait` tras el gate pty: el `cat` y
  el `script` del pipeline heredaban fd 3 (O_RDWR sobre el FIFO), así que `cat` nunca veía EOF
  y el job no terminaba (timeout de 20 min). Fix: los dos lados del pipeline corren en
  subshell con `exec 3>&-` y `exec cat`/`exec script`, conservando `PTY_SCRIPT_PID` como el
  PID de `script`. Además se registran los 3 advisories del review `review-f4f08358a14281f0`
  (`Abiertos 60`).
- **L6** (2026-12-23, T2/S3 entregada — issue #280): las 10 filas del guard del release
  pagadas en el commit de la unidad: parser YAML con frontera declarada y rechazo nombrado,
  formato único, constantes del instalador con una sola regla, `tags:` sólo del bloque `on:`
  (bloque y flow mapping), constante única `checksumAlgorithm`, voz única en inglés, mensaje de
  cero hojas que nombra el paso `web build (pnpm, frozen lockfile)` del workflow, symlinks
  colgantes detectados por `release-guard.sh` y harness que distingue fallo de lanzamiento
  (`harness error`) del rojo legítimo. Evidencia: `go test -race ./internal/releasecontract/...`
  (13 tests), `bash scripts/release-guard_test.sh` **13/13**, `shellcheck` y `bash -n` limpios.
  Se registran los 3 advisories del review `review-704be6f34914f2fd` (`Abiertos 60→63`, cerrados
  al pagar S2: **`Abiertos 53`**, `Aceptados 57`, `Cerrados 311 = 300 Fixed + 11 Obsolete`,
  `verify-backlog.sh` exit 0). **Corte de slice**: 707 líneas en el commit de la unidad (615 ins + 92 del; 6
  archivos) por encima de la guía de ~400: la unidad paga 10 filas cohesivas del mismo subsistema
  (guard del release + parser del contrato) con sus tests y su ledger. Se registra el corte en vez
  de reescribir la historia. Nota de incidente: los dos workers de S2 agotaron timeout en
  `bash` porque el test nuevo de `R2-004` re-ejecutaba el harness completo recursivamente antes
  de que el harness tuviera el override `RELEASE_GUARD_UNDER_TEST`; el parent terminó el trabajo
  inline y el override quedó implementado junto al `harness error`.
- **L7** (2026-12-23, T3/S4 entregada — issue #281): paga `R3-mcp-double-counts` en
  `internal/mcp/admin_test.go`: el doble `fakeAdminWorkflows` separa `creates` de `upserts`
  (`UpsertConfig` incrementa sólo `upserts`, `CreateConfig` sólo `creates`, `writes()` devuelve
  ambos), las tres aserciones de «ninguna escritura» miran los dos contadores, y
  `TestAdminWorkflowsDoubleSeparatesCreatesFromUpserts` pina la separación. `go test ./internal/mcp/`
  verde. Se registran los 6 advisories del verificador y del review de S2
  (`review-0b577bdc19f712a6`) en el ledger: tras pagar T3 queda **`Abiertos 58`**, `Aceptados 57`,
  `Cerrados 312 = 301 Fixed + 11 Obsolete`, `verify-backlog.sh` exit 0.
- **L8** (2026-12-23, T4 dividida en subtareas y T4a entregada — issue #284): T4 tiene 24
  filas repartidas en cinco áreas disjuntas que no entran en un commit revisable de ~400
  líneas; se ejecuta como T4a (docs de fraseo del panel: R2-doc-1, R2-doc-2,
  panel-is-go-templates-not-astro), T4b (panel: duraciones de catálogo, URL del perfil,
  buffer de staff, `fila` en `workflowFormAction`), T4c (board/detalle: ventana 500 de
  visibilidad, UUID de asignado, confirmación de transición que notifica), T4d (reportes/
  tipos/lecturas/tests: typename unique, create readback, mensajes de fidelidad, límite de
  `ListTopConsumers`, serie de cerrados, área sin nombre, listas sin tope, índice de
  inactividad coordinado con S7, flake `SQLITE_BUSY`), T4e (techo/invariantes
  condicionales: normalización, calibración, plan assertion, join del board, passthrough
  semántico). **T4a**: fraseo único en README/AGENTS/PRD («panel server-rendered con
  plantillas Go + capa de estilos Astro/Tailwind embebida vía `all:webdist`»), fila
  `Embedded UI` corregida; se registra el advisory `R3-1` del review `review-72808effd2893bb0`
  (`+1` Abiertos); neto tras T4a: **`Abiertos 56`**, `Aceptados 57`, `Cerrados 315 = 304
  Fixed + 11 Obsolete`, `verify-backlog.sh` exit 0.
- **L9** (2026-12-23, T4b entregada — issue #286): se pagan las 4 filas de T4b: campos
  `service_min`/`onsite_min`/`delivery_min` en `/settings/catalogo` con `ReadKindMinutes`/`SaveKindMinutes`
  en `BusinessProfileAdmin` (Owner escribe, Admin lee; validación 1..1440 y rechazo sin escritura),
  `validateBusinessURL` endurecida (espacios/controles, host DNS o IP), buffer de staff validado
  contra la duración real de la clase más corta (helper compartido `shortestConfiguredDuration`),
  y `workflowFormAction` rechazando `fila` en acciones que no la usan (200 con sentencia, sin leer
  ni escribir). También quedan asignados en `## Tasks` los **17 advisories abiertos de S1/S2/S3**
  (dueño `Segundo barrido post-F6`): T1b 10 (smoke/instalador/pty), T2b 6 (guard del release/parser)
  y T3b 1 (doble MCP), para pagarlos o cerrarlos `Obsolete` con razón antes de T9/S9.
  Evidencia: `go test -race ./...` verde; 
  `TestBusinessProfileSaveKindMinutesRefusesDurationsOutsideTheRange`,
  `TestBusinessProfileSaveIdentityRefusesMalformedURLShapes`,
  `TestAccountsAdminBufferIsCheckedAgainstTheShortestConfiguredClass`,
  `TestWorkflowsEditorRefusesARowOnAnActionThatDoesNotUseIt`,
  `TestCatalogRendersTheClassDurationsAndTheirForm` y
  `TestCatalogClassDurationRejectionThroughTheUseCaseWritesNothing`. **Corte de slice**: 1439
  inserciones + 69 eliminaciones en 12 archivos (mayoría tests) por encima de la guía de ~400:
  la tarea paga sus 4 filas cohesivas de panel/validaciones con sus tests y wiring en un commit.
  Ledger: **`Abiertos 52`**, `Aceptados 57`, `Cerrados 319 = 308 Fixed + 11 Obsolete`,
  `verify-backlog.sh` exit 0; los advisories del review de T4b se registran en la unidad siguiente
  (regla 11/trampa 87).
- **L10** (2026-12-26, T4c entregada — issue #288): se pagan las 3 filas de T4c. `renderTicket`
  (`internal/web/board.go:844`) lee las áreas antes del detalle: ante falla del almacén de áreas
  los ids visible, invisible e inexistente responden el mismo 500 y el detalle no se consulta
  (`TestTicketDetailAreaStoreFailureIsNotAVisibilityOracle`, `ticket_test.go:363`). La identidad
  del panel dejó de prestarse de `TicketsRepo.AccountEligibility`: se agregó
  `domain.AccountStandingReader`/`AccountStanding` (`internal/domain/ports.go:344`), implementado
  por `AccountsRepo.AccountStanding` (`internal/repository/accounts.go:131`) y cableado a
  `BoardDependencies.Accounts: accountsRepo` (`cmd/server/main.go:648`); los nombres visibles ya
  existían desde T6 `9ee49d5` (`TestAccountsRepoAccountStanding`, `accounts_test.go:143`).
  `R3-003 (review-2a037ca5bc407acf)` estaba desactualizada (regla 14): la confirmación de
  transiciones que notifican ya existía desde `8d739cc` (F4 T4, ancestro de main) con
  `Notifies` en `internal/application/usecase/tickets.go:1015`, doble POST `confirm=1` en
  `internal/web/board.go:1025,1052`/`templates/board.html:37-59` y tests en `board_test.go:796,
  851,877,905`; se cerró `Fixed` con esa evidencia, no `Obsolete`. Se registran los 2 advisories
  no bloqueantes del verificador de T4b: `ledger-historical-sha-orphan` en `## Abiertos` (dueño
  `Segundo barrido post-F6`) y el matiz de RBAC en `saveCatalogDurations` en `## Aceptados`.
  Evidencia: `go test -race -count=1 ./...` verde; **corte de slice**: 7 archivos, 215
  inserciones + 28 eliminaciones (243 líneas, por debajo de la guía de ~400). Ledger:
  **`Abiertos 50`**, `Aceptados 58`, `Cerrados 322 = 311 Fixed + 11 Obsolete`, `verify-backlog.sh`
  exit 0 y self-test 16/16; los advisories del review de T4c van en la unidad siguiente (regla 11).
- **L11** (2026-12-26, T4d entregada parcialmente — issue #290): se pagan 8 de las 9 filas de
  T4d: clasificación 2067 confirmando nombre tomado en la misma tx (`CreateConfig`/`typeNameTaken`,
  `internal/repository/workflow.go:321,387`; test `workflow_test.go:453`), relectura perdida de
  create vuelta rechazo semántico `CodeUnknownTicketType` (`workflow_admin.go:200`;
  `workflow_test.go:401`), texto de fidelización propio vía `activityWindowBounds`
  (`reports.go:499`/`loyalty.go:206`; `loyalty_test.go:345`), límite no positivo de
  `ListTopConsumers` como `CodeInvalidReportLimit` (`loyalty.go:146`/`domain/reports.go:69`;
  `loyalty_test.go:316`), paginación fija de áreas (`areasPageSize=25`, `AreaPageReader`,
  `AreasRepo.ListAreasPage`/`CountAreas`, `AreaAdmin.ListPage`; tests `areas_test.go:132,184`,
  `settings_test.go:1447,1522`), flake `SQLITE_BUSY` de `TakeTicket` con reintento acotado por
  código (`tickets_test.go:1931,1973`), etiqueta «área sin nombre» en `countOverdueTickets`
  (`reports.go:139,280`; `reports_test.go:240`) y serie de cerrados derivada del último evento
  `transicion` para terminales sin `closed_at` (`reports.go:187`; `reports_test.go:459`).
  **R3-003 (review-41a737441d4ac8aa)** no se paga en T4d: medido a escala declarada da ~445,6 ms
  crudos / 431,2 ms normalizados contra el presupuesto de 200 ms y NO entra sin índice; se
  **re-dueña a `Migración 13`** (S13: S7 absorbe los índices candidatos de S4), con índices
  candidatos documentados en `inactivity.go` y el probe a añadir por T7 en `volume_test.go` (no existe hoy).
  Riesgo residual registrado: el tablero de 26 semanas quedó en 182,4 ms normalizados (margen
  ~17,6 ms vs 200 ms); si CI aprieta, la palanca es un índice de T7 o revisar la derivación,
  nunca ampliar el presupuesto. Evidencia: `go test -race -count=1 ./...` verde, probe de techo
  verde (`TestScaleCeiling` 182,4 ms normalizado). **Corte de slice**: 18 archivos de código/tests
  + 2 docs (1195 inserciones + 74 eliminaciones de código); un commit para las 8 filas cohesivas
  de reportes/tipos/lecturas/tests. Ledger: **`Abiertos 42`**, `Aceptados 58`,
  `Cerrados 330 = 319 Fixed + 11 Obsolete`, `verify-backlog.sh` exit 0 y self-test 16/16. El
  worker devolvió `partial` por la novena fila fuera de su superficie; el parent la re-dueñó con
  evidencia (no es bloqueante y sigue dentro del barrido antes de T9/S9).
- **L12** (2026-12-26, T4e cerrada — issue #292; T4 completa): auditadas las 5 filas de T4e contra
  el código actual (regla 14), no hay defecto observable ni test faltante exigible hoy; las 5 se
  cierran `Obsolete` con razón y disparador escritos y sin cambios de código/tests:
  `dashboard-zone-read-semantic-passthrough` (el único adaptador `LoadTimezone` nunca devuelve
  semántico; disparador: unidad que lo haga devolverlo, añadir el test del camino semántico),
  `ceiling-normalization-masks-raw` (trade aceptado y logueado; disparador: falso verde que pida
  endurecer normalizada+cruda), `ceiling-calibration-costs-scans` (costo aceptado; disparador:
  unidad que toque `volume_test.go`, prevista T7 con el probe de inactividad, calibrar una vez por
  corrida), `ceiling-plan-assertion-brittle` (modernc.org/sqlite sigue v1.58.0; disparador: bump
  del driver, aceptar patrón), `board-page-join-must-not-drop` (invariante vigente sostenido por
  FK `ON DELETE RESTRICT`, `foreign_keys=ON` y `RowsAffected`, más tests de páginas/total;
  disparador: unidad que relaje alguna garantía). Se registran los advisories de T4d (regla 11):
  `R3-001 (review-87f18a76be89e1f3, WARNING test de página enorme/cap)` y `R3-003
  (review-87f18a76be89e1f3, SUGGESTION PageCount cosmético)` en `## Abiertos` con dueño
  `Segundo barrido post-F6`; `R3-002 (review-87f18a76be89e1f3, dos lecturas sin snapshot)` y la
  colisión residual de etiqueta «área sin nombre» del verificador en `## Aceptados`. Evidencia:
  `verify-backlog.sh` exit 0 y self-test 16/16; worker corrió `go test -race ./...` verde y
  `TestScaleCeiling` PASS (26 semanas 190,54 ms crudos / 183,25 ms normalizados, factor 1,04x).
  **Corte de slice**: docs-only (2 archivos de ledger/feature doc, sin código). T4 queda completa
  con 23 filas pagadas y 1 (R3-003) re-dueñada a `Migración 13` (T7). Ledger tras T4e:
  **`Abiertos 39`**, `Aceptados 60`, `Cerrados 335 = 319 Fixed + 16 Obsolete`.
  Composición de las 39 abiertas: T1b 10 + T2b 6 + T3b 1 + T5 6 + T6 4 + T7 4 (3 Migración 13 +
  R3-003) + T8 5 decisiones + 2 advisories de T4d + 1 `ledger-historical-sha-orphan`.
  Próximo: **pausa de sesión** con hand-off actualizado (obs 1886).
