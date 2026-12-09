#!/usr/bin/env bash
# Advisory-backlog verifier (AGENTS.md rule 11: the ledger a candidate publishes
# must be true). It is a MANUAL tool: run it before committing any edit to the
# ledger. Nothing invokes it for you, so a green run is evidence only of the run.
#
# It exists because bookkeeping errors were only caught by a hand-run command: a
# section header kept a count its rows no longer matched, a row was written with
# an id that identifies nothing without its lineage, and an open row named a
# conditional owner ("the unit that touches X") that no unit is obliged to become.
#
# Usage: bash .github/scripts/verify-backlog.sh [path]
#        path defaults to odd/tasks/backlog.md
#
# Exit 0 and print NOTHING when the ledger is clean; exit 1 and print one line per
# violation, in the shape `verify-backlog: <rule>: <detail>`.
#
# The four rules (the rule name is what the line prints):
#   1. Heading counts (`heading-count`). Every `## Name (N)` / `### Name (N)`
#      declares a number, and a heading that declares none is itself a violation.
#      A `##` heading that owns `###` children must equal the SUM of its children
#      (`## Cerrados (205)` == `### Fixed (194)` + `### Obsolete (11)`); a heading
#      with no children must equal its own count of data rows.
#   2. Unique identity (`unique-identity`). No two rows share the same first cell.
#      The file's own convention is that an id alone identifies nothing — `id +
#      lineage` does — so the WHOLE first cell is the identity.
#   3. No orphan owner (`orphan-owner`). No row inside `## Abiertos` may match the
#      conditional-owner wording (`la unidad que`, `La unidad que`, `próxima
#      unidad`, `Unidad que`) unless the same row also names a phase, which today
#      means it contains `Segundo barrido post-F6`. An owner that does not exist is
#      a process defect (AGENTS.md rule 11), not a backlog item.
#   4. Well-formed rows (`row-shape`). Every data row must have exactly two or
#      three cells — the two shapes this ledger's tables are written with — no
#      empty cell, and a closing `|`. A row that lost or gained a column beyond
#      those shapes, dropped a cell's content, or lost its last edge is caught
#      instead of silently shifting the table. The shape is NOT taken from the
#      header row: the ledger's tables are not uniform (`### Fixed` holds 194
#      two-cell rows and 14 three-cell ones, `## Abiertos` mixes the same way),
#      so a per-header arity would reject the ledger's own convention. What this
#      rule cannot see is a three-column row that degrades to two cells: that is
#      indistinguishable from the ledger's legitimate two-cell rows. Inline code
#      spans are removed before counting — the ledger does contain a row whose
#      evidence quotes a SQL `||`, which is content, not a column edge.
#
# A DATA ROW is a line starting with `| ` whose first cell is neither empty, nor
# `ID`, nor a row of dashes. Header rows and separator rows are never counted and
# never judged: they are a table's shape, not its data.
#
# Contract pinned by .github/scripts/test-verify-backlog.sh, which the required `ci`
# job runs first: every fixture is generated at runtime in a throwaway sandbox, so
# no committed fixture can itself violate a rule and an edit here cannot silently
# lose a detection. English messages, like scan-forbidden-identifiers.sh.

set -euo pipefail

BACKLOG="${1:-odd/tasks/backlog.md}"

if [[ ! -r "$BACKLOG" ]]; then
  echo "verify-backlog: file: cannot read ${BACKLOG}"
  exit 1
fi

# One pass to load the ledger, then the judgements in END: the heading a row
# belongs to is only known after reading the whole hierarchy, and a table's
# declared shape may follow the rows it governs.
awk '
function trim(s) { sub(/^[[:space:]]+/, "", s); sub(/[[:space:]]+$/, "", s); return s }

# Split a pipe row into cells, honoring `…` code spans: a `|` inside one is
# content. Sets `ncell` and fills `cells[1..ncell]`; the text before the first
# pipe and after the last one is not a cell.
function split_cells(line, cells,   i, ch, cur, in_code, seg, nseg) {
  ncell = 0; cur = ""; in_code = 0; nseg = 0
  for (i = 1; i <= length(line); i++) {
    ch = substr(line, i, 1)
    if (ch == "`") { in_code = 1 - in_code; cur = cur ch; continue }
    if (ch == "|" && in_code == 0) { seg[++nseg] = cur; cur = ""; continue }
    cur = cur ch
  }
  seg[++nseg] = cur
  for (i = 2; i < nseg; i++) cells[++ncell] = trim(seg[i])
}

