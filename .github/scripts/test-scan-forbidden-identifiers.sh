#!/usr/bin/env bash
# Self-test for scan-forbidden-identifiers.sh — feature doc
# odd/tasks/ci-guard-hardening.md (issue #82).
#
# Why a harness exists at all: the guard is a security control inside the required
# `ci` check and had no test, so any edit to its regexes was unpinned (the approved
# review of the guard left three advisories that this suite now pins: S1 the
# full-line-comment gap, S2 the placeholder/trailing-comment forms, S3 the BotFather
# normalization invariant, plus S4 the spaced-assignment hole in the feeder).
#
# How it stays literal-free: this harness never contains a forbidden value, and it
# never contains a credential-shaped assignment either — every fixture line is
# assembled at runtime by a helper, and the sandbox blocklist is written with sha256
# hashes computed here. The same rule the real guard enforces applies to this file:
# only hashes and placeholders are committed.
#
# Each case resets the sandbox, writes a fixture plus (when it applies) a hash, runs
# the REAL script, and asserts its exit status. Exit 0 = every case matched.

# shellcheck disable=SC2016  # the fixtures must carry LITERAL placeholders
# ("${VAR}" as text, not as an expansion) — that is the whole point of S2.
set -uo pipefail

# One derivation, two names (S14): the harness lives next to the guard it drives.
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
HARNESS="$SCRIPT_DIR/$(basename "${BASH_SOURCE[0]}")"
GUARD="$SCRIPT_DIR/scan-forbidden-identifiers.sh"
SANDBOX="$(mktemp -d)"
REPO="$SANDBOX/repo"
OUT="$SANDBOX/out"
fails=0
passes=0

cleanup() { rm -rf "$SANDBOX"; }
trap cleanup EXIT

# A literal that looks real but matches NO shape-specific section (not a
# id:AA-token shape, not a phone, not an e-mail, no trailing "bot"): only the
# structural ban can catch it. Exactly what S1 and S4 need.
LOCAL_LITERAL='s3cr3tValue123'

hash_line() { printf '%s' "$1" | sha256sum | cut -d' ' -f1 >> "$REPO/.github/forbidden-hashes.txt"; }

# Fixture builders: the assignment forms live here, as code, never as a literal
# line of this file.
assign() { printf '%s=%s\n' "$1" "$2"; }              # KEY=value
spaced() { printf '%s = %s\n' "$1" "$2"; }            # KEY = value
indented() { printf '  %s\n' "$(assign "$1" "$2")"; } # "  KEY=value"
commented() { printf '# %s\n' "$1"; }                 # "# KEY=value"
squoted() { printf "%s='%s'\n" "$1" "$2"; }            # KEY='value' (no expansion)

# Case entry point: every case calls this first. It truncates the capture file and
# rebuilds $REPO from nothing (guard + harness copied in, fresh git repo, empty
# blocklist and docs.md), so no case inherits the previous one's fixture.
# It CONSUMES the suite-level $REPO/$OUT globals and never reassigns them; only
# meta_begin() moves them, to $SANDBOX/meta and $SANDBOX/meta-out. Nothing restores
# them, which is why the S9 meta-case calls meta_begin() inside a subshell: that
# reassignment dies with the subshell and the suite's own sandbox survives.
begin() {
  # run_guard()'s capture file: created explicitly (reviewer finding R3-001).
  : > "$OUT"
  rm -rf "$REPO"
  mkdir -p "$REPO/.github/scripts"
  cp "$GUARD" "$REPO/.github/scripts/"
  cp "$HARNESS" "$REPO/.github/scripts/"   # S8: the guard scans the harness too
  git -C "$REPO" init -q
  : > "$REPO/.github/forbidden-hashes.txt"
  : > "$REPO/docs.md"
}

fixture() { printf '%s\n' "$@" > "$REPO/docs.md"; }

run_guard() {
  ( cd "$REPO" && git add -A >/dev/null 2>&1 \
      && bash .github/scripts/scan-forbidden-identifiers.sh ) >"$OUT" 2>&1
}

pass() { passes=$((passes + 1)); printf 'ok   %s\n' "$1"; }
bail() { fails=$((fails + 1)); printf 'FAIL %s\n     %s\n' "$1" "$2"; }

