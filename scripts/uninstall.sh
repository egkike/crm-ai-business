#!/usr/bin/env bash
#
# crm-ai-business uninstaller (F6-T6).
#
# Contract (S3/RF21 in docs/PRD.md:640-644 and the owner's S13 decision in
# odd/tasks/install-release.md):
#   - With no flags it removes ONLY the program footprint — the installed binary
#     and the user-level unit (systemd) or agent (launchd) — and then reports what
#     it left, with exact paths.
#   - Data survives by default. `--purge-data` deletes the database, its WAL
#     sidecars, the backups that live under the product data directory and the
#     environment file, behind a DOUBLE gate: the run is a dry run until `--yes`
#     is given, and then the confirmation is read from /dev/tty, which a pipe
#     cannot satisfy.
#   - The Hermes skill is NOT part of `--purge-data`: it has its own
#     `--purge-skill` with its own /dev/tty gate.
#   - A refused gate or a data path this script cannot identify cancels the WHOLE
#     run: nothing is removed, so a half-uninstalled host is not a state this
#     script can leave behind.
#
# Policy inherited from the installer: the binary is the contract, the service is
# best-effort. A missing or failing systemctl/launchctl is one warning that names
# the reason; the unit or agent file is removed anyway, the binary is removed and
# the run exits 0. There is no sudo path and no root path: every path is derived
# from $HOME and the XDG bases, exactly where the installer wrote it.
#
# What this script deliberately does NOT do:
#   - It does not disable user linger. `loginctl enable-linger` is host-wide and
#     other user services may rely on it, so the run reports it as left, with the
#     command to undo it, instead of guessing.
#   - It does not hunt for backups outside the product data directory. A copy the
#     operator saved somewhere else is reported as left, never deleted.
#
# Every refusal is an English, parseable line on stderr: exit 1 for a runtime
# refusal, 2 for a usage error.
#
# Usage: see `--help`.

set -euo pipefail

readonly PROG_NAME="crm-ai-business"
readonly UNIT_NAME="${PROG_NAME}.service"
readonly LAUNCHD_LABEL="com.${PROG_NAME}.server"
readonly PLIST_NAME="${LAUNCHD_LABEL}.plist"
readonly SKILL_NAME="recepcionista-negocio"

# Flags.
YES=0
PURGE_DATA=0
PURGE_SKILL=0
INSTALL_DIR=""
HELP=0

# Resolved state.
PLATFORM_OS=""
TARGET=""
UNIT_PATH=""
PLIST_PATH=""
LOG_DIR=""
ENV_PATH=""
ENV_DIR=""
DATA_DIR=""
BACKUPS_DIR=""
DB_PATH=""
DB_PROBLEM=""

usage() {
	cat <<EOF
${PROG_NAME} uninstaller

Removes the ${PROG_NAME} program footprint: the installed binary and the
user-level service (the systemd unit on Linux, the launch agent on macOS). It
never uses sudo, never guesses a path and never deletes data unless you ask for
it by name.

Usage: bash uninstall.sh [options]

Options:
  --yes               perform the uninstall. WITHOUT this flag the script is a
                      dry run: it prints every action and its destination, and
                      removes nothing.
  --dry-run           same as the default; kept for symmetry with install.sh
  --purge-data        ALSO delete the database, its WAL sidecars, the backups
                      stored under the product data directory and the environment
                      file. Requires --yes AND an interactive confirmation read
                      from /dev/tty, typed exactly as "yes": a piped stdin can
                      never satisfy it. What it deletes is printed, path by path,
                      before anything is touched.
  --purge-skill       ALSO delete the Hermes skill installed under
                      \$HOME/.hermes/skills/${SKILL_NAME}. It is separate from
                      --purge-data on purpose and has its own --yes + /dev/tty
                      confirmation.
  --install-dir <dir> where the binary was installed (default: \$HOME/.local/bin)
  --help, -h          show this help and exit 0

A refused confirmation (no /dev/tty, no answer, or an answer other than "yes")
cancels the whole run: nothing is removed. The same happens when --purge-data is
asked for and MCP_DB_PATH in the environment file is not a path the product
itself accepts. Exactly four shapes are refused, because the product refuses them
(internal/db/open.go) and this script will not guess which file was meant:
  - a RELATIVE path (it does not start with /);
  - a path ending in a SLASH (it names a directory, not a database file);
  - a path carrying '?' or '#' (the product reads those as query syntax);
  - '/', the filesystem root.
Without --purge-data nothing is deleted, so such a value only degrades to a
warning and the report falls back to the default path.

Left on purpose and reported, never deleted silently: the database and
environment file without --purge-data, the skill without --purge-skill, backups
saved outside the product data directory, and user linger (host-wide, shared with
other user services).

Service teardown is best effort: a missing or failing systemctl/launchctl prints
one warning that names the reason, the unit or agent file is removed anyway, and
the run exits 0.
EOF
}