function violation(rule, detail) {
  printf "verify-backlog: %s: %s\n", rule, detail
  bad = 1
}

# `## Name (N)` / `### Name (N)` -> out["name"], out["count"]; returns 0 when the
# line is a heading that declares no count.
function parse_heading(line, out,   name, digits) {
  if (line !~ /^##+[ \t]/) return 0
  if (line !~ /\([0-9]+\)[ \t]*$/) return 0
  name = line
  sub(/^#+[ \t]+/, "", name)
  sub(/[ \t]*\([0-9]+\)[ \t]*$/, "", name)
  digits = line
  sub(/^.*\(/, "", digits)
  sub(/\).*$/, "", digits)
  out["name"] = trim(name)
  out["count"] = digits + 0
  return 1
}

{ L[NR] = $0 }

END {
  # ---- Pass 1: headings, their hierarchy, and the rows each one governs. ----
  for (i = 1; i <= NR; i++) {
    line = L[i]

    if (line ~ /^##+[ \t]/) {
      if (parse_heading(line, h)) {
        kind = (line ~ /^###/) ? "###" : "##"
        key = kind " " h["name"]
        if (!(key in declared)) { order[++norder] = key; declared[key] = h["count"] }
        if (kind == "###") {
          if (container != "") { parent[key] = container; haschild[container] = 1 }
        } else {
          container = key
          section = h["name"]
          parent[key] = ""
        }
        node_section[key] = section   # its `##` ancestor: the orphan-owner scope
        current = key
      } else {
        violation("heading-count", sprintf("heading declares no count: %s", line))
      }
      continue
    }

    if (line ~ /^\| /) {
      split_cells(line, cells)
      if (ncell < 1) continue
      first = cells[1]
      if (first == "ID") continue                    # header row: shape, not data
      if (first ~ /^:?-+:?$/) continue                # separator row: shape, not data
      if (current != "") rows[current]++
      key = ++nrow
      row_first[key] = first
      row_cells[key] = ncell
      row_line[key] = i
      row_head[key] = current
      row_text[key] = line
      for (j = 1; j <= ncell; j++) {
        if (cells[j] == "") row_empty[key] = 1
      }
      if (line !~ /\|[ \t]*$/) row_unclosed[key] = 1
      continue
    }
  }

  # ---- Pass 2: the row-level rules. ----
  for (k = 1; k <= nrow; k++) {
    first = row_first[k]

    if (first in seen_at) {
      violation("unique-identity", sprintf("duplicate first cell at line %d (first seen at line %d): %s", row_line[k], seen_at[first], first))
    } else {
      seen_at[first] = row_line[k]
    }

    if (row_head[k] != "" && (row_head[k] in node_section) && node_section[row_head[k]] == "Abiertos" \
        && index(row_text[k], "Segundo barrido post-F6") == 0 \
        && (row_text[k] ~ /[Uu]nidad que/ || row_text[k] ~ /[Pp]róxima unidad/)) {
      violation("orphan-owner", sprintf("row at line %d names a conditional owner without a named phase: %s", row_line[k], first))
    }

    if (row_cells[k] != 2 && row_cells[k] != 3) {
      violation("row-shape", sprintf("row at line %d has %d cells, and every row in this ledger has two or three: %s", row_line[k], row_cells[k], first))
    } else if (row_empty[k]) {
      violation("row-shape", sprintf("row at line %d has an empty cell: %s", row_line[k], first))
    } else if (row_unclosed[k]) {
      violation("row-shape", sprintf("row at line %d does not close with a trailing pipe: %s", row_line[k], first))
    }
  }

  # ---- Pass 3: the heading counts. ----
  for (i = 1; i <= norder; i++) {
    key = order[i]
    if (haschild[key]) {
      sum = 0
      for (j = 1; j <= norder; j++) {
        if (parent[order[j]] == key) sum += rows[order[j]] + 0
      }
      if (declared[key] != sum) {
        violation("heading-count", sprintf("%s declares %d but its children sum to %d", key, declared[key], sum))
      }
    } else if (declared[key] != rows[key] + 0) {
      violation("heading-count", sprintf("%s declares %d but its data rows count %d", key, declared[key], rows[key] + 0))
    }
  }

  exit bad
}
' "$BACKLOG"
