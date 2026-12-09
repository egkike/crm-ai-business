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

**S6 — RF18: bootstrap por CLI mínimo** *(revisado en T3: cita el PRD v1.15, ver L29)*

> **RF18: Bootstrap por CLI mínimo**
> - **Descripción**: `crm-ai-business setup --create-owner` crea la cuenta Owner; junto con
>   `setup --timezone` (RF10) son los dos pasos de bootstrap por terminal del producto, y el
>   resto del setup se hace en el panel. Hasta F4 (panel), las fases de desarrollo usan
>   fixtures documentadas.
> - **Prioridad**: Must (F4)
> - **Criterios de Aceptación**:
>   - [ ] Dada una DB vacía, cuando corre `setup --create-owner`, entonces la cuenta se
>     resuelve como `owner` por teléfono y no se puede crear un segundo owner (invariante
>     single-owner heredada).

*(Citado verbatim del PRD **v1.15**. La cita anterior de este mismo `S6` decía «único paso de
terminal del producto» y «resuelvable»: L8 ordenó la revisión 1.15 dentro de T3, y la cita vieja
queda registrada en L29 como evidencia de qué cambió.)*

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
| T1 (T1a) | S1 | esquema y dominio de sesiones: migración v9 `sessions` (hash del token, cuenta, expiración, inactividad), port + adaptador, argon2id (hash/verify) y el primitivo del gate con sus números documentados | inline | `49cf41f` (#161) |
| T1b | S1 | gate de login completo (escalera como única regla, sin fail-open), `SustainedThrottle` como observabilidad y la **salida real del operador**: `usecase.LockoutAdmin` + `setup --clear-login-attempts` con la misma normalización que el gate (L16). El tool MCP `clear_login_attempts` **sale de F4**: queda como mejora de canal opcional, porque la salida del operador ya existe sin panel ni chat | inline | `2b1c84e` (#163) |
| T2 | S1, S7 | `internal/web` + embed: proyecto `web/` (Astro + Tailwind + TS strict), `internal/webassets` con `go:embed`, servidor en `127.0.0.1:3002` desde el composition root, middleware de sesión/CSRF/headers, login GET/POST, logout, cookie Host-aware, y el step de CI web → embed → Go (R5, `PRD:900`). **Contrato fijado en `## Contrato — C1–C12`** (render, estados con sus mensajes exactos, orden del handler, cookie, CSRF, sliceo) | inline | `S-C1` `780d5b4` (#175), `S-C2` `495f641` (#177), `S-D` ver L26 — **cerrada** |
| T3 | S6 | `crm-ai-business setup --create-owner`: cuenta Owner resoluble por teléfono, invariante single-owner, coherencia del subcomando `setup` existente (`setup --timezone`, `cmd/server/setup.go:16-45`) y la **revisión PRD 1.15** (reescribe la frase de «único paso de terminal» de RF18 y corrige el typo «resuelvable», L8) | inline | **cerrada** — S1 `2face09`, S2 `1eb569a`, S3 `6ccd606`, S4 `817a909`, cierre L29 (#183) |
| T4 | S2 | board de tickets filtrable por área/estado/asignado según visibilidad, con las acciones transicionar, comentar, tomar y asignar bajo la matriz de roles de L4 | inline | **cerrada** — S1 `c4c420e`, S2 `1350f25`, S3 `c3c04ce`, S4 `a09aee8`, S5 `9badeca`, S6a `4b89d98`, S6b `397ea37`, cierre L31 (#184), squash `8d739cc` (#185) |
| T5 | S3 | editor de workflows: tipos/estados/transiciones/reglas con la validación íntegra de RF6 antes de guardar, reusando `usecase.WorkflowAdmin` | inline | **cerrada** — squash `84a1da7` (#189); slices y receipts en L35 |
| T6 | S4 | settings del negocio: perfil y canales, catálogo, staff (roles, `is_bookable`, horarios), áreas y umbral de fidelización; incluye la retry-safety de `CreateArea` (backlog `R4-002`, `odd/tasks/backlog.md:47`) | inline | **cerrada** — squash `9ee49d5` (#191); nueve receipts y hallazgos en L36–L45 |
| T7 | S8 | `merge_clients` desde el panel (Owner/Admin) con re-point transaccional de FKs, más el aviso de transferencia de identificadores que pide el advisory aceptado `R1-enabled-shadow` (`odd/tasks/backlog.md:39`) | inline | **cerrada** — squash `7602101` (#195) |
| T8 | S5 | reportes base de F4: dashboard operativo (abiertos y vencidos por tipo y área) y tendencia semanal (creados y cerrados por semana ISO en el huso del negocio), con la sonda del techo; el export CSV/JSON y las métricas de fidelización quedan en F5 (L55, issue #198) | inline | **cerrada** — squash `3a59859` (#199); detalles en L55–L61 |
| T9 | S7 | docs (`docs/demo.md` §F4, `docs/pairing.md` con el `setup --create-owner` real) + DoD de F4 verificado end-to-end + cierre de la fase | inline | **cerrada** — squash `3097f84` (#203); detalles en L62 |

## Contrato — pantalla de acceso y handler (T2)

Fijado **antes** de escribir Astro o Go: la lección de T1 fue que un contrato sin números se
rechaza dos veces (L15–L16). Lo que no esté acá no entra en la unidad sin una línea nueva de Log.

### C1 — Quién renderiza cada documento (decisión)

**El documento HTML lo renderiza Go** (`html/template` desde `internal/web`). **Astro compila la
capa de diseño**: `web/` produce `web/dist` con el CSS de Tailwind sobre los tokens de
`design/system.md` y las islas TypeScript que cada pantalla necesite; ese `dist` se embebe con
`go:embed` en `internal/webassets` y se sirve junto al HTML en `127.0.0.1:3002`.

Por qué, con el costo medido y no como preferencia:

1. Un build **estático** no puede emitir el campo oculto de CSRF ni el mensaje de error en
español: el token lo emite el servidor por request, y completarlo desde JS rompería «cero JS
donde no hace falta» (`AGENTS.md`), dejaría el campo de seguridad a merced del cliente y pondría
el error de formulario —lo único que le dice a la persona qué hacer— dentro de una isla.
2. La sesión y la inactividad se deciden **por request** (`Session.ActiveAt` es del dominio): una
página estática no puede elegir entre servir el formulario o redirigir.
3. Sin runtime Node en producción no hay SSR de Astro: las únicas salidas son render en Go o
cirugía de strings sobre HTML ya construido, y la segunda es el código «clever» que el repo
prohíbe.

**Alternativa rechazada y registrada**: Astro como dueño del markup, con islas que rellenan CSRF
y errores desde JSON. Vuelve sobre la mesa sólo si el owner prefiere el markup en Astro y acepta
el costo en JS y en CSP.

Consecuencia: `web/` **no define rutas servibles**; define estilos, tokens e islas. Cada pantalla
nueva (T4–T8) suma plantillas en `internal/web/templates/` y, si necesita interacción, una isla en
`web/src/islands/`.

### C2 — Rutas, métodos y códigos (alcance de T2)

| Ruta | Método | Sin sesión | Con sesión |
|---|---|---|---|
| `/login` | GET | 200 formulario (emite cookie CSRF si falta) | 303 `/` |
| `/login` | POST | 200 re-render con alerta (credenciales) · 429 + `Retry-After` (throttled) · 403 (CSRF inválido) · 303 `/` + cookie (éxito) | 303 `/` |
| `/logout` | POST | 303 `/login` (idempotente) | revoca la sesión → 303 `/login` |
| `/` | GET | 303 `/login` | 200 página mínima de sesión activa; el board es T4 y esta ruta es lo que prueba que la sesión se sostiene |
| `/assets/*` | GET | 200 desde `internal/webassets` (los tokens y la isla del login no llevan sesión) | igual |
| cualquier otra | GET | 404 en español | 404 |

`/logout` es **POST siempre**: un cambio de estado que un enlace o un prefetch pueden disparar es
un defecto. `GET /logout` responde 405.

### C3 — Estados y mensajes (texto exacto, español, voseo)

| Estado | Disparador | HTTP | Mensaje visible | ¿Consume intento? |
|---|---|---|---|---|
| formulario limpio | `GET /login` | 200 | — | no |
| email vacío | campo vacío | 200 | `el email no puede estar vacío.` | no |
| email demasiado largo | > 320 caracteres, antes del gate (L13) | 200 | `el email es demasiado largo.` | no |
| contraseña vacía | campo vacío | 200 | `la contraseña no puede estar vacía.` | no |
| contraseña demasiado larga | `ErrPasswordTooLong` | 200 | `la contraseña es demasiado larga.` | no |
| credenciales incorrectas | cuenta inexistente, contraseña incorrecta o cuenta desactivada | 200 | `el email o la contraseña no son correctos.` | sí |
| throttled | `LoginGate.Allowed == false` | 429 + `Retry-After` redondeado hacia arriba (L13) | `demasiados intentos seguidos. volvé a intentar en N segundos.` | no (no se verifica nada) |
| hash ilegible | `password_hash` NULL o `ErrPasswordHashUnreadable` | 200 | `no pudimos validar la contraseña guardada. avisá al dueño del negocio.` | **no** (falla de operador, L14) + línea de log |
| CSRF inválido | campo ≠ cookie | 403 | `la página venció. recargá e intentá de nuevo.` | no |
| sesión vencida o revocada | la lectura activa no devuelve fila | 303 `/login` | en el formulario: `tu sesión venció. volvé a iniciar sesión.` | no |
| éxito | credenciales correctas y cuenta activa | 303 `/` | — | resetea la escalera |

Lo que el contrato fija y no se negocia por comodidad:

- **Un solo mensaje para credenciales**: cuenta inexistente, contraseña incorrecta y cuenta
desactivada son indistinguibles en pantalla — no hay enumeración de cuentas desde el panel. El
gate sí distingue: consume un intento en los tres casos.
- **Hash ilegible no es credencial incorrecta** (L13/L14): se registra, se rechaza el login y **no**
consume un intento, así el operador que rompió el hash no se bloquea a sí mismo reintentando. El
mensaje es distinto porque quien puede arreglarlo es el dueño, y decir «credenciales incorrectas»
sobre una cuenta que existe manda al operador a buscar el problema donde no está. Costo aceptado y
declarado: revela que esa cuenta existe, en un panel detrás de loopback y de un único negocio.
- **Plural del throttled**: `en 1 segundo` / `en N segundos`, nunca `en 1 segundos`.
- **`Failures`** se muestra sólo como ayuda del campo (`intento 3 de 5`). `SustainedThrottle`
**nunca** llega a la pantalla: es señal de log y alerta (C9).
- **La forma la normaliza el transporte, una sola vez**: el handler recorta espacios del email
antes de llamar a `Authenticate`, que resuelve exactamente lo que recibe (C4 paso 3). Sin ese
recorte, ` owner@example.com ` no resuelve, cuesta un intento y responde «credenciales
incorrectas» por un espacio de más. El caso de uso no trimea: una sola grafía de normalización,
en el borde.
- **El aviso de sesión vencida todavía no viaja**: C3 fija el texto (`tu sesión venció. volvé a
iniciar sesión.`), pero ningún mecanismo lo transporta a través del 303 y hoy el formulario
aterriza limpio. Es una decisión de transporte pendiente —¿query flag o cookie de un solo
uso?— con fila propia en el backlog y dueño **T4**, porque toca a todas las pantallas.
- **El intento que llega al umbral todavía responde `rejected`; el que viene responde
`throttled`**. Es el criterio de RF13 al pie de la letra (`PRD:571-572`: dados 5 fallos, el 6.º
intento recibe backoff), y evita que la persona vea «esperá 30 s» sobre un intento que el gate
todavía no negó.

### C4 — Orden del handler de `POST /login` (una sola secuencia)

1. Verificar CSRF (cookie vs campo oculto) → 403 si difiere, sin ningún efecto posterior.
2. Validar forma: email no vacío y ≤ 320; contraseña no vacía y no demasiado larga.
3. **Resolver la cuenta** por email (`lower(email) = lower(?)`, plegado ASCII de SQLite).
4. **Clave del gate = `accounts.email` resuelto**; sin cuenta, `auth.NormalizeLoginIdentifier(submitted)`.
Una sola grafía por cuenta: la del registro. Cierra `R1-001`, `R1-throttle-identifier-normalization`
y `R3-2` de un golpe.
5. `LoginThrottle.Check(clave, now)` **antes** de tocar argon2: un identificador throttled no gasta
64 MiB (L13).
6. `!Allowed` → 429 + `Retry-After` + alerta; **no** se verifica la contraseña y **no** se registra
un intento nuevo (el fallo ya está contado y re-anclarlo es lo que producía el lock-out de L15).
7. Cuenta con `password_hash` NULL o ilegible → log + mensaje de hash ilegible, sin `RecordFailure`.
8. Cuenta inexistente → `RecordFailure` + mensaje genérico, sin ejecutar verificación (no hay hash
contra el cual comparar).
9. Cuenta inactiva → `RecordFailure` + mensaje genérico, sin argon2.
10. `VerifyPassword(hash, contraseña)`; `ErrPasswordMismatch` → `RecordFailure` + mensaje genérico.
11. Éxito → `RecordSuccess`, mintear la sesión, `Set-Cookie`, rotar el CSRF, 303 `/`.

La secuencia vive en un caso de uso (`usecase.Login`); el handler sólo traduce forma → caso de uso
→ estado HTTP. RBAC no aplica en T2 (todavía no hay rol autenticado); la matriz de L4 entra en T4.

### C5 — Sesión, token y cookie

- Token: **32 bytes de `crypto/rand`**, base64url sin padding (43 caracteres) para la cookie; en la
DB sólo su **sha256 hex** (64 caracteres, dentro del `CHECK (length BETWEEN 32 AND 128)` de la
migración v9). El token en claro vive entre el minteo y el `Set-Cookie` y no se guarda en ningún
otro lado (L13, `R1-token-hash-unsalted`).
- Cookie `crm_panel_session`: `HttpOnly`, `SameSite=Strict`, `Path=/`, `Max-Age =
SessionAbsoluteTTL` (12 h), `Secure` salvo `Host` `127.0.0.1`/`localhost` (L3).
- Por request de documento: leer cookie → `FindSessionByTokenHash(sha256hex, now)` (un solo
statement que ya exige cuenta activa) → si está activa, `TouchSession` **con predicado de
monotonía** (`AND last_seen_at < ?`, paga `R3-3`) y sólo en documentos, nunca en `/assets/*`.
- Logout: `RevokeSession(id, now)`; la cookie se vence en la misma respuesta.
- Instantes: siempre `domain.InstantLayout`; el adaptador rechaza otra forma en vez de almacenarla
(L13).

### C6 — CSRF double-submit

- Cookie `crm_panel_csrf`: 32 bytes base64url, `HttpOnly` (el campo lo escribe Go, así que no hace
falta que JS lo lea), `SameSite=Strict`, `Path=/`, `Secure` salvo loopback, `Max-Age` 12 h. Se emite
en el `GET /login` que no la trae.
- Todo `POST` de cambio de estado compara el campo oculto `csrf` con la cookie en tiempo constante;
si difiere: 403 y **ningún** efecto (ni gate, ni sesión, ni lectura de almacén).
- Se **rota en el login exitoso**: sin rotación, un token viejo filtrado vale para la sesión nueva.
- Alcance honesto: un XSS derrota el double-submit; por eso el CSP de C7 es la primera línea, no un
adorno.

### C7 — Middleware y cabeceras

- `internal/web/middleware.go`: `withSession` (documento sin sesión → 303 `/login`; endpoints de API
futuros → 401), `withCSRF`, `withSecurityHeaders`.
- Cabeceras en toda respuesta del panel: `X-Content-Type-Options: nosniff`, `X-Frame-Options: DENY`,
`Referrer-Policy: no-referrer`, `Cache-Control: no-store` en documentos, y
`Content-Security-Policy: default-src 'self'; img-src 'self' data:; style-src 'self';
script-src 'self'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'`.
- Los assets llevan cache larga e inmutable (nombre con hash de Astro): son estáticos y no
transportan estado.

### C8 — Piezas que hoy no existen (T2 las crea)

Verificado sobre el árbol, no supuesto: no hay `internal/web`, `internal/webassets`, `web/` ni un
solo `go:embed`; tampoco caso de uso de login, ni lectura de `accounts` con `password_hash`
(`CallerLookup` es el camino de canal y nunca lo selecciona); y `SessionsRepo` /
`LoginAttemptsRepo` existen y están testeados pero **inalcanzables** desde el composition root.

1. `internal/domain/ports_credentials.go`: puerto `CredentialStore` con
`FindCredentialsByEmail(ctx, email) (AccountCredentials, bool, error)` y su entidad (`AccountID`,
`Email`, `DisplayName`, `Role`, `IsActive`, `PasswordHash`). Es una lectura de credenciales, no un
segundo camino de identidad: `X-Caller-Id` sigue resolviendo por canal con `CallerLookup`.
2. `internal/repository/credentials.go`: un statement preparado con `LIMIT 2` para poder
**rechazar la ambigüedad** en vez de elegir una fila.
3. `internal/application/usecase/login.go`: `usecase.Login` con `Authenticate(ctx, email, password)
(LoginResult, error)`; `LoginResult` lleva el estado (`authenticated` / `rejected` / `throttled` /
`hash_unreadable`), el token minteado, `RetryAfter` y `Failures`. Los errores quedan para fallas de
infraestructura; los estados son negocio y no se comunican como error.
4. `internal/web`: handlers, plantillas `html/template` embebidas desde `internal/web/templates/`,
middleware de C7 y helpers de cookie. Tests con `httptest` siguiendo
`internal/mcp/helpers_test.go:289` y las tablas de `internal/mcp/register_client_test.go:124`.
5. `web/`: Astro + Tailwind + TS strict, con `design/system.md` como única fuente de tokens, un
`panel.css` que los declare, y `web/src/islands/` vacío hasta que una pantalla lo pida.
6. `internal/webassets`: `//go:embed all:webdist` con un `webdist/.gitkeep` **versionado** (el
contenido generado sigue ignorado) para que el paquete compile antes del primer build de web.
7. Composition root: `PANEL_PORT` con default **3002** (espejo de `MCP_PORT`), segundo servidor
siempre en `127.0.0.1`, compartiendo `errCh` y el apagado ordenado de `cmd/server/main.go:81`; más el
wiring real de `SessionsRepo`, `LoginAttemptsRepo`, `auth.NewLoginThrottle`,
`usecase.NewLockoutAdmin` y `usecase.NewLogin`.

### C9 — Observabilidad del throttle sostenido

`SustainedThrottle` **no** cambia ningún permiso (L15): se registra con `log.Printf` —prefijo
distinguible, identificador enmascarado con la convención de PII y minutos de denegación— porque no
hay logger estructurado (L6). Eso es la parte de código de `R4-001` y `R4-003`; la alerta de negocio
y la receta del operador quedan documentadas en T9, y hasta entonces la salida es
`setup --clear-login-attempts` (L16).

### C10 — Corte en slices (presupuesto del reviewer, no comodidad)

| Slice | Contenido | Líneas estimadas |
|---|---|---|
| **S-A** | Puerto `CredentialStore` + adaptador + tests; `R3-1` (`CreateSession` rechaza `RevokedAt` no vacío) y `R3-3` (monotonía de `TouchSession`) con sus tests | ~180 |
| **S-B** | `usecase.Login` con el orden de C4, token CSPRNG + sha256, y tests de la secuencia: throttled no toca argon2, hash ilegible no consume intento, cuenta desactivada no autentica, clave sobre la cuenta resuelta | ~250 |
| **S-C** | `web/` (Astro + Tailwind + TS strict), `internal/web` (handlers, plantillas, middleware, cabeceras), `internal/webassets`, segundo servidor y wiring; tests `httptest` de C2 y C3 | ~400 |
| **S-D** | Step de CI `pnpm --dir web build` → embed → `go build` (R5, `PRD:900`), `.gitignore` de `web/dist`, documentación de la convención | ~120 |

Cada slice es una unidad de review con su receipt. S-C es el techo: si crece, se parte por
preocupación (middleware+cabeceras / login+logout) **antes** de mandarlo, no después.

### C11 — Obligaciones heredadas de T1 (checklist de esta unidad)

- [ ] Token CSPRNG de 32 bytes; sólo sha256 en la base (C5).
- [ ] Instantes siempre en `domain.InstantLayout`, en todo camino nuevo (C5).
- [ ] Email ≤ 320 **antes** del gate (C3/C4).
- [ ] `Retry-After` redondeado hacia arriba (C3).
- [ ] `password_hash` NULL o ilegible = falla de operador, no credencial incorrecta, y no consume
intento (C3/C4).
- [ ] `Check` del gate **antes** de `VerifyPassword` (C4).
- [ ] Gate claveado sobre la cuenta resuelta (C4).
- [ ] `R3-4`: documentar una vez la convención de instantes en la firma del puerto.

### C12 — Lo que T2 **no** hace

- No `setup --create-owner` (T3): el login se ejercita con fixtures sembradas (S6).
- No el tool MCP `clear_login_attempts` (opcional, L16).
- No board ni settings (T4–T8); no TOTP (Could); no export ni gráficos (T8).

## Contrato — board de tickets (T4)

Fijado antes de escribir plantillas o Go, por la lección de T1/L15: un contrato sin números se rechaza
dos veces. Lo que no esté acá no entra en la unidad sin una línea nueva de Log.

### B1 — Rutas, métodos y códigos

| Ruta | Método | Sin sesión | Con sesión |
|---|---|---|---|
| `/` | GET | 303 `/login` | 200 board (filtros por query) |
| `/tickets/{id}/transicion` | POST | 303 `/login` | 303 `/` con flash · 200 confirmación (B6) · 403 CSRF |
| `/tickets/{id}/comentario` | POST | 303 `/login` | 303 `/` con flash · 403 CSRF |
| `/tickets/{id}/tomar` | POST | 303 `/login` | 303 `/` con flash · 403 CSRF |
| `/tickets/{id}/asignar` | POST | 303 `/login` | 303 `/` con flash · 403 CSRF |

- `/` **es el board**: reemplaza la página mínima que C2 declaró provisional. Con sesión, 200.
- Los cuatro POST redirigen a `/` **conservando los filtros** del formulario oculto, para que la
  persona vuelva a la misma vista y no al principio de la lista.
- **Todo rechazo semántico es 303 + flash**, nunca un 500 y nunca una página de error seca: el
  mensaje es el de `*domain.SemanticError` (el mismo que ya usan los tools). El flash **no lleva la
  frase**: lleva un token opaco y el servidor guarda el texto (B5), así el mensaje tiene un solo dueño
  —el caso de uso— y una cookie forjada no puede inyectar una oración en el panel.
- **404** es ruta inexistente o ticket inexistente *para quien pregunta* (B2). **405** es método no
  permitido. **500** es fallo del almacén, y nunca se disfraza de 303 (la regla de S-C2).
- Los POST exigen CSRF double-submit como el login: **403 sin efectos**, verificado antes de tocar
  cualquier caso de uso.

### B2 — Quién puede cada acción

Toda acción resuelve primero el ticket **con la misma regla de visibilidad del listado**
(`usecase.visibilityFor`, `internal/application/usecase/tickets.go:610`) y se ejecuta en el caso de uso,
no en el handler: un ticket invisible responde como inexistente y no revela que existe.

| Acción | Quién | Precondición |
|---|---|---|
| transicionar | quien ya autoriza `TransitionTicket` (operador + regla por transición) | ticket visible |
| comentar | quien ya autoriza `AddTicketNote` (lector) | ticket visible |
| tomar | staff, owner, admin | **sin asignar** y de un área del staff (RF9:486) |
| asignar | owner, admin | cuenta interna **activa**; nunca un cliente |

- `tomar` es autoadjudicación **sólo a sí mismo**: RF9 le da al staff «tomar un ticket no asignado de
  su área» y no le da asignar a un tercero; L4 le da «board de su visibilidad», no gestión de
  personas. Owner/Admin pueden tomar igual que el staff.
- `asignar` valida que la cuenta destino sea interna y esté activa, y rechaza con error semántico en
  español si no lo es.

### B3 — Filtros

Query de `/`, en inglés como las rutas existentes (`/login`, `/logout`), valores vacíos = sin filtro:

| Clave | Dominio | Semántica |
|---|---|---|
| `area` | id de área | tickets de esa área |
| `state` | nombre de estado | tickets en ese estado |
| `assignee` | id de cuenta, o `none` | asignados a esa cuenta, o sin asignar |
| `include_closed` | `1` | incluye cerrados (por omisión, sólo abiertos) |
| `page` | entero ≥ 1 | página, por omisión 1 |

- **Un valor que no existe no es un error**: devuelve board vacío con su encabezado. Un 500 por un
  query string editado a mano es un defecto.
- **El filtro compone con la visibilidad, nunca la reemplaza**: la sentencia conserva el predicado de
  RF8 y le agrega el filtro. Un staff que filtra por el id de otro staff ve vacío, no los tickets
  ajenos.
- `assignee` **no** se ofrece en la UI al staff con la lista de cuentas: el staff filtra `none`
  (su cola real) y su propio id. La lista de cuentas es un dato de gestión (L4).

### B4 — Paginación y conteo

- Tamaño de página fijo: **25**. `page` es 1-based; una página más allá del final renderiza board
  vacío con encabezado, nunca 404.
- Orden total ya existente: `ORDER BY t.updated_at DESC, t.id` (servido por `tickets_activity_idx`).
  No se cambia: es lo que hace que la paginación no pierda ni duplique filas.
- El conteo que muestra el encabezado es el total **del mismo predicado**, no el de la página.

### B5 — Flash de una sola vez

`flash-caducidad` y el resultado de las acciones comparten un único mecanismo:

- Cookie `crm_panel_flash`, `HttpOnly`, `SameSite=Strict`, `Path=/`, `Max-Age=60`, `Secure` salvo
  loopback (la misma regla de L3).
- **Un solo uso**: el GET que la consume la borra en la misma respuesta que la muestra. La segunda
  carga ya no la ve.
- El texto es **siempre del servidor**: mensaje de sesión vencida o el mensaje de un
  `*domain.SemanticError`. Nunca se ecoa input de la persona (un identificador, si hiciera falta,
  sale enmascarado por `auth.MaskIdentifier`).
- **Cómo viaja el texto sin viajar en la cookie** (decisión de S5/S6). S5 transporta un *kind*
  cerrado, y eso alcanza para el aviso de sesión vencida porque esa frase es del transporte. Cuando
  la frase la redacta un caso de uso —un rechazo o la confirmación de una acción— la cookie lleva un
  **token opaco** de un solo uso y el servidor guarda el par token→texto con el mismo vencimiento de
  60 s: el cliente nunca sostiene la frase, un token desconocido no renderiza nada, y no hay copia
  de los mensajes en el transporte que pueda derivar de la del caso de uso. Es la única forma que
  satisface a la vez las tres cosas que B1 y B5 piden (PRG, un solo dueño de la frase, forja nula).
  Alternativa rechazada y registrada: duplicar la copia por familia de rechazo en el panel (se
  desincroniza del caso de uso) o firmar la frase con HMAC (criptografía en el transporte para un
  detalle de interfaz, y un reinicio invalida lo pendiente de todos modos).
- Por qué cookie y no query flag: un `?expirada=1` queda en el historial, viaja en los referrers y es
  trivial de forjar; la cookie la emite el servidor y no la puede escribir el cliente.

### B6 — Confirmación de lo que avisa

- Una transición pide confirmación explícita cuando el **estado destino** tiene `OnEnterAlert` o el
  **origen** tiene `OnExitAlert` (`domain.StateConfig`, `internal/domain/workflow.go:59,62`). Son las
  que producen alertas que el equipo (y por lo tanto el cliente) va a ver; el backend nunca envía
  mensajes, y esta confirmación nombra esa consecuencia en vez de insinuarla.
- Mecanismo sin JS: el primer POST con `state` renderiza **200** una confirmación con la transición y
  su consecuencia y un campo oculto `confirm=1`; el segundo POST ejecuta. Es el doble gate que
  `design/system.md` ya declara para acciones con efecto, generalizado a las que avisan (R3-003).
- Una transición que no avisa **no** pide confirmación: pedirla siempre enseña a confirmar sin leer.
- La confirmación muestra el nombre de la transición y su destino; nunca ejecuta con el primer POST.

### B7 — Qué NO entra en T4

- No isla JS: el board es server-rendered; la confirmación de B6 usa el doble POST.
- No export, no tiempo real, no notificaciones push (T8 y después).
- No settings, workflows ni cuentas (T5, T6, L4).
- No reasignación masiva: las cuatro acciones son por ticket.

### B8 — Lo que los tests deben fijar

- El filtro no amplía la visibilidad, en la misma base con dos llamadores (staff A, staff B).
- `tomar` sobre un ticket ya asignado, o de un área ajena, no cambia `assigned_to`.
- `asignar` desde staff devuelve rol no permitido y no escribe.
- Un POST sin CSRF responde 403 y no deja rastro en la base.
- La transición que avisa no ejecuta con el primer POST y sí con el segundo.
- El flash se muestra una vez y desaparece en la carga siguiente.
- Paginación sin pérdidas ni duplicados con más filas que una página.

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
- **L17** — **T2 abierto con el contrato primero, y el bookkeeping de T1 cerrado.** El hand-off de
  cierre (obs `1886`) pedía fijar el contrato antes de tocar Astro; queda en `## Contrato — C1–C12`,
  escrito sobre evidencia leída y no supuesta: el árbol **no tiene** `internal/web`,
  `internal/webassets`, `web/` ni un solo `go:embed`; no existe caso de uso de login, ni lectura de
  `accounts` que traiga `password_hash` (`CallerLookup` lo omite por diseño), y `SessionsRepo` /
  `LoginAttemptsRepo` sólo aparecen en tests, fuera del composition root.
  - **Decisión C1 (quién renderiza)**: el documento HTML lo renderiza **Go**; Astro compila la capa
    de diseño. La razón es dura y medible, no de gusto: un build estático no puede emitir el campo
    oculto de CSRF ni el mensaje de error server-side, y la sesión se decide por request. La
    alternativa (Astro dueño del markup, islas rellenando CSRF y errores) queda registrada como
    rechazada y es reversible por el owner antes del primer slice de código.
  - **Bookkeeping pagado en esta unidad**: celdas `Commit` de **T1 = `49cf41f` (#161)** y **T1b =
    `2b1c84e` (#163)**; y la fila de T1b deja de declararse «requisito de RF13», porque L16 degradó
    el tool MCP `clear_login_attempts` a mejora de canal opcional: la salida del operador ya existe
    como `setup --clear-login-attempts`.
  - **Sliceo**: S-A puerto + adaptador + dos deudas del backlog (~180), S-B `usecase.Login` (~250),
    S-C `web/` + `internal/web` + embed + wiring (~400), S-D CI web → embed (~120).
  - **Dependencia declarada**: sin T3 no hay cuenta con contraseña real; T2 se ejercita con
    fixtures sembradas (S6) y el flujo end-to-end espera a T3.
- **L18** — **S-A entregado** (el puerto de credenciales que C4/C8 exigen, más dos deudas de sesión).
  Contenido: `domain.CredentialStore` + `AccountCredentials` con la regla de plegado escrita en el
  contrato (`lower(email)`, ASCII; lo que no matchea así falla cerrado) y `ErrAmbiguousCredentials`
  como centinela, para que el login trate la ambigüedad como credenciales fallidas sin comparar
  texto; adaptador con statement preparado y `LIMIT 2`; `CreateSession` rechaza una sesión ya
  revocada en vez de guardarla activa; `TouchSession` escribe con predicado de monotonía y el probe
  `activeSessionExists`, así un instante viejo es un no-op y no un deslogueo; la convención queda
  documentada en el puerto (`R3-4`).
  - **RED observado**: el worker lo registró (`CreateSession` aceptaba `revoked_at` no vacío;
    `TouchSession` retrocedía `last_seen_at`) y el padre lo re-verificó en la suite, no en el reporte.
  - **Lo que el worker no podía probar**: la rama de ambigüedad era inalcanzable con un fixture
    normal porque el esquema tiene doble protección (`email UNIQUE` en `schema.go:351` **e** índice
    único sobre `lower(email)` en `:369`). El padre agrega el test que la ejercita **dropeando el
    índice** en una base de scratch: antes estaba justificada leyendo, que no es prueba.
  - **Slice deliberado de 607 líneas** (guía ~400): puerto, adaptador y las dos deudas son la misma
    conducta y comparten `sessions.go`, así que partirlas obligaría a dos PRs del mismo archivo. Entra
    holgado en el presupuesto de contexto del reviewer (~3.2k líneas).
  - **No es de este slice**: la simetría de instantes de `ExpiredAt`/`InactiveAt` (`R3-4`) queda en
    S-B, donde se usan; acá se documentó la de `TouchSession`.
- **L19** — **Verificador independiente de S-A (`Risk: item 2`): PASS con dos PARTIALs, y los dos
  arreglados antes del review** (regla 8: el veredicto se espera y se dispone, no se corre el review
  en paralelo). Probó lo que importa con sondas propias, no leyendo los tests: el statement usa un
  placeholder y el plegado `lower(email)` coincide con el índice único del esquema (probó
  `Owner@Example.com`, `owner@example.com`, `OWNER@EXAMPLE.COM` y una variante no ASCII que **no**
  matchea); un `password_hash` NULL produce `auth.ErrPasswordHashUnreadable` en `VerifyPassword`, así
  que una contraseña vacía nunca vale; la ambigüedad devuelve `ErrAmbiguousCredentials` y ninguna
  cuenta, y confirmó que el test **ejercita la rama de verdad** (dropea el índice), no que disfraza
  una propiedad del esquema; y que ningún consumidor se rompe porque todavía **no hay ninguno**
  (`TouchSession`, `CreateSession` y el puerto nuevo no aparecen fuera del adaptador y sus tests).
  - **PARTIAL 1 (arreglado)**: un `revoked_at` con contenido pero sin forma canónica —`" "`
    incluido— pasaba porque la entidad lo trimea y lo lee como «no revocada». Ahora un valor **no
    vacío** que no es un instante canónico se rechaza: leer como vacío algo que el llamador escribió
    es adivinar sobre una revocación. Test: `TestCreateSessionRefusesARevokedAtThatIsNotAnInstant`
    (tres grafías, sin fila escrita).
  - **PARTIAL 2 (arreglado)**: `TouchSession` informaba viva una sesión **vencida pero no revocada**
    y le escribía actividad encima, porque el predicado y el probe miraban sólo `revoked_at`. Ahora
    ambos exigen `expires_at > seenAt`, que es la misma condición que la lectura autenticada aplica
    (frontera `expires_at == seenAt` excluida, fail-closed): el puerto vuelve a significar lo que
    dice. Test: `TestTouchSessionDoesNotReportAnExpiredSessionAsActive`.
  - **Lo que el verificador juzgó y no es defecto**: escribir uso sobre una fila vencida no
    autenticaba nada (la única sentencia que autentica filtra `expires_at > now`), y el
    whitespace de `revoked_at` no podía guardarse por SQL directo (el `CHECK` del esquema lo
    rechaza). Ambas quedaron igualmente cerradas por contrato, no por suerte.
- **L20** — **S-B entregado** (`usecase.Login`: el orden de C4, la sesión y el token). Nueve escenarios
  sobre SQLite real con reloj inyectado, y la prueba que más importa es la del **orden**: con el gate
  cerrado y un hash ilegible, el resultado es `throttled` y no `hash_unreadable` — si el gate corriera
  después de argon2, saldría el otro estado. El writer trianguló con tres mutaciones observadas y
  revertidas: mover el gate después de la verificación, guardar el token en claro en la fila, y
  quitar el reset del gate tras un login exitoso.
  - **Desviación deliberada del handoff del padre**: usa la interfaz `Clock` del paquete
    (`internal/application/usecase/clock.go`, «one clock for the use cases») en lugar de
    `func() time.Time`, para no introducir una segunda forma de reloj. Misma aridad y mismo
    fail-closed.
  - **Decisión: la forma la normaliza el transporte** (ver C3). El caso de uso resuelve exactamente
    lo que recibe; el handler de S-C recorta el email una sola vez.
  - **Decisión: el intento umbral responde `rejected`, el siguiente `throttled`** — RF13 al pie de
    la letra (`PRD:571-572`).
  - **Códigos de forma al registro**: los dos códigos nuevos viven en `usecase/errors.go`, junto a
    `CodeInvalidAlert` y por la misma razón (rechazan la LLAMADA, no un invariante de entidad); el
    padre los movió desde `login.go`, donde el writer los había declarado con una nota cruzada.
  - **Tamaño**: 837 líneas (326 de implementación + 511 de tests) contra las ~250 que estimaba C10.
    Son nueve escenarios a ~55 líneas con fixture; el corte honesto sería separar los dos tests de
    falla de puerto, que igual obligaría a dos PRs del mismo archivo. Se entrega como una unidad y
    se declara acá, no se recorta borrando aserciones.
- **L21** — **Verificador independiente de S-B (`Risk: item 2`): PASS**, sin findings que corregir. Probó
  con sondas propias inyectadas por `go test -overlay` (árbol intacto): el **orden del gate con números**
  —gate cerrado y contraseña *correcta* responde `throttled` en 46,6 µs contra 76,6 ms del camino con
  argon2, 1719× y cero sesiones escritas—; token de 43 caracteres que decodifica a 32 bytes, **sólo**
  sha256 en la fila y ninguna de las siete columnas con el token; una sola clave por cuenta con cuatro
  grafías, y la inexistente plegada; hash ilegible/NULL sin gastar intento frente a
  desconocida/incorrecta/inactiva gastando exactamente uno con el mismo estado; sesión con ventana
  exacta de 12 h y frontera `expires_at == now` rechazada; las cuatro sentencias de C3 con su código de
  campo y cero filas de gate; y `gopls` confirmando que el único consumidor de `Login`/`NewLogin`/
  `LoginResult` es la suite del propio paquete.
  - **Disposición de las dos observaciones**: (1) una grafía **NFD** de una dirección existente crea una
    fila propia en `login_attempts` — **aceptada** y anotada en el backlog, inerte porque la resolución
    falla antes de argon2 y acotada por el CHECK de 320; (2) el reset de la escalera ocurre antes de
    `CreateSession` — **correcto por diseño** (C4 paso 11: sólo se alcanza con contraseña ya
    verificada), sin cambio.
  - **Lo que el test commiteado no observa y la sonda sí**: con el fixture de hash NULL, la prueba de
    orden no ejercita argon2 para hashes legibles. El orden queda probado por la sonda de 1719×; se deja
    así porque el fixture NULL es el caso del operador y agregar un hash real duplicaría el escenario de
    éxito.
- **L22** — **S-C1 entregado** (el transporte del panel, la página de acceso y el servidor en `:3002`).
  Contenido: `web/` (Astro 5 + Tailwind 4 + TS strict) cuyo único artefacto que viaja es **un** bundle CSS
  con hash de contenido; `internal/webassets` con `go:embed all:webdist` y resolución del stylesheet por
  glob `_astro/*.css` (0 → documento sin `<link>`, estado de desarrollo; 1 → esa URL; 2 → error
  fail-closed); `internal/web` con `GET /login`, `GET /` con y sin sesión, `/assets/*` sin sesión, 404 y
  `405` en español, el middleware de sesión y las cabeceras C7; y `cmd/server` con `PANEL_PORT` (default
  3002), dos listeners sobre un `errCh` de buffer 2 y un solo deadline de apagado.
  - **`AssetSet` como valor, no global**: `internal/web` recibe el set por dependencia, así los tests
    inyectan el suyo y no dependen de si `web/dist` se construyó en esa máquina.
  - **La trampa del paso de copia**: `cp -r web/dist/. internal/webassets/webdist/` no limpia, y dos
    bundles dejan el panel sin arrancar (la regla de ambigüedad funcionando). Queda documentado en el
    paquete, y S-D tiene que limpiar antes de copiar.
  - **Lockfile commiteado** (`web/pnpm-lock.yaml`, generado): sin él el step de CI de S-D no puede ser
    reproducible (`--frozen-lockfile`). `pnpm 12` bloquea el postinstall de esbuild/sharp con
    `ERR_PNPM_IGNORED_BUILDS`, no fatal: el build funciona porque los binarios vienen de los paquetes
    opcionales. S-D puede necesitar `onlyBuiltDependencies` para un script de CI estricto.
  - **`/logout` responde 405 con `Allow: POST`** en este slice (C2 lo pide explícito); la revocación por
    POST es S-C2.
  - **Verificación del padre, sobre el árbol staged**: `gofmt` vacío, `vet` 0, `lint` «0 issues»,
    `build` ok, `test -race` verde en **11 paquetes**, self-test del guard **32/32** y scan limpio. El
    guard selecciona con `git ls-files` y **salta los archivos untracked** — el writer lo detectó y
    repitió el scan en una copia; el padre lo corrió staged, que es la forma correcta.
  - **Tamaño**: ~1.858 líneas authored (772 Go de producción, 612 Go de tests, 394 `web/`). Contra las
    ~400 de guía son tres capas —transporte, plantillas y capa de diseño— más la matriz de tests de
    cabeceras/cookies/rutas. No se recortaron aserciones ni tokens; entra holgado en el presupuesto de
    contexto del reviewer (~3.2k líneas).
  - **Sin RED, y se dice**: es comportamiento nuevo; el writer lo declara en lugar de inventar un fallo
    previo. La única corrección fue una aserción suya mal escrita, arreglada en el test, no en el código.
- **L23** — **El review nativo paró S-C1 por presupuesto y el lockfile sale de la unidad.** `START` devolvió
  `lens_context_budget_exceeded` **sin crear autoridad** (`mutation_outcome: not_started`, `retry_safe`):
  el candidato entero —6.392 líneas insertadas, de las cuales **4.481 son `web/pnpm-lock.yaml`**— excede el
  contexto del reviewer. La salida que el propio provider indica es partir en candidatos más chicos.
  - **Decisión (requiere L22)**: el lockfile **no entra** en S-C1. Queda ignorado en `.gitignore` y lo
    agrega **S-D**, que es la unidad que cablea el build de CI y la única donde `--frozen-lockfile`
    significa algo. L22 queda como evidencia de lo que se creía en ese momento; esto lo supersede.
  - **Lo que NO se hace**: no se recorta la matriz de tests ni el CSS para “entrar”: el exceso era un
    artefacto generado, no conducta a revisar. Un candidato de ~1.9k líneas entra holgado.
  - **Amendar fue seguro**: `mutation_outcome: not_started` prueba que no había autoridad quemada para
    este rango, así que la regla 11 (nunca amendar después del burn) no se toca.

- **L24** — **S-C2 entregado** (`POST /login`, `POST /logout`, la verificación CSRF y los dos defectos
  que el review de S-C1 marcó). El transporte traduce los cuatro estados de C3: `authenticated` → cookie
  de sesión + rotación del CSRF + 303; `rejected` → 200 con la sentencia genérica y `intento N de 5`;
  `throttled` → **429 con `Retry-After` = `math.Ceil`** (mismo entero para la cabecera y para la
  sentencia, así no pueden discrepar); `hash_unreadable` → 200 con su sentencia y una línea de log. Un
  `*domain.SemanticError` de forma va al campo que corresponde.
  - **Orden del POST**: CSRF **antes** de todo (un 403 no toca gate ni sesión), después el atajo de
    sesión activa, después el recorte del email una sola vez y la contraseña **sin** recortar.
  - **`HEAD` contesta como `GET` sin cuerpo** (se descarta el cuerpo, no se duplican handlers) y un
    **error de store da 500**, no un 303 que se veía como sesión vencida: `resolveSession` ahora
    distingue «no autenticado» de «no pude preguntar».
  - **`SustainedDenial` tiene consumidor** (`logSustainedDenial`): cierra la parte de código de `R4-001`
    y `R4-003`; la receta del operador queda para T9.
  - **`R1-002`, con corrección de la fila**: el backlog decía «1–2 caracteres sin `@`», y esos ya salían
    como `*`/`**`. La fuga real era el **local part de un carácter** (`a@example.com` → cero
    asteriscos, dirección completa en el log). El writer lo probó sobre el masker sin arreglar, arregló
    eso y dejó la corrección en el doc comment del test; la fila del backlog se cerró con la verdad.
  - **Brecha de contrato declarada, no inventada**: el aviso de sesión vencida de C3 no tiene mecanismo
    de transporte; el writer se negó a inventarlo y quedó como fila `flash-caducidad` con dueño T4
    (ver C3).
  - **Decisiones de borde**: el 429 renderiza el formulario completo (con el token que ya tenía) porque
    C2/C3 fijan código, cabecera y sentencia, no el cuerpo; y el CSRF de `/logout` se exige **sólo** con
    sesión activa, porque sin sesión C2 fija un 303 idempotente y revocar nada no se puede falsificar.
  - **Tamaño**: 1.406 líneas (711 del suite de transporte). Nueve escenarios nuevos más la mutación
    dirigida: quitar la rama `at == 1`, `Ceil`→`Floor`, quitar el CSRF, quitar `HEAD` y dejar caer el
    error de store — cada una observada fallando y revertida.
- **L25** — **Verificador independiente de S-C2 (`Risk: item 2`): PASS con dos PARTIALs, ambos arreglados
  antes del review.** Probó con sondas propias sobre el stack real: el CSRF va primero y un 403 deja
  `login_attempts=0` y `sessions=0` (cero llamadas al gate y al caso de uso); las cuatro respuestas de C3
  byte por byte, con la cookie de sesión rotando el CSRF sólo en `authenticated`; `Retry-After` 29,5 s →
  `30` y 0,4 s → `1` con la sentencia concordante; el recorte del email con la contraseña **sin** recortar;
  `HEAD` como `GET` sin cuerpo y sin tocar el store; el fallo de store como **500** sin filtrar internos
  (`sqlite` inyectado no aparece); una sola línea de alerta de denegación sostenida, enmascarada, y cero
  líneas antes del umbral; el umbral exacto (5.º `rejected` con `failures=5`, 6.º `429/30`, y el 6.º con
  contraseña correcta sigue `throttled` sin re-anclar); logout forjado sin CSRF → 403 con la sesión
  intacta; y `gopls` sin rastro del símbolo viejo.
  - **PARTIAL A (arreglado)**: `MaskIdentifier` indexaba **bytes**, así que `ñ@x.com` escribía media runa
    (`\xc3*@x.com`, UTF-8 inválido). Ahora la parte local se enmascara por runas y hay test de validez
    UTF-8 sobre seis entradas.
  - **PARTIAL B (arreglado)**: un identificador sin `@` conservaba primero y último (`abc` → `a*c`), o sea
    dos de tres caracteres. Ahora aplica la convención PII del repo —últimos cuatro visibles, el resto
    tapado, y cuatro o menos enteros—, alineado con «phones are masked to their last 4 digits».
  - **Rider (L3 del barrido, 2026-12-09)**: esa cola visible es la de la **pantalla**, no la de una línea de
    auditoría. `MaskIdentifier` la conserva (pantalla, reportes y export, para que el Owner distinga dos
    clientes de teléfono) y `MaskIdentifierForAudit` tapa todo con ancho fijo cuando **no** hay dominio: las dos
    difieren en esa única rama, y las líneas de log del panel usan la segunda.
  - **Corrección que el verificador confirmó**: la fila `R1-002` del backlog estaba mal escrita (decía «1–2
    caracteres sin `@`», que ya salían como `*`/`**`); la fuga real y arreglada era el local part de un
    carácter.
  - **Nota de proceso**: el verificador detectó que el slice se commiteó mientras él leía; comprobó por
    `git diff` que el contenido staged y el commiteado eran idénticos, así que su veredicto vale sobre el
    commit `2f24440`.

- **L26** — **S-D entregado: T2 cerrada, y el camino de release embebe un bundle real.** El step de CI
  web → embed → Go (`R5`, `PRD:900`), el lockfile commiteado con su pin, los timeouts del listener del
  panel, la rotación del CSRF atómica y dos filas del backlog cerradas.
  - **Orden del step, que es el punto entero**: `web build (pnpm, frozen lockfile)` va **después** de
    `golangci-lint` y **antes** de `go build` y `go test`. El layer de diseño viaja dentro del binario
    (`//go:embed all:webdist`), así que construir Go primero publicaría —y testearía— un panel cuyos
    documentos no enlazan ninguna hoja de estilo, sin que nada lo note: el suite de `internal/web`
    inyecta un `Assets` falso a propósito. Nodo del runner, sin `uses:` nuevo: cada action de este
    workflow está pinneada por SHA e inventar una para pnpm rompería esa regla.
  - **El pin**: `npm i -g pnpm@12.26.0`, la misma versión que generó el lockfile commiteado
    (`lockfileVersion: '9.0'`), y `--frozen-lockfile` como prueba de que `package.json` y
    `web/pnpm-lock.yaml` coinciden. Node del runner: **v24.20.0**.
  - **Hallazgo, y lo que realmente habilita los postinstalls**: pnpm 12 **dejó de leer el campo `pnpm`
    de `package.json`** —lo dice en cada corrida— así que el bloque `pnpm.onlyBuiltDependencies` que pedía
    el hand-off es documentación de intención y, solo, **hace fallar** el install con
    `ERR_PNPM_IGNORED_BUILDS` (esbuild ×2 y sharp). El ajuste tiene hoy otro hogar:
    `web/pnpm-workspace.yaml` con `allowBuilds: {esbuild, sharp}`, que **el propio pnpm escribió** al
    correr el install con `--allow-build=…`; el step de CI lleva además los flags, explícitos y visibles
    en el log. Con el archivo o con los flags `--frozen-lockfile` pasa; la redundancia (bloque inerte +
    archivo + flags) queda declarada acá para que el owner decida si retira el bloque o los flags. El
    archivo está fuera de las superficies que el hand-off le dio a esta unidad y lo creó un comando que
    el hand-off sí autorizó: queda reportado, no decidido por el writer.
  - **El lockfile sale de `.gitignore`** (decisión de L23, ejecutada): 4.481 líneas generadas que entran
    al árbol porque `--frozen-lockfile` sobre un archivo que no está no fija nada. Lo que queda en
    `.gitignore` es la nota de por qué no se vuelve a ignorar.
  - **La trampa de L22, cerrada**: el step limpia `webdist/` antes de copiar
    (`find internal/webassets/webdist -mindepth 1 ! -name .gitkeep -delete` y después
    `cp -r web/dist/.`), porque `cp` no borra y dos bundles dejan el panel sin arrancar.
  - **Timeouts del listener del panel**: `ReadHeaderTimeout` 5 s, `ReadTimeout` 10 s, `WriteTimeout`
    30 s, `IdleTimeout` 120 s, con el riesgo nombrado en el comentario (una conexión de loopback que abre
    el request y lo retiene deja el handler vivo) y la razón de que un deadline de escritura sea seguro:
    el panel sirve documentos y assets, no hace streaming. El `WriteTimeout` (30 s) es más largo que la
    paciencia del store (`busy_timeout=5000`) para no cortar una respuesta lenta legítima.
  - **Rotación del CSRF atómica** (`R1-session-cookie-before-csrf-rotation-failure` y
    `R3-login-partial-cookie-on-csrf-mint-failure`, ambas de `review-7bc5802b0956a50f`): la cookie de
    sesión se escribía **antes** de mintear el token rotado, así que un fallo de minteo respondía 500
    con una sesión viva en el navegador. Ahora se mintea primero y las dos cookies se escriben después,
    cuando nada puede fallar. El minteo es inyectable (`Dependencies.MintCSRF`, nil → `mintCSRFToken`),
    y `TestLoginPostRotationFailureKeepsTheResponseAtomic` exige 500 con **cero** cookies; el RED se
    observó sobre el orden viejo (`la respuesta 500 emitió la cookie de sesión …`).
  - **`R3-004`** (`review-98a3c461c83bcf31`): el test de sesión preguntaba si el valor que él mismo había
    validado era canónico. Ahora toma el reloj alrededor del request y exige que el instante recibido
    caiga dentro del rango, y que `TouchSession` reciba la misma marca que juzgó la sesión. Desvío
    anotado: el paquete **no tiene reloj inyectable** (`middleware.go` lee `time.Now` una vez y no está
    en las superficies de esta unidad), así que el contraste es contra el reloj real acotado.
  - **Prueba del camino de release, corrida localmente con el mismo orden**: `pnpm --dir web install
    --frozen-lockfile --allow-build=…` → `pnpm --dir web build` → copia → `go build`. El binario arrancó
    con `PANEL_PORT=13002` y una base temporal; `GET /login` respondió 200 y enlazó
    `/assets/_astro/design-layer.DMI4umm_.css`, que sirvió **200, 8.128 bytes, `text/css`** con
    `Cache-Control: public, max-age=31536000, immutable`. El paso de limpieza no se pudo ejecutar en esa
    sonda (el harness del writer bloquea `-delete`); se verificó en su lugar el invariante que protege —
    exactamente un bundle CSS en `webdist/` después de copiar.
  - **Tamaño**: ~253 líneas authored en 11 archivos (65 `internal-panel.md`, 47 `login_test.go`, 38
    `handler_test.go`, 28 `ci.yml`, 19 `main.go`, 15 `handler.go`, 14 `backlog.md`, 11 `login.go`, 6
    `package.json`, 6 `.gitignore`, 3 `pnpm-workspace.yaml`) más las 4.481 del lockfile, que es artefacto
    generado y no conducta a revisar (la lección de L23). Entra holgado en el presupuesto del reviewer.
  - **Backlog**: 5 filas escritas — el par de cookies cerrado con su test, `R3-004` y `R3-005` cerradas,
    `R3-head-logout-inherits-405` aceptada y `R3-mask-without-domain-weakened` abierta con dueño (la
    unidad que toque `throttle.go`) y el fix anotado. Al conciliar los contadores aparecieron **dos
    defectos del archivo**: `## Abiertos` decía 8 sobre 9 filas —una de ellas, `R3-loadclearrace`,
    llevaba «Aceptada como está» en la columna del dueño, o sea una disposición aceptada archivada como
    abierta, y se movió a `## Aceptados`— y `## Cerrados` decía 141 sobre 140 (129 + 11). Los cinco
    contadores ahora coinciden con sus filas, verificado por conteo.
- **L27** — **El lockfile queda fuera del review por disposición explícita del owner.** El commit
  `40f214c` (sólo `web/pnpm-lock.yaml`, 4.481 líneas generadas) recibió consent del provider y el owner
  respondió **`declined`** (`consent-declined-this-candidate`, sin lineage y sin mutación): es el bypass
  limpio de la regla 4 para ese candidato exacto, no un apagado de RDD.
  - **Por qué**: lo único que un reviewer podría decir de un lockfile ya lo prueba el pipeline —
    `--frozen-lockfile` falla si no corresponde al `package.json`, y el install corre la política de
    supply-chain. Además, con esa evidencia el cierre choca con el presupuesto de contexto, que fue
    justo lo que paró el review de S-C1.
  - **Cómo queda cubierto**: los dos rangos tienen su propia decisión — `495f641..40f214c` con la
    disposición del owner, y `40f214c..<código>` con el review normal, cuyo `baseRef` excluye el
    lockfile de la evidencia. Juntos cubren lo que entra al PR.
  - **Ojo con el inventario**: el primer intento de contestar el consent fue rechazado
    (`untracked inventory changed`) porque los artefactos del build de `web/` movieron el inventario
    entre el START y la respuesta. Se re-inspeccionó y se contestó con el binding nuevo; el provider no
    mutó nada en el intento fallido.
- **L28** — **T2 cerrada.** El panel interno tiene login completo, de la base a la pantalla, en seis
  unidades con receipt quemado cada una: contrato `C1–C12` (`3835819`), S-A credenciales y deudas de sesión
  (`a6c8a44`), S-B `usecase.Login` con el orden de C4 (`05bde8d`), S-C1 transporte y embed (`780d5b4`),
  S-C2 el POST del login, logout y CSRF (`495f641`) y S-D el camino de release que embebe el bundle
  (`57128ac`). El CI de `main` corre ahora `web build (pnpm, frozen lockfile)` antes de `go build`, así que
  un release sin CSS ya no puede pasar inadvertido.
  - **Lo que el panel hace hoy**: login por sesión de servidor con argon2id, backoff sin fail-open, cookie
    `HttpOnly`/`Strict`/`Secure` salvo loopback, CSRF double-submit rotado en el login, sesión que se
    revoca al desactivar la cuenta, y un 500 honesto cuando la base no responde en vez de un falso
    «sesión vencida».
  - **Lo que todavía no hace**: no hay board, ni settings, ni workflows, ni reportes (T4–T8), ni el aviso
    de sesión vencida a través del 303 (fila `flash-caducidad`, dueño T4).
  - **Siguiente**: **T3**, `setup --create-owner` con la revisión **PRD 1.15** dentro del mismo slice (L8):
    RF18 todavía dice «único paso de terminal» cuando ya hay dos subcomandos.

**L29 — T3 entregada: `setup --create-owner` y la revisión PRD 1.15** (issue #182, PR #183, 2026-12-06)

  - **La invariante single-owner vive en el esquema, no en el adaptador.** `BeginTx` de este proyecto
    es *deferred*, así que «contar owners y después insertar» es una carrera perdible: dos bootstraps
    concurrentes pueden leer cero y escribir dos. La migración 10 agrega
    `CREATE UNIQUE INDEX accounts_single_owner_uniq ON accounts (role) WHERE role = 'owner'`, que
    decide dentro de SQLite con cualquier intercalado, y ningún escritor futuro lo puede olvidar.
    Verificado en rojo: con el predicado apuntando a `admin`, `TestSingleOwnerInvariant` falla.
  - **`gopls` confirmó el punto de partida, no el grep**: `implementation` sobre
    `domain.AccountDirectory` y `domain.CredentialStore` devolvió sólo `repository/callerlookup.go:55`
    y `repository/credentials.go:36` (más sus dobles de test). Ningún `INSERT INTO accounts` existía
    en código de producción, así que T3 abrió el primer camino de escritura de la tabla.
  - **La contraseña entra por `--password-stdin`, nunca por argv** (un argumento queda en el historial
    del shell y a la vista de `ps`), con `runSetup` recibiendo stdin como parámetro justamente para
    poder probarlo. Mínimo de 12 caracteres: el login no puede imponer política sobre un campo que
    verifica, así que la fuerza de la única credencial de la instalación se decide en el bootstrap.
    El PRD no fija un mínimo; si el owner prefiere otro número, se cambia `ownerMinPasswordLen` y su
    mensaje, y nada más.
  - **El teléfono se valida con la forma que un canal puede enviar** (`^\+?[0-9]{8,15}$`) porque el
    resolver compara `accounts.phone` byte-exacto: un número con separadores sería un Owner que ningún
    mensaje del canal alcanza.
  - **PRD 1.15 en el mismo slice** (L8): RF18 nombra los dos subcomandos de bootstrap documentados en
    vez de «único paso de terminal», la casilla deja de decir «resuelvable», y el encabezado se
    normaliza de `1.13` a `1.15` — declaraba `1.13` / `2026-11-30` mientras el historial ya tenía la
    fila `1.14` del `2026-12-02`.
  - **Slices**: S1 `2face09` (puerto + migración 10 + adaptador), S2 `1eb569a` (caso de uso), S3
    `6ccd606` (CLI), S4 `817a909` (PRD + S6), y este cierre documental.
  - **Pipeline**: `gofmt -l .` sin salida · `go vet ./...` · `go build -o /dev/null ./...` ·
    `go test -race ./...` **ok** en los diez paquetes · guard de identificadores `clean` con el árbol
    stageado · `pnpm --dir web build` completa.

**L31 — T4 entregada: el board con sus cuatro acciones y la confirmación de lo que avisa** (issue #184, 2026-12-06)

  - **Siete slices, cada rango con su receipt** (disposición del owner: review por slice). S1 `c4c420e`
    contrato B1–B8 + filas de advisories de T3 (`review-af82585660fd6381`, cerrado por regla 7 con **0
    runs**, `non_executable_only`); S2 `1350f25` los tres advisories de T3; S3 `c3c04ce` filtros y total
    (`review-3338ff7497f36f9a`); S4 `a09aee8` tomar/asignar (`review-8e517be1e68f32ee`); S5 `9badeca`
    flash (`review-565c8859b18401a2`); S6a `4b89d98` lectura del detalle (`review-fe6240f419dfea2d`);
    S6b `397ea37` el board y sus acciones.
  - **Fronteras de slice, con su razón, porque tres se pasaron de la guía de ~400 líneas**: S3 (910) y
    S6b (2834) quedaron como unidades porque los filtros y el total comparten predicado y builders —un
    corte por hunks habría dado commits verdes pero artificiales— y porque la pantalla, sus cuatro
    acciones y el wiring no se pueden partir sin dejar el panel a medio cablear. S4 (1482) incluye ~900
    líneas de tests. No se reescribió la historia después de quemar receipts.
  - **La invariante del board es que el filtro compone con la visibilidad, nunca la reemplaza.** Un staff
    que filtra por otra cuenta ve vacío, no tickets ajenos; está pineado con dos llamadores sobre la misma
    base. Y el total del encabezado es del mismo predicado, no del tamaño de página: por eso `CountTickets`
    entró al puerto `TicketStore` y no a una capacidad aparte.
  - **`tomar` y `asignar` abrieron el primer camino de escritura de `assigned_to` que acepta una cuenta
    elegida.** Hasta T4 el único escritor era la rotación de área. `tomar` es autoadjudicación sobre un
    ticket sin asignar y de un área propia, con `WHERE assigned_to IS NULL` + `RowsAffected`: dos tomas
    concurrentes no pueden ganar las dos. `asignar` es Owner/Admin a una cuenta interna activa. Sin
    oráculo: un staff que intenta un ticket fuera de su vista recibe el mismo rechazo que uno inexistente.
  - **La confirmación de B6 la decide el servidor, y esa decisión exigió una lectura nueva.** El transporte
    no puede saber si una transición avisa sin (a) re-crear `visibilityFor` fuera de la capa de aplicación
    —lo que revelaría la existencia de tickets invisibles— o (b) aceptar `type`/`from` de un campo oculto,
    que dejaría al cliente decidir si el gate aplica. Por eso S6a existe: `GetBoardTicket` resuelve el
    ticket con la regla del listado y devuelve sus transiciones con `Notifies` calculado en el servidor.
    El review de S6a encontró que la lectura ofrecía transiciones por debajo del rol del llamador: el
    filtro se movió a la capa de aplicación, junto a la regla que ya usaba la ejecución, y nunca a la
    plantilla.
  - **El flash terminó en token opaco, y el contrato se enmendó para decirlo** (B5). El worker de S5
    levantó la tensión real: B1 pedía mostrar el mensaje del caso de uso y B5 prohibía transportar texto.
    Duplicar la copia en el panel se desincroniza del caso de uso; firmar la frase con HMAC mete
    criptografía en el transporte para un detalle de interfaz. La cookie lleva un token de un solo uso y
    el servidor guarda el texto 60 s: un solo dueño de la frase, PRG intacto, forja nula.
  - **Dos WARNING del review de S5 se arreglaron en S6b en vez de archivarse**: una primera visita sin
    sesión ya no dice «tu sesión venció» (la diferencia es si el request llegó con cookie), y los kinds
    `done`/`rejected` murieron con el token — una cookie escrita a mano ya no puede hacer que el panel
    afirme que una operación se completó.
  - **Deuda honesta que queda declarada, no escondida**: las celdas de asignado muestran el UUID crudo
    (`sin asignar` / `vos` / `<uuid>`) porque no existe lectura de cuentas antes de T6; el formulario de
    transición toma el estado destino como campo de texto porque pedir las opciones por fila costaría un
    `GetBoardTicket` por cada una de las 25 filas — una página de detalle con `select` es el seguimiento
    natural de T5/T6. Ambas quedan como filas de backlog con dueño.
  - **Entregada y mergeada**: PR #185, squash `8d739cc` en `main`, con el CI completo verde
    (gofmt, vet, `golangci-lint`, `web build` con lockfile congelado, build, `test -race` en los once
    paquetes, ceiling probe y el guard de identificadores con su self-test). Issue #184 cerrada. Los cuatro
    advisories del review de cierre quedan como filas de backlog con dueño T5 (#186).

**L32 — T5 abierta: el editor de workflows (issue #188), con S1 cerrando los tres riders de T4** (2026-12-06)

- **Decisiones del owner que fijan la pantalla**: tablas estructuradas de estados y transiciones con un
  script mínimo para agregar/quitar filas (no un textarea JSON); la página de detalle por ticket con
  `select` de transiciones **entra** en T5; **Owner escribe, Admin lee en sólo-lectura**. El gate de
  escritura de la página es el rol Owner, NO `CanManageWorkflows()` (owner|admin), porque
  `SaveWorkflowConfig` es Owner-only (`internal/application/usecase/workflow_admin.go:99`): la
  divergencia queda escrita en el código y pinneada por test, en vez de relajar el caso de uso.
- **S1 entregado** — los tres riders con dueño T5 (`odd/tasks/backlog.md`, review-dde2ed2bc15869ee):
  - `R1-transition-empty-state-skips-detail-gate` + `R3-002`: el `state` vacío o sólo espacios se
    rechaza con `msgTransitionEmpty` **antes** de pedir el detalle, así que el gate de B6 ya no se
    saltea dejando el campo en blanco.
  - `R3-001`: el flash se toma **después** de que `readBoard` sale bien; un 500 ya no pierde la frase.
  - `R1-flash-claim-loss-on-mint-failure`: `setFlashText` informa si pudo aparcar el aviso y
    `boardRedirect` renderiza el board con la sentencia en `.Alert` cuando no pudo. `board.html` gana
    ese slot, que nunca convive con `.Flash` (uno viene de la cookie anterior, el otro de esta
    respuesta).
- **Seam introducido**: `flashAnnouncer` (`internal/web/flash.go`) es el tipo del campo `Handler.flash`,
  para que el fallo de minteo sea probable en un test — `crypto/rand` no se puede hacer fallar, mismo
  criterio que `Dependencies.MintCSRF`.
- **RED observado sobre el código viejo**: `un estado vacío llegó al caso de uso: [{... State:}]`, `el 500
  consumió el aviso (crm_panel_flash=; Max-Age=0)`, y los dos `= 303, se espera 200 con la frase`.
- **S2 entregado** — la ruta `GET /workflows` y su documento (`internal/web/workflows.go`,
  `internal/web/templates/workflows.html`): selector de tipo sobre `ListTicketTypes`, tablas de sólo
  lectura de estados y transiciones desde `GetWorkflowConfig`, aviso con la sentencia del caso de uso
  en un 200 y 500 sólo para el almacén roto. El gate de LECTURA es `CanManageWorkflows` (owner|admin);
  staff, cliente y rol desconocido responden 303 como una cuenta que ya no puede actuar, con cero
  lecturas. `WorkflowDependencies` es fail-closed en `NewHandler`, igual que `Board`. Ocho tests
  nuevos en `internal/web/workflows_test.go`; los cinco fixtures de `Dependencies` ganaron una línea
  cada uno (`Workflow: panelWorkflowFakes(),`) y ninguna aserción existente cambió.
- **S1 cerrado con receipt**: `review-3da88629e5cb2f13`, tier medium, lentes `review-risk` +
  `review-reliability`, aprobado y acknowledgeado (authority burned); dos runs de reviewer, ~$0.02, sin
  refusals de admisión ni correcciones. Commit `2b7519f`.
- **Hallazgos de S2 que este slice no arregla** (no toca CSS ni el contrato del DTO):
  - Las clases `.board*` (`.board`, `.board-table`, `.board-header`, `.board-section-title`,
    `.card-meta`, `.field`) se usan en las plantillas y se afirman en tests, pero
    `web/src/styles/panel.css` no define ninguna y `internal/webassets/webdist/` sólo tiene `.gitkeep`:
    **hoy el panel no tiene hoja de estilo embebida**. Es deuda previa de T4, no la introduce el
    editor. Queda escrita: la decisión pendiente es si una unidad de CSS del panel la cierra o si es
    deuda declarada de la fase.
  - `dto.WorkflowConfigResult` **no es espejo** de `WorkflowConfigInput`: trae `Config.DefaultAreaID`
    (uuid) y el nombre del área como campo hermano, mientras el input habla de `DefaultAreaName`, así
    que el pre-llenado del formulario de S3 tiene que hacer ese zip a mano.
- **Siguiente**: S3 (POST de guardado con la validación íntegra de RF6 antes de escribir), S4 (detalle
  por ticket con `select` de transiciones).
- **Tamaño del slice**: S2 son ~945 líneas autoradas (289 `workflows.go` + 481 `workflows_test.go` +
  142 de plantilla, más el wiring), por encima de la guía de ~400. Se entrega como uno solo porque el
  documento es un único recorrido de request (gate → selector → tablas) y partirlo dejaría un commit
  intermedio con una página que no renderiza nada; el precedente es el mismo que el de T4 (S3 910,
  S4 1482, S6b 2834, motivo en L31). El presupuesto de lentes del reviewer (3120 líneas) queda lejos.
- **Verificador independiente de S2 (`Risk: item 2`): PASS**, sin findings bloqueantes. Dos
  observaciones no bloqueantes, anotadas para la próxima unidad que toque los tests del panel: la
  rama «cuenta que ya no resuelve» (`Exists=false`/`Enabled=false`) en `/workflows` está probada por
  código pero no tiene test propio en esa ruta (la misma línea `!ok` la cubre el caso de rol
  desconocido, y `board_test.go:607` la cubre en el board), y
  `TestEveryResponseCarriesTheSecurityHeaders` no enumera `/workflows` (las cabeceras se aplican en
  `ServeHTTP`, antes del mux).
- **S3a entregado — el guardado** (mismo commit que cierra los tres advisories de S2 y las dos
  observaciones del verificador): `POST /workflows` en la MISMA ruta, con dispatch por método dentro
  del handler (PUT/DELETE siguen 405 con `Allow: POST, GET`), prólogo `beginBoardAction` (sesión →
  CSRF antes de tocar el caso de uso) y `usecase.SaveWorkflowConfig` como única autoridad: el rechazo
  del admin vuelve como la sentencia del caso de uso, no como una regla re-implementada en el
  transporte.
  - Un solo formulario para el Owner (el admin sigue con las tablas de sólo lectura): `tipo` oculto,
    `area` por NOMBRE, `inicial`, filas `estado_*` y `trans_*` alineadas por índice y una fila en
    blanco al final que se descarta. Los checkboxes llevan el índice de su fila como valor: es la
    única codificación que los mantiene alineados con las columnas de texto.
  - El transporte rechaza SÓLO la forma: desalineación, deadline no entero o negativo, y conteos
    sobre los topes del dominio. Nombres, unicidad, inicial, self-loop, vocabulario de rol, transición
    a un estado no declarado y atomicidad son `Validate()` dentro del caso de uso.
  - El flash del guardado se toma DESPUÉS de que las lecturas salen bien, y si el minteo falla la
    sentencia se renderiza en el documento de esta respuesta (el mismo arreglo de S1, reusado).
- **Limitación declarada de S3a**: un guardado rechazado no devuelve las filas al formulario; la
  persona reabre lo guardado. Se resuelve en S3b junto con agregar/quitar filas, porque sin esa
  affordance una tabla re-poblada y no editable es peor que la guardada.
- **Tamaño de S3a**: ~1180 líneas autoradas. El camino de guardado, su matriz de rechazos de forma y
  los 13 tests son un mismo comportamiento: separar la matriz del código dejaría código sin probar en
  el commit anterior. Se registra el límite en vez de reescribir la historia.
- **Siguiente**: S3b (JS mínimo mismo origen + agregar/quitar filas + crear un tipo nuevo), S4
  (detalle por ticket con `select` de transiciones).

**L33 — El owner cambia la decisión: las filas se editan SIN JS, y el guardado rechazado ya no pierde lo tipeado** (2026-12-06)

- **Pedido del owner, verbatim**: *"los estados de un tipo de ticket no deberían estar en alguna
  tabla de la db? o esto no se tuvo en cuenta en el diseño de la db?"* — respondido con el DDL:
  `ticket_states` (`internal/db/schema.go:820`), `ticket_transitions` (`:846`) y `ticket_types`
  (`:624`). Las filas del editor SON esas filas, y `UpsertConfig` las reescribe en una transacción.
- **Decisión del owner, verbatim**: *"B (recomendada): sin JS por ahora"*. Supersede el «script
  mínimo» que L32 registraba para agregar/quitar filas. Motivo medido: el CSP del panel es
  `script-src 'self'` sin inline (`internal/web/middleware.go:25`), así que el JS exigía un archivo
  propio servido same-origin Y renumerar los índices de los checkboxes en el cliente — lógica que
  ningún test de Go cubre y que, si se equivoca, guarda un aviso en el estado equivocado sin mostrar
  error. Contra eso, un round-trip en un panel de loopback no se percibe.
- **S3b entregado** — el editor se edita sin una línea de JS: `POST /workflows` despacha por un campo
  oculto `accion` (`guardar`, `agregar_estado`, `agregar_transicion`, `quitar_estado:<fila>`,
  `quitar_transicion:<fila>`); los tres caminos de re-render reconstruyen la página desde lo ENVIADO
  con un lector permisivo (deadline inválido, nombre en blanco y la fila vacía se conservan), agregan
  o quitan una fila y no guardan nada. Un guardado rechazado —forma o `*domain.SemanticError`,
  incluida la negativa Owner-only del admin— responde 200 con las filas y la sentencia en `.Alert`:
  **la limitación declarada de S3a quedó cerrada**. El 303 con aviso queda sólo para el guardado
  exitoso.
- **Dos correcciones del worker sobre el brief, aceptadas**: (1) un `<button>` lleva un solo par
  nombre/valor, así que la fila viaja en el propio valor (`quitar_estado:3`); el servidor acepta
  además la forma de dos campos (`accion` + `fila`), pinned por test; (2) el formulario lleva un botón
  submit `hidden` primero en el árbol, porque sin él un Enter en un campo disparaba el primer
  `quitar` y borraba una fila en silencio.
- **Cerrados en ese commit**: `R3-cover-save-mint-fallback` (test del fallback de mint en
  `/workflows`) y la observación del verificador sobre el par CSRF desparejado en esa ruta.
  `R1-transport-relies-on-unseen-usecase-authorization` queda **aceptado** con el precedente de
  `handleAssignTicket`, y el comentario junto a la llamada lo explica.
- **Tamaño de S3b**: ~1071 líneas (439 `workflows.go`, ~700 de tests, 46 de plantilla). Misma regla:
  se registra en vez de reescribir la historia.
- **Pendiente de decisión del owner**: crear un tipo de ticket NUEVO desde el panel — RF6 lo pide,
  el issue #188 sólo cubre editar uno existente (hoy `tipo` viaja oculto).
- **Siguiente**: S4 (detalle por ticket con `select` de transiciones).

**L34 — T5 completa: el detalle por ticket reemplaza el estado escrito a mano** (2026-12-06)

- **S4 entregado** — `GET /tickets/{id}`: un documento por ticket que lee el detalle con el MISMO caso de
  uso que ya usaba el gate de B6 (`usecase.GetBoardTicket`), así que la visibilidad y la autorización
  siguen en la capa de aplicación y no se agregó ni un puerto; los nombres de área salen de la lectura
  que el board ya tiene. La transición es un `select` con EXACTAMENTE las transiciones que el servidor ya
  filtró por rol, y conviven el comentario y tomar/asignar según estado y rol. El board deja de pedir el
  estado a mano: cada fila enlaza al detalle con los filtros de la vista. Cierra la fila
  `R3-board-transition-as-a-text-field` con un detalle por página en vez de uno por fila.
- **Cuatro aserciones de `internal/web/board_test.go` realineadas con autorización del padre**: la ruta
  esperada por fila y los tres conteos de formularios/CSRF pinneaban justamente el formulario de
  transición que el slice elimina. El mensaje del último test ahora dice «5 filas × 2 acciones» en vez de
  un número suelto, y ninguna otra aserción se tocó.
- **El filtro B3 conserva `name="state"`**: la afirmación correcta es «ningún `name="state"` dentro del
  formulario de acción de una fila». `state` es la clave del query del board (chips, paginación y el
  enlace del detalle la llevan), así que renombrarla habría cambiado el contrato. El test nuevo pinnea las
  dos mitades.
- **Defecto preexistente encontrado y corregido de paso**: `templates/board.html` usaba
  `.Confirm.Filters.Location` y no existía un `Location` exportado, así que desde T4 la página de
  confirmación de B6 logueaba un error de ejecución del template y perdía su enlace «Volver al board».
  Se agregó `Location()`. Sobrevivió porque ningún test asertaba ese enlace.
- **Riesgos aceptados en S4**: el asignado se sigue mostrando como UUID en la página nueva (la fila
  `R3-board-assignee-shows-uuid` gana una segunda superficie, dueño T6); los POST del detalle vuelven al
  board y no al ticket (comportamiento de las rutas existentes, que el slice no toca); el detalle no
  consume el flash.
- **Tamaño de S4**: ~790 líneas (172 `board.go`, 49 `handler.go`, 540 de archivos nuevos).
- **T5 completa, con un receipt por slice**: S1 `review-3da88629e5cb2f13`, S2
  `review-69804dd8c025db50`, S3a `review-c89517f6ea1d16b0`, S3b `review-dba424551b9930f6`. El de S4 se
  registra en el cuerpo del PR porque se emite después de este commit.

**L35 — Cierre documental de T5: receipts, advisories y forma de entrega** (2026-12-06)

- **El receipt de S4**: `review-4506cc823a8449d0`, tier medium, lentes `risk` + `reliability`, aprobado y
  acknowledgeado (authority burned). El reviewer de `reliability` fue rechazado una vez en admisión
  (`findings` como array donde el schema espera objeto, runbook regla 5): el slot no se consumió, se pidió
  STATUS fresco y se corrió SÓLO el slot reofrecido; el segundo run se admitió. Los bytes rechazados
  quedaron en `.git/gentle-ai/rejected-results/review-4506cc823a8449d0/` y no se reenviaron.
- **Receipts de la fase completa, un slice cada uno**: S1 `review-3da88629e5cb2f13`, S2
  `review-69804dd8c025db50`, S3a `review-c89517f6ea1d16b0`, S3b `review-dba424551b9930f6`, S4
  `review-4506cc823a8449d0`. Los cinco aprobados, los cinco burned. Corrige lo que L34 anticipó: el
  receipt de S4 quedó acá, no en el cuerpo del PR.
- **Advisories de S4 y observaciones del verificador**: cuatro filas nuevas en `odd/tasks/backlog.md`
  (asignar sin pin de CSRF, las cuatro acciones contra la ruta comodín, la ventana 500/200 del detalle y
  el pin del enlace del board que vive en `ticket_test.go`) y dos aceptadas (la regla de log del panel y
  el parseo de filtros antes del caller).
- **Forma de entrega (decisión del owner)**: un solo PR con los cinco slices, `Closes #188`, como T4.
  Los PRs encadenados exigirían un issue aprobado por PR y quedan descartados para una sola feature.
- **Lo que T5 NO hace, por decisión registrada**: crear un tipo de ticket nuevo desde el panel (fila
  `RF6-ticket-type-creation-missing`, dueño T6) y el JS de cliente para agregar/quitar filas (L33).

**L36 — T6 abierta: settings del negocio (issue #190)** (2026-12-06)

- **Alcance y decisiones del owner**: un issue con slices y **un receipt por slice**; el perfil se edita
  **por secciones** (datos, canales, dirección, fidelización) para que un rechazo no arrastre el resto;
  y **S5 incluye crear cuentas de staff desde el panel** con contraseña, en su propio slice y con
  verificador independiente por ser superficie de credenciales.
- **Lo que T6 reusa** (no re-implementa reglas): catálogo (`CreateCatalogItem`, `UpdateCatalogItem`,
  `SearchCatalog`), áreas (`AreaAdmin` con sus cinco métodos) y horarios (`ScheduleAdmin`). Lo nuevo es
  perfil + umbral de inactividad (caso de uso y puerto de escritura, hoy no existen) y cuentas de staff
  (hoy el único puerto es `AccountExistsByID`; de ahí el UUID en el board, fila `R3-board-assignee-shows-uuid`).
- **Corrección de inventario**: el task row citaba `R4-002` (retry-safety de `CreateArea`) como trabajo
  pendiente y **ya estaba arreglado e idempotente por nombre** (`areas_admin.go:82`, pinned por
  `TestCreateAreaIsRetrySafe`). Corregido en el row y la fila pasó a cerrada.
- **S1 entregado — el catálogo** (`/settings/catalogo`): búsqueda por `q`, listado con `kind`, precio,
  duración de los servicios, `use_cases` y `limitations`, alta y edición en un solo formulario, y un
  rechazo que vuelve en 200 con lo tipeado y la sentencia del caso de uso. Gate **Owner/Admin** para la
  página; la escritura conserva la convención del panel (sin segundo gate de rol: la regla y la sentencia
  son del caso de uso). `SettingsDependencies` se agrega **una sola vez** a `web.Dependencies`, con
  interfaces angostas y validación fail-closed, y los slices siguientes lo extienden en lugar de tocar el
  wiring otra vez: los diez literales de `Dependencies` en los tests preexistentes ganaron **una línea
  cada uno** y nada más.
- **Detalle de producto que el transporte NO inventa**: el producto es monocurrency y no tiene columna ni
  formateador de dinero, así que la lista muestra el precio en su unidad (`centavos`, o `a consultar`) y
  el formulario toma centavos enteros. Imprimir un `$` habría sido un dato de negocio inventado.
- **CSS**: se agregaron sólo clases nuevas `.catalog-*` en `web/src/styles/panel.css`; `.board*` sigue sin
  reglas y no se reestiló una página ya entregada (deuda registrada con dueño explícito).
- **Diferido a los slices siguientes**: paginación del listado, navegación entre las pantallas de settings,
  y las cinco pantallas restantes.

**L37 — T6 S2: las áreas, y el 405 que no era un 405** (2026-12-06)

- **S2 entregado** (`/settings/areas`): listado con sus miembros, alta, renombrado y baja. La baja es el
  **gate de doble POST** del panel: la primera acción le pide al caso de uso con `confirm=false` (no escribe
  nada) y renderiza la sentencia de consecuencia nombrando el área, con el botón de la segunda; la segunda
  ejecuta una vez y contesta 303 con aviso. Owner edita; el Admin ve las filas y la nota de sólo lectura,
  **sin un solo formulario ni el campo del token**. El transporte no re-implementa la regla del Owner: la
  mutación de un admin llega al caso de uso y el documento muestra su sentencia.
- **Se difirió a S5** (decisión de composición del padre): asignar/quitar staff a un área necesita la lectura
  de cuentas con nombres que S5 construye. Acá no se agregó una segunda lectura de cuentas ni se acepta un id
  tipeado a mano; el listado muestra los miembros con la lectura del propio caso de uso, que alcanza para
  mostrar y no para elegir.
- **El advisory de S1 quedó cerrado acá, y con él la misma clase que T5 había dejado abierta**: un POST cuyo
  campo de acción falta o nombra algo desconocido respondía 405 con `Allow: POST` cuando el método sí estaba
  permitido. Ahora renderiza el documento con `msgUnknownAction` (200) y no ejecuta nada, en el catálogo y en
  el editor de workflows; el 405 quedó sólo para un verbo realmente equivocado. Cierra `R2-001` (S1) y
  `R3-001` (S3b).
- **Hallazgo nuevo, al backlog**: la sentencia de confirmación de `AreaAdmin.Delete` termina en vocabulario de
  agente («Volvé a llamar con confirm=true…») y el panel la muestra verbatim porque tiene un solo dueño. En el
  chat está bien; en una pantalla es ruido. Fila propia con dueño: la unidad que toque ese caso de uso. **Pagada en L3 del barrido (2026-12-09)**: la sentencia dice ahora «Si querés seguir adelante,
  confirmá la eliminación: no se borra nada hasta que la confirmes», con la misma información y sin
  vocabulario de tool; la instrucción al agente vive en la descripción de la tool.
- **Un detalle que el worker reportó y conviene saber**: la página del admin no trae el campo del token, pero
  `ensureCSRF` igual emite la cookie en esa respuesta (mismo comportamiento que el editor de workflows). Es
  inofensivo y reusa el double-submit, pero «sin campo» no significa «sin cookie».
- **Tamaño de los slices**: el harness midió 1805 líneas en S1 y 1367 en S2. Se registra, no se reescribe la
  historia.

**L38 — T6 S3a: la lectura de cuentas, y los UUID que dejan de verse** (2026-12-06)

- **S3a entregado** sin reusar nada: entidad `InternalAccount` y **dos puertos** en `internal/domain/ports.go`
  (`InternalAccountStore` para enumerar el equipo, `AccountNameReader` para resolver nombres de ids que
  el llamador ya tiene), su adaptador SQLite (`internal/repository/accounts.go`, prepared statements y
  placeholders por aridad) y `usecase.AccountsAdmin.List` con la regla de roles re-afirmada ahí.
- **Dos puertos y no uno** es la decisión que importa: enumerar cuentas es Owner/Admin, resolver un nombre
  es para cualquier rol interno y **no puede enumerar** (responde sólo ids que ya viajan en la página). Un
  puerto único habría dejado el listado del equipo al alcance de staff.
- **El board y el detalle muestran personas**: `sin asignar` → `vos` → **nombre** → id como último recurso
  honesto. Una lectura de nombres por página, deduplicada por id; una cuenta que ya no existe deja el id y
  nunca rompe la página; una lectura rota es el 500 del panel, igual que la de áreas.
- **La identidad legible es `display_name`**, con `email` como respaldo cuando viene vacío (es el default
  real de la columna): la pantalla dice «sin nombre configurado» y muestra el email, **nunca el UUID**.
  `buffer_min` distingue `NULL` (sin buffer) de `0` explícito, y se muestran distinto.
- **`/settings/staff` es sólo lectura en este slice** (Owner y Admin), sin formulario ni campo de token;
  el alta con contraseña y la edición de rol/flags son S3b, con verificador por ser credenciales.
- **Al backlog**: el chip del filtro del board todavía imprime el id crudo (`R3-assignee-filter-shows-uuid`),
  porque el id del filtro puede no estar entre las filas; y el listado de áreas que reportó S2
  (`R4-001`, sin tope ni paginación).
- **Ojo con el wiring**: `BoardDependencies` ganó un noveno puerto requerido; el panel sigue fail-closed y
  todos los fixtures se actualizaron, pero cualquier cableado fuera del árbol tiene que agregarlo.

**L39 — T6 S3b: las cuentas de staff, con contraseña** (2026-12-06)

- **S3b entregado**: `/settings/staff` pasa de lectura a escritura con dos acciones (`crear`, `editar`).
  El alta hashea con **el mismo helper y los mismos parámetros que `setup --create-owner`** (argon2id,
  `m=65536, t=3, p=2`), y las reglas de email, contraseña y nombre se movieron a
  `internal/application/usecase/account_rules.go` para que las dos superficies compartan una sola fuente;
  las sentencias del bootstrap del Owner quedaron byte-idénticas y sus tests siguen verdes.
- **La guarda del último Owner vive en la sentencia del adaptador**, no en un read-then-write: el UPDATE
  lleva `(role <> 'owner' OR (? = 'owner' AND ? = 1))`, así que degradar o desactivar al único Owner
  falla con un sentinel propio y la fila queda intacta. Mintear un segundo Owner lo sigue frenando el
  índice único del esquema, y una cuenta desactivada pierde la sesión en el request siguiente: las dos
  cosas se pinean, no se re-implementan.
- **Nada de la contraseña se ecoa**: viaja como `type="password"` sin `value`, no aparece en el DTO de
  resultado, y un rechazo vuelve con los demás valores tipeados y la sentencia. Queda pinneado en el
  transporte.
- **Fuera de alcance, por decisión escrita**: reset de contraseña (el PRD no define el flujo y medio flujo
  de credenciales es peor que ninguno), borrado de cuentas (`is_active` es la operación que RF13 pide y un
  borrado es un problema de forma *merge*), e identidad de canal de las cuentas nuevas (el binding por chat
  es su propio paso).
- **Renumeración honesta**: `L36` dice «S5 incluye crear cuentas»; el slice real es **S3b**, porque el
  orden se reacomodó al descubrirse que horarios y asignación necesitan la lectura de staff primero. Mismo
  trabajo, número distinto: vale esta entrada.
- **Dos reglas nuevas que el modelo de datos no declara**, al backlog: el tope de 120 runas del
  `display_name` (sin CHECK en el esquema) y la validación de `buffer_min` contra un tope más estricto que
  el de la columna porque el panel no conoce la duración real de las clases de cita.

**L40 — T6 S4: los horarios del staff, y tres advisories cerrados con RED** (2026-12-06)

- **S4 entregado** (`/settings/horarios`): la semana de una persona agendable como una sola llamada a
  `SetSchedule`, las excepciones en las dos direcciones y el buffer en lectura. El selector de persona sale
  de la lectura de staff de S3a y **nunca de un id tipeado**: un id que la lectura no ofrece cae al primer
  agendable y lo dice. El transporte rechaza sólo lo que no puede leer —reloj inválido, ventana a medias,
  día o tramo fuera del vocabulario— y no normaliza nada de lo que el caso de uso valida.
- **Los tres advisories de S3b se cerraron acá, y el worker los probó al revés**: reintrodujo cada defecto
  para ver fallar el test nuevo antes de dar el arreglo por bueno. La aserción vacua pasó a tener un
  **control** que lleva el plaintext; el id del formulario ya no llega al log; y una contraseña de sólo
  espacios dejó de pasar el piso (las otras tres sentencias del bootstrap quedaron byte-idénticas).
- **Hallazgo de contrato, al backlog**: `usecase.StaffSchedule.BufferMin` es un `int` y colapsa `NULL` en
  `0`, así que el carrier del caso de uso **pierde** la distinción que L38 había fijado. El panel lo
  esquivó leyendo el buffer de la lectura de cuentas; el arreglo de fondo es del carrier.
- **Dos correcciones del worker sobre mis referencias**: los carriers de horarios son `usecase.*` y no
  `dto.*` (por eso `schedules.go` no necesitó ni una línea), y los números de línea de RF10/RF16 estaban
  corridos en uno. Ninguna cambia el alcance; quedan anotadas para que el próximo brief no las repita.
- **Tamaño**: ~2150 líneas en un árbol de trabajo (S4 + los tres cierres).

**L41 — T6 S5: el perfil del negocio, por secciones** (2026-12-06)

- **S5 entregado**: `BusinessProfileStore` (una lectura y **tres escrituras por sección**), `usecase.BusinessProfileAdmin`
  con toda la validación y el RBAC, su adaptador SQLite y la pantalla `/settings/perfil` con tres formularios
  (`identidad`, `direccion`, `fidelidad`).
- **La decisión de forma, escrita en el puerto**: cada sección es un **UPDATE parcial** que nombra sólo sus
  columnas, no un read-modify-write. El motivo está en el código: un read-modify-write llevaría una foto de
  las otras dos secciones (otra pestaña, otro operador, `setup --timezone`) y las revertiría en silencio;
  un UPDATE parcial no puede tocar lo que no nombra. Pineado por test, incluido que `timezone`,
  `service_min` y `lead_followup_days` quedan intactos cuando se guarda la identidad. Cada escritura es UNA
  sentencia, así que un rechazo no deja media sección que deshacer.
- **RBAC citado**: lectura Owner+Admin (la superficie de settings), escritura **sólo Owner** — PRD:331 lista
  «configurar el negocio completo (perfil, catálogo, áreas, workflows)» como acción del Owner, y PRD:330 no
  le da el perfil al Admin. El panel dibuja formularios sólo para el Owner y **no** lleva una segunda regla
  en el transporte: un envío del admin llega al caso de uso y lee su sentencia.
- **Corrección de hecho al issue**: RF16 dice «perfil del negocio y **canales**», pero el esquema **no tiene**
  `messenger_platform` ni `messenger_id` (el DDL los difirió a la config de runtime de Hermes,
  `internal/db/schema.go:481`). La sección de identidad no puede exponerlos. Queda como decisión de producto
  en el backlog: mostrar un puntero de sólo lectura a la config de Hermes, o declarar «canales» fuera del panel.
- **Columnas deliberadamente no expuestas**, cada una con su razón en el código: `timezone` (es de
  `setup --timezone`), las duraciones de clase (`service_min`, `onsite_min`, `delivery_min`,
  `default_delivery_min`: son de RF10, no datos de contacto) y `lead_followup_days` (la columna existe y
  nada la lee; exponer una perilla que ninguna regla aplica sería mentir).
- **Al backlog**: los dos topes que el esquema no declara (20 links sociales, 120 runas de nombre), y que el
  umbral de inactividad **todavía no tiene consumidor** (es de F5).

**L42 — T6 S6: el editor define tipos de ticket (T5 cerrada y T6 completa)** (2026-12-06)

- **S6 entregado**: un campo de nombre en la primera pintura (sólo Owner) abre el **mismo editor** vacío
  (`?alta=1&tipo=<nombre>`) con una fila en blanco por tabla y un marcador oculto que le dice al guardado de
  qué formulario viene. El alta usa `usecase.SaveWorkflowConfig` **sin una segunda escritura y sin cambiar el
  caso de uso**: el create-or-replace ya estaba probado en F2.
- **Por qué esa forma y no un formulario de alta propio**: el editor ya es dueño de las tablas, de los cinco
  botones de fila, del lector estricto y del permisivo, y del único guardado. Un segundo formulario habría
  tenido un segundo dueño de cada una de esas reglas, y habría que re-implementar los botones sin JS.
- **Protección contra pisar un tipo existente: RECHAZO, no confirmación** — y con un motivo que el brief no
  había visto: esa pantalla no tiene ningún mecanismo de confirmación, así que "confirmar" habría exigido
  construir uno. El rechazo se aplica dos veces (al abrir el editor y otra vez antes de escribir), así que un
  cuerpo hecho a mano o una pestaña vieja no llegan al create-or-replace; y un envío rechazado vuelve **como
  alta**, para que un reintento no se transforme en reemplazo.
- **Dos límites del estado actual, anotados**: la comparación de nombres es byte-exacta después del trim
  (`consulta` y `Consulta` son dos tipos, igual que en el store: si se quiere insensibilidad a mayúsculas es
  un cambio de dominio), y el alta cuesta UNA lectura más (la colisión) — el camino de edición quedó intacto,
  pineado por test.
- **Cierra la fila `RF6-ticket-type-creation-missing`**, la última con dueño T6 que quedaba abierta de la fase.

**L43 — El verificador independiente encontró pérdida silenciosa de datos** (2026-12-06)

Sobre S5, el verificador de `Risk: item 1` encontró el defecto más serio de la fase: el panel aceptaba
`NaN`/`Inf` como coordenada. `strconv.ParseFloat` los parsea y **ninguna comparación de rango los atrapa**
—`NaN < -90` y `NaN > 90` son ambas falsas—, así que el caso de uso los dejaba pasar, SQLite los guardaba
como `NULL` y el Owner leía «operación completada» con las dos coordenadas borradas: pérdida de datos sin
aviso, en el único camino que escribe.

Arreglado donde vive «esto no es un número» (`profileDecimalField`, con `math.IsNaN`/`math.IsInf`), con dos
casos que exigen la sentencia y **cero escrituras**, y comprobando que **fallan sin la guarda**. Los 12 tests
que el slice ya tenía no lo veían porque todos probaban texto ilegible, no un número legible que el rango no
puede juzgar.

Lo que esto enseña, y por lo que la regla 8 existe: el review nativo mira el diff; el verificador con una
pregunta concreta («¿qué pasa si…?») encuentra la pérdida de datos. Los dos, no uno.

**L44 — T6 cerrada: siete slices, nueve receipts y una fase vista en trozos** (2026-12-06)

- **T6 completa**: catálogo (S1), áreas (S2), lectura de cuentas y nombres (S3a), alta y edición de staff
  (S3b), horarios (S4), perfil por secciones (S5a + S5b) y alta de tipos de ticket (S6).
- **Los receipts de la fase**: `review-7b3bf86d7f351168` (S1), `review-af9acf0e24312ecb` (S2),
  `review-09a8cb586ea78192` (S3a), `review-87503a97646de5ae` (S3b), `review-8b280616a804af30` (S4),
  `review-04cc8d27f70402ec` (S5a), `review-44277b89b3b9ee3f` (S5b), `review-3299dae1ae18b962` (S6). Los
  ocho aprobados y burned.
- **S5 tuvo que partirse**: el review nativo lo paró con `lens_context_budget_exceeded` (3617 líneas con dos
  suites enormes no entran en el presupuesto de lentes). Se reescribió la historia en `S5a` (aplicación) y
  `S5b` (panel + la guarda de NaN) —legítimo: nada pusheado, ningún receipt quemado en ese rango— y se
  verificó que **el árbol quedara idéntico** al respaldo antes de seguir.
- **La lección del día, en una línea**: el review nativo mira el diff; el verificador con una pregunta
  concreta encuentra la pérdida de datos. Los dos, no uno — y la pérdida de datos de S5 (NaN) no la veían
  los doce tests que el slice ya tenía.

**L45 — Incidente de la fase: GitHub no disparó los workflows del PR #191** (2026-12-06)

Al abrir el PR de T6, GitHub **no creó ningún workflow run** para la rama: cero runs, cero check runs y
cero statuses para el `headRefOid`, con los tres workflows `active`, Actions `enabled`, el repo no
archivado y ningún incidente en la página de estado. Tampoco aparecieron al cerrar y reabrir el PR (dos
eventos `pull_request` distintos). El diagnóstico se hizo por descarte y quedó medido, no supuesto.

Se probó el remedio estándar —un push nuevo que emite `synchronize`— y este commit es la excusa de ese
push, además de la documentación del incidente. Si el evento vuelve a no entregarse, la decisión es del
owner: esperar, o relajar el gate del ruleset **con bypass propio y restaurarlo probado**, nunca quitando
el check requerido.

**Causa confirmada, no supuesta**: GitHub publicó el incidente `53t083fsgv4t` —«Disruption with GitHub
Actions», impacto **critical**, componentes **Actions** y Pages— **anunciado a las 19:29:21 UTC**, es decir
**dieciocho segundos después** de que el run de `pr-gate` quedara encolado (19:29:03), y **resuelto a las
20:09:21**. Su propio texto dice «failures or delays when queueing and running workflows». Explica las
cuatro cosas medidas: los dos eventos perdidos, los `startup_failure` con **cero jobs**, el run que
apareció veinte minutos tarde y los dos runs que nunca fueron recogidos por un runner. Lección de método:
consultar el estado *antes* de teorizar —a las 19:24 la página decía «All Systems Operational» porque el
incidente todavía no estaba publicado, y eso no era prueba de que todo funcionara.

**L46 — T7 abierta: `merge_clients`, con las decisiones de producto que el PRD no cerraba** (2026-12-07)

`merge_clients` no existía en Go. Lo único que había eran dos comentarios en
`internal/db/schema.go:640,1260` («a client is merged (merge_clients), never deleted»): la doctrina del
merge soft estaba fijada, pero sin símbolo, puerto, adaptador ni pantalla. Y no existe ninguna pantalla de
clientes en el panel (`internal/web/handler.go:221-265`), así que T7 trae la primera.

El issue #194 abre con las cuatro decisiones que el PRD dejaba abiertas o **contradictorias**, tomadas por
el owner antes de escribir la primera línea de código:

1. **Rol**: Owner **y Admin** (`auth.CanManageWorkflows`, `internal/auth/role.go:45`). El AC
   `docs/PRD.md:408` dice «cuando el Owner ejecuta», mientras RF3 `:281` y `:396` dicen Owner/Admin y la
   persona Admin `:330` nombra «fusionar clientes»: el AC se lee como redacción parcial, no como recorte.
2. **Auditoría**: tabla nueva `client_merges` **y** un `ticket_event` por ticket re-pointado. Hasta hoy
   no había ninguna fila de auditoría para un merge, porque `ticket_events` es por ticket (`:702`).
3. **Identificadores**: se transfieren **sólo si están libres**. El absorbido conserva los que colisionan
   y el panel lo advierte — es el advisory `R1-enabled-shadow` (`odd/tasks/backlog.md:85`) cobrando forma.
4. **Alertas `posible-duplicado`** del absorbido: las cierra el merge, en la misma transacción.

Derivado de la evidencia, **no decidido**: el merge es soft porque el esquema prohíbe borrar la fila. Por eso
`clients.merged_into` entra al esquema y la resolución de identidad tiene que honrarlo; si no lo honra, el
absorbido sigue resolviendo y el merge no sirve para nada. Esa resolución la usan `register_client`, tickets
y reservas: ítem 3 del rubric, con verificador independiente **y** prueba diferencial, no una u otra.

Slices: S1 esquema + adaptador transaccional · S2 resolución de identidad · S3 caso de uso · S4 panel.

**L47 — T7 S1: la marca del merge y el registro inmutable (migración 11)** (2026-12-07)

S1 entrega el esquema y nada más, deliberadamente: una migración con un `ALTER` de una columna y una
tabla nueva es la unidad que menos se puede partir, y el resto de la feature depende de que exista. Dos
piezas:

- `clients.merged_into` (FK self, `ON DELETE RESTRICT`, NULL = no fusionado). Es la marca del merge
  soft: el absorbido conserva todas sus filas y sus identificadores, y deja de resolver por esta
  columna. Va por `ALTER` y no en `ddlClients` porque esa declaración es la migración 1 y una base ya
  aplicada nunca la vuelve a leer — el mismo motivo por el que la dirección del cliente entró en la
  migración 8.
- `client_merges`: fila inmutable con sobreviviente, absorbido, actor, motivo obligatorio, los tres
  contadores de filas movidas y dos banderas de transferencia de identificadores. `absorbed_id` es
  UNIQUE porque un duplicado se absorbe una vez, y el motivo y los contadores son NOT NULL para que un
  lector nunca tenga que adivinar si el cero significa «ninguno» o «no registrado».

Dos decisiones de forma que valen registro. La primera: la clave es `INTEGER AUTOINCREMENT`, no un UUID
interno, porque esta fila es un log append-only con la misma forma que `ticket_events` y nada la
referencia. La segunda: la transferencia de identificadores se guarda como **bandera booleana**, nunca
como el valor transferido — anotar el teléfono que se movió escribiría un teléfono sin enmascarar en una
tabla de auditoría, que es exactamente lo que `AGENTS.md` prohíbe; la fila absorbida sigue mostrando lo
que conservó, así que la bandera describe el merge igual de bien.

Evidencia de RED y de los guardas. El test apareció fallando por la razón correcta —`no such column:
merged_into`— y pasó a verde con siete subcasos: la fila previa a la migración sobrevive con la columna
en NULL, la marca apunta al sobreviviente, una marca que nombra un cliente inexistente se rechaza por
FK, sobreviviente igual a absorbido se rechaza por CHECK, un absorbido repetido se rechaza por UNIQUE,
el motivo vacío o en blanco se rechaza, los contadores negativos se rechazan y el sobreviviente no se
puede borrar mientras tenga absorbidos. Dos errores propios quedaron en el camino y los cazaron los
guardas, no la revisión: el primero es que mi primer `edit` se comió la entrada de la migración 10 y el
validador de secuencia la rechazó (`la versión 11 está fuera de secuencia`), que es precisamente para lo
que existe; el segundo es un `UPDATE` del test con los argumentos invertidos, que marcaba al sobreviviente
como absorbido y fallaba al leer la columna — es decir, el test estaba probando lo que yo escribí y no lo
que quería decir.

Gate del slice: `gofmt`, `go vet` y `golangci-lint` (0 issues) limpios, `go build` OK y `go test -race
./...` verde en los once paquetes.

**L48 — T7 S2: el adaptador de la fusión, y el guard que ninguna prueba alcanza** (2026-12-07)

S2 entrega `domain.ClientMerge` + el port `ClientMergeStore` (`internal/domain/merge.go`) y el adaptador
`(*ClientsRepo).MergeClients` (`internal/repository/clients_merge.go`). El orden de las escrituras es la
mitad del trabajo, porque cada paso depende del anterior:

1. Las alertas `posible-duplicado` **pendientes** del absorbido se cierran **antes** del re-point: después
   ya pertenecen al sobreviviente, y un predicado sobre el sobreviviente empezaría a borrar sus propias
   sugerencias. Se borran, no se marcan `sent`: `sent` significa que Hermes la entregó (RF11 guarda esa
   traza) y la fusión es lo contrario de una entrega.
2. El `ticket_event` por ticket se escribe **antes** de mover los tickets, porque la selección es «los
   tickets del absorbido» y eso es justo lo que el re-point cambia.
3. El absorbido se marca y **libera** sus identificadores en la misma sentencia, y recién entonces el
   sobreviviente los reclama: al revés, el índice UNIQUE rechaza la transferencia.
4. La fila de `client_merges` es la última, porque sus contadores sólo se conocen al final.

La transferencia es condicional por columna: un identificador se mueve sólo si el sobreviviente no tiene
valor propio. No hay un tercer dueño posible —la fila absorbida ya lo tiene y la columna es UNIQUE— así que
el único obstáculo es el valor del sobreviviente, y ése es el caso que se avisa en vez de pisar
(`R1-enabled-shadow` en su forma de fusión, pineado por nombre en el test).

Los tests los escribió un worker sobre el adaptador ya escrito, así que **no hubo RED**: los 9 tests
pasaron en la primera corrida y el reporte lo dice en vez de inventar un fallo. Esa carencia se cubrió con
**pruebas de mutación**, que es lo que realmente prueba que una suite muerde: quitar el cierre de alertas
hace fallar `ClosesDuplicateAlertsAndRepointsTheRest`; forzar `phoneMoves := false` hace fallar tres tests
—incluido el de transferencia independiente por columna—. Y la tercera mutación **no la caza nadie**:
quitar el `AND merged_into IS NULL` de `markAbsorbedClient` deja la suite entera en verde. Ese predicado es
la barrera contra dos fusiones concurrentes del mismo duplicado, el caso secuencial lo rechaza la lectura
previa, y alcanzarlo exige que otra fusión commitee entre la lectura y la escritura de esta transacción.
Queda como defensa en profundidad con su comentario honesto en el código y una fila propia en el backlog,
en vez de una afirmación de cobertura que no existe.

Gate del slice: `gofmt` limpio, `go vet` limpio, `go test -race ./...` verde en los once paquetes.

**L49 — T7 S2: el veredicto del verificador y las cuatro disposiciones** (2026-12-07)

El verificador independiente (ítem 1 del rubric, obligatorio por el plan del assess) leyó `dd9b0bb..8a63c2e`
y devolvió **cero hallazgos bloqueantes**, con tres cosas confirmadas que valen la pena: la escritura es una
sola transacción y ningún error puede commitear (auditó los siete caminos que fallan después de al menos
una escritura, incluido `marked != 1`); las cinco reclamaciones del adaptador salen como
`*domain.SemanticError` y ningún fallo de base se disfraza de una; y **no había pérdida de datos**.

Lo que más valor tuvo fue que reprodujo él mismo las tres mutaciones del slice en vez de creerle al doc:
`kind` never-matching → falla `ClosesDuplicateAlertsAndRepointsTheRest`; `phoneMoves := false` → fallan
tres; quitar `AND merged_into IS NULL` → suite verde. Coincide con lo que L48 afirmaba, y verificó que
después de restaurar el archivo `git diff` quedaba vacío.

Cuatro no bloqueantes, y qué se hizo con cada uno:

1. **La dirección del cliente queda varada** en la fila absorbida (`default_address`/`default_lat`/
   `default_lng`, migración 8): no se transfiere, y nada lo documentaba. **No se transfiere, a propósito**:
   cuando las dos filas tienen una dirección distinta, cuál gana es una decisión de producto que este
   issue no pidió, y elegir por el owner —la del sobreviviente, o la más nueva— reescribe un lugar que una
   persona declaró sobre sí misma. Queda documentado en `domain.ClientMergeOutcome` y en el backlog, con la
   unidad S4 como dueña. No hay pérdida de datos: la fila conserva todo; lo que se pierde es el pre-fill
   cuando sólo el absorbido había compartido dirección.
2. **«The ONLY order» era falso.** Hay tres dependencias que fijan el orden —alertas antes del re-point,
   eventos antes de mover tickets, liberación antes de reclamar— y entre ellas los pasos son
   independientes. El comentario ahora dice el orden parcial, y el código no cambió.
3. **La alerta de duplicado del lado sobreviviente sobrevive**: inalcanzable hoy porque el productor de
   `posible-duplicado` no existe (`register_client.go:53`, seam no-op desde F1). Fila propia para quien lo
   cablee, con la pregunta de a qué fila se cuelga la sugerencia.
4. Las tres carencias del test de esquema ya tenían filas propias desde el radio de S1

(`R3-001`/`002`/`003`); no se duplican.

Los cambios de esta disposición son **comentarios y documentación**: el diff no toca una línea ejecutable,
así que el veredicto del verificador sigue aplicando al código que revisó. Backlog: abiertos 37 → 39.

**L50 — T7 S3: un cliente fusionado deja de resolver, sin tocar el alta** (2026-12-07)

S3 son dos condiciones en dos sentencias SQL, y el trabajo fino estuvo en **no** hacerlas compartidas. Las
sentencias de cliente eran las mismas que usa el pre-chequeo del alta (por diseño: «el pre-chequeo y el
resolutor no pueden discrepar sobre quién es un caller-id»), así que agregar el filtro en el lugar común
habría cambiado también el alta.

Las dos preguntas dejaron de ser la misma. La resolución pregunta «¿quién escribe?» y la respuesta no puede
ser una fila absorbida: `queryClientByPhone`/`queryClientByEmail` llevan ahora `merged_into IS NULL`. El
pre-chequeo pregunta «¿este identificador ya está guardado en una fila de cliente?» — pregunta que la
fusión no cambia, porque la fila absorbida conserva todo identificador que no pudo transferir. Si dijera
«libre» para un valor que sí está guardado, el alta llegaría al INSERT y volvería como violación de UNIQUE
cruda en vez de la frase en español que RF3 promete. Por eso el pre-chequeo tiene sus propias constantes
(`queryClientIdentifierStoredBy*`), con el SQL **byte-idéntico** al que tenía.

El test apareció fallando por la razón correcta —el email que quedó en el absorbido resolvía, `err=<nil>`—
y queda pinado el escenario real de la fusión: el teléfono transferido resuelve al sobreviviente, su propio
email sigue resolviendo, y el identificador varado en el absorbido ya no resuelve a nadie. Ese último es la
sombra de `R1-enabled-shadow` en su forma de resolución: se falla cerrado, no se adivina.

Prueba diferencial del ítem 3, corrida antes de cerrar: `internal/repository`, `internal/application/usecase`,
`internal/mcp` e `internal/auth` contra el árbol base (`cc5c47d`, worktree descartable) y contra el cambio.
Los dos verdes, sin una sola diferencia además del comportamiento pedido; y el SQL del pre-chequeo es el
mismo texto, así que su comportamiento no puede haber cambiado por construcción.

**L51 — T7 S4: el caso de uso, y el actor que ya venía resuelto** (2026-12-07)

S4 entrega `usecase.MergeClientsAdmin` y sus carriers (`dto.ClientMergeCommand`, sin campo de actor, y
`dto.ClientMergeResult`). Tres decisiones de forma:

1. **El actor no es un parámetro.** `ClientMergeCommand` no tiene `ActorID`: el caso de uso lo toma del
   `auth.Caller` que el transporte ya resolvió contra la base. Eso cierra por construcción el advisory
   `R1-merge-actor-existence-unverified` del review de S2 — una lectura extra para confirmar que el actor
   existe volvería a responder algo que el resolutor ya respondió.
2. **El resultado no copia el outcome del dominio**, lo transporta: seis contadores y banderas vividos en
   `domain.ClientMergeOutcome`, para que no exista una segunda versión que pueda desincronizarse.
3. **La separación semántico/interno se hace en un solo lugar** (`mergeStoreError`): un
   `*domain.SemanticError` vuelve desnudo —sin prefijo, sin id, sin sentencia— porque es la frase que el
   operador lee; cualquier otra cosa se envuelve y sigue siendo interna.

El worker escribió la implementación antes que la suite, así que tampoco acá hubo RED, y lo dijo en vez de
inventarlo. Se cubrió con seis mutaciones, cada una con su fallo real: quitar la re-assertión de rol, pasar
el sobreviviente como actor, envolver el error semántico, disfrazar un fallo de base de semántico, desactivar
el tope del motivo, y quitar el `TrimSpace`. Las seis fallan donde deben. Y un guard encontró algo que yo no:
`golangci-lint` marcó «un comando» en un texto de test (`misspell` → *commando*), reescrito a «una fusión».

Gate del slice: `gofmt` limpio, `go vet` limpio, `golangci-lint` 0 issues, `go build` OK y `go test -race
./...` verde en los once paquetes.

**L52 — T7 S5: la pantalla de la fusión, y las dos desviaciones que se declaran** (2026-12-07)

La primera pantalla de clientes del producto. `GET /settings/clientes` renderiza el formulario —canal e
identificador por cada lado, más el motivo— y **no resuelve nada**; `POST /settings/clientes/fusionar` es un
despachador con la compuerta de dos pasos de la casa: `fusionar` pregunta y no ejecuta, `fusionar-confirmado`
ejecuta.

El punto fino está en qué viaja entre los dos pasos. **La confirmación no lleva ids: lleva los dos
identificadores y el motivo, y la segunda compuerta los vuelve a resolver.** Un formulario que nombrara ids
dejaría que un POST escrito a mano fusione dos clientes arbitrarios sin habérselos mostrado nunca a una
persona; acá lo único que llega al caso de uso son los ids que la lectura de este momento produjo. El orden
—sesión → CSRF → caller → resolver → caso de uso— es el contrato, y un almacén roto es el único 500: nunca
un redirect que afirme que la fusión ocurrió.

El aviso de identificador varado aparece **sólo** cuando la bandera de transferencia es falsa *y* la
pantalla puede probar que ese identificador estaba en la fila absorbida — es el que la resolvió. Una
bandera falsa sola significa «no se movió», que es igual de cierto cuando el absorbido no tenía teléfono
que cuando el sobreviviente ya tenía el suyo; sólo el panel puede distinguirlo, y por eso la regla vive acá
y no en el caso de uso.

Dos desviaciones, declaradas en vez de escondidas:

1. **`Dependencies.Clients` es la única dependencia opcional del panel.** Ocho literales `Dependencies{}` de
   tests de slices anteriores quedan fuera de la superficie de este slice: volverla obligatoria los rompía
   a todos en composición. Ausente = pantalla no montada (404 en español); presente = completa, con dos
   casos que lo pinan. Fila en el backlog para cerrarla.
2. **La compuerta de confirmación resuelve antes del rechazo de rol**, así que una cuenta staff que arme
   el POST puede averiguar si un identificador resuelve. Es divulgación dentro del panel autenticado, no
   escritura; quitarla exigiría duplicar la regla de rol en el transporte. Fila propia, con su razón.

Este slice **sí tuvo RED**: el worker escribió los tests antes y la primera corrida falló por ocho razones
de comportamiento (la confirmación que no nombraba las dos filas, las frases de identificador y de rol que
no aparecían, el 303 que no llegaba, el 500 del almacén roto). Después sumó cinco subcasos de triangulación
—entre ellos la matriz completa del aviso de identificador varado y el caso que debe callarse— y el guard
de `misspell` volvió a morder («comando» → *commando*), igual que en L51.

Gate del slice: `gofmt` limpio, `go vet` limpio, `golangci-lint` 0 issues, `go build` OK, `pnpm --dir web
build` OK, scan de identificadores prohibidos limpio y `go test -race ./...` verde en los once paquetes.
Forma de entrega: el slice pesa ~1.400 líneas porque una pantalla no se entrega en trozos más chicos (form,
compuerta, plantilla, rutas y cableado son una sola unidad observable); el issue viaja igual como **un PR
por fase**, que es la decisión que el owner ya tomó en T6.

**L53 — T7 cerrada: `merge_clients`, cinco slices y cinco receipts** (2026-12-07)

La fusión existe de punta a punta. Cinco slices, cada uno con su receipt nativo aprobado y quemado:

| Slice | Commit | Receipt | Tier / lens |
|---|---|---|---|
| S1 esquema | `dd9b0bb` | `review-e538d4a1773b77f7` | medium · reliability (mínima del provider) |
| S2 adaptador + veredicto del verificador | `8a63c2e`, `cc5c47d` | `review-e29ff32fb3a04f2c` | **high** · risk (escalado ítem 1) |
| S3 resolución | `50e5c82` | `review-1ef543ad11c71b1a` | medium · reliability (mínima del provider) |
| S4 caso de uso | `6139950` | `review-d5aca419f38f7e90` | medium · reliability (mínima del provider) |
| S5 panel | `ebcebab` | `review-73d75e1930b042b6` | **high** · risk (escalado ítem 2) |

Lo que la fase dejó medido, para quien venga:

- **El merge es soft y la resolución lo honra.** `merged_into` marca, la fila absorbida conserva todo, y
  las dos sentencias del resolutor filtran las fusionadas. El pre-chequeo del alta tiene sus propias
  sentencias (SQL byte-idéntico al anterior) porque su pregunta es otra: si el identificador está guardado.
- **La transferencia de identificadores es condicional y visible.** Se mueve sólo si el sobreviviente no
  tiene valor propio; si no, la fila absorbida lo conserva y la pantalla lo avisa. Es `R1-enabled-shadow`
  cobrando forma, y el aviso se calcula donde se puede probar (el panel), no donde se adivina.
- **El verificador independiente no encontró bloqueantes** y reprodujo las mutaciones del slice. Encontró
  que la dirección del cliente queda varada: no se transfiere, por decisión de producto declarada, con
  fila propia y dueño (S4 del panel).
- **Tres advisories con linaje** (`review-e29ff32fb3a04f2c`, `review-1ef543ad11c71b1a`,
  `review-73d75e1930b042b6`), todos con su fila; uno se refutó con evidencia (el runner de migraciones hace
  imposible el escenario que planteaba) y los otros dos tienen dueño y forma de cierre.
- **Un error propio que vale registro**: al transcribir un `collectBinding` en S5 corrompí dos bytes —
  recordando un `baseTree` viejo y un token `--target` armado—, y la admisión lo rechazó sin mutar nada
  (`collectBinding is missing or stale for current STATUS`). Es la regla 1 del runbook por tercera vez en
  el proyecto: los bytes opacos se leen, no se componen.
- **`lens_context_budget_exceeded` también puede ser el `--request-context`**: el provider paró S5 porque
  el candidato cabía pero este documento no, y su propia continuación decía cómo seguir (mismo START sin
  el archivo). No hizo falta abandonar nada.

Pendiente de decisión de producto, en el backlog y ninguna bloquea: si la fusión debe transferir la
dirección del cliente cuando el sobreviviente no tiene una.

**L54 — Re-auditoría del backlog al cierre de T7** (2026-12-07)

Pedido del owner antes de la pausa. La auditoría se hizo **contando filas**, no leyendo encabezados, y el
método del archivo se respetó: cada fila se clasificó por su contenido y su evidencia, no por lo que dice su
propia disposición.

Lo que se midió: `Abiertos 43 = 43 filas`, `Aceptados 39 = 39`, `Cerrados 167 = 156 Fixed + 11 Obsolete`,
ninguna fila de Abiertos ni Aceptados sin dueño, y sin duplicados reales.

Dos cosas que la auditoría encontró y que vale registrar.

La primera: **`R1-enabled-shadow` estaba en Aceptados y T7 entregó exactamente lo que la fila pedía**. Pasa a
`Fixed` con la evidencia en dos capas —el adaptador transfiere un identificador sólo si el sobreviviente no
tiene uno propio y devuelve la bandera; el panel avisa sólo cuando la bandera es falsa *y* puede probar que el
identificador estaba en la fila absorbida— más los dos tests que lo pinan. No se citó un commit: se citó el
código y el test, que es la regla del archivo.

La segunda es un falso positivo de mi propia herramienta: un conteo por primer token marca `R3-001` como
duplicado cinco veces, y no lo es — el archivo ya lo tenía escrito: *«el id suelto no identifica nada:
`R3-001` aparece en doce lineages distintas, sólo `id + lineage` es único»*. Un buen recordatorio de que el
método del doc se ganó el lugar.

También se corrigió el encabezado de sección que el primer intento de movimiento dejó desalineado: la fila
volvió a Aceptados porque el ancla que usé (`R3-001 (review-e59b2a3d8572dff8)`) vive en esa misma sección, y
el conteo lo delató — `Aceptados: declaradas 39, filas 40`. El número fue el que avisó, no la lectura.

**L55 — T8 abierta: el dashboard, con cuatro decisiones que el PRD no cerraba** (2026-12-08)

RF17 pide en una sola frase tickets abiertos/vencidos por tipo, área y SLA, actividad de clientes,
reincidencia, inactivos, ranking, export y gráficos de tendencia; su prioridad dice «Must (F4 base / F5
fidelización + export)» y RF12 es dueño aparte de reincidencia, inactivos y ranking con prioridad Should (F5).
L6 agregó «dashboard operativo + tendencia semanal» sin decir si las métricas de fidelización viajaban con el
dashboard. El owner cerró las cuatro ambigüedades antes de la primera línea:

1. **Sólo métricas operativas.** Reincidencia, inactivos y ranking quedan con RF12 en F5, que es donde el PRD
   los prioriza; duplicarlos acá entregaría RF12 dos veces o dejaría documentación muerta.
2. **Tendencia semanal** = tickets **creados y cerrados** por semana **ISO** cortada **en el huso del negocio**.
   El corte importa: se guarda en UTC y un ticket creado domingo 22:00 en Buenos Aires es lunes 01:00 UTC, así
   que un corte en UTC lo pone en la semana siguiente. Hoy no existe ninguna semana en el código y el panel no
   aplica el huso en ningún lado.
3. **SLA** = tickets abiertos con `deadline_at` vencido. Es la definición que ya usa la alerta `overdue`: si el
   dashboard dijera otra cosa, el producto se contradiría a sí mismo. El cumplimiento por `deadline_hours`
   queda documentado como refinamiento, no inventado.
4. **Visibilidad**: Owner y Admin con **totales del negocio**, sin heredar el recorte por área del board.

Lo que la evidencia obliga y no es decisión: no hay `dto.TicketQuery` con cotas de fecha, no hay índice sobre
`state`/`area_id`/`created_at`/`deadline_at`, y el test de techo **no mide ningún agregado** aunque declara
200 ms sobre 100k tickets — con el advisory `R1-list-count-amplification` abierto por exactamente eso. Por eso
la sonda de agregados es parte del alcance (S4) y no un extra.

Slices: S1 índice + port + adaptador · S2 caso de uso · S3 pantalla `/reportes` · S4 medición contra el techo.

**L56 — T8 S1: el modelo de lectura del dashboard, y una premisa mía que estaba mal** (2026-12-08)

S1 entrega el modelo de lectura: `domain.DashboardStore` (`internal/domain/reports.go`) con cuatro agregados y sus
carriers, el adaptador `repository.ReportsRepo`, y la migración 12 con los índices que cada agregado usa.

**La premisa que el código refutó.** Le indiqué al worker que «abierto» era `closed_at IS NULL`. Es falso:
`internal/repository/tickets.go` define `ticketIsOpen` como la regla derivada de la **configuración**
—`(t.ticket_type_id, t.state) IN (SELECT ticket_type_id, from_state FROM ticket_transitions)`, un estado sin
transición saliente es terminal— y `internal/domain/ports.go:472-475` lo dice explícitamente: *«never
`closed_at IS NULL`: las filas de F1 convertidas por la migración 5 no llevan `closed_at`, así que esa columna
las leería a todas como abiertas»*. El worker siguió el código y lo reportó en vez de obedecer. La consecuencia
es la correcta: el dashboard mide «abierto» con **la misma regla que el board y que la alerta de vencidos**, así
que no puede contradecirlos.

**El corte semanal, que era el contrato del slice.** Los timestamps se guardan en UTC y el negocio tiene huso.
La solución: SQL acota la ventana con un escaneo de índice por rango y devuelve una sola columna; el bucket se
resuelve **en Go** comparando instantes contra los lunes locales de la ventana, avanzados con `AddDate` sobre el
calendario, así que los cambios de horario se mueven con el negocio. Descartadas dos alternativas con su razón:
`strftime` con offset fijo (rompe con horario de verano; SQLite no trae base de husos) y contar por día UTC y
re-bucketear (el instante del día equivocado ya está colapsado: domingo 22:00 local es lunes 01:00Z). El test que
lo pina es `TestReportsWeeklyActivityCutsTheWeekInTheBusinessTimezone`, con `America/Argentina/Buenos_Aires` y el
caso exacto: un ticket de 2026-03-08 22:00 local (`2026-03-09T01:00:00.000Z`) cuenta en la semana del 2026-03-02.

**Los índices, medidos y no supuestos.** `tickets_open_idx (ticket_type_id, state)`, `tickets_created_idx
(created_at)` y `tickets_closed_idx (closed_at) WHERE closed_at IS NOT NULL`; cada uno con su plan de
`EXPLAIN QUERY PLAN` verificado en el esquema final. Un cuarto índice sobre `deadline_at` **se escribió y se
quitó después de medirlo**: los dos agregados de vencidos ya leen `tickets_open_idx` y filtran el deadline por
fila, así que era costo de escritura sin lector. Queda anotado en el comentario de la migración.

Costo medido: `BenchmarkWeeklyTicketActivity` sobre 100k tickets y 26 semanas da **73,5 ms por operación**
contra el presupuesto de 200 ms (~48 ms de pipeline de filas y ~25 ms de parseo canónico estricto).

**Una consecuencia que anoté yo al revisar el slice**: la serie de «cerrados por semana» lee `tickets.closed_at`,
que estampa una transición terminal. Una fila **terminal sin sello** —las convertidas por la migración 5, o
cualquiera cerrada fuera de esa transición— no aparece en la serie, mientras que en los agregados por tipo sí
cuenta como no abierta. Una semana puede mostrar menos cerrados de los que implican los conteos de estado. Está
documentado en el adaptador y tiene fila propia (`closed-series-ignores-null-closed-at`) con dos salidas
anotadas: backfill del sello, o derivar la serie de `ticket_events`.

**Backlog atado a T8, reconciliado en este mismo commit** (regla 11): `R1-list-count-amplification` pasa a S4 con
la sonda del listado-con-conteo incluida; `panel-clients-dependency-optional` a S3; los dos topes de esquema a una
**migración 13 dedicada** (SQLite exige rebuild de tabla, no se cuela en una migración aditiva); y
`merge-actor-existence-unverified` se cierra como Fixed porque S4 de T7 tomó el actor del caller resuelto.
`mark-alert-not-area-scoped` no se dispara acá: el dashboard es de sólo lectura y no marca alertas.

Gate del slice: `gofmt` limpio, `go vet` limpio, `golangci-lint` 0 issues, `go build` OK, scan de identificadores
limpio y `go test -race ./...` verde en los once paquetes.

**L57 — T8 S2: el caso de uso del tablero, y una tendencia que miraba para adelante** (2026-12-08)

S2 entrega `usecase.Dashboard` con sus carriers: RBAC Owner/Admin re-assertado en el caso de uso, la zona del
negocio leída por request, los cuatro agregados armados en un carrier concreto, y **todas las semanas de la
ventana dibujadas en orden con ceros** — un gráfico que saltea una semana vacía une dos semanas lejanas en una
barra y miente sobre la tendencia.

**El defecto que trajo, y que era mío.** El worker lo declaró en su lista de riesgos: la ventana abría en la
semana de `now` y corría **hacia adelante**, así que una tendencia de 13 semanas dibujaba la semana en curso
más doce semanas futuras en cero. Un gráfico del futuro no es una verdad más chica: no informa nada. Y el
origen está en la frase que yo acepté como contrato al cerrar S1 —«`From` must be the local Monday of `now`»—:
tomada literal, obliga a mirar para adelante porque `WeeklyActivityQuery` corre `From + Weeks`.

El arreglo es una línea y un concepto: la ventana **cierra** en la semana de `now` y corre hacia atrás
(`WeekStart(now, zone).AddDate(0, 0, -7*(weeks-1))`), así la última barra es la semana en curso y las
anteriores son las que pasaron. Cuatro aserciones del worker pinaban el comportamiento equivocado y se
corrigieron, el test se renombró (`…AsksForTheWindowOpenedBy…` → `…ClosedBy…`) y se agregó una que fija **la
última** semana dibujada: el error no puede volver por la puerta de atrás sin romper un test.

**Dos correcciones chicas en el mismo commit.** La frase del rechazo por huso mandaba a `setup --timezone`, que
quedó vieja cuando T6 puso el huso en el perfil del panel: ahora manda a Configuración › Perfil, que es donde
está. Y el comentario de `schema_reports_test.go` dice «tres índices», que es lo que la migración 12 crea
(advisory R3-004 del review de S1, cerrado acá).

**La no-atomicidad, pineada.** La tendencia son dos escaneos independientes, así que un ticket escrito entre
ambos aparece en una serie y no en la otra de la misma ventana. Está fijado como semántica —cuatro lecturas
independientes, `Created` puede superar a `Closed` y se renderiza tal cual, nunca se balancea— y no como
accidente (fila `reports-snapshot-not-atomic`).

**Cómo se probó lo que importa**: el reloj se fija en `2026-03-09T01:00:00Z`, que es domingo 22:00 en Buenos
Aires y ya lunes 01:00 UTC, así que UTC y el huso del negocio nombran semanas distintas; el test exige que la
ventana cierre en el lunes local y **no** en el lunes UTC, y que la zona de la consulta sea la cargada. La
mutación lo confirma: cambiando `WeekStart(now, location)` por `WeekStart(now, time.UTC)` fallan los dos tests
de ventana.

Gate del slice: `gofmt` limpio, `go vet` limpio, `golangci-lint` 0 issues, `go build` OK, scan de identificadores
limpio y `go test -race ./...` verde en los once paquetes.

**L58 — T8 S3: la pantalla del tablero, y las dos excepciones que se cierran** (2026-12-08)

S3 entrega `GET /reportes`: sólo lectura, con `?semanas=N` (default 12), sesión y caller resueltos por el
panel, y el caso de uso de S2 detrás. Renderiza las tres tablas de conteo —la de áreas con la fila «sin
área» como propia— la tendencia con **todas** las semanas de la ventana, la zona en que se cortaron y el
instante de generación. Un rechazo del caso de uso se renderiza como su frase en español con 200 y sin
tablas, porque un rechazo de rol no es un negocio vacío; cualquier otro fallo es el 500 genérico del panel.

**La CSP decidió el gráfico, y quedó mejor que la alternativa obvia.** `design/system.md` no tiene
componente de chart, la CSP del panel es `style-src 'self'` —así que no hay estilos inline— y el CSS vive en
`web/`, fuera de la superficie del slice. Las barras son un `<meter>` nativo con el conteo escrito al lado
como dato autoritativo: cero JS, cero estilo inline, y el número siempre legible aunque el navegador dibuje
la barra a su manera.

**Dos excepciones que no se documentaron: se cerraron.**

1. **Las dependencias opcionales del panel.** `Clients` había nacido como «la única» por ocho fixtures
   ajenos al slice que la parió; `Reports` copió el patrón y la excepción se volvió manera. Las dos son
   obligatorias ahora: entran al switch all-or-nothing de `NewHandler`, validan sin condicional y montan
   siempre. Los **16** literales `Dependencies{}` del paquete cablean un doble mínimo, y ningún fixture se
   debilitó para compilar: todos ya eran de cableado completo. El 500 de un puerto que falla sigue pineado;
   lo que desapareció es el 404 por superficie sin cablear, y con él los dos tests que lo fijaban —se
   reemplazaron por dos negativos en `TestNewHandlerRefusesIncompleteWiring`, no se borraron sin más.
2. **El único `//nolint` del repositorio.** El literal de la ruta `/reportes` es palabra española y
   `misspell` la marcaba; la supresión vivía al lado del literal. Ahora la excepción vive en un solo lugar,
   `misspell.ignore-rules` de `.golangci.yml`, como el resto de los falsos positivos del español, y no queda
   ninguna directiva `nolint` en el árbol. Y no es decoración: sin la palabra en la config, el linter
   reporta exactamente dos problemas sobre esa ruta.

Gate del slice: `gofmt` limpio, `go vet` limpio, `go build` OK, `go test ./internal/web/ ./cmd/server/`
verde, `go test -race ./internal/web/` verde y `golangci-lint run ./...` con 0 issues.

**L59 — T8 S4–S6: el techo, medido y cumplido (y el rojo que lo hizo posible)** (2026-12-08)

El último tramo de T8 no fue una pantalla: fue una promesa que la fase heredaba sin número. El presupuesto
declarado desde F1 —**200 ms p95 con 10k clientes y 100k tickets**— cubría resolución, catálogo, listados y una
transición, pero **ningún agregado**. Y el advisory `R1-list-count-amplification` llevaba fases diciendo lo
mismo de otra forma: que cada request del board pagaba un segundo `COUNT(*)` y que nadie lo había medido.

**S4 midió, y salió rojo.** Tablero a 12 semanas (el default del panel) **180,2 ms**, entraba. Tablero a 26
semanas —la ventana documentada— **220,3 ms**: no entraba, con el desglose hecho: los tres conteos 148,9 ms
(abiertos por tipo 48,3 + vencidos por tipo 57,8 + vencidos por área 42,7) y la tendencia 70,5. El worker **no
ensanchó el presupuesto**: dejó el probe rojo, aisló la causa y listó tres palancas. El advisory R1 quedó
cuantificado de paso: listado 139,8 + conteo 46,2 = **189,9 ms**, entra por 10,1.

**S5 (palanca b) rindió la mitad de lo previsto.** Unir los dos agregados de vencidos en un solo escaneo
`GROUP BY tt.name, COALESCE(a.name,'')` ahorró **22 ms, no 43**: el escaneo compartido sigue pagando por fila la
membresía del conjunto abierto (`ticketIsOpen`, un `IN` sobre `ticket_transitions`). El tablero a 26 semanas
quedó en 194,9–201,8 ms sobre diez corridas: **8 verdes, 2 rojas**. Un probe que falla una de cada cinco veces
es peor que uno rojo, porque el check requerido del CI fallaría en un runner cargado y parecería una regresión.

**S6 (palanca a) lo cerró, y por qué no es un atajo.** La tendencia ya no parsea cada instante: convierte las
cotas de la ventana a texto canónico **una vez por lectura** y ubica cada fila comparando texto (`sort.Search`).
El bucketing sigue en Go contra los lunes locales de la ventana, así que el contrato de S1 —domingo 22:00 local
pertenece a la semana anterior— queda intacto y gana un caso de triangulación nuevo (lunes 00:00 exacto cae en
la semana **nueva**). Y el argumento de fondo no es de rendimiento: el esquema declara que el formato existe
para eso —*«Lexicographic order equals chronological order»*— y los instantes sólo los escriben los defaults y
el adaptador. El parseo estricto, en cambio, costaba una fragilidad que nadie había puesto en la balanza: **una
sola** fila no canónica tumbaba la pantalla entera con un error.

Ese cambio de contrato es explícito y pineado: una fila fuera de la forma **se omite** —no entra en ninguna
semana y no es error—, con su test (`TestReportsWeeklyActivitySkipsANonCanonicalInstant`, cuatro instantes
imposibles) y su frase en `countInstantsPerWeek`. El precio, que queda anotado en el backlog con dueño: la
omisión es silenciosa, no hay contador de filas omitidas.

**Lo medido, diez corridas por lado:**

| | antes de la palanca (a) | después |
|---|---|---|
| Tablero 26 semanas | 195,8 – 211,6 ms · **4/10 verdes** | **174,3 – 177,4 ms · 10/10 verdes**, 22,6 ms de margen |
| Tablero 12 semanas | 156,4 – 169,1 ms | 146,4 – 147,0 ms |
| Tendencia sola | 71,5 – 78,0 ms | 49,5 – 53,7 ms (`Benchmark`: 52,8, era 73,5) |
| Board con conteo (R1) | 189,9 ms | 189,7 ms |

El presupuesto **no se tocó** (`ceilingBudget` sigue en 200 ms), no se agregó ningún índice de esquema, y la
próxima palanca —un escaneo condicional que una abiertos y vencidos, que comparten predicado— quedó **sin
tirar**, porque con 22,6 ms de margen ya no hace falta.

Gate del slice: `gofmt` limpio, `go vet` limpio, `golangci-lint` 0 issues, `go build` OK,
`go test ./internal/repository/ ./internal/application/usecase/ ./internal/web/` verde,
`go test ./internal/db/ -run Ceiling -count=10 -v` con **110 subtest y 0 fallos**, y `test -race` verde en los
once paquetes.

**L60 — T8 S7: el board entra en el techo, y el rojo de CI que lo destapó** (2026-12-08)

PR #199 abrió verde en local y **rojo en CI**, en una sola sonda que no era la del tablero: el tablero pasó con
170,3 ms, y lo que reventó fue **«listado del board con su conteo»** con 204,3 ms contra los 200 declarados. Un
camino de **F3** que nadie había medido nunca y que la sonda nueva del advisory R1 puso en un número.

La lección de método va primero: en L59 escribí «entra, con 10,1 ms de margen». **Un margen del 5% no es
evidencia**: en un i9 de 13900H daba 189,9 y en un runner de 2 vCPU 204,3. El techo del tablero, con 22,6 ms,
sí aguantó el cambio de hardware. De ahí la regla práctica: un presupuesto se declara cumplido cuando el margen
sobrevive a otro hardware, no cuando el número local queda por debajo.

**La causa ya estaba escrita en el código.** `tickets.go`, junto a `ticketIsOpen`: *«the lever is the statement's
mixed-direction ORDER BY (which forces the whole candidate set through a temp B-tree before LIMIT)»*. Medido:
`EXPLAIN QUERY PLAN` mostraba `SCAN t` con el `IN` de la configuración, el `SEARCH tt` del join de tipos y
`USE TEMP B-TREE FOR ORDER BY` — y el join ocurría **dentro** del ordenamiento, así que cada una de las 66.667
filas candidatas se materializaba unida para que el sorter eligiera 20.

**El arreglo, en dos fases y sin tocar un predicado.** `selectTickets` es ahora un CTE que decide la página
leyendo `tickets` sola, más una lectura exterior que trae las filas decididas por clave primaria y les une el
nombre del tipo, reaplicando el mismo orden con **una sola constante** (`ticketPageOrder`) para que las dos
mitades no puedan divergir. El temp B-tree no desaparece —la dirección mixta lo exige—; lo que cambió es **qué
guarda** (dos columnas en vez de la fila unida) y **cuántas filas une** (20 en vez de 66.667). `ticketIsOpen`,
los filtros del board, la cláusula de visibilidad, `countTickets` y los constructores de argumentos quedaron
byte-idénticos, así que el orden de los argumentos ligados tampoco se movió.

| | antes | después |
|---|---|---|
| listado del negocio | 138,1–145,9 ms | **76,1–76,5 ms** |
| conteo del encabezado (sentencia intacta) | 45,7–46,1 ms | 46,2–46,4 ms |
| sonda combinada | 189,9 ms | **120,9–121,5 ms** (78,9 de margen) |
| tablero 26 semanas (sin tocar) | 174–181 ms | 174–181 ms |

Diez corridas de la sonda: **120/120 subtest verdes**. Con los cocientes CI/local ya medidos (1,056 en listado,
1,075 en combinada), el mismo runner predice **~130-135 ms**: unos 65-70 ms de margen donde había cero.

**Lo que se preservó y cómo se probó.** Orden renderizado con desempate por `id ASC` (test nuevo con siete
formas de filtro y páginas de 1 a 4 recorridas hasta pasarse del final, con secuencias escritas a mano; la
mutación `id DESC` lo pone rojo en 5 de 7 casos, así que pina el orden y no el conjunto); límites y offsets
(`TestListTicketsPaginationIsTotal` y el caso «el conteo ignora la página»); visibilidad RF8 sin ensanchar; la
regla de abierto (`ticketIsOpen` intacta, y el fixture incluye un ticket **cerrado** con la actividad más
reciente que el board no debe mostrar); y que el conteo case con el listado en las siete formas.

**Sin ensanchar nada.** `ceilingBudget` sigue en 200 ms, no hay índice nuevo ni cambio de esquema, y quedan dos
palancas medidas y **no** tiradas: quitar el join de tipos del conteo ahorraría 7,3 ms pero rompería la simetría
«mismo predicado» de B4, y un índice descendente sobre `(updated_at DESC, id)` eliminaría el temp B-tree del
todo —eso es migración 13 y no se midió porque no hace falta.

Gate del slice: `gofmt` y `go vet` limpios, `go build` OK, `go test ./internal/repository/ ./
internal/application/usecase/ ./internal/web/` verde, `go test -race ./internal/repository/` verde,
`go test ./internal/db/ -run Ceiling -count=10 -v` con 120/120 subtest y `golangci-lint` 0 issues.

**L61 — T8 S8: el techo se mide en milisegundos de la máquina de referencia** (2026-12-08)

PR #199 falló dos veces en CI por motivos distintos, y ninguna de las dos era el código. La primera fue real y
se arregló (L60: el board, 204,3 ms). La segunda fue el instrumento: **el mismo commit** dio el tablero a
**170,3 ms** en una corrida y **231,7 ms** en la siguiente.

Y hay que corregir el relato fácil. Al leer los dos logs comprobé que **no** fue «el runner estaba 60% más
lento»: por sonda se movieron en **direcciones opuestas**. El listado del negocio *bajó* de 152,5 a 107,0 ms
mientras el tablero de 12 semanas *subió* de 145,9 a 197,0. Lo que domina es la **varianza por sonda** —orden de
magnitud por encima del ~25% de suerte de I/O—, no una escala única de máquina. (El worker lo detectó al revisar
mi tabla, y armó el comentario sobre los valores crudos, no sobre mi resumen: la corrección queda registrada
porque un lector futuro iba a heredar el error.)

**El esquema: la promesa no cambia, cambia el instrumento.** `ceilingBudget` sigue en **200 ms** y significa
«200 ms en la máquina de referencia» (i9-13900H). Cada corrida mide primero una **carga de calibración** —un
escaneo determinista de las 100.000 filas de `tickets` por el mismo driver y el mismo archivo, sin índice que lo
abarate (`EXPLAIN QUERY PLAN` se afirma como `SCAN tickets`, y el `COUNT(*)` se comprueba en cada muestra)— y
afirma `medido × (referencia / calibración) ≤ 200 ms`. Las sondas de microsegundos siguen absolutas: están tres o
cuatro órdenes de magnitud por debajo y normalizarlas sería ruido.

`referenceCalibrationMs = 22.6` con su procedencia escrita (máquina, núcleos, versión de Go, comando y fecha):
veinte muestras sobre diez corridas dieron mediana 22,574 ms con dispersión del 1,44%, y una segunda tanda
derivó ~2% entre tandas — un orden de magnitud por debajo del corrimiento de 1,36× que se ve en CI. En la máquina
de referencia el factor da 0,993–1,007, así que la normalización **no hace nada ahí**, que es lo que debe pasar.

Predicción para los dos runners que fallaron: el tablero de 231,7 ms necesitaba factor ≥ 1,16 y su perfil de
microsegundos sugiere 1,8–2,1 → **110–129 ms normalizados**; el board de 204,3 ms necesitaba ≥ 1,02 y sugiere
1,25–1,3 → **157–163 ms**. Los dos habrían pasado.

**Lo que la normalización no arregla, y queda escrito.** Quita la escala de la máquina, no la varianza de cada
sonda: los dos runs movieron el board un 0,81× y el tablero un 1,36× en sentido contrario, y ningún ancla modela
eso. Si una mediana **normalizada** cruza los 200 ms, es un hallazgo para reportar con los dos números —nunca un
motivo para editar `referenceCalibrationMs`. Y el factor de un runner de CI todavía no está medido: la primera
corrida de este esquema imprime `calibración de esta máquina` en cada sonda, (SNIP) y esa lectura es la medición.

**L62 — T9: F4 cierra con las dos casillas del DoD verificadas sobre el binario** (2026-12-08)

T9 no era escribir un párrafo sobre lo que F4 hizo: era probar que F4 **funciona desde cero**, en el orden
que el DoD declara —`VPS → CLI owner → login → configurar negocio`— y dejar la receta que un operador puede
seguir sin leer el código.

**Lo que la revisión de la documentación encontró no era una receta vieja: era una receta imposible.**
`docs/pairing.md` §4.6 sembraba la cuenta del dueño con un `INSERT` en `accounts` que nombraba una columna
`name` inexistente —el DDL canónico usa `display_name`— y omitía `password_hash`, sin el cual el login del
panel no puede verificar nada. Una cuenta creada así **no entra**. La sección se declaraba a sí misma
transitoria («hasta que exista el comando de bootstrap»), y el comando existía desde T3. Se reescribió con el
bootstrap real: las tres formas de invocación, la contraseña **sólo** por stdin, la salida exacta, los tres
rechazos literales, la segunda invocación para la zona horaria, y el desbloqueo del operador
`--clear-login-attempts` que este documento venía difiriendo a T9.

**La corrida.** Base temporal de `mktemp`, binario único de 25.468.722 bytes. El camino de release se verificó
entero: `pnpm --dir web build` → Astro → `go:embed` → `go build`, y el binario resultante sirve las dos
superficies en loopback (`127.0.0.1:3001` MCP, `127.0.0.1:3002` panel). Después, el flujo del DoD con sus
salidas reales:

| Paso del DoD | Evidencia de la corrida |
|---|---|
| CLI owner | `setup --create-owner … --password-stdin` → `crm-ai-business setup: cuenta Owner creada: owner@demo.local (owner, activa)`, exit 0; cuatro rechazos con exit 1 (segundo Owner, falta de `--password-stdin`, teléfono inválido, zona IANA inválida) y ninguno escribe |
| login | la pantalla `Acceso · Panel interno` aceptó el correo del bootstrap y la sesión cayó en el tablero, con su nota de que se cierra a los 30 minutos sin actividad |
| configurar negocio | `/settings/perfil` vino con el nombre que escribió el setup y guardó una sección con el aviso «listo, la operación se completó.» |
| binario único | `/`, `/workflows`, `/settings/catalogo`, `/settings/areas`, `/settings/staff`, `/settings/horarios`, `/settings/perfil`, `/settings/clientes`, `/reportes` y `/tickets/{id}` respondieron **200** autenticadas |
| reportes | la línea de contexto real: «Semanas cortadas en America/Argentina/Buenos_Aires · lectura del … · últimas 12 semanas» |

**Lo que la corrida no prueba, y queda escrito en la demo.** Los reportes se leyeron sobre un negocio **sin
tickets**: lo verificado son los tres estados vacíos y el corte de las semanas en el huso, no una tabla con
datos. De `/workflows`, catálogo, áreas, cuentas y horarios se registró ruta, 200 y título, no su contenido. Y
el panel se maneja con navegador porque el repo no tiene driver HTTP versionado: los tests de `internal/web`
son `httptest` en proceso. Nada de eso se rellenó.

**Dos hallazgos al backlog, en este mismo commit.** `ticket-detail-unknown-id-200` —un `GET /tickets/<uuid
inexistente>` responde 200 con su sentencia en vez de 404: correcto para una persona, opaco para un cliente
automático— y `f3-demo-accounts-cannot-log-in` —el seed de cuentas de la demo F3 no escribe `password_hash`,
así que quien encadene F3 con F4 va a creer que ya tiene un login.

**Y una decisión de forma, tomada leyendo el canon.** Las dos casillas del DoD en `docs/PRD.md:844-845` **no**
se marcan: ninguna fase de este PRD tiene sus casillas marcadas, y F1–F3 cerraron así. El cierre vive acá, con
su evidencia, y el DoD queda como el criterio contra el que esta línea se puede auditar.

Gate de la unidad: `gofmt` limpio, `go vet` limpio, `golangci-lint` 0 issues, `go build` OK, scan de
identificadores prohibidos `clean`, `go test -race ./...` verde, y los conteos del backlog verificados
contando filas (`Abiertos 52`, `Aceptados 39`, `Cerrados 175 = 164 Fixed + 11 Obsolete`).

**Forma de la slice.** 433 líneas autoradas en cuatro archivos, apenas sobre la guía de ~400: no se parte.
Es una sola unidad documental de cierre de fase —no hay código, no hay dos comportamientos independientes y su
valor está en que la demo y la receta del operador se lean juntas—, así que el corte de la unidad es este
commit y el receipt cubre el rango entero.