# die is a runtime refusal: it names what failed and exits 1.
die() {
	printf 'uninstall: error: %s\n' "$*" >&2
	exit 1
}

# usage_error is the flag-parsing refusal: an unknown option is never ignored.
usage_error() {
	printf 'uninstall: error: %s\n' "$*" >&2
	printf "uninstall: run 'bash uninstall.sh --help' for usage\n" >&2
	exit 2
}

info() {
	printf 'uninstall: %s\n' "$*"
}

warn() {
	printf 'uninstall: warning: %s\n' "$*" >&2
}

# normalise_dir strips trailing slashes so a path printed in the plan and the path
# handed to rm can never disagree. It keeps a bare "/" intact.
normalise_dir() {
	local dir="$1"
	while [ "${#dir}" -gt 1 ] && [ "${dir%/}" != "${dir}" ]; do
		dir="${dir%/}"
	done
	printf '%s\n' "$dir"
}

config_home() {
	local base="${XDG_CONFIG_HOME:-}"
	if [ -z "$base" ]; then
		base="${HOME}/.config"
	fi
	normalise_dir "$base"
}

data_home() {
	local base="${XDG_DATA_HOME:-}"
	if [ -z "$base" ]; then
		base="${HOME}/.local/share"
	fi
	normalise_dir "$base"
}

parse_args() {
	while [ "$#" -gt 0 ]; do
		case "$1" in
		--yes) YES=1 ;;
		--dry-run) YES=0 ;;
		--purge-data) PURGE_DATA=1 ;;
		--purge-skill) PURGE_SKILL=1 ;;
		--install-dir)
			[ "$#" -ge 2 ] || usage_error "--install-dir needs a directory"
			[ -n "$2" ] || usage_error "--install-dir needs a non-empty directory (an empty value would silently mean the default)"
			INSTALL_DIR="$2"
			shift
			;;
		--install-dir=*)
			INSTALL_DIR="${1#*=}"
			[ -n "$INSTALL_DIR" ] || usage_error "--install-dir needs a non-empty directory (an empty value would silently mean the default)"
			;;
		--help | -h) HELP=1 ;;
		*) usage_error "unknown option $1" ;;
		esac
		shift
	done
}

detect_platform() {
	local system=""
	system="$(uname -s 2>/dev/null || printf 'unknown')"
	case "$system" in
	Linux) PLATFORM_OS="linux" ;;
	Darwin) PLATFORM_OS="darwin" ;;
	*) die "unsupported platform '${system}': this uninstaller knows linux and darwin only" ;;
	esac
}

resolve_paths() {
	if [ -z "${HOME:-}" ]; then
		die "HOME is not set: every path this uninstaller touches derives from it"
	fi
	if [ -n "$INSTALL_DIR" ]; then
		INSTALL_DIR="$(normalise_dir "$INSTALL_DIR")"
	else
		INSTALL_DIR="$(normalise_dir "${HOME}/.local/bin")"
	fi
	TARGET="${INSTALL_DIR}/${PROG_NAME}"

	ENV_DIR="$(config_home)/${PROG_NAME}"
	ENV_PATH="${ENV_DIR}/env"
	DATA_DIR="$(data_home)/${PROG_NAME}"
	BACKUPS_DIR="${DATA_DIR}/backups"

	case "$PLATFORM_OS" in
	linux)
		UNIT_PATH="$(config_home)/systemd/user/${UNIT_NAME}"
		;;
	darwin)
		PLIST_PATH="${HOME}/Library/LaunchAgents/${PLIST_NAME}"
		LOG_DIR="${HOME}/Library/Logs/${PROG_NAME}"
		;;
	esac
}

# env_assignment prints the last live value of $1 in the environment file, or
# nothing. Commented lines are ignored, the value is stripped of one layer of
# matching quotes, and the last assignment wins — the same way the service manager
# would read the file. An unreadable file reads as empty, never as an error: the
# product falls back to its own default.
env_assignment() {
	local key="$1" file="$2"
	[ -r "$file" ] || return 0
	sed -n "s/^[[:space:]]*${key}[[:space:]]*=[[:space:]]*//p" "$file" 2>/dev/null |
		tail -1 |
		sed -e 's/[[:space:]]*$//' -e 's/^"\(.*\)"$/\1/' -e "s/^'\(.*\)'\$/\1/"
}

