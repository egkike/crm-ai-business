# Advisory backlog — review follow-ups

> Inventario durable de hallazgos **no bloqueantes** de reviews aprobados. Cada fila cita su
> review lineage y su disposición; nada de acá bloquea la entrega ni reabre un review.

> **Método** (auditoría completa sobre `main @ e1ca8*`): cada fila se clasificó **leyendo el código**,
> no por su propia disposición. Tres secciones, y la diferencia importa:

> - **Abiertos** — el hallazgo sigue siendo cierto y hay trabajo pendiente, con dueño.
> - **Aceptados** — el hallazgo sigue siendo cierto y ya se decidió no actuar (diseño aceptado u
>   observación de bajo valor). Se conservan para no volver a discutirlos.
> - **Cerrados** — ya está hecho (`Fixed`, con la evidencia) o dejó de aplicar (`Obsolete`).

> Un «fixed» se cita con archivo:línea o con el test que lo prueba — nunca con un commit sin
> verificar como ancestro de `main`: cuatro filas afirmaban un fix sobre `bcbff24`, que no está en
> `main`. Y el id suelto no identifica nada: `R3-001` aparece en doce lineages distintas, sólo
> `id + lineage` es único.

## Abiertos (14)

| ID | Hallazgo | Dueño |
|---|---|---|
| R1-flash-name-path-mismatch (review-565c8859b18401a2) | Cosmético y de ventana: la cookie de flash tiene `Max-Age=60` aunque no se consuma, así que un kind viejo podría reaparecer tras reiniciar el navegador dentro de ese minuto. El borrado coincide con el alta (mismos atributos), y el comentario de la constante ya acota el caso | **T4 — sin acción**: el riesgo es nulo con un navegador que honra el borrado (probado con cookiejar). Se registra para que la decisión esté escrita, no reinventada |
| R3-board-assignee-shows-uuid (review T4) | Las celdas de asignado del board muestran el UUID crudo de la cuenta (`sin asignar` / `vos` / `<uuid>`) porque no existe ninguna lectura de cuentas interna antes de T6: se reusó `AccountEligibility`, que responde existencia+rol+activo por id, para resolver la identidad del request | **T6** — al abrir settings de staff: una lectura de cuentas para nombres a mostrar, y mover ahí la resolución de identidad del panel (hoy `BoardDependencies.Accounts` es un préstamo de la lectura de asignación) |
| R3-board-transition-as-a-text-field (review T4) | El formulario de transición toma el estado destino como campo de texto, porque ofrecer las transiciones por fila costaría un `GetBoardTicket` por cada una de las 25 filas de la página. El caso de uso rechaza un estado desconocido con su propia frase, así que no es una vía de escritura | **T5/T6** — con la pantalla de workflows abierta, una página de detalle por ticket con `select` de transiciones disponibles es el seguimiento natural; ahí el detalle ya se pide para una sola fila |
| R3-001 (review-8e517be1e68f32ee) | `TestTakeTicketHasExactlyOneWinner` corre dos transacciones concurrentes sobre SQLite y hace `t.Fatalf` ante cualquier `result.err`; dos `BEGIN` diferidos contendiendo por la misma fila pueden devolver `SQLITE_BUSY` en un runner cargado, así que el pin de concurrencia puede fallar como **error** en vez de resolverse en ganador/perdedor, y un flake en un invariante de concurrencia enseña a ignorar el rojo | **T4 — endurecer el test antes de cerrar la fase**. Fix anotado: tratar `SQLITE_BUSY` como un resultado posible del contendiente (reintento explícito o aserción de «uno gana, el otro reintenta»), no como `Fatal` |
| R3-002 (review-8e517be1e68f32ee) | La rama no-op de `TakeTicket` (tomar un ticket que ya es mío) no revalida membresía de área ni estado: un staff que ya no pertenece al área del ticket recibe éxito silencioso. Coincide con la regla literal de RF9 («tomar un ticket **no asignado**») y la rama no escribe nada | **T4 — borde documentado y aceptado**: no se cambia el comportamiento; si el owner quiere revalidar membresía incluso en el no-op, es una línea en el caso de uso y un test |
| R1-list-count-amplification (review-3338ff7497f36f9a) | Cada listado del board ejecuta además un `COUNT(*)` sobre el mismo predicado **sin ventana de página**, así que cada request paga dos evaluaciones completas del mismo WHERE. En un negocio grande es una superficie de amplificación modesta (el conteo comparte los índices del listado y no puede ampliar la visibilidad, lo que se probó), pero nadie la midió contra el techo declarado de 10k clientes / 100k tickets | **T4 — medir al techo antes de cerrar la fase** (o T8 si el board no se vuelve a tocar). Fix anotado: incorporar el listado-con-conteo al `volume_test` y, si no entra en el presupuesto, cachear o muestrear el total con una regla escrita |
| R1-owner-unique-phrasing-coupling (review-3338ff7497f36f9a) | La clasificación de `mapOwnerConstraint` depende de la frase inglesa exacta `UNIQUE constraint failed`: un wrapper o una revisión del driver que la reformule convierte una colisión real en error interno en vez del sentinel legible para el operador. Degrada el diagnóstico; nunca expone datos ni amplía acceso | **T4 — trade-off aceptado y registrado**: es el precio del fix de R3-003 (antes clasificaba por `Contains` libre, que era peor). Fix anotado: clasificar por el código extendido de SQLite en vez de por texto, en la primera unidad que ya tenga que tocar ese adaptador |
| R3-mask-without-domain-weakened (review-7bc5802b0956a50f) | Sin `@` no hay dominio que conservar, así que la convención PII se aplica sobre el identificador **entero** y deja ver sus últimos cuatro caracteres (`5491123456789` → `*********6789`, `abc` → `***`). La rama con dominio no muestra **nada** del identificador — sólo la parte que es del negocio (`d*****@example.com`) — así que esta rama es más débil que la otra: publica cuatro caracteres de un número de teléfono, que son PII del cliente, en el log y en la línea de alerta de C9. Nació en el PARTIAL B del verificador de S-C2 (L25), que cambió `a*c` por la cola visible para alinearse con la convención del repo | **Unidad que toque `internal/auth/throttle.go`** — fix anotado: dejar de mostrar cola cuando no hay dominio (máscara total de ancho fijo, p. ej. `***`, independiente de la longitud). El operador no pierde nada: la línea de C9 ya dice el canal y el instante, y la salida es `setup --clear-login-attempts` sobre el identificador completo, no sobre un sufijo |
| R3-001 (review-f9a5e302836219c6) | La verificación de existencia con `os.Stat` corre antes de `db.Open`: una base borrada entre el stat y el open todavía produce una base vacía migrada, y el conteo informado bajo `RegisterLoginFailure` concurrente (familia `R3-loadclearrace`) sigue sin verificarse | **Unidad que toque `clearLoginAttempts`** — el impacto observable se limita a una ventana rara iniciada por el operador, y `R3-loadclearrace` ya está aceptada como documentación de la ventana |
| R3-003 (review-2a037ca5bc407acf) | El board no tiene confirmación al pasar a Resuelto, una transición que **notifica al cliente**; la fila de confirmación destructiva de `design/system.md` habla de acciones destructivas, no de transiciones con efecto externo | **T4** — confirmación explícita (nombre de la transición y su consecuencia) en toda transición que emita notificación al cliente, no sólo en las destructivas |
| R3-001 (review-c678ffaf1e71ea84) | `design/internal-panel/handoffs.json` guarda **un** artboard «chosen» mientras la decisión fue una por pantalla (`01` para el acceso, `02` para el board): un consumidor que lea sólo ese archivo puede tomar la elección de una pantalla como la decisión completa | **T2/T4** — la fuente de verdad es L10 de `odd/tasks/internal-panel.md`; `handoffs.json` es estado de la herramienta y no se lee como decisión |
| R3-4 (review-68f3ef68636ecdaa) | Asimetría de convenciones: `ExpiredAt`/`InactiveAt` aceptan un `now` tolerante mientras el almacenamiento exige la forma canónica; la comparación sigue siendo correcta en tiempo, pero el mismo tipo de parámetro se pasa de dos maneras | **T2** — documentar una vez la convención en la firma del puerto, no en cada implementación |
| R3-5 (review-68f3ef68636ecdaa) | La tabla de hashes ilegibles duplica dos casos de `TestVerifyRejectsForeignParameters`; con dos suites separadas los bordes (vacío, campos de más, base64 roto, largos, cola truncada) pueden derivar | **Próxima unidad que toque `password_test.go`** — consolidar en una sola tabla sin perder ningún borde |
| R4-001 (review-a66bc54473160a48) | Con la escalera como única regla, un atacante que falla una vez por ventana mantiene al identificador en denegación indefinida (RF13 prohíbe el lock-out permanente); las salidas son un login exitoso o el comando del operador, y hoy no hay handler que llame al gate | **T2** — al conectar el handler: emitir la alerta de `SustainedThrottle` y documentar la receta del operador en el README de instalación. Decisión del owner registrada en L15 |

