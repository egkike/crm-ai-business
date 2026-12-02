#!/usr/bin/env bash
# Forbidden-identifier scan (issue #80's guard): the owner's real test
# identities (phone, email, Telegram user id, internal bot username, and any
# channel credential) must never be committed. This script runs as a CI step
# inside the required `ci` check, so a detection blocks every merge to main.
#
# How it detects without ever containing the values:
#   1. Generic extraction: every E.164 phone, every email, every Telegram bot
#      username (case-insensitive), every channel-config uid, every
#      credential/allowlist-shaped assignment, and every Telegram-token-shaped
#      string found in tracked files becomes a candidate.
#   2. Hash comparison: candidates are sha256'd and matched against
#      .github/forbidden-hashes.txt (hashes only — the literals never live
#      here). Hash matches are full-token (the 64 hex chars plus
#      whitespace/EOL), not prefix matches.
#   3. Structural ban: any credential/allowlist-shaped assignment (with or
#      without the TELEGRAM_ prefix, case-insensitive) whose value is a real
#      literal — bare OR QUOTED — fails. Only empty values, ${VAR} and <...>
#      placeholders are allowed. Channel credentials never belong in a repo.
#
# Every accepted assignment form is classified: `KEY=value`, `KEY = value` and
# `KEY="value"` all reach the ban (a spaced assignment is the most common
# env-file shape), placeholders stay valid behind indentation and inline
# comments, and full-line comments are scanned too — a real literal hidden in a
# comment is still a commit (review advisories R1-comment-skip-gap, R3-001,
# R3-002 of review-fdd47ebfb2131f6d-v12-fix; feature doc
# odd/tasks/ci-guard-hardening.md, specs S1-S4).
#
# Contract pinned by .github/scripts/test-scan-forbidden-identifiers.sh: the
# required `ci` job runs that self-test before this scan, so a regex edit here
# cannot silently lose a detection or invent a false positive.
#
# The repo's fake demo identities (e.g. the masked +54…2740 form, demo
# numbers, dueno@example.com) are not in the hash blocklist and pass.

set -euo pipefail

HASHES_FILE=".github/forbidden-hashes.txt"
# Allowlist of literal examples the docs may legitimately use.
ALLOW_LITERALS=(
  "+5491100000000"      # F1 demo owner phone (fake, zero-padded)
  "+5491155500001"      # demo client Ana (fake)
  "+5491155500002"      # demo staff Santi (fake)
  "dueno@example.com"   # generic seed example
  "+54…2740"            # masked form (PII convention)
)

fail=0

hash_of() { printf '%s' "$1" | sha256sum | cut -d' ' -f1; }

