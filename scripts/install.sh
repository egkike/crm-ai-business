#!/usr/bin/env bash
#
# crm-ai-business installer — base unit (F6 T1, odd/tasks/install-release.md).
#
# It downloads ONE pinned release of the product, verifies it against that
# release's SHA256 checksums, installs the binary and — on Linux — installs and
# enables the USER-level systemd unit (T2). It never uses root. Still out of this
# unit: the macOS launchd unit (T3), the interactive wizard (T4), the optional
# Hermes skill step (T5) and the uninstall (T6). The installer NEVER runs the two
# manual bootstrap steps of S11 (`crm-ai-business setup --create-owner` and
# `setup --timezone`).
#
# RELEASE CONTRACT — pinned by T1; T10/GoReleaser must publish exactly this:
#   base URL:  https://github.com/egkike/crm-ai-business/releases/download/v${VERSION}
#   asset:     crm-ai-business_${VERSION}_${OS}_${ARCH}.tar.gz
#   checksums: crm-ai-business_${VERSION}_checksums.txt
#              (sha256sum format: "<hex digest>  <asset file name>")
#   archive:   contains the `crm-ai-business` binary at its root
#   ${VERSION} is the bare version (1.2.3); the tag it publishes is v1.2.3.
#   ${OS}/${ARCH}: linux|darwin · amd64|arm64
#
# Invariants (AGENTS.md: fail-closed, no sudo, loopback-only product):
#   - Fail-closed download: a checksums file that cannot be fetched, a checksums
#     file with no line for the exact asset, or a digest that does not match
#     aborts BEFORE anything is written to the install directory. Downloads land
#     in `mktemp -d` and a trap removes them on every exit path, errors included.
#   - Bounded network with distinguishable failures: every attempt is bounded
#     on its own by --connect-timeout and a PER-ATTEMPT transfer ceiling
#     (--max-time, 900s by default, adjustable with --download-timeout <seconds>),
#     and the refusal names the class of the failure taken from curl's exit code —
#     a DNS/connect failure, a timeout (quoting the ceiling used), a local
#     write/read error, a TLS/certificate problem, an interrupted transfer, or an
#     unknown exit quoted as-is — instead of lumping every non-zero exit into one
#     "connection problem" that sends the operator chasing the network when the
#     fault is local. `--fail` is not used: it would collapse every HTTP error
#     into curl's exit 22 and hide the status, so "the server answered HTTP
#     <status>" stays its own class.
#   - Visible, honest retries: the retry loop lives in this script, not in curl's
#     --retry. Every attempt prints a line and every wait prints the attempt it
#     leads to, so a slow link is never twenty minutes of silence, and the
#     attempt count a refusal reports is the number of attempts this script
#     actually made — never an assumption about retries curl may or may not have
#     performed.
#   - No sudo, ever: an install directory that cannot be written is a refusal
#     that names the path and the reason, never a privilege escalation.
#   - User-level service, never root (RF21): on Linux the unit lands in
#     ${XDG_CONFIG_HOME:-$HOME/.config}/systemd/user/${PROG_NAME}.service and the
#     environment file in ${XDG_CONFIG_HOME:-$HOME/.config}/${PROG_NAME}/env (mode
#     600, created ONLY when missing — the operator owns it from then on). Nothing
#     is ever written to /etc on any path.
#   - The binary is the contract; the service is BEST-EFFORT. A host without
#     systemctl, or a destination systemd cannot carry verbatim (whitespace,
#     quotes, $, %, backslash), installs the binary, skips the service with one
#     warning that names the reason and --no-service, and exits 0. Download,
#     checksum, platform and unwritable-destination failures stay hard refusals.
#   - Idempotent, never silently destructive: a unit identical to the one this
#     installer writes is left untouched and the enable steps just run again; a
#     unit that DIFFERS is never overwritten without --force.
#   - The rendered unit is validated with `systemd-analyze verify` when that tool
#     exists (one line says it was skipped when it does not), and a rejected unit
#     is neither written nor enabled.
#   - scripts/crm-ai-business.service is the versioned template of record. This
#     script carries the same lines inline because it is fetched and run on its
#     own and cannot read the repository; scripts/install_test.sh asserts the
#     rendered default is byte-identical to that file, so the copy cannot drift
#     unnoticed.
#   - No guessing: without an explicit version (`--version <v>` or $VERSION) the
#     script aborts; it never resolves "latest".
#   - Only `curl`, `tar` and `sha256sum` (or macOS `shasum -a 256`) are required,
#     which is what a clean VPS and a stock macOS provide.
#   - `sha256_of` is deliberately duplicated in scripts/install_test.sh: this file
#     must stay a single self-contained script that is fetched and run on its own,
#     so it cannot import a helper from the repository, and the suite needs the
#     same tool choice to build the fixtures it verifies. That copy is on purpose —
#     do not "fix" the duplication.
#   - Every refusal is an English, parseable line on stderr and a non-zero exit:
#     1 for a runtime refusal, 2 for a usage error.
#
# Usage: see `--help`.

set -euo pipefail

readonly PROG_NAME="crm-ai-business"
readonly UNIT_NAME="${PROG_NAME}.service"
readonly REPO_SLUG="egkike/crm-ai-business"
readonly RELEASE_BASE_URL="https://github.com/${REPO_SLUG}/releases/download"
readonly SUPPORTED_PLATFORMS="linux/amd64 linux/arm64 darwin/amd64 darwin/arm64"

# The version probe of an already-installed binary is bounded: a release built
# before `--version` existed ignores the unknown flag and starts its server
# instead (cmd/server/main.go: only `setup` is special-cased), so the probe must
# be able to give up. 20 ticks of 0.1s = 2s.
readonly PROBE_TIMEOUT_TICKS=20

# Network bounds, so a hanging or flapping release server becomes a deterministic
# refusal instead of an installer that waits forever or retries silently. The
# transfer ceiling is PER ATTEMPT: a slow but healthy link must not be cut off
# because four attempts share one budget, which is why the default is generous
# and why --download-timeout exists.
readonly CURL_CONNECT_TIMEOUT=10      # seconds allowed to establish the connection
readonly DEFAULT_DOWNLOAD_TIMEOUT=900 # per-attempt transfer ceiling, in seconds
readonly DOWNLOAD_RETRIES=3           # extra attempts after a transient failure
readonly DOWNLOAD_RETRY_DELAY=2       # seconds to wait between attempts

