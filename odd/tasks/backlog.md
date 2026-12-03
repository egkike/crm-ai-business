# Advisory backlog — review follow-ups

> Inventario durable de hallazgos **no bloqueantes** de reviews aprobados. Cada fila cita su
> review lineage y su disposición; nada de acá bloquea la entrega ni reabre un review.

> **Método** (auditoría completa sobre `main @ e1ca8*`): cada fila se clasificó **leyendo el código**,
> no por su propia disposición. Tres secciones, y la diferencia importa:

> - **Abiertos** — el hallazgo sigue siendo cierto y hay trabajo pendiente, con dueño.
> - **Aceptados** — el hallazgo sigue siendo cierto y ya se decidió no actuar (diseño aceptado u
>   observación de bajo valor). Se conservan para no volver a discutirlos.
> - **Cerrados** — ya está hecho (`Fixed`, con la evidencia) o dejó de aplicar (`Obsolete`).

> Un «fixed» se cita con archivo:línea o con el test que lo prueba — nunca con un commit sin
> verificar como ancestro de `main`: cuatro filas afirmaban un fix sobre `bcbff24`, que no está en
> `main`. Y el id suelto no identifica nada: `R3-001` aparece en doce lineages distintas, sólo
> `id + lineage` es único.

## Abiertos (17)

