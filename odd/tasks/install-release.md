# install-release — F6: instalación y release

Última fase del PRD (`docs/PRD.md` §7, «Fase 6: install-release», Estimación S/M): instalación
reproducible y segura por documentación, más el gate de release. Issue #228.
Documento de referencia: `docs/PRD.md` es el canon; los `S#` de abajo lo citan **verbatim**.

## Specs

**S1 — RF20, descripción** (`docs/PRD.md:622-632`)
> **Descripción**: la documentación de instalación manda la allowlist mínima de Hermes por
> plataforma (`whatsapp`, `telegram`): MCP server propio + `skills` + `clarify` + `memory` +
> `todo`; todo lo demás (`code_execution`, `terminal`, `file`, `browser`, `web`,
> `computer_use`, `delegation`, `cronjob`, `image_gen`, `tts`, `vision`, `session_search`,
> `connections`, plugins de terceros) deshabilitado, con el comando exacto, la advertencia
> de que un `disable` suelto de `code_execution` no alcanza, backup previo del
> `~/.hermes/config.yaml`, la prueba final (pedir "ejecutá `echo hola` en la terminal" →
> negarse; pedir catálogo → venir del CRM) y la obligación de re-auditar tras cada upgrade
> del runtime o re-pairing. El auditor es documentación (decisión de producto); el producto
> solo garantiza funcionamiento con esa allowlist.

**S2 — RF20, prioridad y criterio de aceptación** (`docs/PRD.md:633-637`)
> **Prioridad**: Must (F6)
> **Criterios de Aceptación**:
> - [ ] Dada una instalación con allowlist mínima aplicada, cuando se pide al bot un
>   comando de terminal, entonces responde que no tiene esa herramienta, y el catálogo
>   sigue funcionando.

**S3 — RF21, descripción** (`docs/PRD.md:640-644`)
> **Descripción**: wizard interactivo + `install.sh` pineado por versión exacta con SHA256;
> servicio user-level (systemd/launchd) sin root; uninstall con dry-run por defecto y
> preservación de datos salvo `--purge-data` con doble gate; recetas de acceso remoto al
> panel (túnel SSH / **Tailcat** — recomendada para staff sin SSH — / Caddy+HTTPS /
> Tailscale) documentadas como opt-in.

**S4 — RF21, prioridad** (`docs/PRD.md:645`)
> **Prioridad**: Must (F6)

**S5 — Fase 6, entregable installer** (`docs/PRD.md:864-865`)
> Wizard interactivo + `install.sh` pineado con SHA256 + servicio user-level + uninstall
> (dry-run por defecto).

**S6 — Fase 6, entregables de documentación** (`docs/PRD.md:866-869`)
> Documentación: instalación completa, **allowlist mínima de Hermes con comandos y prueba
> final**, recetas de acceso remoto (túnel SSH / **Tailcat** — recomendada para staff sin
> SSH — / Caddy+HTTPS / Tailscale), deployment, mantenimiento.

**S7 — Fase 6, entregable skill** (`docs/PRD.md:870-872`)
> **Skill de Hermes**: paso opcional del wizard de `install.sh` con consent explícito
> (template estático versionado del repo; igual que el viejo: consentimiento al escribir
> en el home de Hermes).

**S8 — Fase 6, entregable release** (`docs/PRD.md:873`)
> GoReleaser + checksums + smoke e2e del installer en CI (Linux y macOS).

**S9 — Fase 6, Definition of Done** (`docs/PRD.md:875-880`)
> **Definition of Done**:
> - [ ] RF20, RF21 verificados; instalación end-to-end desde cero documentada y probada en
>   CI.
> - [ ] La sección de seguridad del canal sigue el formato probado del proyecto de
>   referencia (comandos verificados, no de memoria).

**S10 — RF22, instalación por installer** (`docs/PRD.md:664-665`)
> Instalación: F1 instrucciones manuales exactas en la doc de pairing; F6 paso opcional del
> wizard de `install.sh` con consent explícito.

**S11 — RF18, bootstrap en dos pasos** (`docs/PRD.md:598-601`)
> **Descripción**: `crm-ai-business setup --create-owner` crea la cuenta Owner; junto con
> `setup --timezone` (RF10) son los dos pasos de bootstrap por terminal del producto, y el
> resto del setup se hace en el panel. Hasta F4 (panel), las fases de desarrollo usan
> fixtures documentadas.

**S12 — KPI de instalación** (`docs/PRD.md:91`)
> Tiempo de instalación end-to-end documentado (VPS limpia → demo) | — | < 30 min | F6

**S13 — Decisión del owner: política de `--purge-data`** (2026-12-10, verbatim)
> Sí, como la recomendé
>
> Política fijada: el `uninstall` sin flags quita **sólo la huella del programa** (binario +
> unidad) y reporta qué quedó, con rutas exactas. `--purge-data` borra **la DB, sus backups y
> el `.env`** con doble gate: dry-run por defecto (hace falta `--yes`) y confirmación
> interactiva leída de `/dev/tty`, imposible de satisfacer por pipe. La skill en
> `~/.hermes/skills/` **no** entra en ese flag: tiene su propio `--purge-skill` con su propio
> gate.

**S14 — Decisión del owner: macOS** (2026-12-10, verbatim)
> macOS entregable real

**S15 — Decisión del owner: pinneo** (2026-12-10, verbatim)
> Checksums de GoReleaser

**S16 — Decisión del owner: alcance de la allowlist** (2026-12-10, verbatim)
> Documentar las dos, con advertencia

## Tasks

Una línea por tarea: `ID · S# · ruta · entrega · commit`. El commit se anota al aterrizar la unidad.

- **T1 · S5,S8,S15** · inline · `scripts/install.sh` base: detección de plataforma, descarga del
  asset de release, verificación contra los checksums de GoReleaser **fail-closed** (checksum
  ausente o distinto ⇒ aborta antes de escribir), `--help`, `--dry-run`, `--version`. · commit:
  `feat(install): install.sh base con el contrato de release pinneado` · contrato de release fijado:
  asset `crm-ai-business_${VERSION}_${OS}_${ARCH}.tar.gz` + `crm-ai-business_${VERSION}_checksums.txt`
  desde `https://github.com/egkike/crm-ai-business/releases/download/v${VERSION}` (constantes del header
  del script; T10 los publica tal cual).
  · **T1b** (endurecimiento que pagó el review de T1, `review-7c157bbdc56c8652`): paga `VERSION` heredada pisada (el CRITICAL que el review marcó «refuted» por error), `R4-002` (timeouts/reintentos y fallo de transporte distinguido del status HTTP, sin `--fail`), `R3-003` (hint de PATH con `INSTALL_DIR` normalizado), `R2-sha256-tool-string` y la higiene `R2-checksums-name-ordering`/`R2-fixture-coupling` · commit: `fix(install): honor inherited VERSION, bound downloads and normalise paths`
  · **T1c** (mensajería de `download()`, los siete hallazgos no bloqueantes del review de T1b
  `review-23a82386c0a01136`): clasifica el fallo por exit de `curl` en vez de agruparlo
  (`R3-001`/`R2-download-error-class-lumping`: 6,7 «could not reach the release host» · 28 timeout con el
  valor usado · 23,26 I/O local · 35,51,58,60 TLS/certificado · 18,56 transferencia interrumpida · otro
  «curl failed with exit N», y el status HTTP queda como su propia clase); `R4-002` imprime una línea por
  intento y por espera, con el bucle de reintento en el script (un `curl` por intento, ya no `--retry`);
  `R4-003`/`R2-download-error-retry-wording` cuenta los intentos realmente hechos («4 of 4 attempts made»)
  o dice «not retried» cuando la clase no es transitoria, nunca «after N retries»; `R4-001` sube el techo
  **por intento** a 900 s con `--download-timeout <segundos>`; `R2-test-sha256-of-duplication` se deja
  como está y el header del script explica por qué la copia del test es deliberada · commit:
  `fix(install): classify download failures and make retries visible`
- **T2 · S5** · inline · `scripts/install.sh`: servicio systemd `--user` + `linger` en Linux,
  instalación idempotente de la unidad, rutas por XDG. · commit:
  `feat(install): install the user-level systemd unit on Linux` · nota: unidad en
  `${XDG_CONFIG_HOME:-$HOME/.config}/systemd/user/crm-ai-business.service` (plantilla versionada
  `scripts/crm-ai-business.service`, verificada con `systemd-analyze verify` cuando existe) y env
  en `${XDG_CONFIG_HOME:-$HOME/.config}/crm-ai-business/env` (modo 600, sólo si falta); `--no-service`
  omite el servicio y `--force` reemplaza una unidad distinta.
