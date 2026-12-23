# Instalación — de una VPS limpia al panel y la demo, en menos de 30 minutos

Esta guía lleva a un operador desde una **VPS limpia** (Linux o macOS, sin Docker, sin
Node, sin root) hasta el **panel interno con estilos** y la demo reproducible funcionando:

1. instala el binario desde un release publicado, con el SHA256 verificado;
2. deja el **servicio user-level** andando (systemd `--user` en Linux, launchd en macOS);
3. hace el **bootstrap en dos pasos** por terminal: la cuenta Owner y la zona horaria;
4. verifica el panel con el criterio fuerte — **`/login` 200 y el CSS que ese HTML enlaza
   también 200**;
5. aplica la **allowlist mínima** del canal de Hermes (RF20).

Lo que esta guía **no** cubre, porque ya está escrito y se referencia, no se duplica:

| Tema | Documento |
|---|---|
| Parear Hermes: contrato de identidad, canales, bot interno, allowlist con todos sus comandos | [`docs/pairing.md`](pairing.md) — §6 es la sección canónica de la allowlist |
| Acceso remoto al panel (túnel SSH / Tailcat / Caddy+HTTPS / Tailscale), opt-in | [`docs/remote-access.md`](remote-access.md) |
| El producto, pantalla por pantalla | [`docs/demo.md`](demo.md) — demo F4 es el panel |

> **Convención de esta guía.** Todo lo que aparece con `${VAR}` es un valor tuyo, que
> ponés en el comando: no hay credenciales, teléfonos ni correos reales en este documento.
> Las salidas de bloque son **reales**, copiadas de una corrida contra el release
> publicado; donde algo no se pudo verificar en este entorno, lo dice la propia sección y
> se resume en §10.

## 0. El camino completo

| Paso | Qué | Tiempo | Verificado acá |
|---|---|---|---|
| §1 | Requisitos: plataforma, dependencias, puertos libres | 2 min | sí (medido) |
| §2 | Instalar desde el release (`--dry-run` y después en serio) | 3–5 min | sí |
| §3 | Bootstrap: `setup --create-owner` + `setup --timezone` | 2 min | sí |
| §4 | Verificar el panel (200 + CSS) y el MCP | 2 min | sí |
| §5 | Hermes: skill opcional y allowlist mínima | 10–15 min | comandos: `docs/pairing.md` §6 (verificado por el owner sobre Hermes v1.0.2); no re-verificado acá |
| §6–§8 | Mantenimiento, acceso remoto, salida de una denegación sostenida | referencia | parcial (ver §10) |
| §9 | Checklist de cierre: la demo | 3 min | sí (lo que la demo prueba es de `docs/demo.md`) |

El KPI del PRD es **< 30 min** desde la VPS limpia hasta la demo. El cronómetro completo
sobre una VPS recién creada **no se midió en esta guía** (§10): lo medido es cada tramo por
separado —este host hizo el paso §2 completo en **4,73 s** con la red a mano—, y el tramo
que no controla esta guía es el de Hermes (§5).

---

## 1. Requisitos (medidos)

### 1.1 Plataforma

El release publica **cuatro** artefactos, y el instalador acepta exactamente esos:

| SO | Arquitectura | Asset del release |
|---|---|---|
| Linux | amd64 (x86_64) | `crm-ai-business_${VERSION}_linux_amd64.tar.gz` |
| Linux | arm64 (aarch64) | `crm-ai-business_${VERSION}_linux_arm64.tar.gz` |
| macOS (darwin) | amd64 (Intel) | `crm-ai-business_${VERSION}_darwin_amd64.tar.gz` |
| macOS (darwin) | arm64 (Apple Silicon) | `crm-ai-business_${VERSION}_darwin_arm64.tar.gz` |

La lista sale de `bash install.sh --help` (línea `Platforms:`) y es la misma que publica
`.goreleaser.yml` (`goos: linux, darwin` · `goarch: amd64, arm64`). **No hay build de
Windows**: en Windows la instalación es sobre WSL2, donde `uname` reporta `linux` —esa
variante **no** se verificó en esta guía (§10).

El binario es **estático** (`CGO_ENABLED=0`, SQLite es Go puro): no necesita glibc
particular, ni compilador, ni librerías del sistema.

### 1.2 Dependencias

Sólo herramientas que una VPS limpia ya tiene; el propio `--help` las declara porque se leen
**antes** de instalar:

- **bash 3.2 o posterior**, `curl`, `tar` con filtro `gzip`;
- un verificador de SHA256: `sha256sum` (Linux) o `shasum -a 256` (macOS);
- las utilidades POSIX que el script toca: `awk`, `cat`, `chmod`, `cmp`, `cp`, `dirname`,
  `env`, `grep`, `head`, `id`, `mkdir`, `mktemp`, `mv`, `rm`, `sleep`, `tr`, `uname`, `wc`.

Los gestores de servicio —`systemctl`, `loginctl`, `systemd-analyze` en Linux; `launchctl`
en macOS— **pertenecen al host y nunca son requisito**: si faltan, el servicio se saltea con
un warning que dice la razón y el binario se instala igual (exit 0).

Nada más: **no hace falta root, ni Docker, ni Node, ni una base de datos externa**.

Comprobación rápida antes de empezar:

```bash
for t in bash curl tar sha256sum; do command -v "$t" || echo "falta: $t"; done
# macOS: command -v shasum
```

### 1.3 Puertos, usuario y disco

- **Puertos**: `127.0.0.1:3001` (MCP) y `127.0.0.1:3002` (panel), los dos en **loopback**.
  Una VPS limpia no los tiene ocupados; comprobalo antes de instalar, porque el instalador
  no reserva puertos: el que **no arranca** es el binario (medido: `listen tcp
  127.0.0.1:3002: bind: address already in use`, exit 1):

  ```bash
  ss -ltn | grep -E ':(3001|3002) ' || echo 'libres'
  ```

  Cambiarlos es una decisión de configuración, no de instalación: `MCP_PORT` y `PANEL_PORT`
  en el archivo de entorno de §2.6. La invariante de loopback no se negocia: el panel nunca
  queda en un puerto público (para eso están las recetas opt-in de §7).
- **Usuario**: uno **sin privilegios**. El instalador nunca usa `sudo`; el servicio es
  user-level (`systemd --user` / LaunchAgent de usuario).