# resolve_db_path follows the product's own resolution (internal/db/open.go):
# MCP_DB_PATH when set, otherwise $XDG_DATA_HOME/crm-ai-business/crm.db. The
# product refuses a relative, empty or query-bearing path, so this script refuses
# too instead of guessing which file the operator meant.
resolve_db_path() {
	local configured=""
	configured="$(env_assignment "MCP_DB_PATH" "$ENV_PATH")"
	if [ -n "$configured" ]; then
		DB_PATH="$configured"
	else
		DB_PATH="${DATA_DIR}/crm.db"
	fi

	# The refusals are RETURNED, not raised: only the caller knows whether this run
	# would delete anything. With --purge-data an unresolvable path aborts the whole
	# run; without it nothing is touched and the report degrades to a warning.
	DB_PROBLEM=""
	# Most specific refusal first: "/" is also "a path ending in a slash", and the
	# root message is the one that explains why the shell is not the target.
	case "$DB_PATH" in
	/) DB_PROBLEM="MCP_DB_PATH resolves to /: refusing to purge the filesystem root." ;;
	/*) : ;;
	*) DB_PROBLEM="MCP_DB_PATH in ${ENV_PATH} is '${DB_PATH}', which is not absolute: the product refuses it and this uninstaller refuses to guess which file to delete." ;;
	esac
	if [ -z "$DB_PROBLEM" ]; then
		case "$DB_PATH" in
		*/) DB_PROBLEM="MCP_DB_PATH in ${ENV_PATH} ends with a slash ('${DB_PATH}'): it names a directory, not a database file." ;;
		*'?'* | *'#'*) DB_PROBLEM="MCP_DB_PATH in ${ENV_PATH} carries '?' or '#' ('${DB_PATH}'): the product treats those as query syntax and refuses the path." ;;
		esac
	fi
	if [ -n "$DB_PROBLEM" ]; then
		return 1
	fi
	return 0
}

# backups_under_data_dir lists the backups this script is willing to delete: the
# product data directory's own backups/ subtree plus <db>.bak-style copies sitting
# next to the database. Anything else is left and reported. The listing is a
# newline-separated set of paths; it is empty when there is nothing to purge.
# backups_under_data_dir prints the backups this script is willing to delete,
# NUL-terminated, so a file name carrying a newline is one path and never several
# arguments to purge_path. Consumers read it with `read -r -d ''`; nothing here is
# newline-delimited.
backups_under_data_dir() {
	local db_dir="" db_base=""
	db_dir="$(dirname "$DB_PATH")"
	db_base="$(basename "$DB_PATH")"

	# No `sort -z`: it is GNU-only, and on a host whose sort lacks it the pipeline
	# yields NOTHING — --purge-data would skip every backup and still report success.
	# Order is cosmetic here (deletion order does not matter) and `-print0` already
	# carries the names safely.
	# Consumers read this with `read -r -d ''`: the contract is NUL-terminated output,
	# and a refactor back to one path per line would silently pass the whole list as a
	# single argument (the newline case in the suite is what catches it).
	if [ -d "$BACKUPS_DIR" ]; then
		find "$BACKUPS_DIR" -mindepth 1 -print0 2>/dev/null
	fi
	if [ -d "$db_dir" ]; then
		find "$db_dir" -maxdepth 1 -type f \
			\( -name "${db_base}*.bak" -o -name "${db_base}-backup-*" \) -print0 2>/dev/null
	fi
}

# confirm_or_abort is the interactive gate of S13. It writes the prompt to
# /dev/tty and reads the answer from /dev/tty — never from stdin, so a pipe cannot
# answer it — and demands the literal word `yes`. Any other outcome aborts the
# whole run before a single file is removed.
confirm_or_abort() {
	local prompt="$1" answer=""

	# The probe runs in a subshell whose stderr is already discarded, because a
	# failing redirection is reported by bash itself: with the redirect written as
	# `>/dev/tty 2>/dev/null` the order is too late and the diagnostic leaks to the
	# operator's stderr, which reads like a crash instead of a refused gate.
	if ! (: >/dev/tty) 2>/dev/null; then
		die "confirmation refused: /dev/tty is not available, so the interactive gate cannot be answered. Nothing was removed."
	fi
	if ! {
		printf 'uninstall: %s\n' "$prompt"
		printf 'uninstall: type exactly "yes" to confirm: '
	} 2>/dev/null >/dev/tty; then
		die "confirmation refused: /dev/tty is not writable. Nothing was removed."
	fi
	if ! IFS= read -r answer 2>/dev/null </dev/tty; then
		printf '\n' 2>/dev/null >/dev/tty || true
		die "confirmation refused: the terminal closed without an answer. Nothing was removed."
	fi
	if [ "$answer" != "yes" ]; then
		die "confirmation refused: expected exactly \"yes\". Nothing was removed."
	fi
	info "confirmed: $prompt"
}