| ID | Hallazgo | Dueño |
|---|---|---|
| R2-001 (review-31ae9e99067acc33) | lookupAccount/lookupClient/findAccount/findClient structural duplicates (4 places) | **Post-F1 refactor sweep** — unify helpers in a type:refactor work-unit |
| R3-002 (review-31ae9e99067acc33) | ErrCallerNotFound sentinel reused across 4 queries — 'no match' vs 'table absent' needs query order to distinguish | **Post-F1 refactor sweep** — same pass as R2-001 |
| R2-001 (review-8fc68db721abce52) | transition-cap subtest builds 2256 unique pairs with labeled-loop bookkeeping; a ring of 201 valid transitions over 50 states tests the same rule simpler | **Next domain test touch** — simplify when T3/T4 touch the file |
| R3-tickets-rotation-renamed (review-3541f9c38c60e2af) | nextDeadline uses time.Now() at the use case boundary, so deadline_at and updated_at of the same statement can disagree by fractions of a second | **Fold into T6's clock-port decision** — the scheduler is the consumer that cares; a clock port (or transactional timestamp) belongs there |
| R3-visibilityf-staff-test-authority (review-66ae34a0119d47f4) | the usecase fake mirrors the repository SQL semantics of `page()`; a change in the real visibility predicate could pass the usecase suite silently | **Advisory 2026-11-29** — mitigated by the real-SQL repository coverage (the RF8 listing tests run against migrated SQLite). Keep the double and the adapter predicate in sync, or move an assertion down to the repository test |
| ci.yml-header-run-reference-rot (review-t6ci-recovery-1) | the `ci.yml` header cites a workflow run id that lives outside the repository, so the reference rots and a reader cannot verify it | **Advisory 2026-11-29** — cite the check names / ruleset instead of a run id; fold into the next `.github/workflows/` touch |
| R3-sweep-bound-message-coupling (review-0713f4c9bdb1bf45) | the astronomical-deadline subtest asserts a verbatim fragment of the Spanish message ('máximo de 8760 horas'), coupling the test to wording instead of the semantic class; the 8760 cap itself is not in that candidate's patch view | **Advisory 2026-11-29** — when the next domain test touch happens, prefer asserting the semantic code + a lowercase-agnostic grep on the number, not the full phrase |
| R3-sweep-fallback-empty-type-id (review-0713f4c9bdb1bf45) | fakeTicketStore.CreateTicket resolves TicketTypeID via a name→id map that yields "" for any type name a test invents; a test creating an unmapped type and reading back the id gets "" | **Advisory 2026-11-29** — extend ticketTypeIDs in the same breath as any test that invents a type name; the map returning empty is honest, not a defect |
| loss-log-uses-stdlib-log (review-d1c4caf768bf04aa R3-001) | the alert-loss log lines use the stdlib log.Printf; a structured logger would survive log aggregation better | **Disposition 2026-11-29 (checked)** — the service has no structured logger (no slog/zap; log.Printf is the current convention); the advisory's condition ("if the service uses one") is false. Revisit only when a logging facade lands |
| R3-001 / R3-002 (review-22959929c1595924) | the close fires only on a completed CI, and duplicate PRs from one fork branch resolve ambiguously | **Tracked above** — same rows as the successor review; no separate action |
| R3-005 (review-5c246ac9f0c2562b) | `appendFragmentSlots` starts each fragment's grid at the fragment start even when the whole head is before `query.From`, skipping those starts afterwards | **Next `slots.go` touch** — cosmetic (few slots, same result); start the grid at `max(fragment start, From)` when that file is next edited |
| R3-004 (review-13c4be7caf94a3e0) | the new four-line block comment on begin() is dense prose documenting a harness contract; it is accurate but reads as an essay where two lines would carry the same invariant | **Next harness touch** — compress it to the invariant without losing the subshell rule |
| R1-nil-buffer-no-guard (review-9acbf3ac9bdc06e4) | when bufferMin is nil, ReplaceWeekAndBuffer performs no bookable-account guard inside the transaction: the delete+insert write the week for any account id, including one that is deactivated or not bookable, because the only re-proof of bookability is the guarded buffer UPDATE, which is skipped in the nil-buffer path | **Next `schedules.go` touch** — run the guard on every path (a `UPDATE accounts SET buffer_min = COALESCE(?, buffer_min) WHERE id = ? AND is_bookable = 1 AND is_active = 1` whose rowsAffected answers for both cases) or state in the method's comment that the re-proof only happens with a buffer; the first option is what closes the contract |
| prefill-address-write-after-insert (own finding, T7) | the client's address is written in a second statement after the client insert, so a failure between them leaves a registered client with no stored address — the same state as a client that never shared one, and the caller reads an internal error | **Fixed** — T7 advisories unit: `ClientsRepo.CreateClientWithAddress` writes the row and its place in ONE transaction (`internal/repository/clients.go`), and `RegisterClientWithAddress` uses it for a first admission while the idempotent path stays a place-only update (`internal/application/usecase/clients.go`). `TestCreateClientWithAddressIsOneTransaction` injects the failure with the `default_lng` CHECK and asserts no client row survives it; `TestCreateClientWithAddressStoresTheRowAndItsPlace` and `TestRegisterClientWithAddressAdmitsTheRowAndItsPlaceInOneWrite` pin the pair, and `TestRegisterClientWithAddressKeepsTheIdempotentPathAPlaceOnlyUpdate` pins the retry shape |
| R3-004 (review-4752ce9307f33209) | the wire schema declares `minimum`/`maximum` for lat/lng, but the raw tool path performs no schema validation and `decodeRegisterClientArgs` only checks types, so an out-of-range coordinate is answered as `-32002 invalid_client_address` instead of the `-32602` the advertised JSON Schema implies | **Fixed** — T7 advisories unit: bounded in the decoder, because the schema promises it. `decodeRegisterClientArgs` refuses a lat/lng outside the published range with its own -32602 `invalid_arguments` message and the input schema is built from the same four constants (`internal/mcp/register_client.go`), so a published bound cannot exist unenforced; `usecase.ClientAddress.Validate` keeps the pair/address rules and can still refuse semantically. `TestRegisterClientRejectsOutOfRangeCoordinatesAsProtocolErrors`, `TestRegisterClientAcceptsTheCoordinateBoundaries` and `TestRegisterClientSchemaDeclaresTheBoundsTheDecoderEnforces` pin the three halves |
| R1-store-copy-of-register-chain / R3-002 (review-3bedea9422c35a63) | `admitWithPlace` copies the `RegisterClient` use case by value (`chain := *uc.register`) to swap one collaborator: if it ever gains a mutable or non-copyable field (a mutex, a counter, a non-pointer collaborator) the copy silently snapshots or races it. Today every shared field is a pointer, so behaviour matches | **Next `clients.go` touch** — pass the store to `Execute` as a parameter, or document the copy as a contract of `RegisterClient` |
| R3-003 / R4-001 (review-3bedea9422c35a63) | the idempotent (existing-client) path still writes the place in a second statement after the chain resolved and the rate-limit budget was spent; if that write fails the caller reads an internal error and the existing client keeps its previous place | **Next `clients.go` touch** — either accept it explicitly in the comment (no row is created, so there is no pair to un-mix) or return the previous place as unchanged success instead of an error |

