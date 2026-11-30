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
# verificado 2026-11-30 sobre la plataforma telegram
hermes tools disable terminal
hermes tools disable file
hermes tools disable code_execution
hermes tools disable web
hermes tools disable browser
hermes tools disable image_gen
hermes tools disable tts
hermes tools disable connections
hermes tools disable vision
hermes tools disable session_search
hermes tools disable delegation
hermes tools disable cronjob
hermes tools disable computer_use
```

- Quedan habilitados: `skills`, `todo`, `memory`, `clarify` — más el MCP del negocio.
- Repetí `hermes tools list --platform telegram` al terminar: si alguno de la lista de
  arriba sigue habilitado, el bot puede escribir la base sin pasar por las tools.
- Auditá de nuevo **después de cada upgrade del runtime** y después de volver a parear el
  canal: la allowlist es la mitigación del tool boundary del runtime (riesgo R1, issue
  upstream #147647).

### 4.6 Sembrar la cuenta del dueño

El identificador del §4.4 tiene que resolver a una cuenta interna. Hasta que exista el
comando de bootstrap (F4: `crm-ai-business setup --create-owner`), sembralo con SQL sobre
la base del servidor:

```sql
INSERT INTO accounts (id, name, phone, email, role, is_active)
VALUES (<uuid>, 'Dueño', '<tu-teléfono-verbatim>', 'dueno@example.com', 'owner', 1);
```

- `phone` byte-exact y `email` en minúsculas (identificador de login UNIQUE).
- Verificá la resolución por HTTP antes de seguir: un `curl` al `/mcp` con tu teléfono
  como `X-Caller-Id` descubre el catálogo interno (20 tools); un teléfono
  desconocido recibe `-32000`.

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

## 6. La allowlist de herramientas — obligatoria

El gateway de Hermes arranca con acceso amplio por defecto. Antes de dar el canal a
clientes, restringí las herramientas por plataforma a lo indispensable:
el MCP de este negocio + `skills`, `clarify`, `memory`, `todo`.

**Todo lo demás se deshabilita**, incluido `terminal`, `file`, `code_execution`, `web`,
`browser`, `image_gen`, `tts`, `connections`, `vision`, `session_search`, `delegation`,
`cronjob`, `computer_use` y los plugins que no uses: cualquiera de ellos puede escribir la
base sin pasar por las herramientas del negocio. Los comandos exactos y su verificación
están en §4.5.

- Auditá con la lista de herramientas de la plataforma antes y después de cada upgrade
  del runtime o de volver a parear el canal.
- Probá que el límite funciona: pedile al bot que ejecute un comando de terminal (debe
  responder que no tiene esa herramienta) y después pedile el catálogo (debe responder
  con datos del negocio).

El procedimiento completo y su verificación viven en la documentación de instalación
(RF20); esta sección es el recordatorio operativo.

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