## Aceptados (39)

| ID | Hallazgo | Decisión |
|---|---|---|
| R1-transport-relies-on-unseen-usecase-authorization (review-c89517f6ea1d16b0) | El `POST /workflows` no tiene gate de rol en el transporte: la autoridad Owner-only vive en `usecase.SaveWorkflowConfig`, que el propio review no puede ver desde el candidato | **Aceptada — sigue la convención del panel**: `handleAssignTicket` (`internal/web/board.go`) tampoco gatea el rol en el transporte y deja la regla y la sentencia al caso de uso; el doble RBAC del repo se cumple donde importa (el caso de uso re-afirma). El comentario junto a la llamada lo dice, para que no se lea como un olvido |
| R3-touch-cut-at-robustness (review-52a597e2f906a31d) | El test nuevo corta el registro del stub en `@` para extraer el instante; si el stub cambiara de formato, el fallo sería confuso en lugar de claro | **Aceptada** — el stub emite `hash@instant` por construcción; se revisa si el doble cambia de forma |
| R3-head-logout-inherits-405 (review-7bc5802b0956a50f) | `HEAD /logout` hereda el 405 en español del `GET`: `serveHead` normaliza el método a GET y `/logout` es POST-only. Un cliente HEAD recibe el `Allow: POST` de C2 en vez de un 303 | **Aceptada**: HEAD no cambia estado y la respuesta declara el método permitido, así que informa en vez de engañar. Negociar HEAD-produce-el-303 exigiría una segunda semántica de sesión para un verbo que ningún navegador usa en un logout |
| R3-loadclearrace (review-a66bc54473160a48) | `LockoutAdmin.Clear` lee el estado y después borra, en dos statements: un `RegisterLoginFailure` concurrente se borra junto con el resto (aceptable en un desbloqueo) pero el conteo reportado puede ser menor al que realmente se borró | **Aceptada como está** — el desbloqueo es del operador y el reporte es informativo; se documenta la ventana en el doc comment |
| R1-hash-unreadable-oracle (review-bda35ee1d3aa9d43) | El estado `hash_unreadable` distingue una cuenta existente con hash roto de una inexistente | **Aceptada por contrato**: C3 (`internal-panel.md:190-194`) ya declara el costo — es lo que permite al dueño diagnosticar, en un panel detrás de loopback y de un único negocio |
| R1-reset-before-create (review-bda35ee1d3aa9d43) | `RecordSuccess` corre antes de `CreateSession`, así que una escritura fallida deja la escalera reseteada | **Deliberada** (C4 paso 11): sólo se alcanza con contraseña ya verificada, sin beneficio para fuerza bruta. Verificador y review coincidieron |
| R3-email-byte-runne-gap (review-bda35ee1d3aa9d43, repetida en review-ef8a798f0ff1d8ae) | Un email ≤320 runes pero >320 bytes rompería el CHECK de `login_attempts` | **Refutada por medición**: `length()` de SQLite sobre TEXT cuenta CARACTERES — `length('ñ'×320)` = 320 con 640 bytes |
| R3-001 (review-ef8a798f0ff1d8ae) | `RecordSuccess` recibe la grafía cruda del registro y podría no resetear la escalera | **Refutada con código**: `LoginThrottle.RecordSuccess` normaliza internamente (`throttle.go:245-247`), igual que `Check` y `RecordFailure` |
| R3-002 (review-ef8a798f0ff1d8ae) | Segunda afirmación rune/byte sobre el techo del email | **Refutada** por la misma medición que la fila anterior |
| R3-006 (review-98a3c461c83bcf31) | El literal del CSP está duplicado entre la constante y la matriz de tests | **Aceptada**: asertar el literal que recibe el navegador es lo que evita un test auto-referencial que pasaría con una errata en la cabecera |
| NFD-gate-key (verificador S-B) | Una grafía Unicode no canónica (NFD) de una dirección que existe crea una fila propia en `login_attempts`: la clave del gate pliega con `strings.ToLower` de Go (Unicode, sin normalizar NFC/NFD) mientras `accounts` matchea con `lower()` de SQLite (ASCII). Medido: cuatro grafías de la misma cuenta dieron una sola fila; la NFD dio una segunda | **Aceptada** — inerte para fuerza bruta (la resolución falla antes de argon2) y acotada por el CHECK de 320, misma familia que la tolerancia ya declarada en L13/L14. Se revisa si el panel se expone más allá de loopback con varias cuentas |
| R1-port-range (review-15ebf00d81654095) | `resolvePort` accepts ports < 1024 | **No action** — loopback dev skeleton; acceptable, revisit if the listener ever binds non-loopback |
| R3-003 (review-15ebf00d81654095) | `go.mod` pins go 1.27.4 (fine-grained) — CI toolchain resolution dependency | **Monitor** — first CI run green (run 45884152670); no action |
| R1-001 (review-10f6baa897a67c71) | pr-gate.yml: non-numeric guard now exit 1 — fail-closed accepted, spurious red at worst | **No action** — accepted design (sweep review) |
| R1-002 (review-10f6baa897a67c71) | pr-gate.yml: issue_labels still swallows gh stderr; improved message mitigates | **No action** — message is honest and actionable |
| R2-sleep-constant (review-10f6baa897a67c71) | pr-gate.yml: bare 5s literal in the backoff | **No action** — surrounding comment explains the intent |
| R4-001 (review-10f6baa897a67c71) | pr-gate.yml: single fixed backoff, latency grows with linked issues | **No action** — bounded gate (seconds); revisit only if linked PRs grow large |
| R4-002 (review-10f6baa897a67c71) | pr-gate.yml: empty ISSUE now fails vs skips — unreachable in practice (event field always set) | **No action** — out-of-domain input |
| R1-ordering-failclosed-disabled (review-68febdeb10f15fde) | corrupt-row guards run before the Enabled check → corrupt disabled row reports internal error instead of account_disabled | **No action** — fail-safe; error-classification nuance only |
| R2-msg-collision (review-68febdeb10f15fde) | adapter forgetting Enabled surfaces as ErrAccountDisabled, indistinguishable from a real disabled account | **No action** — T4 adapter sets Enabled from is_active strictly (test pins it); residual risk documented |
| R3-002 (review-68febdeb10f15fde) | corrupt-row guard order couples to the observable outcome | **No action** — same nuance as R1-ordering |
| R1-ascii-fold (review-31ae9e99067acc33) | lower() folds ASCII only — non-ASCII local parts compare byte-exact | **No action** — documented deterministic behavior (schema + adapter) |
| R1-enabled-shadow (review-31ae9e99067acc33) | disabled account sharing an identifier shadows a coexisting client row forever | **No action** — spec-compliant (§3.8 accounts-first); F4 panel note: warn when transferring identifiers |
| R1-enum-oracle (review-923a035dd8dd3224) | distinct registration rejections let a gateway-controlling prober map internal identifiers | **Resolved by owner** — keep distinct messages (honest UX, predecessor contract); threat model documented: X-Caller-Id is injected by the trusted loopback gateway, senders cannot present arbitrary identifiers |
| R3-002 (review-923a035dd8dd3224) | limiter budget burned by attempts that fail after admission | **No action** — fail-closed by design; retry-UX note for the F2 scheduler backlog |
| R1-transport-identity-header-trust (review-f90b8b8884381ad5) | identity taken solely from X-Caller-Id with no verification | **No action** — documented design: mitigated by the loopback invariant pinned at the composition root |
| R3-arglimit-undeclared (review-9e50b7843687095a) | argLimit/argOffset live in another file of package mcp, so the sync comment does not cover them | **No action** — cosmetic; the names compile from catalog.go |
| R2-002 (review-8fc68db721abce52) | `CodeInvalidWorkflowState` comment enumerates six sub-rules in prose; a table would keep prose and rules in sync | **No action** — informational; the comment is accurate today |
| R2-004 (review-8fc68db721abce52) | `validMinimal` under-describes its role as the shared mutation base of the rejection tables (`baseConfig` reads more honestly) | **No action** — informational |
| R4-002 (review-facf75c0a9cacc06) | CreateArea is not retry-safe (committed insert + lost response → UNIQUE violation on retry); AssignStaff already uses ON CONFLICT DO NOTHING | **No action yet** — no caller retries today; note for T4's tool design |
| R3-tickets-rotation-no-cursor (review-3541f9c38c60e2af) | NextAreaAssignee returns "" for empty area and for refuse-to-assign alike — callers cannot distinguish; tests cover the paths but production wiring cannot | **No action** — documented contract (empty = no assignment, by design; an empty area is not an error); revisit only if T4/T6 need the distinction |
| run-stop-scheduler-branch-untested (review-d1c4caf768bf04aa R3-003) | run()'s error branch after RunAlertSweeper is unreachable by construction: buildMCPHandler proves NewAlertSweeper starts with the same tick before run() reaches the call | **Disposition 2026-11-29 (checked)** — accepted as defense-in-depth; a test would need an injection refactor for 3 unreachable lines. Do not test it; revisit only if a second RunAlertSweeper call site appears |
| mark-alert-not-area-scoped (T6 worker report, mx27hfnc-4-4isw) | mark_alert_as_sent accepts any internal caller's id without area narrowing (RF11 names no scoping; ids surface through the caller's own narrowed page) | **Advisory 2026-11-29** — accepted for F2 with the use case comment; revisit if a non-Hermes internal consumer appears (RF8-style narrowing would be the model) |
| R1-gate-self-editable (review-0724f59de3f15570) | moving the required gate to `pull_request` makes it self-neuterable: the workflow file evaluated is the PR's merge commit, so a same-repo PR could weaken the linkage/approval/label validation and still satisfy the required check | **Accepted (owner decision, issues #98/#100)** — `pull_request` is the only trigger whose job produces a check the ruleset accepts, and the event policy that would restore `pull_request_target` does not exist in this repository. Control: the owner reads `pr-gate.yml` in the diff of any PR touching it |
| R3-001 (review-e59b2a3d8572dff8) | the redirect now fires only as a downstream effect of a completed `ci` run, so a fork PR whose `ci` never completes is never closed | **No action (documented)** — the workflow is policy, not a security control: it runs on the first completed CI of the fork PR, and a skipped/failed CI leaves the PR open for a human, which is the safe direction |
| R4-002 (review-4752ce9307f33209) | `CreateBooking` now reads the client's place before the insert on every domicilio/delivery without an address, so a failing read (a locked database) turns what was a semantic `invalid_booking_address` into an internal error | **Fixed** — T7 advisories unit: the class is decided and documented at the branch. A failing read stays an INTERNAL error and is never read as "the client has no stored place", because that would state a fact about the data nothing measured; an empty place keeps the domain's `invalid_booking_address` (`bookingPlace`, `internal/application/usecase/bookings.go`). `TestCreateBookingSeparatesAnEmptyPlaceFromAFailingRead` pins both outcomes by error class over the same fixture and request |
| R1-coordinate-rejection-message-change (review-3bedea9422c35a63) | an out-of-range lat/lng now answers `-32602 invalid_arguments` where the baseline answered `-32002 invalid_client_address`: an observable error-code change for the same input | **Deliberate (accepted)** — it is the advisory that unit closed, announced in the issue; the schema now states the bounds the decoder enforces |
| R3-001 (review-3bedea9422c35a63) | `NewRegisterClientWithAddress` refuses any store without `ClientPlaceRegistrar`, so compositions the baseline accepted now fail at construction | **Deliberate (accepted)** — fail-fast for the atomicity contract; the production adapter implements it and the refusal is pinned by its own test |
| loss-log-uses-stdlib-log (review-d1c4caf768bf04aa R3-001) | **Aceptado (verificado 2026-11-29)** — el servicio no tiene logger estructurado (no hay slog/zap; `log.Printf` es la convención); la condición del advisory («si el servicio usa uno») es falsa. Se revisita cuando exista una fachada de logging |

