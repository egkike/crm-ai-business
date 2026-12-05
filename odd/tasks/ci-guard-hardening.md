# ci-guard-hardening — cerrar los advisories residuales del guard de identificadores

Cierra los tres advisories **informational** que el review aprobado del guard
(`review-fdd47ebfb2131f6d-v12-fix`) dejó abiertos, más el hueco de detección que la
propia S2 expone al inspeccionar el feeder. El guard vive en el check `ci` REQUIRED:
un cambio acá toca la superficie de entrega, por eso el work unit lleva self-test.

## Specs

- **S1** — *Advisory `R1-comment-skip-gap` (risk, WARNING)*: «Skipping full-line comments
  weakens the structural credential ban: a non-token-shaped real credential literal
  placed in a full-line comment (e.g. a bot token value not matching the id:AA shape of
  section 6) now passes the scan where the baseline structural ban would have flagged
  it.»

- **S2** — *Advisory `R3-001` (reliability, WARNING)*: «Regression on baseline-valid
  assignment forms: after quote stripping, the placeholder check only passes values
  whose first character is '$' or '<'. A value like "  ${VAR}" (indented placeholder) or
  KEY=  # reason (assignment followed only by an inline comment) now triggers the
  structural ban, whereas at the baseline these were permitted (the base ban grep
  required a leading [A-Za-z0-9] after '='). Realistic .env/config lines with trailing
  comments or quoted placeholder values would make the scan script fail CI with a false
  positive.»

- **S3** — *Advisory `R3-002` (reliability, SUGGESTION)*: «TheBotFather skip now compares
  against lowercase 'botfather', which is correct only because the pipeline lowercases
  candidates before this loop; if the trim/lowercase pipe is ever reordered this
  silently stops skipping. A local normalization (e.g. lowercase once into a variable)
  would make the invariant explicit.»

- **S4** — *Extensión autorizada por L1/L2 (hueco medido en el feeder)*: el feeder del
  ban estructural exige `=[^[:space:]]` (`.github/scripts/scan-forbidden-identifiers.sh:114`)
  mientras la clave acepta espacios alrededor del `=`, así que `TELEGRAM_BOT_TOKEN` escrito
  con espacios («CLAVE = valor»), la forma de asignación más común de un `.env`, **nunca
  llega** al ban estructural: el valor literal pasa invisible. El ban debe clasificar toda
  forma de asignación que un `.env` acepta (pegada, espaciada, con el valor entrecomillado)
  y seguir dejando pasar los placeholders (`${VAR}`, `<...>`, vacío) y los comentarios
  inline.

- **S5** — *Advisory `R1-trim-before-quote-strip` (risk, WARNING)*: «The trailing-comment
  strip and trim run before quote stripping, so a literal value that itself contains a
  whitespace-preceded '#' (e.g. a quoted value 'a # b') is truncated at the '#', and the
  hash-based blocklist comparison in is_forbidden sees only the truncated fragment. The
  structural ban still fails the line (the truncated fragment is non-empty and not a
  placeholder), so no detection is lost, but a hash-blocklisted credential embedded in a
  quoted value containing ' #' would no longer match its hash entry.»

- **S6** — *Advisory `R1-comment-strictness-fp` (risk, WARNING)*: «Scanning full-line
  comments (S1) makes the guard fail on documentation that quotes a real-looking
  credential assignment in prose (e.g. a migration guide line that exports the token with
  a literal value). This is stricter, not weaker, so it is a false-positive
  risk on baseline-valid documentation content, not a security hole; the self-test only
  pins comment literals, not benign comment assignments.» *(El ejemplo del reviewer se cita
  con su valor sustituido por un placeholder: el literal original haría fallar al propio
  guard, que es exactamente el punto del advisory. Cita completa del ejemplo original en
  `L8`.)*

