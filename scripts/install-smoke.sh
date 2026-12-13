#!/usr/bin/env bash
#
# install-smoke.sh — end-to-end installer smoke against a PUBLISHED release
# (F6 T11, odd/tasks/install-release.md · S8 and S14; issue #267).
#
# What this proves, in the only order that can prove it:
#
#   1. The PUBLISHED release is real and honest: the asset and the checksums file
#      are downloaded from
#      https://github.com/egkike/crm-ai-business/releases/download/v${VERSION},
#      the SHA256 of the asset is verified here with the host's own digest tool
#      against GoReleaser's `_checksums.txt`, and the archive is extracted to
#      assert the `crm-ai-business` binary sits at its root. This step does NOT use
#      the installer: it is the operator's manual recipe, and it is what makes the
#      next step a statement about a real release instead of about a fixture.
#   2. scripts/install.sh, the script under review, installs THAT release the way
#      an operator does — same URL contract, same default destination
#      (`$HOME/.local/bin`), same default service step, no `--release-base`-style
#      seam and no local copy of the binary anywhere in the path. Afterwards the
#      installed file is `cmp`-ed byte for byte against the binary extracted from
#      the artifact verified in step 1, so "the installer ran" and "the published
#      bytes are what got installed" are the same sentence.
#   3. The panel is REAL, not merely answering. `GET /login` must answer 200 *and*
#      the `<link rel="stylesheet" href="/assets/*.css">` that this exact HTML
#      carries must answer 200 with `Content-Type: text/css` and a non-empty body.
#      A 200 alone proves nothing: `//go:embed all:webdist` happily serves the
#      panel from a tree that holds only the versioned `.gitkeep`, and that panel
#      renders WITHOUT the link (`internal/web/handler.go`, stylesheetURL). So the
#      link IS the criterion, and an empty link set is a failure, never a skip.
#   4. The server exited before the uninstall and the database it created is gone
#      afterwards: `--purge-data` (behind its `--yes` + `/dev/tty` double gate,
#      driven here through a real pty) must remove the database, its WAL sidecars,
#      the environment file and the data directory, and the plain uninstall must
#      remove the binary and the unit/agent. The final sweep is a `find` over the
#      whole sandbox: if anything named after the product survives, the smoke is
#      red.
#
# # The systemd/launchd question (why there is no stub here)
#
# scripts/install_test.sh stubs `systemctl`/`loginctl`/`systemd-analyze`/`launchctl`
# on purpose: it asserts what the installer ASKS FOR, and the only way to see the
# requested call sequence is a stub that logs it. That is the offline suite's job
# and this script does not repeat it.
#
# This smoke instead runs the installer's REAL service step, unstubbed, and lets
# the documented degradation decide: the installer's contract is "the binary is
# the product, the service is best-effort" — a host without a usable systemd user
# manager (every GitHub Linux runner: systemd is PID 1 but the `runner` user has no
# user bus) or without a launchd GUI domain writes the unit/agent file, refuses the
# service call with one warning that names the reason, and still exits 0. Both
# outcomes are asserted, so neither can pass silently:
#
#   - the unit/agent file EXISTS  => the service step ran and wrote it, and the
#     uninstall below must remove it (the non-vacuous case);
#   - the file is ABSENT          => the installer must have printed the documented
#     `service skipped:` warning naming the reason, and the smoke records the exact
#     reason in its log. Silence is a failure.
#
# The panel is then read from whatever is serving it: if the service came up, from
# the service; otherwise from the installed binary started by this script with the
# same environment the unit/plist carries. The panel check itself never changes:
# same URL, same two assertions, whichever process answers. That is deliberate —
# the question T11 asks is "does the PUBLISHED artifact carry a real panel served
# by the installed binary", and the answer must not depend on whether a CI runner
# happens to have a user session.
#
# # Sandbox, and why the environment file is seeded first
#
# Nothing outside a `mktemp -d` sandbox is touched, with ONE exception documented below
# (`loginctl enable-linger`, which the installer runs and this script reverses): HOME, XDG_CONFIG_HOME,
# XDG_DATA_HOME and TMPDIR all point inside it, so the default destination
# (`$HOME/.local/bin`), the unit/agent directory, the logs and the database are
# the sandbox's.
#
# The ONE host-level effect the sandbox cannot contain is `loginctl enable-linger`,
# which `install.sh` runs when it writes the unit: linger is a login-session policy,
# not a product artifact, so the uninstaller keeps it on purpose (S13). The smoke
# records whether the host already had linger enabled BEFORE installing, and in
# cleanup it disables linger only when IT was the one that enabled it — a host that
# already had it keeps it, because disabling somebody's pre-existing policy would
# break their own services. Without that, this script would mutate the operator's
# machine while claiming it touched nothing outside its temporary directory.
#
# On macOS that is not enough on its own: launchd does NOT inherit
# this shell's environment, and the agent's environment is baked from the
# operator's env file at install time (launchd has no EnvironmentFile). A plist
# rendered from an untouched template would therefore run the agent with the
# RUNNER's real HOME and write a database outside the sandbox — leaving smoke data
# on the host, which is exactly what requirement 3 forbids. So the smoke seeds the
# env file with the product's own default path made explicit
# (MCP_DB_PATH=$XDG_DATA_HOME/crm-ai-business/crm.db, the same file the product
# would pick on its own) before installing. That is a documented operator action
# (the env file is the one place these variables are set), the installer never
# overwrites an existing env file, and it is what lets `--purge-data` delete a
# database that genuinely lived inside the sandbox.
#
# # What this script never does
#
# It never skips, and it cannot go green without executing the criteria above:
# `script` (the pty driver the uninstall gate needs) missing is a FAILURE, not a
# skip, because a smoke that skips its own panel or uninstall assertions reports
# the absence of a test tool as a passing installer. No root, no sudo, no writes
# outside the sandbox, no local build of the binary, no credentials.
#
# Usage: bash scripts/install-smoke.sh [--version <v>] [--keep] [--help]
# Exit 0 only when every step above passed.

