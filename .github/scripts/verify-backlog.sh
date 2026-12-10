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
#   3. An admitted owner (`stale-owner`, `owner-forms-undeclared`). The ledger must
#      declare, in its `> **Dueños admitidos en `## Abiertos`**: …` line, which owner
#      forms a row may name; a ledger that declares none is rejected before any row is
#      judged. Then every row inside `## Abiertos` must name at least one of them. A
#      task or slice id is not a form by itself: `T6` of a closed feature document, or
#      `L4` of the closed sweep, names a unit nobody is obliged to run, and a row
#      pointing at one is a process defect (AGENTS.md rule 11) instead of a backlog
#      item. The list lives in the ledger, not here, so opening or closing a phase is
#      an edit to the ledger and the guard cannot drift from it. Two blind spots: the
#      match is a whole word of the row, so an admitted phrase inside the finding's
#      prose still counts (this guard cannot replace the human read), and a row whose
#      shape already fails rule 4 is not judged for its owner — one defect per row is
#      enough.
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

# Whole-word search of `needle` (already lowercased) inside `hay` (already lowercased).
# A form must be a word, never a fragment: the two-character phase `F6` also occurs
# inside a lineage hash (`review-68f3ef68636ecdaa`), and a substring match let a row
# citing a closed unit pass because of the hash beside it.
function has_word(hay, needle,   pos, rest, before, after, off) {
  off = 0
  while ((pos = index(substr(hay, off + 1), needle)) > 0) {
    pos += off
    before = (pos == 1) ? " " : substr(hay, pos - 1, 1)
    after = substr(hay, pos + length(needle), 1)
    if (before !~ /[a-z0-9]/ && after !~ /[a-z0-9]/) return 1
    off = pos
  }
  return 0
}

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

    # The ledger declares which owner forms a row in `## Abiertos` may name. Read
    # from the ledger, never hardcoded here: opening or closing a phase is an edit to
    # that one line, so the guard cannot drift from the phase it enforces. Backticked
    # tokens are the forms; a code span that is a heading (`## Abiertos`) is not one.
    if (line ~ /^> \*\*Due/ && index(line, "admitidos en") > 0) {
      rest = line
      while (match(rest, /`[^`]+`/)) {
        tok = tolower(substr(rest, RSTART + 1, RLENGTH - 2))
        if (substr(tok, 1, 1) != "#") form[++nform] = tok
        rest = substr(rest, RSTART + RLENGTH)
      }
      continue
    }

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
  # A ledger that never declares its admitted owner forms cannot be judged row by
  # row: report that one defect and stop, instead of a violation per row.
  if (nform == 0) {
    violation("owner-forms-undeclared", "the ledger declares no admitted owner forms: no line names which owner a row in Abiertos may carry")
    exit bad
  }

  for (k = 1; k <= nrow; k++) {
    first = row_first[k]
    shaped = (row_cells[k] == 2 || row_cells[k] == 3) && !row_empty[k] && !row_unclosed[k]

    if (first in seen_at) {
      violation("unique-identity", sprintf("duplicate first cell at line %d (first seen at line %d): %s", row_line[k], seen_at[first], first))
    } else {
      seen_at[first] = row_line[k]
    }

    if (shaped && row_head[k] != "" && (row_head[k] in node_section) && node_section[row_head[k]] == "Abiertos") {
      low = tolower(row_text[k])
      owned = 0
      for (j = 1; j <= nform; j++) { if (has_word(low, form[j])) { owned = 1; break } }
      if (!owned) {
        violation("stale-owner", sprintf("row at line %d names no admitted owner form, so it points at a closed unit or at nobody: %s", row_line[k], first))
      }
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