# Strip surrounding whitespace from a value (S2: `KEY = ${VAR}` and indented
# placeholders are valid env-file forms, not literals).
trim() {
  local s="$1"
  s="${s#"${s%%[![:space:]]*}"}"
  s="${s%"${s##*[![:space:]]}"}"
  printf '%s' "$s"
}

is_forbidden() {
  local value="$1" h
  h="$(hash_of "$value")"
  # Full-token match: hash + whitespace/EOL — a line merely starting with the
  # same 64 hex chars cannot match (review finding R1-hash-grep-anchoring).
  grep -qE "^${h}([[:space:]]|$)" "$HASHES_FILE"
}

note_failure() {
  echo "::error::${1}"
  fail=1
}

# Tracked text files only (skip this script itself and the hashes file).
mapfile -t files < <(git ls-files | grep -vE '\.(png|jpg|jpeg|gif|webp|ico|woff2?|ttf|pdf|zip|gz|db)$' \
  | grep -v '^\.github/scripts/scan-forbidden-identifiers\.sh$' \
  | grep -v '^\.github/forbidden-hashes\.txt$')

for f in "${files[@]}"; do
  # --- 1. E.164 phones (candidates for hash comparison) ---
  while IFS= read -r phone; do
    for allowed in "${ALLOW_LITERALS[@]}"; do
      [[ "$phone" == "$allowed" ]] && continue 2
    done
    if is_forbidden "$phone"; then
      note_failure "Forbidden phone (hash match) in ${f}"
    fi
  done < <(grep -hoE '\+[0-9]{8,15}' "$f" 2>/dev/null | sort -u || true)

  # --- 2. Emails (lowercased candidates for hash comparison) ---
  while IFS= read -r email; do
    [[ "$email" == "dueno@example.com" ]] && continue
    if is_forbidden "$email"; then
      note_failure "Forbidden email (hash match) in ${f}"
    fi
  done < <(grep -hoE '[a-zA-Z0-9._%+-]+@[a-zA-Z0-9.-]+\.[a-zA-Z]{2,}' "$f" 2>/dev/null \
    | tr '[:upper:]' '[:lower:]' | sort -u || true)

  # --- 3. Telegram bot usernames (case-insensitive) ---
  while IFS= read -r bot; do
    # Normalize locally: the skip must not depend on the order of the upstream
    # pipe (review R3-002 / spec S3).
    bot_lc="$(tr '[:upper:]' '[:lower:]' <<<"${bot#@}")"
    [[ "$bot_lc" == "botfather" ]] && continue
    if is_forbidden "$bot_lc"; then
      note_failure "Forbidden bot username (hash match) in ${f}"
    fi
  done < <(grep -hoiE '@?[a-zA-Z0-9_]{5,}bot\b' "$f" 2>/dev/null | sed 's/^@//' \
    | tr '[:upper:]' '[:lower:]' | sort -u || true)

  # --- 4. Telegram user ids inside channel-config contexts (keys with or
  #      without the TELEGRAM_ prefix, case-insensitive — review R3-003/007) ---
  while IFS= read -r uid; do
    if is_forbidden "$uid"; then
      note_failure "Forbidden telegram user id (hash match) in ${f}"
    fi
  done < <(grep -hoiE '(telegram_)?(allowed_users|home_channel|allowed_chat_id|chat_id|caller)[^0-9]{0,4}[0-9]{8,12}' "$f" 2>/dev/null \
    | grep -oE '[0-9]{8,12}$' | sort -u || true)

  # --- 5. Structural ban: real channel credentials / channel config values.
  #      Contract: an assignment whose key ends in a credential-ish segment
  #      (_token/token, allowed_users, home_channel, allowed_chat_id) passes ONLY
  #      when its value is EMPTY or the WHOLE value is a ${VAR}/$VAR/<...>
  #      placeholder. Quoted literals fail, comments are scanned like any other
  #      line, and a '#' inside a quoted value is content, not a comment.
  #      Behavior and cases: .github/scripts/test-scan-forbidden-identifiers.sh;
  #      rationale and spec ids: odd/tasks/ci-guard-hardening.md. ---
  while IFS= read -r line; do
    key="$(tr '[:upper:]' '[:lower:]' <<<"${line%%=*}" | tr -d '[:space:]')"
    if [[ ! "$key" =~ (^|_)token$ && ! "$key" =~ (^|_)(allowed_users|home_channel|allowed_chat_id)$ ]]; then
      continue
    fi
    raw="${line#*=}"
    # A value that is only documentation (`KEY=   # reason`) is EMPTY, not a
    # literal (spec S2): everything before the first '#' is blank, so there is no
    # value at all. Trimmed first would erase the whitespace this test needs.
    if [[ "$raw" == *'#'* && -z "$(trim "${raw%%#*}")" ]]; then
      continue
    fi
    value="$(trim "$raw")"
    # Quote-aware extraction (spec S5): a value that opens with a quote runs to
    # its closing quote — what follows is a trailing comment. Unquoted values
    # drop a comment that starts after whitespace, so a literal containing '#'
    # keeps its tail.
    if [[ "$value" == \"* || "$value" == \'* ]]; then
      quote="${value:0:1}"
      rest="${value:1}"
      if [[ "$rest" == *"$quote"* ]]; then value="${rest%%"$quote"*}"; else value="$rest"; fi
    else
      value="${value%%[[:space:]]#*}"
    fi
    value="$(trim "$value")"
    # Nested quotes at the ends are still quotes (first review, R3-002).
    while [[ "$value" == \"* || "$value" == \'* ]]; do value="${value:1}"; done
    while [[ "$value" == *\" || "$value" == *\' ]]; do value="${value%?}"; done
    value="$(trim "$value")"
    [[ -z "$value" ]] && continue
    # Whole-value placeholder (spec S5): `${VAR}`, `$VAR` or `<...>` and nothing
    # else — the braces must balance, so `${BOT`, `$BOT}` and a shell parameter
    # expansion like `${BOT#a}` are literals, not placeholders.
    [[ "$value" =~ ^\$\{[A-Za-z_][A-Za-z0-9_]*\}$ ]] && continue
    [[ "$value" =~ ^\$[A-Za-z_][A-Za-z0-9_]*$ ]] && continue
    [[ "$value" =~ ^\<[^\>]*\>$ ]] && continue
    note_failure "Real channel credential/config assignment in ${f}: keys must reference \${VAR} placeholders, never literal values"
  done < <(grep -hiE '(telegram_)?[A-Za-z0-9_]*(token|allowed_users|home_channel|allowed_chat_id)[[:space:]]*=[[:space:]]*' "$f" 2>/dev/null || true)

  # --- 6. Telegram token shape (id:AA...) anywhere ---
  if grep -qE '[0-9]{8,10}:AA[A-Za-z0-9_-]{30,}' "$f" 2>/dev/null; then
    note_failure "Telegram token-shaped string in ${f}"
  fi
done

if [[ "$fail" -ne 0 ]]; then
  echo "::error::Forbidden-identifier scan FAILED — the owner's test identities or channel credentials must never be committed."
  exit 1
fi
echo "Forbidden-identifier scan: clean (no owner identities, no channel credentials)."
