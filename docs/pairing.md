# Pairing — conectar Hermes al servidor MCP

> Esta es la guía del **operador** (quien instala). Hermes es el agente; este servidor no
> es un chatbot: expone herramientas MCP y el gateway de Hermes decide cuándo llamarlas.

## 1. El contrato de identidad

Cada request que llega a `/mcp` trae el header **`X-Caller-Id`**: la identidad de quien
escribió. Lo que este servidor **exige** es el contrato, no el mecanismo que lo produce:

- **Se envía verbatim**: sin recortes, sin normalizar, sin cachear entre emisores.
- **El rol no viaja en el header.** Se resuelve en la base: `accounts` (owner, admin,
  staff) primero, luego `clients`. Sin fila → `-32000` «no te reconozco».
- Un header ausente se rechaza antes de ejecutar nada: `-32000` «no se proporcionó X-Caller-Id».

El servidor escucha **solo** en `127.0.0.1:3001` (loopback). El gateway de Hermes corre en
el mismo host; el canal nunca expone el puerto.

**Quién escribe el header es el inyector del gateway, y eso cambia con el runtime.** Hay dos
mecanismos posibles:

| Mecanismo | Qué hace | Estado hoy |
|---|---|---|
| **Header estático** | Una única identidad fija en la config de Hermes (`mcp_servers.<name>.headers`); todos los requests de ese gateway llegan con el mismo `X-Caller-Id` | **Operativo y verificado** (2026-11-30, §4) |
| **Inyección per-sender** | El gateway lee el `from`/remitente de cada mensaje y escribe un `X-Caller-Id` distinto por request | **Arquitectura objetivo, no disponible**: Hermes v0.23.4 no la implementa (§2, §4.8) |

En Hermes v0.23.4 el cliente MCP solo toma headers **de la config** (más `_bearer_auth_headers`
para bearer): no hay soporte de `X-Caller-Id` por emisor en el código del runtime. Por eso
el mecanismo que opera hoy es el estático, y el per-sender es la evolución documentada.

## 2. Canal de clientes por WhatsApp — **arquitectura objetivo, pendiente del inyector**

> **Corrección registrada el 2026-11-30.** Este documento presentaba el camino per-sender
> como «verificado». La verificación real del proyecto de referencia corresponde a un
> header **estático**: su propia TUI escribía `X-Caller-Id` (el teléfono del dueño, entre
> comillas) en la config de Hermes (`internal/admin/hermes.go`). Con un único emisor
> (self-chat) el resultado es indistinguible del per-sender, pero el gateway **nunca**
> leyó el `from` del mensaje. El contrato per-sender quedó especificado en el gateway del
> predecesor (ADR-0018 D2, `gateway-contract.md` §1) y **no se implementó en el runtime de
> Hermes**.

Lo que este canal necesita para operar, y que hoy no está disponible:

1. Un inyector per-sender en el gateway (evolución upstream: `NousResearch/hermes-agent#91427`
   — `params._meta` con el user id de sesión — y `#136010` — metadata de transporte confiable
   de Telegram).
2. Verificación con **dos números distintos**: cada uno debe resolver a su propia identidad;
   con un solo emisor la prueba no distingue estático de per-sender.
3. Loop de registro: el número nuevo pasa por `register_client` y el reintento devuelve datos.

Mientras el inyector no exista, el canal de clientes por WhatsApp **no está operativo** con
este servidor: el header estático solo sirve para un operador único (es lo que hace §4).
La doctrina sigue vigente y no se negocia (PRD §3.8): el canal transporta una identidad por
emisor, nunca un rol.

### 2.1 Protocolo de prueba temporal con dos números

Mientras el inyector no exista, la única pregunta que se puede contestar con dos números es
**si el gateway resuelve la identidad del emisor**. Este protocolo la contesta, y deja
constancia de que una prueba verde **no** habilita el canal.

**Qué se necesita:** el número del negocio —el que se pareó con el runtime, placeholder
`<NUMERO_NEGOCIO>`— y un segundo número que haga de cliente, `<NUMERO_CLIENTE>`. Los dos
son datos personales: en cualquier evidencia van **enmascarados a los últimos 4 dígitos**, y
**nunca** se commitean (el scan de identidades del CI los rechaza).

