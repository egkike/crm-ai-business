# Acceso remoto al panel — recetas opt-in

El binario sirve **siempre** en loopback: el MCP en `127.0.0.1:3001` y el panel interno en
`127.0.0.1:3002`. Para llegar al panel desde otra máquina hay que montar algo **alrededor**
del proceso; nada de eso es parte del producto (PRD §3.3, RF21).

Este documento es la referencia única de esas recetas: **túnel SSH** (por defecto),
**Tailcat** (recomendada para staff sin acceso SSH), **Caddy+HTTPS** y **Tailscale**. Cada una
declara cuándo usarla, sus pasos, sus invariantes, **cómo verificarla** y **cómo revertirla**;
al final de cada una, qué se midió y qué quedó sin verificar.

> **Ninguna de las cuatro está probada de punta a punta.** Lo medido en la VM del owner está
> escrito como medición; lo que no se ejecutó está escrito como lo que es. Este documento no
> vende una receta como funcionando: la vista de cada receta dice qué falta para poder
> afirmarlo. Las cuatro son **opt-in**: elegís una, la verificás, y si no la querés la
> revertís.

---

## 1. La invariante que ninguna receta cambia

Cualquiera sea la receta, el proceso sigue escuchando **sólo** en loopback. Antes y después de
montar algo, en el host que corre el panel:

```bash
# filtrado por puerto: así se lee el binding del producto, sin ruido del resto del host
ss -ltn '( sport = :3001 or sport = :3002 )'
# LISTEN 0 4096 127.0.0.1:3001 0.0.0.0:*
# LISTEN 0 4096 127.0.0.1:3002 0.0.0.0:*
```

Y la forma negativa, que es la que de verdad importa:

```bash
ss -ltn | grep -E '0\.0\.0\.0:(3001|3002)\b' && echo 'ROTO: binding público' || echo 'ok: sólo loopback'
```

Si aparece `0.0.0.0:3002` (o `[::]:3002`), alguien cambió el binding del binario: **cortá ahí**,
el problema no es de la receta. Los puertos salen de `MCP_PORT`/`PANEL_PORT` (defaults 3001 y
3002); la dirección no es configurable a propósito (`cmd/server/main.go:874` y `:912`).

### Cómo leer `ss` en un host con Tailscale: el peer API no es el panel

En un host que corre Tailscale, `ss -ltn` muestra **además** el listener propio de `tailscaled`
sobre la dirección de la tailnet, en un **puerto efímero** (medido en la VM del owner como
`<IP_TAILNET>%tailscale0:<PUERTO_EFIMERO>` y su equivalente IPv6 con el mismo sufijo de
interfaz), con proceso `tailscaled`:

```text
# esperado en CUALQUIER host con Tailscale, y NO es el panel:
<IP_TAILNET>%tailscale0:<PUERTO_EFIMERO>
[<PREFIJO_IPV6_TAILNET>]%tailscale0:<PUERTO_EFIMERO>
```

Es el **peer API** del nodo (Taildrop, `tailscale ssh`, proxying): normal, uno por nodo, y ajeno
por completo al panel.

**Por eso la comprobación nunca es "no hay nada escuchando en la interfaz de la tailnet".** Esa
frase es **falsa** en cualquier host con Tailscale y haría ver roto un montaje correcto — es una
lectura equivocada que ya ocurrió una vez. La comprobación es **por puerto y por proceso**:

```bash
ss -ltnp '( sport = :3002 )'
# LISTEN 0 4096 127.0.0.1:3002 0.0.0.0:* users:(("crm-ai-business",pid=...))
```

El puerto del panel tiene que estar en `127.0.0.1` y su proceso tiene que ser el nuestro (el
`-p` muestra los procesos de tu usuario; con otro usuario hace falta `sudo`). Si el 3002 aparece
en `<IP_TAILNET>`, en `0.0.0.0` o en `[::]`, el binding cambió y **eso sí** es un problema.
Regla general: se distingue por **puerto** y por **proceso**, nunca por ausencia de interfaz.