# remove_path deletes one file or one tree and says which. It refuses an empty
# or root path, because every caller derives its path from $HOME and a bug there
# must not become a delete of "/".
remove_path() {
	local path="$1"
	if [ -z "$path" ] || [ "$path" = "/" ]; then
		die "refusing to remove an empty or root path"
	fi
	if [ ! -e "$path" ] && [ ! -L "$path" ]; then
		info "already absent: $path"
		return 0
	fi
	rm -rf -- "$path"
	info "removed: $path"
}

# purge_path does the same for a data path, with its own verb so the operator can
# tell a footprint removal from a data purge in the transcript.
purge_path() {
	local path="$1"
	if [ -z "$path" ] || [ "$path" = "/" ]; then
		die "refusing to purge an empty or root path"
	fi
	if [ ! -e "$path" ] && [ ! -L "$path" ]; then
		info "already absent: $path"
		return 0
	fi
	rm -rf -- "$path"
	info "purged: $path"
}

service_teardown_available() {
	case "$PLATFORM_OS" in
	linux) command -v systemctl >/dev/null 2>&1 ;;
	darwin) command -v launchctl >/dev/null 2>&1 ;;
	esac
}

service_label() {
	case "$PLATFORM_OS" in
	linux) printf 'the user-level systemd unit' ;;
	darwin) printf 'the user-level launchd agent' ;;
	esac
}

# stop_service stops and disables the service before its file disappears, best
# effort: the file is removed either way, and a failure is one warning.
stop_service() {
	if [ ! -e "$UNIT_PATH" ] && [ ! -e "$PLIST_PATH" ]; then
		return 0
	fi
	if ! service_teardown_available; then
		warn "service skipped: none of the commands that would stop $(service_label) is on PATH. Its file is removed anyway and this run exits 0."
		return 0
	fi
	case "$PLATFORM_OS" in
	linux)
		if ! systemctl --user disable --now "$UNIT_NAME" >/dev/null 2>&1; then
			warn "service skipped: 'systemctl --user disable --now ${UNIT_NAME}' failed. The unit file is removed anyway and this run exits 0; the service may still be running until you stop it by hand."
		fi
		;;
	darwin)
		local domain=""
		domain="gui/$(id -u)"
		if ! launchctl bootout "$domain" "$PLIST_PATH" >/dev/null 2>&1; then
			warn "service skipped: 'launchctl bootout ${domain} ${PLIST_PATH}' failed. The agent file is removed anyway and this run exits 0; the agent may still be loaded until you boot it out by hand."
		fi
		;;
	esac
}

report_plan() {
	local backup=""

	info "dry-run: nothing is removed (pass --yes to perform it)"
	info "  platform:       ${PLATFORM_OS}"
	info "  would stop:     $(service_label), when its file exists"
	if [ -e "$INSTALL_DIR" ] && [ ! -w "$INSTALL_DIR" ]; then
		info "  destination:    ${INSTALL_DIR} is NOT writable (a real run would refuse)"
	fi
	if [ -e "$TARGET" ]; then
		info "would remove: ${TARGET}"
	else
		info "already absent: ${TARGET}"
	fi
	if [ -n "$UNIT_PATH" ]; then
		if [ -e "$UNIT_PATH" ]; then
			info "would remove: ${UNIT_PATH}"
		else
			info "already absent: ${UNIT_PATH}"
		fi
	fi
	if [ -n "$PLIST_PATH" ]; then
		if [ -e "$PLIST_PATH" ]; then
			info "would remove: ${PLIST_PATH}"
		else
			info "already absent: ${PLIST_PATH}"
		fi
		if [ -n "$LOG_DIR" ] && [ -d "$LOG_DIR" ]; then
			info "would remove: ${LOG_DIR}"
		fi
	fi

	if [ "$PURGE_DATA" -eq 1 ]; then
		info "would purge: ${DB_PATH}"
		info "would purge: ${DB_PATH}-wal (when present)"
		info "would purge: ${DB_PATH}-shm (when present)"
		while IFS= read -r -d '' backup; do
			info "would purge: ${backup}"
		done < <(backups_under_data_dir)
		info "would purge: ${ENV_PATH}"
		info "  gate:         --yes plus an interactive 'yes' read from /dev/tty"
	else
		info "would keep: ${DB_PATH} (pass --purge-data to delete it)"
		info "would keep: ${ENV_PATH} (pass --purge-data to delete it)"
	fi

	if [ "$PURGE_SKILL" -eq 1 ]; then
		info "would purge: ${HOME}/.hermes/skills/${SKILL_NAME}"
		info "  gate:         --yes plus an interactive 'yes' read from /dev/tty"
	fi

	report_left
}