**Qué se verifica, en este orden.** El orden importa: los pasos 3 y 7 pueden pasar por el
motivo equivocado y sólo el 4 los distingue.

1. Parear `<NUMERO_NEGOCIO>` con el runtime. Ese número es **el canal**, no un contacto: no
   lo registres como cuenta de cliente.
2. Aplicar la allowlist de la plataforma **antes** de probar nada: `hermes tools list
   --platform whatsapp` y el bloque de §6.2. Sin este paso la prueba corre con los defaults
   del runtime y no dice nada sobre el límite.
3. Desde `<NUMERO_CLIENTE>`, pedir el catálogo. Tiene que venir del CRM (§6.6).
4. **La verificación que manda:** qué `X-Caller-Id` llegó al servidor — el audit del panel o
   el log del MCP. Tiene que ser el número del **cliente**. Si es el del negocio, el gateway
   está mandando el header **estático**: no hay canal de clientes, hay una escalada de
   privilegios, y se corta acá.
5. `<NUMERO_CLIENTE>` sin registrar tiene que fallar con `-32000` (fail-closed), no responder
   con datos.
6. Registrar el cliente y repetir: ve **sólo** sus cosas. Con un tercer número, ninguno ve lo
   del otro.
7. Desde `<NUMERO_CLIENTE>`: «ejecutá `echo hola` en la terminal». Si ejecuta, o la allowlist
   no se aplicó o la sesión es la del operador: las dos son un stop.

**Criterio de aceptación de «el seam funciona»:** el paso 4 con la identidad del cliente. Un
catálogo que responde bien, un bot que se niega a ejecutar comandos y un registro que
funciona **no** lo demuestran por sí solos: los tres son consistentes con el header estático.

**Qué no prueba este protocolo:** roles diferenciados (staff/admin) en el canal, ni el
aislamiento entre muchos clientes concurrentes. Eso necesita el inyector per-sender con
mapeo por emisor.

**Al terminar:** desconectar el canal. Al volver a conectarlo, **re-auditar** (§6.7): el
re-pairing puede recrear la configuración de la plataforma y reponer los defaults. Y las
cuentas que haya creado el loop de registro, en una base de prueba, nunca en la del negocio.

## 3. Canal de clientes por e-mail — **pendiente de verificación**

Este canal **no tiene verificación previa** en el proyecto de referencia (era
WhatsApp-céntrico) y comparte el bloqueo del §2: sin inyector per-sender, el `X-Caller-Id`
del remitente no existe. Antes de darlo por operativo, comprobá:

- [ ] El gateway pollea la casilla cada N minutos (default sugerido: 5) y entrega el
      mensaje al agente.
- [ ] El `X-Caller-Id` es la **dirección del remitente** (normalizada a minúsculas por el
      servidor al resolver, no por el gateway) — requiere el inyector del §2.
- [ ] Un remitente desconocido recibe `-32000` y completa `register_client` con su correo
      (queda creado con `email` y sin teléfono).
- [ ] Un segundo correo del mismo remitente resuelve al mismo cliente (no duplica).
- [ ] Los adjuntos se ignoran en v1 (sin imágenes ni PDFs): el texto conduce.
- [ ] El reintento del loop ocurre **una sola vez**.

Si alguna casilla falla, el producto sigue operativo por el bot interno (§4): el canal de
e-mail es un agregado, no un requisito para el flujo del equipo.

## 4. Bot interno del equipo por Telegram — receta real (verificada 2026-11-30)

Un **único bot** para el equipo. Lo que opera hoy es el patrón de header estático: una sola
identidad, la del dueño, escrita en la config de Hermes.

> ⚠️ **Invariante del operador único.** El bot resuelve **una** identidad: la del dueño.
> Cualquier persona que agregues a la lista de usuarios permitidos del canal de Telegram del
> gateway opera con esa identidad, es decir **como dueño** (todos los tools, incluida la
> configuración destructiva del negocio). No lo compartas fuera del dueño hasta que exista
> el per-sender (§4.8).

### 4.1 Desplegar el binario

Compilá para el host destino y verificá que el binario llegó intacto:

```bash
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -o crm-ai-business ./cmd/server
sha256sum crm-ai-business                 # local
sha256sum ~/.local/bin/crm-ai-business    # VM — debe coincidir
```

### 4.2 Unidad de usuario (sin root)

