# internal-panel — F4: panel web interno (Astro embebido)

Abre la Fase 4 (RF13–RF18): el negocio opera completo desde el navegador, con el panel
servido desde el binario único en `127.0.0.1:3002`. El PRD no trae revisión propia de F4;
las decisiones de producto de apertura están en L2–L5 y las disposiciones del padre en L6–L7.

## Specs

**S1 — RF13: login con sesión de servidor**

> **RF13: Panel interno — login con sesión de servidor**
> - **Descripción**: login email+contraseña contra `accounts` (argon2id), sesión en SQLite con
>   cookie `HttpOnly`/`Secure`/`SameSite=Strict`, expiración e inactividad, CSRF
>   double-submit, rate-limit/backoff en intentos fallidos. 2FA TOTP: fase posterior (Could).
> - **Prioridad**: Must (F4)
> - **Criterios de Aceptación**:
>   - [ ] Dados 5 intentos fallidos, cuando se intenta un 6.º, entonces hay backoff
>     creciente documentado (no lock-out permanente).
>   - [ ] Dada una sesión activa, cuando el Owner/Admin borra la cuenta o desactiva al
>     usuario, entonces la sesión queda revocada en el próximo request.

**S2 — RF14: board de tickets y operación**

> **RF14: Panel — board de tickets y operación**
> - **Descripción**: board de tickets filtrable por área/estado/asignado según visibilidad;
>   acciones: transicionar, comentar, tomar, asignar (según rol).
> - **Prioridad**: Must (F4)

**S3 — RF15: editor de workflows**

> **RF15: Panel — editor de workflows**
> - **Descripción**: UI para tipos/estados/transiciones/reglas declarativas con validación
>   íntegra antes de guardar (mismas reglas que RF6).
> - **Prioridad**: Must (F4)

**S4 — RF16: settings del negocio**

> **RF16: Panel — settings del negocio**
> - **Descripción**: perfil del negocio y canales, catálogo, staff (roles, `is_bookable`,
>   horarios), áreas, umbral de fidelización. Todo el setup post-owner vive acá (sin TUI, sin
>   wizard de instalación).
> - **Prioridad**: Must (F4)

**S5 — RF17: reportes, export CSV y gráficos**

> **RF17: Panel — reportes, export CSV y gráficos**
> - **Descripción**: dashboard operativo (tickets abiertos/overdue por tipo, área y SLA,
>   actividad de clientes, reincidencia, inactivos, ranking) + export CSV/JSON por reporte +
>   gráficos simples de tendencia semanal.
> - **Prioridad**: Must (F4 base / F5 fidelización + export)

**S6 — RF18: bootstrap por CLI mínimo**

> **RF18: Bootstrap por CLI mínimo**
> - **Descripción**: `crm-ai-business setup --create-owner` crea la cuenta Owner (único paso
>   de terminal del producto); el resto del setup se hace en el panel. Hasta F4 (panel), las
>   fases de desarrollo usan fixtures documentadas.
> - **Prioridad**: Must (F4)
> - **Criterios de Aceptación**:
>   - [ ] Dada una DB vacía, cuando corre `setup --create-owner`, entonces la cuenta queda
>     resuelvable como `owner` por teléfono y no se puede crear un segundo owner (invariante
>     single-owner heredada).

*(El PRD escribe literalmente "resuelvable": se cita verbatim y el typo viaja al rider de la
revisión 1.15 junto con la frase de "único paso de terminal" de L6.)*

**S7 — F4: entregables y Definition of Done**

> ### Fase 4: web interna (Estimación: L)
>
> **Objetivo**: el negocio opera completo desde el navegador sin terminal.
>
> **Entregables**:
> - Panel Astro embebido (`go:embed`): login con sesión (argon2id/CSRF/rate-limit), board de
>   tickets, editor de workflows, settings completos (perfil, catálogo, staff, áreas),
>   reportes base.
> - `crm-ai-business setup --create-owner` (bootstrap CLI mínimo).
>
> **Definition of Done**:
> - [ ] RF13–RF18 verificados; flujo real: VPS → CLI owner → login → configurar negocio.
> - [ ] Panel sirve desde el binario único en `127.0.0.1:3002`; build verificado en release.

**S8 — RF3: fusión de clientes duplicados en su fase declarada**