## Cerrados (157)

### Fixed (146)

| ID | Evidencia |
|---|---|
| R3-cover-save-mint-fallback (review-c89517f6ea1d16b0) | **Fixed — T5, slice S3b**: el fallback del guardado (si el almacén de avisos no puede mintear, la sentencia se renderiza en el documento de esa respuesta en vez de perderse en un 303 mudo) quedó pineado en la ruta: `TestWorkflowsSaveRendersTheConfirmationWhenTheFlashCannotBeMinted` (`internal/web/workflows_test.go`) inyecta `failingFlash`, exige 200 sin cookie de aviso, la frase en el cuerpo y exactamente un write |
| R2-001 (review-69804dd8c025db50) | **Fixed — T5, slice S3a**: `showWorkflows` (`internal/web/workflows.go`) sale temprano cuando el listado de tipos falla con una sentencia semántica: renderiza el aviso SIN construir un selector desde un resultado cero y sin pedir la configuración. Pinned por `TestWorkflowsListLevelRejectionIsTheNoticeAndReadsNoConfig`: 200 con la sentencia del caso de uso y cero lecturas de config |
| R2-002 (review-69804dd8c025db50) | **Fixed — T5, slice S3a**: las dos razones para omitir la lectura de la configuración quedaron en un solo local nombrado (`asksNoType`), así que agregar caminos de fallo en S3 no puede romper la intención en silencio |
| R2-003 (review-69804dd8c025db50) | **Fixed — T5, slice S3a**: el comentario del campo `Workflow` en `internal/web/handler.go` remite a `WorkflowDependencies` (`internal/web/workflows.go`) en vez de repetir la razón de los puertos; un solo archivo tiene la justificación del wiring |
| R1-transition-empty-state-skips-detail-gate + R3-002 (review-dde2ed2bc15869ee) | **Fixed — T5, slice S1**: `handleTransitionTicket` (`internal/web/board.go`) rechaza un `state` vacío o sólo espacios con `msgTransitionEmpty` **antes** de pedir el detalle, así que el gate de B6 ya no tiene puerta lateral. Pinned por `TestTransitionWithAnEmptyStateIsRejectedWithoutReadingTheDetail` (`internal/web/board_rider_test.go`): 303, cero `Transition.Execute`, cero `Detail.Execute` y el aviso en la cookie, con `confirm=1` incluido |
| R3-001 (review-dde2ed2bc15869ee) | **Fixed — T5, slice S1**: `renderBoard` (`internal/web/board.go`) toma el flash **después** de que `readBoard` sale bien, así que un 500 no consume el token de una frase que nadie vio. Pinned por `TestFlashIsNotConsumedWhenTheBoardReadFails` (`internal/web/board_rider_test.go`): el 500 no emite Set-Cookie de borrado y la MISMA cookie, con el almacén sano, todavía muestra la frase |
| R1-flash-claim-loss-on-mint-failure (review-dde2ed2bc15869ee) | **Fixed — T5, slice S1**: `setFlashText` (`internal/web/flash.go`) informa si pudo aparcar la frase y `boardRedirect` (`internal/web/board.go`) renderiza el board con la sentencia en `.Alert` cuando no pudo, en vez de un 303 mudo; `flashAnnouncer` es el seam que hace probable el fallo de minteo. Pinned por `TestTheActionConfirmationIsRenderedWhenTheFlashCannotBeMinted` y `TestTheRejectionSentenceIsRenderedWhenTheFlashCannotBeMinted` (`internal/web/board_rider_test.go`) |
| flash-caducidad (contrato C3) | **Fixed — T4, slice S5**: el aviso de sesión vencida viaja en la cookie `crm_panel_flash` de **un solo uso** (`internal/web/flash.go`): `redirectToLogin` la emite en el 303 y `takeFlash` la borra en la misma respuesta que la muestra, con `Path=/`, `HttpOnly`, `SameSite=Strict`, `Max-Age=60` y `Secure` por la regla de loopback de L3. Se descartó el query flag (`?expirada=1` queda en el historial y en los referrers y lo puede forjar cualquiera). Pinned por `TestTheFlashIsShownOnceAndTheNextLoadSeesNothing` y la tabla de valores manipulados |
| R3-ci-doc-allowbuild-contradiction (review-52a597e2f906a31d) | El párrafo sobre el step afirmaba que `--allow-build` era lo que autorizaba los postinstalls, mientras el comando no lo lleva a propósito. Corregido en el commit aparte que el mismo review aprobó después (`review-bbbadbaaf006e4e4`) |
| R3-workspace-key-validity (review-52a597e2f906a31d) | La allowlist de `web/pnpm-workspace.yaml` no era verificable desde el parche; **la prueba es el run de CI del PR #179**: el paso `web build (pnpm, frozen lockfile)` instaló sin flags y pasó |
| R2-001 (review-bbbadbaaf006e4e4) | Sostenía no poder confirmar si el `run:` seguía pasando el flag; **refutado**: las dos apariciones de `allow-build` en `ci.yml` son los comentarios `:72` y `:79` que dicen que no se pasa, y la línea del comando no lleva ninguno |
| R1-session-cookie-before-csrf-rotation-failure / R3-login-partial-cookie-on-csrf-mint-failure (review-7bc5802b0956a50f) | El login autenticado escribía la cookie de sesión **antes** de mintear el CSRF rotado, así que un fallo de minteo respondía 500 con una sesión viva en el navegador: la persona quedaba adentro mientras el panel le decía que no pudo completar la operación. **Fixed — S-D**: `internal/web/login.go` mintea primero y escribe las dos cookies después, cuando ya nada puede fallar; el minteo es inyectable por `Dependencies.MintCSRF` (nil → `mintCSRFToken`, el composition root no cablea nada) y `TestLoginPostRotationFailureKeepsTheResponseAtomic` (`internal/web/login_test.go`) pinnea las cuatro mitades: 500, **cero** cookies, el cuerpo genérico y la causa en el log. RED observado sobre el orden viejo: `la respuesta 500 emitió la cookie de sesión "sesion-de-prueba-…"` |
| R3-004 (review-98a3c461c83bcf31) | El test de sesión de S-C1 validaba el instante con `mustCanonical`, que devuelve el valor que acaba de validar: probaba forma canónica, no **qué marca** se usó. **Fixed — S-D**: `TestSessionReadUsesTheDigestAndTouchesOnce` toma el reloj alrededor del request y exige que el instante del `FindSessionByTokenHash` caiga dentro de ese rango (comparación lexicográfica: `InstantLayout` es de ancho fijo), y además que `TouchSession` reciba **la misma** marca que juzgó la sesión. `mustCanonical` se eliminó. Desvío anotado: el paquete no tiene reloj inyectable (`middleware.go` lee `time.Now` una vez, y no está en las superficies de esta unidad), así que el contraste es contra el reloj real acotado, no contra un fake |
| R3-005 (review-98a3c461c83bcf31) | El listener del panel nacía sólo con `ReadHeaderTimeout`: una conexión de loopback que abriera el request y lo retuviera dejaba el handler y su goroutine vivos sin límite. **Fixed — S-D**: `newPanelServer` (`cmd/server/main.go`) fija `ReadTimeout` 10 s, `WriteTimeout` 30 s e `IdleTimeout` 120 s además del de cabeceras, con el riesgo escrito al lado y la razón de que un deadline de escritura sea seguro (el panel no hace streaming: documentos y assets) |
| R1-mask-multibyte (verificador S-C2) | `auth.MaskIdentifier` enmascara la parte local por **runas**: `ñ@x.com` ya no escribe media runa (`\xc3*@x.com`), y hay test de UTF-8 válido sobre seis entradas |
| R1-mask-no-domain (verificador S-C2) | Un identificador sin `@` aplica la convención PII del repo: últimos cuatro caracteres visibles y el resto tapado; cuatro o menos se tapan enteros (`abc` → `***`, `5491123456789` → `*********6789`) |
| R1-002 (review-a66bc54473160a48) | `internal/auth/throttle.go` exporta `MaskIdentifier` y tapa el **local part de un carácter** (`a@example.com` → `*@example.com`), que era la fuga real: la fila decía «1–2 caracteres sin `@`», y esos ya salían como `*`/`**`. Corrección registrada en el doc comment del test |
| R4-003 (review-a66bc54473160a48) | `internal/web/login.go` (`logSustainedDenial`) es el consumidor de `SustainedDenial`: una línea con prefijo propio, identificador enmascarado y minutos de denegación |
| R1-001 (review-a66bc54473160a48) | `usecase.Login` clavea el gate sobre `AccountCredentials.Email` resuelto (S-B, `login.go`), no sobre una segunda grafía |
| R3-2 (review-68f3ef68636ecdaa) | Mismo cambio que `R1-001`: una sola normalización, en el borde del gate, y el adaptador recibe la clave ya resuelta |
| R1-token-hash-unsalted (review-68f3ef68636ecdaa) | S-B: token de 32 bytes de CSPRNG y **sólo** su sha256 hex en la fila; test sobre el largo del digest |
| R1-throttle-identifier-normalization (review-68f3ef68636ecdaa) | El handler resuelve la cuenta y el gate clavea sobre esa cuenta (S-B); el identificador crudo ya no es clave en ningún camino nuevo |
| R3-001 (review-2a037ca5bc407acf) | La alerta del formulario sólo aparece tras fallas reales: `internal/web/login.go` la renderiza únicamente desde un resultado, y el primer render no la incluye (test) |
| R3-002 (review-2a037ca5bc407acf) | La espera la emite el gate: test de 429 con `Retry-After` redondeado hacia arriba (29,5 s → 30) y la sentencia con plural correcto |
| R1-whitespace-gate-key (review-bda35ee1d3aa9d43) | El handler recorta el email una vez antes de `Authenticate` (C3): ` owner@example.com ` ya no cuesta un intento. La mitad «fila divergente» se refutó: `NormalizeLoginIdentifier` trimea |
| R3-1 (review-68f3ef68636ecdaa) | `internal/repository/sessions.go:160-166` rechaza una `Session` ya revocada en vez de insertarla activa (no escribe fila: `TestCreateSessionRefusesAnAlreadyRevokedSession` cuenta `sessions`) |
| R3-3 (review-68f3ef68636ecdaa) | `internal/repository/sessions.go:75-84,233-256` escribe con predicado `last_seen_at < ?` y distingue por el probe `activeSessionExists` entre instante viejo (no-op, `found=true`) y sesión inactiva (`found=false`); convención documentada en el puerto (`domain/ports_session.go`) |
| R3-missingclitest (review-a66bc54473160a48) | `cmd/server/setup_test.go` fija los cinco caminos de `--clear-login-attempts` (borra 6, sin intentos, identificador vacío, uso combinado, y la grafía `  CLEARED@Example.COM  ` → `cleared@example.com`) más el path sin base |
| R4-002 (review-a66bc54473160a48) | `cmd/server/setup.go:155-162` verifica la existencia del archivo antes de `db.Open` y falla cerrado nombrando el path y `MCP_DB_PATH`; `TestClearLoginAttemptsRefusesAMissingDatabase` pinnea que no se crea ninguna base |
| R3-001 (review-15ebf00d81654095) | cmd/server/main.go:145-149 filtra http.ErrServerClosed |
| R3-002 (review-15ebf00d81654095) | cmd/server/main_test.go:148-158 pinnea 1 y 65535 |
| R3-004 (review-15ebf00d81654095) | ci.yml:53 golangci-lint-action pinneada por SHA |
| R2-correction-lines-opaque (review-bc24a6f33f5241a5) | AGENTS.md:191-192 explica el criterio de líneas de diff |
| R2-001 (review-bc24a6f33f5241a5) | AGENTS.md:398-400 referencias cruzadas |
| R4-pr-gate-case-silent-exit (review-cc27ad41eef79137) | pr-gate.yml:158-159 exit 1 + ::error:: |
| R4-pr-gate-retry-no-backoff (review-cc27ad41eef79137) | pr-gate.yml:105-111 reintento con espera |
| R2-002 (review-cc27ad41eef79137) | pr-gate.yml:105-111 helper único |
| R3-mcp-body-assert (review-6c2652d0ceedee5c) | cmd/server/main_test.go:44-46 afirma Content-Type |
| misspell/Spanish (T3 worker report) | .golangci.yml:20-32 ignore-rules de misspell |
| R1-lookup-interface-broad-identity (review-68febdeb10f15fde) | callerlookup.go:278-296 + resolver.go:70-77 fail-closed |
| R2-sentinel-type (review-68febdeb10f15fde) | auth/errors.go:58-69 centinelas *CallerError |
| R3-001 (review-68febdeb10f15fde) | mcp/errors.go:170-186 colapsa a -32603 |
| misspell/producto (T4 worker report) | .golangci.yml:28 |
| auth port doc order (T4 worker report) | auth/lookup.go:46-53 'ACCOUNTS FIRST' |
| R2-002 (review-31ae9e99067acc33) | auth/resolver_test.go:58-60 callCount()==0 |
| R2-003 (review-31ae9e99067acc33) | internal/db/open_test.go:49 |
| R2-004 (review-31ae9e99067acc33) | migrate.go:24-35,113-127 seeds con args + validateSeeds |
| R3-001 (review-31ae9e99067acc33) | open.go:120-166 buildDSN con url.Values |
| R3-003 (review-31ae9e99067acc33) | migrate.go:130-140 COUNT/MAX agregado |
| R3-004 (review-31ae9e99067acc33) | open.go:75-110 rollback de creación; open_test.go:79 |
| misspell/clientes (T5 worker report) | .golangci.yml:27 |
| R1-displayname-unbounded (review-923a035dd8dd3224) | register_client.go:34 y :322 tope de 120 runas |
| R3-001 (review-923a035dd8dd3224) | mismo tope; schema maxLength:120 en :65 |
| misspell/conversacional+argumentos (T6 worker report) | .golangci.yml:29-30 |
| R1-backlog-displayname-pending (review-f90b8b8884381ad5) | tope aplicado; filas L48/50/56 leen Fixed |
| R3-dbhandle-leak-composition (review-f90b8b8884381ad5) | main.go:180-188 defer con flag committed |
| misspell/problemas+columnas (T7 worker report) | .golangci.yml:31-32 |
| misspell/transicion (T8 worker report) | .golangci.yml:33 |
| R1-ticket-clientid-trust (review-9e50b7843687095a) | mcp/tickets.go:516-519 rechaza client_id de no-interno |
| R3-schema-decoder-bounds (review-9e50b7843687095a) | tickets.go:501,594,686 aplican las cotas del use case |
| R3-dbhandle-close-untested (review-9e50b7843687095a) | cmd/server/wiring_test.go:35 |
| R3-listresult-iserror (review-9e50b7843687095a) | mcp/tickets_test.go:441-443 afirma IsError |
| R3-mask-split-run (review-e72126401bac0e55) | usecase/tickets.go:1017-1070 enmascarado por cluster, últimos 4 |
| R1-NOTE-RACE (review-e72126401bac0e55) | repository/tickets.go:496-505 touch guardado en tx |
| R3-note-nonatomic (review-e72126401bac0e55) | misma transacción única |
| R3-coverage-scope (review-5454437ecf8e8556) | volume_test.go:46-51; índice schema.go:625 |
| R2-003 (review-f2804076427b37a2) | odd/tasks/core-mcp.md:81 marca e-mail pendiente |
| R3-1 (review-8fc68db721abce52) | domain/workflow.go:133-142,267 tope 8760 |
| R3-2 (review-8fc68db721abce52) | workflow.go:214-227 regla de espacios |
| R3-3 (review-8fc68db721abce52) | workflow_test.go:97 acepta 1h |
| R2-003 (review-8fc68db721abce52) | usecase/errors.go:12-22 nombra la condición de borrado |
| R3-002 (review-facf75c0a9cacc06) | repository/workflow_parity_test.go:12-23,152-155 |
| R4-001 (review-facf75c0a9cacc06) | usecase/workflow_admin.go:207-232 rechaza borrados |
| R3-ticket-type-default (review-3541f9c38c60e2af) | repository/roundrobin.go:25-31 documenta el trade-off |
| R3-tickets-ticket-type-rule (review-3541f9c38c60e2af) | repository/tickets_test.go:246 |
| R3-1 (review-fed0cbe89c459363) | mcp/tickets_engine_test.go:115 afirma el estado |
| R3-2 (review-fed0cbe89c459363) | mcp/tickets_test.go:83-91 mapa nombre→id |
| R3-3 (review-fed0cbe89c459363) | tickets.go:103 deriva MaxTicketTypeNameLen |
| actions-pin-by-SHA (review-t6ci-recovery-1) | ci.yml:33,36,53 las tres uses con SHA |
| enqueue-failure-after-commit (review-d3ae28018c6f28db R3-001) | usecase/tickets.go:444-446,917-919 sólo log |
| scheduler-tick-unbounded (review-d3ae28018c6f28db R3-002) | main.go:419-424 rechaza sub-segundo |
| runalertsweeper-swallows-config (review-d3ae28018c6f28db R3-003) | main.go:397-402 rechaza antes de committed=true |
| R3-001 (review-9902a726152d3b0a) | harness :247-253 S11a/S11b |
| R3-002 (review-9902a726152d3b0a) | harness :269-284 sandbox meta + S12 |
| R3-003 (review-9902a726152d3b0a) | harness :260-262 S13 |
| R2-harness-path-double-derivation (review-9902a726152d3b0a) | harness :24-27 un solo SCRIPT_DIR |
| R3-area-off-grid-false-slot-taken (review-69e9947ad3130528) | usecase/bookings.go:1491-1498 CodeBookingSlotOffGrid |
| R3-rotation-counts-cancelled (review-69e9947ad3130528) | repository/bookings.go:159 state = 'activa' |
| R3-cancel-readback-race (review-69e9947ad3130528) | repository/bookings.go:284-310 una sentencia guardada |
| R1-arbitrary-head-lookup (review-e59b2a3d8572dff8) | close-unsolicited-prs.yml:96 igualdad por head SHA |
| R1-branch-query-injection (review-e59b2a3d8572dff8) | close-unsolicited-prs.yml:89 path fijo pulls?state=open |
| R3-002 (review-e59b2a3d8572dff8) | close-unsolicited-prs.yml:104-112 >1 → warn, no cierra |
| R3-003 (review-e59b2a3d8572dff8) | close-unsolicited-prs.yml:90-95,124-129 rc + ::warning:: |
| R3-004 (review-e59b2a3d8572dff8) | close-unsolicited-prs.yml:45 clave repo+head_sha |
| R1-comment-accuracy (review-e59b2a3d8572dff8) | close-unsolicited-prs.yml:37-46 describe el path real |
| R3-005 (review-e59b2a3d8572dff8) | AGENTS.md:347-349 y :373-374 |
| R1-arbitrary-head-lookup (review-22959929c1595924) | duplicado de L110 |
| R1-branch-query-injection (review-22959929c1595924) | duplicado de L111 |
| R3-003 / R3-004 (review-22959929c1595924) | ambas mitades shipadas (:90-95, :45) |
| R2-meta-begin-global-reliance (review-96663aa3b93a533f) | harness :52-58 regla del subshell |
| R2-s11-comment-cites-count (review-96663aa3b93a533f) | harness :237-239 nombra los cuatro edges |
| R3-002 (review-96663aa3b93a533f) | harness :52-58 contrato de begin() corregido |
| R2-001 (review-a6fb1cc78513dc40) | domain/booking.go:178; schedule_test.go:28 |
| R2-002 (review-a6fb1cc78513dc40) | docs/PRD.md:986 1.14 es la última fila |
| R3-mixed-instant-precision (review-a6fb1cc78513dc40) | domain/instant.go:65 NormalizeInstant |
| R3-001 (review-5c246ac9f0c2562b) | domain/slots_test.go:576 test de fall-back |
| R3-002 (review-5c246ac9f0c2562b) | slots_test.go:607 ascendente sin duplicados |
| R3-003 (review-5c246ac9f0c2562b) | domain/slots.go:67-71 guard maxBuffer |
| R1-trim-before-quote-strip (review-8c8e99eb93eb29de) | scan-forbidden-identifiers.sh:148-156 quote-aware; S5a-c harness :140-151 |
| R1-comment-strictness-fp (review-8c8e99eb93eb29de) | AGENTS.md §Secrets; S10 harness :174-179 |
| R2-guard-comment-density (review-8c8e99eb93eb29de) | scan-forbidden-identifiers.sh:120-129 contrato y punteros |
| R2-scan-fixtures-self-contained (review-8c8e99eb93eb29de) | harness :63 se copia a sí mismo; S8 :264-268 |
| R3-002 (review-8c8e99eb93eb29de) | harness :99-108 exige marcador ::error:: |
| R3-003 (review-8c8e99eb93eb29de) | S10 harness :174-179 |
| R1-comment-skip-gap (review-fdd47ebfb2131f6d-v12-fix) | scan-forbidden-identifiers.sh:130-186 escanea toda línea |
| R3-001 (review-fdd47ebfb2131f6d-v12-fix) | scan-forbidden-identifiers.sh:148-158 trim→comentario→placeholder |
| R3-002 (review-fdd47ebfb2131f6d-v12-fix) | scan-forbidden-identifiers.sh:101-104 bot_lc local |
| feeder-spaced-assignment (own finding, issue #82) | scan-forbidden-identifiers.sh:186 feeder admite espacios |
| R1-notes-schema-length (review-a7ca1b824b88fd06) | mcp/bookings.go:911-919 tope 2000 runas; test :526 |
| R1-warn-annotation-branch (review-13c4be7caf94a3e0) | close-unsolicited-prs.yml:99 limpia controles y ::→# |
| R3-002 (review-13c4be7caf94a3e0) | duplicado de L146 |
| R3-001 (review-13c4be7caf94a3e0) | close-unsolicited-prs.yml:88-89 --paginate |
| R3-003 (review-13c4be7caf94a3e0) | close-unsolicited-prs.yml:100 conteo awk |
| R1-buffer-week-non-atomic (review-70e4bdf3dfdd4d1b) | repository/schedules.go:172-196 una tx; test :256 |
| RF10-prefill-default-address (F3 DoD gap) | schema.go:380,388 + usecase/bookings.go:744-763 |
| R3-003 (review-4d52c4c09a16a422) | la fila duplicada `prefill-address-write-after-insert` quedó una sola vez: eliminada en #134 y el formato del archivo la previene |
| prefill-address-write-after-insert (own finding, T7) | the client's address is written in a second statement after the client insert, so a failure between them leaves a registered client with no stored address — the same state as a client that never shared one, and the caller reads an internal error | **Fixed** — T7 advisories unit: `ClientsRepo.CreateClientWithAddress` writes the row and its place in ONE transaction (`internal/repository/clients.go`), and `RegisterClientWithAddress` uses it for a first admission while the idempotent path stays a place-only update (`internal/application/usecase/clients.go`). `TestCreateClientWithAddressIsOneTransaction` injects the failure with the `default_lng` CHECK and asserts no client row survives it; `TestCreateClientWithAddressStoresTheRowAndItsPlace` and `TestRegisterClientWithAddressAdmitsTheRowAndItsPlaceInOneWrite` pin the pair, and `TestRegisterClientWithAddressKeepsTheIdempotentPathAPlaceOnlyUpdate` pins the retry shape |
| R3-004 (review-4752ce9307f33209) | the wire schema declares `minimum`/`maximum` for lat/lng, but the raw tool path performs no schema validation and `decodeRegisterClientArgs` only checks types, so an out-of-range coordinate is answered as `-32002 invalid_client_address` instead of the `-32602` the advertised JSON Schema implies | **Fixed** — T7 advisories unit: bounded in the decoder, because the schema promises it. `decodeRegisterClientArgs` refuses a lat/lng outside the published range with its own -32602 `invalid_arguments` message and the input schema is built from the same four constants (`internal/mcp/register_client.go`), so a published bound cannot exist unenforced; `usecase.ClientAddress.Validate` keeps the pair/address rules and can still refuse semantically. `TestRegisterClientRejectsOutOfRangeCoordinatesAsProtocolErrors`, `TestRegisterClientAcceptsTheCoordinateBoundaries` and `TestRegisterClientSchemaDeclaresTheBoundsTheDecoderEnforces` pin the three halves |
| R2-001 (review-8fc68db721abce52) | el subtest del tope construye un anillo por offset: 201 pares **distintos** sobre los 48 estados extra, así rechaza el tope y no un duplicado del propio builder |
| ci.yml-header-run-reference-rot (review-t6ci-recovery-1) | el header cita el check requerido `ci` y el ruleset `main-ci-gate` —verificables en el repo— en vez de un run id externo; el workflow parsea |
| R3-sweep-bound-message-coupling (review-0713f4c9bdb1bf45) | el subtest afirma `CodeInvalidWorkflowState` y el número (`MaxDeadlineHours`), no la frase en español; cambiar el tono del mensaje ya no lo rompe, cambiar el 8760 sí |
| R3-sweep-fallback-empty-type-id (review-0713f4c9bdb1bf45) | `ticketTypeID` deriva un id estable para un nombre que la tabla no conoce, así «tipo inventado» deja de leerse como el id vacío |
| R3-005 (review-5c246ac9f0c2562b) | `appendFragmentSlots` salta el head en un paso (`for start.Before(query.From)`) sin mover el ancla: el ancla del fragmento es la regla 5 (`slots.go:152`) y su test (`slots_test.go:358-369`). La disposición original de esta fila («arrancar en max(fragmento, From)») era **incorrecta**: habría contradicho ese test y hecho que dos ventanas solapadas vieran slots distintos |
| R3-004 (review-13c4be7caf94a3e0) | comentario de `begin()` comprimido a cuatro líneas conservando los dos hechos (consume `$REPO`/`$OUT` y no los reasigna; sólo `meta_begin` los mueve, por eso S9 lo llama en subshell); self-test del harness 32/32 |
| R1-nil-buffer-no-guard (review-9acbf3ac9bdc06e4) | el guard (`selectBookableStaff`) corre también cuando no hay buffer, dentro de la transacción; test con cuenta desactivada (#140) |
| R1-store-copy-of-register-chain / R3-002 (review-3bedea9422c35a63) | `executeWith(ctx, cmd, clients)` recibe el store por parámetro: ya no se copia el use case de registro (#140) |
| R3-003 / R4-001 (review-3bedea9422c35a63) | clase del fallo del camino idempotente decidida y documentada (interno, el lugar previo intacto) y pinneada con test (#140) |
| R2-001 (review-31ae9e99067acc33) | los cuatro helpers son un solo camino: `matchRow[T]` (`callerlookup.go:213`) es el único ejecutor de statements y los cuatro usos son datos (`accountLookup:186`, `clientLookup:190`); consumidores en `:83` y `:91` |
| R3-002 (review-31ae9e99067acc33) | `auth.ErrCallerNotFound` se produce en **un** lugar (`callerlookup.go:105`): `matchRow` reporta «sin fila» como `found=false, err=nil` y «no pudo correr» como error, con la distinción escrita en su doc (`:200-210`) y pinneada por `TestLookupSeparatesNoRowFromQueryFailure` |
| R3-tickets-rotation-renamed (review-3541f9c38c60e2af) | port `Clock` en `internal/application/usecase/clock.go` (una lectura por operación en alta, transición y barrido) **y** el instante viaja en el comando: el adapter bindea `created_at`/`updated_at`/`closed_at` en vez de pedirle `strftime('now')` a SQL, así que las marcas y el deadline de un mismo comando salen de una sola lectura — `internal/repository/tickets_test.go` `TestOneCommandStampsItsRowFromOneRead` (RED observado al devolver `strftime` a la sentencia) |
| R3-visibilityf-staff-test-authority (review-66ae34a0119d47f4) | test de repositorio contra SQLite migrado que pinnea el predicado donde vive el SQL (`TestTicketListVisibilityPredicate`): sin restricción → todo; restringido → no asignados + asignados al viewer; vista de cliente → sólo lo suyo. El narrowing por área es del use case y lo pinnean los tests de RF8 — el contrato de la división queda escrito en el test |
| R1-unvalidated-instant-column (review-e50e4dabde00ebe8) | el adapter valida la forma canónica del instante (UTC, milisegundos, `Z`) en alta y transición (`validateInstant`, `canonicalInstantLayout`) y rechaza lo demás **sin escribir**; `TestTicketInstantsMustBeCanonical` cubre offset, sin milisegundos, sin zona y microsegundos. Reportado por dos lentes independientes (`review-e50e4dabde00ebe8` y `review-875ad9697161ecae`), cerrado una sola vez |
| R3-at-unvalidated (review-875ad9697161ecae) | el adapter valida la forma canónica del instante (UTC, milisegundos, `Z`) en alta y transición (`validateInstant`, `canonicalInstantLayout`) y rechaza lo demás **sin escribir**; `TestTicketInstantsMustBeCanonical` cubre offset, sin milisegundos, sin zona y microsegundos. Reportado por dos lentes independientes (`review-e50e4dabde00ebe8` y `review-875ad9697161ecae`), cerrado una sola vez |
| R3-001 (review-582051e9f0478646) | **Fixed — T4, slice S2 de la unidad (advisories de T3)**: el flag se bindea (`createOwner := flags.Bool(...)`, `cmd/server/setup.go:101`) y el camino se elige por `*createOwner` (`:127`), no por la presencia en `flags.Visit`, así que `=false` ya no pide el alta; los cuatro flags del Owner se siguen rechazando cuando el alta no se pidió. `TestRunSetupCreateOwnerFalseCreatesNothing` (`cmd/server/setup_test.go:574`) pinnea que `--create-owner=false --phone --email --password-stdin` falla nombrando la regla y no deja ni archivo de base |
| R3-002 (review-582051e9f0478646) | **Fixed — T4, slice S2 de la unidad (advisories de T3)**: `readPassword` (`cmd/server/setup.go:264`) exige que la segunda lectura conteste `io.EOF` y rechaza con un `setup: ` en español —«la contraseña no puede tener saltos de línea»— cualquier stream que traiga otra línea, antes de resolver la base, en vez de truncar el secreto. `TestRunSetupCreateOwnerRejectsAPasswordWithALineBreak` (`cmd/server/setup_test.go:603`) pinea el rechazo y la ausencia de archivo |
| R3-003 (review-582051e9f0478646) | **Fixed — T4, slice S2 de la unidad (advisories de T3)**: `mapOwnerConstraint` (`internal/repository/owner.go:72`) exige primero la frase `UNIQUE constraint failed` (`:77`) y sólo entonces matchea el token de columna o el nombre del índice, así que un fallo que no es de unicidad vuelve envuelto como error interno; los tres sentinels y su comportamiento ante violaciones reales quedan intactos. `TestCreateOwnerLeavesANonUniqueFailureInternal` (`internal/repository/owner_test.go:153`) lo fuerza con un trigger que aborta con «write failed: accounts.role check» y comprueba que no es ningún sentinel |

### Obsolete (11)

| ID | Por qué ya no aplica |
|---|---|
| R1-001 / R1-002 (review-cc27ad41eef79137) | el re-flag best-effort ya no existe: pr-gate.yml:180-186 falla el job |
| R3-mcp-errch-drain (review-6c2652d0ceedee5c) | main.go:112 make(chan error, 1): el envío no puede bloquear |
| CallerError placement (T3 worker report) | internal/domain/ existe; CallerError se queda en auth por decisión de T6 |
| R1-transition-state-decode (review-9e50b7843687095a) | vocabulario por tipo: tickets.go:608-647 string libre por diseño, pinneado en tickets_engine_test.go:151 |
| R3-001 (review-facf75c0a9cacc06) | terminal es config: 'cerrado' fijo ya no existe, usecase/tickets.go:630-638 |
| R3-001 (review-b4111ae51d208389) | AGENTS.md:336-340 nombra las tres sondas |
| R3-001 (review-96663aa3b93a533f) | verificado benigno: el redirect de run_guard lo crea, harness :89 |
| R3-004 (review-5c246ac9f0c2562b) | premisa refutada: bookings nace en la migración 6, schema.go:231-243 |
| R1-coordinates-unbounded (review-a7ca1b824b88fd06) | claim refutado: domain/booking.go:343-360 y usecase/clients.go:83-104 |

| R3-001 / R3-002 (review-4d52c4c09a16a422) | falsos positivos verificados: el check de nil vive en `bookings.go:298` y la fila del test en `bookings_test.go:407`, ambos del commit de T7, que ese candidato no tocaba |

> Filas fusionadas por ser el mismo hallazgo en otra lineage: `R1-displayname-unbounded (review-923a035dd8dd3224)`, `R3-dbhandle-leak-composition (review-f90b8b8884381ad5)`, `R1-transition-state-decode (review-9e50b7843687095a)`.
| R3-001 / R3-002 (review-22959929c1595924) | fila de tránsito: el mismo hallazgo que su review sucesor, ya cerrado arriba (`close-unsolicited-prs.yml:88-120`). Se retira para no contar dos veces lo mismo |
