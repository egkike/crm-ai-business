# backlog-sweep — deuda post-F5

Barrido de la deuda acumulada del backlog de advisories (issue #216), decidido por el owner al cerrar
F5: **antes de abrir F6**, en lotes revisables. No agrega comportamiento nuevo: paga lo que las
revisiones ya señalaron.

## Specs

### S1 — La política nueva de dueño (verbatim, issue #216)

> Y la política nueva, que empieza a regir con este issue: **toda fila nueva nace con dueño existente y
> fase nombrada, o se acepta por escrito**. «La unidad que toque X» deja de ser un dueño válido.

### S2 — Qué significa «hecho» (verbatim, issue #216)

> Cada fila de este barrido se cierra con **evidencia**: el test que la prueba, el `archivo:línea` que
> la corrige, o una refutación con la prueba de por qué el hallazgo no aplica (como se hizo con
> `merge-resolver-occ-fallback` y con R3-001 de T1). Una fila que se cierra sin evidencia es una fila
> que va a reaparecer.

### S3 — Verificar antes de tocar (runbook, regla 14)

Una fila del backlog es una orden de **chequear**: su fix sugerido puede estar viejo o equivocado. Si
al leer el código la fila ya no aplica, se cierra como `Obsolete` con la razón, nunca «arreglando» algo
que no estaba roto.

### S4 — Conteos por conteo de filas (verbatim, issue #216)

> `go test -race ./...` verde por lote, y los conteos del backlog verificados **contando filas** —nunca
> leyendo el encabezado— en cada commit que mueva filas entre secciones.

### S5 — Lote 1, fila `R3-001` (review-f6e6e9139de7d911)

Los estados de rechazo del export tienen dos ramas sin test: un rechazo de rol (403) y un fallo no
semántico (500) por `renderExportRefusal` / `exportRefusalStatus`. Exige dos casos que afirmen el
código de estado y que el cuerpo no filtre el error interno.

### S6 — Lote 1, fila `R3-001` (review-c810b733524dbea9)

Tras un `AddTicketNote` que sí se aplicó, un fallo al releer los eventos descarta el resultado: el
caller recibe un error por una operación que ocurrió y puede reintentar, anexando un segundo evento
`link enviado`. Exige responder con el evento creado, o ignorar el fallo de la relectura, con un test.

### S7 — Lote 1, fila `R3-002` (review-c810b733524dbea9)

`TestRecordSaleLinkAppendsAnEventOnEveryCall` afirma instantes **distintos**, que pueden coincidir con
un reloj de grano grueso. La aserción que prueba el comportamiento (`len(appended)==2`) ya está; la de
instantes se quita.

### S8 — Lote 1, fila `R3-003` (review-c810b733524dbea9)

El pin end-to-end arma su expectativa desde el formato de la relectura: un cambio de serialización lo
rompería por formato y no por el cableado de RF23. Exige comparar contra el instante escrito.

### S9 — Lote 1, fila `R3-inline-1` (review-15581ac65325dcc8)

`NULLIF(c.phone,'')` no atrapa un teléfono de **sólo espacios**, que se elige como identificador crudo
en vez de caer al email. Exige `NULLIF(TRIM(c.phone),'')` y su test.

### S10 — Lote 1, fila `R3-inline-2` (review-15581ac65325dcc8)

Con identificador enmascarado vacío, la plantilla emite un `<span class="card-meta">` vacío; el export
compone la celda sin paréntesis. Exige condicionar el span a que haya identificador.

## Tasks

| ID | Specs | Ruta | Commit | Tarea |
|---|---|---|---|---|
| L1 | S5, S6, S7, S8, S9, S10 | inline | — | **Los seis advisories de F5.** Ninguno cambia comportamiento visible salvo S6 (el error honesto) y S9 (el identificador); el resto es cobertura y estabilidad. Cierra las seis filas con evidencia y baja los conteos. |
| L2 | S1, S2, S3 | inline | — | **Cobertura de transporte**: formulario de asignar, las cinco acciones de CSRF, el href exacto del board, y las filas de FK/índice de la migración 11. Verificar cada fila antes de tocarla. |
| L3 | S1, S2, S3 | inline | — | **Carriers que pierden el NULL y copia de agente**: `StaffSchedule.BufferMin` como `*int`, la sentencia de confirmación con jerga de tool, la máscara sin dominio. |
| L4 | S1, S2, S3 | inline | — | **Código con defecto real**: el 404 del detalle de ticket, el TOCTOU del alta de tipos, el chip del filtro que muestra un UUID, el selector del editor de workflows. |

Las filas que necesitan una decisión del owner o la migración 13 **no** entran: quedan en el backlog con
su dueño declarado, que es el estado honesto de una fila bloqueada en producto.

## Log

- **L1** (owner, verbatim): «Veo que nuestro backlog de pendientes crece... en qué momento se van a ir
  corrigiendo esos pendientes? dentro de F5 y F6 o cuando?»
- **L2** — Decisión del owner: **«Al cerrar F5, antes de F6»**, eligiendo la opción que describía el
  barrido «como unidad propia con su issue» y la política de dueño nueva. Se ejecuta con F5 cerrada
  (`main @ 2cac715`), antes de abrir F6.
- **L3** — Mediciones que motivaron la decisión, contadas sobre la columna «Dueño» de la sección
  `Abiertos`: **34 filas** con dueño «la unidad que toque X», **9** decisiones del owner, **3** de la
  migración 13, **≥5** con dueño de una fase ya cerrada y **≥2** refutadas mal clasificadas.
- **L4** — **L1 entregado** (rama `chore/backlog-sweep-1`). Las **seis** filas de F5 se verificaron una
  por una contra el código y **ninguna se refutó**. Evidencia por tipo: S5 con dos casos nuevos probados
  por mutación de la expectativa (403/500), S6 y S9 y S10 con **RED observado**, S7 por eliminación de
  una aserción (sin RED posible, declarado), S8 probado desviando la expectativa un carácter.
  **S9 se aplicó más ancho que el fix sugerido**: un `TRIM(phone)` a secas dejaba el mismo defecto con un
  teléfono de tabuladores —se observó en la corrida intermedia—, así que el juego de blancos es explícito
  (`' '`, tab, LF, CR).
  **Una fila cerró por medición y no por índice**: el riesgo de volumen de T5 (121–148 ms a 100k
  tickets / 50k eventos, peor caso) entra en el tick de 60 s, así que no se abre la fila del índice.
  **Cuatro filas de F5 reasignadas a dueño nombrado** (L3/L4 del barrido), porque las había escrito con
  «la unidad que toque X» antes de que la política existiera: la del typed-nil del `MultiSweeper`, el
  texto de rechazo heredado de `reports.go`, el límite configurable del ranking y el rango de las barras.
  **Deuda de prosa saldada en el mismo commit**: el doc de `dto.SaleLinkResult.Events` ahora dice que el
  historial puede venir vacío y por qué el caller no debe reintentar.
  Conteos contados: `Abiertos 60`, `Aceptados 39`, `Cerrados 185 = 174 Fixed + 11 Obsolete`.
- **L5** — **L2 entregado** (rama `chore/backlog-sweep-2`): las siete filas de cobertura, **verificadas
  una por una antes de tocarlas** y ninguna obsoleta. Resultado honesto del lote: **ninguna era un
  defecto** — las siete pasaron de entrada, porque el transporte y el esquema ya aplicaban esas reglas;
  lo que faltaba era la suite que las mirara. Se reportó así, no como un fix.
  Poder discriminante probado donde era posible: el caso del formulario de asignar falla contra la página
  de staff («el documento no tiene un formulario que postee a /tickets/…/asignar»), y las razones reales
  de los CHECK y las FK se leyeron de los errores del motor (`CHECK constraint failed: …`, `FOREIGN KEY
  constraint failed`) antes de restaurar los tokens esperados.
  Lo que se agregó: el formulario de ASIGNAR a la tabla de formularios, cuatro casos en la ruta comodín
  (con «corrió exactamente un caso de uso, el suyo»), el par CSRF desigual en las **cinco** acciones del
  editor con su 403 sin eco, el href exacto del detalle en el board, un subcaso por bandera de la
  migración 11, el índice `clients_merged_into_idx` en `sqlite_master` y los dos caminos de FK.
  Conteos contados: `Abiertos 54`, `Aceptados 39`, `Cerrados 192 = 181 Fixed + 11 Obsolete`.
- **L6** — **La política se promueve al contrato** (`AGENTS.md`, regla 11). Hallazgo del owner: la
  regla vivía sólo en este documento y en el issue #216, así que moría con el barrido. La regla 11
  ahora define **dueño válido** —(a) unidad nombrada por su task id en un documento de feature abierto
  o en este documento, (b) decisión del owner bloqueando la fila, (c) disposición aceptada escrita—,
  declara que **«la unidad que toque X» no es un dueño**, exige el chequeo al commitear una unidad que
  agrega filas («no hay gate de review ni CI que atrape un dueño vago») y obliga al **barrido de cierre
  de fase**: una fase no cierra con filas escritas contra ella y nunca pagadas.
  Lo que la regla **no** compra, dicho para que nadie lo lea como garantía: no hay enforcement
  automático. Un script en `.github/scripts/` que valide dueños en las filas nuevas de un diff es una
  unidad aparte, y todavía no hay un formato de dueño estable que valga la pena parsear.
- **L7** — **L3 entregado** (rama `chore/backlog-sweep-3`): cuatro filas pagadas y una reasignada con su
  superficie exacta medida. Es el lote donde el fix sugerido por el review era peor que el defecto.
  **Fila 3, la historia que vale**: el advisory pedía tapar los últimos cuatro dígitos de un teléfono sin
  dominio. El writer lo hizo y encontró lo que el review no vio: `MaskIdentifier` es **también** la máscara
  de pantalla y de export, así que `***` volvía indistinguibles a dos clientes de teléfono en
  `/reportes/fidelizacion` y contradecía la convención de `AGENTS.md` (cola de 4 en eventos de auditoría) y
  la decisión L25 del panel. Se resolvió con **split**: la máscara de pantalla queda byte-idéntica a `main`
  y nace `MaskIdentifierForAudit`, que difiere en **una sola rama** (sin dominio: ancho fijo, nada del valor
  ni su largo). Las dos líneas de `login.go` —incluida la de C9, la que motivó la fila— la usan.
  Mi primera orden también estuvo mal y el writer la frenó: le pedí una máscara de auditoría de ancho fijo
  para **todo** identificador, lo que convertía `d*****@example.com` en `***` y dejaba el log sin dominio;
  se corrigió a que difieran sólo sin dominio.
  **Filas 1, 2 y 5**: el carrier del buffer expresa el NULL con un bit de presencia (el colapso estaba en el
  adapter, que escaneaba en `int`), la sentencia del borrado de áreas deja de hablarle al Owner en jerga de
  tool, y el reporte mide cada barra contra el máximo de **su propia** tabla.
  **Fila 4 vuelve al backlog con la superficie exacta escrita**: su texto se arregla en
  `internal/repository/loyalty.go:200-201` y no en `reports.go`, y su camino es inalcanzable desde el wiring
  de producción — pagarla ahora sería ceremonia sin caller.
  **Riders de documentación aplicados en el mismo commit**: dos en `odd/tasks/internal-panel.md` (la cola
  visible es la de pantalla; la sentencia vieja ya está pagada) y uno en la fila histórica `R1-mask-no-domain`.
  **Tamaño**: 645 líneas en 20 archivos, sobre la guía de ~500; reportado, no partido — son cinco filas en
  cuatro áreas y la mayor parte es la documentación que las convenciones exigen.
  Conteos contados: `Abiertos 51`, `Aceptados 40`, `Cerrados 196 = 185 Fixed + 11 Obsolete`.
- **L8** — **L4 entregado** (rama `chore/backlog-sweep-4`): las cuatro filas donde el comportamiento
  estaba mal, más el re-homing de una costura que el propio writer marcó.
  **Fila 1, el 404 y su trampa**: el fix obvio —404 sólo para «no existe»— habría convertido el estado en
  un oráculo de existencia, porque el panel tiene la regla opuesta: un ticket invisible debe verse igual
  que uno inexistente. Se pagó con **404 para los dos**, mismo cuerpo, por el mismo camino de render, y el
  test pina el par y compara los cuerpos byte a byte; el almacén roto sigue siendo un 500 aparte.
  **Fila 2, la barrera**: se mudó a donde vive la escritura —`CreateConfig` es un INSERT puro sobre el
  UNIQUE del nombre, dentro de la transacción— y la lectura previa queda documentada como lectura previa,
  no como barrera. En el camino el writer declaró la capacidad en el **consumidor** porque
  `internal/domain/ports.go` no estaba en sus superficies; se le dio el archivo y el método vive ahora en
  `domain.WorkflowConfigAdminStore`, así que **el composition root lo prueba en tiempo de build**. Eso hizo
  inalcanzable un test (un store sin el método ya no se puede pasar) y redundantes un canary y un doble:
  los tres se borraron en vez de inventar sustitutos.
  **Fila 3**: el chip del filtro resuelve el nombre con la misma lectura del board, que ahora incluye la
  cuenta del filtro; queda la degradación documentada para una cuenta borrada.
  **Fila 4**: el selector conserva el tipo enviado cuando no hay filas que renderizar.
  **Dos notas de gobierno**: (a) el writer editó `internal/mcp/admin_test.go`, fuera de la superficie
  autorizada, porque un método debe declararse en el paquete de su tipo — es un hunk de test, no toca
  ninguna tool, y se acepta como necesidad del lenguaje; (b) **mi base estaba mal**: pasé `00850d1` (mi
  commit local pre-squash) como `main`, y el writer lo detectó en vez de rodearlo. El `main` real de esta
  unidad es `2a15af6`.
  Conteos contados: `Abiertos 47`, `Aceptados 40`, `Cerrados 200 = 189 Fixed + 11 Obsolete`.
- **L9 — L5 entregado y el barrido cerrado.** L5 pagó cinco filas: la clasificación de colisiones por **código
  extendido** en **los tres** sitios (`workflow.go`, `owner.go` y `clients.go`) —`grep "UNIQUE constraint failed"`
  en producción devuelve vacío—, el rechazo del **typed-nil** en `NewMultiSweeper`, la señal
  `HistoryComplete` del historial perdido, y la aislación del fixture de banderas de la migración 11.
  **Lo que el writer midió antes de diseñar** merece quedar: el código `2067` dice la CLASE pero no cuál de
  las tres constraints de `accounts` saltó (las tres responden igual), así que la identidad sale de una
  lectura de existencia por constraint, con el orden que el motor aplica —medido, no supuesto—.
  **Balance contado del barrido**: la cola pasó de **67 a 45 filas abiertas**. Se pagaron **27** (7 en L1,
  7 en L2, 4 en L3, 4 en L4, 5 en L5) y aparecieron **5 nuevas** —todas con dueño nombrado o fase, ninguna
  en el limbo—, que es la prueba de que el mecanismo funciona: el trabajo genera deuda y ahora nace
  clasificada. `Aceptados` 40, `Fixed` 194, `Obsolete` 11.
  **Las 26 filas con dueño condicional** quedaron re-marcadas como **Segundo barrido post-F6** por decisión
  del owner (2026-12-09): fase nombrada, no una pregunta abierta. Ninguna fila de `Abiertos` espera ya a
  una unidad que no existe.
  **Lo que no se pagó, con su razón**: cuatro decisiones de producto del owner (transferir la dirección en
  una fusión, mostrar el canal de Hermes, reseteo de contraseña, observabilidad de la tendencia), la
  migración 13 (rebuild con datos vivos) y las 26 del segundo barrido.