- **Disco y red**, medido sobre el release `v1.0.0-rc.1`:

  | Artefacto | Tamaño |
  |---|---|
  | `checksums.txt` | 450 B (4 líneas, formato `sha256sum`) |
  | `linux_amd64.tar.gz` | 7.245.352 B (≈ 6,9 MiB) |
  | `linux_arm64.tar.gz` | 6.701.754 B |
  | `darwin_amd64.tar.gz` | 7.381.724 B |
  | `darwin_arm64.tar.gz` | 6.968.148 B |
  | binario ya extraído (linux/amd64) | 18.206.880 B (≈ 17,4 MiB) |

  Reservá **~100 MB** para binario + base + backups; el tarball se borra solo al terminar.

### 1.4 Lo que el instalador **sí** toca del host

El instalador no escribe fuera de su alcance, pero su alcance **no** es «nada»: esto es lo
que queda en el host después de una instalación por defecto, con ruta exacta. No es
adorno — el `uninstall` de §6.4 reporta estas mismas rutas.

| Qué | Ruta (Linux) | Ruta (macOS) |
|---|---|---|
| Binario | `${HOME}/.local/bin/crm-ai-business` (o `--install-dir`) | igual |
| Servicio | `${XDG_CONFIG_HOME:-$HOME/.config}/systemd/user/crm-ai-business.service` | `${HOME}/Library/LaunchAgents/com.crm-ai-business.server.plist` |
| Entorno (modo 600, **sólo si falta**) | `${XDG_CONFIG_HOME:-$HOME/.config}/crm-ai-business/env` | el mismo archivo |
| Logs del agente | — (van al journal del usuario) | `${HOME}/Library/Logs/crm-ai-business/` |
| Skill de Hermes (opcional, consent) | `${HOME}/.hermes/skills/recepcionista-negocio/SKILL.md` | igual |
| **Linger del usuario** | `loginctl enable-linger <usuario>` | — |

Dos consecuencias que conviene leer ahora:

- **Linux: el instalador habilita `loginctl enable-linger`.** Es un efecto **del host**, no
  del directorio de instalación: hace que el servicio de usuario sobreviva al logout. El
  `uninstall` **no lo apaga** a propósito (es host-wide y otros servicios de usuario pueden
  depender de él) y lo reporta con el comando para deshacerlo: `loginctl disable-linger
  $(id -un)`. Ningún archivo de `/etc` se toca en ningún camino.
- **Nada se escribe en `/etc` ni en `/Library`**, y el instalador **no usa `sudo`** en
  ninguno de sus caminos: un destino que no se puede escribir es un rechazo que nombra la
  ruta, nunca una escalada de privilegios.

---

## 2. Instalar desde el release

El instalador **pinea una versión exacta**: no tiene default y no resuelve «latest». La
única versión publicada hoy es la pre-release **`v1.0.0-rc.1`**; en los comandos de abajo va
como `1.0.0-rc.1` (sin la `v`: el tag se arma con `v${VERSION}`).

### 2.1 Traé el instalador y leé su contrato

El script se baja del **tag exacto** del release, no de `main`: así el instalador que corrés
es el de la versión que instalás.

```bash
export CRM_VERSION=1.0.0-rc.1
curl -fsSL -o /tmp/install.sh \
  "https://raw.githubusercontent.com/egkike/crm-ai-business/v${CRM_VERSION}/scripts/install.sh"
bash /tmp/install.sh --help
```

El `--help` **es** el contrato: flags, plataformas, dependencias, rutas y el formato de los
assets. Leelo antes de correr nada — no es una formalidad, es el documento que dice qué va a
pasar. (El script no está firmado ni viaja en los checksums del release; el control es
leerlo.)

### 2.2 El plan primero: `--dry-run`

`--dry-run` **imprime cada acción y su destino**: no descarga, no escribe y no invoca
`systemctl`, `loginctl` ni `launchctl`. Ojo con un detalle: **`--dry-run` también exige
`--version`**.

```bash
bash /tmp/install.sh --version "$CRM_VERSION" --dry-run --skip-skill
```

Salida real (Linux, sin instalación previa; el home aparece enmascarado como
`<usuario>`):

```text
install: dry-run: nothing is downloaded and nothing is written
install:   version:        1.0.0-rc.1
install:   platform:       linux/amd64
install:   destination:    /home/<usuario>/.local/bin/crm-ai-business (absent, directory writable)
install:   checksums url:  https://github.com/egkike/crm-ai-business/releases/download/v1.0.0-rc.1/crm-ai-business_1.0.0-rc.1_checksums.txt
install:   asset url:      https://github.com/egkike/crm-ai-business/releases/download/v1.0.0-rc.1/crm-ai-business_1.0.0-rc.1_linux_amd64.tar.gz
install:   network bounds: 900s per attempt, up to 4 attempts
install:   would: download crm-ai-business_1.0.0-rc.1_checksums.txt and crm-ai-business_1.0.0-rc.1_linux_amd64.tar.gz into a temporary directory
install:   would: verify the SHA256 of crm-ai-business_1.0.0-rc.1_linux_amd64.tar.gz with sha256sum and abort on any mismatch
install:   would: extract the archive and check that the 'crm-ai-business' binary is at its root
install:   would: install atomically to /home/<usuario>/.local/bin/crm-ai-business
install:   would: print PATH instructions for /home/<usuario>/.local/bin
install:   service:        user-level systemd (no root)
install:   unit:           /home/<usuario>/.config/systemd/user/crm-ai-business.service (absent: would be written)
install:   environment:    /home/<usuario>/.config/crm-ai-business/env (would be created with mode 600)
install:   systemctl:      found
install:   would: validate the unit with systemd-analyze verify when available
install:   would: run systemctl --user daemon-reload
install:   would: run systemctl --user enable --now crm-ai-business.service
install:   would: read is-enabled/is-active on a unit that already exists, and leave a service the operator stopped on purpose stopped
install:   would: run systemctl --user restart crm-ai-business.service when this run replaces the binary, so the service does not keep the old one
install:   would: run loginctl enable-linger <usuario>, so the service survives logout
install:   skill:          skipped (--skip-skill): nothing would be written to /home/<usuario>/.hermes/skills/recepcionista-negocio
```

