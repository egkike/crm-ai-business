#!/usr/bin/env bash
# Self-test for verify-backlog.sh (AGENTS.md rule 11 bookkeeping).
#
# Why a harness exists at all: the verifier is the manual gate of AGENTS.md rule 11
# (a human runs it before committing ledger rows; it is deliberately not a `ci`
# step), so any edit to its awk program must be unable to silently lose a rule or
# invent a violation. Each case below builds its ledger at runtime inside a
# throwaway sandbox — never a committed fixture that could itself violate a rule —
# and the suite never reads the real odd/tasks/backlog.md (a verifier that fails
# on the real ledger is evidenced by running it, not by pinning it here).
#
# Every case runs the REAL script and asserts its exit status AND the rule name it
# prints: an exit status alone is not a detection, so a verifier that dies for an
# environmental reason must not count as a bite (the meta cases below prove that
# adjudication itself fails when the marker is missing or names another rule).
#
# Exit 0 = every case matched.

set -uo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
VERIFIER="$SCRIPT_DIR/verify-backlog.sh"
SANDBOX="$(mktemp -d)"
CASE_FILE="$SANDBOX/backlog.md"
OUT="$SANDBOX/out"
fails=0
passes=0

cleanup() { rm -rf "$SANDBOX"; }
trap cleanup EXIT

# One fixture per case: rewrite the sandbox ledger from scratch, so no case
# inherits the previous one's rows. Every ledger declares its admitted owner forms
# first — rule 3 rejects one that does not — so each case tests its own rule instead
# of that declaration gate; `bare_fixture` is the case that omits the declaration.
OPEN_HEADER='> **Dueños admitidos en `## Abiertos`**: `Segundo barrido post-F6` · `Migración 13` · `F6` · `decisión del owner` · `decisión de producto`'
fixture() { printf '%s\n' "$OPEN_HEADER" '' "$@" > "$CASE_FILE"; }
bare_fixture() { printf '%s\n' "$@" > "$CASE_FILE"; }

run_verifier() { bash "$VERIFIER" "$CASE_FILE" >"$OUT" 2>&1; }

pass() { passes=$((passes + 1)); printf 'ok   %s\n' "$1"; }
bail() { fails=$((fails + 1)); printf 'FAIL %s\n     %s\n' "$1" "$2"; }

# check_rule <case name> <rule> [expected detail fragment]
# The verifier must exit non-zero, print EXACTLY ONE violation, and that line must
# be `<rule>: <detail>`. One violation proves the fixture isolates the rule; the
# detail fragment (when given) proves the mechanism, not just the label.
check_rule() {
  local name="$1" rule="$2" detail="${3:-}" rc=0 n
  run_verifier
  rc=$?
  n="$(grep -c '^verify-backlog: ' "$OUT" || true)"
  if [[ "$rc" -ne 0 && "$n" -eq 1 ]] && grep -q "^verify-backlog: ${rule}: " "$OUT"; then
    if [[ -z "$detail" ]] || grep -qF "verify-backlog: ${rule}: ${detail}" "$OUT"; then
      pass "$name"
      return 0
    fi
    bail "$name" "the ${rule} line did not read '${detail}': $(tr '\n' ' ' <"$OUT")"
    return 1
  fi
  bail "$name" "expected exactly one '${rule}' violation and a non-zero exit; got rc=${rc}, ${n} violation(s): $(tr '\n' ' ' <"$OUT")"
  return 1
}

# check_clean <case name>: exit 0 and NOTHING on stdout or stderr.
check_clean() {
  local name="$1" rc=0
  run_verifier
  rc=$?
  if [[ "$rc" -eq 0 && ! -s "$OUT" ]]; then
    pass "$name"
    return 0
  fi
  bail "$name" "expected a clean exit with no output; got rc=${rc}: $(tr '\n' ' ' <"$OUT")"
  return 1
}

echo "== rule 1: a heading count that disagrees with its own data rows =="

fixture \
  '## Abiertos (3)' \
  '' \
  '| ID | Hallazgo | Dueño |' \
  '|---|---|---|' \
  '| a | x | Segundo barrido post-F6 |' \
  '| b | z | Segundo barrido post-F6 |'