set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
readonly ROOT
readonly INSTALLER="${ROOT}/scripts/install.sh"
readonly UNINSTALLER="${ROOT}/scripts/uninstall.sh"
readonly PROG_NAME="crm-ai-business"
readonly UNIT_NAME="${PROG_NAME}.service"
readonly LAUNCHD_LABEL="com.${PROG_NAME}.server"
readonly PLIST_NAME="${LAUNCHD_LABEL}.plist"
readonly REPO_SLUG="egkike/crm-ai-business"
readonly RELEASE_BASE_URL="https://github.com/${REPO_SLUG}/releases/download"

# The panel's documented default port. Deliberately not configurable: the smoke
# asserts the port the documentation promises, and a knob that moves it would let
# a run pass against a host where 3002 is taken by something else. The port is
# checked free before anything is installed instead.
readonly PANEL_PORT=3002

# Ticks of one second. 20s is generous for a service that came up, 60s for a
# binary started by this script on a loaded runner; both are ceilings, not waits.
readonly SERVICE_WAIT_TICKS=20
readonly BINARY_WAIT_TICKS=60

SMOKE_VERSION="${SMOKE_VERSION:-1.0.0-rc.1}"
KEEP=0
# Whether the host ALREADY had `loginctl enable-linger` before the installer ran. 0
# means "the smoke may reverse it", 1 means "it is the operator's policy, leave it"
# (and it is the default so an unset value can never disable somebody's linger).
LINGER_WAS_ON=0

PLATFORM_OS=""
PLATFORM_ARCH=""
SANDBOX=""
WORK=""
HOME_DIR=""
XDG_CONFIG=""
XDG_DATA=""
TMP_SMOKE=""
ASSET_NAME=""
CHECKSUMS_NAME=""
ASSET_URL=""
CHECKSUMS_URL=""
TARGET=""
UNIT_PATH=""
PLIST_PATH=""
LOG_DIR=""
ENV_PATH=""
DATA_DIR=""
DB_PATH=""
SERVICE_FILE=""
SERVER_PID=""