# check <fail|pass> <case name>; returns 0 when the expectation held, 1 otherwise
# (the return value lets the meta-case below prove the adjudication itself).
check() {
  local expect="$1" name="$2" rc=0 hit
  run_guard
  rc=$?
  hit="$(grep -m1 '::error::' "$OUT" || true)"
  if [[ "$expect" == fail ]]; then
    # S9: a non-zero exit alone is NOT a detection — an environmental failure in
    # the sandbox exits non-zero with nothing scanned. Demand the marker too.
    if [[ "$rc" -ne 0 && -n "$hit" ]]; then pass "$name"; return 0; fi
    bail "$name" "expected FAIL with an ::error:: marker; got rc=$rc marker='${hit}'"
    return 1
  fi
  if [[ "$rc" -eq 0 ]]; then pass "$name"; return 0; fi
  bail "$name" "expected PASS, the guard exited $rc: ${hit}"
  return 1
}

echo "== baseline contract: placeholders, comments and the documented fakes pass =="

begin
fixture \
  "$(assign TELEGRAM_BOT_TOKEN '${BOT_TOKEN}')" \
  "$(assign TELEGRAM_ALLOWED_USERS '${OWNER_TG_ID}')" \
  "$(spaced TELEGRAM_HOME_CHANNEL '<chat id>')" \
  "$(spaced TELEGRAM_BOT_TOKEN '')" \
  '# see the pairing recipe; the token lives in the service environment' \
  'The demo owner phone is +5491100000000 and the seed mail is dueno@example.com.' \
  'BotFather is the account that mints the token.'
check pass "baseline: placeholders, empty values, comments and demo fakes"

echo "== S1: a real literal inside a full-line comment must be detected =="

begin
fixture "$(commented "$(assign TELEGRAM_BOT_TOKEN "$LOCAL_LITERAL")")"
check fail "S1 comment: unlisted literal in a full-line comment"

echo "== S4: a spaced assignment must reach the structural ban =="

begin
fixture "$(spaced TELEGRAM_BOT_TOKEN "$LOCAL_LITERAL")"
check fail "S4 feeder: KEY = literal (spaces around the =)"

echo "== S2: the forms a real env file uses must not trip the ban =="

begin
fixture "$(spaced TELEGRAM_BOT_TOKEN '${BOT_TOKEN}')" "$(indented TELEGRAM_ALLOWED_USERS '${OWNER_TG_ID}')"
check pass "S2a: indented placeholder behind a spaced assignment"

begin
fixture "$(assign TELEGRAM_BOT_TOKEN '${BOT_TOKEN}')  # rotated monthly" \
        "$(spaced TELEGRAM_ALLOWED_USERS '<owner id>')   # pairing doc"
check pass "S2b: placeholder followed by an inline comment"

echo "== S5: a quoted value keeps its content; placeholders are whole-value =="

begin
fixture "$(assign TELEGRAM_BOT_TOKEN "\"<x> # note\"")"
check fail "S5a: quoted value with an inner ' #' stays a literal"

begin
fixture "$(squoted TELEGRAM_BOT_TOKEN '${VAR} # note')"
check fail "S5b: single-quoted value with an inner ' #' stays a literal"

begin
fixture "$(assign TELEGRAM_BOT_TOKEN '${VAR}abc')"
check fail "S5c: a placeholder followed by junk is a literal"

begin
fixture "$(assign TELEGRAM_BOT_TOKEN '${VAR}')  # note outside the quotes" \
        "$(assign TELEGRAM_ALLOWED_USERS '<owner id>')   # outside too"
check pass "S5d: a trailing comment outside the value still passes"

echo "== S2c: a value that is only a comment is EMPTY, not a literal =="

begin
fixture "$(assign TELEGRAM_BOT_TOKEN '    # rotated by hand')" \
        "$(spaced TELEGRAM_ALLOWED_USERS '  # see the pairing recipe')"
check pass "S2c: empty value documented by an inline comment"

echo "== S5e-h: the placeholder forms are exactly braced, bare and angle =="

begin
fixture "$(assign TELEGRAM_BOT_TOKEN '${BOT')"
check fail "S5e: unterminated brace is not a placeholder"

begin
fixture "$(assign TELEGRAM_BOT_TOKEN '$BOT}')"
check fail "S5f: stray closing brace is not a placeholder"

begin
fixture "$(assign TELEGRAM_BOT_TOKEN '${BOT_2}')"
check pass "S5g: braced placeholder with digits passes"

begin
fixture "$(assign TELEGRAM_BOT_TOKEN '${BOT#a}')"
check fail "S5h: shell parameter expansion is not a placeholder"

echo "== S10: a benign comment assignment with a placeholder passes =="

begin
fixture "$(commented "$(assign TELEGRAM_ALLOWED_USERS '${OWNER_TG_ID}')")" \
        "$(commented "$(spaced TELEGRAM_BOT_TOKEN '${BOT_TOKEN}')")"