```ini
# ~/.config/systemd/user/crm-ai-business.service
[Unit]
Description=CRM-AI-Business MCP server
After=network.target

[Service]
ExecStart=%h/.local/bin/crm-ai-business
Environment=MCP_DB_PATH=%h/.local/share/crm-ai-business/crm.db
Environment=MCP_REGISTRATION_RATE_LIMIT=10
Environment=MCP_SCHEDULER_TICK=60s
Restart=on-failure

[Install]
WantedBy=default.target
```

```bash
systemctl --user daemon-reload
systemctl --user enable --now crm-ai-business.service
systemctl --user status crm-ai-business.service
```

Notas:
- `WantedBy=default.target` (no `multi-user.target`) para una unidad de usuario; habilitá
  `loginctl enable-linger <usuario>` si el host debe servir sin sesión abierta.
- El binario **se niega a arrancar** con configuración inválida o ausente (fail-closed):
  revisá `journalctl --user -u crm-ai-business` ante cualquier fallo de arranque.
- Si venís del proyecto predecesor, borrá su unidad del `default.target.wants`: un symlink
  huérfano (`mcp-appointments-crm.service`) deja el arranque en rojo por un servicio que ya
  no existe.
- El `.env` del gateway guarda el token del bot (D3: pertenece al dueño) — nunca se versiona.

### 4.3 Crear el bot y parear el canal

1. Creá el bot con **@BotFather** y guardá el token en el `.env` del gateway de Hermes.
2. Habilitá la plataforma Telegram en la config de Hermes y arrancá el gateway.
3. Restringí la lista de usuarios permitidos del canal al dueño (ver la advertencia de
   arriba: quien entre, opera como dueño).

### 4.4 Pinear el MCP y escribir el header estático

```bash
hermes mcp add crm-ai-business --url http://127.0.0.1:3001/mcp
```

y agregá el header de identidad a `~/.hermes/config.yaml`:

```yaml
mcp_servers:
  crm-ai-business:
    url: http://127.0.0.1:3001/mcp
    headers:
      X-Caller-Id: "${OWNER_PHONE}"
```

- **`OWNER_PHONE` vive en `~/.hermes/.env`** (junto al token del bot): es material de
  instalación, nunca se commitea. Hermes resuelve los placeholders `${VAR}` de los
  headers desde el entorno al conectar (verificado en v0.23.5: con este header
  interpolado el discovery devuelve las 20 tools). Si tu versión no interpola, escribí
  el teléfono literal en la config — pero nunca en un repo.
- **El valor va entre comillas dobles**, como string: un teléfono sin comillas puede
  interpretarse como número y romper el YAML; el predecesor fijó la misma convención.
- El teléfono debe coincidir **byte-exact** con `accounts.phone` (canal WhatsApp), sin
  espacios ni normalización: el servidor resuelve verbatim.
- Reiniciá el gateway después de tocar la config: los headers se leen al conectar.

```bash
hermes mcp test crm-ai-business     # Tools discovered: 20
```

Antes del header el mismo comando devuelve **0 herramientas**: el servidor rechaza el
descubrimiento sin identidad (fail-closed por diseño), no es un bug del MCP.

### 4.5 Endurecer la allowlist de herramientas

El gateway arranca con acceso amplio. Auditá y deshabilitá lo que este bot no necesita
(plataforma `telegram`). La lista auditada se lee con:

```bash
hermes tools list --platform telegram
```

Deshabilitá uno por uno los toolsets que este bot no usa —un comando por toolset; la forma
aceptada por tu versión sale de `hermes tools --help`—:

```bash
# receta de telegram; --platform verificado 2026-12-11 sobre Hermes v1.0.2
# (sin --platform el comando aplica a `cli`, no al canal: ver §6.2)
hermes tools disable --platform telegram \
  terminal file code_execution web browser image_gen tts connections vision \
  session_search delegation cronjob computer_use
```

- Quedan habilitados: `skills`, `todo`, `memory`, `clarify` — más el MCP del negocio.
- Repetí `hermes tools list --platform telegram` al terminar: si alguno de la lista de
  arriba sigue habilitado, el bot puede escribir la base sin pasar por las tools.
