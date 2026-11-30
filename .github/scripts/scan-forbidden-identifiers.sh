#!/usr/bin/env bash
# Forbidden-identifier scan (issue #80's guard): the owner's real test
# identities (phone, email, Telegram user id, internal bot username, and any
# channel credential) must never be committed. This script runs as a CI step
# inside the required `ci` check, so a detection blocks every merge to main.
#
# How it detects without ever containing the values:
#   1. Generic extraction: every E.164 phone, every email, every Telegram bot
#      username, every token/allowlist-shaped assignment, and every
#      Telegram-token-shaped string found in tracked files becomes a candidate.
#   2. Hash comparison: candidate phones/emails/ids/usernames are sha256'd
#      and matched against .github/forbidden-hashes.txt (hashes only).
#   3. Structural bans: any TELEGRAM_*_TOKEN / ALLOWED_USERS / HOME_CHANNEL /
#      ALLOWED_CHAT_ID assignment whose value is a real literal (not a
#      ${VAR} placeholder and not empty) fails, regardless of hashes —
#      channel credentials never belong in a repo.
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

is_forbidden() {
  local value="$1" h
  h="$(hash_of "$value")"
  grep -q "^${h}" "$HASHES_FILE"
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

  # --- 3. Telegram bot usernames (candidates for hash comparison) ---
  while IFS= read -r bot; do
    [[ "$bot" == "BotFather" ]] && continue
    if is_forbidden "$bot"; then
      note_failure "Forbidden bot username (hash match) in ${f}"
    fi
  done < <(grep -hoE '@?[a-zA-Z0-9_]{5,}bot\b' "$f" 2>/dev/null | sed 's/^@//' | sort -u || true)

  # --- 4. Telegram user ids inside channel-config contexts ---
  while IFS= read -r uid; do
    if is_forbidden "$uid"; then
      note_failure "Forbidden telegram user id (hash match) in ${f}"
    fi
  done < <(grep -hoiE '(allowed_users|home_channel|chat_id|caller)[^0-9]{0,4}[0-9]{8,12}' "$f" 2>/dev/null \
    | grep -oE '[0-9]{8,12}$' | sort -u || true)

  # --- 5. Structural ban: real channel credentials / channel config values ---
  while IFS= read -r line; do
    # Allow placeholders (${VAR}, <...>), empty values and documented comments.
    if grep -qE '(TELEGRAM_[A-Z_]*TOKEN|TELEGRAM_ALLOWED_USERS|TELEGRAM_HOME_CHANNEL|TELEGRAM_ALLOWED_CHAT_ID)[[:space:]]*=[[:space:]]*($|\$|<)' <<<"$line"; then
      continue
    fi
    if grep -qE '(TELEGRAM_[A-Z_]*TOKEN|TELEGRAM_ALLOWED_USERS|TELEGRAM_HOME_CHANNEL|TELEGRAM_ALLOWED_CHAT_ID)[[:space:]]*=[[:space:]]*[A-Za-z0-9]' <<<"$line"; then
      note_failure "Real channel credential/config assignment in ${f}: keys must reference \${VAR} placeholders, never literal values"
    fi
  done < <(grep -hE '(TELEGRAM_[A-Z_]*TOKEN|TELEGRAM_ALLOWED_USERS|TELEGRAM_HOME_CHANNEL|TELEGRAM_ALLOWED_CHAT_ID)[[:space:]]*=' "$f" 2>/dev/null || true)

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