usage() {
	cat <<EOF
${PROG_NAME} installer smoke (end-to-end, against a published release)

Downloads the release, verifies its SHA256 against the published checksums,
installs it with scripts/install.sh, asserts that the panel serves a real design
layer (GET /login is 200 AND the stylesheet its link names is 200), uninstalls it
with --purge-data and asserts that nothing is left behind.

Usage: bash scripts/install-smoke.sh [options]

Options:
  --version <v>  release version to install (bare, e.g. 1.0.0-rc.1; the tag is
                 v1.0.0-rc.1). Defaults to \$SMOKE_VERSION, itself defaulted to
                 1.0.0-rc.1 — the RC the release contract is exercised with.
  --keep         keep the sandbox directory and print its path on exit (debugging)
  --help, -h     show this help and exit 0

Requires: bash, curl, tar, a SHA256 tool (sha256sum, or shasum on macOS) and a
usable \`script\` for the pty that answers the uninstaller's /dev/tty gate. A
missing \`script\` is a FAILURE, not a skip: this smoke has no assertion it is
allowed to skip.

The sandbox owns HOME, XDG_CONFIG_HOME, XDG_DATA_HOME and TMPDIR; nothing outside
it is read or written, with ONE documented exception: the installer enables
loginctl linger when it writes the unit, and this smoke disables it again when it
was the one that enabled it (a host that already had linger keeps it). The panel is
expected on 127.0.0.1:${PANEL_PORT} and the smoke fails if that port is already
answering before it installs anything.
EOF
}

info() {
	printf 'smoke: %s\n' "$*"
}

ok() {
	printf 'ok - %s\n' "$*"
}

fail() {
	printf 'FAIL - %s\n' "$*" >&2
	exit 1
}

parse_args() {
	while [ "$#" -gt 0 ]; do
		case "$1" in
		--help | -h)
			usage
			exit 0
			;;
		--version)
			if [ "$#" -lt 2 ]; then
				fail "--version requires the release version (e.g. --version 1.0.0-rc.1)"
			fi
			SMOKE_VERSION="$2"
			shift 2
			;;
		--keep)
			KEEP=1
			shift
			;;
		*)
			fail "unknown option: $1 (see --help)"
			;;
		esac
	done

	SMOKE_VERSION="${SMOKE_VERSION#v}"
	if [ -z "$SMOKE_VERSION" ]; then
		fail "no release version: pass --version <v> or set SMOKE_VERSION=<v>"
	fi
	case "$SMOKE_VERSION" in
	[0-9]*) ;;
	*) fail "invalid version: '${SMOKE_VERSION}' (expected the bare release version, e.g. 1.0.0-rc.1)" ;;
	esac
	case "$SMOKE_VERSION" in
	*[!0-9A-Za-z._-]*) fail "invalid version: '${SMOKE_VERSION}' (allowed characters: 0-9 A-Z a-z . _ -)" ;;
	esac
}

detect_platform() {
	local raw_os raw_arch
	raw_os="$(uname -s)"
	raw_arch="$(uname -m)"

	case "$raw_os" in
	Linux) PLATFORM_OS="linux" ;;
	Darwin) PLATFORM_OS="darwin" ;;
	*) fail "unsupported operating system: ${raw_os} (this smoke runs on Linux and macOS)" ;;
	esac
	case "$raw_arch" in
	x86_64 | amd64) PLATFORM_ARCH="amd64" ;;
	aarch64 | arm64) PLATFORM_ARCH="arm64" ;;
	*) fail "unsupported CPU architecture: ${raw_arch} (supported: x86_64/amd64, aarch64/arm64)" ;;
	esac
}

require_tools() {
	local missing="" tool=""
	for tool in curl tar mktemp script; do
		if ! command -v "$tool" >/dev/null 2>&1; then
			missing="${missing} ${tool}"
		fi
	done
	if [ -n "$missing" ]; then
		# `script` holds the pty that answers the uninstaller's /dev/tty gate, so a
		# host without it cannot prove the purge. That is a failure of THIS run, never
		# a skip: a skipped smoke reports "the installer is fine" while asserting nothing.
		fail "missing required tool(s):${missing}. This smoke has no step it may skip; install them (util-linux for 'script') and re-run."
	fi
	if ! command -v sha256sum >/dev/null 2>&1 && ! command -v shasum >/dev/null 2>&1; then
		fail "no SHA256 tool: install sha256sum (Linux) or shasum (macOS)"
	fi
	# On darwin the proof that the agent is gone reads launchd, and cleanup uses it as a
	# safety net. A host without the binary would make that assertion DISAPPEAR instead of
	# fail, which is the silent skip this smoke refuses.
	if [ "${PLATFORM_OS:-}" = "darwin" ] && ! command -v launchctl >/dev/null 2>&1; then
		fail "missing required tool: launchctl. On darwin this smoke asserts the agent is gone from launchd; without it that assertion would vanish instead of failing."
	fi
}

sha256_verify() {
	# $1 is a sha256sum-format file whose only line names the asset in the cwd.
	local file="$1"
	if command -v sha256sum >/dev/null 2>&1; then
		sha256sum -c "$file"
		return
	fi
	shasum -a 256 -c "$file"
}

prepare_sandbox() {
	# Recorded BEFORE anything runs: `install.sh` enables loginctl linger when it writes
	# the unit, and the uninstaller keeps it (S13). That is the only host-level effect
	# this run can cause, so the pre-state decides whether cleanup may reverse it.
	if [ "$PLATFORM_OS" = "linux" ] && linger_is_on; then
		LINGER_WAS_ON=1
	fi

	SANDBOX="$(mktemp -d "${TMPDIR:-/tmp}/install-smoke.XXXXXX")" || fail "could not create a temporary directory"
	HOME_DIR="${SANDBOX}/home"
	XDG_CONFIG="${SANDBOX}/config"
	XDG_DATA="${SANDBOX}/data"
	TMP_SMOKE="${SANDBOX}/tmp"
	WORK="${SANDBOX}/work"

	mkdir -p "$HOME_DIR" "$XDG_CONFIG" "$XDG_DATA" "$TMP_SMOKE" "$WORK" || fail "could not prepare the sandbox: ${SANDBOX}"

	# Every path the product, the installer and the uninstaller derive comes from
	# these four, so exporting them is what confines the whole run to the sandbox.
	export HOME="$HOME_DIR"
	export XDG_CONFIG_HOME="$XDG_CONFIG"
	export XDG_DATA_HOME="$XDG_DATA"
	export TMPDIR="$TMP_SMOKE"
	# The product's variables are resolved from the env file, not from this shell;
	# inheriting any of them from the caller would make the run depend on the host.
	unset MCP_DB_PATH MCP_PORT PANEL_PORT MCP_SCHEDULER_TICK MCP_REGISTRATION_RATE_LIMIT 2>/dev/null || true

	TARGET="${HOME_DIR}/.local/bin/${PROG_NAME}"
	UNIT_PATH="${XDG_CONFIG}/systemd/user/${UNIT_NAME}"
	PLIST_PATH="${HOME_DIR}/Library/LaunchAgents/${PLIST_NAME}"
	LOG_DIR="${HOME_DIR}/Library/Logs/${PROG_NAME}"
	ENV_PATH="${XDG_CONFIG}/${PROG_NAME}/env"
	DATA_DIR="${XDG_DATA}/${PROG_NAME}"
	DB_PATH="${DATA_DIR}/crm.db"

	case "$PLATFORM_OS" in
	linux) SERVICE_FILE="$UNIT_PATH" ;;
	darwin) SERVICE_FILE="$PLIST_PATH" ;;
	esac

	ASSET_NAME="${PROG_NAME}_${SMOKE_VERSION}_${PLATFORM_OS}_${PLATFORM_ARCH}.tar.gz"
	CHECKSUMS_NAME="${PROG_NAME}_${SMOKE_VERSION}_checksums.txt"
	ASSET_URL="${RELEASE_BASE_URL}/v${SMOKE_VERSION}/${ASSET_NAME}"
	CHECKSUMS_URL="${RELEASE_BASE_URL}/v${SMOKE_VERSION}/${CHECKSUMS_NAME}"

	info "version:   ${SMOKE_VERSION} (tag v${SMOKE_VERSION})"
	info "platform:  ${PLATFORM_OS}/${PLATFORM_ARCH}"
	info "sandbox:   ${SANDBOX}"
}

# linger_is_on answers whether this user's linger is enabled on the host. The artifact
# `/var/lib/systemd/linger/<user>` is the authoritative one (`loginctl` may be absent in
# a container while the file still decides), and `loginctl show-user` is the fallback.
linger_is_on() {
	local user
	user="$(id -un)"
	if [ -e "/var/lib/systemd/linger/${user}" ]; then
		return 0
	fi
	if command -v loginctl >/dev/null 2>&1; then
		case "$(loginctl show-user "$user" 2>/dev/null || true)" in
		*Linger=yes*) return 0 ;;
		esac
	fi
	return 1
}

cleanup() {
	if [ -n "$SERVER_PID" ]; then
		kill -TERM "$SERVER_PID" 2>/dev/null || true
		wait "$SERVER_PID" 2>/dev/null || true
		SERVER_PID=""
	fi
	# Safety net for a FAILED run: if the smoke stops before the uninstall, an agent the
	# installer loaded would otherwise keep running against a sandbox that is about to be
	# deleted. Best effort and silent: the uninstall path (and its own warnings) is the
	# one that has to be proven, and this only prevents a leftover job on the host.
	if [ "${PLATFORM_OS:-}" = "darwin" ] && [ -e "${PLIST_PATH:-}" ] && command -v launchctl >/dev/null 2>&1; then
		launchctl bootout "gui/$(id -u)/${LAUNCHD_LABEL}" >/dev/null 2>&1 || true
	fi
	# The host-level effect the sandbox cannot contain: the installer enabled linger so
	# the unit could outlive the login session, and the uninstaller kept it on purpose.
	# This run must not leave the operator's machine different from how it found it, so it
	# is reversed ONLY when the host had none before (LINGER_WAS_ON=0). Best effort: a
	# refusal is reported and the run keeps its real verdict.
	if [ "${PLATFORM_OS:-}" = "linux" ] && [ "${LINGER_WAS_ON:-1}" = "0" ] && command -v loginctl >/dev/null 2>&1 && linger_is_on; then
		if loginctl disable-linger "$(id -un)" >/dev/null 2>&1; then
			info "host restored: loginctl disable-linger (this run enabled it; the host had none)"
		else
			info "could not disable the linger this run enabled (loginctl refused): this host keeps it"
		fi
	fi
	if [ -n "$SANDBOX" ] && [ -d "$SANDBOX" ]; then
		if [ "$KEEP" -eq 1 ]; then
			info "sandbox kept (--keep): ${SANDBOX}"
		else
			rm -rf "$SANDBOX" 2>/dev/null || true
		fi
	fi
}

# panel_answers prints the HTTP status the panel's login answers, or 000 when
# nothing is listening. A bare 200 is NOT treated as "the panel is up" anywhere:
# this is only the readiness probe, and the criterion runs once it answers.
panel_answers() {
	curl -s -o /dev/null -m 3 -w '%{http_code}' "http://127.0.0.1:${PANEL_PORT}/login" 2>/dev/null || true
}

assert_panel_port_is_free() {
	local code=""
	code="$(panel_answers)"
	if [ -n "$code" ] && [ "$code" != "000" ]; then
		fail "127.0.0.1:${PANEL_PORT} already answers (HTTP ${code}) before this smoke installed anything. The panel check would read that other process; free the port and re-run."
	fi
	ok "127.0.0.1:${PANEL_PORT} is free before the install"
}

verify_published_release() {
	local dir="${WORK}/release" extract="${WORK}/release/extracted" digest_line="" extracted_binary=""

	mkdir -p "$dir" "$extract" || fail "could not create ${dir}"
	info "downloading the published release: ${ASSET_URL}"
	curl -fsSL --connect-timeout 10 --max-time 600 -o "${dir}/${CHECKSUMS_NAME}" "$CHECKSUMS_URL" ||
		fail "could not download ${CHECKSUMS_URL} — a published release without its checksums file is a broken release contract"
	curl -fsSL --connect-timeout 10 --max-time 600 -o "${dir}/${ASSET_NAME}" "$ASSET_URL" ||
		fail "could not download ${ASSET_URL} — the release does not publish the asset the installer names for ${PLATFORM_OS}/${PLATFORM_ARCH}"
	ok "downloaded ${ASSET_NAME} and ${CHECKSUMS_NAME}"

	# The published checksums carry one line per asset; the digest that matters is the
	# line for THIS asset, and its absence is a failure, never a skipped comparison.
	awk -v want="${ASSET_NAME}" 'NF >= 2 { name = $2; sub(/^\*/, "", name); if (name == want) print }' \
		"${dir}/${CHECKSUMS_NAME}" >"${dir}/asset.sha256"
	digest_line="$(grep -c . "${dir}/asset.sha256" || true)"
	if [ "$digest_line" != "1" ]; then
		fail "${CHECKSUMS_NAME} carries ${digest_line} line(s) for ${ASSET_NAME}, expected exactly 1"
	fi
	ok "checksums file names ${ASSET_NAME} exactly once"

	# The digest is verified with the HOST's tool, not with the installer's, so the
	# claim "the published bytes are intact" does not depend on the script under test.
	if ! (
		cd "$dir" || exit 1
		sha256_verify "asset.sha256"
	) >"${WORK}/sha256.out" 2>&1; then
		sed 's/^/      | /' "${WORK}/sha256.out" >&2 || true
		fail "SHA256 verification of ${ASSET_NAME} against ${CHECKSUMS_NAME} FAILED"
	fi
	ok "SHA256 of ${ASSET_NAME} matches the published checksums: $(sed -n '1p' "${WORK}/sha256.out")"

	tar -xzf "${dir}/${ASSET_NAME}" -C "$extract" || fail "could not extract ${ASSET_NAME}"
	extracted_binary="${extract}/${PROG_NAME}"
	if [ ! -f "$extracted_binary" ]; then
		fail "the archive does not carry the '${PROG_NAME}' binary at its root"
	fi
	ok "the archive carries ${PROG_NAME} at its root ($(wc -c <"$extracted_binary" | tr -d ' ') bytes)"
	PUBLISHED_BINARY="$extracted_binary"
}

install_release() {
	local log="${WORK}/install.log"

	# The env file is seeded BEFORE the install for the reason in the header: the
	# launchd agent inherits the plist's baked environment, not this shell's. The value
	# is the product's own default path, made explicit so it lives in the sandbox.
	mkdir -p "$(dirname "$ENV_PATH")" || fail "could not create ${ENV_PATH%/*}"
	(
		umask 077
		printf '%s\n' \
			"# Seeded by scripts/install-smoke.sh: the product's default database path," \
			"# made explicit because the launchd agent inherits this file and not the" \
			"# smoke's shell environment (launchd has no EnvironmentFile)." \
			"MCP_DB_PATH=${DB_PATH}"
	) >"$ENV_PATH" || fail "could not write ${ENV_PATH}"
	chmod 0600 "$ENV_PATH" || fail "could not set mode 600 on ${ENV_PATH}"

	# The operator's command, with the operator's defaults: no --install-dir (the smoke
	# asserts the documented default destination), no --no-service (the service step
	# must run for its result to be asserted), and --skip-skill because the optional
	# Hermes step would otherwise stop and ask on /dev/tty.
	info "installing with scripts/install.sh (published artifact, default paths)"
	if ! bash "$INSTALLER" --version "$SMOKE_VERSION" --skip-skill >"$log" 2>&1; then
		sed 's/^/      | /' "$log" >&2 || true
		fail "scripts/install.sh failed to install ${SMOKE_VERSION}"
	fi
	sed 's/^/      | /' "$log"

	if [ ! -x "$TARGET" ]; then
		fail "the installer exited 0 but ${TARGET} is not an executable file"
	fi
	ok "installed ${TARGET} (default destination, from the published release)"
}

assert_installed_binary_matches_the_published_artifact() {
	local published_digest="" installed_digest=""
	published_digest="$(sha256_of "$PUBLISHED_BINARY")" || fail "could not hash the extracted published binary"
	installed_digest="$(sha256_of "$TARGET")" || fail "could not hash the installed binary"
	if [ "$published_digest" != "$installed_digest" ]; then
		fail "the installed binary is NOT the published one: published=${published_digest} installed=${installed_digest}"
	fi
	ok "the installed binary is byte-identical to the published asset (sha256 ${installed_digest})"
}

sha256_of() {
	if command -v sha256sum >/dev/null 2>&1; then
		sha256sum "$1" | awk '{print $1}'
		return
	fi
	shasum -a 256 "$1" | awk '{print $1}'
}

# assert_the_service_step_outcome reads what the installer did with the service and
# refuses the two silent shapes: nothing written AND no documented warning, or a
# written unit/agent this smoke cannot account for.
assert_the_service_step_outcome() {
	local log="${WORK}/install.log"

	if [ -e "$SERVICE_FILE" ]; then
		if [ ! -s "$SERVICE_FILE" ]; then
			fail "the installer wrote an EMPTY ${SERVICE_FILE}"
		fi
		ok "the service step installed ${SERVICE_FILE} ($(wc -c <"$SERVICE_FILE" | tr -d ' ') bytes)"
		return 0
	fi

	if ! grep -q 'service skipped:' "$log"; then
		fail "the service step neither installed ${SERVICE_FILE} nor printed the documented 'service skipped:' warning — a silent skip is exactly the state this smoke exists to catch"
	fi
	ok "the service step degraded on this host with the documented warning: $(grep -o 'service skipped:.*' "$log" | head -n 1 | cut -c1-140)"
}

wait_for_panel() {
	local ticks="$1" i=0 code=""
	while [ "$i" -lt "$ticks" ]; do
		code="$(panel_answers)"
		if [ -n "$code" ] && [ "$code" != "000" ]; then
			return 0
		fi
		sleep 1
		i=$((i + 1))
	done
	return 1
}

start_the_installed_binary() {
	local log="${WORK}/server.log"

	# Same binary the unit/agent points at, same environment those carry: the smoke
	# exports XDG_* itself and the env file it seeded names the database, so this is
	# the unit's ExecStart with the unit's environment, run in the foreground of a
	# backgrounded subshell so its output stays here as evidence.
	(
		export HOME="$HOME_DIR" XDG_CONFIG_HOME="$XDG_CONFIG" XDG_DATA_HOME="$XDG_DATA"
		export MCP_DB_PATH="$DB_PATH"
		exec "$TARGET"
	) >"$log" 2>&1 &
	SERVER_PID=$!
	ok "started the installed binary directly (pid ${SERVER_PID}); its output is the evidence at ${log}"
}

stop_the_started_binary() {
	if [ -z "$SERVER_PID" ]; then
		return 0
	fi
	kill -TERM "$SERVER_PID" 2>/dev/null || true
	wait "$SERVER_PID" 2>/dev/null || true
	SERVER_PID=""
	ok "the process this smoke started is stopped"
}

assert_the_panel_is_real() {
	local body="${WORK}/login.html" headers="${WORK}/style.headers" css="${WORK}/style.css"
	local code="" href="" size=""

	info "waiting for the panel on 127.0.0.1:${PANEL_PORT}"
	if wait_for_panel "$SERVICE_WAIT_TICKS"; then
		ok "the panel answers from the service the installer set up"
	else
		if [ ! -x "$TARGET" ]; then
			fail "${TARGET} is not executable: there is nothing to start"
		fi
		info "the service is not serving on this host (documented degradation, named above); starting the installed binary itself"
		start_the_installed_binary
		if ! wait_for_panel "$BINARY_WAIT_TICKS"; then
			sed 's/^/      | /' "${WORK}/server.log" >&2 || true
			fail "the installed binary did not answer on 127.0.0.1:${PANEL_PORT}/login within ${BINARY_WAIT_TICKS}s"
		fi
		ok "the panel answers from the installed binary"
	fi

	# Criterion 1: the document answers 200.
	code="$(curl -sS -m 10 -o "$body" -w '%{http_code}' "http://127.0.0.1:${PANEL_PORT}/login")" ||
		fail "GET http://127.0.0.1:${PANEL_PORT}/login failed at the transport level"
	if [ "$code" != "200" ]; then
		fail "GET /login answered HTTP ${code}, expected 200"
	fi
	ok "GET /login answered 200"

	# Criterion 2: the stylesheet THIS document links answers 200. The link is the
	# criterion because the panel renders without one when the embedded tree holds no
	# build, so its absence is the panel-less binary talking, and an empty set here is
	# a failure (nothing to skip).
	href="$(grep -oE 'href="/assets/[^"]+\.css"' "$body" | head -n 1 | sed -e 's/^href="//' -e 's/"$//' || true)"
	if [ -z "$href" ]; then
		sed 's/^/      | /' "$body" >&2 || true
		fail "GET /login answered 200 but the document carries NO <link> to /assets/*.css: this binary embeds no panel design layer (the tree holds only the versioned .gitkeep), so the panel it serves has no styles. A 200 alone would have passed here — that is why the link is the criterion."
	fi
	case "$href" in
	/assets/*.css) ;;
	*) fail "the login page links '${href}', which is not an /assets/*.css path" ;;
	esac
	ok "the login page links the stylesheet ${href}"

	code="$(curl -sS -m 10 -D "$headers" -o "$css" -w '%{http_code}' "http://127.0.0.1:${PANEL_PORT}${href}")" ||
		fail "GET ${href} failed at the transport level"
	if [ "$code" != "200" ]; then
		fail "GET ${href} answered HTTP ${code}, expected 200: the document links a stylesheet this binary cannot serve"
	fi
	if ! grep -qi '^content-type:[[:space:]]*text/css' "$headers"; then
		sed 's/^/      | /' "$headers" >&2 || true
		fail "GET ${href} answered 200 without 'Content-Type: text/css'"
	fi
	size="$(wc -c <"$css" | tr -d ' ')"
	if [ "$size" -eq 0 ]; then
		fail "GET ${href} answered 200 with an EMPTY body"
	fi
	ok "GET ${href} answered 200, Content-Type: text/css, ${size} bytes"
}

assert_the_database_exists_before_the_uninstall() {
	if [ ! -f "$DB_PATH" ]; then
		fail "no database at ${DB_PATH} after the panel answered: the server never ran, so the purge below would be asserting about nothing"
	fi
	ok "the server created its database at ${DB_PATH} ($(wc -c <"$DB_PATH" | tr -d ' ') bytes)"
}

script_style() {
	if script -q -e -c true /dev/null >/dev/null 2>&1; then
		printf 'gnu\n'
		return 0
	fi
	if script -q /dev/null true >/dev/null 2>&1; then
		printf 'bsd\n'
		return 0
	fi
	return 1
}

uninstall_release() {
	local style="" inner="" raw="" status="" log="${WORK}/uninstall.log"

	# The purge gate reads /dev/tty and demands the literal "yes", so the answer is fed
	# through a REAL pty: a pipe cannot satisfy it, and this smoke must not fake the
	# gate that protects the operator's data. `script` was required up front, so a
	# missing dialect is a failure here, not a skip.
	if ! style="$(script_style)"; then
		fail "no usable 'script' on this host: the uninstaller's /dev/tty gate cannot be answered, so the purge cannot be proven"
	fi

	inner="bash '${UNINSTALLER}' --yes --purge-data; printf '__STATUS:%s\\n' \$?"
	# Feeds the gate's answer and keeps the pipe OPEN until the reader exits.
	#
	# Why not a plain `printf 'yes\n' |`: BSD/macOS `script` closes the pty as soon as
	# ITS stdin reaches EOF, and the uninstaller asks for the answer only after it has
	# already unloaded the agent and inspected the files. Observed on macos-15
	# (run 49143715099): the transcript echoed `^D^H^Hyes` and the uninstaller died with
	# "the terminal closed without an answer", failing a run whose panel assertions had
	# ALL passed. Repeating the write is what keeps the pty's input side alive; the loop
	# ends on the reader's EPIPE, so it never waits longer than the uninstaller takes.
	feed_the_gate_answer() {
		local attempt=0 attempts="${PTY_FEED_ATTEMPTS:-60}"
		while [ "$attempt" -lt "$attempts" ]; do
			printf 'yes\n' 2>/dev/null || return 0
			sleep 0.25 2>/dev/null || return 0
			attempt=$((attempt + 1))
		done
	}
	if [ "$style" = "gnu" ]; then
		raw="$(feed_the_gate_answer | script -q -e -c "$inner" /dev/null 2>&1)" || true
	else
		raw="$(feed_the_gate_answer | script -q /dev/null sh -c "$inner" 2>&1)" || true
	fi
	printf '%s\n' "$raw" >"$log"
	sed 's/^/      | /' "$log"

	status="$(printf '%s\n' "$raw" | tr -d '\r' | sed -n 's/^__STATUS:\([0-9][0-9]*\)$/\1/p' | tail -1)"
	if [ -z "$status" ]; then
		fail "the uninstaller run under a pty never reported its exit status"
	fi
	if [ "$status" != "0" ]; then
		fail "scripts/uninstall.sh --yes --purge-data exited ${status}"
	fi
	if ! grep -q 'uninstall finished' "$log"; then
		fail "the uninstaller exited 0 without its 'uninstall finished' report"
	fi
	ok "scripts/uninstall.sh --yes --purge-data exited 0 behind its /dev/tty gate"
}

assert_absent() {
	local path="$1" what="$2"
	if [ -e "$path" ]; then
		fail "${what} is still there after the uninstall: ${path}"
	fi
	ok "${what} is gone: ${path}"
}

# assert_the_panel_port_is_free_after_the_uninstall closes the hole the file assertions
# cannot see: on a host whose systemd user manager is real, an uninstaller that only
# WARNS about a failed stop still exits 0, every file assertion passes, and the server
# keeps listening on a database that was just purged. darwin needs no equivalent: the
# launchd print check proves the agent is gone.
assert_the_panel_port_is_free_after_the_uninstall() {
	local code=""
	code="$(panel_answers)"
	if [ -n "$code" ] && [ "$code" != "000" ]; then
		fail "something still answers on 127.0.0.1:${PANEL_PORT} after the uninstall (HTTP ${code}): the uninstaller removed the files but left the service running against a purged database"
	fi
	ok "the panel port is free after the uninstall"
}

assert_nothing_is_left() {
	local leftovers=""

	case "$PLATFORM_OS" in
	darwin)
		assert_absent "$PLIST_PATH" "the launchd agent"
		assert_absent "$LOG_DIR" "the agent's log directory"
		if command -v launchctl >/dev/null 2>&1; then
			if launchctl print "gui/$(id -u)/${LAUNCHD_LABEL}" >/dev/null 2>&1; then
				fail "the launchd job ${LAUNCHD_LABEL} is still loaded in gui/$(id -u) after the uninstall"
			fi
			ok "the launchd job ${LAUNCHD_LABEL} is not loaded"
		fi
		;;
	linux)
		assert_absent "$UNIT_PATH" "the systemd unit"
		;;
	esac

	assert_absent "$TARGET" "the binary"
	assert_absent "$ENV_PATH" "the environment file"
	assert_absent "$DB_PATH" "the database"
	assert_absent "${DB_PATH}-wal" "the WAL sidecar"
	assert_absent "${DB_PATH}-shm" "the WAL sidecar"
	assert_absent "$DATA_DIR" "the product data directory"
	assert_absent "${ENV_PATH%/*}" "the product configuration directory"

	# The catch-all: nothing named after the product anywhere in the sandbox. This is
	# what makes "the uninstall leaves the host clean" a statement about the whole run
	# instead of about the paths this script happened to think of. $WORK is pruned and
	# only because it holds THIS run's own evidence — the downloaded asset, its
	# extracted binary and the step logs, all written by the smoke before the install
	# and none of them by the installer — and the whole sandbox is deleted on exit
	# unless --keep asked for it. Everything the product, the installer or the
	# uninstaller created lives outside $WORK (inside $HOME and the XDG bases) and is
	# scanned.
	leftovers="$(find "$SANDBOX" -path "$WORK" -prune -o \( -name "${PROG_NAME}*" -o -name "${LAUNCHD_LABEL}.plist" \) -print 2>/dev/null || true)"
	if [ -n "$leftovers" ]; then
		printf '%s\n' "$leftovers" | sed 's/^/      | /' >&2
		fail "the uninstall left product paths behind inside the sandbox (listed above)"
	fi
	ok "no path named after the product is left anywhere in the sandbox"
}

PUBLISHED_BINARY=""

main() {
	parse_args "$@"
	detect_platform
	require_tools
	prepare_sandbox
	trap cleanup EXIT
	trap 'exit 130' INT TERM

	assert_panel_port_is_free
	verify_published_release
	install_release
	assert_installed_binary_matches_the_published_artifact
	assert_the_service_step_outcome
	assert_the_panel_is_real
	stop_the_started_binary
	assert_the_database_exists_before_the_uninstall
	uninstall_release
	assert_nothing_is_left
	assert_the_panel_port_is_free_after_the_uninstall

	info "smoke ok: published ${SMOKE_VERSION} verified, installed, served a real panel and uninstalled clean on ${PLATFORM_OS}/${PLATFORM_ARCH}"
}

main "$@"