# Scratch state, initialised so the EXIT trap can read it under `set -u`.
TMPDIR_WORK=""
STAGED=""
VERIFIED_BINARY=""
# Failure detail of the last download attempt; the caller puts it in the refusal.
DOWNLOAD_ERROR=""

# `${VERSION:-}` rather than a plain assignment: VERSION is also the documented
# environment input (`VERSION=1.2.3 bash install.sh`), so overwriting it here
# would discard the inherited value before --version is even parsed.
VERSION="${VERSION:-}"
INSTALL_DIR=""
DRY_RUN=0
PATH_HINT=1
# The user-level service is installed by default on Linux; --no-service skips it.
SERVICE=1
# --force replaces an existing unit that differs from the one this installer writes.
FORCE=0
# 1 when the installed binary already reports the requested version (nothing to
# download), set by report_existing.
BINARY_CURRENT=0
# Service paths, resolved by resolve_service_paths; empty on macOS or with
# --no-service.
UNIT_DIR=""
UNIT_PATH=""
ENV_DIR=""
ENV_PATH=""
UNIT_EXEC_START=""
UNIT_ENV_FILE=""
# Why this run skips the service (a destination systemd cannot carry verbatim).
# Empty when the service is installed; non-empty is a warning, never a refusal:
# the binary is the contract.
SERVICE_SKIP_REASON=""
# Scratch and partial-write state, so the EXIT trap can clean up a failed run.
UNIT_SCRATCH=""
PARTIAL_UNIT=""
# Per-attempt transfer ceiling; --download-timeout overrides it per run.
DOWNLOAD_TIMEOUT="${DEFAULT_DOWNLOAD_TIMEOUT}"

usage() {
	cat <<EOF
${PROG_NAME} installer

Downloads one pinned release of ${PROG_NAME}, verifies its SHA256 checksum and
installs the binary. On Linux it also installs and enables the user-level systemd
unit (never root). It never uses sudo and never guesses a version.

Usage: bash install.sh --version <v> [options]

Options:
  --version <v>       release version to install (bare, e.g. 1.2.3; the tag is
                      v1.2.3). May also be given as the VERSION environment
                      variable. There is no default: without it the script aborts.
  --install-dir <dir> destination directory (default: \$HOME/.local/bin)
  --download-timeout <seconds>
                      ceiling for ONE download attempt (default: 900). A
                      transient failure is retried up to 3 times, so a full
                      download can take up to 4 x this value; raise it on a slow
                      link instead of editing this script.
  --no-service        install the binary only: do not write, enable or linger the
                      user-level systemd unit (Linux). The unit would otherwise
                      land in \$XDG_CONFIG_HOME/systemd/user (default
                      \$HOME/.config/systemd/user) with its environment file in
                      \$XDG_CONFIG_HOME/${PROG_NAME}/env.
  --force             replace an existing unit that differs from the one this
                      installer writes. The environment file is NEVER replaced.
  --dry-run           print every action and its destination; downloads and
                      writes nothing and runs no systemctl/loginctl command
  --no-path-hint      do not print the PATH instructions after installing
  --help, -h          show this help and exit 0

Platforms: ${SUPPORTED_PLATFORMS}
Requires: curl, tar and sha256sum (or shasum -a 256 on macOS).

Release contract: ${RELEASE_BASE_URL}/v<VERSION>/ with the asset
${PROG_NAME}_\${VERSION}_\${OS}_\${ARCH}.tar.gz and the checksums file
${PROG_NAME}_\${VERSION}_checksums.txt.
EOF
}

# die prints a semantic refusal — what failed and why — and exits non-zero.
die() {
	printf 'install: error: %s\n' "$*" >&2
	exit 1
}

# usage_error is the flag-parsing refusal: an unknown option is never ignored.
usage_error() {
	printf 'install: error: %s\n' "$*" >&2
	printf "install: run 'bash install.sh --help' for usage\n" >&2
	exit 2
}

cleanup() {
	if [ -n "$STAGED" ] && [ -e "$STAGED" ]; then
		rm -f "$STAGED" 2>/dev/null || true
	fi
	if [ -n "$PARTIAL_UNIT" ] && [ -e "$PARTIAL_UNIT" ]; then
		rm -f "$PARTIAL_UNIT" 2>/dev/null || true
	fi
	if [ -n "$UNIT_SCRATCH" ] && [ -d "$UNIT_SCRATCH" ]; then
		rm -rf "$UNIT_SCRATCH" 2>/dev/null || true
	fi
	if [ -n "$TMPDIR_WORK" ] && [ -d "$TMPDIR_WORK" ]; then
		rm -rf "$TMPDIR_WORK" 2>/dev/null || true
	fi
}
trap cleanup EXIT

info() {
	printf 'install: %s\n' "$*"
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
				usage_error "--version requires the release version to install (e.g. --version 1.2.3)"
			fi
			VERSION="$2"
			shift 2
			;;
		--install-dir)
			if [ "$#" -lt 2 ]; then
				usage_error "--install-dir requires a directory"
			fi
			INSTALL_DIR="$2"
			shift 2
			;;
		--download-timeout)
			if [ "$#" -lt 2 ]; then
				usage_error "--download-timeout requires a number of seconds (e.g. --download-timeout 900)"
			fi
			case "$2" in
			'' | *[!0-9]*)
				usage_error "invalid --download-timeout: '$2' (expected a whole number of seconds)"
				;;
			esac
			if [ "$2" -le 0 ]; then
				usage_error "invalid --download-timeout: '$2' (must be greater than 0)"
			fi
			DOWNLOAD_TIMEOUT="$2"
			shift 2
			;;
		--dry-run)
			DRY_RUN=1
			shift
			;;
		--no-service)
			SERVICE=0
			shift
			;;
		--force)
			FORCE=1
			shift
			;;
		--no-path-hint)
			PATH_HINT=0
			shift
			;;
		*)
			usage_error "unknown option: $1"
			;;
		esac
	done
}