check_rule "heading-count: a section declares one row more than it holds" \
  heading-count "## Abiertos declares 3 but its data rows count 2"

echo "== rule 2: two rows sharing the same first cell =="

fixture \
  '## Abiertos (2)' \
  '' \
  '| ID | Hallazgo | Dueño |' \
  '|---|---|---|' \
  '| dup | x | Segundo barrido post-F6 |' \
  '| dup | z | Segundo barrido post-F6 |'
check_rule "unique-identity: the same id twice (no lineage distinguishes them)" \
  unique-identity "duplicate first cell at line 8 (first seen at line 7): dup"

echo "== rule 3: an admitted owner, and a ledger that declares its forms =="

# The class this rule exists for: a unit id of a phase that already closed. `T6`
# names nothing anybody is obliged to run, so the row has an owner only on paper.
fixture \
  '## Abiertos (1)' \
  '' \
  '| ID | Hallazgo | Dueño |' \
  '|---|---|---|' \
  '| stale | x | **T6** — al abrir settings de staff |'
check_rule "stale-owner: a task id from a closed phase is not an owner" \
  stale-owner "row at line 7 names no admitted owner form, so it points at a closed unit or at nobody: stale"

fixture \
  '## Abiertos (1)' \
  '' \
  '| ID | Hallazgo | Dueño |' \
  '|---|---|---|' \
  '| orphan | x | La unidad que toque el panel |'
check_rule "stale-owner: 'the unit that touches X' is still not an owner" \
  stale-owner "row at line 7 names no admitted owner form, so it points at a closed unit or at nobody: orphan"

fixture \
  '## Abiertos (1)' \
  '' \
  '| ID | Hallazgo | Dueño |' \
  '|---|---|---|' \
  '| owned | x | Segundo barrido post-F6 — la unidad que toque el panel |'
check_clean "stale-owner: the conditional wording WITH an admitted phase passes"

# The forms live in the ledger, so a ledger that never declares them is rejected
# before any row is judged: exactly one violation, not one per row.
bare_fixture \
  '## Abiertos (1)' \
  '' \
  '| ID | Hallazgo | Dueño |' \
  '|---|---|---|' \
  '| undeclared | x | Segundo barrido post-F6 |'
check_rule "owner-forms-undeclared: the ledger never declares its admitted owners" \
  owner-forms-undeclared "the ledger declares no admitted owner forms"

echo "== rule 4: a row that lost or gained a column, or lost its edges =="

fixture \
  '## Abiertos (1)' \
  '' \
  '| ID | Hallazgo | Dueño |' \
  '|---|---|---|' \
  '| short |'
check_rule "row-shape: a row left with a single cell" \
  row-shape "row at line 7 has 1 cells, and every row in this ledger has two or three: short"

fixture \
  '## Abiertos (1)' \
  '' \
  '| ID | Hallazgo | Dueño |' \
  '|---|---|---|' \
  '| wide | a | b | extra |'
check_rule "row-shape: a row with one column too many" \
  row-shape "row at line 7 has 4 cells, and every row in this ledger has two or three: wide"

fixture \
  '## Abiertos (1)' \
  '' \
  '| ID | Hallazgo | Dueño |' \
  '|---|---|---|' \
  '| hollow |  | y |'
check_rule "row-shape: a cell that kept its separators but lost its content" \
  row-shape "row at line 7 has an empty cell: hollow"

fixture \
  '## Abiertos (1)' \
  '' \
  '| ID | Hallazgo | Dueño |' \
  '|---|---|---|' \
  '| unclosed | a | b'
check_rule "row-shape: a row that lost its closing edge" \
  row-shape "row at line 7 does not close with a trailing pipe: unclosed"

# The tolerated shape, pinned on purpose: a two-cell row in a three-column table
# is the ledger's own convention (the second cell carries hallazgo and dueño
# together), so rule 4 must not invent an arity the ledger never held.
fixture \
  '## Abiertos (1)' \
  '' \
  '| ID | Hallazgo | Dueño |' \
  '|---|---|---|' \
  '| merged | hallazgo y dueño en una sola celda — Segundo barrido post-F6 |'