> **RF3: Registro e identidad de clientes**
> - **Descripción**: `clients.id` es un **UUID interno**; los identificadores naturales son
>   `phone` (UNIQUE nullable, verbatim) y `email` (UNIQUE nullable sobre `lower(email)`).
>   Un cliente nuevo se auto-registra en el canal por el que llegó (loop con rate-limit por
>   identificador de canal): WhatsApp-first crea con `phone`; e-mail-first crea con `email`
>   (y `phone` NULL). Reclamar por chat un email que ya pertenece a otro cliente NO
>   auto-vincula (fail-closed): error semántico con degradación elegante + **alerta de
>   sugerencia de merge** (`posible-duplicado`) para Owner/Admin. `merge_clients` (Owner/Admin)
>   fusiona duplicados preservando historia (tickets, reservas, eventos).
> - **Prioridad**: Must (F1 registro por canal) / alerta `posible-duplicado` y `merge_clients`:
>   Should (F2 y F4 respectivamente)
> - **Criterios de Aceptación**:
>   - [ ] Dados dos clientes duplicados con tickets y reservas, cuando el Owner ejecuta
>     `merge_clients`, entonces el sobreviviente conserva todos los tickets, reservas y
>     eventos y el duplicado deja de resolverse.

*(Las otras dos casillas de RF3 ya se verificaron en F1 — `odd/tasks/core-mcp.md`; T7 implementa
la última. El contrato del repo que la gobierna es `AGENTS.md:132`: el re-point de claves
foráneas al UUID sobreviviente ocurre en una sola transacción, y los identificadores naturales
nunca son claves foráneas.)*

## Tasks