report_left() {
	if [ -e "$DB_PATH" ]; then
		info "left: database: ${DB_PATH}"
	fi
	if [ -e "${DB_PATH}-wal" ]; then
		info "left: WAL sidecar: ${DB_PATH}-wal"
	fi
	if [ -e "${DB_PATH}-shm" ]; then
		info "left: WAL sidecar: ${DB_PATH}-shm"
	fi
	if [ -d "$BACKUPS_DIR" ]; then
		info "left: backups: ${BACKUPS_DIR}"
	fi
	if [ -e "$ENV_PATH" ]; then
		info "left: environment file: ${ENV_PATH}"
	fi
	if [ -e "${HOME}/.hermes/skills/${SKILL_NAME}" ]; then
		info "left: skill: ${HOME}/.hermes/skills/${SKILL_NAME}"
	fi
	if [ "$PLATFORM_OS" = "linux" ]; then
		info "note: user linger was not disabled: 'loginctl enable-linger' is host-wide and other user services may rely on it. Undo it with 'loginctl disable-linger \$(id -un)' when nothing else needs it."
	fi
}

purge_data_paths() {
	purge_path "$DB_PATH"
	purge_path "${DB_PATH}-wal"
	purge_path "${DB_PATH}-shm"
	local backup=""
	while IFS= read -r -d '' backup; do
		purge_path "$backup"
	done < <(backups_under_data_dir)
	if [ -d "$BACKUPS_DIR" ]; then
		purge_path "$BACKUPS_DIR"
	fi
	purge_path "$ENV_PATH"
	if [ -d "$DATA_DIR" ]; then
		if rmdir "$DATA_DIR" 2>/dev/null; then
			info "removed: ${DATA_DIR} (it was empty)"
		else
			info "left: data directory: ${DATA_DIR}"
		fi
	fi
	if [ -d "$ENV_DIR" ]; then
		if rmdir "$ENV_DIR" 2>/dev/null; then
			info "removed: ${ENV_DIR} (it was empty)"
		else
			info "left: configuration directory: ${ENV_DIR}"
		fi
	fi
}

main() {
	parse_args "$@"
	if [ "$HELP" -eq 1 ]; then
		usage
		exit 0
	fi
	detect_platform
	resolve_paths
	# The DB path is resolved for the REPORT too: naming the default while the
	# environment file points somewhere else tells the operator about a database that
	# is not the live one. A bad value only refuses the run when this run would
	# delete something; without --purge-data nothing is touched, so it degrades to a
	# warning and the report falls back to the default.
	if [ "$PURGE_DATA" -eq 1 ]; then
		if ! resolve_db_path; then
			die "${DB_PROBLEM} Nothing was removed."
		fi
	elif ! resolve_db_path; then
		DB_PATH="${DATA_DIR}/crm.db"
		warn "${DB_PROBLEM} This report names the default path ${DB_PATH} instead; nothing is deleted either way."
	fi

	if [ "$YES" -eq 0 ]; then
		report_plan
		exit 0
	fi

	# Gates first, before anything is removed: a refused confirmation cancels the
	# whole run so no host is left half-uninstalled.
	if [ "$PURGE_DATA" -eq 1 ]; then
		confirm_or_abort "delete the database ${DB_PATH}, its WAL sidecars, the backups under ${DATA_DIR} and the environment file ${ENV_PATH}"
	fi
	if [ "$PURGE_SKILL" -eq 1 ]; then
		confirm_or_abort "delete the Hermes skill ${HOME}/.hermes/skills/${SKILL_NAME}"
	fi

	stop_service
	if [ -n "$UNIT_PATH" ]; then
		remove_path "$UNIT_PATH"
	fi
	if [ -n "$PLIST_PATH" ]; then
		remove_path "$PLIST_PATH"
	fi
	if [ -n "$LOG_DIR" ]; then
		remove_path "$LOG_DIR"
	fi
	remove_path "$TARGET"

	if [ "$PURGE_DATA" -eq 1 ]; then
		purge_data_paths
	fi
	if [ "$PURGE_SKILL" -eq 1 ]; then
		purge_path "${HOME}/.hermes/skills/${SKILL_NAME}"
	fi

	report_left
	info "uninstall finished: the program footprint is gone and every remaining path above was left on purpose"
}

main "$@"