# resolve_version normalises the version in place: it strips a single leading
# `v` (so both `1.2.3` and `v1.2.3` mean the same release) and refuses anything
# that is not a version-shaped token, because the value is spliced into a URL
# and a file name.
resolve_version() {
	VERSION="${VERSION#v}"
	if [ -z "$VERSION" ]; then
		die "no release version given: pass --version <v> or set VERSION=<v> (this installer never guesses 'latest')"
	fi
	case "$VERSION" in
	[0-9]*) ;;
	*) die "invalid version: '$VERSION' (expected the bare release version, e.g. 1.2.3)" ;;
	esac
	case "$VERSION" in
	*[!0-9A-Za-z._-]*) die "invalid version: '$VERSION' (allowed characters: 0-9 A-Z a-z . _ -)" ;;
	esac
}

# detect_platform sets PLATFORM_OS and PLATFORM_ARCH, or aborts naming what was
# requested and what is supported.
detect_platform() {
	local raw_os raw_arch
	raw_os="$(uname -s)"
	raw_arch="$(uname -m)"

	case "$raw_os" in
	Linux) PLATFORM_OS="linux" ;;
	Darwin) PLATFORM_OS="darwin" ;;
	*) die "unsupported operating system: ${raw_os} (supported: linux, darwin — i.e. ${SUPPORTED_PLATFORMS})" ;;
	esac

	case "$raw_arch" in
	x86_64 | amd64) PLATFORM_ARCH="amd64" ;;
	aarch64 | arm64) PLATFORM_ARCH="arm64" ;;
	*) die "unsupported CPU architecture: ${raw_arch} (supported: x86_64/amd64, aarch64/arm64 — i.e. ${SUPPORTED_PLATFORMS})" ;;
	esac
}

build_urls() {
	RELEASE_URL="${RELEASE_BASE_URL}/v${VERSION}"
	ASSET_NAME="${PROG_NAME}_${VERSION}_${PLATFORM_OS}_${PLATFORM_ARCH}.tar.gz"
	CHECKSUMS_NAME="${PROG_NAME}_${VERSION}_checksums.txt"
	ASSET_URL="${RELEASE_URL}/${ASSET_NAME}"
	CHECKSUMS_URL="${RELEASE_URL}/${CHECKSUMS_NAME}"
}

# normalise_dir strips trailing slashes and redundant trailing `/.` components,
# so `/home/u/.local/bin/`, `/home/u/.local/bin/.` and `/home/u/.local/bin` are
# the same destination. The PATH check below is textual, so a non-normalised
# value would print the hint for a directory that is already on PATH. The root
# path is kept intact.
normalise_dir() {
	local dir="$1"

	while :; do
		case "$dir" in
		*/) dir="${dir%/}" ;;
		*/".") dir="${dir%/.}" ;;
		*) break ;;
		esac
	done
	if [ -z "$dir" ]; then
		dir="/"
	fi
	printf '%s\n' "$dir"
}

resolve_install_dir() {
	if [ -z "$INSTALL_DIR" ]; then
		if [ -z "${HOME:-}" ]; then
			die "HOME is not set: pass --install-dir <dir>"
		fi
		INSTALL_DIR="${HOME}/.local/bin"
	fi
	INSTALL_DIR="$(normalise_dir "$INSTALL_DIR")"
	TARGET="${INSTALL_DIR}/${PROG_NAME}"
}

# sha256_tool_name prints the NAME of the available SHA256 tool, never a command
# string with flags: `shasum` needs `-a 256`, which the caller passes directly.
# A bare name keeps every call site a quoted, ordinary invocation.
sha256_tool_name() {
	if command -v sha256sum >/dev/null 2>&1; then
		printf 'sha256sum'
		return 0
	fi
	if command -v shasum >/dev/null 2>&1; then
		printf 'shasum'
		return 0
	fi
	return 1
}

# sha256_of prints the lowercase hex SHA256 digest of one file. One
# implementation for the whole script: the tool is invoked directly, so a digest
# is computed the same way at every call site and nothing is re-split.
sha256_of() {
	local file="$1" tool=""

	tool="$(sha256_tool_name)" || return 1
	case "$tool" in
	sha256sum) sha256sum "$file" | awk '{print $1}' ;;
	shasum) shasum -a 256 "$file" | awk '{print $1}' ;;
	*) return 1 ;;
	esac
}

require_commands() {
	command -v curl >/dev/null 2>&1 || die "curl is required but was not found in PATH"
	command -v tar >/dev/null 2>&1 || die "tar is required but was not found in PATH"
	if ! sha256_tool_name >/dev/null; then
		die "a SHA256 tool is required: sha256sum (coreutils) or shasum (macOS)"
	fi
}

# require_writable_install_dir refuses early — before any download — when the
# destination cannot be written, instead of failing after the transfer. It never
# escalates: no sudo, no writes outside the user's own tree.
require_writable_install_dir() {
	local probe="$INSTALL_DIR"

	if [ -d "$INSTALL_DIR" ]; then
		if [ ! -w "$INSTALL_DIR" ]; then
			die "install directory is not writable: ${INSTALL_DIR} (fix its permissions or pass --install-dir <dir>; this installer never uses sudo)"
		fi
		return 0
	fi

	# The directory does not exist yet: the nearest existing ancestor decides
	# whether creating it is possible at all.
	while [ ! -d "$probe" ]; do
		local parent
		parent="$(dirname "$probe")"
		if [ "$parent" = "$probe" ]; then
			break
		fi
		probe="$parent"
	done
	if [ ! -d "$probe" ] || [ ! -w "$probe" ]; then
		die "install directory cannot be created: ${INSTALL_DIR} (nearest existing path ${probe} is not writable; pass --install-dir <dir>; this installer never uses sudo)"
	fi
}