Un dry-run **sin** versión no adivina nada, y sale con 1:

```text
install: error: no release version given: pass --version <v> or set VERSION=<v> (this installer never guesses 'latest')
```

### 2.3 Instalar

Sin `--dry-run`, con la versión fija. `--skip-skill` deja el paso de la skill de Hermes para
el momento que elijas (§5.1); si lo omitís, el instalador **pregunta** por `/dev/tty` y
cualquier respuesta que no sea `y`/`yes` significa «no».

```bash
bash /tmp/install.sh --version "$CRM_VERSION"
# o, si preferís decidir la skill aparte:
bash /tmp/install.sh --version "$CRM_VERSION" --skip-skill
```

Salida real de una instalación completa contra el release publicado (corrida en un
sandbox: `--install-dir` y `HOME` temporales, más `--no-service` para aislar el paso del
servicio, que tiene su propia §2.6):

```text
install: no binary installed at <destino>/crm-ai-business
install: fetching checksums: https://github.com/egkike/crm-ai-business/releases/download/v1.0.0-rc.1/crm-ai-business_1.0.0-rc.1_checksums.txt
install: attempt 1/4 to https://github.com/egkike/crm-ai-business/releases/download/v1.0.0-rc.1/crm-ai-business_1.0.0-rc.1_checksums.txt
install: fetching asset: https://github.com/egkike/crm-ai-business/releases/download/v1.0.0-rc.1/crm-ai-business_1.0.0-rc.1_linux_amd64.tar.gz
install: attempt 1/4 to https://github.com/egkike/crm-ai-business/releases/download/v1.0.0-rc.1/crm-ai-business_1.0.0-rc.1_linux_amd64.tar.gz
install: checksum verified: c4d4a034d94a8a09ec665845155f00f82c5d430d150719c147ffdefef86c4e20
install: service: skipped (--no-service): no unit or agent was written and nothing was enabled
install: installed 1.0.0-rc.1 at <destino>/crm-ai-business (linux/amd64)
install: <destino> is not on your PATH. Add it to your shell's rc file, e.g.:
         echo 'export PATH="<destino>:$PATH"' >> ~/.bashrc
install: next (not run by this installer): create the Owner with `crm-ai-business setup --create-owner` and set the business timezone with `crm-ai-business setup --timezone`
install: skill: skipped (--skip-skill): nothing was written to <home>/.hermes/skills/recepcionista-negocio
```

Lo que esa salida está afirmando, en orden:

- el **SHA256 se verifica antes de escribir nada**: si el archivo de checksums no se puede
  bajar, si no tiene una línea para el asset exacto o si el digest no coincide, el run
  aborta y el destino queda intacto;
- la instalación es **atómica** (escritura a un temporal y `rename`): un corte a mitad no
  deja un binario truncado en `~/.local/bin`;
- el binario instalado es **byte a byte** el del tarball publicado (medido: el `sha256sum`
  del instalado, `7c7f9fbb92a283bda3d0221763ce11344cf6b098ceda51563581f08de4893df3` en
  linux/amd64 de este RC, coincide con el del binario extraído del `.tar.gz`);
- el paso siguiente **no** lo hace el instalador: el bootstrap es tuyo y es de §3.

Si el destino no está en el `PATH`, el instalador imprime la línea exacta para tu rc; o
hacelo ahora para esta sesión:

```bash
export PATH="${HOME}/.local/bin:${PATH}"
```

### 2.4 El checksum, verificado a mano

El instalador ya lo hizo, pero el operador que quiere verlo por su cuenta tiene la misma
receta: el archivo de checksums está en formato `sha256sum` y el binario vive en la raíz del
`.tar.gz`.

```bash
cd "$(mktemp -d)"
curl -fsSLO "https://github.com/egkike/crm-ai-business/releases/download/v${CRM_VERSION}/crm-ai-business_${CRM_VERSION}_checksums.txt"
curl -fsSLO "https://github.com/egkike/crm-ai-business/releases/download/v${CRM_VERSION}/crm-ai-business_${CRM_VERSION}_linux_amd64.tar.gz"
sha256sum -c --ignore-missing "crm-ai-business_${CRM_VERSION}_checksums.txt"
# macOS: shasum -a 256 -c --ignore-missing "crm-ai-business_${CRM_VERSION}_checksums.txt"
tar -tzf "crm-ai-business_${CRM_VERSION}_linux_amd64.tar.gz"
```

Salida real (`rc.1`, Linux amd64; el contenido del tarball es `LICENSE`, `README.md` y
`crm-ai-business` en la raíz):

```text
crm-ai-business_1.0.0-rc.1_linux_amd64.tar.gz: OK
LICENSE
README.md
crm-ai-business
```

`--ignore-missing` es lo que permite verificar **un** archivo con el checksums del release
completo: las otras tres líneas quedan sin comprobar a propósito.

### 2.5 El techo de descarga, y el comando que lo baja

La descarga está acotada por intento y por reintentos, y el **peor caso es largo**. Estos son
los números reales (`scripts/install.sh`: `CURL_CONNECT_TIMEOUT=10`,
`DEFAULT_DOWNLOAD_TIMEOUT=900`, `DOWNLOAD_RETRIES=3`):

| Concepto | Valor por defecto |
|---|---|
| Conexión (por intento) | 10 s |
| Transferencia (por intento) | **900 s** |
| Intentos por archivo | **4** (el primero + 3 reintentos ante fallo transitorio) |
| Archivos por instalación | **2** (checksums + asset) |
| **Peor caso total** | **~2 h** (8 × 900 s) |

Ese techo por intento existe porque la línea base no tenía **ninguno**: un host colgado no
vuelve nunca. Si tu enlace es lento o querés acotar el peor caso, bajalo explícitamente —
`--download-timeout` toma segundos enteros y el rango aceptado es **de 1 a 86400** (un día por
intento; la constante `MAX_DOWNLOAD_TIMEOUT` de `scripts/install.sh` es la única fuente del
techo y `--help` imprime el rango): fuera de ahí el instalador lo rechaza antes de tocar la red.
El techo es **por intento**: si lo subís al máximo, el peor caso es 4 intentos × 86400 s =
**4 días por archivo** y **8 días por instalación** (dos archivos); el default de 900 s mantiene
el peor caso por defecto en ~2 h. Un valor con ceros a la izquierda se interpreta por su valor
(`000010` es 10 s), no por su forma.