## Aceptados (27)

| ID | Hallazgo | Decisión |
|---|---|---|
| R1-port-range (review-15ebf00d81654095) | `resolvePort` accepts ports < 1024 | **No action** — loopback dev skeleton; acceptable, revisit if the listener ever binds non-loopback |
| R3-003 (review-15ebf00d81654095) | `go.mod` pins go 1.27.4 (fine-grained) — CI toolchain resolution dependency | **Monitor** — first CI run green (run 45884152670); no action |
| R1-001 (review-10f6baa897a67c71) | pr-gate.yml: non-numeric guard now exit 1 — fail-closed accepted, spurious red at worst | **No action** — accepted design (sweep review) |
| R1-002 (review-10f6baa897a67c71) | pr-gate.yml: issue_labels still swallows gh stderr; improved message mitigates | **No action** — message is honest and actionable |
| R2-sleep-constant (review-10f6baa897a67c71) | pr-gate.yml: bare 5s literal in the backoff | **No action** — surrounding comment explains the intent |
| R4-001 (review-10f6baa897a67c71) | pr-gate.yml: single fixed backoff, latency grows with linked issues | **No action** — bounded gate (seconds); revisit only if linked PRs grow large |
| R4-002 (review-10f6baa897a67c71) | pr-gate.yml: empty ISSUE now fails vs skips — unreachable in practice (event field always set) | **No action** — out-of-domain input |
| R1-ordering-failclosed-disabled (review-68febdeb10f15fde) | corrupt-row guards run before the Enabled check → corrupt disabled row reports internal error instead of account_disabled | **No action** — fail-safe; error-classification nuance only |
| R2-msg-collision (review-68febdeb10f15fde) | adapter forgetting Enabled surfaces as ErrAccountDisabled, indistinguishable from a real disabled account | **No action** — T4 adapter sets Enabled from is_active strictly (test pins it); residual risk documented |
| R3-002 (review-68febdeb10f15fde) | corrupt-row guard order couples to the observable outcome | **No action** — same nuance as R1-ordering |
| R1-ascii-fold (review-31ae9e99067acc33) | lower() folds ASCII only — non-ASCII local parts compare byte-exact | **No action** — documented deterministic behavior (schema + adapter) |
| R1-enabled-shadow (review-31ae9e99067acc33) | disabled account sharing an identifier shadows a coexisting client row forever | **No action** — spec-compliant (§3.8 accounts-first); F4 panel note: warn when transferring identifiers |
| R1-enum-oracle (review-923a035dd8dd3224) | distinct registration rejections let a gateway-controlling prober map internal identifiers | **Resolved by owner** — keep distinct messages (honest UX, predecessor contract); threat model documented: X-Caller-Id is injected by the trusted loopback gateway, senders cannot present arbitrary identifiers |
| R3-002 (review-923a035dd8dd3224) | limiter budget burned by attempts that fail after admission | **No action** — fail-closed by design; retry-UX note for the F2 scheduler backlog |
| R1-transport-identity-header-trust (review-f90b8b8884381ad5) | identity taken solely from X-Caller-Id with no verification | **No action** — documented design: mitigated by the loopback invariant pinned at the composition root |
| R3-arglimit-undeclared (review-9e50b7843687095a) | argLimit/argOffset live in another file of package mcp, so the sync comment does not cover them | **No action** — cosmetic; the names compile from catalog.go |
| R2-002 (review-8fc68db721abce52) | `CodeInvalidWorkflowState` comment enumerates six sub-rules in prose; a table would keep prose and rules in sync | **No action** — informational; the comment is accurate today |
| R2-004 (review-8fc68db721abce52) | `validMinimal` under-describes its role as the shared mutation base of the rejection tables (`baseConfig` reads more honestly) | **No action** — informational |
| R4-002 (review-facf75c0a9cacc06) | CreateArea is not retry-safe (committed insert + lost response → UNIQUE violation on retry); AssignStaff already uses ON CONFLICT DO NOTHING | **No action yet** — no caller retries today; note for T4's tool design |
| R3-tickets-rotation-no-cursor (review-3541f9c38c60e2af) | NextAreaAssignee returns "" for empty area and for refuse-to-assign alike — callers cannot distinguish; tests cover the paths but production wiring cannot | **No action** — documented contract (empty = no assignment, by design; an empty area is not an error); revisit only if T4/T6 need the distinction |
| run-stop-scheduler-branch-untested (review-d1c4caf768bf04aa R3-003) | run()'s error branch after RunAlertSweeper is unreachable by construction: buildMCPHandler proves NewAlertSweeper starts with the same tick before run() reaches the call | **Disposition 2026-11-29 (checked)** — accepted as defense-in-depth; a test would need an injection refactor for 3 unreachable lines. Do not test it; revisit only if a second RunAlertSweeper call site appears |
| mark-alert-not-area-scoped (T6 worker report, mx27hfnc-4-4isw) | mark_alert_as_sent accepts any internal caller's id without area narrowing (RF11 names no scoping; ids surface through the caller's own narrowed page) | **Advisory 2026-11-29** — accepted for F2 with the use case comment; revisit if a non-Hermes internal consumer appears (RF8-style narrowing would be the model) |
| R1-gate-self-editable (review-0724f59de3f15570) | moving the required gate to `pull_request` makes it self-neuterable: the workflow file evaluated is the PR's merge commit, so a same-repo PR could weaken the linkage/approval/label validation and still satisfy the required check | **Accepted (owner decision, issues #98/#100)** — `pull_request` is the only trigger whose job produces a check the ruleset accepts, and the event policy that would restore `pull_request_target` does not exist in this repository. Control: the owner reads `pr-gate.yml` in the diff of any PR touching it |
| R3-001 (review-e59b2a3d8572dff8) | the redirect now fires only as a downstream effect of a completed `ci` run, so a fork PR whose `ci` never completes is never closed | **No action (documented)** — the workflow is policy, not a security control: it runs on the first completed CI of the fork PR, and a skipped/failed CI leaves the PR open for a human, which is the safe direction |
| R4-002 (review-4752ce9307f33209) | `CreateBooking` now reads the client's place before the insert on every domicilio/delivery without an address, so a failing read (a locked database) turns what was a semantic `invalid_booking_address` into an internal error | **Fixed** — T7 advisories unit: the class is decided and documented at the branch. A failing read stays an INTERNAL error and is never read as "the client has no stored place", because that would state a fact about the data nothing measured; an empty place keeps the domain's `invalid_booking_address` (`bookingPlace`, `internal/application/usecase/bookings.go`). `TestCreateBookingSeparatesAnEmptyPlaceFromAFailingRead` pins both outcomes by error class over the same fixture and request |
| R1-coordinate-rejection-message-change (review-3bedea9422c35a63) | an out-of-range lat/lng now answers `-32602 invalid_arguments` where the baseline answered `-32002 invalid_client_address`: an observable error-code change for the same input | **Deliberate (accepted)** — it is the advisory that unit closed, announced in the issue; the schema now states the bounds the decoder enforces |
| R3-001 (review-3bedea9422c35a63) | `NewRegisterClientWithAddress` refuses any store without `ClientPlaceRegistrar`, so compositions the baseline accepted now fail at construction | **Deliberate (accepted)** — fail-fast for the atomicity contract; the production adapter implements it and the refusal is pinned by its own test |