- **T3 · S5,S14** · writer · `scripts/install.sh`: plist `launchd` en macOS (sin root, `KeepAlive`
  equivalente al restart del systemd), instalación y descarga idempotente. · commit:
  `feat(install): install the launchd agent on macOS` · nota: plantilla versionada
  `scripts/crm-ai-business.plist` renderizada inline por el installer (mismo patrón que la unidad
  systemd, y el caso `launchd_plist_matches_the_versioned_template` diffea las dos) al agente de
  **usuario** `${HOME}/Library/LaunchAgents/com.crm-ai-business.server.plist` — nunca `/Library`,
  nunca root; `ProgramArguments` = el binario instalado, `RunAtLoad` true y `KeepAlive` con
  `SuccessfulExit` false (equivalente a `Restart=on-failure`) más `ThrottleInterval` 5 (equivalente a
  `RestartSec=5`); `StandardOutPath`/`StandardErrorPath` en `${HOME}/Library/Logs/${PROG_NAME}/`.
  **launchd no tiene `EnvironmentFile`**: el installer lee el `env` del operador
  (`${XDG_CONFIG_HOME:-$HOME/.config}/crm-ai-business/env`, el mismo archivo de T2) al instalar y lo
  vuelca como `EnvironmentVariables`, así que **cambiar el env exige re-renderizar el plist**
  —reinstalar con `--force`— porque launchd no lo relee: el header del env lo dice en macOS y el
  rechazo del plist distinto también. Carga con `launchctl bootstrap gui/$UID` y fallback a
  `launchctl load -w`; al reemplazar se hace `bootout` antes del `bootstrap` y, si ambas formas de
  carga fallan, el plist anterior se **restaura** y su job se recarga: nunca queda «servicio muerto
  y configuración perdida». Un plist idéntico no se toca **ni se recarga** salvo que el binario haya
  cambiado: como el plist no lleva versión, un upgrade que reescribe el binario en la misma ruta
  renderiza el mismo plist y `KeepAlive` no reinicia un proceso sano, así que el agente se recarga
  para tomar el binario nuevo y lo dice. La degradación de T2 aplica igual (sin `launchctl`,
  `LaunchAgents` o log dir no escribibles, o ruta no apta ⇒ binario instalado, warning con la razón y
  `--no-service`, exit 0), `--no-service` no escribe plist y `--dry-run` imprime el plan sin escribir
  ni invocar nada. Un `env` que el plist no pueda llevar entero (línea que no es asignación, clave
  repetida, carácter de control) también degrada en vez de hornear medio entorno. Probado con stubs
  de `launchctl` y `uname`: 14 casos nuevos, 53 en total, con los 39 de T1/T2 intactos.
- **T4 · S5** · inline · Wizard interactivo sobre T1–T3: detección de instalación previa, rutas,
  resumen y confirmación final; el wizard **no** crea el Owner (S11: los dos pasos de bootstrap son
  por terminal y los documenta T12).
  · commit: `feat(install): wizard interactivo con resumen y confirmación final`
  · nota: `--wizard` pregunta las **cuatro decisiones que los flags fijan** —versión, destino,
  servicio y skill opcional— por `/dev/tty` y después imprime el **plan** con versión, plataforma,
  destino, servicio, skill y la advertencia de que el bootstrap **no** corre acá, y exige un `y` final
  antes de descargar o escribir nada. **Sin terminal se niega** y nombra los flags no interactivos: el
  wizard nunca adivina una respuesta. La detección de instalación previa corre el `--version` del
  binario instalado en un entorno hermético (`read_installed_version`, el mismo probe de
  `report_existing`) y esa versión queda como default. La respuesta de la skill **fija** `SKILL_STEP`,
  así que el paso de T5 no pregunta dos veces. **S11 al pie**: el wizard no ejecuta
  `setup --create-owner` ni `setup --timezone`, sólo los nombra — un wizard que creara un Owner en
  silencio convertiría un paso de terminal en un otorgamiento de permiso invisible. Nueve casos
  nuevos, **73 en total** verdes, con proof negativo: sin el wizard en `main`, los nueve fallan.
- **T4a · F6 · regla 11** · worker (el padre queda de revisor y hace el commit) · **Barrido A: las filas del installer.** Paga
  las filas de `## Abiertos` con dueño `F6` cuyo `file:line` vive en `scripts/install.sh` o
  `scripts/install_test.sh`: requisitos declarados (`cmp`/`id`) con un caso que corre el paso del
  servicio con un PATH que sólo tiene lo declarado, bus de usuario ausente tratado como servicio
  salteado, un re-run que no arranca un servicio parado a propósito, el upgrade que **sí** reinicia
  cuando el binario cambió (contrato que T3 implementó para launchd), las dos ramas no felices de
  `loginctl`, el mensaje de `linger` que dice la consecuencia real, las aserciones `cmp` que afirman
  el snapshot antes de comparar, la advertencia propia para «instalado pero no corriendo», el
  status real de `read_env_assignments`, el comando de recuperación por plataforma y los tres casos
  de `skip` sin `script` junto con la rama de EOF en un pty. **Es prerrequisito de T11**: sin el
  skip, el smoke de macOS puede ir rojo por una herramienta de test ausente. · commit: —
- **T4b · F6 · regla 11** · inline · **Barrido B: las filas del uninstaller.** Paga las filas de
  `F6` de `scripts/uninstall.sh` y su suite: `find -print0` en la enumeración de backups, el reporte
  del DB path cuando **no** se purga (resolviendo `MCP_DB_PATH` igual que el producto), un caso por
  cada rechazo de `MCP_DB_PATH` (relativo, `trailing slash`, `?`, `#` y el guard de `/`),
  `--install-dir` vacío como error de uso, y el `--help` que enumera esos rechazos.
  · commit: `fix(install): barrido B del uninstaller y su suite sin script`
  · nota: (a) la enumeración de backups es **NUL-separada** (`find -print0` + `read -r -d ''`), así que
  un nombre con salto de línea es un path y no varios argumentos para `rm -rf`; (b) `resolve_db_path`
  corre **también sin `--purge-data`**, así que el reporte nombra la base viva y no el default, y un
  valor inválido degrada a warning porque en ese camino no se borra nada — el **fail-closed se mantiene
  donde sí se borra**; (c) los casos de pty se saltean con contabilidad de skip, y el launcher ahora
  fija `STATUS=2` antes de salir (antes devolvía 2 dejando el status anterior y los casos seguían de
  largo: defecto latente que el proof negativo destapó, medido en **20 pasan / 0 fallan / 12 se
  saltean** sin `script`); (d) un caso por cada rechazo de `MCP_DB_PATH` y el orden correcto de los
  mensajes (`/` primero, porque también «termina en slash»); (e) `--install-dir` vacío es error de uso
  en sus dos formas; (f) el `--help` enumera los cuatro rechazos. Suite del uninstaller: **25 → 32**.
- **T5 · S7,S10** · inline · Paso opcional de la skill: copia del template versionado
  (`skills/recepcionista-negocio/SKILL.md`) al home de Hermes **sólo** con consent explícito; sin
  consent no escribe nada y lo dice.
  · commit: `feat(install): paso opcional de la skill de Hermes con consent explícito`
  · nota: tres formas de decidir, ninguna implícita: `--install-skill` **es** el consent,
  `--skip-skill` no pregunta y no escribe, y sin flag el installer **pregunta por `/dev/tty`** —
  sin terminal, sin respuesta o con cualquier cosa que no sea `y`/`yes` la respuesta es **no** y el
  run lo dice, nombrando `--install-skill`. El template va **embebido** en `install.sh` con heredoc
  **entrecomillado** (`<<'SKILL_TEMPLATE_EOF'`), porque el archivo se baja y se ejecuta solo y no
  puede leer el repositorio: es el mismo patrón que `render_unit` y `render_plist`, y el caso
  `install_skill_flag_writes_the_versioned_template` diffea el archivo instalado contra
  `skills/recepcionista-negocio/SKILL.md` para que la copia no derive. Idempotente como la unidad y
  el plist (idéntico ⇒ no se toca), y un archivo que el operador editó **nunca** se pisa sin
  `--force` (ese camino es un rechazo, no un warning). El paso escribe **exactamente un archivo**
  y no toca el resto del home de Hermes. `--dry-run` imprime el plan del paso (pregunta, escritura o
  `--skip-skill`) sin crear el directorio ni preguntar. Diez casos nuevos, **64 en total** verdes.
