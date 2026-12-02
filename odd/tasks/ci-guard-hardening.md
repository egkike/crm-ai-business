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

## Tasks

| ID | Specs | Work unit | Commit |
|---|---|---|---|
| T1 | S1-S4 | self-test del guard: fixtures generados en runtime, matriz detección/paso, RED contra el script actual | this commit |
| T2 | S1-S4 | cerrar S1 (comentarios), S2 (trim + comentario inline), S3 (normalización local) y S4 (feeder) | this commit |
| T3 | S1-S4 | cablear el self-test en el job `ci` + backlog rows + cláusula en AGENTS.md | this commit |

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