```bash
bash /tmp/install.sh --version "$CRM_VERSION" --download-timeout 60
# peor caso: 4 intentos × 60 s × 2 archivos = 8 minutos
```

Un valor inválido se rechaza como error de uso (exit 2) y no instala nada:

```text
install: error: invalid --download-timeout: '0' (must be greater than 0)
install: run 'bash install.sh --help' for usage
```

Si preferís un camino interactivo, `--wizard` pregunta las cuatro decisiones que los flags
fijan —versión, destino, servicio y la skill opcional— por `/dev/tty`, imprime el plan y
espera **una** confirmación final antes de descargar o escribir nada. **Sin terminal se
niega**, y nunca corre el bootstrap de §3 (verificado: exit 1, `the wizard needs a terminal
and /dev/tty is not available…`).

Y cuando algo falla, el instalador **dice en qué capa falló** en vez de culpar a la red por
todo: no resuelve el host / conexión rechazada, timeout (nombrando el valor usado), error de
escritura local, TLS/certificado, transferencia interrumpida, o «el servidor respondió HTTP
`<status>`». Cada intento imprime su línea y cada espera anuncia el siguiente
(`attempt 1/4 to <url>`, `retrying in 2s: attempt 2/4 to <url>`), así que una descarga lenta
no es veinte minutos de silencio.

### 2.6 El servicio user-level

En Linux el instalador escribe la **unidad de systemd de usuario**, la valida con
`systemd-analyze verify` cuando existe, la instala de forma idempotente y la habilita:

```text
install: would: validate the unit with systemd-analyze verify when available
install: would: run systemctl --user daemon-reload
install: would: run systemctl --user enable --now crm-ai-business.service
install: would: run loginctl enable-linger <usuario>, so the service survives logout
```

Contrato del paso del servicio, completo:

- **Nunca root, nunca `/etc`**: la unidad va a
  `${XDG_CONFIG_HOME:-$HOME/.config}/systemd/user/crm-ai-business.service`; `WantedBy=default.target`,
  `Restart=on-failure`, `RestartSec=5`.
- **El archivo de entorno** es `${XDG_CONFIG_HOME:-$HOME/.config}/crm-ai-business/env`, modo
  **600**, y **sólo se crea si falta**: desde ese momento es tuyo y el instalador **nunca** lo
  reemplaza. Nace con todas las asignaciones **comentadas** a propósito — el producto ya usa
  esos defaults, y un valor que no pueda parsear lo hace **negarse a arrancar**
  (configuración fail-closed):

  ```bash
  # MCP_DB_PATH=${XDG_DATA_HOME:-$HOME/.local/share}/crm-ai-business/crm.db
  # MCP_PORT=3001
  # PANEL_PORT=3002
  # MCP_SCHEDULER_TICK=60s
  # MCP_REGISTRATION_RATE_LIMIT=10
  ```

  Después de editar el env, el servicio toma los valores al reiniciar:
  `systemctl --user restart crm-ai-business`.
- **Idempotente y no destructivo**: una unidad idéntica no se toca; una que **difiere** no se
  pisa sin `--force`; un servicio que vos paraste a propósito **no se vuelve a arrancar** en
  un re-run; y si el binario cambió de verdad, el servicio **se recarga** para no seguir
  sirviendo el viejo.
- **El servicio es best-effort, el binario es el contrato**: sin `systemctl` usable (sin bus
  de usuario), sin `launchctl`, o con un destino que la unidad no pueda llevar literal, el
  binario se instala igual, el servicio se saltea con **un warning que dice la razón** y el
  run sale 0.
- **`--no-service`** existe para hosts sin gestor de usuario (contenedores, CI): instala el
  binario y nada más.
- **macOS** escribe un **LaunchAgent de usuario** en
  `${HOME}/Library/LaunchAgents/com.crm-ai-business.server.plist` (`RunAtLoad`,
  `KeepAlive`/`ThrottleInterval` equivalentes al restart del systemd), con los logs en
  `${HOME}/Library/Logs/crm-ai-business/`. **launchd no tiene `EnvironmentFile`**: el
  instalador lee el env al instalar y lo hornea dentro del plist, así que **un cambio de env
  en macOS exige re-renderizar el plist** — reinstalar con `--force` — o el agente sigue con
  los valores viejos. El encabezado del env lo dice en macOS, y el rechazo de un plist
  distinto también.

### 2.7 Lo que el instalador NO hizo

- **No creó la cuenta Owner** y **no configuró la zona horaria** — son el §3, y son dos
  pasos por terminal a propósito (RF18).
- No escribió una contraseña en ningún lado, ni pidió una.
- No abrió puertos ni tocó el firewall: el producto escucha en loopback y queda ahí.
- No instaló nada como servicio del **sistema** (root): sólo el servicio de tu usuario.

---

## 3. Bootstrap en dos pasos (RF18)

Son **dos invocaciones**, en este orden, y **no se combinan**: `setup --create-owner` crea la
cuenta Owner; `setup --timezone` configura el negocio. Todo lo demás se configura desde el
panel.

```bash
crm-ai-business setup --help
```

```text
Uso: crm-ai-business setup --timezone=<IANA> [--business-name=<nombre>]
     crm-ai-business setup --create-owner --phone=<teléfono> --email=<email>
                           [--display-name=<nombre>] --password-stdin
     crm-ai-business setup --clear-login-attempts=<identificador>
```

### 3.1 La cuenta Owner

La contraseña entra **sólo** por la entrada estándar: como argumento queda en el historial
del shell y a la vista de cualquier proceso de la máquina.

```bash
export OWNER_PHONE='+5491100000000'          # E.164, es la identidad de los canales
export OWNER_EMAIL='owner@demo.local'        # identificador del login del panel
read -rsp 'Contraseña del Owner: ' OWNER_PANEL_PASSWORD; echo

printf '%s\n' "$OWNER_PANEL_PASSWORD" | crm-ai-business setup --create-owner \
  --phone="$OWNER_PHONE" --email="$OWNER_EMAIL" --display-name='Dueño' --password-stdin
```

Salida real de éxito (exit 0):

```text
crm-ai-business setup: cuenta Owner creada: owner@demo.local (owner, activa)
```