- **T6 · S3,S13** · inline · `scripts/uninstall.sh`: dry-run por defecto, `--yes`, `--purge-data`
  con doble gate por `/dev/tty`, `--purge-skill` separado; reporta siempre lo que deja.
  · commit: `feat(install): uninstall con doble gate para los datos y purga de skill aparte`
  · nota: ruta **inline** y no `writer`: es una sola unidad de comportamiento (aunque sean dos
  archivos), y la exploración del harness sí se delegó a un explorer. Contrato implementado sobre
  la política de S13: **sin flags se va sólo la huella del programa** (binario + unidad systemd o
  agente launchd, más los logs del agente en macOS) y el run **reporta lo que deja con ruta
  exacta**; `--purge-data` borra DB, sidecars `-wal`/`-shm`, los backups que viven **dentro** del
  directorio de datos del producto y el `.env`; `--purge-skill` es un flag aparte, con su propio
  gate, para `~/.hermes/skills/recepcionista-negocio`. **Los dos gates se evalúan antes de tocar
  un byte**: una confirmación rechazada (sin `/dev/tty`, sin respuesta, o cualquier cosa que no sea
  `yes`) cancela el run entero, así que no existe el estado «desinstalado a medias». El gate lee de
  `/dev/tty` y **nunca de stdin**, que es lo que hace que `echo yes | uninstall.sh --yes
  --purge-data` no pueda borrar nada; el suite lo pina con un pty real y con `setsid`, no con un
  override de archivo (un override de un gate de seguridad en producción es una puerta trasera).
  `MCP_DB_PATH` se resuelve como lo resuelve el producto (`internal/db/open.go`): relativo, con
  `?`/`#` o terminado en `/` ⇒ rechazo y **nada** se borra. Deliberadamente **no** se apaga linger
  (`loginctl enable-linger` es host-wide y otros servicios de usuario pueden depender de él: se
  reporta con el comando para deshacerlo) y **no** se cazan backups fuera del directorio de datos
  (se reportan como dejados). Degradación heredada de T2/T3: `systemctl`/`launchctl` ausente o
  fallando es **un warning con la razón**, el archivo se borra igual y sale 0. 25 casos, 25 verdes
  (RED observado contra un esqueleto: 3/22).
- **T7 · S1,S2,S16** · writer · Documentación de la allowlist por plataforma (`telegram` y
  `whatsapp` con la advertencia del inyector): backup de `~/.hermes/config.yaml`, comandos
  exactos, por qué un `disable` suelto de `code_execution` no alcanza, prueba final y re-auditoría
  tras upgrade o re-pairing; extiende `docs/pairing.md:172-206`.
  · commit: `docs(install): allowlist de Hermes por plataforma, verificada contra el runtime`
  · nota: la sección **§6 de `docs/pairing.md` pasó a ser la canónica para las dos plataformas** y
  §4.5 quedó como la receta corta que la referencia. Todo lo que afirma está **verificado contra
  Hermes v1.0.2 (2026.9.24) en la VM del owner** —`hermes tools --help`, `hermes tools disable
  --help` y `hermes tools list --platform telegram|whatsapp`—, no inferido. Tres hallazgos que la
  documentación anterior tenía mal o no cubría: (1) **`--platform` existe y su default es `cli`**,
  así que la receta vieja —`hermes tools disable terminal`, sin flag— restringía el CLI local y
  **no** el canal, que es justo el error que deja el canal abierto con la sensación de haberlo
  cerrado; (2) la lista de built-ins **cambió** con el runtime (`video`, `video_gen`, `x_search`,
  `stt`, `kanban`, `context_engine` no estaban), así que el paso que manda es `list` y deshabilitar
  todo lo que esté `enabled` fuera de la allowlist, no los nombres de la página; (3) `hermes tools
  list` imprime una sección **Plugin toolsets** (`a2a`, `homeassistant`, `mobile_device`) que la
  allowlist de built-ins no cierra — en la VM verificada `mobile_device` estaba **habilitado en las
  dos plataformas**.
- **T8 · S3,S6** · writer · Recetas de acceso remoto consolidadas (túnel SSH / Tailcat / Caddy+HTTPS
  / Tailscale) como opt-in, con sus invariantes (`--allow` de Tailcat, canal privado, panel nunca
  público); absorbe `docs/remote-access-tailcat.md`. · commit: `docs(install): recetas de acceso remoto consolidadas y opt-in`
- **T9 · S3** · inline · Tope de body del panel cuando las recetas lo dejan detrás de un proxy:
  paga `R3-panel-body-size-unbounded` con su test. · commit: `fix(panel): tope explícito de body en el panel`
- **T10 · S8,S15** · writer · GoReleaser (`.goreleaser.yml`) con checksums SHA256 y workflow de
  release sobre tag. · commit: `feat(release): GoReleaser con checksums SHA256 y workflow de release`
- **T11 · S8,S14** · writer · Smoke e2e del installer en CI con matriz Linux + macOS: instala,
  arranca el servicio, responde el panel, desinstala limpio.
  · commit: `feat(release): smoke e2e del installer contra el release publicado`
- **T12 · S6,S11,S12** · writer · `docs/installation.md` end-to-end (VPS limpia → demo, < 30 min),
  deployment y mantenimiento, bootstrap en dos pasos; actualiza `README.md:21-22` y `:79`.
  Paga `f3-demo-accounts-cannot-log-in` y la receta del operador de `R4-001`. · commit: —
- **T13 · S9** · inline · Barrido de cierre de fase (regla 11): cada fila con dueño `F6` pagada o
  re-dueñada con la razón escrita; `verify-backlog.sh` y su self-test verdes; DoD de S9 corrido
  sobre el binario único. · commit: —
- **T14 · S3** · inline · Límites del transporte MCP, **antes de T8**: `MaxRequestBodyBytes`
  explícito y pineado por test (hoy el tope de 4 MiB es un default heredado del SDK, no una
  decisión nuestra), y cotas de tiempo en `newServer` (`ReadTimeout` + `IdleTimeout`, con
  `WriteTimeout` decidido y documentado en vez de copiado a ciegas). Paga `R3-mcp-body-cap-inherited`
  y `R3-mcp-no-time-bounds`. · commit: `fix(mcp): límites explícitos del transporte MCP`
- **T15 · S8,S15** · inline · **Guard del embed y del contrato de nombres, antes del tag RC**: el
  `web build` del workflow verifica que `web/dist` trajo assets y falla ruidoso si no; un chequeo
  impide que un `goreleaser` corrido a mano compile con sólo `.gitkeep`; y un test compara las
  plantillas de `.goreleaser.yml` con las constantes de `scripts/install.sh`. Paga
  `R1-asset-name-contract-coupling`, `R3-001` y `R3-002` del review de T10.
  · commit: `feat(release): guard del embed del panel y del contrato de nombres`

## Deuda del backlog en esta fase

- Pagan acá: `R3-panel-body-size-unbounded` (T9), `f3-demo-accounts-cannot-log-in` (T12) y la parte
  de documentación de `R4-001` (T12).
- **Registradas por T6** (regla 11, no pagadas): las seis filas de los ocho advisories del review de
  T3 (`review-68f5b519b090f25b`) — `Abiertos` pasa de 53 a 59 con dueño `F6`. T6 no paga ninguna:
  son del paso del servicio y del suite de instalación, no del uninstaller nuevo.
- **Registradas por T5** (regla 11, no pagadas): las seis filas de los advisories del review de T6
  (`review-fb00dc92fade564e`) — `Abiertos` pasa de 59 a 65 con dueño `F6`. Las seis son del
  desinstalador, no del paso de skill: T5 no paga ninguna.
- **Registradas por T4** (regla 11, no pagadas): las cuatro filas de los advisories del review de T5
  (`review-eca9a1d1b4843d02`) — `Abiertos` pasa de 65 a 69 con dueño `F6`. Tres son del launcher por
  pty y una del acoplamiento del template; dos de ellas se pagan juntas con el `R3-001` del review
  de T6 porque son el mismo hecho visto desde el otro suite.
- **Secuencia fijada por el owner (2026-12-10)**: T10 GoReleaser **no espera** al barrido post-F6 —
  no publica nada (no hay tags y el workflow se dispara con un tag, que es decisión del owner). Las
  filas de `F6` se pagan en T4a/T4b **antes de T10**; de las 38 del `Segundo barrido post-F6` sólo
  aterrizan antes de T12 las que cambian texto o comportamiento que la documentación cita; el resto,
  la Migración 13 y las decisiones de producto quedan en su fase.
- **El smoke de T11 necesita un artefacto publicado** (2026-12-10): `scripts/install.sh` arma la URL
  desde `RELEASE_BASE_URL` (`:122`), así que el e2e no puede correr contra un release inexistente.
  Decisión del owner: se corre contra un **tag RC pre-release** (`v1.0.0-rc.1`), que ensaya el
  contrato real de GoReleaser —nombres de asset, `_checksums.txt`, binario en la raíz del tar— sin
  consumir el `1.0.0`. Se descartó un seam `--release-base`: probaría un release simulado justo
  donde T10 tiene el riesgo, y agregaría una perilla capaz de apuntar el installer a otro host.
  Secuencia: **T10 → tag RC → T11 verde en Linux y macOS → T12 docs → `1.0.0` cuando el owner lo
  decida.** La lógica del installer, mientras tanto, ya está cubierta sin ningún tag por los 73
  casos del suite, que stubbean `curl` y usan fixtures locales.