# read_installed_version prints the version an already-installed binary reports,
# or nothing when it cannot be determined. The probe is HERMETIC: the child gets
# HOME and the XDG directories pointed at a scratch dir, so a binary that starts
# its server instead of answering `--version` cannot touch real state (RF18's
# database, the panel, the MCP port bookkeeping) before the watchdog stops it.
read_installed_version() {
	local bin="$1" scratch="$2"
	local out="$scratch/probe.out" pid="" ticks=0 version=""

	if [ ! -x "$bin" ]; then
		return 1
	fi

	(
		cd "$scratch" || exit 1
		# `exec` matters: without it the backgrounded subshell is the job, so the
		# watchdog would signal the wrapper and leave the binary itself running.
		exec env HOME="$scratch" XDG_DATA_HOME="$scratch/data" XDG_CONFIG_HOME="$scratch/config" \
			"$bin" --version
	) </dev/null >"$out" 2>/dev/null &
	pid=$!

	while kill -0 "$pid" 2>/dev/null; do
		if [ "$ticks" -ge "$PROBE_TIMEOUT_TICKS" ]; then
			kill -TERM "$pid" 2>/dev/null || true
			# A binary that ignores `--version` and starts its server must not outlive the
			# watchdog: it would keep holding the loopback port behind a successful install.
			# SIGTERM first, then SIGKILL for one that ignores it.
			sleep 0.2
			kill -KILL "$pid" 2>/dev/null || true
			wait "$pid" 2>/dev/null || true
			return 1
		fi
		sleep 0.1
		ticks=$((ticks + 1))
	done
	wait "$pid" 2>/dev/null || return 1

	version="$(grep -oE '[0-9]+(\.[0-9]+)+([-+][0-9A-Za-z.-]+)?' "$out" 2>/dev/null | head -n 1)" || version=""
	if [ -z "$version" ]; then
		return 1
	fi
	printf '%s\n' "$version"
}

# report_existing describes the destination before touching the network, and
# makes reinstalling the same version a successful no-op (idempotency). The no-op
# covers the BINARY only: the service step still runs, so an operator who first
# installed with --no-service gets the unit on the next run instead of a silent
# "nothing to do".
report_existing() {
	local scratch="" installed=""

	if [ ! -e "$TARGET" ] && [ ! -L "$TARGET" ]; then
		info "no binary installed at ${TARGET}"
		return 0
	fi

	scratch="$(mktemp -d "${TMPDIR:-/tmp}/${PROG_NAME}-probe.XXXXXX")" || die "could not create a temporary directory for the version probe"
	installed="$(read_installed_version "$TARGET" "$scratch")" || installed=""
	rm -rf "$scratch"

	if [ -n "$installed" ] && [ "$installed" = "$VERSION" ]; then
		info "${TARGET} is already version ${VERSION}; nothing to do"
		info "skipping the download: the binary is already at the requested version"
		BINARY_CURRENT=1
		return 0
	fi
	if [ -n "$installed" ]; then
		info "upgrading ${TARGET} from ${installed} to ${VERSION}"
		return 0
	fi
	info "${TARGET} exists but reports no readable version; installing ${VERSION} over it"
}

# download_failure_class names the layer that failed behind one curl exit code,
# so the refusal points the operator at the real cause. A single "no response /
# connection refused / timeout" message for every non-zero exit is worse than no
# message: it blames the network for a local write error and hides that a
# certificate was rejected.
download_failure_class() {
	local rc="$1" url="$2"

	case "$rc" in
	6 | 7) printf 'could not reach the release host: %s' "$url" ;;
	28) printf 'the transfer timed out after %ss: %s' "$DOWNLOAD_TIMEOUT" "$url" ;;
	23 | 26) printf 'could not write or read the temporary file: %s' "$url" ;;
	35 | 51 | 58 | 60) printf 'TLS certificate or handshake problem: %s' "$url" ;;
	18 | 56) printf 'the transfer was interrupted: %s' "$url" ;;
	*) printf 'curl failed with exit %s: %s' "$rc" "$url" ;;
	esac
}

# download_is_transient decides whether another attempt can help. A DNS/connect
# failure, a timeout and an interrupted transfer are worth retrying; a local
# write/read error, a TLS/certificate problem and an unknown exit code are not,
# so those are refused at once and the message says they were not retried instead
# of implying a retry that never happened.
download_is_transient() {
	case "$1" in
	6 | 7 | 18 | 28 | 56) return 0 ;;
	esac
	return 1
}

# download_status_is_transient says whether an HTTP status is worth another
# attempt. These are the classes curl's own --retry used to cover before the
# script owned the loop: a rate limit and the server-side 5xx family, which is
# what a release host answers during a rollout. Everything else (404 for a
# missing asset, 401/403 for a private release) is the operator's evidence and is
# reported at once instead of costing seconds of wait.
download_status_is_transient() {
	case "$1" in
	408 | 429 | 5[0-9][0-9]) return 0 ;;
	esac
	return 1
}

# download fetches one release file into the scratch directory and leaves the
# reason of a failure in DOWNLOAD_ERROR. Three things are deliberate:
#   - The retry loop is here, not in curl's --retry. One curl call per attempt is
#     what makes an attempt printable as it starts and the attempt count in the
#     refusal a fact; curl's internal retries are invisible and skip failures it
#     does not consider transient, so "after N retries" would be a guess.
#   - A non-zero exit is classified by curl's exit code (see
#     download_failure_class), and only a transient class is retried.
#   - An HTTP error status stays its own class and is NOT retried: the status the
#     server answered is the actionable evidence, and `--fail` is deliberately
#     absent because it would collapse every HTTP error into curl's exit 22 and
#     hide that status.
download() {
	local url="$1" out="$2" status="" rc=0 attempt=1 class=""
	local total=$((DOWNLOAD_RETRIES + 1))

	DOWNLOAD_ERROR=""
	while :; do
		info "attempt ${attempt}/${total} to ${url}"
		rc=0
		status="$(curl --silent --show-error --location \
			--connect-timeout "$CURL_CONNECT_TIMEOUT" \
			--max-time "$DOWNLOAD_TIMEOUT" \
			--write-out '%{http_code}' \
			--output "$out" "$url")" || rc=$?

		if [ "$rc" -eq 0 ]; then
			case "$status" in
			2[0-9][0-9]) return 0 ;;
			esac
			rm -f "$out" 2>/dev/null || true
			if [ -z "$status" ] || [ "$status" = "000" ]; then
				DOWNLOAD_ERROR="no response from ${url} (curl reported no HTTP status)"
				return 1
			fi
			# The baseline delegated this to curl's --retry, so dropping it would fail an
			# install on a rollout blip that used to succeed.
			if download_status_is_transient "$status"; then
				if [ "$attempt" -ge "$total" ]; then
					DOWNLOAD_ERROR="the server answered HTTP ${status} for ${url} (${attempt} of ${total} attempts made)"
					return 1
				fi
				attempt=$((attempt + 1))
				info "retrying in ${DOWNLOAD_RETRY_DELAY}s: attempt ${attempt}/${total} to ${url} (HTTP ${status})"
				sleep "$DOWNLOAD_RETRY_DELAY"
				continue
			fi
			DOWNLOAD_ERROR="the server answered HTTP ${status} for ${url} (not retried)"
			return 1
		fi

		rm -f "$out" 2>/dev/null || true
		class="$(download_failure_class "$rc" "$url")"
		if ! download_is_transient "$rc"; then
			DOWNLOAD_ERROR="${class} (curl exit ${rc}; not retried, this failure is not transient)"
			return 1
		fi
		if [ "$attempt" -ge "$total" ]; then
			DOWNLOAD_ERROR="${class} (curl exit ${rc}; ${attempt} of ${total} attempts made)"
			return 1
		fi
		attempt=$((attempt + 1))
		info "retrying in ${DOWNLOAD_RETRY_DELAY}s: attempt ${attempt}/${total} to ${url}"
		sleep "$DOWNLOAD_RETRY_DELAY"
	done
}