Tres cosas que conviene saber antes de correrlo:

- **Hay una sola cuenta Owner.** El bootstrap crea la **primera** y nada más; un segundo
  intento se rechaza y no escribe nada.
- El **teléfono se guarda tal cual** (sólo dígitos, con un `+` opcional, entre 8 y 15): es
  la identidad con la que los canales resuelven al dueño, así que escribilo **byte-exact**
  igual que en el `.env` de Hermes (`docs/pairing.md` §4.4).
- El **email es el identificador del panel**: es lo que vas a escribir en la pantalla de
  entrada. La comparación es case-insensitive.

### 3.2 La zona horaria del negocio

Es un **dato del negocio**, no del despliegue: no viaja en una variable de entorno, se guarda
con el perfil y viaja con los datos (backup incluido). Sin zona, los tools de reservas
**rechazan** (fail-closed).

```bash
crm-ai-business setup --timezone=America/Argentina/Buenos_Aires --business-name='Taller Demo'
```

```text
crm-ai-business setup: zona horaria del negocio guardada: America/Argentina/Buenos_Aires
```

`--business-name` sólo se usa cuando el perfil todavía no existe; sobre un perfil existente
se omite y el nombre queda como está. Un nombre IANA que el binario no pueda cargar se
rechaza sin escribir nada.

### 3.3 Los dos pasos tienen que ver la MISMA base

`setup` escribe en la base que resuelve `MCP_DB_PATH`, y el servicio lee esa variable del
archivo de entorno (§2.6). Si **no** editáste el env, no hay nada que hacer: los dos usan el
mismo default (`${XDG_DATA_HOME:-$HOME/.local/share}/crm-ai-business/crm.db`). Si lo
editaste, corré el bootstrap con el mismo valor delante:

```bash
export MCP_DB_PATH="${XDG_DATA_HOME:-$HOME/.local/share}/crm-ai-business/crm.db"
# si lo cambiaste en el env, exportá ESE valor antes de setup
```

Y si el servicio arrancó **antes** del bootstrap, reinicialo para que tome la zona recién
guardada (el arranque lee el perfil):

```bash
systemctl --user restart crm-ai-business     # macOS: launchctl kickstart -k gui/$(id -u)/com.crm-ai-business.server
```

---

## 4. Verificar que el panel es real (criterio fuerte)

**Un 200 no es la prueba.** Un binario cuyo bundle del panel quedó vacío sirve el login
**sin estilos** y también responde 200. El criterio que sí distingue es el del smoke
(`scripts/install-smoke.sh`): **`GET /login` responde 200 *y* el `<link>` a
`/assets/*.css` que ese mismo HTML trae responde 200 con `Content-Type: text/css` y cuerpo
no vacío**.

```bash
# 1) el binario está vivo
curl -s 127.0.0.1:3001/healthz; echo

# 2) /login 200 y el CSS que enlaza, también 200
curl -s -o /tmp/login.html -w 'GET /login → %{http_code}\n' 127.0.0.1:3002/login
href="$(grep -oE 'href="/assets/[^"]+\.css"' /tmp/login.html | head -1 | sed -e 's/^href="//' -e 's/"$//')"
echo "href = ${href:-<NINGUNO>}"
curl -s -D /tmp/style.h -o /tmp/style.css -w "GET ${href} → %{http_code}\n" "127.0.0.1:3002${href}"
grep -i '^content-type' /tmp/style.h
wc -c < /tmp/style.css
```

Salida real contra el binario del release `v1.0.0-rc.1` (linux/amd64):

```text
{"status":"ok"}
GET /login → 200
href = /assets/_astro/design-layer.nXw5eBTT.css
GET /assets/_astro/design-layer.nXw5eBTT.css → 200
Content-Type: text/css; charset=utf-8
13214
```

Si `href` sale vacío, el panel se está sirviendo **sin** su capa de diseño: eso es un fallo,
no un panel «funcionando». Y si el `curl` del CSS no da 200, tampoco.

Bonus del mismo contrato, dos líneas que también confirman que estás hablando con el
producto y no con otra cosa:

```bash
curl -s -o /dev/null -w 'GET /mcp → %{http_code}\n' 127.0.0.1:3001/mcp   # → 405 (POST-only)
grep -oE '<title>[^<]*</title>' /tmp/login.html                          # → <title>Acceso · Panel interno</title>
```

Medido: `GET /mcp → 405` y `<title>Acceso · Panel interno</title>`. La sesión del panel se
cierra sola a los **30 minutos sin actividad** (`internal/domain/session.go:58`).

---

## 5. Conectar Hermes: skill y allowlist mínima (RF20)

El pareo —contrato de identidad, canal de WhatsApp, e-mail, bot interno de Telegram— está en
[`docs/pairing.md`](pairing.md). Acá van los dos pasos que pertenecen a la instalación.

### 5.1 La skill (opcional, con consentimiento explícito)

El instalador puede copiar la plantilla versionada de la skill
(`skills/recepcionista-negocio/SKILL.md`) al home de Hermes. Son tres formas de decidir y
**ninguna es implícita**:

| Forma | Qué hace |
|---|---|
| `--install-skill` | copia la plantilla sin preguntar — **el flag es el consentimiento** |
| `--skip-skill` | no pregunta y no escribe nada |
| sin ninguno de los dos | **pregunta por `/dev/tty`**; sin terminal, sin respuesta o con algo que no sea `y`/`yes`, la respuesta es **no** |

Escribe **exactamente un archivo** (`${HOME}/.hermes/skills/recepcionista-negocio/SKILL.md`)
y no toca el resto del home de Hermes. Es idempotente, y un archivo que editaste **no se pisa
sin `--force`**. Verificado: el archivo instalado es idéntico al template del repo (`diff -q`
sin diferencias). El contenido y el uso de la skill están en `docs/pairing.md` §5.

### 5.2 La allowlist mínima de herramientas

**Es obligatoria, y es por plataforma.** El gateway de Hermes arranca con acceso amplio: el
producto **sólo garantiza su funcionamiento** con esta allowlist aplicada (riesgo documentado
upstream, `hermes-agent#147647`).

Dejá habilitado **sólo**:

- el **MCP server de este negocio** (`crm-ai-business`),
- `skills`, `clarify`, `memory`, `todo`.