Segunda invariante, común a las cuatro: **la receta es transporte, no autenticación**. El panel
sigue exigiendo su login argon2id, su sesión server-side y su CSRF. Ninguna receta reemplaza
ninguno de los tres, y ninguna los mejora.

### La cookie y el esquema: por qué la mitad de estas recetas exige HTTPS

La cookie de sesión sale `HttpOnly`, `SameSite=Strict` y **`Secure` salvo cuando el `Host` del
request es loopback** —`127.0.0.1` o `localhost`— (`internal/web/cookies.go:84`, `:113-122`). La
consecuencia práctica, que decide el esquema de cada receta:

| Cómo el navegador ve el panel | Cookie | Resultado |
|---|---|---|
| `http://127.0.0.1:<puerto>` (túnel SSH, Tailcat) | sin `Secure` | sesión persistente |
| `https://<nombre-o-nodo>/` (Caddy, Tailscale Serve) | `Secure` | sesión persistente |
| `http://<nombre-o-nodo>/` (¡servido en claro fuera de loopback!) | `Secure` | el navegador **no** la guarda: el login nunca persiste |

La tercera fila es un despliegue mal configurado, no una degradación silenciosa: el login
"no hace nada" y no hay error. Por eso Caddy y Tailscale exigen HTTPS, y por eso el túnel SSH y
Tailcat funcionan sin TLS propio (el navegador ve el origen loopback, y el tránsito ya va
cifrado por el túnel).

## 2. Límites del binario que el operador necesita conocer

Si ponés algo en el camino de las requests, estos números son tu contrato:

| Superficie | Tope de cuerpo | Tiempos de lectura | Dónde |
|---|---|---|---|
| Panel (`:3002`) | **1 MiB** | `ReadTimeout` 10 s, `WriteTimeout` 30 s, `IdleTimeout` 120 s | `internal/web/middleware.go:52`, `cmd/server/main.go:914-917` |
| `/mcp` (`:3001`) | **4 MiB** | `ReadTimeout` **30 s**, `IdleTimeout` 120 s, `WriteTimeout` **sin fijar** | `internal/mcp/handler.go:37`, `cmd/server/main.go:876-878` |

- Un cuerpo con `Content-Length` declarado por encima de 1 MiB lo rechaza el panel con **413**
  y la sentencia en español **antes de leer un byte**; cualquier otro cuerpo —chunked, o con la
  longitud mentida— queda truncado por `http.MaxBytesReader`.
- `/mcp` no fija `WriteTimeout` **a propósito**: un `tools/call` lento (un reporte de volumen
  sobre 10k clientes) tiene que poder responder. Si además proxeás `/mcp`, no le pongas al proxy
  un deadline de escritura más corto: cortarías respuestas legítimas a mitad de vuelo.
- En sentido inverso: **no pongas un tope de cuerpo del proxy menor al del binario**. Un límite
  de 512 KiB en el proxy corta un formulario que el panel aceptaría perfectamente, y el operador
  culpa al panel.

## 3. Elegir receta

| Receta | Cuándo | Depende de | Expone a |
|---|---|---|---|
| **Túnel SSH** (default) | Tenés SSH al host | `AllowTcpForwarding yes` en ese sshd | Sólo tu máquina |
| **Tailcat** | Staff **sin** SSH | Un binario `tailcat` + `--allow` por cliente | Sólo los clientes pinnados |
| **Caddy+HTTPS** | Querés nombre propio y TLS, o acceso desde fuera de una VPN | Dominio, DNS, Caddy instalado | **Internet** (con login como único control) |
| **Tailscale Serve** | Ya tenés tailnet, círculo cerrado de dispositivos | La feature Serve habilitada en la tailnet + privilegio sobre el daemon | Sólo la tailnet |

Regla de convivencia: **una receta por vez**. Para probar otra, primero revertí la anterior
(§8). Dos puertas abiertas al mismo panel no se auditan.

---

## 4. Receta 1 — Túnel SSH (por defecto)

### Cuándo usarla

Tenés una cuenta SSH en el host que corre el panel (el dueño, o staff con cuenta). No instala
nada en el servidor, no depende de terceros, y el puerto local vive en el loopback de **tu**
máquina. Es la receta por defecto del PRD (§3.3).