check pass "S10: comment-shaped assignments with placeholders"

echo "== structural ban still fails closed on real values =="

begin
fixture "$(assign TELEGRAM_BOT_TOKEN "$LOCAL_LITERAL")"
check fail "ban: plain literal"

begin
fixture "$(assign TELEGRAM_BOT_TOKEN "\"$LOCAL_LITERAL\"")"
check fail "ban: quoted literal"

begin
fixture "$(assign TELEGRAM_BOT_TOKEN "\"'$LOCAL_LITERAL'\"")"
check fail "ban: nested quotes literal"

begin
fixture "$(assign X_ACCESS_TOKEN "$LOCAL_LITERAL")"
check fail "ban: suffix token key (non-Telegram)"

echo "== hash detection still works for every candidate class =="

begin
hash_line '+5491100000999'
fixture 'Contact: +5491100000999 (fake, sandbox only).'
check fail "hash: phone"

begin
hash_line 'owner.fake@example.org'
fixture 'Mail: Owner.Fake@Example.org — the candidate is case-folded.'
check fail "hash: e-mail (lowercased)"

begin
hash_line 'mcp_demo_bot'
fixture 'The bot answers as @MCP_Demo_Bot in the group.'
check fail "S3: bot username hash survives a case variant"

begin
hash_line '123456789'
fixture "$(assign telegram_allowed_users 123456789)"
check fail "hash: telegram uid in a channel config"

begin
# The token shape is assembled at runtime: 8-10 digits, ':', 'AA', 30+ chars.
fake_shape="$(printf '%s%s:%s' 1234 56789 'AAHfakeTokenShapeNotReal0123456789ab')"
fixture "chat token: $fake_shape"
check fail "shape: telegram token"

begin
fixture '@BotFather mints the token; a bot named demo_assistant_bot is a placeholder.'
check pass "S3: BotFather stays skipped"

# S11/S13 banner: four quote edges pinned (S11a, S11b, S11c, S13). The count is
# spelled out because this suite once miscounted these edges (three vs four).
echo "== S11/S13: four quote edges pinned (S11a, S11b, S11c, S13) =="

begin
fixture "$(assign TELEGRAM_BOT_TOKEN '"a # b')"
check fail "S11a: an opening quote that never closes stays a literal"

begin
fixture "$(assign TELEGRAM_BOT_TOKEN '"a # b"')"
check fail "S11b: a closed quoted literal with an inner ' #'"

begin
fixture "$(squoted TELEGRAM_BOT_TOKEN 'a # b')"
check fail "S11c: a single-quoted value that never closes stays a literal"

begin
fixture "$(spaced TELEGRAM_BOT_TOKEN '" # x')"
check fail "S13: a quoted fragment whose '#' looked like a comment"

echo "== S8: the harness itself carries no credential shape =="

begin
fixture 'nothing credential-shaped lives in the harness fixtures.'
check pass "S8: guard run over the harness file reports zero detections"

echo "== S9 meta: a silent non-zero exit is not a detection =="

# Adjudication proof: a guard that exits 1 without printing a marker must make
# `check fail` report a MISS. The meta-case gets its OWN sandbox (S12), so the
# suite's `$REPO` is never touched and the order of this case stops mattering;
# the subshell keeps its counters out of the suite totals.
meta_begin() {
  REPO="$SANDBOX/meta"
  OUT="$SANDBOX/meta-out"
  rm -rf "$REPO"
  mkdir -p "$REPO/.github/scripts"
  printf '#!/usr/bin/env bash\nexit 1\n' > "$REPO/.github/scripts/scan-forbidden-identifiers.sh"
  git -C "$REPO" init -q
  : > "$REPO/.github/forbidden-hashes.txt"
  : > "$REPO/docs.md"
}

if ( meta_begin; check fail "silent non-zero exit" ) >/dev/null 2>&1; then
  bail "S9: silent non-zero exit is rejected" "a non-zero exit without a marker counted as a detection"
else
  pass "S9: silent non-zero exit is rejected"
fi

# S12: the meta-case above must leave the suite's own sandbox intact, so a real
# detection still works afterwards — no dependence on "S9 is the last case".
begin
fixture "$(assign TELEGRAM_BOT_TOKEN "$LOCAL_LITERAL")"
check fail "S12: the suite sandbox still holds the real guard after the meta-case"

printf '\n%d passed, %d failed\n' "$passes" "$fails"
[[ "$fails" -eq 0 ]]