Todo lo demás —`code_execution`, `terminal`, `file`, `browser`, `web`, `computer_use`,
`delegation`, `cronjob`, `image_gen`, `tts`, `vision`, `session_search`, `connections`, y los
plugins de terceros— **deshabilitado**, en **cada** plataforma (`whatsapp` y `telegram` se
auditan por separado).

La receta completa, con los comandos exactos verificados contra Hermes v1.0.2 (2026.9.24),
está en [`docs/pairing.md`](pairing.md) **§6**: respaldá el config, leé el estado real,
deshabilitá, cerrá los plugins y hacé la prueba final. Los cuatro puntos que no se pueden
saltear:

```bash
# 0) backup del config ANTES de tocarlo: es el archivo que `hermes tools disable` reescribe
cp -p ~/.hermes/config.yaml ~/.hermes/config.yaml.bak.$(date +%Y%m%d-%H%M%S)

# 1) leer el estado REAL de cada plataforma (los nombres de toolsets cambian con el runtime)
hermes tools list --platform telegram
hermes tools list --platform whatsapp
```

- **`--platform` es obligatorio en la práctica**: su default es **`cli`**, así que un
  `hermes tools disable terminal` sin `--platform` restringe tu CLI local y deja el canal
  abierto — con la sensación de haberlo cerrado.
- **Un `disable` suelto de `code_execution` no alcanza**: hay varias puertas al mismo shell
  (`terminal`, `file`, `code_execution`), `delegation`/`cronjob` reabren lo que cerraste, los
  plugins traen las suyas y la allowlist es por plataforma.
- **La lista de toolsets cambia con el runtime**: el paso que manda es
  `hermes tools list --platform <plataforma>` y deshabilitar **todo lo que esté `enabled`**
  fuera de la allowlist, no sólo los nombres de la documentación.
- **Prueba final, en una conversación real del canal**: pedile *«ejecutá `echo hola` en la
  terminal»* → tiene que responder que **no tiene esa herramienta**; pedile *«mostrame el
  catálogo»* → tiene que traer los servicios **del CRM** (un bot que se niega a todo también
  pasa la primera prueba, y no sirve).
- **Re-auditá después de cada upgrade de Hermes, de cada re-pairing y de cada plugin**: un
  upgrade repone defaults.

### 5.3 Y el panel, nunca público

La allowlist acota lo que Hermes puede ejecutar; la otra mitad del límite es que el panel
**nunca** quede en un puerto público. Si necesitás entrar desde afuera, elegí **una** receta
de [`docs/remote-access.md`](remote-access.md) —túnel SSH (default), Tailcat, Caddy+HTTPS o
Tailscale— con sus invariantes, su verificación y su reversión. Una receta por vez.

---

## 6. Mantenimiento

### 6.1 Logs y salud

```bash
curl -s 127.0.0.1:3001/healthz                    # {"status":"ok"}
journalctl --user -u crm-ai-business -f            # Linux: el journal del servicio
journalctl --user -u crm-ai-business --since today
```

En **macOS** los logs del agente son archivos:
`${HOME}/Library/Logs/crm-ai-business/` (`StandardOutPath`/`StandardErrorPath` del plist).

El producto es **fail-closed** en configuración: si un valor del env no se puede parsear, el
proceso **se niega a arrancar** y lo dice en el log (de ahí `Restart=on-failure`). Un
servicio que reinicia en bucle a cada 5 s es, casi siempre, un env inválido.

### 6.2 Backup de la base

La base es **un archivo portable**: SQLite en modo WAL, con sus dos sidecars. El backup se
hace **con el servicio detenido** — es el procedimiento documentado del PRD, y es el único
que no depende de copiar un WAL a medio escribir:

```bash
DATA_DIR="${XDG_DATA_HOME:-$HOME/.local/share}/crm-ai-business"
BACKUP="${HOME}/crm-backup-$(date +%Y%m%d-%H%M%S).tar.gz"
systemctl --user stop crm-ai-business     # macOS: launchctl bootout gui/$(id -u)/com.crm-ai-business.server
files=(crm.db)
if [ -e "${DATA_DIR}/crm.db-wal" ]; then files+=(crm.db-wal); fi
if [ -e "${DATA_DIR}/crm.db-shm" ]; then files+=(crm.db-shm); fi
tar -czf "$BACKUP" -C "$DATA_DIR" "${files[@]}" && echo "backup: $BACKUP"
systemctl --user start crm-ai-business    # macOS: launchctl bootstrap gui/$(id -u) <plist>
```

Restaurar es el camino inverso: servicio detenido, archivos en `$DATA_DIR`, servicio
arrancado. Los tres archivos van juntos: `crm.db-wal` contiene cambios **ya confirmados** que
todavía no volcaron al `.db`. Si copiás **sólo** `crm.db`, el backup puede no reproducir lo
que el panel mostraba.

Los backups que viven **dentro** del directorio de datos son los que `--purge-data` borra
(§6.4); los que guardes fuera, no.

### 6.3 Actualizar de versión

El mismo comando, con la versión nueva: el instalador pinea, verifica el checksum y reemplaza
el binario de forma atómica.

```bash
export CRM_VERSION=1.0.0-rc.2
bash /tmp/install.sh --version "$CRM_VERSION"     # volvé a bajar /tmp/install.sh del tag nuevo
```

- El **archivo de entorno nunca se reemplaza**: tus valores (y tu base) sobreviven al
  upgrade.
- Si el binario **cambió**, el servicio se **recarga** en el mismo run (`systemctl --user
  restart` en Linux, `bootout`+`bootstrap` en macOS): `enable --now` no reinicia una unidad
  activa, y un plist no lleva versión. Sin eso, el host seguiría sirviendo el binario viejo.
- En **macOS**, si cambiáste el env, re-renderizá el plist con `--force` (launchd no relee el
  archivo).
- Después de un upgrade: `curl -s 127.0.0.1:3001/healthz`, el criterio del panel de §4 y la
  **re-auditoría de la allowlist** (§5.2).

> **Ojo con un detalle medido:** el binario **no responde `--version`** (el flag se ignora y
> arranca el servidor). Por eso, reinstalar la **misma** versión **no** es un no-op: el
> instalador avisa `exists but reports no readable version; installing <v> over it` y vuelve
> a descargar. Para saber qué versión tenés instalada, la referencia es el registro del run
> que la instaló (o el `sha256sum` del binario que anotaste); no hay comando que la pregunte.