- **S7** — *Advisory `R2-guard-comment-density` (readability, SUGGESTION)*: «The section-4
  comment block grew into a dense provenance log (advisory IDs, spec ids, three
  normalisation rules interleaved with the actual contract), which makes the operative rule
  hard to read at a glance: a reader must parse provenance to find the contract ('comments
  are scanned; strip inline comments after whitespace, then trim; quoted literals fail').
  The concrete defect this hides is ordinary maintenance: someone editing one rule can
  easily edit the wrong clause of the prose. Consider a short contract line plus a pointer
  to the self-test and the feature doc instead. Style-only; the self-test pins the behavior,
  so this is not a correctness issue.»

- **S8** — *Advisory `R2-scan-fixtures-self-contained` (readability, SUGGESTION)*: «The
  self-test's freedom-from-literals guarantee ('never contains a forbidden value... fixtures
  assembled at runtime') is enforced only by this header comment and by the guard scanning
  its own tree; nothing in the CI wiring shows that the guard actually runs against this
  file, so a future editor could copy a real credential-shaped fixture line into the harness
  and CI would only catch it if the guard is also run over the whole tracked tree in the
  same job (which the visible diff does not prove). Consider an assertion at the end of the
  harness that runs the guard over the harness file itself and expects zero detections,
  making the invariant executable rather than prose.»

- **S9** — *Advisory `R3-002` (reliability, SUGGESTION)*: «A "fail" expectation is decided
  solely on rc != 0, so any environmental failure of the harness or the guard inside the
  throwaway sandbox is indistinguishable from a real detection and counts as a green pin;
  pass cases already cross-check the ::error:: marker in OUT, and fail cases should do the
  same so the matrix cannot green on a guard that errors without scanning.»

- **S10** — *Advisory `R3-003` (reliability, SUGGESTION)*: «With full-line comments now
  inside the structural ban and the permissive feeder regex, any tracked prose or doc line
  shaped like "the token = 600" or an env-example with a literal value now fails the
  required check; that is the requested S1 strictness, not a regression, but nothing pins a
  benign prose example (a comment-shaped line matching the key regex whose value is a
  placeholder, which the baseline scan also passed) so the accepted doc guidelines rely only
  on the implicit baseline case.»

- **S11** — *Advisory `R3-001` (reliability, SUGGESTION)*: «The quote-aware extraction handles
  a value containing multiple leading quote characters (e.g. `KEY="'a # b'"`) by treating the
  outer quote as a delimiter pair, but the subsequent nested-quote-stripping loop only peels
  terminal quotes — the inward peel is asymmetric and depends on the closing quote being found
  inside `rest`, so a value whose first quote is never closed (e.g. `KEY="a # b`) falls through
  to `value="$rest"` and then has only its trailing quote stripped, leaving `a # b` as the
  tested content — which is more correct behavior than the pre-patch code but is not pinned by
  any fixture in the harness.»

- **S12** — *Advisory `R3-002` (reliability, WARNING)*: «The S9 meta-case executes `begin`
  inside a subshell that captures the suite-level counters, but `begin` mutates the real
  `$REPO` sandbox state; the subshell-protected theoretical intent (keeping counters out of
  suite totals) is advertised in the comment, yet the subshell also discards the sandbox reset
  performed by `begin`, leaving the suite closing guard scans to run against a sandbox whose
  guard script has been overwritten with the fake `exit 1` stub if any later case reused it.
  The suite exits right after this meta-case in the visible layout, so no observable suite
  failure results — but the ordering invariant (S9 must be last) is implicit and unpinned.»

- **S13** — *Advisory `R3-003` (reliability, WARNING)*: «The pure-comment detection treats a
  value whose text before the first `#` is whitespace-only as EMPTY (spec S2), for every key
  the feeder matches. This is the documented S2c behavior, but it applies equally when the '#'
  appears inside what was previously a quoted literal position (e.g. `KEY= " # x`): the quoted
  form is never reached because the whole value is dropped as a comment. This is stricter than
  baseline for the same input; since the baseline also trimmed before the comment strip in some
  interleavings, and the request itself asked for 'comment-only value is empty', it matches the
  requested behavior — flagged only as an edge worth a fixture, not a defect.»

- **S14** — *Advisory `R2-harness-path-double-derivation` (readability, SUGGESTION)*: «The
  HARNESS variable is built as an absolute directory plus basename of the same BASH_SOURCE,
  then GUARD re-derives the directory with dirname of that absolute path — three
  transformations where one would do, and the reader must trace basename/dirname round-trips
  to see that HARNESS is simply the test file's own path and GUARD sits next to it.»

## Tasks

| ID | Specs | Work unit | Commit |
|---|---|---|---|
| T1 | S1-S4 | self-test del guard: fixtures generados en runtime, matriz detección/paso, RED contra el script actual | this commit |
| T2 | S1-S4 | cerrar S1 (comentarios), S2 (trim + comentario inline), S3 (normalización local) y S4 (feeder) | this commit |
| T3 | S1-S4 | cablear el self-test en el job `ci` + backlog rows + cláusula en AGENTS.md | this commit |
| T4 | S5, S7 | guard: extracción del valor sensible a comillas (el `#` dentro de un valor entrecomillado es contenido, no comentario) + comentario de sección 5 reducido al contrato con punteros | this commit |
| T5 | S8, S9, S5, S6, S10 | harness: un caso `fail` exige además el marcador `::error::`; casos nuevos para el valor entrecomillado con `#`, el comentario benigno con placeholder y la aserción self-guard (el harness no lleva forma de credencial) | this commit |
| T6 | S6, S10 | guía de documentación benigna en AGENTS.md §Secrets & PII + las seis filas del backlog cerradas | this commit |
| T7 | S11, S13 | pins: comilla de apertura sin cierre, comilla-comentario, literal entrecomillado cerrado | this commit |
| T8 | S12, S14 | harness: sandbox propio para el meta-caso y un caso posterior que prueba que el sandbox real sigue intacto; una sola derivación del path | this commit |

## Log

- **L1** — Pedido del owner (verbatim): «Limpiemos primero la Deuda menor opcional (no
  bloqueante). Te parece bien?»
- **L2** — Provenance de los textos de S1-S3: los `advisory_finding_claims` del review
  aprobado `review-fdd47ebfb2131f6d-v12-fix` (línea base: su predecesor
  `review-fdd47ebfb2131f6d` quedó `escalated` por el CRITICAL del falso positivo
  `max_tokens`; el sucesor aprobó con estos tres advisories informational). Se recuperaron
  del transcript de la sesión anterior porque el estado nativo del sucesor no queda
  persistido en el repo. S4 nace de leer el feeder del script contra el ejemplo de S2:
  con `=[^[:space:]]` una asignación espaciada no se escanea en absoluto.
- **L3** — Riesgo declarado del work unit: `Risk: item 2 (guard de secretos/PII) + item 5
  (superficie de entrega: check `ci` REQUIRED) + item 6 (el guard no tenía test)`.
  Verificación: self-test (matriz de casos) + pipeline completo + verifier independiente +
  review nativo.
- **L4** — RED observado antes del fix: 13/15 casos verdes, y los dos rojos son exactamente
  los huecos reales — `S1 comment` (el guard salía 0 con un literal en un comentario) y
  `S4 feeder` (`KEY = literal` invisible). GREEN con el script corregido: 15/15. El guard
  corrido sobre el árbol completo pasa limpio, y esa misma corrida rechazó primero dos
  archivos del propio work unit (el harness generaba líneas con forma de credencial y el
  doc de la feature escribía la clave del token pegada a un `=` con un valor): se corrigieron generando
  los fixtures en runtime y reformulando la cita — el guard hizo su trabajo sobre su
  propio candidato.
- **L5** — Evidencia de verificación: `gofmt`/`go vet`/`go build`/`go test -race ./...`
  verdes (el work unit no toca Go: el pipeline es el piso); `shellcheck` limpio en ambos
  scripts; self-test 15/15; scan del árbol en HEAD limpio; YAML del workflow parsea.
- **L6** — El verifier independiente encontró que el commit congelado **no pasaba su propio
  gate**: esta misma entrada L4 citaba la clave del token pegada a un `=` y el ban
  estructural (ahora sí, con el feeder de S4) la clasificaba como asignación con valor
  literal, así que `ci` habría fallado en el PR. Reformulada la cita; el scan del árbol en
  HEAD pasa limpio y el self-test sigue 15/15. La lección es exactamente el punto del
  work unit: el guard escanea comentarios y documentos, y el candidato se valida con el
  guard ya corregido, no con el anterior.
- **L7** — Artefactos del verifier (`SBPLACEHOLDER/`, `.backup`) aparecieron en el worktree
  aunque declaró haber usado `mktemp -d`: contenían solo fixtures sintéticos suyos y
  sandboxes con su propio `git init`. Eliminados del worktree (nunca estuvieron trackeados
  ni entraron al candidato: la proyección es `committed-only` sobre `9fd15b9`).
- **L8** — Pedido del owner (verbatim): «Arregla los 6 advisories informational del review».
  Los seis textos se citan desde el relay del review aprobado `review-8c8e99eb93eb29de`
  (tier HIGH). Ejemplo original completo del advisory S6, para el registro: la línea de guía
  de migración del reviewer unía la clave del token, un `=` y un valor literal de ejemplo; en la
  spec se cita con `<valor>` porque un literal ahí haría fallar al guard — que es
  precisamente el falso positivo que S6 describe, y la razón por la que T6 agrega la guía de
  documentación benigna.
- **L9** — Decisiones de fix: (a) S5 se corrige de verdad y no se documenta como aceptado:
  la extracción pasa a ser sensible a comillas (si el valor empieza con comilla, el
  contenido entre la comilla de apertura y su cierre es el valor; lo que sigue es
  comentario), con un caso que hoy pasa y debe fallar. (b) S6/S10 no cambian el
  comportamiento —la estrictez sobre comentarios es la pedida en S1— sino que se vuelven
  ejecutables: un comentario con placeholder debe pasar (hoy no estaba pinneado) y la guía
  queda escrita. (c) S7 se resuelve acortando el comentario al contrato: la proveniencia
  queda en este documento, no en el script. (d) S8 se hace ejecutable al final del harness.
  (e) S9 endurece el verificador del harness, no el guard.
- **L10** — RED/GREEN de este segundo work unit: antes del fix, el harness daba **19 verdes
  y 3 rojos**, y los tres rojos eran S5 (`"<x> # note"`, `'${VAR} # note'` y `${VAR}abc`
  pasaban el guard). Medición directa sobre el guard anterior, línea por línea:
  `"abc # note"` → rc=1, `"<x> # note"` → **rc=0**, `'${VAR} # note'` → **rc=0**. Es decir, la
  letra del advisory se quedaba corta: además del truncamiento del hash, el recorte dejaba un
  fragmento con forma de placeholder y un **literal entrecomillado pasaba** (fail-open). El
  fix hace dos cosas: extracción sensible a comillas y placeholder de **valor completo**
  (`${VAR}` / `$VAR` / `<...>` y nada más), así que `${VAR}abc` y `<x> # note` fallan.
  GREEN después: 22/22, scan del árbol limpio, `shellcheck` limpio.
- **L11** — Nota de método (autocrítica del harness): el fixture de S5b no producía la línea
  que decía producir — `${VAR}` se expandía por comillas anidadas y el caso pasaba con un
  valor distinto del declarado. Reemplazado por el builder `squoted()` (argumento
  single-quoted, sin expansión). Un caso de test que no genera el fixture que declara es
  exactamente el tipo de defecto que S8 ahora vuelve imposible de esconder: la aserción
  self-guard corre el guard sobre el harness real.
- **L12** — Evidencia de verificación del work unit: suite 22/22; scan del árbol limpio con el
  guard nuevo (rechazó la cita inline de S6 en el doc, reformulada, y la reformulación de L8
  antes de eso); `shellcheck` limpio; `gofmt`/`go vet`/`go build`/`go test -race ./...`
  verdes como piso del repo (el unit no toca Go).
- **L13** — El verifier independiente encontró **dos defectos reales** en el primer commit
  del unit (`b30e442`), ambos corregidos antes del review:
  1. **Regresión contra S2 que introduje yo**: `TELEGRAM_BOT_TOKEN=    # reason` pasaba en
     base y pasaba a fallar. Mecanismo: el primer `trim` borraba el whitespace antes de que
     el strip de comentario inline pudiera verlo, así que un valor que era **solo un
     comentario** se leía como literal. Fix: la detección de «comentario puro» corre sobre el
     valor **crudo** (todo lo anterior al primer `#` es blanco ⇒ valor vacío) y sigue pasando.
     Pinneado como `S2c` (plano y espaciado).
  2. **El placeholder de valor completo aceptaba formas desbalanceadas**: `${BOT` y `$BOT}`
     pasaban por un regex con llaves opcionales, así que el contrato «`${VAR}`/`$VAR`/`<...>`
     y nada más» no era literal. Fix: dos regex balanceadas (llaveada y desnuda). Pinneado
     como `S5e`/`S5f`, más `S5g` (`${BOT_2}` pasa) y `S5h` (una expansión de parámetro
     `${BOT#a}` es literal, no placeholder).
  RED del segundo round: **24 verdes / 3 rojos** (`S2c`, `S5e`, `S5f`). GREEN: **27/27**.
  Las 16 probes del verifier (incluidas sus tres observaciones de asimetría `${2BOT}`,
  `$BOT-suffix`, `"${BOT#a}"`) reconfirmadas una por una contra el guard final.
- **L14** — Lección de este unit: los advisories **informational** no son inocuos por ser
  informativos. El primero (S5) escondía un fail-open real (literal entrecomillado pasando) y
  mi propio fix metió una regresión de falso positivo (S2) que solo el verifier cazó —
  ninguna de las dos cosas la habría detectado el suite sin los casos nuevos. El patrón que
  funcionó: caso primero (RED), fix después, y el self-guard para que el harness no pueda
  mentirse a sí mismo.
- **L15** — Pedido del owner (verbatim): «Arregla los 4 advisories non-blocking de review».
  Los cuatro textos se citan desde el relay del review aprobado `review-9902a726152d3b0a`.
  Triage: S11 y S13 **no piden cambio de comportamiento** (se midió: `TOKEN="a # b`,
  `TOKEN='a # b`, `TOKEN= " # x` y `TOKEN="a # b"` ya fallan correctamente) — son pins. S12 sí
  es un defecto de diseño del harness: el meta-caso dejaba el stub `exit 1` en `$REPO` y el
  suite sobrevivía solo porque ese caso era el último. S14 es estructural (tres
  transformaciones de path donde alcanza una).
- **L16** — *(Corregido en L19: este párrafo afirmaba un RED que no existe.)* RED/GREEN de este
  unit: **no hubo RED observable**. El pin posterior al meta-caso pasa también con el layout
  anterior, porque cada caso arranca con `begin`. El meta corre en un sandbox propio
  (`$SANDBOX/meta`), así que el orden deja de importar y el caso posterior verifica el guard
  real.
- **L17** — Hallazgo del triage de S12, con la prueba: la versión **anterior** del meta-caso
  también pasa la suite completa (31/31) si se le agrega un caso posterior, porque **cada caso
  arranca con `begin`**, que reconstruye `$REPO` y vuelve a copiar el guard real. Es decir, el
  modo de falla que describe R3-002 **no es alcanzable** con el layout actual: el invariante
  «S9 va último» no estaba roto, solo no estaba escrito. Se aplica el aislamiento igual
  (sandbox propio para el meta: menos estado compartido, y el caso posterior lo prueba), y se
  registra acá que no hubo RED observable — inventarlo habría sido mentir sobre la evidencia.
  Igual criterio para S11/S13: se midió que los cuatro bordes de comilla ya fallan
  correctamente antes de este unit; son pins, no fixes.
- **L18** — Evidencia de verificación: suite **31/31**; `shellcheck` limpio; scan del árbol
  limpio; contrafáctico de S12 ejecutado en un `mktemp -d` (nunca en el repo) y descartado.
  Pipeline Go verde como piso (el unit no toca Go).
- **L19** — El verifier independiente refutó lo que L16 afirmaba: reprodujo el contrafáctico
  (meta-caso viejo + caso posterior) e instrumentó el sandbox — el stub **sí** queda en `$REPO`
  después del meta (`guard_is_stub_after_meta=YES`) y aun así el suite pasa 31/31, porque `begin`
  reconstruye el sandbox. Conclusión: el RED que L16 registraba **no existe**; L16 y L17 se
  contradecían y el doc quedaba con la afirmación falsa. L16 queda corregido arriba y el episodio
  se registra como el segundo autoengaño del mismo patrón en este trabajo: implementar el fix y
  su caso juntos hace desaparecer el RED, y solo una contraprueba externa lo revela.
- **L20** — Dos correcciones más del verifier: (a) el mensaje de commit decía «the four quote
  edges» cuando solo había tres pinneados — se agregó el que faltaba (`S11c`, comilla simple sin
  cerrar) para que la afirmación sea verdadera y no al revés; (b) el mecanismo que describe el
  texto del advisory S13 no coincide con el código actual (la comilla de apertura hace que el
  test de comentario puro no dispare, así que el valor llega a la extracción quote-aware y se
  testea su contenido `# x`): el advisory es impreciso en la prosa, la detección pinneada es real
  y el doc lo cita verbatim según el canon.
- **L21** — **Falso positivo del ban estructural §5 sobre código Go (S-B, 2026-12-05).** El guard
  marca toda línea cuya clave termina en `token` y cuyo valor no es un placeholder, y **no distingue
  un `.env` de un statement Go**. `token = base64.RawURLEncoding.EncodeToString(raw)` en
  `sessionToken` de `internal/application/usecase/login.go` hizo fallar el check requerido `ci` del
  PR #173: la variable local se llamaba `token` y se asignaba a una expresión.
  - **Resolución: se renombra el local, no se debilita el guard.** `mintSessionToken` devuelve
    `minted` y el digest se calcula en `sessionTokenHash`; el porqué queda escrito en el código.
    Enseñarle al guard a excluir `.go` habría abierto el mismo agujero que existe para cerrar (un
    token literal *puede* vivir en código fuente).
  - **Regla para el futuro**: un identificador Go que termine en `token` y se asigne a algo que no
    sea `${VAR}`/`$VAR`/`<...>` va a fallar el scan. Nombrarlo distinto es más barato que cambiar el
    guard. Si se quisiera excluir el lenguaje, el cambio exige actualizar la matriz de
    `test-scan-forbidden-identifiers.sh` y no debe hacerse en silencio dentro de una unidad de otra
    materia.