- No entra: `password-reset-flow-missing` — decisión de producto abierta; el wizard no inventa un
  flujo de reseteo.
- Al cerrar la fase (T13) ninguna fila puede quedar escrita contra `F6` sin pagar: la regla 11
  prohíbe cerrar una fase con deuda propia sin disposición escrita.

## Log

- **L1** — Pedido del owner (verbatim): «Dale con F6... luz verde».
- **L2** — Corrección del owner (verbatim): «Tuviste en cuenta los pendientes del backlog que deben
  entrar en esta F6 y los que debemos cerrar al terminar la fase?». Consecuencia: la deuda de la
  fase se nombra en `## Deuda del backlog en esta fase` y la de T13, y ninguna fila del ledger tenía
  dueño `F6` antes de este documento (`grep '\*\*F6\*\*'` → 0 coincidencias).
- **L3** — Decisión S13 (`--purge-data`): el owner pidió recomendación («tu pregunta se refiere a
  qué borrar o a qué preservar? necesito recomendación») y aceptó la política propuesta.
- **L4** — Decisión S14 (macOS): «macOS entregable real».
- **L5** — Decisión S16 (allowlist): «Documentar las dos, con advertencia».
- **L6** — Decisión S15 (pinneo): «Checksums de GoReleaser».
- **L7** — Estado inicial verificado: `scripts/` no existía, no había `.goreleaser*` ni workflow de
  release, `docs/pairing.md` sólo documentaba la allowlist de `telegram` (`:172-206`) y no había
  `launchd`/macOS en ningún doc. `README.md:21-22` decía «No installers yet — those land with F6».
- **L8** — T3 entregado (S5 en su mitad macOS, S14 «macOS entregable real»). Decisiones que el
  documento no tenía escritas y quedaron tomadas acá: (a) el plist se renderiza **inline** desde una
  plantilla versionada, como la unidad systemd, porque el installer es de archivo único; (b) la
  plantilla escribe el home como `__HOME__` y el caso de test sustituye **sólo** el placeholder que
  abre un path, porque launchd no tiene el `%h` de systemd y un archivo versionado no puede llevar un
  home real; (c) el `env` se **hornea** en el plist y por eso el re-render exige `--force`, que es la
  contracara documentada de que launchd no tenga `EnvironmentFile`; (d) un único carácter que un
  plist no puede llevar (un carácter de control) se trata como las rutas no aptas de systemd —servicio
  saltado con la razón, exit 0— y no como un fallo de instalación; (e) el header del `env` ahora es
  por plataforma: en macOS dice que hay que reinstalar, no que haya que reiniciar un `systemctl` que
  no existe. Los once advisories del review de T2 (`review-67df0536dbc77f70`) se registran en
  `odd/tasks/backlog.md` **dentro de este mismo commit** (regla 11) y ninguno se paga acá: los dos que
  ya estaban arreglados pasan a `Fixed` con el caso que los prueba, y los seis del paso de servicio
  de T2 quedan abiertos con dueño `F6`.
- **L9** — Corrección del review de T3 (`review-c94e5aef2a84e6ce`, `correction_required`), acotada a
  sus dos hallazgos CRÍTICOS: `R4-001` —un reemplazo forzado hacía `bootout` **después** de que
  `write_plist` ya hubiera sobrescrito el plist, así que un `bootstrap` y un `load -w` fallidos
  morían con exit 1 dejando el servicio muerto y la configuración perdida— ahora copia el plist
  anterior antes de sobrescribirlo, y si la carga falla lo restaura, recarga su job, nombra la razón
  con `--no-service` y sale 0; `R4-002` —un rerun con plist idéntico volvía antes de cualquier
  recarga, así que tras un upgrade el agente seguía sirviendo el binario viejo— ahora recarga cuando
  el binario cambió y no toca nada cuando tampoco cambió. Los otros nueve advisories del review
  quedan para el ledger (`F6`) en el próximo unit.
- **L10** — T6 (uninstall) entregado. `scripts/uninstall.sh` + `scripts/uninstall_test.sh` con
  **25 casos verdes** (RED observado antes del GREEN contra un esqueleto que sólo parseaba flags:
  3 verdes / 22 rojos). El contrato de S13 quedó con estas decisiones explícitas, todas pineadas por
  un caso: (a) **dry-run es el default** y no toca ni crea nada (`find` antes/después idéntico);
  (b) los gates de `--purge-data` y `--purge-skill` corren **antes** de cualquier borrado, así que
  una negativa deja el host como estaba; (c) el gate lee `/dev/tty`, nunca stdin — probado con un
  pty real (`script`) en tres formas (sin respuesta, respuesta distinta de `yes`, `yes`) y con
  `setsid` para el caso del pipe; (d) `MCP_DB_PATH` se resuelve como en `internal/db/open.go` y un
  valor relativo o con `?`/`#` **aborta sin borrar nada**; (e) los backups que el flag borra son los
  del directorio de datos del producto, y uno guardado en otro lado se reporta como dejado;
  (f) **linger no se apaga** y se explica por qué, con el comando para deshacerlo; (g) la
  degradación del servicio es la de T2/T3 (`systemctl`/`launchctl` ausente o fallando ⇒ warning con
  la razón, archivo borrado, exit 0), y el caso «herramienta ausente» corre con un PATH hermético de
  symlinks, nunca con el `/usr/bin` del host. Registradas en el ledger las **seis filas de los ocho
  advisories del review de T3** (`review-68f5b519b090f25b`) con dueño `F6`; `verify-backlog.sh`
  exit 0 y self-test 16/16 con los conteos `Abiertos 59` · `Aceptados 50` · `Cerrados 221`.
  Pendiente de esta unidad, declarado: el header de `scripts/install.sh` todavía dice que el
  uninstall y el paso de skill están fuera de alcance (`:9`) — se corrige cuando T5 entre, para no
  crear un delta de docs sobre un commit ya revisado.
- **L11** — T5 (paso opcional de la skill) entregado. `install.sh` gana el step con consent
  explícito y `install_test.sh` pasa de 54 a **64 casos**, todos verdes. Decisiones que quedaron
  fijadas: (a) el consent es **explícito y por tres vías** — `--install-skill` lo da, `--skip-skill`
  lo niega sin preguntar, y sin flag se **pregunta por `/dev/tty`** con default NO, así que un pipe
  o una corrida sin terminal nunca escriben en el home de Hermes; (b) el template va embebido con
  heredoc **entrecomillado** para que sus backticks y `$` no se expandan, y un caso diffea el
  archivo instalado contra `skills/recepcionista-negocio/SKILL.md` (la plantilla de registro), así
  que la copia no puede derivar en silencio; (c) un SKILL.md que el operador editó es un **rechazo**
  que nombra `--force`, nunca un reemplazo silencioso; (d) el paso escribe **un solo archivo** y no
  toca nada más del home de Hermes; (e) `--dry-run` no pregunta ni crea el directorio. El header de
  `install.sh` dejó de decir que el uninstall y el paso de skill están fuera de alcance (era deuda
  declarada en L10): ahora nombra T5 adentro y al uninstaller en su propio script. Registradas las
  **seis filas** de los advisories del review de T6 (`review-fb00dc92fade564e`) con dueño `F6`;
  `verify-backlog.sh` exit 0 y self-test 16/16 con `Abiertos 65` · `Aceptados 50` · `Cerrados 221`.
  Nota de proceso: al insertar el heredoc de 124 líneas se rompió una asignación (`SKILL_PATH="`) y
  `bash -n` lo cazó antes que nada — el chequeo de sintaxis no es ceremonia.
- **L12** — T4 (wizard interactivo) entregado: `install.sh --wizard` + 9 casos, **73** en total.
  Decisiones: (a) pregunta por `/dev/tty` las cuatro decisiones que los flags fijan y **sin terminal
  se niega** nombrando los flags no interactivos; (b) la detección de instalación previa usa el probe
  hermético de `read_installed_version` y deja esa versión como default; (c) la respuesta de la skill
  **fija** `SKILL_STEP`, así que T5 no pregunta dos veces; (d) el plan se imprime completo antes del
  último `y`, y una negativa sale 0 sin tocar nada; (e) **S11 al pie**: el wizard no crea el Owner ni
  fija la zona horaria, sólo nombra los dos comandos. Proof negativo registrado: sin el wizard en
  `main`, los nueve casos nuevos fallan (64/9), el mismo patrón que se usó para el diagnóstico de
  `/dev/tty` en T6. Registradas las **cuatro filas** de los advisories del review de T5 con dueño
  `F6`; `verify-backlog.sh` exit 0 con `Abiertos 69`.