# expected_digest prints the digest lines the checksums file carries for the
# exact asset name (sha256sum format, optional `*` binary marker).
expected_digest() {
	local checksums="$1" asset="$2"
	awk -v asset="$asset" '{ name = $2; sub(/^\*/, "", name); if (name == asset) print $1 }' "$checksums"
}

# fetch_and_verify fills TMPDIR_WORK with the verified archive and leaves the
# extracted binary in VERIFIED_BINARY. Every failure here happens BEFORE the
# install directory is touched.
fetch_and_verify() {
	local checksums="$1" archive="$2" digests="" count=0 expected="" actual="" extract="" binary=""

	VERIFIED_BINARY=""

	info "fetching checksums: ${CHECKSUMS_URL}"
	if ! download "$CHECKSUMS_URL" "$checksums"; then
		die "could not download the checksums file: ${DOWNLOAD_ERROR} (refusing to install an unverified release)"
	fi
	if [ ! -s "$checksums" ]; then
		die "the checksums file is empty: ${CHECKSUMS_NAME} (refusing to install an unverified release)"
	fi

	digests="$(expected_digest "$checksums" "$ASSET_NAME")" || digests=""
	if [ -n "$digests" ]; then
		count="$(printf '%s\n' "$digests" | wc -l | tr -d ' ')"
	fi
	if [ "$count" -eq 0 ]; then
		die "the checksums file ${CHECKSUMS_NAME} has no entry for ${ASSET_NAME} (refusing to install an unverified release)"
	fi
	if [ "$count" -ne 1 ]; then
		die "the checksums file ${CHECKSUMS_NAME} carries ${count} entries for ${ASSET_NAME}; expected exactly one"
	fi

	expected="$(printf '%s' "$digests" | tr '[:upper:]' '[:lower:]')"
	case "$expected" in
	*[!0-9a-f]*)
		die "malformed checksum for ${ASSET_NAME}: '${expected}' is not hexadecimal"
		;;
	esac
	if [ "${#expected}" -ne 64 ]; then
		die "malformed checksum for ${ASSET_NAME}: '${expected}' is not a SHA256 digest"
	fi

	info "fetching asset: ${ASSET_URL}"
	if ! download "$ASSET_URL" "$archive"; then
		die "could not download the release asset: ${DOWNLOAD_ERROR} (refusing to install an unverified release)"
	fi

	actual="$(sha256_of "$archive")" || die "could not compute the SHA256 of the downloaded asset"
	actual="$(printf '%s' "$actual" | tr '[:upper:]' '[:lower:]')"
	if [ "$expected" != "$actual" ]; then
		die "checksum mismatch for ${ASSET_NAME}: expected ${expected}, got ${actual} (refusing to install a corrupted or tampered download)"
	fi
	info "checksum verified: ${actual}"

	extract="$TMPDIR_WORK/extract"
	mkdir -p "$extract" || die "could not create the extraction directory ${extract}"
	if ! tar -xzf "$archive" -C "$extract"; then
		die "the release asset could not be extracted: ${ASSET_NAME}"
	fi
	binary="$extract/${PROG_NAME}"
	if [ ! -f "$binary" ]; then
		die "the release asset ${ASSET_NAME} does not contain the '${PROG_NAME}' binary at its root (release contract broken: see the header of this script)"
	fi
	VERIFIED_BINARY="$binary"
}

# install_binary stages the verified binary INSIDE the destination directory and
# renames it into place: rename(2) is atomic, so a reader never sees a partial
# file and an interrupted run leaves the previous binary untouched.
install_binary() {
	local binary="$1"

	if [ ! -d "$INSTALL_DIR" ]; then
		info "creating install directory: ${INSTALL_DIR}"
		mkdir -p "$INSTALL_DIR" || die "could not create the install directory: ${INSTALL_DIR}"
	fi

	STAGED="${INSTALL_DIR}/.${PROG_NAME}.partial.$$"
	cp "$binary" "$STAGED" || die "could not write the staged binary: ${STAGED}"
	chmod 0755 "$STAGED" || die "could not make the staged binary executable: ${STAGED}"
	mv -f "$STAGED" "$TARGET" || die "could not move the staged binary into place: ${TARGET}"
	STAGED=""
}

# --- user-level service (Linux systemd --user, T2) --------------------------
#
# RF21 asks for a user-level service without root: on Linux that is a systemd
# USER unit under ${XDG_CONFIG_HOME:-$HOME/.config}. Nothing here ever touches
# /etc and nothing escalates privileges. The unit text below is the repository's
# scripts/crm-ai-business.service rendered with the resolved paths; it is inline
# because this script is downloaded and run on its own and scripts/
# install_test.sh asserts both are byte-identical for the default paths.

# config_home prints the XDG configuration base, normalised.
config_home() {
	local base="${XDG_CONFIG_HOME:-}"
	if [ -z "$base" ]; then
		base="${HOME}/.config"
	fi
	normalise_dir "$base"
}