### Pasos

1. **En el host**, comprobá que su sshd permite reenvío de puertos (hace falta privilegio):

   ```bash
   sudo sshd -T | grep -i allowtcpforwarding
   # allowtcpforwarding yes
   ```

   Si dice `no`, es la razón por la que el túnel va a fallar, y el remedio es del operador:

   ```bash
   # /etc/ssh/sshd_config.d/90-crm.conf
   AllowTcpForwarding yes

   sudo sshd -t                        # valida la config antes de recargar
   sudo systemctl reload ssh
   sudo sshd -T | grep -i allowtcpforwarding   # tiene que decir yes
   ```

2. **En tu máquina**, abrí el túnel (el segundo `127.0.0.1` se resuelve **en el host**, que es
   justo lo que querés):

   ```bash
   ssh -N -L 3002:127.0.0.1:3002 <USUARIO>@<HOST>
   # otro puerto local: -L 8080:127.0.0.1:3002
   ```

3. Abrí `http://127.0.0.1:3002` (o `http://localhost:3002`) y logueate como siempre.

### Invariantes

- **`-L`, nunca `-g`**: sin `-g` el puerto local queda atado a `127.0.0.1` de tu máquina; con
  `-g` se abre a toda tu LAN, que es exactamente lo que no querés.
- El servidor **no** abre 3002: el único puerto que ve el mundo es el de `sshd`.
- El `127.0.0.1` de destino se resuelve en el host remoto, no en tu máquina.
- Transporte puro: el login argon2id, la sesión y el CSRF siguen siendo la frontera real.
- El navegador ve el origen `127.0.0.1`, así que la cookie no lleva `Secure` y la sesión
  persiste (§1).

### Cómo verificar

- En el host, **antes y después** de montar el túnel: `ss -ltnp '( sport = :3002 )'` muestra
  `127.0.0.1:3002` con proceso `crm-ai-business` (§1). Ojo con la lectura: si el host está en una
  tailnet, `ss -ltn` **también** muestra el peer API de `tailscaled` en un puerto efímero sobre la
  interfaz de la tailnet, y eso es normal — se compara por puerto y por proceso, no por
  «no hay nada en la interfaz» (§1). El túnel no cambia nada de eso.
- En tu máquina, con el túnel arriba:

  ```bash
  curl -s -o /dev/null -w '%{http_code}\n' http://127.0.0.1:3002/login
  # 200
  ```

- En el navegador: el login entra y **sigue** logueado al recargar (si vuelve al formulario, la
  cookie no se guardó: revisá que estés entrando por `127.0.0.1`/`localhost`, no por otro nombre).
- Prueba negativa: cortá el túnel y repetí el `curl` → `connection refused`. Si sigue
  respondiendo 200 con el túnel cerrado, hay otra cosa escuchando en tu 3002.

### Cómo revertir

- Cerrá la sesión (Ctrl-C sobre el `ssh -N`, o `~.`): no queda nada corriendo en el host.
- Si tocaste el sshd, deshacé el cambio: borrá `/etc/ssh/sshd_config.d/90-crm.conf`,
  `sudo systemctl reload ssh` y comprobá con `sudo sshd -T | grep -i allowtcpforwarding` que
  volvió al valor anterior (`no`, si era el caso).

### Lo que está verificado y lo que no

- **Medido** en la VM del owner: `ssh -L` **falla** con
  `channel 2: open failed: administratively prohibited: open failed`. Esa frase es la firma de
  `AllowTcpForwarding no` en el sshd del host: el reenvío está prohibido por configuración, y no
  se arregla desde el cliente.
- **No verificado**: el camino feliz. No se habilitó `AllowTcpForwarding` en ese sshd y no se
  navegó el panel a través del túnel. Falta ese cambio manual (es del operador, no del
  producto) y repetir las tres comprobaciones de arriba.

---

## 5. Receta 2 — Tailcat (recomendada para staff sin SSH)

### Qué es y por qué esta receta