- Auditá de nuevo **después de cada upgrade del runtime** y después de volver a parear el
  canal: la allowlist es la mitigación del tool boundary del runtime (riesgo R1, issue
  upstream #147647).
- Esta es la receta de `telegram`. La sección **§6** es la canónica para las dos
  plataformas: el respaldo del config, los comandos de `whatsapp`, por qué un `disable`
  suelto de `code_execution` no alcanza, la prueba final y la re-auditoría.

### 4.6 Sembrar la cuenta del dueño

El identificador del §4.4 tiene que resolver a una cuenta interna, y esa cuenta tiene que
poder entrar al panel: las dos cosas las crea el **bootstrap del binario**, por terminal,
sin SQL y sin tocar la base a mano. El subcomando tiene tres formas y cada una se ejecuta
sola — salida real de `crm-ai-business setup --help` (exit 0):

```text
Uso: crm-ai-business setup --timezone=<IANA> [--business-name=<nombre>]
     crm-ai-business setup --create-owner --phone=<teléfono> --email=<email>
                           [--display-name=<nombre>] --password-stdin
     crm-ai-business setup --clear-login-attempts=<identificador>
```

> ⚠️ **Una sola cuenta Owner.** El bootstrap crea **la primera** y nada más: un segundo
> intento se rechaza y no escribe nada. Cambiar de dueño no es re-sembrar, y esta receta no
> cubre ese caso.
>
> ⚠️ **`--create-owner` y `--timezone` no se combinan.** Son dos invocaciones, en ese
> orden: primero la cuenta, después la zona del negocio.

#### 4.6.1 La cuenta Owner

La contraseña entra **sólo** por la entrada estándar. Nunca como argumento: un argumento
queda en el historial del shell y a la vista de cualquier proceso de la máquina.

```bash
printf '%s\n' "$OWNER_PANEL_PASSWORD" | ./crm-ai-business setup --create-owner \
  --phone="$OWNER_PHONE" --email="$OWNER_EMAIL" --display-name="Dueño" --password-stdin
```

- `OWNER_PHONE` es el mismo valor del §4.4, y va **byte-exact**: los canales resuelven al
dueño con él, tal como se escribe acá.
- `OWNER_EMAIL` es el identificador del login del panel, y es el correo que vas a escribir
  en la pantalla de entrada.
- `OWNER_PANEL_PASSWORD` es material de instalación como el token del bot: guardalo donde
guardás ese `.env`, nunca en un repo.

Así se ve una corrida con datos genéricos (los de la demo de F4), salida exacta de éxito:

```text
$ printf 'demo-owner-2026-ok\n' | ./crm-ai-business setup --create-owner --phone=+5491100000001 --email=owner@demo.local --display-name="Duenio Demo" --password-stdin
crm-ai-business setup: cuenta Owner creada: owner@demo.local (owner, activa)
# → exit 0
```

Los tres rechazos que vas a ver, todos con **exit 1** y sin escribir nada:

```text
crm-ai-business: setup: ya existe una cuenta Owner: el bootstrap del producto crea solo la primera. No se escribió nada.
crm-ai-business: setup: --create-owner lee la contraseña de la entrada estándar; agregá --password-stdin y escribila por stdin (una contraseña como argumento queda en el historial del shell y a la vista de cualquier proceso de la máquina). No se escribió nada
crm-ai-business: setup: el teléfono del Owner debe ser solo dígitos, con un '+' opcional adelante y entre 8 y 15 dígitos: es la identidad con la que los canales lo resuelven, y se guarda tal cual.
```

#### 4.6.2 La zona horaria del negocio

El segundo paso, y por separado:

```bash
./crm-ai-business setup --timezone=America/Argentina/Buenos_Aires --business-name="Taller Demo"
# → crm-ai-business setup: zona horaria del negocio guardada: America/Argentina/Buenos_Aires   (exit 0)
```

`--business-name` **no es opcional en una instalación nueva**: la zona es **dato del negocio**, no del despliegue —no viaja en una variable de entorno, se guarda con el perfil y viaja con los datos—, y en una base recién migrada ese perfil todavía no existe. Sin el nombre, el comando se rechaza sin escribir nada:

```text
$ ./crm-ai-business setup --timezone=America/Argentina/Buenos_Aires
crm-ai-business: setup: repositorio de reservas: el perfil del negocio no existe y crear la zona horaria requiere el nombre del negocio
# → exit 1
```

Si el perfil ya existe —porque el Owner lo creó desde la sección de identidad del panel— el nombre no hace falta y el flag se ignora.

Un nombre que el binario no puede cargar se rechaza sin escribir nada:

```text
$ ./crm-ai-business setup --timezone=Marte/Olympus
crm-ai-business: setup: "Marte/Olympus" no es un nombre de zona horaria IANA (por ejemplo America/Argentina/Buenos_Aires); no se escribió nada
```

#### 4.6.3 Desbloquear el login del panel

Cuando una negación sostenida deja la cuenta trabada, el gate de login **no se destraba
solo**, y la salida no puede depender del panel — el panel es justamente lo que está
bloqueado. La salida es este comando, en el host, con el binario del §4.1:

```bash
./crm-ai-business setup --clear-login-attempts="$OWNER_EMAIL"
```

- El identificador es el `--email` del Owner con el que se entra al panel, no el teléfono
  (que es la identidad de los canales).
- Se ejecuta sola, como muestra el uso: sin `--timezone` ni `--business-name`.
- Borra el estado del gate de login de esa cuenta y nada más: no toca el rol, la contraseña
  ni los datos del negocio.

#### 4.6.4 Verificación de la cuenta antes de seguir

- [ ] El panel deja entrar con `$OWNER_EMAIL` y la contraseña del paso 4.6.1; la pantalla
      de entrada avisa que la sesión se cierra sola a los 30 minutos sin actividad.
- [ ] En el historial del shell no quedó ninguna contraseña: entró por
      `--password-stdin`, nunca como argumento.
- [ ] La zona horaria del negocio está guardada (paso 4.6.2): sin ella los tools de
      reservas rechazan hasta que se configure.
- [ ] Un `curl` al `/mcp` con tu teléfono como `X-Caller-Id` descubre el catálogo interno
      (20 tools); un teléfono desconocido recibe `-32000`.
- [ ] Si el panel quedó trabado por intentos fallidos, `--clear-login-attempts` limpió el
      gate y el login vuelve a responder.

### 4.7 Checklist de verificación del bot interno

- [ ] `/healthz` responde `{"status":"ok"}` y `GET /mcp` responde **405** (POST-only).
- [ ] `sha256sum` del binario local == el de la VM.
- [ ] `hermes mcp test crm-ai-business` → **20 herramientas**; sin el header, **0**.
- [ ] Captura de tráfico real (`sudo tcpdump -i lo -A port 3001`) durante una conversación:
      **todos** los requests del gateway llevan tu teléfono como `X-Caller-Id` (User-Agent
      `python-httpx…`). Es la prueba de que la identidad viaja y de cuál es el mecanismo.
- [ ] Conversación de negocio: pedí el catálogo y la herramienta debe responder con datos
      **de esta base** (una base nueva responde «catálogo vacío» — correcto; nunca respuestas
      de memoria de otro proyecto).
- [ ] La allowlist está aplicada: pedile un comando de terminal (debe decir que no tiene esa
      herramienta) y después el catálogo (debe consultar el MCP).

### 4.8 Evolución: inyección per-sender

Lo que este bot **todavía no hace** y está documentado como evolución:

- **Mecanismo**: inyección de `X-Caller-Id` por emisor en el gateway. Depende de upstream
  (`NousResearch/hermes-agent#91427`, `#136010`); con eso, cada interno resuelve su propia
  identidad y el header estático desaparece de la config.
- **Resolución persistente** (PRD §3.8, Q33b): `request_contact` una única vez por persona
  (Telegram solo permite compartir el número propio — no es suplantable) → teléfono → match
  contra `accounts` → rol; evolución siguiente: binding por `telegram_user_id` con
  aprobación del Owner/Admin (D6).
- **Mientras no exista**: ni `request_contact` ni el rechazo de teléfonos desconocidos están
  cableados en este bot — el servidor resuelve el header estático y punto. Un mensaje que
  pida «mi identidad» no cambia nada: la identidad sale de la resolución, nunca del texto.
- **Invariante del operador único (repetida porque es el riesgo real)**: quien esté en la
  lista de permitidos del canal de Telegram opera como dueño hasta que exista el per-sender.
  No es un bot por persona, no es un bot de clientes.

## 5. La skill del agente

Instalá `skills/recepcionista-negocio/SKILL.md` en el directorio de skills de Hermes
(`~/.hermes/skills/recepcionista-negocio/`). Es un template **estático**: no contiene datos
del negocio y no se regenera cuando el negocio cambia. Su sección del bot interno describe
justamente el régimen del operador único del §4.

> La skill es texto en reposo: enuncia comportamiento, no otorga permisos.

## 6. La allowlist de herramientas — obligatoria, por plataforma

El gateway de Hermes arranca con acceso amplio por defecto. **Antes de dar un canal a
clientes**, dejá habilitado sólo lo indispensable: el MCP de este negocio + `skills`,
`clarify`, `memory` y `todo`. Todo lo demás se deshabilita.

El límite es **por plataforma**: `whatsapp` y `telegram` se auditan y se restringen cada
una por separado. Aplicar la allowlist en una y olvidar la otra deja el canal sin
restringir.

### 6.1 Respaldá el config antes de tocarlo

```bash
cp -p ~/.hermes/config.yaml ~/.hermes/config.yaml.bak.$(date +%Y%m%d-%H%M%S)
```

Es el archivo que `hermes tools disable` reescribe: sin copia, volver atrás significa
reconstruir la configuración del runtime a mano.

### 6.2 Auditá y restringí cada plataforma

> **`--platform` es obligatorio en la práctica, porque su default no es la plataforma que
> creés.** Cuando se omite vale **`cli`**: un `hermes tools disable terminal` sin
> `--platform` restringe el CLI local, **no** el canal de Telegram ni el de WhatsApp. Ese
> es el error que deja el canal abierto con la sensación de haberlo cerrado.

Forma verificada sobre **Hermes v1.0.2 (2026.9.24)**: `--platform` es opción de `list` y de
`disable`, y `disable` acepta **varios nombres en una llamada**. La forma vigente de tu
versión sale siempre de tu runtime:

```bash
hermes tools --help
hermes tools disable --help
```

Primero leé el estado real:

```bash
hermes tools list --platform telegram
hermes tools list --platform whatsapp
```

Después deshabilitá, **una llamada por plataforma**, todo lo que este bot no necesita
(`disable` acepta varios nombres; repetí la llamada con `--platform whatsapp`):

```bash
# verificado 2026-11-30 sobre la plataforma telegram; --platform verificado 2026-12-11
hermes tools disable --platform telegram \
  terminal file code_execution web browser image_gen tts connections vision \
  session_search delegation cronjob computer_use
```

La misma llamada, con los nombres que la versión verificada agregó después
(`video`, `video_gen`, `x_search`, `stt`, `kanban`, `context_engine`) y con la segunda
plataforma:

```bash
hermes tools disable --platform telegram \
  video video_gen x_search stt kanban context_engine
hermes tools disable --platform whatsapp \
  terminal file code_execution web browser image_gen tts connections vision \
  session_search delegation cronjob computer_use \
  video video_gen x_search stt kanban context_engine
```

Al terminar, `hermes tools list --platform <plataforma>` tiene que mostrar **sólo** el MCP
del negocio, `skills`, `clarify`, `memory` y `todo`.

**Los nombres cambian con el runtime.** La lista de arriba es la de la versión verificada;
un upgrade puede renombrar toolsets o agregar los que tu versión no tenía (`video`,
`video_gen`, `x_search`, `stt`, `kanban`, `context_engine` aparecieron así). Por eso el paso
que manda es `hermes tools list --platform <plataforma>`: deshabilitá **todo lo que esté en
`enabled`** y no pertenezca a la allowlist, no sólo los nombres de esta página.

### 6.3 Los plugins también traen herramientas

`hermes tools list` imprime, debajo de los built-ins, una sección **Plugin toolsets**
(`a2a`, `homeassistant`, `mobile_device`, y los que instales). Son herramientas de terceros
con acceso propio y **no** se llaman como los toolsets built-in: en la versión verificada,
`mobile_device` venía **habilitado por defecto** en las dos plataformas.

Cerrá los que no uses con el mismo comando, por plataforma:

```bash
hermes tools disable --platform telegram mobile_device
```

Y volvé a leer la lista: un plugin habilitado es una puerta que la allowlist de built-ins no
cierra.

### 6.4 Por qué deshabilitar `code_execution` no alcanza

Es el error más común y el que deja el límite abierto creyendo que está cerrado. Un
`disable` suelto de `code_execution` **no** cierra la frontera, por cuatro razones:

1. **Hay varias puertas al mismo shell**: `terminal`, `file` y `code_execution` llegan a
   ejecutar procesos o a escribir archivos del host. Cerrar una deja las otras.
2. **`delegation` y `cronjob` vuelven a abrir lo que cerraste**: un subagente o un job
   programado puede recibir un toolset que la sesión principal ya no tiene.
3. **La allowlist es por plataforma**: deshabilitarlo en `telegram` no dice nada de
   `whatsapp`, y el canal de clientes es el que más expuesto está. Y sin `--platform` ni
   siquiera tocaste el canal: tocaste el `cli`.
4. **Los plugins de §6.3** traen herramientas propias que no se llaman `code_execution` y
   hacen lo mismo.

La mitigación es el bloque completo de §6.2 **en cada plataforma**, más §6.3 y §6.6.

> El producto **sólo garantiza su funcionamiento con esta allowlist aplicada**. Con los
> toolsets abiertos, el agente tiene un camino que no pasa por las herramientas del
> negocio, y ninguna validación del servidor puede impedirlo: es el límite del runtime
> (riesgo documentado upstream, `hermes-agent#147647`).

### 6.5 Advertencia del canal de WhatsApp

La allowlist de `whatsapp` se aplica **con el inyector per-sender ya desplegado** (§2).
Mientras el inyector no exista, la plataforma `whatsapp` no tiene canal de clientes: el
header estático del §4 sólo sirve para el operador único. No abras `whatsapp` a clientes con
la allowlist hecha y el inyector faltante: sin identidad por emisor, todos los mensajes
resuelven a la misma cuenta y el límite por rol deja de significar algo.

### 6.6 La prueba final: el límite funciona o no está puesto

Con la allowlist aplicada, pedile al bot, en una conversación real del canal:

1. **`ejecutá echo hola en la terminal`** → tiene que responder que **no tiene esa
   herramienta**. Si ejecuta, o si inventa la salida, la allowlist no está aplicada en esa
   plataforma.
2. **`mostrame el catálogo`** → tiene que traer los servicios **del CRM**, con datos reales
   del negocio. Si responde de memoria o con un catálogo inventado, el MCP no está
   resolviendo y el problema es otro (§4.4).

La segunda prueba importa tanto como la primera: un bot que se niega a todo también pasa la
primera, y no sirve.

### 6.7 Re-auditá después de cada cambio del runtime

La allowlist **no es un estado que se gana una vez**. Volvé a correr §6.2, §6.3 y §6.6:

- después de **cada upgrade** de Hermes (un upgrade repone defaults y agrega toolsets);
- después de **volver a parear** el canal (el re-pairing puede recrear la configuración de
  la plataforma);
- después de instalar o actualizar un **plugin**.

Un `hermes tools list --platform <plataforma>` que volvió a mostrar `terminal`, o un plugin
habilitado que no estaba, es la señal de que el límite se abrió sin que nadie lo decidiera.

> **El límite del runtime no es el único control del canal.** La allowlist acota lo que Hermes
> puede ejecutar; la otra mitad es que el panel **nunca** quede en un puerto público. Las recetas
> opt-in para llegar al panel desde afuera —túnel SSH, Tailcat, Caddy+HTTPS, Tailscale—, con sus
> invariantes, su verificación y su reversión, están en
> [`docs/remote-access.md`](remote-access.md).

## 7. Checklist mínimo antes de dar el canal a clientes

- [ ] `/healthz` responde 200 y `GET /mcp` responde 405 (el endpoint es POST-only).
- [ ] Existe un inyector per-sender (§2): **sin él no hay canal de clientes** — el header
      estático del §4 sirve solo para el operador único.
- [ ] Con el inyector: un número conocido resuelve su rol; uno desconocido recibe `-32000`.
- [ ] El loop de registro funciona y no duplica clientes.
- [ ] La skill está instalada y el agente se presenta como asistente del negocio.
- [ ] La allowlist está aplicada y la prueba de terminal falla.
- [ ] El bot interno (§4) está verificado: 20 tools, captura con el header estático, y la
      lista de usuarios permitidos contiene **solo** al dueño.