- **L13** — T4a (barrido A del installer) entregado: **16 filas de `F6` pagadas** más los **cinco
  advisories del review de T4** pagados en el mismo ciclo, porque el barrido los cubría. `Abiertos`
  69 → **53**; `Cerrados` 242 = 231 Fixed + 11 Obsolete; `verify-backlog.sh` exit 0 y self-test 16/16.
  Suite de instalación **73 → 84 casos**, uninstaller 25/25 intacto, shellcheck limpio, scan limpio.
  Decisiones que quedaron fijadas en código: (a) el paso del servicio **sólo usa herramientas
  declaradas** en el header y en `Requires:`, y un caso lo corre con un PATH que únicamente tiene lo
  declarado; (b) una negativa de `systemctl --user` (host sin bus de usuario) **degrada** como una
  herramienta ausente; eso **invirtió el contrato** de un caso viejo (`case_systemctl_failure_is_reported`
  afirmaba el defecto), así que se reemplazó en vez de debilitarlo; (c) un servicio habilitado pero
  **parado a propósito** se reporta con el comando para levantarlo y **no** se arranca — el caso niega
  `enable --now`, `daemon-reload` y `restart`; (d) cuando la corrida reescribió el binario el servicio
  **sí** se recarga: era el contrato que T3 ya tenía para launchd; (e) el mensaje de `linger`
  rechazado dice la consecuencia real (muere al logout) y el comando que lo arregla; (f) la copia del
  agente anterior se **preserva** en `${PLIST_NAME}.previous` fuera del trap, porque el trap la
  borraba justo cuando el operador la necesitaba; (g) `read_env_assignments` devuelve status y sus
  tres callers lo leen; (h) los casos de pty **se saltean** sin `script` utilizable — **medido por el
  padre con un `script` que falla en PATH: 71 pasan, 0 fallan, 13 se saltean**, que es el prerrequisito
  del smoke de macOS de T11. Pruebas de que cada caso muerde: el worker hizo **13 proofs negativos**
  revirtiendo cada arreglo y restaurándolo byte a byte; el padre repitió el del skip y el de la
  inversión de contrato. Nota de proceso: el primer conteo del ledger dio 70 filas en `Abiertos`
  porque contaba la fila de encabezado de la tabla; `verify-backlog.sh` lo cazó con `heading-count`
- **L14** — T4a, segundo asalto: el review del barrido (`review-f083e389fd4dca3c`, tier high, cuatro
  lenses + refuter) encontró un **CRITICAL** que era mío. El guard de R3-003 trataba *todo* servicio
  habilitado-no-activo como «parado a propósito», así que un servicio que **crasheó** o tocó su start
  limit (`is-active` informa `failed`, `is-enabled` sigue `enabled`) quedaba muerto y el mensaje
  culpaba al operador; el baseline lo recuperaba con `enable --now`. Corrección acotada (60 líneas de
  diff, plan declarado antes del edit): `systemd_unit_state` lee la **palabra** de `is-active` y el
  guard distingue `failed`/`deactivating` (recupera con `systemctl --user start` y lo dice) de
  `inactive` (respeta la decisión), con el caso `failed_service_is_started_again` y su proof negativo.
  La validación dirigida aprobó y el recibo quedó **quemado**. Ese mismo review dejó **siete
  advisories**, y **dos eran regresiones de comportamiento del barrido**: los re-run dejaban de
  reintentar `linger` (el servicio se moría al logout sin aviso) y un `restart` sobre una unidad
  deshabilitada la arrancaba **sin habilitarla** (servía hasta el reboot y después nada). Se pagaron
  en este delta con tres casos nuevos (`linger_is_retried_on_a_rerun`,
  `disabled_unit_is_enabled_when_the_binary_changed`, `enable_refusal_does_not_advise_no_service`), más
  el vocabulario de dos rechazos que seguían diciendo «service skipped» sobre un servicio instalado y
  los dos hallazgos de legibilidad. Suite: **73 → 88** casos. Lección: **un barrido de deuda es tan
  capaz de introducir una regresión como la unidad que lo motivó** — invertir un contrato exige
  recorrer «qué pasa si esto falla» en la rama nueva, el atajo que se tomó acá.
- **L15** — T4b (barrido B del uninstaller) entregado: las **seis filas** de `F6` del desinstalador
  pagadas y los **dos advisories del delta de T4a** registrados (quedan para el instalador, dueño
  `F6`). `Abiertos` 53 → **49**; `Cerrados 255 = 244 Fixed + 11 Obsolete`; `verify-backlog.sh` exit 0.
  Suite del uninstaller **25 → 32** casos, instalador 88/88 intacto, shellcheck limpio. Dos hallazgos
  propios del barrido: el **orden de los rechazos** de `MCP_DB_PATH` importaba (`/` también «termina en
  slash», así que el guard del root va primero) y el launcher por pty **devolvía 2 sin fijar `STATUS`**,
  de modo que los casos leían el status de la corrida anterior y seguían de largo: el proof negativo
  (con un `script` que falla en PATH) lo destapó en 11 fallos y después del arreglo quedaron **20
  pasan / 0 fallan / 12 se saltean**. Regla que se confirma: **un proof negativo no es ceremonia** —
  sin él, el skip se habría reportado como verde.
- **L17** — T7 (allowlist por plataforma) entregado. §6 de `docs/pairing.md` es la canónica para
  `telegram` y `whatsapp`; §4.5 quedó como receta corta que la referencia. **Todo verificado en la VM
  del owner contra Hermes v1.0.2**, incluidos los `--help` de `tools`, `tools list` y `tools
  disable`: el default de `--platform` es **`cli`**, los built-ins cambiaron de nombre y `list`
  imprime una sección de **Plugin toolsets** que la doc no miraba. La doc vieja enseñaba `hermes tools
  disable terminal` sin flag: eso restringe el CLI, no el canal — un operador quedaba con el canal
  abierto creyendo haberlo cerrado. En el mismo commit se pagaron los **cuatro advisories** que
  quedaban de los barridos. Ledger: `Abiertos 47`, con **sólo dos filas de dueño `F6`**, las dos de
  documentación que paga T12. Nota de proceso: la primera versión de §6.2 se escribió con los
  comandos **inventados por analogía** y hubo que reescribir la sección entera después de leer el
  `--help` real; sin la VM, el repo habría documentado un flag que no existe.
- **L18** — Protocolo de prueba del canal de WhatsApp con dos números (§2.1 de `docs/pairing.md`), a
  decisión del owner antes de la pausa: el negocio se parea con `<NUMERO_NEGOCIO>` y el cliente
  escribe desde `<NUMERO_CLIENTE>`. Siete pasos con el orden explícito y **un criterio de
  aceptación único**: el `X-Caller-Id` que llega al servidor tiene que ser el del cliente. Los
  otros tres indicios —catálogo del CRM, negativa a ejecutar la terminal, registro que funciona—
  son consistentes **también** con el header estático del §4, así que no demuestran el seam. Si el
  `X-Caller-Id` es el del dueño, se corta: no es un canal de clientes, es una escalada de
  privilegios. El protocolo declara además qué **no** prueba (roles en el canal y aislamiento entre
  muchos clientes concurrentes), la regla de PII (los dos números enmascarados a los últimos 4 y
  nunca commiteados: el scan de identidades los rechaza) y el teardown con re-auditoría de la
  allowlist al reconectar (§6.7), porque el re-pairing repone los defaults.
- **L16** — T4b, segundo asalto: el review del barrido (`review-1c148ef70e7b13fd`) encontró un **bug de
  portabilidad** que el barrido había introducido: la enumeración NUL usaba `sort -z`, que es
  GNU-only, así que en macOS —plataforma que S14 hace entregable real— la lista salía **vacía** y
  `--purge-data` no borraba ni un backup **reportando éxito**. Se eliminó `sort -z` (orden cosmético) y
  el caso nuevo `backup_with_a_newline_in_its_name_is_purged_intact` lo pinea: **se probó contra el
  listado newline-delimited y falla**. El caso además hubo que reescribirlo dos veces: primero vivía
  dentro de `backups/`, donde la purga del **directorio** tapaba el fallo de la enumeración por
  archivo (pasaba con el código roto — el test que no puede fallar), y después con un nombre que no
  matcheaba el glob `<db>*.bak`. Los otros dos advisories: el centinela de skip pasó a 97 para no
  confundirse con el exit 2 de `usage_error`, y quedó una sola inicialización de `TESTS_SKIPPED`.
  antes del commit.
  **Slice**: una sola unidad de 1.418 líneas autoradas en un commit (código, suite, filas del ledger
  y este log juntos), el mismo orden de magnitud que T3 (~1.350) y bien por debajo del presupuesto
  de lens del nativo (~3.2k). Se entrega como un PR único: partir el suite del script que prueba
  dejaría dos candidatas que no se sostienen solas.