[Tailcat](https://github.com/tailscale/tailcat) es la herramienta open source de Tailscale
("Tailscale sin Tailscale"): túneles punto a punto cifrados con WireGuard en userspace,
**sin cuentas, sin tailnet, sin root y sin puertos entrantes**. Es la receta recomendada para
staff interno **sin acceso SSH** al VPS: el dueño sólo comparte una dirección por un canal
privado y el staff abre el panel en su navegador. No toca tablas de rutas ni DNS del host.

El túnel es sólo transporte de capa 4: el panel sigue exigiendo su propia autenticación (login
argon2id, sesión server-side, CSRF). Defense in depth intacta.

### Invariantes de seguridad de esta receta

1. **La dirección de Tailcat es un bearer credential** (embebe una pre-shared key): quien la
   conoce puede intentar conectarse. Por eso esta receta **obliga** a pinnear las claves
   públicas de los clientes con `--allow` — la dirección sola nunca alcanza.
2. La dirección se comparte **sólo por canal privado** (nunca DNS TXT público ni issue/chat
   abierto).
3. Con clave efímera la dirección muere al reiniciar; para el panel se usa una clave guardada
   con región fija (dirección estable entre reinicios).
4. El panel **nunca** queda público: Tailcat sale hacia afuera, no escucha un puerto. El binario
   sigue en `127.0.0.1:3002` (§1).

### Paso 1 — Staff: generar identidad (una vez)

En la máquina de cada persona del equipo:

```bash
tailcat genkey --client --key=default
# imprime: nodekey:<PUBKEY_STAFF>
```

La persona envía esa clave pública (`nodekey:...`) al dueño por un canal privado. Es un valor
público: no habilita nada por sí solo hasta que el dueño la pinee.

### Paso 2 — VPS (dueño): clave estable del panel + pinneo de clientes

```bash
# Clave guardada con región DERP fija → dirección estable entre reinicios:
tailcat genkey --key=crm-panel --fixed-region
# imprime la dirección <DIRECCION_TAILCAT>

# Servir SOLO el puerto del panel, solo a clientes pinnados:
tailcat serve --allow=nodekey:<PUBKEY_STAFF_1>,nodekey:<PUBKEY_STAFF_2> 3002
# 🐈 Server listening with saved key "crm-panel": <DIRECCION_TAILCAT>
```

El dueño comparte `<DIRECCION_TAILCAT>` a cada staff pinnado, por canal privado. Este proceso
puede correr como servicio user-level (systemd/launchd) igual que el binario del CRM.

### Paso 3 — Staff: acceder al panel

```bash
tailcat forward <DIRECCION_TAILCAT> 3002   # → http://127.0.0.1:3002
# o directamente:
tailcat browse <DIRECCION_TAILCAT>         # abre el navegador en el puerto local
```

Login del panel como siempre: el túnel no reemplaza ninguna autenticación. El navegador ve el
origen loopback, así que la cookie no lleva `Secure` y la sesión persiste (§1).

### Cómo verificar

- En la VPS: `ss -ltnp '( sport = :3002 )'` sigue mostrando `127.0.0.1:3002` con proceso
  `crm-ai-business`. Si `tailcat` hubiera abierto un puerto escuchando en nombre del panel, esta
  es la línea donde se vería. Y si la VPS está en una tailnet, el listener efímero de `tailscaled`
  que también aparece en `ss` **no** es el panel (§1): se distingue por puerto y por proceso.
- En la VPS: el proceso imprime `Server listening with saved key "crm-panel": <DIRECCION_TAILCAT>`
  — esa línea es la prueba de que la clave guardada se cargó y de cuál es la dirección vigente.
- En la máquina del staff, con el forward arriba:

  ```bash
  curl -s -o /dev/null -w '%{http_code}\n' http://127.0.0.1:3002/login
  # 200
  ```

- **Prueba negativa del `--allow`**: un cliente cuya `nodekey` **no** está en la lista no
  completa el handshake aunque tenga la dirección. Es la regla 1 hecha observable: sin esta
  prueba, `--allow` es una intención, no un control.

### Cómo revertir

- **Un staff se va**: quitar su `nodekey:` de la lista `--allow` y reiniciar el proceso. Su
  handshake queda ignorado aunque conozca la dirección.
- **Compromiso de la dirección**: `tailcat genkey --delete --key=crm-panel`, generar clave nueva
  y re-compartir la dirección nueva por canal privado.
- **Desmontar la receta**: si corre como servicio user-level, `systemctl --user disable --now
  <unidad>` (o `launchctl bootout` del agente en macOS) y borrá la unidad/plist. Verificá que el
  panel siga respondiendo sólo en el host (`curl` a `127.0.0.1:3002` desde la VPS, y el puerto
  3002 de la máquina del staff de vuelta a `connection refused`).

### Opción cero terceros: DERP propio

Por defecto el arranque de la conexión usa los relays DERP públicos de Tailscale (gratuitos,
rate-limited, sin SLA — el tráfico sigue siendo E2E WireGuard, el relay no puede leerlo). Para
eliminar toda dependencia de terceros, el dueño puede correr su propio relay con
[`derper`](https://github.com/tailscale/tailscale/tree/main/cmd/derper#derper) y generar la
clave del servidor apuntándolo:

```bash
tailcat genkey --key=crm-panel --region=derp.tu-dominio.example
```

La dirección embebe el hostname del relay propio; los clientes no necesitan flags extra ni
contactan los relays de Tailscale.

### Nota operativa (equipo de desarrollo)

Tailcat también se usa como acceso de **pruebas en la VM server** de desarrollo: misma receta,
claves de prueba, sin exponer puertos de la VM.

### Lo que está verificado y lo que no

- **Origen de este texto**: es la receta de Tailcat del PRD v1.12, que vivía en
  `docs/remote-access-tailcat.md`; se absorbió acá, con las invariantes de `--allow` y de canal
  privado intactas, y ese archivo se retiró (este documento es su reemplazo).
- **No verificado**: en la VM del owner **no** se ejecutó `tailcat`: ni `genkey`, ni `serve`, ni
  un `forward` desde una segunda máquina. Los comandos son los de la interfaz de la herramienta,
  sin medición propia. Falta correr la receta con claves de prueba y repetir las cuatro
  comprobaciones — incluidas las dos negativas (handshake de un cliente no pinnado, y 3002 sin
  puerto público).

---

## 6. Receta 3 — Caddy + HTTPS

### Cuándo usarla

Querés un **nombre propio con TLS válido** y llegar desde fuera del círculo de una VPN, o desde
redes donde no podés montar túneles. Requiere un dominio con DNS apuntando al host, los puertos
80/443 libres y **Caddy instalado** (no es parte del producto: el instalador no lo pone).

> **Esta es la receta que expone el panel a internet.** El login del panel pasa a ser el único
> control de acceso, y detrás hay sesiones y datos de clientes (turnos, teléfonos, notas).
> Si el panel es alcanzable por cualquiera, sumale una capa delante: firewall con allowlist de
> IPs de origen, o `basic_auth` en el propio Caddy. Decidilo antes de abrir el 443, no después.

### Pasos

1. Instalá Caddy desde el paquete de tu distribución o el binario oficial (fuera del alcance del
   producto) y verificá `caddy version`.
2. Escribí el sitio:

   ```caddyfile
   # /etc/caddy/Caddyfile
   panel.example.com {
   	encode zstd gzip
   	reverse_proxy 127.0.0.1:3002
   }
   ```

3. Validá y recargá:

   ```bash
   sudo caddy validate --config /etc/caddy/Caddyfile
   sudo systemctl reload caddy
   sudo systemctl status caddy
   ```

4. Abrí **80** (lo necesita ACME para el challenge) y **443** en el firewall del host, y nada más.
5. Comprobá el certificado y el panel (§ cómo verificar) y recién entonces compartí la URL.

### Invariantes

- **El upstream es loopback**: `reverse_proxy 127.0.0.1:3002`. El binario no cambia de binding y
  §1 se sigue cumpliendo; lo único nuevo escuchando en un puerto privilegiado es Caddy.
- **HTTPS obligatorio**: servido en `http://panel.example.com`, el `Host` no es loopback, la
  cookie sale `Secure` y el navegador no la guarda — el login no persiste
  (`internal/web/cookies.go:84`). Con `https://` sí.
- **Cuerpo**: no configures un tope de proxy menor a **1 MiB**; el panel rechaza por encima de
  ese valor con 413 antes de leer (§2). Si además proxeás `/mcp`, su tope es **4 MiB**.
- **Tiempos**: el panel tiene `ReadTimeout` 10 s y `WriteTimeout` 30 s; `/mcp` tiene
  `ReadTimeout` **30 s** y `WriteTimeout` sin fijar. No le pongas al proxy un deadline de
  escritura más corto que el de `/mcp` si lo exponés: cortarías un `tools/call` lento legítimo.
- **`/mcp` no entra por acá sin una decisión aparte**: esta receta es para el panel. Exponer
  también el MCP por internet duplica la superficie y necesita su propia revisión.
- **Privilegio mínimo**: 443 es privilegiado. Dale a Caddy
  `AmbientCapabilities=CAP_NET_BIND_SERVICE` en su unidad (o `setcap` sobre el binario) en vez de
  correrlo entero como root.
- **El proxy no es autenticación**: no agrega sesiones, no agrega CSRF, no agrega RBAC.

### Cómo verificar

- En el host: `ss -ltnp '( sport = :3002 )'` sigue en `127.0.0.1` con proceso `crm-ai-business`;
  `ss -ltnp | grep -E ':(443|80)\b'` muestra a Caddy y sólo a Caddy. Si el host está en una
  tailnet aparece además el listener efímero de `tailscaled`: es el peer API, no el panel (§1).
- Certificado y panel, **desde fuera del host** (desde el host no prueba nada):

  ```bash
  curl -sS -o /dev/null -w '%{http_code}\n' https://panel.example.com/login
  # 200 — sin -k: el certificado tiene que validar
  ```

- La cookie viaja `Secure`:

  ```bash
  curl -sSD - -o /dev/null https://panel.example.com/login | grep -i set-cookie
  # ...; Secure; HttpOnly; SameSite=Strict
  ```

- El tope de cuerpo a través del proxy (la prueba de que el proxy no lo está bajando):

  ```bash
  head -c 2097152 /dev/zero | tr '\0' 'a' > /tmp/big.bin
  curl -sS -o /dev/null -w '%{http_code}\n' --data-binary @/tmp/big.bin https://panel.example.com/login
  # 413
  ```

- Prueba negativa: con Caddy parado, el mismo `curl` de `/login` no conecta, y el panel sigue
  respondiendo en el host (`curl` a `127.0.0.1:3002`). Eso demuestra que el acceso exterior era
  Caddy y no otra cosa.

### Cómo revertir

```bash
sudo systemctl disable --now caddy          # o `caddy stop` si lo corrés a mano
sudo ufw delete allow 443/tcp               # cerrá los puertos que abriste
sudo ufw delete allow 80/tcp
```

Después borrá el bloque del sitio del Caddyfile y recargá. Verificá: 443 ya no escucha, el panel
responde sólo en el host, y desde afuera el nombre no conecta. Los certificados quedan en
`/var/lib/caddy/`: borrarlos es opcional y no cambia el acceso.

### Lo que está verificado y lo que no

- **Medido** en la VM del owner: **Caddy no está instalado** y los puertos **80/443 están
  libres**. Es decir, se midió el punto de partida, no la receta.
- **No verificado**: nada de esta receta se ejecutó — ni el Caddyfile, ni la emisión del
  certificado, ni el 413 a través del proxy, ni la cookie `Secure` servida por un proxy real. Los
  números de cuerpo y de tiempo que cita son del código (`middleware.go:52`,
  `internal/mcp/handler.go:37`, `cmd/server/main.go:876-878`), no medidos con un proxy en medio.

---

## 7. Receta 4 — Tailscale (Serve)

### Cuándo usarla

Ya tenés una tailnet (o querés una) y el staff es un círculo cerrado de dispositivos: el panel
queda en `https://<NODO_TAILNET>/`, con certificado TLS automático, **sin abrir ningún puerto
público**. Requiere `tailscaled` corriendo en el host, la feature **Serve** habilitada en la
tailnet, y privilegio sobre el daemon (o el operador fijado una sola vez). Quién entra lo decide
la ACL de la tailnet.

### Estado de partida medido (VM del owner)

- Ubuntu **26.04.1**, `tailscale` **1.106.5**, `tailscale0` **up**, backend **`Running`**.
- `tailscale serve status` → **«No serve config»** (nada montado).
- Puertos **80 y 443 libres**.

O sea: la capa de red está lista y Serve no está configurado. Eso no es un fallo de la VM: son
dos capas distintas, y la de abajo es la que decide.

### Pasos

1. **Habilitá Serve en la tailnet** — paso **manual del owner** en la consola de administración,
   una sola vez. Ninguna receta de este documento automatiza el plano de control.
   La evidencia de que falta es un mensaje, no un error de red: `tailscale serve --bg 3002`
   contesta **«Serve is not enabled on your tailnet. To enable, visit:»** más el link de
   administración, y después **se cuelga esperando** en vez de fallar cuando la entrada no es
   interactiva.

   > **Un comando colgado es el síntoma de Serve deshabilitado, no un arranque lento.** No lo
   > dejes corriendo ni lo reintentes en bucle: cortalo con Ctrl-C, habilitá la feature en la
   > consola, y volvé.

2. **Dale permiso al usuario una vez**, o corré cada vez con `sudo`:

   ```bash
   sudo tailscale set --operator=<USUARIO>    # persistente: después no hace falta sudo
   ```

   La evidencia de que falta: `tailscale serve --bg --http=8080 3002` contesta
   **«Access denied: serve config denied»**, y el mensaje ya trae los dos remedios —
   `sudo tailscale serve …`, o `sudo tailscale set --operator=$USER` una vez.

3. **Montá el panel** (con `--bg` queda en background; `--yes` evita el prompt interactivo):

   ```bash
   sudo tailscale serve --bg --yes 3002          # 443/HTTPS, el nombre de la tailnet
   sudo tailscale serve status
   ```

4. **Staff**: abrí `https://<NODO_TAILNET>/` desde un dispositivo de la tailnet. Login del panel
   como siempre.

### Invariantes

- **HTTPS, no `--http`, para operar el panel.** Con `--http=8080` el origen no es loopback, la
  cookie sale `Secure` (`internal/web/cookies.go:84`) y el navegador no la guarda: el login no
  persiste. La variante `--http` sirve como sonda con `curl`, nunca como acceso del equipo.
- **El binario no cambia**: sigue en `127.0.0.1:3002`; Tailscale es quien habla con el loopback.
- **Dos capas, ninguna reemplaza a la otra**: la ACL de la tailnet decide qué dispositivo llega, y
  el login del panel decide quién opera.
- **Ninguna automatización toca la tailnet**: habilitar Serve, fijar el operador y montar el serve
  son pasos manuales, y cada uno tiene su reversión escrita.
- El nombre `<NODO_TAILNET>` es un identificador de tu tailnet: no va al repositorio.

### Cómo verificar

- `tailscale status` → backend `Running`; `tailscale serve status` → el mapeo montado
  (`No serve config` significa que no hay nada).
- En el host, §1 intacto — **por puerto y por proceso**, no por interfaz:
  `ss -ltnp '( sport = :3002 )'` sigue mostrando `127.0.0.1:3002` con proceso `crm-ai-business`, y
  el 3002 no aparece en `<IP_TAILNET>` ni en `0.0.0.0`/`[::]`. En este host `ss` **sí** va a
  mostrar el listener propio de `tailscaled` sobre la interfaz de la tailnet en un puerto
  efímero: es su peer API (Taildrop, `tailscale ssh`, proxying), hay uno por nodo y no es el
  panel. Que exista no rompe nada; que exista un 3002 fuera de `127.0.0.1` sí.
- Desde **otro dispositivo de la tailnet**:

  ```bash
  curl -sS -o /dev/null -w '%{http_code}\n' https://<NODO_TAILNET>/login
  # 200 — sin -k: el certificado tiene que validar
  curl -sSD - -o /dev/null https://<NODO_TAILNET>/login | grep -i set-cookie
  # ...; Secure; HttpOnly; SameSite=Strict
  ```

- Prueba negativa: **desde un dispositivo fuera de la tailnet**, el mismo `curl` no conecta. Es
  la prueba de que Serve no publicó nada.

### Cómo revertir

```bash
sudo tailscale serve reset      # desmonta todo el serve config
tailscale serve status          # → «No serve config»
```

Confirmá además que §1 sigue igual: no cambia nunca, pero es la comprobación que cierra el
círculo. Revocar el `--operator` es otra perilla: consultá `tailscale set --help` en tu versión
para su forma exacta — **no lo medimos acá**. Deshabilitar Serve en la tailnet es del owner, en la
consola de administración.

### Lo que está verificado y lo que no

- **Medido** en la VM del owner: backend `Running`, `No serve config`, 80/443 libres, y los dos
  modos de falla tal como se citan arriba — el mensaje de Serve deshabilitado **con el cuelgue
  posterior**, y el `Access denied: serve config denied` con sus dos remedios. También medido en
  ese host: `ss -ltn` muestra el listener propio de `tailscaled` sobre la dirección de la tailnet
  en un puerto efímero, en IPv4 y en IPv6, además de las dos líneas loopback del producto. Es el
  peer API del nodo y **no** el panel (§1); leerlo como fuga de puerto es el error de lectura que
  §1 existe para evitar.
- **No verificado**: el camino feliz completo. No se habilitó Serve en la tailnet, no se fijó el
  operador, no se montó el panel y no se navegó desde otro dispositivo. Los dos bloqueos medidos
  son de configuración y de privilegio, y los dos son del operador.

### Funnel — **no recomendado**

`tailscale funnel` publica el puerto a **internet abierto**: cualquiera que conozca el nombre
llega al panel, y el login pasa a ser el único control de una aplicación que carga sesiones y
datos de clientes (turnos, teléfonos, notas). Para un negocio con un solo operador no hay caso de
uso que lo justifique: Tailcat y Serve resuelven lo mismo sin publicar nada.

Se documenta sólo para reconocerlo y no abrirlo por conveniencia. Si alguna vez se abre, la
reversión es inmediata: `sudo tailscale funnel reset` (Funnel se monta sobre el mismo serve
config; si tu versión expone `tailscale serve reset` como único reset, también sirve) y verificá
con `tailscale funnel status` y `tailscale serve status` que no queda nada montado.

En la VM del owner **no** se probó Funnel: lo medido es que no hay serve config, es decir que
Funnel tampoco está montado. Probar lo que este documento no recomienda no agrega evidencia.

---

## 8. Reglas comunes

1. **Una receta por vez.** Antes de montar la siguiente, revertí la anterior y verificá que el
   panel sólo responde en el host.
2. **`ss -ltn` antes y después.** Es la evidencia barata de que el binario no se movió de
   loopback: si una receta "funciona" abriendo 3002 al mundo, no es una receta, es un incidente.
   La lectura se hace **por puerto y por proceso** (`ss -ltnp '( sport = :3002 )'`): el peer API
   de `tailscaled` sobre la interfaz de la tailnet en un puerto efímero es normal y no es el panel
   (§1), así que «no escucha nada en la tailnet» es un criterio que no se usa.
3. **Ninguna receta reemplaza el login, la sesión ni el CSRF.**
4. **HTTPS o loopback, nunca un nombre propio en claro** (§1): es la diferencia entre un login que
   funciona y uno que no guarda la cookie.
5. **Los números de §2 son contrato**: 1 MiB en el panel, 4 MiB en `/mcp`, 30 s de lectura en
   `/mcp`. Un proxy con límites más chicos rompe requests que el binario acepta.
6. **Nada de esto se aplica solo.** Las recetas son opt-in: si nadie las monta, el panel vive en
   `127.0.0.1:3002` y no hay superficie nueva.
