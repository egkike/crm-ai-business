# Panel interno — sistema de diseño (F4)

Origen: **dirección A «Operativa densa»**, elegida por el owner para las dos pantallas (L10 de
`odd/tasks/internal-panel.md`). Los tokens de abajo salen de
`design/internal-panel/01-a-login.html` (acceso) y `design/internal-panel/02-a-board.html`
(board), que quedan como referencia de implementación; `03-b-login.html` y `04-b-board.html`
son las alternativas descartadas y no se implementan.

Regla que ata la implementación: **toda pantalla del panel usa estos tokens**. Una clase nueva
que necesite un color, un tamaño o un radio que no esté acá es una decisión de sistema, no un
detalle de la pantalla: se agrega a este archivo primero.

## Color

| token | valor | uso | contraste medido |
|---|---|---|---|
| `--bg` | `#f6f7f9` | fondo de la aplicación | — |
| `--surface` | `#ffffff` | tarjetas, tabla, barra superior | — |
| `--line` | `#dde2e8` | separadores y bordes decorativos (nunca límite de un control) | 1.30:1 sobre `--surface` (decorativo) |
| `--line-strong` | `#6f7b8a` | límite de `input`, `select` y `button` (WCAG 1.4.11 ≥ 3:1) | 4.31:1 sobre `--surface` · 4.02:1 sobre `--bg` |
| `--ink` | `#1b2430` | texto principal | 15.65:1 sobre `--surface` · 14.60:1 sobre `--bg` |
| `--muted` | `#5b6675` | texto secundario, etiquetas, metadatos | 5.83:1 sobre `--surface` · 5.44:1 sobre `--bg` |
| `--accent` | `#1f5fd0` | acción primaria, foco, enlaces | 5.82:1 sobre `--surface` · blanco sobre acento 5.82:1 |
| `--brand` | `#10305e` | rail de navegación y panel de marca del acceso | blanco sobre marca 13.07:1 |
| `--ok` / `--ok-bg` | `#0f7b4f / #e7f5ee` | estado resuelto | 4.71:1 |
| `--warn` / `--warn-bg` | `#8a4b06 / #fdf1dc` | estado esperando cliente | 6.08:1 |
| `--danger` / `--danger-bg` | `#b42318 / #fdeceb` | vencido y error de formulario | 5.75:1 |
| `--neutral-bg` | `#eef1f5` | chip, badge nuevo, cabecera de tabla | uso de superficie, no de texto |

Reglas: el color nunca es el único portador de un estado — cada badge, chip y aviso dice su
estado en palabras. El foco usa `--accent` con `outline: 2px` y `outline-offset: 2px`, y es
distinto de la selección (que se marca con borde y texto, no con el mismo anillo).

## Tipografía

| rol | tamaño | line-height | peso | fuente |
|---|---|---|---|---|
| título de pantalla (`h1`) | `16px` | `1.3` | `600` | pila del sistema |
| título de acceso (`h1` del login) | `26px` | `1.2` | `400`/`600` | pila del sistema |
| título de tarjeta o diálogo (`h2`) | `20px` | `1.3` | `600` | pila del sistema |
| cuerpo | `15px` | `1.45` | `400` | pila del sistema |
| cuerpo compacto (tabla, rail) | `14px` | `1.45` | `400` | pila del sistema |
| etiqueta de control | `13px` | `1.4` | `600` | pila del sistema |
| metadato, chip, badge | `12px` | `1.4` | `400`/`600` | pila del sistema |

Pila única: `-apple-system, BlinkMacSystemFont, "Segoe UI", Roboto, Helvetica, Arial, sans-serif`.
Los números que se comparan (conteos, SLA, ids) usan `font-variant-numeric: tabular-nums`.
Fuente de los valores: los dos artboards de la dirección A. No se suman tamaños fuera de esta
escala.

## Espaciado

Ritmo de `8px`: `4px` (separación mínima entre ícono y texto, padding de chip),
`8px` (gap de botones y de form), `10px`–`12px` (padding de celda y de control),
`18px`–`24px` (padding de bloque y de página), `48px` (padding del panel de marca del acceso).
Las filas de tabla son compactas a propósito: esta dirección existe para escanear volumen.

## Radios, bordes y sombras

| token | valor | uso |
|---|---|---|
| `--radius` | `6px` | todos los controles, tarjetas, badges y alertas |
| borde de superficie | `1px solid var(--line)` | separadores, bordes de tabla, contenedores |
| borde de control | `1px solid var(--line-strong)` | `input`, `select`, `button` — nunca `--line` |
| sombra | ninguna | la jerarquía se hace con bordes y superficies, no con elevación |

## Componentes

| componente | reglas |
|---|---|
| rail de navegación | `216px`, fondo `--brand`, texto blanco; el ítem activo lleva `aria-current="page"` y fondo más claro, no sólo negrita |
| barra superior | `--surface`, borde inferior `--line`; título `h1` 16/600 y debajo el estado de frescura del dato ("Actualizado hace 12 s") |
| filtros | etiqueta visible arriba de cada control; la búsqueda **declara su alcance** ("Buscar en asunto y cliente") |
| chips de filtro | removibles con `✕` y `aria-label` propio, más un "Limpiar filtros" siempre visible |
| conteo | a la derecha de los chips: "12 tickets · 3 vencidos", nunca un número suelto |
| tabla de tickets | cabeceras `th scope="col"`, `caption` para lectores, filas compactas, hover de fila, acciones de fila con texto (no íconos solos) |
| badge de estado | píldora `--radius`, texto propio del estado; el color acompaña, no informa solo |
| SLA | "Vencido 2 h" con ícono reloj y color de peligro; "3 d" en tabular-nums cuando no venció |
| botones | `min-height: 36px` en barra (`44px` en el submit del acceso); primario = `--accent` con texto blanco; secundario = superficie con borde `--line-strong` |
| alerta de formulario | `role="alert"`, borde izquierdo de 3px en `--danger`, dos renglones: qué falló y qué puede hacer la persona |
| campos | etiqueta `13/600`, control con borde `--line-strong`, ayuda de `12px` en `--muted`, error en español debajo del campo |
| confirmación destructiva | diálogo con el nombre exacto de lo que se destruye, la consecuencia y el botón nombrando la acción ("Cancelar la reserva"), nunca "OK" |

## Estados obligatorios por pantalla

Vacío (con la primera acción disponible), sin resultados (conserva el criterio y ofrece limpiarlo),
carga (dice qué está cargando), error (qué falló y si se guardó), y cero real distinto de "sin dato".