check_clean "row-shape: two cells inside a three-column table is the ledger's convention"

echo "== the ledger a naive checker would misread =="
# A `| ID | … |` header row and its `|---|` separator are a table's SHAPE, not its
# data. Counting them would make the container look short by two and the sums wrong,
# so this case pins the real numbers: two real rows under `## Abiertos`, two children
# under `## Cerrados`, against headings that declare nine.
fixture \
  '## Abiertos (9)' \
  '' \
  '| ID | Hallazgo | Dueño |' \
  '|---|---|---|' \
  '| a | x | Segundo barrido post-F6 |' \
  '| b | z | Segundo barrido post-F6 |' \
  '' \
  '## Cerrados (9)' \
  '' \
  '### Fixed (1)' \
  '' \
  '| ID | Evidencia |' \
  '|---|---|' \
  '| f | done |' \
  '' \
  '### Obsolete (1)' \
  '' \
  '| ID | Por qué ya no aplica |' \
  '|---|---|' \
  '| o | gone |'
run_verifier
rc=$?
if [[ "$rc" -ne 0 ]] \
  && grep -qF 'verify-backlog: heading-count: ## Abiertos declares 9 but its data rows count 2' "$OUT" \
  && grep -qF 'verify-backlog: heading-count: ## Cerrados declares 9 but its children sum to 2' "$OUT"; then
  pass "header/separator rows are ignored: headings are judged on the real rows"
else
  bail "header/separator rows are ignored: headings are judged on the real rows" \
    "expected both heading-count details with the real counts; got rc=${rc}: $(tr '\n' ' ' <"$OUT")"
fi

echo "== a well-formed ledger is silent =="

fixture \
  '## Abiertos (1)' \
  '' \
  '| ID | Hallazgo | Dueño |' \
  '|---|---|---|' \
  '| a | x | Segundo barrido post-F6 |' \
  '' \
  '## Cerrados (2)' \
  '' \
  '### Fixed (1)' \
  '' \
  '| ID | Evidencia |' \
  '|---|---|' \
  '| fixed-row | done |' \
  '' \
  '### Obsolete (1)' \
  '' \
  '| ID | Por qué ya no aplica |' \
  '|---|---|' \
  '| gone-row | obsolete |'
check_clean "clean: counts, ids, owners and shapes all agree"

echo "== meta: the adjudication itself can fail =="

# A verifier that dies non-zero without printing a rule line is NOT a detection:
# `check_rule` must report a miss. The subshell keeps its counters and its fake
# verifier out of the suite (the real $VERIFIER/$CASE_FILE are untouched).
if (
  VERIFIER="$SANDBOX/fake-silent.sh"
  printf '#!/usr/bin/env bash\nexit 1\n' >"$VERIFIER"
  check_rule "silent non-zero exit" unique-identity
) >/dev/null 2>&1; then
  bail "meta: a silent non-zero exit is rejected" "an exit status without a rule line counted as a detection"
else
  pass "meta: a silent non-zero exit is rejected"
fi

# Nor is the right rule name with the wrong label: the marker must name the rule
# the case is about.
if (
  VERIFIER="$SANDBOX/fake-other-rule.sh"
  printf '#!/usr/bin/env bash\necho "verify-backlog: heading-count: wrong rule"\nexit 1\n' >"$VERIFIER"
  check_rule "wrong rule label" unique-identity
) >/dev/null 2>&1; then
  bail "meta: another rule's name is not a detection" "a different rule label counted as a unique-identity bite"
else
  pass "meta: another rule's name is not a detection"
fi

# The meta cases must leave the suite's own verifier intact: a real case still bites.
fixture \
  '## Abiertos (2)' \
  '' \
  '| ID | Hallazgo | Dueño |' \
  '|---|---|---|' \
  '| dup | x | Segundo barrido post-F6 |' \
  '| dup | z | Segundo barrido post-F6 |'
check_rule "the real verifier still bites after the meta cases" unique-identity

printf '\n%d passed, %d failed\n' "$passes" "$fails"
[[ "$fails" -eq 0 ]]