## Cerrados (108)

### Fixed (97)

| ID | Evidencia |
|---|---|
| R3-001 (review-15ebf00d81654095) | cmd/server/main.go:145-149 filtra http.ErrServerClosed |
| R3-002 (review-15ebf00d81654095) | cmd/server/main_test.go:148-158 pinnea 1 y 65535 |
| R3-004 (review-15ebf00d81654095) | ci.yml:53 golangci-lint-action pinneada por SHA |
| R2-correction-lines-opaque (review-bc24a6f33f5241a5) | AGENTS.md:191-192 explica el criterio de líneas de diff |
| R2-001 (review-bc24a6f33f5241a5) | AGENTS.md:398-400 referencias cruzadas |
| R4-pr-gate-case-silent-exit (review-cc27ad41eef79137) | pr-gate.yml:158-159 exit 1 + ::error:: |
| R4-pr-gate-retry-no-backoff (review-cc27ad41eef79137) | pr-gate.yml:105-111 reintento con espera |
| R2-002 (review-cc27ad41eef79137) | pr-gate.yml:105-111 helper único |
| R3-mcp-body-assert (review-6c2652d0ceedee5c) | cmd/server/main_test.go:44-46 afirma Content-Type |
| misspell/Spanish (T3 worker report) | .golangci.yml:20-32 ignore-rules de misspell |
| R1-lookup-interface-broad-identity (review-68febdeb10f15fde) | callerlookup.go:278-296 + resolver.go:70-77 fail-closed |
| R2-sentinel-type (review-68febdeb10f15fde) | auth/errors.go:58-69 centinelas *CallerError |
| R3-001 (review-68febdeb10f15fde) | mcp/errors.go:170-186 colapsa a -32603 |
| misspell/producto (T4 worker report) | .golangci.yml:28 |
| auth port doc order (T4 worker report) | auth/lookup.go:46-53 'ACCOUNTS FIRST' |
| R2-002 (review-31ae9e99067acc33) | auth/resolver_test.go:58-60 callCount()==0 |
| R2-003 (review-31ae9e99067acc33) | internal/db/open_test.go:49 |
| R2-004 (review-31ae9e99067acc33) | migrate.go:24-35,113-127 seeds con args + validateSeeds |
| R3-001 (review-31ae9e99067acc33) | open.go:120-166 buildDSN con url.Values |
| R3-003 (review-31ae9e99067acc33) | migrate.go:130-140 COUNT/MAX agregado |
| R3-004 (review-31ae9e99067acc33) | open.go:75-110 rollback de creación; open_test.go:79 |
| misspell/clientes (T5 worker report) | .golangci.yml:27 |
| R1-displayname-unbounded (review-923a035dd8dd3224) | register_client.go:34 y :322 tope de 120 runas |
| R3-001 (review-923a035dd8dd3224) | mismo tope; schema maxLength:120 en :65 |
| misspell/conversacional+argumentos (T6 worker report) | .golangci.yml:29-30 |
| R1-backlog-displayname-pending (review-f90b8b8884381ad5) | tope aplicado; filas L48/50/56 leen Fixed |
| R3-dbhandle-leak-composition (review-f90b8b8884381ad5) | main.go:180-188 defer con flag committed |
| misspell/problemas+columnas (T7 worker report) | .golangci.yml:31-32 |
| misspell/transicion (T8 worker report) | .golangci.yml:33 |
| R1-ticket-clientid-trust (review-9e50b7843687095a) | mcp/tickets.go:516-519 rechaza client_id de no-interno |
| R3-schema-decoder-bounds (review-9e50b7843687095a) | tickets.go:501,594,686 aplican las cotas del use case |
| R3-dbhandle-close-untested (review-9e50b7843687095a) | cmd/server/wiring_test.go:35 |
| R3-listresult-iserror (review-9e50b7843687095a) | mcp/tickets_test.go:441-443 afirma IsError |
| R3-mask-split-run (review-e72126401bac0e55) | usecase/tickets.go:1017-1070 enmascarado por cluster, últimos 4 |
| R1-NOTE-RACE (review-e72126401bac0e55) | repository/tickets.go:496-505 touch guardado en tx |
| R3-note-nonatomic (review-e72126401bac0e55) | misma transacción única |
| R3-coverage-scope (review-5454437ecf8e8556) | volume_test.go:46-51; índice schema.go:625 |
| R2-003 (review-f2804076427b37a2) | odd/tasks/core-mcp.md:81 marca e-mail pendiente |
| R3-1 (review-8fc68db721abce52) | domain/workflow.go:133-142,267 tope 8760 |
| R3-2 (review-8fc68db721abce52) | workflow.go:214-227 regla de espacios |
| R3-3 (review-8fc68db721abce52) | workflow_test.go:97 acepta 1h |
| R2-003 (review-8fc68db721abce52) | usecase/errors.go:12-22 nombra la condición de borrado |
| R3-002 (review-facf75c0a9cacc06) | repository/workflow_parity_test.go:12-23,152-155 |
| R4-001 (review-facf75c0a9cacc06) | usecase/workflow_admin.go:207-232 rechaza borrados |
| R3-ticket-type-default (review-3541f9c38c60e2af) | repository/roundrobin.go:25-31 documenta el trade-off |
| R3-tickets-ticket-type-rule (review-3541f9c38c60e2af) | repository/tickets_test.go:246 |
| R3-1 (review-fed0cbe89c459363) | mcp/tickets_engine_test.go:115 afirma el estado |
| R3-2 (review-fed0cbe89c459363) | mcp/tickets_test.go:83-91 mapa nombre→id |
| R3-3 (review-fed0cbe89c459363) | tickets.go:103 deriva MaxTicketTypeNameLen |
| actions-pin-by-SHA (review-t6ci-recovery-1) | ci.yml:33,36,53 las tres uses con SHA |
| enqueue-failure-after-commit (review-d3ae28018c6f28db R3-001) | usecase/tickets.go:444-446,917-919 sólo log |
| scheduler-tick-unbounded (review-d3ae28018c6f28db R3-002) | main.go:419-424 rechaza sub-segundo |
| runalertsweeper-swallows-config (review-d3ae28018c6f28db R3-003) | main.go:397-402 rechaza antes de committed=true |
| R3-001 (review-9902a726152d3b0a) | harness :247-253 S11a/S11b |
| R3-002 (review-9902a726152d3b0a) | harness :269-284 sandbox meta + S12 |
| R3-003 (review-9902a726152d3b0a) | harness :260-262 S13 |
| R2-harness-path-double-derivation (review-9902a726152d3b0a) | harness :24-27 un solo SCRIPT_DIR |
| R3-area-off-grid-false-slot-taken (review-69e9947ad3130528) | usecase/bookings.go:1491-1498 CodeBookingSlotOffGrid |
| R3-rotation-counts-cancelled (review-69e9947ad3130528) | repository/bookings.go:159 state = 'activa' |
| R3-cancel-readback-race (review-69e9947ad3130528) | repository/bookings.go:284-310 una sentencia guardada |
| R1-arbitrary-head-lookup (review-e59b2a3d8572dff8) | close-unsolicited-prs.yml:96 igualdad por head SHA |
| R1-branch-query-injection (review-e59b2a3d8572dff8) | close-unsolicited-prs.yml:89 path fijo pulls?state=open |
| R3-002 (review-e59b2a3d8572dff8) | close-unsolicited-prs.yml:104-112 >1 → warn, no cierra |
| R3-003 (review-e59b2a3d8572dff8) | close-unsolicited-prs.yml:90-95,124-129 rc + ::warning:: |
| R3-004 (review-e59b2a3d8572dff8) | close-unsolicited-prs.yml:45 clave repo+head_sha |
| R1-comment-accuracy (review-e59b2a3d8572dff8) | close-unsolicited-prs.yml:37-46 describe el path real |
| R3-005 (review-e59b2a3d8572dff8) | AGENTS.md:347-349 y :373-374 |
| R1-arbitrary-head-lookup (review-22959929c1595924) | duplicado de L110 |
| R1-branch-query-injection (review-22959929c1595924) | duplicado de L111 |
| R3-003 / R3-004 (review-22959929c1595924) | ambas mitades shipadas (:90-95, :45) |
| R2-meta-begin-global-reliance (review-96663aa3b93a533f) | harness :52-58 regla del subshell |
| R2-s11-comment-cites-count (review-96663aa3b93a533f) | harness :237-239 nombra los cuatro edges |
| R3-002 (review-96663aa3b93a533f) | harness :52-58 contrato de begin() corregido |
| R2-001 (review-a6fb1cc78513dc40) | domain/booking.go:178; schedule_test.go:28 |
| R2-002 (review-a6fb1cc78513dc40) | docs/PRD.md:986 1.14 es la última fila |
| R3-mixed-instant-precision (review-a6fb1cc78513dc40) | domain/instant.go:65 NormalizeInstant |
| R3-001 (review-5c246ac9f0c2562b) | domain/slots_test.go:576 test de fall-back |
| R3-002 (review-5c246ac9f0c2562b) | slots_test.go:607 ascendente sin duplicados |
| R3-003 (review-5c246ac9f0c2562b) | domain/slots.go:67-71 guard maxBuffer |
| R1-trim-before-quote-strip (review-8c8e99eb93eb29de) | scan-forbidden-identifiers.sh:148-156 quote-aware; S5a-c harness :140-151 |
| R1-comment-strictness-fp (review-8c8e99eb93eb29de) | AGENTS.md §Secrets; S10 harness :174-179 |
| R2-guard-comment-density (review-8c8e99eb93eb29de) | scan-forbidden-identifiers.sh:120-129 contrato y punteros |
| R2-scan-fixtures-self-contained (review-8c8e99eb93eb29de) | harness :63 se copia a sí mismo; S8 :264-268 |
| R3-002 (review-8c8e99eb93eb29de) | harness :99-108 exige marcador ::error:: |
| R3-003 (review-8c8e99eb93eb29de) | S10 harness :174-179 |
| R1-comment-skip-gap (review-fdd47ebfb2131f6d-v12-fix) | scan-forbidden-identifiers.sh:130-186 escanea toda línea |
| R3-001 (review-fdd47ebfb2131f6d-v12-fix) | scan-forbidden-identifiers.sh:148-158 trim→comentario→placeholder |
| R3-002 (review-fdd47ebfb2131f6d-v12-fix) | scan-forbidden-identifiers.sh:101-104 bot_lc local |
| feeder-spaced-assignment (own finding, issue #82) | scan-forbidden-identifiers.sh:186 feeder admite espacios |
| R1-notes-schema-length (review-a7ca1b824b88fd06) | mcp/bookings.go:911-919 tope 2000 runas; test :526 |
| R1-warn-annotation-branch (review-13c4be7caf94a3e0) | close-unsolicited-prs.yml:99 limpia controles y ::→# |
| R3-002 (review-13c4be7caf94a3e0) | duplicado de L146 |
| R3-001 (review-13c4be7caf94a3e0) | close-unsolicited-prs.yml:88-89 --paginate |
| R3-003 (review-13c4be7caf94a3e0) | close-unsolicited-prs.yml:100 conteo awk |
| R1-buffer-week-non-atomic (review-70e4bdf3dfdd4d1b) | repository/schedules.go:172-196 una tx; test :256 |
| RF10-prefill-default-address (F3 DoD gap) | schema.go:380,388 + usecase/bookings.go:744-763 |
| R3-003 (review-4d52c4c09a16a422) | la fila duplicada `prefill-address-write-after-insert` quedó una sola vez: eliminada en #134 y el formato del archivo la previene |

### Obsolete (10)

| ID | Por qué ya no aplica |
|---|---|
| R1-001 / R1-002 (review-cc27ad41eef79137) | el re-flag best-effort ya no existe: pr-gate.yml:180-186 falla el job |
| R3-mcp-errch-drain (review-6c2652d0ceedee5c) | main.go:112 make(chan error, 1): el envío no puede bloquear |
| CallerError placement (T3 worker report) | internal/domain/ existe; CallerError se queda en auth por decisión de T6 |
| R1-transition-state-decode (review-9e50b7843687095a) | vocabulario por tipo: tickets.go:608-647 string libre por diseño, pinneado en tickets_engine_test.go:151 |
| R3-001 (review-facf75c0a9cacc06) | terminal es config: 'cerrado' fijo ya no existe, usecase/tickets.go:630-638 |
| R3-001 (review-b4111ae51d208389) | AGENTS.md:336-340 nombra las tres sondas |
| R3-001 (review-96663aa3b93a533f) | verificado benigno: el redirect de run_guard lo crea, harness :89 |
| R3-004 (review-5c246ac9f0c2562b) | premisa refutada: bookings nace en la migración 6, schema.go:231-243 |
| R1-coordinates-unbounded (review-a7ca1b824b88fd06) | claim refutado: domain/booking.go:343-360 y usecase/clients.go:83-104 |

| R3-001 / R3-002 (review-4d52c4c09a16a422) | falsos positivos verificados: el check de nil vive en `bookings.go:298` y la fila del test en `bookings_test.go:407`, ambos del commit de T7, que ese candidato no tocaba |

> Filas fusionadas por ser el mismo hallazgo en otra lineage: `R1-displayname-unbounded (review-923a035dd8dd3224)`, `R3-dbhandle-leak-composition (review-f90b8b8884381ad5)`, `R1-transition-state-decode (review-9e50b7843687095a)`.