# systemd_path rewrites a path under the user's home into systemd's `%h` form, so
# the unit never hardcodes a home path and keeps working if the home moves. A
# path outside the home stays absolute: %h means that home and nothing else, and
# rewriting an unrelated path would point the unit at the wrong file.
systemd_path() {
	local path="$1" home="${HOME%/}"

	if [ -n "$home" ]; then
		case "$path" in
		"${home}"/*)
			printf '%%h/%s\n' "${path#"${home}"/}"
			return 0
			;;
		esac
	fi
	printf '%s\n' "$path"
}

# unit_path_problem prints why systemd cannot carry a path verbatim, or nothing
# when it can: `%` is a specifier, `$` an environment reference, and whitespace or
# quotes split the value, so any of them would install a unit that starts the
# wrong command — or none. The service is best-effort, so the caller names the
# reason and skips the service instead of aborting the whole installation.
unit_path_problem() {
	local label="$1" path="$2"

	case "$path" in
	*[[:space:]]*)
		printf 'the %s path %s contains whitespace' "$label" "$path"
		;;
	*\"* | *\'* | *'$'* | *%* | *\\*)
		printf 'the %s path %s contains a character systemd expands or splits (double quote, single quote, dollar, percent or backslash)' "$label" "$path"
		;;
	esac
}

# resolve_service_paths computes the unit and environment-file locations. On
# macOS there is no systemd, so nothing is resolved (the launchd unit is T3).
resolve_service_paths() {
	local config="" problem=""

	if [ "$SERVICE" -eq 0 ] || [ "$PLATFORM_OS" != "linux" ]; then
		return 0
	fi
	if [ -z "${HOME:-}" ]; then
		die "HOME is not set: the user service derives the unit and environment paths from it (pass --no-service to install the binary only)"
	fi

	config="$(config_home)"
	UNIT_DIR="${config}/systemd/user"
	UNIT_PATH="${UNIT_DIR}/${UNIT_NAME}"
	ENV_DIR="${config}/${PROG_NAME}"
	ENV_PATH="${ENV_DIR}/env"

	# A destination systemd cannot carry verbatim is a skipped service, never a
	# failed installation: the reason is recorded for the warning and nothing is
	# resolved, so nothing is written.
	problem="$(unit_path_problem "ExecStart" "$TARGET")"
	if [ -z "$problem" ]; then
		problem="$(unit_path_problem "environment file" "$ENV_PATH")"
	fi
	if [ -n "$problem" ]; then
		SERVICE_SKIP_REASON="$problem"
		return 0
	fi
	UNIT_EXEC_START="$(systemd_path "$TARGET")"
	UNIT_ENV_FILE="$(systemd_path "$ENV_PATH")"
}

# render_unit prints the unit. Keep it byte-identical to
# scripts/crm-ai-business.service rendered with the default paths: the test suite
# diffs the two so the embedded copy cannot drift from the versioned template.
render_unit() {
	cat <<EOF
# User-level systemd unit for the CRM-AI-Business MCP server (F6 T2,
# odd/tasks/install-release.md · S5). Versioned template of record:
# scripts/install.sh renders these same lines with the paths it resolved, so this
# file IS the unit a default install writes — scripts/install_test.sh asserts the
# two are byte-identical, which is what keeps the embedded copy from drifting.
#
# Install it without root (systemd --user, never /etc):
#   install -D -m 0644 crm-ai-business.service ~/.config/systemd/user/crm-ai-business.service
#   systemctl --user daemon-reload
#   systemctl --user enable --now crm-ai-business.service
#   loginctl enable-linger "\$USER"   # survive logout: the host serves without a session
#
# ExecStart and EnvironmentFile below are the DEFAULT paths (no --install-dir, no
# XDG_CONFIG_HOME); install.sh rewrites both lines when the operator chose other
# directories. \`%h\` is the home as systemd resolves it, so the unit keeps working
# if the home moves and never hardcodes a home path.
#
# Why these directives:
#   Restart=on-failure  the product is fail-closed on invalid or missing config, so
#                       a refusal to start is an exit to retry, not a silent one.
#   RestartSec=5        bounded retry: one attempt every five seconds, never a hot
#                       loop, and journalctl shows a readable cadence.
#   EnvironmentFile     the only place the operator sets MCP_DB_PATH, MCP_PORT,
#                       PANEL_PORT, MCP_SCHEDULER_TICK and
#                       MCP_REGISTRATION_RATE_LIMIT. It carries no secrets: the
#                       product reads none from its environment.
#   After=network.target  a courtesy for DNS-less boots; both listeners are
#                       loopback-only (127.0.0.1:3001 MCP, :3002 panel).
#   WantedBy=default.target  the user-instance target; multi-user.target belongs to
#                       system units and would leave the unit never started.

[Unit]
Description=CRM-AI-Business MCP server
Documentation=https://github.com/egkike/crm-ai-business
After=network.target

[Service]
Type=simple
ExecStart=${UNIT_EXEC_START}
EnvironmentFile=${UNIT_ENV_FILE}
Restart=on-failure
RestartSec=5

[Install]
WantedBy=default.target
EOF
}

# env_template prints the environment file the installer creates when none
# exists. Every assignment is commented out on purpose: the product already runs
# with these defaults, and an uncommented value it cannot parse makes it refuse to
# start (fail-closed configuration). The DB path is the XDG default the binary
# computes, written out so the operator sees where the data lives.
env_template() {
	local data_home="${XDG_DATA_HOME:-${HOME}/.local/share}"

	cat <<EOF
# Environment for the ${PROG_NAME} user service (F6 T2). Read by systemd when
# the unit starts: run 'systemctl --user restart ${UNIT_NAME}' after a change.
#
# Written ONCE, mode 600, by install.sh: it is never overwritten, so your values
# survive every upgrade. Every line below is commented out on purpose — the
# product already uses these defaults, and an unparseable value makes it refuse
# to start (fail-closed configuration).
#
# MCP_DB_PATH=${data_home}/${PROG_NAME}/crm.db
# MCP_PORT=3001
# PANEL_PORT=3002
# MCP_SCHEDULER_TICK=60s
# MCP_REGISTRATION_RATE_LIMIT=10
EOF
}

# rendered_unit_is_installed reports whether the unit on disk is byte-identical to
# what this run would write. cmp reads the render from stdin, so the comparison
# costs no temporary file (dry-run must create nothing).
rendered_unit_is_installed() {
	render_unit | cmp -s - "$UNIT_PATH"
}

# unit_state_label describes the unit for the dry-run plan.
unit_state_label() {
	if [ ! -e "$UNIT_PATH" ]; then
		printf 'absent: would be written'
		return 0
	fi
	if rendered_unit_is_installed; then
		printf 'already current: would be left untouched'
		return 0
	fi
	if [ "$FORCE" -eq 1 ]; then
		printf 'differs: would be replaced (--force)'
		return 0
	fi
	printf 'differs: a real run would refuse without --force'
}

# verify_rendered_unit validates the candidate with systemd-analyze when the tool
# exists; a host without it is not a failure (the unit is still the template this
# repository ships). A rejected unit is never installed nor enabled: writing a unit
# systemd refuses would leave a service that cannot start.
verify_rendered_unit() {
	local candidate="$1" diagnostics=""

	if ! command -v systemd-analyze >/dev/null 2>&1; then
		info "systemd-analyze is not available: skipping the unit validation"
		return 0
	fi
	if diagnostics="$(systemd-analyze verify "$candidate" 2>&1)"; then
		info "unit validated with systemd-analyze verify"
		return 0
	fi
	die "systemd-analyze verify rejected the rendered unit; nothing was written (diagnostics: ${diagnostics:-none reported})"
}

# write_unit renders, validates and installs the unit atomically: the candidate
# lands in a scratch directory, is verified there, and reaches the unit directory
# through rename(2), so a failure never leaves a half-written unit behind.
write_unit() {
	local candidate=""

	# Render and validate in a scratch directory FIRST: a unit systemd rejects must
	# not even create its directory, so the refusal leaves no trace of the service.
	UNIT_SCRATCH="$(mktemp -d "${TMPDIR:-/tmp}/${PROG_NAME}-unit.XXXXXX")" || die "could not create a temporary directory for the unit"
	candidate="${UNIT_SCRATCH}/${UNIT_NAME}"
	if ! render_unit >"$candidate"; then
		die "could not render the unit"
	fi
	verify_rendered_unit "$candidate"

	if [ ! -d "$UNIT_DIR" ]; then
		info "creating the unit directory: ${UNIT_DIR}"
		mkdir -p "$UNIT_DIR" || die "could not create the unit directory: ${UNIT_DIR}"
	fi

	PARTIAL_UNIT="${UNIT_DIR}/.${UNIT_NAME}.partial.$$"
	cp "$candidate" "$PARTIAL_UNIT" || die "could not write the staged unit: ${PARTIAL_UNIT}"
	chmod 0644 "$PARTIAL_UNIT" || die "could not set mode 644 on the staged unit: ${PARTIAL_UNIT}"
	mv -f "$PARTIAL_UNIT" "$UNIT_PATH" || die "could not move the staged unit into place: ${UNIT_PATH}"
	PARTIAL_UNIT=""
	rm -rf "$UNIT_SCRATCH"
	UNIT_SCRATCH=""
	info "wrote the unit: ${UNIT_PATH}"
}

# ensure_env_template creates the environment file with mode 600 ONLY when it is
# missing. An existing file is the operator's: it is never touched, never
# rewritten and its mode is left as it is.
ensure_env_template() {
	if [ -e "$ENV_PATH" ]; then
		info "environment file already exists, leaving it untouched: ${ENV_PATH}"
		return 0
	fi
	if [ ! -d "$ENV_DIR" ]; then
		info "creating the configuration directory: ${ENV_DIR}"
		mkdir -p "$ENV_DIR" || die "could not create the configuration directory: ${ENV_DIR}"
	fi
	# `umask 077` before the redirect: the file is never readable by others, not
	# even for the instant between creation and a later chmod.
	if ! (umask 077 && env_template >"$ENV_PATH"); then
		die "could not write the environment file: ${ENV_PATH}"
	fi
	chmod 0600 "$ENV_PATH" || die "could not set mode 600 on the environment file: ${ENV_PATH}"
	info "created the environment file with mode 600 (template only: the product's defaults apply): ${ENV_PATH}"
}

# systemctl_user runs one user-scoped systemctl call and refuses when it fails:
# the unit is on disk at that point, so the operator needs to know the service did
# not come up — and how to look.
systemctl_user() {
	info "running: systemctl --user $*"
	if ! systemctl --user "$@"; then
		die "systemctl --user $* failed: the unit is installed at ${UNIT_PATH} but the service is not confirmed running (inspect 'systemctl --user status ${UNIT_NAME}' and 'journalctl --user -u ${UNIT_NAME}')"
	fi
}

# enable_linger keeps the user instance (and so the service) alive after logout.
# Without it the service stops when the operator's last session ends, so the host
# would answer only while somebody is logged in. A host without logind, or a
# refusal from it, is reported with the exact command to run instead of silently
# leaving a service that dies at logout.
enable_linger() {
	local user="${USER:-}"

	if [ -z "$user" ]; then
		user="$(id -un 2>/dev/null)" || user=""
	fi
	if [ -z "$user" ]; then
		info "warning: could not resolve the current user; enable lingering by hand: loginctl enable-linger <user>"
		return 0
	fi
	if ! command -v loginctl >/dev/null 2>&1; then
		info "warning: loginctl was not found, so the service stops when you log out; on a host with logind run: loginctl enable-linger ${user}"
		return 0
	fi
	info "running: loginctl enable-linger ${user}"
	if ! loginctl enable-linger "$user"; then
		info "warning: loginctl enable-linger ${user} failed, so the service stops when you log out; re-run it as ${user} to keep it serving without a session"
	fi
}

install_systemd_user_service() {
	local unit_state="absent"

	info "user-level systemd service (no root): ${UNIT_PATH}"

	# The availability check comes FIRST, before any write, so a host without a
	# systemd user manager leaves nothing behind under ${UNIT_DIR}. The service is
	# best-effort: the binary is already installed and the run still exits 0.
	if ! command -v systemctl >/dev/null 2>&1; then
		info "warning: service skipped: systemctl was not found in PATH, so this host has no systemd user session manager to enable the unit. The binary at ${TARGET} is installed and nothing was written to ${UNIT_DIR}; re-run with --no-service to skip the service explicitly."
		return 0
	fi

	if [ -e "$UNIT_PATH" ]; then
		if rendered_unit_is_installed; then
			unit_state="current"
			info "unit already installed and identical, leaving it untouched: ${UNIT_PATH}"
		else
			unit_state="different"
		fi
	fi
	if [ "$unit_state" = "different" ]; then
		if [ "$FORCE" -eq 0 ]; then
			die "a different unit already exists at ${UNIT_PATH}: refusing to overwrite it (the binary at ${TARGET} is installed). Re-run with --force to replace the unit; the environment file is never replaced."
		fi
		info "replacing the existing unit at ${UNIT_PATH} (--force)"
	fi
	if [ "$unit_state" != "current" ]; then
		write_unit
	fi

	ensure_env_template
	systemctl_user daemon-reload
	systemctl_user enable --now "$UNIT_NAME"
	enable_linger
}

# install_service is the single dispatch point: the macOS launchd unit belongs to
# T3, so this run says what it did not do instead of pretending.
install_service() {
	if [ "$SERVICE" -eq 0 ]; then
		info "service: skipped (--no-service): no unit was written and nothing was enabled"
		return 0
	fi
	if [ -n "$SERVICE_SKIP_REASON" ]; then
		info "warning: service skipped: ${SERVICE_SKIP_REASON}. The binary at ${TARGET} is installed and this run exits 0; install into a plain path or re-run with --no-service to skip the service explicitly."
		return 0
	fi
	case "$PLATFORM_OS" in
	linux) install_systemd_user_service ;;
	*)
		info "service: not managed on ${PLATFORM_OS} by this installer yet (the launchd unit lands with T3); start ${TARGET} yourself or install your own unit"
		;;
	esac
}

path_hint() {
	case ":${PATH}:" in
	*":${INSTALL_DIR}:"*)
		info "${INSTALL_DIR} is already on your PATH"
		return 0
		;;
	esac
	cat <<EOF
install: ${INSTALL_DIR} is not on your PATH. Add it to your shell's rc file, e.g.:
         echo 'export PATH="${INSTALL_DIR}:\$PATH"' >> ~/.bashrc
EOF
}

report_installed() {
	if [ "$BINARY_CURRENT" -eq 1 ]; then
		info "binary already at ${VERSION}: nothing was downloaded and nothing was rewritten"
	else
		info "installed ${VERSION} at ${TARGET} (${PLATFORM_OS}/${PLATFORM_ARCH})"
	fi
	if [ "$PATH_HINT" -eq 1 ]; then
		path_hint
	fi
	info "next (not run by this installer): create the Owner with \`${PROG_NAME} setup --create-owner\` and set the business timezone with \`${PROG_NAME} setup --timezone\`"
}

# report_dry_run prints every action with its destination and performs none of
# them: nothing is downloaded, no temporary directory is created and nothing is
# written anywhere.
report_dry_run() {
	local state="absent" digest_tool="none"
	digest_tool="$(sha256_tool_name)" || digest_tool="none"
	if [ -e "$TARGET" ]; then
		state="present"
	fi
	if [ -d "$INSTALL_DIR" ]; then
		if [ -w "$INSTALL_DIR" ]; then
			state="${state}, directory writable"
		else
			state="${state}, directory NOT writable (a real run would refuse)"
		fi
	else
		state="${state}, directory would be created"
	fi

	info "dry-run: nothing is downloaded and nothing is written"
	info "  version:        ${VERSION}"
	info "  platform:       ${PLATFORM_OS}/${PLATFORM_ARCH}"
	info "  destination:    ${TARGET} (${state})"
	info "  checksums url:  ${CHECKSUMS_URL}"
	info "  asset url:      ${ASSET_URL}"
	info "  network bounds: ${DOWNLOAD_TIMEOUT}s per attempt, up to $((DOWNLOAD_RETRIES + 1)) attempts"
	info "  would: download ${CHECKSUMS_NAME} and ${ASSET_NAME} into a temporary directory"
	info "  would: verify the SHA256 of ${ASSET_NAME} with ${digest_tool} and abort on any mismatch"
	info "  would: extract the archive and check that the '${PROG_NAME}' binary is at its root"
	if [ -e "$TARGET" ]; then
		info "  would: probe the installed binary for its version and become a no-op if it is already ${VERSION}"
	fi
	info "  would: install atomically to ${TARGET}"
	if [ "$PATH_HINT" -eq 1 ]; then
		info "  would: print PATH instructions for ${INSTALL_DIR}"
	fi
	report_service_dry_run
}

# report_service_dry_run prints the service plan without touching anything: no
# unit rendered to disk, no systemctl, no loginctl, no temporary directory.
report_service_dry_run() {
	local env_state="would be created with mode 600" systemctl_state="not found: a real run would skip the service and exit 0"

	if [ "$SERVICE" -eq 0 ]; then
		info "  service:        skipped (--no-service): no unit and no environment file"
		return 0
	fi
	if [ "$PLATFORM_OS" != "linux" ]; then
		info "  service:        not managed on ${PLATFORM_OS} by this installer yet (the launchd unit lands with T3)"
		return 0
	fi
	if [ -n "$SERVICE_SKIP_REASON" ]; then
		info "  service:        skipped: ${SERVICE_SKIP_REASON} (a real run installs the binary and exits 0)"
		return 0
	fi

	if [ -e "$ENV_PATH" ]; then
		env_state="exists: would be left untouched"
	fi
	if command -v systemctl >/dev/null 2>&1; then
		systemctl_state="found"
	fi

	info "  service:        user-level systemd (no root)"
	info "  unit:           ${UNIT_PATH} ($(unit_state_label))"
	info "  environment:    ${ENV_PATH} (${env_state})"
	info "  systemctl:      ${systemctl_state}"
	info "  would: validate the unit with systemd-analyze verify when available"
	info "  would: run systemctl --user daemon-reload"
	info "  would: run systemctl --user enable --now ${UNIT_NAME}"
	info "  would: run loginctl enable-linger <user>, so the service survives logout"
}

main() {
	parse_args "$@"
	resolve_version
	detect_platform
	build_urls
	resolve_install_dir
	resolve_service_paths

	if [ "$DRY_RUN" -eq 1 ]; then
		report_dry_run
		exit 0
	fi

	require_commands
	require_writable_install_dir
	report_existing

	if [ "$BINARY_CURRENT" -eq 0 ]; then
		TMPDIR_WORK="$(mktemp -d "${TMPDIR:-/tmp}/${PROG_NAME}-install.XXXXXX")" || die "could not create a temporary directory"

		fetch_and_verify "${TMPDIR_WORK}/${CHECKSUMS_NAME}" "${TMPDIR_WORK}/${ASSET_NAME}"
		install_binary "$VERIFIED_BINARY"
	fi

	install_service
	report_installed
}

main "$@"