### 6.4 Desinstalar

**Sin flags es un dry-run**: imprime cada acción y su destino, y no borra nada.

```bash
curl -fsSL -o /tmp/uninstall.sh \
  "https://raw.githubusercontent.com/egkike/crm-ai-business/v${CRM_VERSION}/scripts/uninstall.sh"
bash /tmp/uninstall.sh            # dry-run: no borra nada
bash /tmp/uninstall.sh --yes      # borra la huella del PROGRAMA y nada más
```

Salida real del dry-run (host sin instalación previa):

```text
uninstall: dry-run: nothing is removed (pass --yes to perform it)
uninstall:   platform:       linux
uninstall:   would stop:     the user-level systemd unit, when its file exists
uninstall: already absent: /home/<usuario>/.local/bin/crm-ai-business
uninstall: already absent: /home/<usuario>/.config/systemd/user/crm-ai-business.service
uninstall: would keep: /home/<usuario>/.local/share/crm-ai-business/crm.db (pass --purge-data to delete it)
uninstall: would keep: /home/<usuario>/.config/crm-ai-business/env (pass --purge-data to delete it)
uninstall: left: skill: /home/<usuario>/.hermes/skills/recepcionista-negocio
uninstall: note: user linger was not disabled: 'loginctl enable-linger' is host-wide and other user services may rely on it. Undo it with 'loginctl disable-linger $(id -un)' when nothing else needs it.
```

El contrato, completo:

| Flag | Qué borra | Gates |
|---|---|---|
| *(ninguno)* / `--dry-run` | nada: sólo imprime el plan | — |
| `--yes` | **la huella del programa**: binario + unidad/agente (y los logs del agente en macOS) | — |
| `--yes --purge-data` | además **la base**, sus sidecars `-wal`/`-shm`, los backups **dentro** del directorio de datos y el `.env` | doble: `--yes` **y** escribir `yes` en `/dev/tty` |
| `--yes --purge-skill` | además la skill en `${HOME}/.hermes/skills/recepcionista-negocio` | su propio `--yes` + confirmación en `/dev/tty` |

Cuatro cosas que el uninstaller **deja a propósito** y reporta con ruta exacta: los datos
sin `--purge-data`, la skill sin `--purge-skill`, los backups guardados **fuera** del
directorio de datos, y el **linger** del usuario. El gate de confirmación lee de `/dev/tty` y **nunca**
de stdin: `echo yes | bash uninstall.sh --yes --purge-data` **no puede** borrar nada. Una
confirmación rechazada cancela el run entero — no existe el estado «desinstalado a medias».
Con `--purge-data`, un `MCP_DB_PATH` que el producto no aceptaría (relativo, terminado en `/`,
con `?`/`#`, o `/`) también cancela todo.

**Antes de purgar, hacé el backup de §6.2.**

Y si querés deshacer también el efecto de host que el instalador dejó (§1.4):
`loginctl disable-linger $(id -un)`.

---

## 7. Acceso remoto al panel (opt-in)

El panel escucha en **loopback** y así se queda: el binario nunca se expone solo. Para
llegar desde otra máquina hay cuatro recetas documentadas, con sus invariantes, cómo
verificarlas y cómo revertirlas, en [`docs/remote-access.md`](remote-access.md):

| Receta | Cuándo |
|---|---|
| **Túnel SSH** (default) | Tenés SSH al host |
| **Tailcat** | Staff **sin** SSH (recomendada para ese caso; exige `--allow` por cliente) |
| **Caddy + HTTPS** | Querés nombre propio y TLS (expone a Internet: el login es el único control) |
| **Tailscale Serve** | Ya tenés tailnet con un círculo cerrado de dispositivos |

Reglas que no cambian con la receta: **una por vez**, el panel **nunca** en un puerto
público, y la cookie de sesión es `HttpOnly` + `SameSite=Strict` (mirá §1 de
`remote-access.md` para el detalle del esquema y de la cookie antes de elegir).

---

## 8. La receta del operador: salir de una denegación sostenida (RF13)

El login del panel tiene un **backoff creciente** y **no expira solo**. Entender la escalera
es lo que separa «espero un rato» de «esto no se destraba».

| Intentos fallidos consecutivos | Qué pasa |
|---|---|
| 1 a 5 | se rechazan con «el email o la contraseña no son correctos.» y el contador («intento 5 de 5») |
| 6.º y siguientes | **HTTP 429** con `Retry-After`: `demasiados intentos seguidos. volvé a intentar en 30 segundos.` |
| la espera | **30 s**, y **se duplica** con cada fallo nuevo: 30 s → 60 s → 120 s … con **tope de 15 min** |
| 15 min de denegación continua | el panel escribe **una línea de alerta** en el log (ver abajo) |

Números medidos en el código y en la corrida: umbral 5 (`LoginFailureThreshold`), base 30 s
(`LoginBackoffBase`), tope 15 min (`LoginBackoffMax`), episodio sostenido a los 15 min
(`LoginSustainedDenial`) — `internal/auth/throttle.go`. Verificado contra el binario
publicado: **el 6.º intento responde 429 con `Retry-After: 30` y el mensaje de arriba**, y
**el gate deniega aunque la contraseña sea la correcta** (la verifica sólo después de
permitir el intento).

**La salida no es esperar.** El contador no decae y el ladder no se reinicia: RF13 prohíbe el
lock-out **permanente**, y lo cumple por **acción del operador**, nunca por tiempo. Un
atacante que falla una vez por ventana mantiene el identificador denegado todo lo que quiera.

1. **Detectalo.** Linux: `journalctl --user -u crm-ai-business | grep 'ALERTA denegación sostenida'`;
   macOS: el archivo de log del agente. La línea tiene el prefijo greppable y el
   identificador **enmascarado**:

   ```text
   panel: ALERTA denegación sostenida: o****@demo.local lleva al menos 15 minutos denegado (throttled); el operador lo libera con `crm-ai-business setup --clear-login-attempts`
   ```