- **L19** — Unidad de toolchain (issue #249, antes de T10): `go.mod:3` pasa de `go 1.27.4` a `go
  1.27.5`. La razón no es cosmética: `.github/workflows/ci.yml:39` usa `go-version-file: go.mod`,
  así que el mínimo declarado **es** el toolchain con el que se compila el binario publicado — con
  1.27.4 el RC y el `1.0.0` habrían salido de una versión donde nada se midió. Costo declarado y
  aceptado: quien compile desde fuentes necesita 1.27.5. En la misma unidad se cierra `R3-003`
  (`review-15ebf00d81654095`, que estaba en `## Aceptados` como *Monitor*): el pin ya no es una
  dependencia a vigilar sino el toolchain verificado. No se toca el comentario de la máquina de
  referencia (`internal/db/volume_test.go:105`) ni el Log L2 de `core-mcp.md`: declaran el entorno
  donde se declaró el techo de performance, no el toolchain vigente.
- **L20** — T9 (tope de body del panel) entregado: el panel acota el cuerpo en
  `(*Handler).ServeHTTP` (`internal/web/middleware.go`), el único punto que todo request atraviesa y
  el que hace cierta la frase «un handler que se acota solo no necesita ayuda del composition
  root». Un `Content-Length` declarado por encima de `MaxPanelBodyBytes` (1 MiB) se rechaza con
  **413** y la sentencia española del panel (`h.renderError`, el mismo helper de los otros 4xx)
  **antes de leer un byte**; cualquier otro cuerpo —chunked, o con la longitud mentida— queda
  truncado por `http.MaxBytesReader`, a lo sumo un byte más allá del tope. El 413 se decide
  explícitamente en vez de dejarlo a los efectos de `http.MaxBytesHandler`: así la respuesta no
  depende de lo que el mux habría hecho con el request. Un `HEAD` queda por encima del tope a
  propósito — no lleva cuerpo y tiene que responder igual que su `GET`.
  Paga `R3-panel-body-size-unbounded`, que estaba re-dueñada a `Segundo barrido post-F6` con una
  condición que la regla 11 prohíbe («la unidad que exponga el panel detrás de un gateway o
  proxy»); esa condición se cumplió cuando el owner declaró la VM dedicada y el panel detrás de
  proxy, y el fix anotado era literalmente `http.MaxBytesReader` en el mux. En el mismo commit se
  registra el advisory `R3-001` (`review-abf22b229ccdb7bb`) del review de #250. Ledger:
  `Abiertos 46`, `Aceptados 49`, `Cerrados 265 = 254 Fixed + 11 Obsolete`.
- **L21** — Unidad de deps (issue #253): `go-sdk` v1.7.0 → v1.9.1, y **cero cambios de código o de
  tests**. `go build` compiló sin tocar nada y el suite entero quedó verde (2583 aserciones, 0
  fallas, 0 skips): no hubo una sola aserción que mover. Los tres cambios de contrato que las notas
  de release anunciaban quedaron inertes por construcción, cada uno con su razón **medida**: el
  `-32603` para errores sin código no aplica porque `internal/mcp/errors.go:115` lo fija él mismo;
  el `StructuredContent` en `json.Number` no es observable porque toda deserialización de los tests
  va a structs tipados; y el `-32022` del handler está gateado por `_meta.protocolVersion`, que
  ninguna request del producto lleva — el 400 en texto plano sigue verde sin cambios
  (`internal/mcp/handler_test.go:155-190`). `go.sum` cambió sólo el par de hashes del SDK, y el
  hash de `v1.9.1/go.mod` es idéntico al de `v1.7.0/go.mod`: los requisitos propios del SDK no se
  movieron, así que no arrastró ningún indirecto.
  **Decisión del owner en el mismo ciclo**: nace **T14 · límites del transporte MCP**, antes de T8,
  con el tope explícito y pineado más cotas de tiempo en `newServer`. La corrección de un informe
  previo quedó registrada en la fila correspondiente: el SDK **sí** acota `/mcp` desde v1.7.0
  (4 MiB por defecto); lo que falta no es el tope sino su autoría y sus cotas de tiempo. Ledger:
  `Abiertos 48`, `Aceptados 52`, `Cerrados 265 = 254 Fixed + 11 Obsolete`.
- **L22** — T14 (límites del transporte MCP) entregado, antes de T8 como se decidió. Los dos bordes
  quedan **nuestros**: `internal/mcp.MaxRequestBodyBytes` (4 MiB) se pasa explícito a las options
  —el valor es el default del SDK a propósito, porque lo que faltaba era la autoría del número, no
  otro número— y `newServer` fija `ReadTimeout` 30 s e `IdleTimeout` 120 s y declara `WriteTimeout`
  sin fijar **con la razón escrita**: un `tools/call` lento no se corta como una página del panel.
  Paga las dos filas del barrido y el advisory `R3-001` del review de #253.
  **Corrección de un dato mío**: el handoff de la unidad le dijo al writer que `2026-07-28` era una
  versión no soportada, y en go-sdk v1.9.1 **sí** lo está (`shared.go:59-65`). El writer frenó en
  vez de acomodar el test al dato falso, y la aserción quedó pineada con `2027-01-01`. El comentario
  del test deja escritos los dos bordes que costó medir: la forma `-32022` sólo aparece para una
  versión desconocida que ordene **≥** 2026-07-28 (una menor la rechaza `validateProtocolVersion`
  antes de despachar, en texto plano), y una `_meta` sin los headers que la acompañan responde
  `-32020 CodeHeaderMismatch`. Ledger: `Abiertos 46`, `Aceptados 52`,
  `Cerrados 268 = 257 Fixed + 11 Obsolete`.
- **L23** — T8 (recetas de acceso remoto) entregado como **documentación con prerequisitos
  medidos**, a decisión del owner. El documento canónico es `docs/remote-access.md` (cuatro recetas
  más Funnel declarado *no recomendado*) y absorbe y elimina `docs/remote-access-tailcat.md`. La
  verificación de punta a punta **no se hizo, y el documento lo dice receta por receta**: el túnel
  SSH choca con `AllowTcpForwarding no` (medido: *administratively prohibited*), Tailscale Serve con
  `Serve` no habilitado en el tailnet más `Access denied: serve config denied` —con sus dos remedios
  en el mensaje—, y Caddy ni está instalado. Lo que sí quedó medido y escrito: las dos formas de
  falla de `serve` (incluido que **cuelga** en vez de fallar cuando Serve está deshabilitado), el
  listener efímero de `tailscaled` en la IP del tailnet que un lector puede confundir con el panel
  —un falso positivo que cometí y que el documento ahora evita— y la regla de verificar por puerto y
  proceso en vez de por ausencia de listeners. Se corrige en el mismo commit la cita colgada que el
  borrado dejaba en `odd/tasks/internal-panel.md`. Ledger: `Abiertos 46`, `Aceptados 55`,
  `Cerrados 268 = 257 Fixed + 11 Obsolete`, con los tres advisories del review de T14 pagados acá.
  **Slice**: 718 líneas autoradas en un commit, por encima del presupuesto de ~400, porque un
  documento canónico no se parte a la mitad sin dejar media receta; se entrega como un PR único.
  **Readback estructural** (assess `passive` / `non_executable_only`: el readback del padre es la
  verificación completa): las cuatro recetas tienen invariantes, verificación y reversión; en la de
  Tailcat los pasos son los tres `### Paso N` y el «cuándo» es `### Qué es y por qué esta receta`,
  nombres conservados del documento absorbido para no perder su trazabilidad. Fences balanceados,
  sólo placeholders, sin IPs reales ni puertos efímeros, y el scan de identificadores en verde.
- **L24** — T10 (release) entregado: `.goreleaser.yml` (schema v2) y `.github/workflows/release.yml`
  disparado por tag `v*`, más `/dist/` en `.gitignore`. El nombre de los assets **no es una
  elección**: reproduce `ASSET_NAME`/`CHECKSUMS_NAME`/`RELEASE_BASE_URL` de `scripts/install.sh:445-449`
  y las cuatro plataformas de `:125`, y el encabezado del config lo dice para que un rename futuro
  se lea como ruptura de contrato. El workflow replica el cableado `web → webdist` de
  `ci.yml:74-89` **antes** de compilar —saltearlo publicaría un binario sin panel y todos los
  checks quedarían verdes— y corre `go vet` + `go test -race` antes de publicar, por decisión del
  owner.
  **Verificación real**: `goreleaser check` limpio y un `--snapshot` con `GORELEASER_CURRENT_TAG=v9.9.9`
  que produjo los cuatro archives y el checksums; `sha256sum -c` validó los cuatro, y el binario
  extraído del `linux/amd64` tiene el panel adentro (`/login` ×7 y los `webdist/*` embebidos).
  **Corrección de mi expectativa, no del config**: `--snapshot` sustituye `.Version` por
  `<ver>-SNAPSHOT-<sha>`, así que un snapshot **no puede** llamarse `crm-ai-business_9.9.9_*`; los
  templates renderizaron bien y en el release `.Version` es el tag sin `v`. No se agregó
  `snapshot.version_template` a propósito: hacer que un artefacto de prueba sea indistinguible de
  uno publicado es un riesgo de silencio, no una mejora.
  **Slice**: dos archivos nuevos y tres líneas de `.gitignore` en un commit.
- **L25** — Cierre de la sesión del 2026-12-12 con la fase a un paso del tag. T10 entregada
  (`d88c4aa`): GoReleaser + workflow de release, verificado con un snapshot que produjo los cuatro
  archives, un checksums validado por `sha256sum -c` y el binario con el panel embebido. Su review
  (`risk` + `reliability`, tier **high** porque el assess marcó `shell_source`) dejó **tres
  advisories con un mismo dueño**, y se abren acá porque el tag publica un artefacto real que T11 va
  a instalar: **T15**, antes del RC, con el guard del embed —que `web/dist` no salga vacío y que un
  `goreleaser` a mano no compile con `.gitkeep`— y el test que ata las plantillas de
  `.goreleaser.yml` a las constantes de `scripts/install.sh`. Orden de la próxima sesión:
  **T15 → tag RC (decisión del owner) → T11 → T12 → T13**. Ledger: `Abiertos 49`, `Aceptados 55`,
  `Cerrados 268 = 257 Fixed + 11 Obsolete`.
- **L26** — **T15 entregada** (issue #263, 2026-12-13): los dos silencios que podían publicar
  un binario sin panel quedan cerrados, y el contrato de nombres deja de sostenerse en comentarios.
  Tres guards, cada uno con la prueba de que sabe fallar.
  **Contrato de nombres (c)**: paquete nuevo `internal/releasecontract` — `Check(install.sh,
  .goreleaser.yml, release.yml)` **deriva** la plantilla esperada de las constantes del instalador
  (``${PROG_NAME}``→`{{ .ProjectName }}`, ``${VERSION}``→`{{ .Version }}`,
  ``${PLATFORM_OS}``→`{{ .Os }}`, ``${PLATFORM_ARCH}``→`{{ .Arch }}`) en vez de repetirla, y compara
  `project_name`, `builds.binary`, `archives.name_template`+`formats[0]`, `checksum.name_template`,
  `checksum.algorithm`, la matriz `goos×goarch` contra `SUPPORTED_PLATFORMS`, la forma de
  `RELEASE_BASE_URL` (`/releases/download`) y el prefijo `v` del tag contra el disparador del
  workflow. Un placeholder sin equivalente es **divergencia**, no un detalle. Por qué es un **test
  de Go** y no un script: el workflow de release corre `go test -race` **antes** de publicar, así que
  el contrato se chequea en el único lugar que de verdad se ejecuta en el camino de publicación —
  ningún workflow corría un `scripts/*_test.sh` en el camino de publicación hasta esta unidad
  —ahora el self-test corre en `ci.yml` y el guard mismo corre en el de release—, y un guard que
  no corre no guarda nada.
  **RED/GREEN del contrato**: `undefined: Check` primero; después `TestReleaseContractHoldsInThis
  Repository` (árbol real) más **12 casos de deriva** que parten de los archivos reales y mutan un
  solo campo: los 12 nombran el campo divergido (y el caso "árbol real" es el que impide que un
  guard que falla siempre pase por bueno).
  **Embed (a) y (b)**: `scripts/release-guard.sh assets` es la regla única —exactamente una hoja
  `_astro/*.css`, la misma que `internal/webassets/embed.go` aplica en runtime (cero es legal en
  desarrollo, más de una es ambiguo)— y la usan los dos caminos: paso `panel assets guard` en
  `release.yml` después de la copia, y `before.hooks` de `.goreleaser.yml` para la corrida a mano.
  **Probado end-to-end, no sólo configurado**: `goreleaser check` valida 1 config; con el bundle
  movido fuera de `webdist`, `goreleaser release --snapshot --clean --skip=publish` **falló en el
  hook** (`exit status 1`, mensaje con la causa y el remedio) en vez de compilar un binario sin
  panel; restaurado el bundle, el guard vuelve a verde con el nombre del bundle que sale.
  `scripts/release-guard_test.sh`: **9/9** (`.gitkeep` solo ⇒ RED; dos hojas ⇒ RED ambiguo; una ⇒
  GREEN; el éxito nombra el bundle; `webdist` ausente ⇒ RED; un `.js` en `_astro` no cuenta; y tres
  casos de interfaz: check desconocido, invocación sin check, `--root` sin valor).
  **Ledger**: `Abiertos 49 → 46`, `Cerrados 268 → 271 = 260 Fixed + 11 Obsolete`; las tres filas de
  T10 pasan a Fixed con su evidencia. `verify-backlog.sh` exit 0.
  **Forma del slice**: 1161 líneas autoradas en un commit —990 en la primera versión y el resto los arreglos que pidió
  el verificador—, por encima de la guía de ~400. Se
  entrega como **unidad única** a propósito: las tres piezas son un solo contrato —«el release
  publica el panel, y los dos lados coinciden en cómo se llaman los artefactos»— y partirla dejaría
  el guard de assets viajando sin la prueba de nombres que lo completa; `T15` está definida como una
  tarea inline en `## Tasks`, y el provider diffea un rango, no una intención. Composición medida:
  443 + 277 líneas Go (`internal/releasecontract`), 117 + 222 shell (guard y self-test), 33 de
  cableado (`release.yml`, hook de `.goreleaser.yml`, `ci.yml`) y 69 de documentación y ledger. El
  peso está en comentarios que explican **por qué** la regla existe —el repo entero está escrito así—
  y en la tabla de mutaciones, no en lógica.
  **Verificación independiente (Risk item 5, antes del review)**: `gentle-ai-verify` confirmó las
  tres afirmaciones y no encontró nada bloqueante —(a) el orden real de `release.yml` no deja ventana
  entre el guard y `goreleaser release`, y el criterio es el mismo de `internal/webassets/embed.go`;
  (b) el hook no se condiciona a `release` vs `--snapshot`; (c) las siete dimensiones del contrato
  están cubiertas y fallan cerrado si falta una constante—. De sus siete advisories se pagaron en
  esta misma unidad los cuatro que ampliaban el defecto del guard: tres **falsos positivos** del
  parser que habrían bloqueado un release válido (`formats: [tar.gz]` en línea, `tags` en bloque,
  `# comment` al final de un escalar) y el **falso negativo** de `builds.ignore` —el producto
  `goos×goarch` no puede restar exclusiones, así que ahora es una divergencia explícita que pide que
  se lo enseñen, en vez de contar un excluido como cubierto—; se documentó la intención de exigir
  `checksum.algorithm` en vez de heredar el default de GoReleaser; y se corrigió la frase de este
  mismo Log que decía que ningún workflow corría un `scripts/*_test.sh`. Queda como residual
  **aceptado por diseño** que el guard mide hojas de estilo y no HTML/JS: ésa es la regla del runtime
  (cero hojas es el estado legal de desarrollo) y una más estricta sería una segunda regla, no la
  misma.
- **L27** — Registro de los advisories del review de T15 (issue #265, 2026-12-13). El review
  `review-846a09996cf0e84e` dejó **12 hallazgos no bloqueantes** y quedan en el ledger en el mismo
  ciclo (regla 11): **once en `## Abiertos`** —diez con dueño `F6 — paga T13`, más `R4-001` como
  **decisión del owner**, porque pide elegir entre una salida explícita para compilar sin panel y
  aceptar el fallo duro— y **uno en `## Aceptados`** por diseño: el criterio CSS-only, que replica la
  regla del runtime y cuyo resto observable cubre el smoke de T11 (`GET /login` 200 **y** el `<link>`
  a `/assets/*.css` en 200). Conteos recalculados **contando filas**: `Abiertos 57`, `Aceptados 56`,
  `Cerrados 271 = 260 Fixed + 11 Obsolete`. Ningún hallazgo bloqueó la entrega —la autoridad quedó
  aprobada y burnada—, así que esto es registro durable, nunca una segunda revisión. Unidad
  documental pura: cierra por la regla 7.
- **L28** — **T11 entregada** (issue #267, 2026-12-13): el instalador deja de ser la única
  superficie de operador sin gate. Dos piezas y un gate que faltaba.
  **El smoke** (`scripts/install-smoke.sh`) recorre el camino del operador contra el release
  **publicado**: descarga `v1.0.0-rc.1`, verifica el SHA256 con la herramienta del host, instala con
  el `install.sh` real (destinos por defecto, sin costura), exige el **criterio fuerte** —`GET /login`
  200 **y** el `/assets/*.css` que ese documento enlaza, 200, `text/css` y cuerpo no vacío—, corre el
  uninstall con `--purge-data` detrás de su gate de `/dev/tty` manejado por un pty real, y falla si
  queda algo con el nombre del producto. **El sandbox, con una excepción medida y corregida**:
  `HOME`, `XDG_CONFIG_HOME`, `XDG_DATA_HOME` y `TMPDIR` apuntan a un `mktemp -d`, pero `install.sh`
  corre `loginctl enable-linger` y el uninstall lo deja a propósito (S13), así que la primera versión
  prometía «nada fuera del sandbox» y **el verificador encontró la promesa falsa con timestamp**: la
  corrida dejó `/var/lib/systemd/linger/<user>` en este host. Ahora el smoke mide si el host ya tenía
  linger **antes** de instalar y lo desactiva en `cleanup()` sólo si lo activó él (un linger
  preexistente es política del operador y se respeta), y el run deja el host como lo encontró.
  Las aserciones, **ninguna saltable**: un `script` ausente es FAIL, porque un smoke que se saltea su
  propio criterio reporta «el instalador está bien» sin afirmar nada. Dos más entraron por el mismo
  review: el **puerto queda libre después del uninstall** (en un host con systemd real, un `stop` que
  sólo advierte igual sale 0 y todas las aserciones de archivos pasan con el servidor todavía
  escuchando sobre una base purgada) y en darwin `launchctl` es requisito, no una aserción que
  desaparece si falta el binario.
  **Criterio y no un 200**: el writer lo probó en negativo con un binario sin panel (build por
  `-overlay`, árbol intacto) — `GET /login` = 200 **con cero `<link>`**, que es exactamente lo que un
  chequeo de status habría dado por bueno. El verificador **no pudo reproducir ese overlay** (su
  intento falló por la forma del overlay, no por contradicción) y confirmó el mecanismo por lectura
  (`internal/web/handler.go:552-559`: sin assets el documento se sirve 200 sin `<link>`) más el link
  real en su corrida feliz. Queda declarado como «probado por el writer, mecanismo confirmado por
  lectura», no como una reproducción independiente.
  **El servicio, sin stubs**: el contrato documentado del instalador es «el binario es el producto, el
  servicio es best-effort», así que el smoke corre el paso real y asserta la rama que ocurrió —unidad
  escrita ⇒ el uninstall debe borrarla; unidad ausente ⇒ el instalador **debe** haber impreso el
  `service skipped:` documentado— y el silencio es FAIL. En esta máquina las dos cosas pasaron a la
  vez (unidad escrita, `systemctl --user` rechazado porque el manager no lee el `XDG` del sandbox):
  eso es lo que un stub habría tapado.
  **La doctrina del macOS sale del precedente, no de la intuición** (orden del owner): de
  `mcp-appointments-crm/.github/workflows/ci.yml` —`macos-15` pineado (no `macos-14`, retirada el
  2026-11-02; no `macos-latest` suelto), **filtro de paths a nivel job** con `dorny/paths-filter`
  porque el pool arm64 es escaso y una vez fue rojo por capacidad con cero pasos ejecutados, y la
  compilación darwin cubierta por **cross-builds en el job Linux**—. Aplicado: filtro de **5 paths**
  exactamente lo que el workflow consume (`install.sh`, `uninstall.sh`, `install-smoke.sh`,
  `install_test.sh`, el propio workflow; **no** `internal/**`, `cmd/**`, `go.mod`, `web/**`: este
  workflow no corre ningún comando Go e instala un tarball publicado), `needs: changes` + `if:` en
  los dos jobs (un skipped sigue reportando su check), y **este repo gana su primer gate de
  compilación darwin** (`GOOS=darwin GOARCH=amd64|arm64` después de `go build`; antes había cero
  `GOOS`/`GOARCH` en `.github/workflows/`). Pins por SHA: `dorny/paths-filter@ceb8a2b8… # v4.0.3`
  (commit del tag, verificado con `ls-remote` + `gh api`) y `checkout` con el SHA que el repo ya usa.
  **Honestidad de arquitectura**: el runner macOS es arm64, así que ejecuta
  `darwin_arm64.tar.gz` (asset elegido por `uname -m`, como un operador); `darwin_amd64` **no** se
  ejecuta y **no** se declara cobertura Rosetta. El comentario del workflow lo dice.
  **Gate que faltaba**: `ci.yml` ahora corre `scripts/install_test.sh` (**88 passed, 0 failed, 0
  skipped**), que hasta esta unidad ningún workflow corría.
  **No probado, y dicho**: la pata macOS (launchd, dialecto BSD de `script`/`shasum`, bash 3.2) sólo
  se prueba en el PR con `macos-15`; el script falla ruidoso con la razón, así que la primera corrida
  es diagnóstica y no misteriosa. **Pendiente anotado para el owner**: `SMOKE_VERSION` está pineado a
  `1.0.0-rc.1`, así que al publicar `1.0.0` hay que subirlo o el smoke sigue ejercitando el RC; y
  `scripts/uninstall_test.sh` sigue sin correr en ningún workflow (misma clase de gap, fuera del
  alcance de esta unidad).
  **Verificado por el padre, no sólo reportado por el writer**: smoke `EXIT=0` contra el release
  publicado, `shellcheck` limpio, los dos cross-builds OK, `install_test.sh` 88/88, YAML de los tres
  jobs con sus runners y sus gates, y el scan de identificadores limpio.
  **Forma del slice**: 1025 líneas autoradas en un commit (929 del writer y el resto los arreglos
  del verificador: la reversión del linger, la aserción del puerto y el requisito de `launchctl`),
  por encima de la guía de ~400, y otra vez
  deliberadamente en **unidad única**: el smoke sin el workflow no prueba nada en CI, y el workflow
  sin el smoke no tiene qué correr; separarlos dejaría media unidad sin recibo posible. Composición:
  689 líneas del smoke (la mayoría aserciones y el porqué de cada una), 148 del workflow (comentarios
  de doctrina incluidos), 30 en `ci.yml`, 13 en `README.md` y 50 de fase. El código no cambió: el
  árbol Go quedó intacto, así que `go vet` y `go test -race` no dependen de esta unidad.
  **El review nativo encontró el bug que la pata macOS habría encontrado primero**
  (`review-1e8420c0e03d8abd`, corrección acotada declarada en **2 líneas** de diff): el parser del
  status del uninstaller le pasaba el transcript del pty a `sed` con el escape `\r`, que **BSD sed no
  interpreta** —matchea una `r` literal—, así que en darwin la línea `__STATUS:N` terminada en retorno
  de carro real nunca matcheaba, `status` volvía vacío y el smoke habría fallado en **todas** las
  corridas del job macOS con «the uninstaller run under a pty never reported its exit status», aun con
  el uninstaller saliendo 0. Corregido con `tr -d '\r'` antes del `sed`, portable en GNU y BSD. El
  refuter del provider lo corroboró como **CRITICAL** y causado por el candidato (`evidence_class:
  inferential`, `causal_disposition: introduced`). Es la prueba de que el smoke necesitaba una pata
  real en darwin aunque la mutación sólo viva en un runner.
  **La primera corrida real de macOS falló, y era un defecto del smoke** (run `49143715099`, job
  `Installer smoke (macOS)` en 11 s): las aserciones del panel pasaron todas —`/login` 200 y el CSS
  200 sobre `darwin/arm64`, base creada, plist escrito y agente cargado— y falló en el **gate del
  uninstall**: `printf 'yes\n' | script -q /dev/null sh -c …` hizo que BSD `script` cerrara el pty en
  cuanto su stdin llegó a EOF, y el uninstaller pregunta **después** de desinstalar; el transcript
  mostró `^D^H^Hyes` y murió con «the terminal closed without an answer». Corregido alimentando la
  respuesta y **manteniendo la entrada abierta** hasta que el lector sale (el bucle termina por EPIPE,
  así que no espera más de lo que tarda el uninstaller). `scripts/uninstall_test.sh` usa el **mismo
  patrón** y nunca corrió en macOS: queda como advisory, es la misma clase de defecto. Esta corrida
  es exactamente lo que la pata real compra — el job Linux llevaba dos corridas verdes con el patrón
  roto en darwin.