| ID | Specs | Work unit | Route | Commit |
|---|---|---|---|---|
| D1 | S1–S7 (transversal) | sistema de diseño mínimo: tokens (color, tipografía, espaciado, radios), shell con navegación y componentes base (tabla, formulario con error en español, badge de estado, vacío, carga, confirmación destructiva) en `design/internal-panel/` y fijado en este doc | inline | `design/system.md` + `design/system.html` (L11) |
| D2 | S1–S7 (transversal) | dos direcciones visuales HTML de login y board; el owner elige una y queda como referencia de implementación | inline | `ceacc18` (#156) — **elegida por el owner: 01 + 02** (L10). 906 líneas en un solo slice, **deliberado**: A y B son alternativas que se comparan juntas, y separarlas en dos PRs obligaría a juzgar una dirección sin su contraparte |
| T1 | S1 | esquema y dominio de sesiones: migración v9 `sessions` (hash del token, cuenta, expiración, inactividad), port + adaptador, argon2id (hash/verify) y gate de rate-limit/backoff con sus números documentados | inline | — |
| T1b | S1 | **desbloqueo del operador** (L15): tool MCP `clear_login_attempts` Owner-only que borra el estado del gate de un identificador, porque un lock-out sostenido se resuelve con una acción del operador y el chat sigue funcionando cuando el panel está trabado. Es requisito de RF13 ("no lock-out permanente"), no un extra | inline | — |
| T2 | S1, S7 | `internal/web` + embed: proyecto `web/` (Astro + Tailwind + TS strict), `internal/webassets` con `go:embed`, servidor en `127.0.0.1:3002` desde el composition root, middleware de sesión/CSRF/headers, login GET/POST, logout, cookie Host-aware, y el step de CI web → embed → Go (R5, `PRD:900`) | inline | — |
| T3 | S6 | `crm-ai-business setup --create-owner`: cuenta Owner resoluble por teléfono, invariante single-owner, coherencia del subcomando `setup` existente (`setup --timezone`, `cmd/server/setup.go:16-45`) y la **revisión PRD 1.15** (reescribe la frase de «único paso de terminal» de RF18 y corrige el typo «resuelvable», L8) | inline | — |
| T4 | S2 | board de tickets filtrable por área/estado/asignado según visibilidad, con las acciones transicionar, comentar, tomar y asignar bajo la matriz de roles de L4 | inline | — |
| T5 | S3 | editor de workflows: tipos/estados/transiciones/reglas con la validación íntegra de RF6 antes de guardar, reusando `usecase.WorkflowAdmin` | inline | — |
| T6 | S4 | settings del negocio: perfil y canales, catálogo, staff (roles, `is_bookable`, horarios), áreas y umbral de fidelización; incluye la retry-safety de `CreateArea` (backlog `R4-002`, `odd/tasks/backlog.md:47`) | inline | — |
| T7 | S8 | `merge_clients` desde el panel (Owner/Admin) con re-point transaccional de FKs, más el aviso de transferencia de identificadores que pide el advisory aceptado `R1-enabled-shadow` (`odd/tasks/backlog.md:39`) | inline | — |
| T8 | S5 | reportes base de F4: dashboard operativo y tendencia semanal según L6; el export CSV/JSON queda en F5 como declara la prioridad del RF | inline | — |
| T9 | S7 | docs (`docs/demo.md` §F4, `docs/pairing.md` con el `setup --create-owner` real) + DoD de F4 verificado end-to-end + cierre de la fase | inline | — |

## Log

- **L1** — Pedido del owner que abre la fase, verbatim: *"Lo que sea de CodeGraph descartalo
  de los pendientes, no vamos a usar CodeGraph. Arranquemos con F4 incluyendo las 2 deudas
  menores donde corresponda. Te parece bien?"* CodeGraph sale del inventario de pendientes
  por decisión del owner; queda sólo como memoria histórica (`crm-ai-business/codegraph-decision`).
- **L2** — **Diseño de la web en esta etapa** (decisión del owner): *"Sistema + artboards
  (login y board)"* — tokens y componentes base se fijan en el feature doc, y antes de
  codear pantallas se presentan dos direcciones visuales de login y board para que el owner
  elija. D1 y D2 existen por esta decisión; las pantallas (T4–T8) implementan sobre esos
  tokens. El flujo de diseño del harness (inventario de fuentes + `design/system.md`) se
  corre al abrir D1.
- **L3** — **Cookie `Secure` contra loopback** (decisión del owner): *"Según el Host del
  request"*. La cookie lleva `Secure` salvo cuando el Host del request es
  `127.0.0.1`/`localhost`. Resuelve la contradicción real entre `PRD:567` (exige `Secure`) y
  `PRD:311-312,844` (el panel vive en `http://127.0.0.1:3002`): el origen loopback no puede
  filtrar la cookie fuera de la máquina, y el acceso remoto llega por túnel WireGuard, que ya
  cifra el tránsito (`docs/remote-access-tailcat.md:15-19`). Un despliegue remoto servido en
  HTTP plano sin cifrar deja de persistir la sesión de forma visible: es un despliegue mal
  configurado, nunca una degradación silenciosa.
- **L4** — **Matriz de roles del panel** (decisión del owner): Owner todo, incluida gestión de
  cuentas; Admin todo salvo crear o borrar Owner; Staff board de su visibilidad + agenda, sin
  settings, workflows, reportes ni cuentas. El PRD sólo define visibilidad de tools (§3.8) y
  de tickets, así que esta matriz es la que gobierna T4–T8 (RN "least privilege" de
  `AGENTS.md`).
- **L5** — **`merge_clients` en F4** (decisión del owner): entra, desde el panel de clientes,
  con el aviso de transferencia de identificadores. Cierra RF3 en su fase declarada
  (`PRD:399`) y paga el advisory aceptado `R1-enabled-shadow`.
- **L6** — **Disposiciones del padre** (derivadas, revisables por el owner):
  - **RF17 en F4** = dashboard operativo + tendencia semanal; **export CSV/JSON queda en F5**,
    que es lo que declara la prioridad del propio RF (`F4 base / F5 fidelización + export`).
  - **Deudas de doc de F3 cerradas en el commit de apertura de esta fase**, que es su primer
    slice de docs: el commit de T7 (`ddc5d54`) se registra en `odd/tasks/bookings.md:79`, y se
    agrega **L21 append-only** a ese Log —el Log es evidencia append-only, así que el renglón
    de L19 que declaraba la pre-carga como no implementada no se edita: L21 lo supersede
    explícitamente.
  - **Pendiente para el owner, no ejecutado**: RF18 dice "único paso de terminal" y la
    realidad ya tiene dos subcomandos (`setup --timezone` de F3 y el `--create-owner` de
    F4). Propuesta: PRD 1.15 reescribe esa frase como los dos pasos de bootstrap
    documentados, sin tocar el resto de RF18.
  - **Filas de backlog que atan tasks de F4**: `R1-enabled-shadow` → T7; `R4-002`
    (`CreateArea` no retry-safe) → T6; `mark-alert-not-area-scoped` → T8 (el panel es el
    primer consumidor interno que no es Hermes); `loss-log-uses-stdlib-log` → T2 (no hay
    logger estructurado, `log.Printf` es la convención).
- **L7** — **Ruteo por unidad**: ningún trigger de delegación dispara por defecto; cada task se
  re-evalúa al despacharse (Writer rule sólo con 2+ unidades independientes lanzadas juntas, y
  verificación independiente sólo con un ítem de riesgo alto nombrado).
- **L8** — **La revisión PRD 1.15 entra en T3** (decisión del owner, verbatim: *"El punto 1. PRD
  1.15 metelo en T3"*). Deja de ser un pendiente suelto y pasa a ser parte de la unidad que
  implementa RF18. T3 entrega entonces las dos cosas juntas: `setup --create-owner` **y** la
  revisión 1.15 del canon, que (a) reescribe la frase «único paso de terminal» de RF18 para
  nombrar los dos subcomandos de bootstrap documentados —`setup --timezone` de F3 y
  `setup --create-owner` de F4— sin tocar el resto del RF, y (b) corrige el typo «resuelvable» de
  la casilla de aceptación. Consecuencia de contrato: en T3 el texto de **S6 se reescribe** citando
  la versión nueva del PRD (cambio de requisito: se reescribe sólo el `S#` afectado y se reabre
  sólo su task); este Log conserva la cita vieja en S6 como evidencia de qué cambió, y L1–L7 no se
  editan porque son evidencia append-only.
- **L9** — **D1/D2: dos direcciones visuales del panel** — `design/internal-panel/` con cuatro
  artboards (1440×900) y `design.json`. **A «Operativa densa»**: acceso partido con panel de marca
  (`01-a-login.html`) y board en tabla densa con filtros de alcance declarado, chips removibles,
  conteo y paginación (`02-a-board.html`). **B «Columnas de trabajo»**: acceso centrado en tarjeta
  (`03-b-login.html`) y board kanban con panel de detalle y acciones (`04-b-board.html`). El
  contenido es el mismo en ambas direcciones (Punto Norte, los mismos cinco tickets, los mismos
  estados de error y de sesión) para que la comparación sea honesta. **La elección queda pendiente
  del owner**; cuando llegue, el artboard elegido se entrega con `gentle_design implement`, fija los
  tokens en `design/system.md` y pasa a ser la referencia de T4–T8.
  - **Verificación observada**: los cuatro son HTML autocontenidos sin URLs externas, con `lang="es"`,
    landmarks, foco visible distinto de la selección, estados comunicados por palabra además de color
    y targets de ~44 px donde el espacio lo permite.
  - **Defecto real encontrado y corregido**: en las dos direcciones el borde decorativo `--line` daba
    1.3:1 contra la superficie y no puede ser el único límite de un control (WCAG 1.4.11, 3:1 no
    textual). Se agregó `--line-strong` para límites de `input`/`select`/`button`: A `#6f7b8a`
    (4.31:1 sobre blanco), B `#8a837a` (3.74:1). Lo encontró B y se corrigió también en A, que tenía
    el mismo error.
  - **Rider declarado**: el detalle lateral de B scrollea ~60–80 px por debajo del pliegue de 900 px
    (`overflow-y:auto`, intencional); si el owner prefiere que entre completo se recorta una entrada
    del historial. Los botones de acción y los «+N más» son estáticos: el mock muestra jerarquía y
    targets, no un flujo inventado sin backend.
- **L10** — **El owner eligió la dirección A para las dos pantallas** (respuesta a la consulta de D2:
  «A: partido con panel de marca» para el acceso y «A: tabla densa» para tickets). Artboards
  elegidos: `01-a-login.html` y `02-a-board.html`. Descartados: `03-b-login.html` y
  `04-b-board.html` — no se implementan, quedan como alternativas registradas. La elección se
  consultó por pantalla porque el primer intento de preguntarla como una sola decisión «A o B»
  confundió: son dos pantallas y cada una tiene su versión, así que la decisión se hace dos veces y
  la unidad visual se unifica al fijar los tokens (no es una decisión del owner).
- **L11** — **D1 cerrado**: `design/system.md` fija los tokens de la dirección A (color con
  contraste medido por token, escala tipográfica, ritmo de 8 px, radios y sombras, y la tabla de
  componentes con sus reglas), y `design/system.html` los renderiza como tablero de sistema. Regla
  que ata la implementación: **toda pantalla del panel usa estos tokens**; una clase que necesite un
  color, tamaño o radio fuera del sistema es una decisión de sistema y se agrega primero a
  `design/system.md`. Contrastes medidos de los pares que más se usan: tinta sobre superficie
  15.65:1, `--muted` sobre superficie 5.83:1, blanco sobre `--brand` 13.07:1, `--line-strong` sobre
  superficie 4.31:1.
- **L12** — **Dos handoffs del canvas, con dueño asignado**: el owner entregó a implementación
  `01-a-login.html` y `02-a-board.html`. El primero es la spec de **T2** (acceso con sesión, CSRF y
  backoff) y el segundo la de **T4** (board con filtros, chips, conteo y paginación). Los dos se
  registraron como `in_progress` sin `previewUrl` porque **no hay app web corriendo**: `web/`,
  `internal/webassets` y el puerto `:3002` son exactamente T2, y sin T1 no hay sesión que autorice
  ninguna vista. Se implementan mapeando al sistema de `design/system.md`, nunca copiando el HTML
  del artboard.
- **L13** — **T1 entregado** (sesiones: persistencia, dominio, criptografía y gate). Contenido:
  migración **v9** con `sessions` (hash del token, ventana absoluta e inactividad, revocación) y
  `login_attempts` (contador por identificador); entidad `Session` con `Validate` y `ActiveAt` como
  **dueña única** de la regla de inactividad, más `SessionAbsoluteTTL` 12 h y `SessionInactivityTTL`
  30 min; puertos `SessionStore` y `LoginAttemptStore`; adaptadores con statements preparados —
  la lectura del request autenticado es **un solo statement** que excluye revocadas y vencidas y
  hace JOIN con `accounts` exigiendo `is_active = 1`, así el criterio de RF13 («desactivar al
  usuario revoca sus sesiones en el próximo request») es estructural y no una regla que T2 deba
  recordar; argon2id en formato PHC (`m=65536`, `t=3`, `p=2`, salt de 16 bytes por hash, clave de
  32) con comparación en tiempo constante y `VerifyPassword` que distingue contraseña incorrecta de
  hash ilegible; y gate de backoff persistido en SQLite: **5.º fallo → 30 s, duplicando hasta el
  tope de 15 min**, sin lock-out permanente, reset con login exitoso y guarda explícita de overflow.
  - **Dependencia (decisión del padre, autorizada)**: `golang.org/x/crypto v0.59.0` como directa
    para argon2id, porque el algoritmo lo fija RF13 y el estándar de seguridad del repo —
    reemplazarlo por PBKDF2 para evitar una dependencia habría sido una desviación de contrato.
    Arrastra `golang.org/x/sys` a v0.50.0 (indirecta, exigida por x/crypto; verificado con
    `go mod graph` y `go mod why`). `govulncheck ./...` → sin vulnerabilidades.
  - **Pipeline observado por el padre, no sólo reportado**: `gofmt -l .` vacío, `go vet ./...` 0,
    `go build ./...` 0, `go test -race -count=1 ./internal/...` verde en los 7 paquetes con tests
    (auth 6.2 s y repository 44.6 s: el costo de argon2 y de SQLite real), `golangci-lint run ./...`
    → «0 issues», `govulncheck ./...` → limpio.
  - **TDD**: el worker declaró honestamente que en esta unidad el RED clásico no existía para
    `password.go` (código y test en el mismo turno) y aportó en su lugar evidencia de mutación
    (parámetros de argon2 alterados → falla; `SessionInactivityTTL` alterado → falla en la frontera
    al milisegundo), cada mutación revertida con la suite verde después.
  - **Tamaño**: ~2.1k líneas para una sola entrega, contra la guía de ~≤400 por unidad. Se mantiene
    como una sola unidad **deliberadamente**: esquema, dominio, adaptador, criptografía y gate son
    la misma conducta (primitivas de login) y ninguna mitad se puede probar sin la otra; el límite
    que manda acá es el presupuesto de contexto del reviewer nativo, no una división artificial.
  - **Lo que T2 no puede olvidar** (lo reporta el worker y lo asumo acá): token CSPRNG de 32 bytes
    guardando sólo su sha256; instantes siempre en `domain.InstantLayout` —el adaptador **rechaza**
    otra forma en vez de almacenarla—; largo de email ≤320 antes del gate; `Retry-After` redondeado
    hacia arriba; un `password_hash` NULL o ilegible es **hash ilegible**, no «contraseña vacía
    correcta», y no cuenta como intento fallido; y `Check` del gate corre **antes** de verificar la
    contraseña, para que un identificador throttled no gaste 64 MiB de argon2.
- **L14** — **Verificador independiente de T1 (Risk: item 2, seguridad): PASS con un PARTIAL, y el
  PARTIAL se arregló.** Lo que probó con evidencia propia, no leyendo los tests: el DDL de
  `sessions` no tiene ninguna columna donde quepa un token en claro (sólo `token_hash`, con
  `CHECK (length BETWEEN 32 AND 128)`); su propio probe contra SQLite con las cuatro formas de
  sesión (activa / revocada / vencida / cuenta desactivada) devolvió **sólo la activa**, y la
  frontera `expires_at == now` queda excluida (fail-closed); un atacante con escritura en
  `accounts.password_hash` **no puede** elegir parámetros baratos de argon2 porque `m/t/p` se
  comparan por igualdad contra las constantes del build y después se ignoran, y 23 hashes
  manipulados se rechazan sin panic ni reserva desmedida; la secuencia del backoff la recalculó
  llamando la función (`5→30s, 6→60s, 7→120s, 8→240s, 9→480s, 10..MaxInt→900s`) y la persistencia
  sobrevive cerrar y reabrir la base. Corrió además el pipeline completo por su cuenta, verde.
  - **El PARTIAL**: `CreateSession` era el único camino de escritura que no gateaba sus instantes
    (`created_at`, `expires_at`, `last_seen_at`) con `requireCanonicalInstant`; se apoyaba en el
    `Validate` del llamador mientras el resto del archivo lo aplica estructuralmente. No era un
    agujero explotable (la entidad y los CHECK existen), pero rompía el patrón que el propio
    archivo declara. **Arreglado con test primero**: `TestCreateSessionRefusesANonCanonicalInstant`
    recorrió los tres instantes × cuatro formas no canónicas, mostró **RED** con
    «CreateSession() aceptó expires_at no canónico "2026-01-01T12:00:00Z"», y después del fix quedó
    **GREEN** verificando además que no se escribe fila alguna al rechazar.
  - **Obligaciones que T2 hereda** (las reporta el verificador y las asumo acá, además de las de
    L13): `password_hash` NULL o ilegible es **credencial fallida**, no contraseña vacía; un
    `ErrPasswordHashUnreadable` es falla de operador —se registra, se rechaza el login y **no**
    consume un intento del gate—; el digest del token debe tener ≥32 caracteres (el CHECK asume
    sha256 en hex); y `Check` del gate corre antes de verificar la contraseña.
  - **Divergencia de normalización a vigilar en T2**: el gate pliega el identificador con
    `strings.ToLower` de Go (Unicode) mientras SQLite `lower(email)` pliega sólo ASCII; para
    local-parts no ASCII la clave del gate y la búsqueda en la base pueden discrepar. Todo camino
    observado falla cerrado, pero T2 debe **clavear el gate sobre la cuenta resuelta**, no sobre una
    segunda grafía.
  - **Dos invariantes viven sólo en SQL/config**: la revocación al borrar la cuenta es el
    `ON DELETE CASCADE` (con `foreign_keys=ON` en `db.Open`), y los TTL de sesión son política, no
    esquema: mover las constantes cambia el veredicto de sesiones existentes sin migración.
    `login_attempts` no decae nunca por tiempo (RF13 prohíbe el lock-out permanente y el tope acota
    la espera): las filas crecen una por grafía distinta, acotadas por el CHECK de 320 caracteres,
    no en cantidad.
- **L15** — **R4-001 aceptado, dos diseños descartados y el desenlace con números.** El review del
  candidato final de T1 (`review-3c0c0697cc1f52d2`, tier high) trajo un **CRITICAL** que el refuter
  corroboró: el gate podía mantener una cuenta conocida en **lock-out permanente**, lo que RF13
  prohíbe, porque `Check` niega todo intento durante la espera —incluida la contraseña correcta— y
  cada fallo re-ancla `last_failed_at`.
  - **Primer intento (rechazado por el validador dirigido)**: acotar el episodio y reiniciar el
    contador a los 30 min. El validador mostró que (a) no cerraba nada —reiniciaba a 1 fallo, o sea
    otra vez 30 s de denegación— y (b) **triplicaba** la tasa de adivinación (12/h vs 4/h). El
    lineage quedó `rejected_targeted_validator_terminal` y se **liberó** con autorización explícita
    del owner (`gentle-ai review repair`, clase `rejected_targeted_validator_terminal`), sin aprobar
    nada.
  - **Segundo intento (medido y descartado con el owner)**: fall-open a los 15 min con piso de 2 s.
    Medido: **1800 intentos/hora para siempre** contra 4/hora de la escalera — 450×, la misma clase
    de regresión que el validador ya había rechazado. Se presentó al owner con esos números.
  - **Decisión del owner: opción A — proteger la contraseña.** La escalera queda intacta (5.º fallo
    → 30 s duplicando hasta 15 min, anclada al último fallo, `failures` que **nunca** se reinicia
    salvo login exitoso → **~4 intentos/hora** del atacante), **no hay fail-open**, y `denied_since`
    pasa a ser **observabilidad**: el veredicto sigue denegando y expone `SustainedThrottle` cuando
    la denegación lleva 15 min sostenidos, para que T2 emita la alerta de negocio.
  - **El desbloqueo del operador es parte del mecanismo, no un extra**: baja como **T1b** (tool MCP
    `clear_login_attempts`, Owner-only, porque el chat funciona cuando el panel está trabado). Hasta
    que T1b exista, RF13 se apoya sólo en que toda espera vence sola; por eso T1b es requisito para
    cerrar F4 y no un advisory.
- **L16** — **El review del candidato final volvió a marcar R4-001 y la causa fue mía: dejé el
  mecanismo sin salida.** El reviewer de reliability y el refuter coincidieron en el punto
  exacto: *"the only exits are a successful login or ClearLoginAttempts, and no caller of
  ClearLoginAttempts exists in this candidate"*. Un requisito («no lock-out permanente») que se
  apoya en una tarea que todavía no existe no está cumplido.
  - **Corrección (dentro del presupuesto de 180 líneas)**: la salida del operador entra **en T1**,
    no en una tarea futura. `crm-ai-business setup --clear-login-attempts=<identificador>` borra el
    estado del gate de un identificador usando **la misma normalización que el gate** (una sola
    grafía de clave) e informa en español cuántos intentos había. Es la salida que el gate ya
    documentaba (`ClearLoginAttempts`) y ahora tiene llamador real; no depende del panel —que es
    justamente lo que puede estar trabado— ni del chat.
  - **Consecuencia para T1b**: deja de ser requisito de cierre de F4. Queda como **mejora de
    canal** (el mismo borrado desde el chat, Owner-only), opcional, para cuando T2 tenga el
    handler de login y la alerta de `SustainedThrottle` conectada.
  - **Lo que sigue igual**: la escalera es la única regla de permiso (~4 intentos/hora), no hay
    fail-open, y un lock-out sostenido se resuelve con un login exitoso o con la acción del
    operador — nunca con el paso del tiempo.
  - **Cómo se ve en la práctica**: si alguien deja la cuenta en denegación sostenida, el dueño **no
    puede entrar** y el operador lo desbloquea con `crm-ai-business setup
    --clear-login-attempts=<identificador>`, que borra esa fila con la misma clave normalizada que
    usa el gate e imprime cuántos intentos olvidó. Evidencia separada por quién la observó: el
    **writer** corrió sobre una base sembrada y borró 6 intentos de `duenia@example.com` aceptando
    `  Duenia@Example.COM  ` sin tocar otra cuenta; mi propia corrida del padre, con base aislada y
    binario recién compilado, verificó la normalización (`  Owner@Example.COM  ` →
    `owner@example.com`), el mensaje «no tenía intentos de login registrados», el **exit 1** para un
    identificador vacío y el **rechazo del uso combinado** con `--business-name` antes de abrir la
    base.
