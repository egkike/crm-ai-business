#!/usr/bin/env bash
#
# crm-ai-business installer — base unit (F6 T1, odd/tasks/install-release.md).
#
# It downloads ONE pinned release of the product, verifies it against that
# release's SHA256 checksums and installs the binary. Nothing else: the
# user-level service (T2/T3), the interactive wizard (T4), the optional Hermes
# skill step (T5) and the uninstall (T6) live in later units of this phase, and
# the installer NEVER runs the two manual bootstrap steps of S11
# (`crm-ai-business setup --create-owner` and `setup --timezone`).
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
# Per-attempt transfer ceiling; --download-timeout overrides it per run.
DOWNLOAD_TIMEOUT="${DEFAULT_DOWNLOAD_TIMEOUT}"

usage() {
	cat <<EOF
${PROG_NAME} installer

Downloads one pinned release of ${PROG_NAME}, verifies its SHA256 checksum and
installs the binary. It never uses sudo and never guesses a version.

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
  --dry-run           print every action and its destination; downloads and
                      writes nothing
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
# makes reinstalling the same version a successful no-op (idempotency).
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
		info "reinstall the same version is a no-op"
		exit 0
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
	info "installed ${VERSION} at ${TARGET} (${PLATFORM_OS}/${PLATFORM_ARCH})"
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
}

main() {
	parse_args "$@"
	resolve_version
	detect_platform
	build_urls
	resolve_install_dir

	if [ "$DRY_RUN" -eq 1 ]; then
		report_dry_run
		exit 0
	fi

	require_commands
	require_writable_install_dir
	report_existing

	TMPDIR_WORK="$(mktemp -d "${TMPDIR:-/tmp}/${PROG_NAME}-install.XXXXXX")" || die "could not create a temporary directory"

	fetch_and_verify "${TMPDIR_WORK}/${CHECKSUMS_NAME}" "${TMPDIR_WORK}/${ASSET_NAME}"
	install_binary "$VERIFIED_BINARY"
	report_installed
}

main "$@"