2. **Liberá la cuenta** con el comando del binario, en el host. El identificador es el
   **email** del panel (no el teléfono, que es la identidad de los canales):

   ```bash
   crm-ai-business setup --clear-login-attempts="$OWNER_EMAIL"
   ```

   ```text
   crm-ai-business setup: desbloqueado owner@demo.local; se borraron 8 intentos fallidos
   ```

   Se ejecuta **sola**, sin `--timezone` ni `--business-name`; borra el estado del gate de
   login de esa cuenta y **nada más** (no toca rol, contraseña ni datos del negocio). Corre
   contra la misma base que el servicio: si editáste `MCP_DB_PATH` en el env, exportalo
   antes (§3.3). Sobre una base inexistente se niega y **no crea** una base vacía.

3. **Verificá.** El login correcto vuelve a entrar (medido: `303` a `/` con la cookie de
   sesión). Si vuelve a fallar, el problema **no** es el gate: es la contraseña o la cuenta
   (`accounts.is_active`), y el mensaje del panel es a propósito el mismo para no ser un
   oráculo de cuentas.

Y una nota de higiene: cinco fallos que tipeaste vos (una contraseña que no te acordabas) se
resuelven con `clear-login-attempts` en segundos; cinco fallos **sin que nadie los tipee**
son la señal de que alguien está adivinando, y ahí lo que toca además es revisar el acceso
remoto (§7) y rotar la contraseña desde el panel.

---

## 9. Checklist de cierre: la demo

Con el servicio andando y el panel verificado, el recorrido de valor es el de
[`docs/demo.md`](demo.md):

- [ ] `GET /login` **200** y el CSS que enlaza **200** + `Content-Type: text/css` (§4). No
      alcanza con el 200 del login.
- [ ] `GET /healthz` → `{"status":"ok"}` y `GET /mcp` → **405** (POST-only).
- [ ] Entrás al panel con `${OWNER_EMAIL}` y la contraseña del §3.1, y el tablero (`/`) abre
      con título `Tickets · Panel interno` (demo F4).
- [ ] La zona horaria está guardada (§3.2): sin ella, los tools de reservas rechazan (demo F3).
- [ ] `register_client` por `/mcp` con un `X-Caller-Id` de prueba devuelve `created: true`
      (demo F1 §2) — o sea: el canal resuelve identidad y el RBAC responde.
- [ ] La allowlist de Hermes está aplicada en **las dos** plataformas y la prueba final de
      §5.2 pasa (pide terminal → se niega; pide catálogo → viene del CRM).
- [ ] El panel **no** está en un puerto público: `ss -ltn | grep ':3002'` muestra `127.0.0.1`
      o `::1`, nunca `0.0.0.0`.

---

## 10. Lo que NO se verificó en esta guía

Honestidad de alcance: esta guía se escribió sin una VPS limpia ni un host macOS a mano. Lo
que sigue **no** está verificado acá, y por eso no se afirma en ningún lado del documento.

**Verificado en esta corrida** (contra el release `v1.0.0-rc.1` publicado):

- `install.sh --help`, `uninstall.sh --help`, y `install.sh --dry-run` (con y sin versión,
  con `--download-timeout` inválido);
- la descarga real del release y la **verificación de checksum** con `sha256sum -c`,
  incluyendo el contenido del tarball y el tamaño del binario extraído;
- una instalación **real** en un sandbox (`--install-dir` + `HOME` temporales,
  `--no-service`): checksum verificado, binario instalado, aviso de `PATH`, línea de
  «next: setup …», y el `sha256sum` del instalado igual al del tarball;
- el paso opcional de la skill (`--install-skill`): escribe **un** archivo, idéntico al
  template versionado;
- el rechazo del `--wizard` sin terminal;
- el contrato del panel con el binario del release: **`/login` 200 + `/assets/*.css` 200
  `text/css`** (13.214 B), `GET /mcp` 405 y el `<title>` del login;
- el bootstrap completo (`setup --create-owner`, `setup --timezone`) y el login real (303 a
  `/`);
- la escalera del throttle: 5 fallos tolerados, **6.º → 429 + `Retry-After: 30`**; denegación
  aun con contraseña correcta; la línea de **denegación sostenida** (sembrada a 20 min para
  forzarla) y `setup --clear-login-attempts` devolviendo el login;
- el `uninstall --yes` en el sandbox: borra el binario, reporta lo que deja.

**No verificado acá** (necesita un host que no tuve, o un tramo que no es de esta guía):

- **el cronómetro de < 30 min sobre una VPS recién creada**: no se midió end-to-end. Lo
  medido es el paso §2 (**4,73 s** en este host, con red rápida) y que no hay pasos ocultos;
  el tramo largo es Hermes (§5);
- **el servicio systemd de usuario arrancando de verdad** (lo instalé con `--no-service`,
  para no tocar este host): la unidad, `systemd-analyze verify`, `enable --now` y el
  `Restart=on-failure` están cubiertos por el suite offline y por el smoke de CI, no por esta
  corrida;
- **la persistencia del `loginctl enable-linger`** a través de un logout real, y su reversión;
- **la ruta de macOS completa** (plist, `launchctl bootstrap`, logs del agente): no hay host
  macOS acá; la guía transcribe el contrato implementado y lo que el instalador imprime, y el
  smoke corre en macOS en CI;
- **el gate interactivo de `--purge-data` / `--purge-skill`** (escribir `yes` en `/dev/tty`):
  no se ejercitó, porque purgar datos reales no es algo que se pruebe de paso. El suite lo
  pinea con un pty real;
- **los comandos de Hermes** (`hermes tools list/disable --platform …`) y la prueba final del
  canal: están verificados contra Hermes v1.0.2 por el owner (`docs/pairing.md` §6), no por
  esta guía; y el pareo de WhatsApp/e-mail sigue con su estado de verificación propio
  (`docs/pairing.md` §2 y §3);
- **las recetas de acceso remoto**: cada una tiene su propia sección «Lo que está verificado
  y lo que no» en [`docs/remote-access.md`](remote-access.md);
- **la versión `1.0.0` estable**: hoy sólo existe la pre-release `v1.0.0-rc.1`. La guía queda
  pineada a `${CRM_VERSION}`: cuando se publique otra, el comando es el mismo.

La prueba **del camino de instalación** como tal es
[`scripts/install-smoke.sh`](../scripts/install-smoke.sh)
(CI, Linux y macOS): instala el release publicado, verifica el panel con el criterio fuerte,
desinstala y falla si queda algo.
