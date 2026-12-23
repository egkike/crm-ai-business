#!/usr/bin/env bash
#
# Offline test suite for scripts/install.sh (F6 T1/T2/T3, odd/tasks/install-release.md).
#
# No network and no release server: `curl` and `uname` are stubs placed first on
# PATH for every case, so the suite exercises the installer's real control flow
# (version gate, platform detection, checksum gate, atomic install, dry-run)
# against fixtures built at runtime in a sandbox. The user-level service is
# exercised the same way, on both platforms it targets: `systemctl`, `loginctl`,
# `systemd-analyze` (Linux, T2) and `launchctl` (macOS, T3) are stubs that log their
# arguments, so the suite asserts what the installer ASKED FOR (unit written,
# daemon-reload, enable --now, linger, plist rendered, bootstrap) without a systemd
# session or a launchd domain — and the degradation cases run with a private PATH
# that carries no service tool at all, which is the only way to prove those paths:
# `command -v systemctl` searches every PATH entry, so merely dropping the stub
# would still find the host's real binary (and a macOS host's real launchctl).
#
# Usage: bash scripts/install_test.sh
# Exit 0 only when every case passes. Each case prints one line:
#   ok - <case name>     /     FAIL - <case name>     /     skip - <case name> (<why>)
# and a failure prints the observed status and output indented below it. A case whose
# proof needs a TEST tool this host lacks (`script` for the pty cases) prints `skip - `
# and is counted as skipped, never as a failure: a missing test tool says nothing about
# the installer.
#
# It must run under bash 3.2 (macOS ships that), so no bash-4 features here.

# shellcheck disable=SC2329 # every case and assert is dispatched by name from run_case

set -uo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
INSTALLER="${ROOT}/scripts/install.sh"

# The version every case installs; it is also what the fixture binary reports.
VERSION_UNDER_TEST="1.0.0"

# Release asset names derived from VERSION_UNDER_TEST, so the naming contract has
# exactly one source: the version. `_checksums_name` is declared before the
# function that reads it, and `asset_name` builds the OS/ARCH half on demand.
_checksums_name="crm-ai-business_${VERSION_UNDER_TEST}_checksums.txt"

asset_name() {
	printf 'crm-ai-business_%s_%s_%s.tar.gz\n' "${VERSION_UNDER_TEST}" "$1" "$2"
}

# The accepted download ceiling is a single constant in the installer; the tests
# read it from there instead of repeating the literal, so the guard, --help and
# the expectation cannot drift apart (R2-001, review-bbb4cb837e1ba1fb).
max_download_timeout() {
	sed -n 's/^readonly MAX_DOWNLOAD_TIMEOUT=\([0-9][0-9]*\).*$/\1/p' "$INSTALLER" | head -n 1
}

WORK=""
STUBS=""
FIXTURES=""
# A PATH that holds only the tools the installer needs and NO service tool
# (systemctl, loginctl, systemd-analyze, launchctl): used by the degradation cases,
# where the host's real binaries must not be reachable.
NO_SERVICE_TOOLS_PATH=""

CASE_INDEX=0
CASE_NAME=""
TESTS_PASSED=0
TESTS_FAILED=0
# Cases that could not run because this host lacks a TEST tool (a usable `script`,
# `setsid`): they are counted and named, never turned into a failure — a missing
# test tool says nothing about the installer.
TESTS_SKIPPED=0

# Per-case state, set by run_case and the case body.
SANDBOX=""
CURL_LOG=""
CURL_ARGS_LOG=""
SERVICE_LOG=""
STUB_DIR=""
HERMETIC_PATH=0
FAKE_SYSTEMCTL_EXIT=""
# Fails only `systemctl --user restart`: the knob that leaves daemon-reload, the state
# probes and enable --now working, so the upgrade-restart failure is reachable on its own.
FAKE_SYSTEMCTL_RESTART_EXIT=""
# What the systemd stub reports from is-enabled/is-active: `enabled`/`active` by
# default (a serving service), overridable per case to represent a unit the operator
# stopped on purpose or disabled.
SERVICE_ENABLED_STATE="enabled"
SERVICE_ACTIVE_STATE="active"
FAKE_LOGINCTL_EXIT=""
FAKE_SYSTEMD_ANALYZE_EXIT=""
FAKE_LAUNCHCTL_BOOTSTRAP_EXIT=""
FAKE_LAUNCHCTL_BOOTSTRAP_ONCE_EXIT=""
FAKE_LAUNCHCTL_LOAD_EXIT=""
XDG_CONFIG_FOR_TEST=""
FIXDIR=""
SET_OS="Linux"
SET_ARCH="x86_64"
PATH_EXTRA=""
TRANSPORT_FAIL=""
CURL_EXIT=""
OUT=""
STATUS=0

cleanup() {
	if [ -n "$WORK" ] && [ -d "$WORK" ]; then
		chmod -R u+rwX "$WORK" 2>/dev/null || true
		rm -rf "$WORK" 2>/dev/null || true
	fi
}
trap cleanup EXIT

fail_msg() {
	printf '      %s\n' "$*" >&2
}

show_output() {
	printf '%s\n' "$OUT" | sed 's/^/      | /' >&2
}

assert_status_zero() {
	if [ "$STATUS" -ne 0 ]; then
		fail_msg "expected exit 0, got ${STATUS}; output:"
		show_output
		return 1
	fi
	return 0
}

assert_status_nonzero() {
	if [ "$STATUS" -eq 0 ]; then
		fail_msg "expected a non-zero exit, got 0; output:"
		show_output
		return 1
	fi
	return 0
}

assert_output_contains() {
	local needle="$1"
	case "$OUT" in
	*"$needle"*) return 0 ;;
	esac
	fail_msg "expected the output to contain '${needle}'; got:"
	show_output
	return 1
}

assert_output_not_contains() {
	local needle="$1"
	case "$OUT" in
	*"$needle"*)
		fail_msg "expected the output NOT to contain '${needle}'; got:"
		show_output
		return 1
		;;
	esac
	return 0
}

assert_dir_empty() {
	local dir="$1" entries=""
	if [ ! -d "$dir" ]; then
		fail_msg "expected ${dir} to exist and be empty, but it does not exist"
		return 1
	fi
	entries="$(ls -A "$dir" 2>/dev/null)"
	if [ -n "$entries" ]; then
		fail_msg "expected ${dir} to stay empty; found:"
		printf '%s\n' "$entries" | sed 's/^/      | /' >&2
		return 1
	fi
	return 0
}

assert_path_absent() {
	if [ -e "$1" ]; then
		fail_msg "expected ${1} not to exist"
		return 1
	fi
	return 0
}

# assert_path_present is the counterpart: T5's step must prove the file appeared.
assert_path_present() {
	if [ ! -e "$1" ]; then
		fail_msg "expected $1 to exist"
		return 1
	fi
}

assert_no_download() {
	if [ -s "$CURL_LOG" ]; then
		fail_msg "expected no download; curl was asked for:"
		sed 's/^/      | /' "$CURL_LOG" >&2
		return 1
	fi
	return 0
}

assert_file_contains() {
	local file="$1" needle="$2"
	if [ ! -f "$file" ]; then
		fail_msg "expected the file ${file} to exist"
		return 1
	fi
	if ! grep -Fq -- "$needle" "$file"; then
		fail_msg "expected ${file} to contain '${needle}'; it holds:"
		sed 's/^/      | /' "$file" >&2
		return 1
	fi
	return 0
}

# file_mode prints the permission bits of a file in octal, with whichever stat
# the host provides (coreutils `-c`, BSD/macOS `-f`).
file_mode() {
	if stat -c '%a' "$1" >/dev/null 2>&1; then
		stat -c '%a' "$1"
		return 0
	fi
	stat -f '%Lp' "$1"
}

assert_file_mode() {
	local file="$1" expected="$2" mode=""
	if [ ! -f "$file" ]; then
		fail_msg "expected the file ${file} to exist"
		return 1
	fi
	mode="$(file_mode "$file")"
	if [ "$mode" != "$expected" ]; then
		fail_msg "expected mode ${expected} on ${file}, got ${mode}"
		return 1
	fi
	return 0
}

# assert_env_template_is_commented pins the env file contract: it carries the
# variables as COMMENTS only. A live assignment the operator did not write would
# silently override a default and could refuse to start the product.
assert_env_template_is_commented() {
	local file="$1" live=""
	if [ ! -f "$file" ]; then
		fail_msg "expected the environment file ${file} to exist"
		return 1
	fi
	live="$(grep -Ev '^[[:space:]]*(#|$)' "$file" 2>/dev/null || true)"
	if [ -n "$live" ]; then
		fail_msg "expected every line of ${file} to be a comment or blank; found:"
		printf '%s\n' "$live" | sed 's/^/      | /' >&2
		return 1
	fi
	return 0
}

assert_service_log_contains() {
	local needle="$1"
	if [ ! -f "$SERVICE_LOG" ]; then
		fail_msg "expected a service command containing '${needle}', but systemctl/loginctl were never called"
		return 1
	fi
	if ! grep -Fq -- "$needle" "$SERVICE_LOG"; then
		fail_msg "expected the service log to contain '${needle}'; it holds:"
		sed 's/^/      | /' "$SERVICE_LOG" >&2
		return 1
	fi
	return 0
}

assert_service_log_not_contains() {
	local needle="$1"
	if [ ! -f "$SERVICE_LOG" ]; then
		return 0
	fi
	if grep -Fq -- "$needle" "$SERVICE_LOG"; then
		fail_msg "expected the service log NOT to contain '${needle}'; it holds:"
		sed 's/^/      | /' "$SERVICE_LOG" >&2
		return 1
	fi
	return 0
}

assert_service_not_invoked() {
	if [ -s "$SERVICE_LOG" ]; then
		fail_msg "expected no systemctl/loginctl/systemd-analyze call; the log holds:"
		sed 's/^/      | /' "$SERVICE_LOG" >&2
		return 1
	fi
	return 0
}

# skip_case is the SKIP pattern the uninstaller suite uses: a case whose proof needs
# a test tool this host does not have stops here, prints one `skip - <name>` line and
# the suite stays green. A missing tool is never a defect of the product.
skip_case() {
	TESTS_SKIPPED=$((TESTS_SKIPPED + 1))
	printf 'skip - %s (%s)\n' "$CASE_NAME" "$1"
	return 0
}

# download_count prints how many URLs the stub served (0 when it never ran).
download_count() {
	if [ ! -f "$CURL_LOG" ]; then
		printf '0\n'
		return 0
	fi
	wc -l <"$CURL_LOG" | tr -d ' '
}

# sha256_of prints the lowercase hex digest of a file with whichever tool the
# host provides. Fixtures need their own digests; the tool is invoked directly
# (coreutils `sha256sum`, or macOS `shasum -a 256`), never through a command
# string that would have to be re-split.
sha256_of() {
	if command -v sha256sum >/dev/null 2>&1; then
		sha256sum "$1" | awk '{print $1}'
		return 0
	fi
	if command -v shasum >/dev/null 2>&1; then
		shasum -a 256 "$1" | awk '{print $1}'
		return 0
	fi
	fail_msg "no SHA256 tool on this host: sha256sum (coreutils) or shasum (macOS)"
	return 1
}

write_stubs() {
	mkdir -p "$STUBS"

	# curl stub: maps the URL's last path segment to a fixture file and answers a
	# 2xx status through --write-out, the way the real curl does for a completed
	# transfer. A missing fixture answers 404 with exit 0 (the installer does not
	# pass --fail, so an HTTP error is NOT a curl error). Two knobs simulate a
	# transport failure: FAKE_CURL_EXIT injects one concrete curl exit code, and
	# FAKE_CURL_TRANSPORT_FAIL is the shorthand for a server that never answers
	# (exit 7). FAKE_CURL_EXIT wins when both are set.
	cat >"$STUBS/curl" <<'STUB'
#!/usr/bin/env bash
set -uo pipefail
if [ -n "${FAKE_CURL_ARGS_LOG:-}" ]; then
	printf '%s\n' "$*" >>"$FAKE_CURL_ARGS_LOG"
fi
out=""
url=""
write_out=""
while [ "$#" -gt 0 ]; do
	case "$1" in
	--output | -o)
		out="$2"
		shift 2
		;;
	--write-out | -w)
		write_out="$2"
		shift 2
		;;
	--connect-timeout | --max-time | --retry | --retry-delay | --retry-max-time)
		shift 2
		;;
	--fail | --silent | --show-error | --location | -f | -s | -S | -L)
		shift
		;;
	*)
		url="$1"
		shift
		;;
	esac
done
if [ -n "${FAKE_CURL_LOG:-}" ]; then
	printf '%s\n' "$url" >>"$FAKE_CURL_LOG"
fi
if [ -n "${FAKE_CURL_EXIT:-}" ]; then
	printf 'curl: (%s) simulated failure\n' "$FAKE_CURL_EXIT" >&2
	exit "$FAKE_CURL_EXIT"
fi
if [ -n "${FAKE_CURL_TRANSPORT_FAIL:-}" ]; then
	printf 'curl: (7) Failed to connect to the release host\n' >&2
	exit 7
fi
if [ -n "${FAKE_CURL_STATUS:-}" ]; then
	if [ -n "$write_out" ]; then printf '%s' "$FAKE_CURL_STATUS"; fi
	printf 'curl: (22) The requested URL returned error: %s\n' "$FAKE_CURL_STATUS" >&2
	exit 0
fi
fixture="${FAKE_FIXTURE_DIR:-}/${url##*/}"
if [ -z "$out" ] || [ ! -f "$fixture" ]; then
	printf 'curl: (22) The requested URL returned error: 404\n' >&2
	if [ -n "$write_out" ]; then printf '404'; fi
	exit 0
fi
cp "$fixture" "$out"
if [ -n "$write_out" ]; then printf '200'; fi
exit 0
STUB

	# uname stub: the platform of the case, not the platform of the host.
	cat >"$STUBS/uname" <<'STUB'
#!/usr/bin/env bash
set -uo pipefail
case "${1:-}" in
-s) printf '%s\n' "${FAKE_UNAME_S:-Linux}" ;;
-m) printf '%s\n' "${FAKE_UNAME_M:-x86_64}" ;;
*) printf '%s %s\n' "${FAKE_UNAME_S:-Linux}" "${FAKE_UNAME_M:-x86_64}" ;;
esac
STUB

	# systemd stubs: they record what the installer ASKED for and answer success,
	# so the suite asserts the invocation (daemon-reload, enable --now, linger,
	# verify) without a user session. The exit knobs simulate a refusing systemd.
	# Two names per knob, on purpose: a CASE sets the case-facing SERVICE_*_STATE and
	# build_env_args forwards it as the stub-facing FAKE_SYSTEMCTL_* value, so a case
	# never has to know the stub's argument names and the stub never reads suite state.
	# `is-enabled` and `is-active` are PROBES, not actions: the installer reads them
	# to tell a serving service from one the operator stopped on purpose, so the stub
	# answers with the real tool's shape — the word plus systemd's exit status — and
	# two knobs decide what it reports.
	cat >"$STUBS/systemctl" <<'STUB'
#!/usr/bin/env bash
set -uo pipefail
if [ -n "${FAKE_SERVICE_LOG:-}" ]; then printf 'systemctl %s\n' "$*" >>"$FAKE_SERVICE_LOG"; fi
if [ -n "${FAKE_SYSTEMCTL_EXIT:-}" ]; then
	printf 'systemctl: simulated failure\n' >&2
	exit "$FAKE_SYSTEMCTL_EXIT"
fi
case "${1:-} ${2:-}" in
'--user is-enabled')
	if [ "${FAKE_SYSTEMCTL_ENABLED:-enabled}" = "enabled" ]; then
		printf 'enabled\n'
		exit 0
	fi
	printf '%s\n' "${FAKE_SYSTEMCTL_ENABLED}"
	exit 1
	;;
'--user is-active')
	if [ "${FAKE_SYSTEMCTL_ACTIVE:-active}" = "active" ]; then
		printf 'active\n'
		exit 0
	fi
	printf '%s\n' "${FAKE_SYSTEMCTL_ACTIVE}"
	exit 3
	;;
'--user restart')
	if [ -n "${FAKE_SYSTEMCTL_RESTART_EXIT:-}" ]; then
		printf 'systemctl: simulated restart failure\n' >&2
		exit "$FAKE_SYSTEMCTL_RESTART_EXIT"
	fi
	;;
'--user enable'*)
	if [ -n "${FAKE_SYSTEMCTL_ENABLE_EXIT:-}" ]; then
		printf 'systemctl: simulated enable failure\n' >&2
		exit "$FAKE_SYSTEMCTL_ENABLE_EXIT"
	fi
	;;
esac
exit 0
STUB

	cat >"$STUBS/loginctl" <<'STUB'
#!/usr/bin/env bash
set -uo pipefail
if [ -n "${FAKE_SERVICE_LOG:-}" ]; then printf 'loginctl %s\n' "$*" >>"$FAKE_SERVICE_LOG"; fi
if [ -n "${FAKE_LOGINCTL_EXIT:-}" ]; then
	printf 'loginctl: simulated failure\n' >&2
	exit "$FAKE_LOGINCTL_EXIT"
fi
exit 0
STUB

	cat >"$STUBS/systemd-analyze" <<'STUB'
#!/usr/bin/env bash
set -uo pipefail
if [ -n "${FAKE_SERVICE_LOG:-}" ]; then printf 'systemd-analyze %s\n' "$*" >>"$FAKE_SERVICE_LOG"; fi
if [ -n "${FAKE_SYSTEMD_ANALYZE_EXIT:-}" ]; then
	printf 'crm-ai-business.service: simulated diagnostic\n' >&2
	exit "$FAKE_SYSTEMD_ANALYZE_EXIT"
fi
exit 0
STUB

	# launchctl stub (macOS, T3): records bootstrap/bootout/load with their
	# arguments and answers success, with one knob per subcommand so a refused
	# bootstrap (the legacy-load fallback) and a refused load are both reachable.
	cat >"$STUBS/launchctl" <<'STUB'
#!/usr/bin/env bash
set -uo pipefail
if [ -n "${FAKE_SERVICE_LOG:-}" ]; then printf 'launchctl %s\n' "$*" >>"$FAKE_SERVICE_LOG"; fi
case "${1:-}" in
bootstrap)
	if [ -n "${FAKE_LAUNCHCTL_BOOTSTRAP_EXIT:-}" ]; then
		printf 'Bootstrap failed: %s: simulated\n' "$FAKE_LAUNCHCTL_BOOTSTRAP_EXIT" >&2
		exit "$FAKE_LAUNCHCTL_BOOTSTRAP_EXIT"
	fi
	# Fails only the FIRST bootstrap of the run, so the second one — the rollback
	# loading the restored agent — is allowed through. The marker lives in the
	# case's own TMPDIR, which the installer sets for every run.
	if [ -n "${FAKE_LAUNCHCTL_BOOTSTRAP_ONCE_EXIT:-}" ] && [ ! -e "${TMPDIR:-/tmp}/bootstrap-once" ]; then
		: >"${TMPDIR:-/tmp}/bootstrap-once"
		printf 'Bootstrap failed: %s: simulated first-use failure\n' "$FAKE_LAUNCHCTL_BOOTSTRAP_ONCE_EXIT" >&2
		exit "$FAKE_LAUNCHCTL_BOOTSTRAP_ONCE_EXIT"
	fi
	;;
load)
	if [ -n "${FAKE_LAUNCHCTL_LOAD_EXIT:-}" ]; then
		printf 'Load failed: %s: simulated\n' "$FAKE_LAUNCHCTL_LOAD_EXIT" >&2
		exit "$FAKE_LAUNCHCTL_LOAD_EXIT"
	fi
	;;
esac
exit 0
STUB

	chmod +x "$STUBS/curl" "$STUBS/uname" "$STUBS/systemctl" "$STUBS/loginctl" "$STUBS/systemd-analyze" "$STUBS/launchctl"

	build_path_without_service_tools "$NO_SERVICE_TOOLS_PATH" || return 1
}

# DECLARED_TOOLS is the requirement set the installer declares in its header and in
# the `Requires:` line of --help, and it is the list build_path_with_declared_tools
# symlinks: one source for the case that proves the declaration is enough. A tool the
# installer starts and this list omits breaks that case with "command not found",
# which is exactly the drift the declaration exists to prevent.
DECLARED_TOOLS="bash env awk cat chmod cmp cp dirname grep gzip head id mkdir mktemp mv rm sleep tar tr uname wc"
# Either digest tool satisfies the gate; the host only has one of them in practice.
DIGEST_TOOLS="sha256sum shasum"

# link_declared_tools symlinks the declared tools into $1. A host that lacks a
# declared tool is reported by the caller, except for the digest pair: the installer
# needs ONE of the two and checks which one exists at runtime.
link_declared_tools() {
	local dir="$1" tool="" resolved="" missing=""

	mkdir -p "$dir"
	for tool in $DECLARED_TOOLS $DIGEST_TOOLS; do
		resolved="$(command -v "$tool" 2>/dev/null)" || resolved=""
		if [ -z "$resolved" ]; then
			case " ${DIGEST_TOOLS} " in
			*" ${tool} "*) continue ;;
			esac
			missing="${missing} ${tool}"
			continue
		fi
		ln -sf "$resolved" "${dir}/${tool}"
	done
	if [ -n "$missing" ]; then
		fail_msg "this host lacks declared tools:${missing}"
		return 1
	fi
	return 0
}

# copy_stubs copies the named release/service stubs into $1. They are copies, not
# symlinks, so the fake server and the fake service manager are what runs, and they
# need `env` and `bash` to interpret them — both are declared tools.
copy_stubs() {
	local dir="$1" tool=""
	shift
	for tool in "$@"; do
		# The stub REPLACES any symlink link_declared_tools made for the same name
		# (uname is a declared tool AND a stub): copying through the link would write
		# into the host's real binary.
		rm -f "${dir}/${tool}"
		cp "$STUBS/${tool}" "${dir}/${tool}" || return 1
		chmod +x "${dir}/${tool}" || return 1
	done
	return 0
}

# build_path_without_service_tools creates a private PATH holding every tool the
# installer declares and NO service tool — neither systemd's nor launchctl, because the
# suite runs on Linux AND on macOS, where the host's real launchctl would otherwise
# satisfy `command -v launchctl` and turn the degradation case into a different test.
# Symlinks to the host's own binaries keep it cheap; the release stubs are copied so
# the fake server is what runs.
build_path_without_service_tools() {
	local dir="$1"

	link_declared_tools "$dir" || return 1
	copy_stubs "$dir" curl uname || return 1
	return 0
}

# build_path_without_loginctl is a host with systemd but no logind client: the unit is
# written and enabled, and only the linger step degrades.
build_path_without_loginctl() {
	local dir="$1"

	link_declared_tools "$dir" || return 1
	copy_stubs "$dir" curl uname systemctl systemd-analyze || return 1
	return 0
}

# build_path_with_declared_tools is the declared set plus the stubs of the host's
# service managers: on such a host the complete service step runs, so this is the PATH
# that proves the requirement list is neither over- nor under-declared.
build_path_with_declared_tools() {
	local dir="$1"

	link_declared_tools "$dir" || return 1
	copy_stubs "$dir" curl uname systemctl loginctl systemd-analyze launchctl || return 1
	return 0
}

# build_fixtures creates the fake release server, one directory per scenario.
# The asset names are derived from VERSION_UNDER_TEST here, not passed in: the
# naming contract has a single source.
build_fixtures() {
	local build="$WORK/build" ok="$FIXTURES/ok" corrupt="$FIXTURES/corrupt"
	local no_checksums="$FIXTURES/no-checksums" no_line="$FIXTURES/no-asset-line"
	local darwin="$FIXTURES/darwin-arm64"
	local asset darwin_asset digest=""

	asset="$(asset_name linux amd64)"
	darwin_asset="$(asset_name darwin arm64)"

	mkdir -p "$build" "$ok" "$corrupt" "$no_checksums" "$no_line" "$darwin"

	# A stand-in for the released binary: it answers --version, which is what the
	# installer probes before deciding between a no-op and an upgrade.
	printf '#!/usr/bin/env bash\nprintf "crm-ai-business %s\\n" "%s"\n' \
		"$VERSION_UNDER_TEST" "$VERSION_UNDER_TEST" >"$build/crm-ai-business"
	chmod +x "$build/crm-ai-business"

	tar -czf "${ok}/${asset}" -C "$build" crm-ai-business
	digest="$(sha256_of "${ok}/${asset}")"
	printf '%s  %s\n' "$digest" "${asset}" >"${ok}/${_checksums_name}"
	# A darwin/arm64 fixture proves the platform mapping selects the right asset.
	cp "${ok}/${asset}" "${darwin}/${darwin_asset}"
	cp "${ok}/${_checksums_name}" "${darwin}/${_checksums_name}"
	printf '%s  %s\n' "$digest" "${darwin_asset}" \
		>>"${darwin}/${_checksums_name}"

	# Same archive with trailing bytes: still a readable tar, different digest.
	{
		cat "${ok}/${asset}"
		printf 'tampered'
	} >"${corrupt}/${asset}"
	cp "${ok}/${_checksums_name}" "${corrupt}/${_checksums_name}"

	# The asset is served, the checksums file is not.
	cp "${ok}/${asset}" "${no_checksums}/${asset}"

	# The checksums file exists but names a different asset than the one we ask for.
	printf '%s  %s\n' "$digest" "$(asset_name plan9 mips)" >"${no_line}/${_checksums_name}"
}

# invoke_installer is the single launcher every case goes through: it pins the
# sandbox, the stubs and the case's fake server, then records the combined output
# in OUT and the status in STATUS. `clear_version` decides whether the caller's
# VERSION reaches the installer — run_install clears it on purpose, so every other
# case states its version only through a flag.
# build_env_args fills ENVARGS with the sandbox environment every launcher shares.
# It exists so the pty launcher (T5's consent prompt) cannot drift from the plain
# one: both must pin the same PATH, HOME, stubs and XDG behaviour.
build_env_args() {
	local clear_version="$1"

	# The `-u` options must come BEFORE the assignments: GNU env stops parsing
	# options at the first operand, and `PATH=...` is one.
	ENVARGS=(-u XDG_DATA_HOME)
	if [ "$clear_version" -eq 1 ]; then
		ENVARGS+=(-u VERSION)
	fi
	if [ -z "$XDG_CONFIG_FOR_TEST" ]; then
		ENVARGS+=(-u XDG_CONFIG_HOME)
	fi
	ENVARGS+=(
		# A private PATH when the case asks for one, so a tool the suite did not
		# stub (systemctl, above all) is genuinely absent instead of being found
		# later in the host PATH.
		PATH="$(if [ "$HERMETIC_PATH" -eq 1 ]; then printf '%s' "${STUB_DIR}${PATH_EXTRA}"; else printf '%s' "${STUB_DIR}${PATH_EXTRA}:${PATH}"; fi)"
		HOME="${SANDBOX}/home"
		TMPDIR="${SANDBOX}/tmp"
		# XDG must not leak from the caller's shell: the default unit and env
		# paths are asserted against $HOME (unset above, in the first entries).
		FAKE_FIXTURE_DIR="${FIXDIR}"
		FAKE_CURL_LOG="${CURL_LOG}"
		FAKE_CURL_ARGS_LOG="${CURL_ARGS_LOG}"
		FAKE_CURL_TRANSPORT_FAIL="${TRANSPORT_FAIL}"
		FAKE_CURL_EXIT="${CURL_EXIT}"
		FAKE_CURL_STATUS="${STATUS_HTTP:-}"
		FAKE_UNAME_S="${SET_OS}"
		FAKE_UNAME_M="${SET_ARCH}"
		FAKE_SERVICE_LOG="${SERVICE_LOG}"
		FAKE_SYSTEMCTL_EXIT="${FAKE_SYSTEMCTL_EXIT}"
		FAKE_SYSTEMCTL_RESTART_EXIT="${FAKE_SYSTEMCTL_RESTART_EXIT}"
		FAKE_SYSTEMCTL_ENABLE_EXIT="${FAKE_SYSTEMCTL_ENABLE_EXIT}"
		FAKE_SYSTEMCTL_ENABLED="${SERVICE_ENABLED_STATE}"
		FAKE_SYSTEMCTL_ACTIVE="${SERVICE_ACTIVE_STATE}"
		FAKE_LOGINCTL_EXIT="${FAKE_LOGINCTL_EXIT}"
		FAKE_SYSTEMD_ANALYZE_EXIT="${FAKE_SYSTEMD_ANALYZE_EXIT}"
		FAKE_LAUNCHCTL_BOOTSTRAP_EXIT="${FAKE_LAUNCHCTL_BOOTSTRAP_EXIT}"
		FAKE_LAUNCHCTL_BOOTSTRAP_ONCE_EXIT="${FAKE_LAUNCHCTL_BOOTSTRAP_ONCE_EXIT}"
		FAKE_LAUNCHCTL_LOAD_EXIT="${FAKE_LAUNCHCTL_LOAD_EXIT}"
	)
	if [ -n "$XDG_CONFIG_FOR_TEST" ]; then
		ENVARGS+=(XDG_CONFIG_HOME="$XDG_CONFIG_FOR_TEST")
	fi
}

invoke_installer() {
	build_env_args "$1"
	shift
	OUT="$(env "${ENVARGS[@]}" bash "$INSTALLER" "$@" 2>&1)"
	STATUS=$?
	return 0
}

run_install() {
	invoke_installer 1 "$@"
}

# run_install_inheriting_version forwards the caller's VERSION instead of
# clearing it, which is what the documented `VERSION=<v> bash install.sh` form
# needs to be exercised at all.
run_install_inheriting_version() {
	invoke_installer 0 "$@"
}

# skill_path is where T5 puts the optional Hermes skill inside the sandbox.
# installed_binary_path is the default destination inside the sandbox.
installed_binary_path() {
	printf '%s\n' "${SANDBOX}/home/.local/bin/crm-ai-business"
}

skill_path() {
	printf '%s\n' "${SANDBOX}/home/.hermes/skills/recepcionista-negocio/SKILL.md"
}

# skill_template is the versioned template of record in this repository.
skill_template() {
	printf '%s\n' "${ROOT}/skills/recepcionista-negocio/SKILL.md"
}

# script_style reports which `script` dialect this host has, or nothing when the
# tool is missing. GNU takes -q -e -c CMD FILE; BSD takes -q FILE CMD...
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

# run_install_with_tty runs the installer under a real pty and feeds $1 as the
# answer to the optional skill prompt. The step's consent must be provable with a
# terminal, never by injecting a file: an override of a consent path in production
# is a backdoor. The child's status travels inside the pty as a sentinel because
# BSD script does not report it.
run_install_with_tty() {
	local answer="$1" style="" inner="" quoted="" arg="" raw=""
	shift
	# A host without a usable `script` cannot prove a pty case at all: STATUS=2 is the
	# signal every pty case turns into one `skip - ` line instead of a failure.
	if ! style="$(script_style)"; then
		STATUS=2
		OUT=""
		return 2
	fi
	build_env_args 1
	# Every word of the inner command is quoted with `printf %q` (bash 3.2 has it)
	# instead of being wrapped in single quotes: an argument that CONTAINS a quote —
	# a destination like o'brien — would otherwise break or silently alter the command
	# that runs inside the pty.
	quoted="$(printf '%q' "${INSTALLER}")"
	inner="bash ${quoted}"
	for arg in "$@"; do
		quoted="$(printf '%q' "${arg}")"
		inner="${inner} ${quoted}"
	done
	inner="${inner}; printf '__STATUS:%s\\n' \$?"

	if [ "${style}" = "gnu" ]; then
		if [ -n "${answer}" ]; then
			raw="$(printf '%s\n' "${answer}" | env "${ENVARGS[@]}" \
				script -q -e -c "${inner}" /dev/null 2>&1)"
		else
			raw="$(env "${ENVARGS[@]}" \
				script -q -e -c "${inner}" /dev/null </dev/null 2>&1)"
		fi
	else
		if [ -n "${answer}" ]; then
			raw="$(printf '%s\n' "${answer}" | env "${ENVARGS[@]}" \
				script -q /dev/null sh -c "${inner}" 2>&1)"
		else
			raw="$(env "${ENVARGS[@]}" \
				script -q /dev/null sh -c "${inner}" </dev/null 2>&1)"
		fi
	fi

	STATUS="$(printf '%s\n' "${raw}" | sed -n 's/^__STATUS:\([0-9][0-9]*\)\r\{0,1\}$/\1/p' | tail -1)"
	if [ -z "${STATUS}" ]; then
		STATUS=1
		OUT="${raw}"
		return 0
	fi
	OUT="$(printf '%s\n' "${raw}" | sed '/^__STATUS:[0-9][0-9]*\r\{0,1\}$/d')"
	return 0
}

# S5/T4: the wizard needs a terminal. Without one it refuses and names the
# non-interactive flags instead of guessing an answer.
# wizard_answers builds the five answers the wizard reads, one per question:
# version, destination, service, skill and the final confirmation. An empty value
# means "take the default", which is what an operator does by pressing Enter.
wizard_answers() {
	printf '%s\n%s\n%s\n%s\n%s' "$1" "$2" "$3" "$4" "$5"
}

case_wizard_without_a_terminal_fails_closed() {
	run_install --wizard
	assert_status_nonzero || return 1
	assert_output_contains "the wizard needs a terminal" || return 1
	assert_output_contains "--version" || return 1
	assert_path_absent "$(installed_binary_path)" || return 1
}

# S5/T4: the answers drive the install. Five questions: version, destination,
# service, skill and the final confirmation.
case_wizard_installs_with_the_answers() {
	run_install_with_tty "$(wizard_answers "$VERSION_UNDER_TEST" "" "y" "n" "y")" --wizard
	if [ "${STATUS}" -eq 2 ]; then
		skip_case "no usable 'script' on this host"
		return 0
	fi
	assert_status_zero || return 1
	assert_output_contains "wizard: confirmed" || return 1
	assert_path_present "$(installed_binary_path)" || return 1
	assert_path_absent "$(skill_path)" || return 1
}

# S5/T4: prior-install detection. An empty answer to the version question takes
# the version the installed binary reports, so a re-run is a no-op download.
case_wizard_detects_the_previous_version_as_the_default() {
	run_install --version "$VERSION_UNDER_TEST"
	assert_status_zero || return 1
	# The first run downloaded; clear its log so the assertion is about the wizard.
	rm -f "$CURL_LOG"
	run_install_with_tty "$(wizard_answers "" "" "y" "n" "y")" --wizard
	if [ "${STATUS}" -eq 2 ]; then
		skip_case "no usable 'script' on this host"
		return 0
	fi
	assert_status_zero || return 1
	assert_output_contains "found an installed binary" || return 1
	assert_output_contains "already version ${VERSION_UNDER_TEST}" || return 1
	assert_no_download || return 1
}

# S5/T4: the last answer is a real gate. Saying no installs nothing and exits 0.
case_wizard_declining_the_summary_installs_nothing() {
	run_install_with_tty "$(wizard_answers "$VERSION_UNDER_TEST" "" "y" "n" "n")" --wizard
	if [ "${STATUS}" -eq 2 ]; then
		skip_case "no usable 'script' on this host"
		return 0
	fi
	assert_status_zero || return 1
	assert_output_contains "wizard: cancelled" || return 1
	assert_path_absent "$(installed_binary_path)" || return 1
}

# S11/T4: the wizard never runs the two manual bootstrap steps, it only names them.
case_wizard_never_creates_the_owner() {
	run_install_with_tty "$(wizard_answers "$VERSION_UNDER_TEST" "" "y" "n" "y")" --wizard
	if [ "${STATUS}" -eq 2 ]; then
		skip_case "no usable 'script' on this host"
		return 0
	fi
	assert_status_zero || return 1
	assert_output_contains "NOT run here" || return 1
	assert_output_contains "setup --create-owner" || return 1
	assert_output_contains "setup --timezone" || return 1
	assert_output_not_contains "owner created" || return 1
}

# S7/T4: answering yes to the skill question installs it, and the step does not
# ask a second time.
case_wizard_skill_answer_yes_installs_the_skill() {
	run_install_with_tty "$(wizard_answers "$VERSION_UNDER_TEST" "" "y" "y" "y")" --wizard
	if [ "${STATUS}" -eq 2 ]; then
		skip_case "no usable 'script' on this host"
		return 0
	fi
	assert_status_zero || return 1
	assert_path_present "$(skill_path)" || return 1
	assert_output_contains "skill: installed the versioned template" || return 1
}

# S5/T4: the destination answer is honored, not just echoed.
case_wizard_custom_directory_is_honored() {
	run_install_with_tty "$(wizard_answers "$VERSION_UNDER_TEST" "${SANDBOX}/opt/bin" "y" "n" "y")" --wizard
	if [ "${STATUS}" -eq 2 ]; then
		skip_case "no usable 'script' on this host"
		return 0
	fi
	assert_status_zero || return 1
	assert_path_present "${SANDBOX}/opt/bin/crm-ai-business" || return 1
}

# S5/T4: combined with --dry-run the wizard resolves the plan and installs nothing.
case_wizard_dry_run_prints_the_plan_and_installs_nothing() {
	run_install_with_tty "$(wizard_answers "$VERSION_UNDER_TEST" "" "y" "n" "y")" --wizard --dry-run
	if [ "${STATUS}" -eq 2 ]; then
		skip_case "no usable 'script' on this host"
		return 0
	fi
	assert_status_zero || return 1
	assert_output_contains "dry-run: nothing is downloaded" || return 1
	assert_path_absent "$(installed_binary_path)" || return 1
}

# S5/T4: an answer the wizard does not understand is a refusal, never a guess.
case_wizard_rejects_an_unexpected_service_answer() {
	run_install_with_tty "$(wizard_answers "$VERSION_UNDER_TEST" "" "maybe" "n" "y")" --wizard
	if [ "${STATUS}" -eq 2 ]; then
		skip_case "no usable 'script' on this host"
		return 0
	fi
	assert_status_nonzero || return 1
	assert_output_contains "expected y or n" || return 1
	assert_path_absent "$(installed_binary_path)" || return 1
}

# S5/T4: the same EOF-on-an-open-pty branch on the wizard's first question: the
# terminal exists, the answer never arrives, and the wizard refuses instead of
# guessing. Nothing is downloaded or written, and its refusal says so honestly —
# naming the hermetic version probe as the only process this run started.
case_wizard_eof_on_an_open_pty_refuses() {
	run_install_with_tty "" --wizard
	if [ "${STATUS}" -eq 2 ]; then
		skip_case "no usable 'script' on this host"
		return 0
	fi
	assert_status_nonzero || return 1
	assert_output_contains "could not read the version from /dev/tty" || return 1
	assert_output_contains "Nothing was downloaded and nothing was written" || return 1
	assert_output_contains "hermetic" || return 1
	assert_path_absent "$(installed_binary_path)" || return 1
}

# R1-pty-inner-shell-quote-fragile: the inner command of the pty launcher is built
# with `printf %q`, so an argument that carries a quote reaches the installer intact
# instead of breaking the command that runs inside the terminal.
case_pty_arguments_with_a_quote_are_passed_intact() {
	local dir="${SANDBOX}/o'brien"

	run_install_with_tty "n" --version "$VERSION_UNDER_TEST" --install-dir "$dir"
	if [ "${STATUS}" -eq 2 ]; then
		skip_case "no usable 'script' on this host"
		return 0
	fi
	assert_status_zero || return 1
	assert_output_contains "installed ${VERSION_UNDER_TEST} at ${dir}/crm-ai-business" || return 1
	assert_path_present "${dir}/crm-ai-business" || return 1
	# The quote makes the destination unfit for the unit, so the service degrades and
	# the binary stays: the argument reached the script whole either way.
	assert_output_contains 'service skipped' || return 1
}

run_case() {
	local name="$1" fn="$2"

	CASE_INDEX=$((CASE_INDEX + 1))
	CASE_NAME="$name"
	SANDBOX="${WORK}/cases/${CASE_INDEX}"
	mkdir -p "${SANDBOX}/home" "${SANDBOX}/tmp"
	CURL_LOG="${SANDBOX}/curl.log"
	CURL_ARGS_LOG="${SANDBOX}/curl-args.log"
	SERVICE_LOG="${SANDBOX}/service.log"
	STUB_DIR="$STUBS"
	HERMETIC_PATH=0
	XDG_CONFIG_FOR_TEST=""
	FAKE_SYSTEMCTL_EXIT=""
	FAKE_SYSTEMCTL_RESTART_EXIT=""
	FAKE_SYSTEMCTL_ENABLE_EXIT=""
	SERVICE_ENABLED_STATE="enabled"
	SERVICE_ACTIVE_STATE="active"
	FAKE_LOGINCTL_EXIT=""
	FAKE_SYSTEMD_ANALYZE_EXIT=""
	FAKE_LAUNCHCTL_BOOTSTRAP_EXIT=""
	FAKE_LAUNCHCTL_BOOTSTRAP_ONCE_EXIT=""
	FAKE_LAUNCHCTL_LOAD_EXIT=""
	FIXDIR="${FIXTURES}/ok"
	SET_OS="Linux"
	SET_ARCH="x86_64"
	PATH_EXTRA=""
	TRANSPORT_FAIL=""
	CURL_EXIT=""
	OUT=""
	STATUS=0

	local before_skip="${TESTS_SKIPPED}"
	if "$fn"; then
		# A case that skipped already printed its own line and is not counted as a
		# pass: the suite never inflates a green count with a case that did not run.
		if [ "${TESTS_SKIPPED}" -eq "${before_skip}" ]; then
			printf 'ok - %s\n' "$name"
			TESTS_PASSED=$((TESTS_PASSED + 1))
		fi
	else
		printf 'FAIL - %s\n' "$name"
		TESTS_FAILED=$((TESTS_FAILED + 1))
	fi
}

# --- cases ----------------------------------------------------------------

case_help_exits_zero() {
	run_install --help
	assert_status_zero || return 1
	assert_output_contains 'Usage:' || return 1
	assert_output_contains '--install-dir' || return 1
	# The requirement list is read BEFORE installing, so --help has to carry the
	# complete set the service step really needs, not just the download tools.
	assert_output_contains 'Requires:' || return 1
	assert_output_contains 'tar (with gzip)' || return 1
	assert_output_contains 'cmp' || return 1
	assert_output_contains 'id,' || return 1
	assert_no_download || return 1
	assert_path_absent "${SANDBOX}/home/.local/bin" || return 1
}

# R2-001 (review-bbb4cb837e1ba1fb) + R4-001: the ceiling comes from ONE constant
# and --help states the arithmetic worst case at that ceiling, not only that a
# retry multiplies the value.
case_help_documents_the_download_ceiling_from_one_constant() {
	local ceiling=""
	ceiling="$(max_download_timeout)"
	if [ -z "$ceiling" ]; then
		fail_msg "expected scripts/install.sh to define readonly MAX_DOWNLOAD_TIMEOUT=<n>"
		return 1
	fi
	run_install --help
	assert_status_zero || return 1
	assert_output_contains "range 1 to ${ceiling}" || return 1
	assert_output_contains "4 days per file" || return 1
	assert_output_contains "8 days per install" || return 1
	assert_no_download || return 1
}

case_unknown_flag_aborts() {
	run_install --no-such-flag
	assert_status_nonzero || return 1
	assert_output_contains 'unknown option: --no-such-flag' || return 1
	assert_no_download || return 1
}

case_missing_version_aborts() {
	run_install --install-dir "${SANDBOX}/install"
	assert_status_nonzero || return 1
	assert_output_contains 'no release version given' || return 1
	assert_no_download || return 1
	assert_path_absent "${SANDBOX}/install" || return 1
}

case_unsupported_os_aborts() {
	SET_OS="FreeBSD"
	run_install --version "$VERSION_UNDER_TEST" --install-dir "${SANDBOX}/install"
	assert_status_nonzero || return 1
	assert_output_contains 'unsupported operating system: FreeBSD' || return 1
	assert_output_contains 'darwin/amd64' || return 1
	assert_no_download || return 1
}

case_unsupported_arch_aborts() {
	SET_ARCH="armv7l"
	run_install --version "$VERSION_UNDER_TEST" --install-dir "${SANDBOX}/install"
	assert_status_nonzero || return 1
	assert_output_contains 'unsupported CPU architecture: armv7l' || return 1
	assert_output_contains 'aarch64/arm64' || return 1
	assert_no_download || return 1
}

case_checksum_mismatch_aborts() {
	local dir="${SANDBOX}/install"
	mkdir -p "$dir"
	FIXDIR="${FIXTURES}/corrupt"
	run_install --version "$VERSION_UNDER_TEST" --install-dir "$dir"
	assert_status_nonzero || return 1
	assert_output_contains 'checksum mismatch' || return 1
	assert_dir_empty "$dir" || return 1
	assert_path_absent "${dir}/crm-ai-business" || return 1
}

case_checksums_missing_aborts() {
	local dir="${SANDBOX}/install"
	mkdir -p "$dir"
	FIXDIR="${FIXTURES}/no-checksums"
	run_install --version "$VERSION_UNDER_TEST" --install-dir "$dir"
	assert_status_nonzero || return 1
	assert_output_contains 'could not download the checksums file' || return 1
	# The server answered: the refusal must name the status, not a connection failure.
	assert_output_contains 'answered HTTP 404' || return 1
	assert_output_not_contains 'could not reach the release host' || return 1
	# An HTTP error status is its own class and is not retried.
	if [ "$(download_count)" -ne 1 ]; then
		fail_msg "expected exactly 1 attempt for an HTTP error status, got $(download_count)"
		return 1
	fi
	assert_dir_empty "$dir" || return 1
}

# A server that never answers is a different failure from an HTTP error status,
# and it must be reported as such: the class comes from curl's exit code, every
# attempt and every wait is printed, and the refusal counts the attempts the
# SCRIPT made instead of claiming retries curl may never have performed.
case_download_transport_failure_aborts() {
	local dir="${SANDBOX}/install"
	mkdir -p "$dir"
	CURL_EXIT=7
	run_install --version "$VERSION_UNDER_TEST" --install-dir "$dir"
	assert_status_nonzero || return 1
	assert_output_contains 'could not reach the release host' || return 1
	assert_output_contains 'curl exit 7' || return 1
	assert_output_contains 'attempt 1/4 to' || return 1
	assert_output_contains 'attempt 4/4 to' || return 1
	assert_output_contains 'retrying in' || return 1
	assert_output_contains 'attempt 2/4 to' || return 1
	# The attempt count is the script's, so no lumped "after N retries" claim.
	assert_output_contains '4 of 4 attempts made' || return 1
	assert_output_not_contains 'retries' || return 1
	assert_output_not_contains 'answered HTTP' || return 1
	assert_dir_empty "$dir" || return 1
}

# A timeout names the ceiling that was actually used, and that ceiling is what
# --download-timeout set.
case_download_timeout_failure_names_the_ceiling() {
	local dir="${SANDBOX}/install"
	mkdir -p "$dir"
	CURL_EXIT=28
	run_install --version "$VERSION_UNDER_TEST" --download-timeout 60 --install-dir "$dir"
	assert_status_nonzero || return 1
	assert_output_contains 'the transfer timed out after 60s' || return 1
	assert_output_contains 'curl exit 28' || return 1
	assert_output_contains '4 of 4 attempts made' || return 1
	assert_dir_empty "$dir" || return 1
}

# A partial transfer is transient, so it is retried and the class says so.
case_download_interrupted_transfer_is_retried() {
	local dir="${SANDBOX}/install"
	mkdir -p "$dir"
	CURL_EXIT=18
	run_install --version "$VERSION_UNDER_TEST" --install-dir "$dir"
	assert_status_nonzero || return 1
	assert_output_contains 'the transfer was interrupted' || return 1
	assert_output_contains 'curl exit 18' || return 1
	assert_output_contains '4 of 4 attempts made' || return 1
	assert_dir_empty "$dir" || return 1
}

# A local write/read failure is not a network problem and retrying cannot fix it:
# the refusal names the class and says the attempt was not retried.
case_download_local_write_failure_is_not_retried() {
	local dir="${SANDBOX}/install"
	mkdir -p "$dir"
	CURL_EXIT=23
	run_install --version "$VERSION_UNDER_TEST" --install-dir "$dir"
	assert_status_nonzero || return 1
	assert_output_contains 'could not write or read the temporary file' || return 1
	assert_output_contains 'curl exit 23' || return 1
	assert_output_contains 'not retried' || return 1
	if [ "$(download_count)" -ne 1 ]; then
		fail_msg "expected exactly 1 attempt, got $(download_count); curl was asked for:"
		sed 's/^/      | /' "$CURL_LOG" >&2
		return 1
	fi
	assert_dir_empty "$dir" || return 1
}

# A rejected certificate is not transient either, and the message must not send
# the operator looking for a network fault.
case_download_tls_failure_is_not_retried() {
	local dir="${SANDBOX}/install"
	mkdir -p "$dir"
	CURL_EXIT=60
	run_install --version "$VERSION_UNDER_TEST" --install-dir "$dir"
	assert_status_nonzero || return 1
	assert_output_contains 'TLS certificate or handshake problem' || return 1
	assert_output_contains 'curl exit 60' || return 1
	assert_output_contains 'not retried' || return 1
	if [ "$(download_count)" -ne 1 ]; then
		fail_msg "expected exactly 1 attempt, got $(download_count); curl was asked for:"
		sed 's/^/      | /' "$CURL_LOG" >&2
		return 1
	fi
	assert_dir_empty "$dir" || return 1
}

# An exit code outside the known classes still has to be reported verbatim.
case_download_unknown_exit_names_curl() {
	local dir="${SANDBOX}/install"
	mkdir -p "$dir"
	CURL_EXIT=12
	run_install --version "$VERSION_UNDER_TEST" --install-dir "$dir"
	assert_status_nonzero || return 1
	assert_output_contains 'curl failed with exit 12' || return 1
	assert_output_contains 'not retried' || return 1
	assert_dir_empty "$dir" || return 1
}

# Each attempt is bounded on its own, the script owns the retry loop (so one curl
# call per attempt and the attempt count is real), and --fail stays absent because
# it would collapse an HTTP error into curl's exit 22 and hide the status.
case_download_bounds_each_attempt() {
	local dir="${SANDBOX}/install" flag=""

	run_install --version "$VERSION_UNDER_TEST" --install-dir "$dir"
	assert_status_zero || return 1
	if [ ! -f "$CURL_ARGS_LOG" ]; then
		fail_msg "the installer never invoked curl"
		return 1
	fi
	for flag in --connect-timeout --max-time; do
		if ! grep -Eq -- "(^| )${flag}( |\$)" "$CURL_ARGS_LOG"; then
			fail_msg "expected curl to be called with ${flag}; invocations:"
			sed 's/^/      | /' "$CURL_ARGS_LOG" >&2
			return 1
		fi
	done
	if ! grep -Eq -- '--max-time 900( |$)' "$CURL_ARGS_LOG"; then
		fail_msg "expected the default per-attempt ceiling --max-time 900; invocations:"
		sed 's/^/      | /' "$CURL_ARGS_LOG" >&2
		return 1
	fi
	if grep -q -- '--fail' "$CURL_ARGS_LOG"; then
		fail_msg "curl must not be called with --fail (it hides the HTTP status):"
		sed 's/^/      | /' "$CURL_ARGS_LOG" >&2
		return 1
	fi
	if grep -Eq -- '(^| )--retry( |$)' "$CURL_ARGS_LOG"; then
		fail_msg "curl must not retry internally: the script owns the retry loop, so a single call is one attempt:"
		sed 's/^/      | /' "$CURL_ARGS_LOG" >&2
		return 1
	fi
}

# --download-timeout raises the per-attempt ceiling without editing the script.
case_download_timeout_flag_is_honoured() {
	local dir="${SANDBOX}/install"

	run_install --version "$VERSION_UNDER_TEST" --download-timeout 1200 --install-dir "$dir"
	assert_status_zero || return 1
	if ! grep -Eq -- '--max-time 1200( |$)' "$CURL_ARGS_LOG"; then
		fail_msg "expected --max-time 1200 after --download-timeout 1200; invocations:"
		sed 's/^/      | /' "$CURL_ARGS_LOG" >&2
		return 1
	fi
}

case_invalid_download_timeout_aborts() {
	local ceiling="" over=""
	ceiling="$(max_download_timeout)"
	if [ -z "$ceiling" ]; then
		fail_msg "expected scripts/install.sh to define readonly MAX_DOWNLOAD_TIMEOUT=<n>"
		return 1
	fi
	over=$((ceiling + 1))

	run_install --version "$VERSION_UNDER_TEST" --download-timeout abc
	assert_status_nonzero || return 1
	assert_output_contains 'invalid --download-timeout' || return 1
	assert_no_download || return 1

	run_install --version "$VERSION_UNDER_TEST" --download-timeout 0
	assert_status_nonzero || return 1
	assert_output_contains 'must be greater than 0' || return 1
	assert_no_download || return 1

	# Wider than the shell's integer range: `[ "$x" -le 0 ]` FAILS on it instead of
	# deciding, so before this guard the value was passed straight to `curl --max-time`.
	run_install --version "$VERSION_UNDER_TEST" --download-timeout 99999999999999999999
	assert_status_nonzero || return 1
	assert_output_contains "at most ${ceiling} seconds" || return 1
	assert_no_download || return 1

	# Just past the ceiling, still inside the integer range: the numeric branch decides.
	run_install --version "$VERSION_UNDER_TEST" --download-timeout "$over"
	assert_status_nonzero || return 1
	assert_output_contains "at most ${ceiling} seconds" || return 1
	assert_no_download || return 1

	# R3-leading-zero-length-guard (review-bbb4cb837e1ba1fb): leading zeros must
	# not turn an in-range value into a shape rejection with the wrong reason.
	run_install --version "$VERSION_UNDER_TEST" --download-timeout 000010 --install-dir "${SANDBOX}/leading-zero-ok"
	assert_status_zero || return 1
	if ! grep -Eq -- '--max-time 10( |$)' "$CURL_ARGS_LOG"; then
		fail_msg "expected --download-timeout 000010 to be normalised to --max-time 10; invocations:"
		sed 's/^/      | /' "$CURL_ARGS_LOG" >&2
		return 1
	fi
	assert_output_not_contains "at most ${ceiling} seconds" || return 1
	: >"$CURL_LOG"

	# All-zero spellings are zero seconds: reject them for the right reason.
	run_install --version "$VERSION_UNDER_TEST" --download-timeout 000000
	assert_status_nonzero || return 1
	assert_output_contains 'must be greater than 0' || return 1
	assert_output_not_contains 'at most' || return 1
	assert_no_download || return 1
}

case_checksums_without_asset_line_aborts() {
	local dir="${SANDBOX}/install"
	mkdir -p "$dir"
	FIXDIR="${FIXTURES}/no-asset-line"
	run_install --version "$VERSION_UNDER_TEST" --install-dir "$dir"
	assert_status_nonzero || return 1
	assert_output_contains 'has no entry for' || return 1
	assert_output_contains 'crm-ai-business_1.0.0_linux_amd64.tar.gz' || return 1
	assert_dir_empty "$dir" || return 1
}

case_version_from_environment_installs() {
	local dir="${SANDBOX}/install"

	export VERSION="$VERSION_UNDER_TEST"
	run_install_inheriting_version --install-dir "$dir"
	unset VERSION
	assert_status_zero || return 1
	assert_output_contains "installed ${VERSION_UNDER_TEST}" || return 1
	if [ ! -x "${dir}/crm-ai-business" ]; then
		fail_msg "expected an executable at ${dir}/crm-ai-business"
		show_output
		return 1
	fi
}

# The PATH check is textual, so a trailing slash in --install-dir must not make
# the installer announce a directory that IS on PATH as missing from it.
case_path_hint_with_trailing_slash() {
	local bin="${SANDBOX}/home/.local/bin"

	PATH_EXTRA=":${bin}"
	run_install --version "$VERSION_UNDER_TEST" --install-dir "${bin}/"
	assert_status_zero || return 1
	assert_output_contains "${bin} is already on your PATH" || return 1
	assert_output_not_contains 'is not on your PATH' || return 1
	if [ ! -x "${bin}/crm-ai-business" ]; then
		fail_msg "expected the binary at the normalised destination ${bin}/crm-ai-business"
		show_output
		return 1
	fi
}

case_dry_run_writes_nothing() {
	local dir="${SANDBOX}/install"
	mkdir -p "$dir"
	run_install --version "$VERSION_UNDER_TEST" --dry-run --install-dir "$dir"
	assert_status_zero || return 1
	assert_output_contains 'dry-run' || return 1
	assert_output_contains "${dir}/crm-ai-business" || return 1
	# The bounds are part of the plan, so the operator sees them before running.
	assert_output_contains 's per attempt' || return 1
	assert_dir_empty "$dir" || return 1
	assert_no_download || return 1
	assert_dir_empty "${SANDBOX}/tmp" || return 1
}

case_happy_path_installs() {
	local dir="${SANDBOX}/install"
	run_install --version "$VERSION_UNDER_TEST" --install-dir "$dir"
	assert_status_zero || return 1
	if [ ! -x "${dir}/crm-ai-business" ]; then
		fail_msg "expected an executable at ${dir}/crm-ai-business"
		show_output
		return 1
	fi
	assert_output_contains 'checksum verified' || return 1
	assert_output_contains "installed ${VERSION_UNDER_TEST}" || return 1
	# Both release files were fetched: the checksums first, the asset second.
	if [ "$(download_count)" -ne 2 ]; then
		fail_msg "expected exactly 2 downloads (checksums + asset), got $(download_count); URLs:"
		sed 's/^/      | /' "$CURL_LOG" >&2
		return 1
	fi
}

case_reinstall_same_version_is_noop() {
	local dir="${SANDBOX}/install"
	run_install --version "$VERSION_UNDER_TEST" --install-dir "$dir"
	assert_status_zero || return 1
	rm -f "$CURL_LOG"
	run_install --version "$VERSION_UNDER_TEST" --install-dir "$dir"
	assert_status_zero || return 1
	assert_output_contains "already version ${VERSION_UNDER_TEST}" || return 1
	assert_no_download || return 1
}

case_darwin_arm64_asset_selected() {
	local dir="${SANDBOX}/install"
	SET_OS="Darwin"
	SET_ARCH="arm64"
	FIXDIR="${FIXTURES}/darwin-arm64"
	run_install --version "$VERSION_UNDER_TEST" --install-dir "$dir"
	assert_status_zero || return 1
	assert_output_contains 'darwin/arm64' || return 1
	if ! grep -q 'crm-ai-business_1.0.0_darwin_arm64.tar.gz' "$CURL_LOG" 2>/dev/null; then
		fail_msg "expected the darwin/arm64 asset to be fetched; URLs served:"
		if [ -f "$CURL_LOG" ]; then sed 's/^/      | /' "$CURL_LOG" >&2; fi
		return 1
	fi
}

# The probe must not outlive its watchdog: a binary that ignores `--version` and
# starts a server keeps running when only the wrapper subshell is signalled, and the
# installer would report success while a stray process holds the loopback port.
case_probe_kills_the_child_it_started() {
	local dir="${SANDBOX}/install" pidfile="${SANDBOX}/tmp/probe.pid" pid="" i=0

	mkdir -p "$dir"
	cat >"${dir}/crm-ai-business" <<'STUB'
#!/usr/bin/env bash
echo "$$" > "${TMPDIR:?}/probe.pid"
exec sleep 30
STUB
	chmod +x "${dir}/crm-ai-business"

	run_install --version "$VERSION_UNDER_TEST" --install-dir "$dir"
	assert_status_zero || return 1
	pid="$(cat "$pidfile" 2>/dev/null)"
	if [ -z "$pid" ]; then
		fail_msg "the probe never started the installed binary"
		return 1
	fi
	while [ "$i" -lt 20 ]; do
		if ! kill -0 "$pid" 2>/dev/null; then
			return 0
		fi
		sleep 0.1
		i=$((i + 1))
	done
	fail_msg "the probe child (pid ${pid}) is still running after the installer exited"
	kill -KILL "$pid" 2>/dev/null || true
	return 1
}

# The baseline let curl's --retry cover a transient server status; the script now
# owns the loop, so a 503 must still be retried instead of failing the install on the
# first attempt of a rollout blip.
case_transient_http_status_is_retried() {
	local dir="${SANDBOX}/install"
	STATUS_HTTP=503 run_install --version "$VERSION_UNDER_TEST" --install-dir "$dir"
	assert_status_nonzero || return 1
	assert_output_contains "HTTP 503" || return 1
	assert_output_contains "4 of 4 attempts made" || return 1
	assert_path_absent "${dir}/crm-ai-business" || return 1
	return 0
}

case_nontransient_http_status_is_not_retried() {
	local dir="${SANDBOX}/install" attempts=0
	STATUS_HTTP=403 run_install --version "$VERSION_UNDER_TEST" --install-dir "$dir"
	assert_status_nonzero || return 1
	assert_output_contains "not retried" || return 1
	attempts="$(grep -c . "$CURL_LOG" 2>/dev/null || true)"
	if [ "$attempts" -ne 1 ]; then
		fail_msg "expected exactly one download attempt for a non-transient status; saw ${attempts}"
		return 1
	fi
	assert_path_absent "${dir}/crm-ai-business" || return 1
	return 0
}

# --- T2: the user-level systemd service ----------------------------------
#
# The service step must be observable without a systemd session: the unit, the
# environment file and the exact systemctl/loginctl arguments are what these cases
# assert, and the null cases assert that nothing at all was written or invoked.

service_unit_path() {
	printf '%s\n' "${SANDBOX}/home/.config/systemd/user/crm-ai-business.service"
}

service_env_path() {
	printf '%s\n' "${SANDBOX}/home/.config/crm-ai-business/env"
}

# --- T3: the user-level launchd agent (macOS) ----------------------------
#
# launchd does not exist on the Linux runner and the macOS runner has the real one,
# so every macOS case is driven by the `uname` stub and the `launchctl` stub: the
# assertions are about the PLIST the installer rendered and the launchctl calls it
# made, never about a live job.

use_darwin() {
	SET_OS="Darwin"
	SET_ARCH="arm64"
	FIXDIR="${FIXTURES}/darwin-arm64"
}

launchd_plist_path() {
	printf '%s\n' "${SANDBOX}/home/Library/LaunchAgents/com.crm-ai-business.server.plist"
}

launchd_log_dir() {
	printf '%s\n' "${SANDBOX}/home/Library/Logs/crm-ai-business"
}

# assert_service_log_order pins that the call named by $1 was logged before the one
# named by $2: bootout has to precede bootstrap, because launchd refuses to
# bootstrap a label that is still loaded.
assert_service_log_order() {
	local first="$1" second="$2" a="" b=""

	if [ ! -f "$SERVICE_LOG" ]; then
		fail_msg "expected both '${first}' and '${second}' in the service log, but no service tool was called"
		return 1
	fi
	a="$(grep -nF -- "$first" "$SERVICE_LOG" 2>/dev/null | head -n 1)" || a=""
	b="$(grep -nF -- "$second" "$SERVICE_LOG" 2>/dev/null | head -n 1)" || b=""
	if [ -z "$a" ] || [ -z "$b" ]; then
		fail_msg "expected both '${first}' and '${second}' in the service log; it holds:"
		sed 's/^/      | /' "$SERVICE_LOG" >&2
		return 1
	fi
	a="${a%%:*}"
	b="${b%%:*}"
	if [ "$a" -ge "$b" ]; then
		fail_msg "expected '${first}' (line ${a}) before '${second}' (line ${b}); the log holds:"
		sed 's/^/      | /' "$SERVICE_LOG" >&2
		return 1
	fi
	return 0
}

# A fresh Linux install writes the unit under $XDG_CONFIG_HOME/systemd/user, creates
# the env template mode 600 (comments only), validates the unit and enables it.
case_service_installed() {
	local unit="" envfile=""
	unit="$(service_unit_path)"
	envfile="$(service_env_path)"

	run_install --version "$VERSION_UNDER_TEST"
	assert_status_zero || return 1
	assert_output_contains 'wrote the unit' || return 1
	assert_file_contains "$unit" 'ExecStart=%h/.local/bin/crm-ai-business' || return 1
	assert_file_contains "$unit" 'EnvironmentFile=%h/.config/crm-ai-business/env' || return 1
	assert_file_contains "$unit" 'Restart=on-failure' || return 1
	assert_file_contains "$unit" 'RestartSec=5' || return 1
	assert_file_contains "$unit" 'WantedBy=default.target' || return 1
	assert_file_contains "$envfile" "MCP_DB_PATH=${SANDBOX}/home/.local/share/crm-ai-business/crm.db" || return 1
	assert_file_contains "$envfile" 'MCP_PORT=3001' || return 1
	assert_file_contains "$envfile" 'PANEL_PORT=3002' || return 1
	assert_file_contains "$envfile" 'MCP_SCHEDULER_TICK=60s' || return 1
	assert_file_contains "$envfile" 'MCP_REGISTRATION_RATE_LIMIT=10' || return 1
	assert_env_template_is_commented "$envfile" || return 1
	assert_file_mode "$envfile" 600 || return 1
	assert_service_log_contains 'systemd-analyze verify' || return 1
	assert_service_log_contains 'systemctl --user daemon-reload' || return 1
	assert_service_log_contains 'systemctl --user enable --now crm-ai-business.service' || return 1
	assert_service_log_contains 'loginctl enable-linger' || return 1
	# The smoke reverts linger only when this run actually enabled it (R4-004,
	# review-1e8420c0e03d8abd): a successful enable leaves an explicit marker.
	assert_output_contains 'linger enabled' || return 1
	return 0
}

# Running the installer again rewrites neither the unit nor the env file: the
# comment the operator added to the env survives, and nothing is downloaded again.
case_service_install_is_idempotent() {
	local unit="" envfile=""
	unit="$(service_unit_path)"
	envfile="$(service_env_path)"

	run_install --version "$VERSION_UNDER_TEST"
	assert_status_zero || return 1
	cp "$unit" "${SANDBOX}/unit.before"
	printf '# operator note: leave this line alone\n' >>"$envfile"
	rm -f "$CURL_LOG"

	run_install --version "$VERSION_UNDER_TEST"
	assert_status_zero || return 1
	assert_output_contains "already version ${VERSION_UNDER_TEST}" || return 1
	assert_output_contains 'unit already installed and identical' || return 1
	assert_output_contains 'environment file already exists' || return 1
	assert_no_download || return 1
	# R4-003, the other direction: a re-run whose binary did NOT change restarts
	# nothing, because bouncing a serving host on every reinstall is not an upgrade.
	assert_service_log_not_contains 'systemctl --user restart' || return 1
	# The snapshot is asserted FIRST: a cmp against a file that was never taken fails
	# for a different reason than "the unit changed", and must not be read as that.
	assert_path_present "${SANDBOX}/unit.before" || return 1
	if ! cmp -s "$unit" "${SANDBOX}/unit.before"; then
		fail_msg "the second run rewrote the unit; it must stay byte-identical"
		return 1
	fi
	assert_file_contains "$envfile" 'operator note: leave this line alone' || return 1
	return 0
}

# A unit that differs from the one this installer writes is never overwritten
# without --force, and the refusal comes BEFORE the env file is created.
case_service_conflicting_unit_requires_force() {
	local unit="" envfile=""
	unit="$(service_unit_path)"
	envfile="$(service_env_path)"

	mkdir -p "$(dirname "$unit")"
	printf '[Unit]\nDescription=hand written unit\n' >"$unit"

	run_install --version "$VERSION_UNDER_TEST"
	assert_status_nonzero || return 1
	assert_output_contains 'a different unit already exists' || return 1
	assert_output_contains '--force' || return 1
	assert_file_contains "$unit" 'Description=hand written unit' || return 1
	assert_path_absent "$envfile" || return 1
	assert_service_log_not_contains 'systemctl --user daemon-reload' || return 1
	assert_service_log_not_contains 'systemctl --user enable' || return 1
	return 0
}

case_service_force_replaces_the_unit() {
	local unit=""
	unit="$(service_unit_path)"

	mkdir -p "$(dirname "$unit")"
	printf '[Unit]\nDescription=stale unit\n' >"$unit"

	run_install --version "$VERSION_UNDER_TEST" --force
	assert_status_zero || return 1
	assert_output_contains 'replacing the existing unit' || return 1
	assert_output_contains 'wrote the unit' || return 1
	assert_file_contains "$unit" 'ExecStart=%h/.local/bin/crm-ai-business' || return 1
	if grep -Fq 'stale unit' "$unit"; then
		fail_msg "expected --force to replace the stale unit, but it still holds its old content"
		return 1
	fi
	assert_service_log_contains 'systemctl --user enable --now crm-ai-business.service' || return 1
	return 0
}

# --dry-run prints the whole service plan and performs none of it: no unit, no env
# file, no temporary directory and not a single systemctl/loginctl call.
case_dry_run_leaves_the_service_untouched() {
	local unit=""
	unit="$(service_unit_path)"

	run_install --version "$VERSION_UNDER_TEST" --dry-run
	assert_status_zero || return 1
	assert_output_contains "${unit} (absent: would be written)" || return 1
	assert_output_contains 'would: run systemctl --user daemon-reload' || return 1
	assert_output_contains 'would: run systemctl --user enable --now crm-ai-business.service' || return 1
	assert_output_contains 'would: run loginctl enable-linger' || return 1
	assert_path_absent "${SANDBOX}/home/.config" || return 1
	assert_path_absent "${SANDBOX}/home/.local/bin" || return 1
	assert_service_not_invoked || return 1
	assert_dir_empty "${SANDBOX}/tmp" || return 1
	return 0
}

# --no-service installs the binary and nothing else: no unit, no env file, no call.
case_no_service_flag_writes_no_unit() {
	run_install --version "$VERSION_UNDER_TEST" --no-service
	assert_status_zero || return 1
	assert_output_contains 'skipped (--no-service)' || return 1
	if [ ! -x "${SANDBOX}/home/.local/bin/crm-ai-business" ]; then
		fail_msg "expected the binary at ${SANDBOX}/home/.local/bin/crm-ai-business"
		show_output
		return 1
	fi
	assert_path_absent "${SANDBOX}/home/.config" || return 1
	assert_service_not_invoked || return 1
	return 0
}

# A host with no systemd user manager must DEGRADE, not fail: the binary is
# installed, nothing is written under ~/.config and the run exits 0 with a warning
# that names what is missing and which flag skips the service. The PATH is private
# here, because `command -v systemctl` would otherwise find the host's real binary.
case_missing_systemctl_degrades() {
	STUB_DIR="$NO_SERVICE_TOOLS_PATH"
	HERMETIC_PATH=1

	run_install --version "$VERSION_UNDER_TEST"
	assert_status_zero || return 1
	assert_output_contains 'service skipped: systemctl was not found' || return 1
	assert_output_contains '--no-service' || return 1
	assert_path_absent "${SANDBOX}/home/.config" || return 1
	assert_service_not_invoked || return 1
	# The binary is the contract: it was installed before the service was skipped.
	if [ ! -x "${SANDBOX}/home/.local/bin/crm-ai-business" ]; then
		fail_msg "the degraded run must leave the installed binary in place, naming it"
		show_output
		return 1
	fi
	assert_output_contains 'is installed' || return 1
	return 0
}

# A destination systemd cannot carry verbatim (a space here) must also DEGRADE: the
# binary is installed, the service is skipped by a warning that names the reason
# and --no-service, and the run exits 0. --dry-run prints the same skip in the plan
# and exits 0, writing nothing (R4-001).
case_unfit_destination_skips_the_service() {
	local dir="${SANDBOX}/my bin"

	run_install --version "$VERSION_UNDER_TEST" --dry-run --install-dir "$dir"
	assert_status_zero || return 1
	assert_output_contains "destination:    ${dir}/crm-ai-business" || return 1
	assert_output_contains 'service:        skipped: the ExecStart path' || return 1
	assert_output_contains 'contains whitespace' || return 1
	assert_path_absent "$dir" || return 1
	assert_path_absent "${SANDBOX}/home/.config" || return 1
	assert_service_not_invoked || return 1

	run_install --version "$VERSION_UNDER_TEST" --install-dir "$dir"
	assert_status_zero || return 1
	if [ ! -x "${dir}/crm-ai-business" ]; then
		fail_msg "expected the binary at ${dir}/crm-ai-business"
		show_output
		return 1
	fi
	assert_output_contains 'service skipped: the ExecStart path' || return 1
	assert_output_contains 'contains whitespace' || return 1
	assert_output_contains '--no-service' || return 1
	assert_path_absent "${SANDBOX}/home/.config" || return 1
	assert_service_not_invoked || return 1
	return 0
}

# A unit systemd rejects is never installed and never enabled: the diagnosis is
# shown and nothing is written.
case_rejected_unit_is_not_installed() {
	FAKE_SYSTEMD_ANALYZE_EXIT=1

	run_install --version "$VERSION_UNDER_TEST"
	assert_status_nonzero || return 1
	assert_output_contains 'systemd-analyze verify rejected the rendered unit' || return 1
	assert_output_contains 'simulated diagnostic' || return 1
	assert_path_absent "${SANDBOX}/home/.config/systemd" || return 1
	assert_path_absent "$(service_env_path)" || return 1
	assert_service_log_not_contains 'systemctl --user daemon-reload' || return 1
	return 0
}

# R3-002: a host with `systemctl` on PATH but NO usable user bus (a container that
# does not run systemd as PID 1, a session without logind) refuses every `--user`
# call. That is a service degradation, exactly like an absent systemctl: the unit is
# already written, the binary is installed, one warning names the refused call and
# the run exits 0 instead of failing an installation that worked.
case_systemctl_refusal_degrades_the_service() {
	FAKE_SYSTEMCTL_EXIT=1

	run_install --version "$VERSION_UNDER_TEST"
	assert_status_zero || return 1
	assert_output_contains 'service skipped: systemctl --user daemon-reload was refused' || return 1
	assert_output_contains '--no-service' || return 1
	assert_service_log_contains 'systemctl --user daemon-reload' || return 1
	assert_service_log_not_contains 'systemctl --user enable' || return 1
	assert_path_present "$(service_unit_path)" || return 1
	if [ ! -x "$(installed_binary_path)" ]; then
		fail_msg "the degraded run must leave the installed binary in place: $(installed_binary_path)"
		show_output
		return 1
	fi
}

# R3-003: an identical unit that is enabled but currently INACTIVE was stopped on
# purpose, so a re-run must not start it again. The installer reads the state, names
# the command that starts it, and touches nothing: no daemon-reload, no enable --now,
# no restart.
case_stopped_service_is_left_stopped() {
	run_install --version "$VERSION_UNDER_TEST"
	assert_status_zero || return 1
	rm -f "$SERVICE_LOG"
	SERVICE_ENABLED_STATE="enabled"
	SERVICE_ACTIVE_STATE="inactive"

	run_install --version "$VERSION_UNDER_TEST"
	assert_status_zero || return 1
	assert_output_contains 'enabled but NOT running: it was stopped on purpose' || return 1
	assert_output_contains 'systemctl --user start crm-ai-business.service' || return 1
	assert_service_log_contains 'systemctl --user is-enabled crm-ai-business.service' || return 1
	assert_service_log_contains 'systemctl --user is-active crm-ai-business.service' || return 1
	assert_service_log_not_contains 'systemctl --user enable --now' || return 1
	assert_service_log_not_contains 'systemctl --user daemon-reload' || return 1
	assert_service_log_not_contains 'systemctl --user restart' || return 1
	assert_path_present "$(service_unit_path)" || return 1
}

# R4-003: an upgrade replaces the binary at the same path while the unit stays
# byte-identical, and `enable --now` on an already-active unit does NOT restart it,
# so without the restart the host keeps serving the OLD binary. The restart happens
# on the upgrade and NOT on a re-run that changed nothing (the idempotent case pins
# that side).
# A service that CRASHED is not a service the operator stopped: systemd keeps a
# failed unit `enabled` while is-active reports `failed`, and the baseline brought
# it back on every run (`enable --now`). Treating it as "stopped on purpose" would
# leave a dead service behind a message that blames the operator.
case_failed_service_is_started_again() {
	run_install --version "$VERSION_UNDER_TEST"
	assert_status_zero || return 1
	rm -f "$SERVICE_LOG"
	# The unit is current and enabled; the process crashed or hit its start limit.
	SERVICE_ENABLED_STATE="enabled"
	SERVICE_ACTIVE_STATE="failed"
	run_install --version "$VERSION_UNDER_TEST"
	assert_status_zero || return 1
	assert_output_contains "systemd reports 'failed'" || return 1
	assert_output_contains "brings it back" || return 1
	assert_output_contains "started the failed service again" || return 1
	assert_output_not_contains "stopped on purpose" || return 1
	assert_service_log_contains 'systemctl --user start crm-ai-business.service' || return 1
}

# Every re-run path must still retry linger: it is about the USER session, not the
# unit, and an operator whose linger never took effect has no other warning.
case_linger_is_retried_on_a_rerun() {
	run_install --version "$VERSION_UNDER_TEST"
	assert_status_zero || return 1
	rm -f "$SERVICE_LOG"
	run_install --version "$VERSION_UNDER_TEST"
	assert_status_zero || return 1
	assert_service_log_contains 'loginctl enable-linger' || return 1
}

# A unit the operator DISABLED that gets restarted by an upgrade must be enabled
# too: `restart` starts it, it does not survive a reboot.
case_disabled_unit_is_enabled_when_the_binary_changed() {
	run_install --version "$VERSION_UNDER_TEST"
	assert_status_zero || return 1
	# An older release at the destination, exactly like the upgrade case above: the
	# next run rewrites the binary, which is what makes it touch a live service.
	printf '#!/usr/bin/env bash\nprintf "crm-ai-business 0.9.0\\n"\n' >"$(installed_binary_path)"
	rm -f "$SERVICE_LOG"
	SERVICE_ENABLED_STATE="disabled"
	SERVICE_ACTIVE_STATE="inactive"

	run_install --version "$VERSION_UNDER_TEST"
	assert_status_zero || return 1
	assert_service_log_contains 'systemctl --user enable crm-ai-business.service' || return 1
	assert_service_log_contains 'systemctl --user restart crm-ai-business.service' || return 1
	assert_output_contains "the unit was disabled, so this run enabled it again" || return 1
}

# A refused enable on an INSTALLED unit must not advise --no-service: that is the
# vocabulary for a service that was never written, and the unit is right there.
case_enable_refusal_does_not_advise_no_service() {
	run_install --version "$VERSION_UNDER_TEST"
	assert_status_zero || return 1
	printf '#!/usr/bin/env bash\nprintf "crm-ai-business 0.9.0\\n"\n' >"$(installed_binary_path)"
	rm -f "$SERVICE_LOG"
	SERVICE_ENABLED_STATE="disabled"
	SERVICE_ACTIVE_STATE="inactive"
	FAKE_SYSTEMCTL_ENABLE_EXIT=1

	run_install --version "$VERSION_UNDER_TEST"
	assert_status_zero || return 1
	assert_output_contains "will not come back after a reboot" || return 1
	assert_output_not_contains "re-run with --no-service to skip the service explicitly" || return 1
	# Decided contract: a refused `enable` does NOT cancel the restart. Serving the new
	# binary now is worth more than boot persistence that a missing/enabled unit cannot
	# give, and the warning already names the reboot cost. Pinned here so the decision
	# cannot change by accident.
	assert_service_log_contains 'systemctl --user restart crm-ai-business.service' || return 1
}


case_upgrade_restarts_the_service() {
	run_install --version "$VERSION_UNDER_TEST"
	assert_status_zero || return 1
	# An older release at the destination: this run rewrites the binary at the same
	# path and renders the very same unit, which is the normal upgrade path.
	printf '#!/usr/bin/env bash\nprintf "crm-ai-business 0.9.0\\n"\n' >"$(installed_binary_path)"
	rm -f "$SERVICE_LOG"

	run_install --version "$VERSION_UNDER_TEST"
	assert_status_zero || return 1
	assert_output_contains 'upgrading' || return 1
	assert_output_contains 'restarted the service so it takes the binary this run wrote' || return 1
	assert_service_log_contains 'systemctl --user restart crm-ai-business.service' || return 1
	assert_service_log_order 'systemctl --user daemon-reload' 'systemctl --user restart crm-ai-business.service' || return 1
	# Linger is retried on EVERY re-run branch, not only on the stopped one: an operator
	# whose linger never took effect has no other warning.
	assert_service_log_contains 'loginctl enable-linger' || return 1
	# `enable --now` on an active unit is exactly what does not restart it.
	assert_service_log_not_contains 'systemctl --user enable --now' || return 1
}

# R4-003 + R4-002: a restart that the service manager refuses leaves the host serving
# the OLD binary, so the warning must say the service is installed but not running and
# name the Linux command that brings it back — never the --no-service advice, because
# the service is already installed.
case_upgrade_restart_failure_names_the_recovery_command() {
	run_install --version "$VERSION_UNDER_TEST"
	assert_status_zero || return 1
	printf '#!/usr/bin/env bash\nprintf "crm-ai-business 0.9.0\\n"\n' >"$(installed_binary_path)"
	rm -f "$SERVICE_LOG"
	FAKE_SYSTEMCTL_RESTART_EXIT=1

	run_install --version "$VERSION_UNDER_TEST"
	assert_status_zero || return 1
	assert_service_log_contains 'systemctl --user restart crm-ai-business.service' || return 1
	assert_output_contains 'the service is installed but NOT running' || return 1
	assert_output_contains 'systemctl --user restart crm-ai-business.service' || return 1
	assert_output_not_contains '--no-service' || return 1
	assert_path_present "$(installed_binary_path)" || return 1
}

# R3-005: a host with systemd but no logind client still installs the unit: the
# linger step degrades to one warning that names the command, and the run exits 0.
case_missing_loginctl_warns_and_keeps_the_unit() {
	local dir="${SANDBOX}/no-loginctl"

	build_path_without_loginctl "$dir" || return 1
	STUB_DIR="$dir"
	HERMETIC_PATH=1

	run_install --version "$VERSION_UNDER_TEST"
	assert_status_zero || return 1
	assert_output_contains 'loginctl was not found' || return 1
	assert_output_contains 'stop when your last session on this host ends' || return 1
	assert_output_contains 'loginctl enable-linger' || return 1
	assert_service_log_contains 'systemctl --user enable --now crm-ai-business.service' || return 1
	assert_path_present "$(service_unit_path)" || return 1
	if [ ! -x "$(installed_binary_path)" ]; then
		fail_msg "the binary must be installed even when linger cannot be enabled"
		show_output
		return 1
	fi
}

# R3-005 + R1-linger-nonfailure: a refused `enable-linger` keeps the exit code at 0
# (the binary and the unit are the contract) but the warning states the consequence
# — the service dies at logout — and gives the exact command that fixes it, so the
# exit code cannot be read as a complete success.
case_rejected_linger_warns_with_the_consequence() {
	FAKE_LOGINCTL_EXIT=1

	run_install --version "$VERSION_UNDER_TEST"
	assert_status_zero || return 1
	assert_output_contains 'loginctl enable-linger' || return 1
	assert_output_contains 'was refused' || return 1
	assert_output_contains 'stop when your last session on this host ends' || return 1
	assert_output_contains 'answers only while somebody is logged in' || return 1
	assert_output_contains 'fix it with exactly: loginctl enable-linger' || return 1
	assert_path_present "$(service_unit_path)" || return 1
}

# The unit the installer writes and the template committed in the repository are the
# same bytes for the default paths: that check is what keeps the embedded copy (the
# script is fetched and run on its own) from drifting away from the versioned unit.
case_unit_matches_the_versioned_template() {
	local unit="" template="${ROOT}/scripts/crm-ai-business.service"
	unit="$(service_unit_path)"

	if [ ! -f "$template" ]; then
		fail_msg "expected the versioned unit template at ${template}"
		return 1
	fi
	run_install --version "$VERSION_UNDER_TEST"
	assert_status_zero || return 1
	if ! cmp -s "$template" "$unit"; then
		fail_msg "the installed unit and ${template} differ (the embedded copy drifted):"
		diff "$template" "$unit" | sed 's/^/      | /' >&2
		return 1
	fi
	return 0
}

# Paths follow XDG: with XDG_CONFIG_HOME set, both the unit and the env file land
# under it, and an env file outside $HOME keeps its absolute path in the unit (%h
# means the home and nothing else).
case_service_paths_follow_xdg_config_home() {
	local config="${SANDBOX}/xdg" unit="" envfile=""
	XDG_CONFIG_FOR_TEST="$config"
	unit="${config}/systemd/user/crm-ai-business.service"
	envfile="${config}/crm-ai-business/env"

	run_install --version "$VERSION_UNDER_TEST"
	assert_status_zero || return 1
	assert_file_contains "$unit" 'ExecStart=%h/.local/bin/crm-ai-business' || return 1
	assert_file_contains "$unit" "EnvironmentFile=${envfile}" || return 1
	assert_file_mode "$envfile" 600 || return 1
	assert_path_absent "${SANDBOX}/home/.config/systemd" || return 1
	return 0
}

# R3-001/R3-003/R3-004: the requirement set the header and the `Requires:` line of
# --help declare is exactly the one the installer needs. This case builds a PATH that
# holds ONLY those tools (as symlinks, like the other hermetic paths) plus the stubs of
# the host's service managers, and runs the whole service step on both platforms: the
# Linux re-run reaches `cmp`, the macOS agent reaches `id`, and any tool the script
# started that the declaration omits would fail with "command not found".
case_service_step_needs_only_declared_tools() {
	local dir="${SANDBOX}/declared-tools"

	build_path_with_declared_tools "$dir" || return 1
	STUB_DIR="$dir"
	HERMETIC_PATH=1

	run_install --version "$VERSION_UNDER_TEST"
	assert_status_zero || return 1
	assert_output_contains 'wrote the unit' || return 1
	assert_service_log_contains 'systemctl --user enable --now crm-ai-business.service' || return 1
	assert_service_log_contains 'loginctl enable-linger' || return 1
	# A re-run over an installed unit renders it and compares it with `cmp`.
	run_install --version "$VERSION_UNDER_TEST"
	assert_status_zero || return 1
	assert_output_contains 'unit already installed and identical' || return 1

	# The macOS agent: `id -u` names the GUI domain and `cmp` compares the plist.
	use_darwin
	run_install --version "$VERSION_UNDER_TEST"
	assert_status_zero || return 1
	assert_output_contains 'wrote the launch agent' || return 1
	assert_service_log_contains 'launchctl bootstrap gui/' || return 1
	assert_path_present "$(launchd_plist_path)" || return 1
}

# A fresh macOS install writes the LaunchAgent under ~/Library/LaunchAgents — never
# /Library and never with root — bakes the operator's LIVE env assignments into it
# (launchd has no EnvironmentFile), creates the log directory and loads the agent
# into the user's GUI domain.
case_launchd_plist_installed() {
	local plist="" envfile=""
	plist="$(launchd_plist_path)"
	envfile="$(service_env_path)"

	use_darwin
	mkdir -p "$(dirname "$envfile")"
	printf '# operator values\nMCP_DB_PATH=%s/db/crm.db\nMCP_PORT=3111\n' "$SANDBOX" >"$envfile"

	run_install --version "$VERSION_UNDER_TEST"
	assert_status_zero || return 1
	assert_output_contains 'wrote the launch agent' || return 1
	assert_file_contains "$plist" '<key>Label</key>' || return 1
	assert_file_contains "$plist" '<string>com.crm-ai-business.server</string>' || return 1
	assert_file_contains "$plist" "<string>${SANDBOX}/home/.local/bin/crm-ai-business</string>" || return 1
	assert_file_contains "$plist" '<key>RunAtLoad</key>' || return 1
	# KeepAlive.SuccessfulExit=false is the analogue of systemd's Restart=on-failure.
	assert_file_contains "$plist" '<key>SuccessfulExit</key>' || return 1
	assert_file_contains "$plist" '<false/>' || return 1
	assert_file_contains "$plist" "<string>$(launchd_log_dir)/crm-ai-business.out.log</string>" || return 1
	assert_file_contains "$plist" "<string>$(launchd_log_dir)/crm-ai-business.err.log</string>" || return 1
	assert_file_contains "$plist" '<key>EnvironmentVariables</key>' || return 1
	assert_file_contains "$plist" '<key>MCP_DB_PATH</key>' || return 1
	assert_file_contains "$plist" "<string>${SANDBOX}/db/crm.db</string>" || return 1
	assert_file_contains "$plist" '<string>3111</string>' || return 1
	assert_file_mode "$plist" 600 || return 1
	if [ ! -d "$(launchd_log_dir)" ]; then
		fail_msg "expected the log directory $(launchd_log_dir) to be created"
		return 1
	fi
	assert_service_log_contains 'launchctl bootstrap gui/' || return 1
	# A fresh install loads a job that was not loaded: nothing to boot out.
	assert_service_log_not_contains 'launchctl bootout' || return 1
	return 0
}

# Running the installer again over an identical agent and an unchanged binary
# rewrites nothing and does NOT reload it: a reload on every run would restart a
# serving host on every reinstall. A comment added to the env file does not make
# the plist differ, because only live assignments are baked in.
case_launchd_plist_is_idempotent() {
	local plist="" envfile=""
	plist="$(launchd_plist_path)"
	envfile="$(service_env_path)"

	use_darwin
	run_install --version "$VERSION_UNDER_TEST"
	assert_status_zero || return 1
	cp "$plist" "${SANDBOX}/plist.before"
	printf '# operator note: leave this line alone\n' >>"$envfile"
	rm -f "$CURL_LOG" "$SERVICE_LOG"

	run_install --version "$VERSION_UNDER_TEST"
	assert_status_zero || return 1
	assert_output_contains "already version ${VERSION_UNDER_TEST}" || return 1
	assert_output_contains 'agent already installed and identical' || return 1
	# No binary change, so no reload: this line is the R4-002 boundary in the other
	# direction, and it is asserted, not assumed.
	assert_output_contains 'not reloading it: neither the environment nor the binary changed' || return 1
	assert_no_download || return 1
	assert_service_not_invoked || return 1
	assert_path_present "${SANDBOX}/plist.before" || return 1
	if ! cmp -s "$plist" "${SANDBOX}/plist.before"; then
		fail_msg "the second run rewrote the launch agent; it must stay byte-identical"
		return 1
	fi
	assert_file_contains "$envfile" 'operator note: leave this line alone' || return 1
	return 0
}

# R4-002: the plist carries no version, so an upgrade that rewrites the binary at
# the same path renders an IDENTICAL agent. KeepAlive never restarts a healthy
# process, so leaving it untouched would keep the OLD binary serving while the run
# reports a successful upgrade: identical plist plus a rewritten binary reloads the
# agent, and says so.
case_launchd_failed_reload_loads_the_previous_agent_back() {
	local plist=""
	plist="$(launchd_plist_path)"

	use_darwin
	run_install --version "$VERSION_UNDER_TEST"
	assert_status_zero || return 1
	cp "$plist" "${SANDBOX}/plist.before"
	# An older release at the destination: the next run rewrites the binary at the
	# same path while rendering the very same plist, so it takes the reload branch.
	printf '#!/usr/bin/env bash\nprintf "crm-ai-business 0.9.0\\n"\n' >"${SANDBOX}/home/.local/bin/crm-ai-business"
	rm -f "$SERVICE_LOG"

	# The reload fails in BOTH of its forms (a first-use bootstrap failure plus a
	# refusing legacy load), which is what a host whose GUI domain is unreachable
	# looks like. The agent was already booted out, so the installer has to load the
	# unchanged plist back; the second bootstrap is allowed through by the marker.
	FAKE_LAUNCHCTL_BOOTSTRAP_ONCE_EXIT=1
	FAKE_LAUNCHCTL_LOAD_EXIT=1
	run_install --version "$VERSION_UNDER_TEST"
	FAKE_LAUNCHCTL_BOOTSTRAP_ONCE_EXIT=""
	FAKE_LAUNCHCTL_LOAD_EXIT=""

	assert_status_zero || return 1
	assert_output_contains 'the previous agent is serving again' || return 1
	assert_service_log_order 'launchctl bootout' 'launchctl bootstrap' || return 1
	if ! grep -q 'launchctl load' "$SERVICE_LOG" 2>/dev/null; then
		fail_msg "expected the legacy load fallback to be attempted; the log holds:"
		sed 's/^/      | /' "$SERVICE_LOG" >&2
		return 1
	fi
	assert_path_present "${SANDBOX}/plist.before" || return 1
	if ! cmp -s "$plist" "${SANDBOX}/plist.before"; then
		fail_msg "the failed reload rewrote the agent; the plist had to stay byte-identical"
		return 1
	fi
	return 0
}

case_launchd_identical_plist_reloads_on_binary_change() {
	local plist=""
	plist="$(launchd_plist_path)"

	use_darwin
	run_install --version "$VERSION_UNDER_TEST"
	assert_status_zero || return 1
	cp "$plist" "${SANDBOX}/plist.before"
	# An older release at the destination: the next run rewrites the binary at the
	# same path while rendering the very same plist.
	printf '#!/usr/bin/env bash\nprintf "crm-ai-business 0.9.0\\n"\n' >"${SANDBOX}/home/.local/bin/crm-ai-business"
	rm -f "$SERVICE_LOG"

	run_install --version "$VERSION_UNDER_TEST"
	assert_status_zero || return 1
	assert_output_contains 'agent already installed and identical' || return 1
	assert_output_contains 'reloading the agent so it takes the binary this run wrote' || return 1
	assert_service_log_order 'launchctl bootout' 'launchctl bootstrap' || return 1
	assert_path_present "${SANDBOX}/plist.before" || return 1
	if ! cmp -s "$plist" "${SANDBOX}/plist.before"; then
		fail_msg "the reload must not rewrite the agent: only the job changes"
		return 1
	fi
	return 0
}

# R2-001/R4-002: when the reload of an installed agent fails in BOTH of its forms,
# the agent IS installed and this run took it down. The warning must not read like the
# `--no-service` path: it says "installed but NOT running", names the reason and gives
# the macOS command that brings the agent back.
case_launchd_reload_failure_names_the_recovery_command() {
	use_darwin
	run_install --version "$VERSION_UNDER_TEST"
	assert_status_zero || return 1
	# A different release at the destination takes the reload branch; both load forms
	# refuse, so even the rollback's load of the unchanged plist fails.
	printf '#!/usr/bin/env bash\nprintf "crm-ai-business 0.9.0\\n"\n' >"$(installed_binary_path)"
	FAKE_LAUNCHCTL_BOOTSTRAP_EXIT=1
	FAKE_LAUNCHCTL_LOAD_EXIT=1

	run_install --version "$VERSION_UNDER_TEST"
	assert_status_zero || return 1
	assert_output_contains 'the service is installed but NOT running' || return 1
	assert_output_contains "launchctl kickstart -k gui/$(id -u)/com.crm-ai-business.server" || return 1
	assert_output_not_contains '--no-service' || return 1
}

# R2-002: the copy of the previous agent this run takes lives in the scratch directory
# the EXIT trap removes, so no warning may announce it as available: an operator who
# reads that path after the run finds nothing. The branch that used to do it needs an
# I/O failure mid-run (the restore copy itself fails) and no hermetic case can force
# one, so the guard is structural: the warning lines of install.sh never name the
# scratch copy, and the preserved copy has a stable name next to the agent.
case_no_warning_announces_the_scratch_plist_copy() {
	local offenders=""

	# A message is a line that hands text to the operator: `info`, a warn_* helper or
	# a printf. Such a line must never interpolate the scratch copy.
	offenders="$(grep -n 'PLIST_BACKUP' "$INSTALLER" | grep -E '(info|printf|warn_service_[a-z_]+) ' || true)"
	if [ -n "$offenders" ]; then
		fail_msg "a warning names the scratch copy the EXIT trap removes; it must name the preserved copy instead:"
		printf '%s\n' "$offenders" | sed 's/^/      | /' >&2
		return 1
	fi
	if ! grep -Fq 'PLIST_NAME}.previous' "$INSTALLER"; then
		fail_msg "the preserved copy of the previous agent must live under a stable name, not in \$TMPDIR"
		return 1
	fi
	return 0
}

# R4-001: a replaced agent whose new job refuses to load must never leave the host
# with no agent serving and the previous plist gone. The copy taken before the
# overwrite goes back, ITS job is loaded again, the reason is named together with
# --no-service, and the run still exits 0.
case_launchd_replace_failure_restores_the_previous_plist() {
	local plist=""
	plist="$(launchd_plist_path)"

	use_darwin
	mkdir -p "$(dirname "$plist")"
	printf '<?xml version="1.0"?>\n<plist version="1.0"><dict><key>Label</key><string>previous.agent</string></dict></plist>\n' >"$plist"
	# Both load forms refuse the NEW plist; the rollback's own bootstrap — the second
	# one of the run — is allowed through, which is the case of a host whose launchd
	# works and simply rejects this candidate.
	FAKE_LAUNCHCTL_BOOTSTRAP_ONCE_EXIT=5
	FAKE_LAUNCHCTL_LOAD_EXIT=5

	run_install --version "$VERSION_UNDER_TEST" --force
	assert_status_zero || return 1
	assert_output_contains 'launchctl could not load' || return 1
	assert_output_contains "restored the previous launch agent: ${plist}" || return 1
	assert_output_contains 'The previous agent was restored at' || return 1
	assert_output_contains '--no-service' || return 1
	assert_file_contains "$plist" 'previous.agent' || return 1
	if grep -Fq '<string>com.crm-ai-business.server</string>' "$plist"; then
		fail_msg "the refused agent is still in place; the previous plist had to be restored"
		return 1
	fi
	return 0
}

# An agent that differs from the one this installer writes is never overwritten
# without --force, and the refusal comes BEFORE the env file is created. --force
# re-renders it and boots the loaded job out before bootstrapping the new one.
case_launchd_conflicting_plist_requires_force() {
	local plist=""
	plist="$(launchd_plist_path)"

	use_darwin
	mkdir -p "$(dirname "$plist")"
	printf '<?xml version="1.0"?>\n<plist version="1.0"><dict><key>Label</key><string>hand.written</string></dict></plist>\n' >"$plist"

	run_install --version "$VERSION_UNDER_TEST"
	assert_status_nonzero || return 1
	assert_output_contains 'a different launch agent already exists' || return 1
	assert_output_contains '--force' || return 1
	# The refusal names why a merely edited env file also lands here.
	assert_output_contains 'bakes the environment file in' || return 1
	assert_file_contains "$plist" 'hand.written' || return 1
	assert_path_absent "$(service_env_path)" || return 1
	assert_service_not_invoked || return 1

	run_install --version "$VERSION_UNDER_TEST" --force
	assert_status_zero || return 1
	assert_output_contains 'replacing the existing launch agent' || return 1
	assert_output_contains 'wrote the launch agent' || return 1
	if grep -Fq 'hand.written' "$plist"; then
		fail_msg "expected --force to re-render the agent, but it still holds its old content"
		return 1
	fi
	assert_service_log_order 'launchctl bootout' 'launchctl bootstrap' || return 1
	return 0
}

# --dry-run on macOS prints the whole plan, including the agent, and performs none
# of it: no plist, no log directory, no env file, no launchctl call.
case_launchd_dry_run_writes_nothing() {
	local plist=""
	plist="$(launchd_plist_path)"

	use_darwin
	run_install --version "$VERSION_UNDER_TEST" --dry-run
	assert_status_zero || return 1
	assert_output_contains 'service:        user-level launchd agent' || return 1
	assert_output_contains "${plist} (absent: would be written)" || return 1
	assert_output_contains 'baked env:' || return 1
	assert_output_contains 'would: run launchctl bootstrap gui/<uid>' || return 1
	assert_output_contains 'would: run launchctl bootout gui/<uid>' || return 1
	assert_path_absent "${SANDBOX}/home/Library" || return 1
	assert_path_absent "${SANDBOX}/home/.config" || return 1
	assert_path_absent "${SANDBOX}/home/.local/bin" || return 1
	assert_service_not_invoked || return 1
	assert_dir_empty "${SANDBOX}/tmp" || return 1
	return 0
}

# --no-service on macOS installs the binary and writes NO plist: it is the flag that
# makes the service step disappear instead of degrading.
case_launchd_no_service_writes_no_plist() {
	use_darwin

	run_install --version "$VERSION_UNDER_TEST" --no-service
	assert_status_zero || return 1
	assert_output_contains 'skipped (--no-service)' || return 1
	if [ ! -x "${SANDBOX}/home/.local/bin/crm-ai-business" ]; then
		fail_msg "expected the binary at ${SANDBOX}/home/.local/bin/crm-ai-business"
		show_output
		return 1
	fi
	assert_path_absent "${SANDBOX}/home/Library" || return 1
	assert_path_absent "${SANDBOX}/home/.config" || return 1
	assert_service_not_invoked || return 1
	return 0
}

# A macOS host with no launchctl must DEGRADE, not fail: the binary is installed,
# nothing is written under ~/Library, and the run exits 0 with a warning that names
# what is missing and which flag skips the service. The PATH is private here, because
# `command -v launchctl` would otherwise find the stub on Linux and the host's real
# launchctl on macOS.
case_launchd_missing_launchctl_degrades() {
	STUB_DIR="$NO_SERVICE_TOOLS_PATH"
	HERMETIC_PATH=1
	use_darwin

	run_install --version "$VERSION_UNDER_TEST"
	assert_status_zero || return 1
	assert_output_contains 'service skipped: launchctl was not found' || return 1
	assert_output_contains '--no-service' || return 1
	assert_path_absent "${SANDBOX}/home/Library" || return 1
	assert_path_absent "${SANDBOX}/home/.config" || return 1
	assert_service_not_invoked || return 1
	if [ ! -x "${SANDBOX}/home/.local/bin/crm-ai-business" ]; then
		fail_msg "the degraded run must leave the installed binary in place, naming it"
		show_output
		return 1
	fi
	assert_output_contains 'is installed' || return 1
	return 0
}

# A path a plist cannot carry (a tab here: XML 1.0 forbids the control characters)
# is a skipped service, never a failed installation — the same policy T2 applies to
# the destinations systemd cannot carry.
case_launchd_unfit_destination_degrades() {
	local dir=""
	dir="${SANDBOX}/inst$(printf '\t')all"

	use_darwin
	run_install --version "$VERSION_UNDER_TEST" --dry-run --install-dir "$dir"
	assert_status_zero || return 1
	assert_output_contains 'skipped: the installed binary path contains a control character' || return 1
	assert_output_contains 'a plist cannot carry' || return 1
	assert_path_absent "$dir" || return 1
	assert_path_absent "${SANDBOX}/home/Library" || return 1
	assert_service_not_invoked || return 1

	run_install --version "$VERSION_UNDER_TEST" --install-dir "$dir"
	assert_status_zero || return 1
	if [ ! -x "${dir}/crm-ai-business" ]; then
		fail_msg "expected the binary at ${dir}/crm-ai-business"
		show_output
		return 1
	fi
	assert_output_contains 'service skipped: the installed binary path contains a control character' || return 1
	assert_output_contains '--no-service' || return 1
	assert_path_absent "${SANDBOX}/home/Library" || return 1
	assert_path_absent "${SANDBOX}/home/.config" || return 1
	assert_service_not_invoked || return 1
	return 0
}

# An env file launchd would only half-read is never guessed at: the three ways it
# can be uncarryable — a line that is not an assignment, a key assigned twice, a
# value with a control character — each skip the agent with the reason, leave the
# binary installed and write nothing. Half of an environment is a different
# configuration from the one the operator wrote.
case_launchd_unreadable_env_degrades() {
	local envfile=""
	envfile="$(service_env_path)"

	use_darwin
	mkdir -p "$(dirname "$envfile")"

	printf 'MCP_PORT=3200\nnot an assignment\n' >"$envfile"
	run_install --version "$VERSION_UNDER_TEST"
	assert_status_zero || return 1
	assert_output_contains 'service skipped: the environment file line 2 is not a KEY=value assignment' || return 1
	assert_path_absent "$(launchd_plist_path)" || return 1
	assert_service_not_invoked || return 1

	printf 'MCP_PORT=1\nMCP_PORT=2\n' >"$envfile"
	run_install --version "$VERSION_UNDER_TEST"
	assert_status_zero || return 1
	assert_output_contains 'assigns MCP_PORT more than once' || return 1
	assert_path_absent "$(launchd_plist_path)" || return 1

	printf 'MCP_PORT=1%s2\n' "$(printf '\t')" >"$envfile"
	run_install --version "$VERSION_UNDER_TEST"
	assert_status_zero || return 1
	assert_output_contains 'a value containing a control character a plist cannot carry' || return 1
	assert_path_absent "$(launchd_plist_path)" || return 1
	if [ ! -x "${SANDBOX}/home/.local/bin/crm-ai-business" ]; then
		fail_msg "the degraded runs must leave the installed binary in place"
		show_output
		return 1
	fi
	return 0
}

# An unwritable LaunchAgents directory is the third named degradation trigger: the
# binary is installed, the reason names both the destination and the nearest
# existing path, and nothing is written.
case_launchd_unwritable_launch_agents_degrades() {
	local library=""
	library="${SANDBOX}/home/Library"

	if [ "$(id -u)" -eq 0 ]; then
		printf '      (skipped: running as root, where mode bits do not deny writes)\n' >&2
		return 0
	fi
	use_darwin
	mkdir -p "$library"
	chmod 500 "$library"

	run_install --version "$VERSION_UNDER_TEST"
	chmod 700 "$library"
	assert_status_zero || return 1
	assert_output_contains 'service skipped: the LaunchAgents directory' || return 1
	assert_output_contains 'cannot be created' || return 1
	assert_output_contains '--no-service' || return 1
	assert_path_absent "$(launchd_plist_path)" || return 1
	assert_service_not_invoked || return 1
	if [ ! -x "${SANDBOX}/home/.local/bin/crm-ai-business" ]; then
		fail_msg "the degraded run must leave the installed binary in place, naming it"
		show_output
		return 1
	fi
	return 0
}

# `bootstrap` is the modern form; a launchctl that predates it (or refuses it) gets
# the legacy `load -w` instead of a dead agent.
case_launchd_falls_back_to_legacy_load() {
	FAKE_LAUNCHCTL_BOOTSTRAP_EXIT=5
	use_darwin

	run_install --version "$VERSION_UNDER_TEST"
	assert_status_zero || return 1
	assert_output_contains 'launchctl bootstrap' || return 1
	assert_output_contains "trying the legacy 'launchctl load -w" || return 1
	assert_service_log_contains 'launchctl load -w' || return 1
	if [ ! -f "$(launchd_plist_path)" ]; then
		fail_msg "expected the agent to be on disk even when bootstrap is refused"
		return 1
	fi
	return 0
}

# When neither form loads the agent, the run is a refusal that names the plist, the
# domain to inspect and the log: the plist is on disk but nothing is serving.
case_launchd_load_failure_degrades_without_leaving_a_plist_installed() {
	local plist=""
	plist="$(launchd_plist_path)"

	FAKE_LAUNCHCTL_BOOTSTRAP_EXIT=5
	FAKE_LAUNCHCTL_LOAD_EXIT=5
	use_darwin

	# A fresh install whose agent cannot be loaded must degrade, not die: the binary is
	# installed, the reason and --no-service are named, and the run exits 0. The plist it
	# wrote goes away, because leaving it makes the NEXT run see an identical agent and
	# report success without ever loading one.
	run_install --version "$VERSION_UNDER_TEST"
	FAKE_LAUNCHCTL_BOOTSTRAP_EXIT=""
	FAKE_LAUNCHCTL_LOAD_EXIT=""

	assert_status_zero || return 1
	assert_output_contains 'launchctl could not load' || return 1
	assert_output_contains '--no-service' || return 1
	assert_path_absent "$plist" || return 1

	# And the retry really installs it: nothing about the failed run made it "current".
	run_install --version "$VERSION_UNDER_TEST"
	assert_status_zero || return 1
	if [ ! -f "$plist" ]; then
		fail_msg "expected the re-run to install the agent again at ${plist}"
		return 1
	fi
	return 0
}

# The agent the installer writes and the template committed in the repository are the
# same bytes for the default paths and an untouched env file: that check is what keeps
# the embedded copy (the script is fetched and run on its own) from drifting away from
# the versioned agent. launchd has no `%h`, so the template writes the home as
# __HOME__; only the placeholder that OPENS a path (`__HOME__/`) is substituted, so
# the sentence that documents the placeholder in the template survives the diff.
case_launchd_plist_matches_the_versioned_template() {
	local plist="" template="${ROOT}/scripts/crm-ai-business.plist" expected=""
	plist="$(launchd_plist_path)"
	expected="${SANDBOX}/expected.plist"

	if [ ! -f "$template" ]; then
		fail_msg "expected the versioned agent template at ${template}"
		return 1
	fi
	use_darwin
	run_install --version "$VERSION_UNDER_TEST"
	assert_status_zero || return 1
	sed "s|__HOME__/|${SANDBOX}/home/|g" "$template" >"$expected"
	if ! cmp -s "$expected" "$plist"; then
		fail_msg "the installed agent and ${template} differ (the embedded copy drifted):"
		diff "$expected" "$plist" | sed 's/^/      | /' >&2
		return 1
	fi
	return 0
}

case_unwritable_install_dir_aborts() {
	local dir="${SANDBOX}/readonly"
	if [ "$(id -u)" -eq 0 ]; then
		printf '      (skipped: running as root, where mode bits do not deny writes)\n' >&2
		return 0
	fi
	mkdir -p "$dir"
	chmod 500 "$dir"
	run_install --version "$VERSION_UNDER_TEST" --install-dir "$dir"
	chmod 700 "$dir"
	assert_status_nonzero || return 1
	assert_output_contains 'is not writable' || return 1
	assert_output_contains "$dir" || return 1
	assert_no_download || return 1
}

# S7/T5: the optional skill step never runs without consent. A run with no
# terminal and no flag writes nothing and says how to do it.
case_skill_without_consent_writes_nothing() {
	run_install --version "$VERSION_UNDER_TEST"
	assert_status_zero || return 1
	assert_path_absent "$(skill_path)" || return 1
	assert_output_contains "no consent was given" || return 1
	assert_output_contains "--install-skill" || return 1
}

# S7/T5: --install-skill IS the consent and copies the versioned template
# byte-for-byte. The template of record lives in the repository; the embedded
# copy cannot drift unnoticed.
case_install_skill_flag_writes_the_versioned_template() {
	run_install --version "$VERSION_UNDER_TEST" --install-skill
	assert_status_zero || return 1
	assert_path_present "$(skill_path)" || return 1
	if ! cmp -s "$(skill_template)" "$(skill_path)"; then
		fail_msg "the installed skill is not byte-identical to $(skill_template)"
		diff "$(skill_template)" "$(skill_path)" | sed 's/^/      | /' >&2
		return 1
	fi
	assert_output_contains "skill: installed the versioned template at $(skill_path)" || return 1
}

# Idempotent like the unit and the plist: an identical file is left untouched.
case_install_skill_twice_leaves_it_untouched() {
	run_install --version "$VERSION_UNDER_TEST" --install-skill
	assert_status_zero || return 1
	run_install --version "$VERSION_UNDER_TEST" --install-skill
	assert_status_zero || return 1
	assert_output_contains "already installed and identical" || return 1
}

# Operator content is never clobbered silently: an edited skill is a refusal that
# names --force, and the file on disk is unchanged.
case_skill_edited_is_refused_without_force() {
	mkdir -p "$(dirname "$(skill_path)")"
	printf 'operator edited this\n' >"$(skill_path)"
	run_install --version "$VERSION_UNDER_TEST" --install-skill
	assert_status_nonzero || return 1
	assert_output_contains "--force" || return 1
	assert_file_contains "$(skill_path)" "operator edited this" || return 1
}

# With --force the edited file is replaced by the versioned template.
case_skill_edited_is_replaced_with_force() {
	mkdir -p "$(dirname "$(skill_path)")"
	printf 'operator edited this\n' >"$(skill_path)"
	run_install --version "$VERSION_UNDER_TEST" --install-skill --force
	assert_status_zero || return 1
	if ! cmp -s "$(skill_template)" "$(skill_path)"; then
		fail_msg "--force did not restore the versioned template"
		return 1
	fi
}

# --skip-skill writes nothing and does not ask.
case_skip_skill_writes_nothing_and_says_so() {
	run_install --version "$VERSION_UNDER_TEST" --skip-skill
	assert_status_zero || return 1
	assert_path_absent "$(skill_path)" || return 1
	assert_output_contains "skipped (--skip-skill)" || return 1
}

# The dry run plans the skill step and creates nothing: no directory, no prompt.
case_skill_dry_run_plans_without_writing() {
	run_install --version "$VERSION_UNDER_TEST" --dry-run
	assert_status_zero || return 1
	assert_output_contains "would ask:" || return 1
	assert_path_absent "$(skill_path)" || return 1
	run_install --version "$VERSION_UNDER_TEST" --dry-run --install-skill
	assert_status_zero || return 1
	assert_output_contains "would write $(skill_path)" || return 1
	assert_path_absent "$(skill_path)" || return 1
}

# The prompt answered at a terminal installs it.
case_skill_prompt_answered_yes_writes_it() {
	run_install_with_tty "y" --version "$VERSION_UNDER_TEST"
	if [ "${STATUS}" -eq 2 ]; then
		skip_case "no usable 'script' on this host"
		return 0
	fi
	assert_status_zero || return 1
	assert_path_present "$(skill_path)" || return 1
	assert_output_contains "skill: installed the versioned template at $(skill_path)" || return 1
}

# The prompt answered with anything else (or nothing) writes nothing.
case_skill_prompt_answered_no_writes_nothing() {
	run_install_with_tty "n" --version "$VERSION_UNDER_TEST"
	if [ "${STATUS}" -eq 2 ]; then
		skip_case "no usable 'script' on this host"
		return 0
	fi
	assert_status_zero || return 1
	assert_path_absent "$(skill_path)" || return 1
	assert_output_contains "no consent was given" || return 1
}

# R3-001 (review-eca9a1d1b4843d02): an EOF on an OPEN pty — the terminal exists but
# the input stream ends without an answer — is the branch neither prompt case above
# reaches: the read fails, so consent is refused and nothing is written.
case_skill_prompt_without_an_answer_writes_nothing() {
	run_install_with_tty "" --version "$VERSION_UNDER_TEST"
	if [ "${STATUS}" -eq 2 ]; then
		skip_case "no usable 'script' on this host"
		return 0
	fi
	assert_status_zero || return 1
	assert_path_absent "$(skill_path)" || return 1
	assert_output_contains "no consent was given" || return 1
	assert_output_contains "--install-skill" || return 1
}

# The step owns exactly one file: it must not drop scratch files or touch the
# operator's Hermes home beyond SKILL.md.
case_skill_step_writes_only_skill_md() {
	run_install --version "$VERSION_UNDER_TEST" --install-skill
	assert_status_zero || return 1
	local count=""
	count="$(find "$(dirname "$(skill_path)")" -mindepth 1 -maxdepth 1 | wc -l | tr -d ' ')"
	if [ "${count}" != "1" ]; then
		fail_msg "expected exactly one file in the skill directory, found ${count}"
		find "$(dirname "$(skill_path)")" -mindepth 1 -maxdepth 1 | sed 's/^/      | /'
		return 1
	fi
}

main() {
	WORK="$(mktemp -d "${TMPDIR:-/tmp}/install-test.XXXXXX")" || {
		printf 'FAIL - setup: could not create a temporary directory\n' >&2
		exit 1
	}
	STUBS="${WORK}/stubs"
	FIXTURES="${WORK}/fixtures"

	NO_SERVICE_TOOLS_PATH="${WORK}/path-without-service-tools"
	write_stubs || exit 1
	build_fixtures || exit 1

	run_case help_exits_zero case_help_exits_zero
	run_case unknown_flag_aborts case_unknown_flag_aborts
	run_case missing_version_aborts case_missing_version_aborts
	run_case version_from_environment_installs case_version_from_environment_installs
	run_case unsupported_os_aborts case_unsupported_os_aborts
	run_case unsupported_arch_aborts case_unsupported_arch_aborts
	run_case checksum_mismatch_aborts case_checksum_mismatch_aborts
	run_case checksums_missing_aborts case_checksums_missing_aborts
	run_case download_transport_failure_aborts case_download_transport_failure_aborts
	run_case download_timeout_failure_names_the_ceiling case_download_timeout_failure_names_the_ceiling
	run_case download_interrupted_transfer_is_retried case_download_interrupted_transfer_is_retried
	run_case download_local_write_failure_is_not_retried case_download_local_write_failure_is_not_retried
	run_case download_tls_failure_is_not_retried case_download_tls_failure_is_not_retried
	run_case download_unknown_exit_names_curl case_download_unknown_exit_names_curl
	run_case download_bounds_each_attempt case_download_bounds_each_attempt
	run_case download_timeout_flag_is_honoured case_download_timeout_flag_is_honoured
	run_case invalid_download_timeout_aborts case_invalid_download_timeout_aborts
	run_case help_documents_the_download_ceiling_from_one_constant case_help_documents_the_download_ceiling_from_one_constant
	run_case checksums_without_asset_line_aborts case_checksums_without_asset_line_aborts
	run_case dry_run_writes_nothing case_dry_run_writes_nothing
	run_case path_hint_with_trailing_slash case_path_hint_with_trailing_slash
	run_case happy_path_installs case_happy_path_installs
	run_case reinstall_same_version_is_noop case_reinstall_same_version_is_noop
	run_case darwin_arm64_asset_selected case_darwin_arm64_asset_selected
	run_case unwritable_install_dir_aborts case_unwritable_install_dir_aborts
	run_case transient_http_status_is_retried case_transient_http_status_is_retried
	run_case nontransient_http_status_is_not_retried case_nontransient_http_status_is_not_retried
	run_case probe_kills_the_child_it_started case_probe_kills_the_child_it_started
	run_case service_installed case_service_installed
	run_case service_paths_follow_xdg_config_home case_service_paths_follow_xdg_config_home
	run_case service_install_is_idempotent case_service_install_is_idempotent
	run_case service_conflicting_unit_requires_force case_service_conflicting_unit_requires_force
	run_case service_force_replaces_the_unit case_service_force_replaces_the_unit
	run_case dry_run_leaves_the_service_untouched case_dry_run_leaves_the_service_untouched
	run_case no_service_flag_writes_no_unit case_no_service_flag_writes_no_unit
	run_case missing_systemctl_degrades case_missing_systemctl_degrades
	run_case unfit_destination_skips_the_service case_unfit_destination_skips_the_service
	run_case rejected_unit_is_not_installed case_rejected_unit_is_not_installed
	run_case systemctl_refusal_degrades_the_service case_systemctl_refusal_degrades_the_service
	run_case stopped_service_is_left_stopped case_stopped_service_is_left_stopped
	run_case failed_service_is_started_again case_failed_service_is_started_again
	run_case linger_is_retried_on_a_rerun case_linger_is_retried_on_a_rerun
	run_case disabled_unit_is_enabled_when_the_binary_changed case_disabled_unit_is_enabled_when_the_binary_changed
	run_case enable_refusal_does_not_advise_no_service case_enable_refusal_does_not_advise_no_service
	run_case upgrade_restarts_the_service case_upgrade_restarts_the_service
	run_case upgrade_restart_failure_names_the_recovery_command case_upgrade_restart_failure_names_the_recovery_command
	run_case missing_loginctl_warns_and_keeps_the_unit case_missing_loginctl_warns_and_keeps_the_unit
	run_case rejected_linger_warns_with_the_consequence case_rejected_linger_warns_with_the_consequence
	run_case unit_matches_the_versioned_template case_unit_matches_the_versioned_template
	run_case service_step_needs_only_declared_tools case_service_step_needs_only_declared_tools
	run_case launchd_plist_installed case_launchd_plist_installed
	run_case launchd_plist_is_idempotent case_launchd_plist_is_idempotent
	run_case launchd_identical_plist_reloads_on_binary_change case_launchd_identical_plist_reloads_on_binary_change
	run_case launchd_failed_reload_loads_the_previous_agent_back case_launchd_failed_reload_loads_the_previous_agent_back
	run_case launchd_reload_failure_names_the_recovery_command case_launchd_reload_failure_names_the_recovery_command
	run_case launchd_replace_failure_restores_the_previous_plist case_launchd_replace_failure_restores_the_previous_plist
	run_case no_warning_announces_the_scratch_plist_copy case_no_warning_announces_the_scratch_plist_copy
	run_case launchd_conflicting_plist_requires_force case_launchd_conflicting_plist_requires_force
	run_case launchd_dry_run_writes_nothing case_launchd_dry_run_writes_nothing
	run_case launchd_no_service_writes_no_plist case_launchd_no_service_writes_no_plist
	run_case launchd_missing_launchctl_degrades case_launchd_missing_launchctl_degrades
	run_case launchd_unfit_destination_degrades case_launchd_unfit_destination_degrades
	run_case launchd_unreadable_env_degrades case_launchd_unreadable_env_degrades
	run_case launchd_unwritable_launch_agents_degrades case_launchd_unwritable_launch_agents_degrades
	run_case launchd_falls_back_to_legacy_load case_launchd_falls_back_to_legacy_load
	run_case launchd_load_failure_degrades_without_leaving_a_plist_installed case_launchd_load_failure_degrades_without_leaving_a_plist_installed
	run_case launchd_plist_matches_the_versioned_template case_launchd_plist_matches_the_versioned_template
	run_case skill_without_consent_writes_nothing case_skill_without_consent_writes_nothing
	run_case install_skill_flag_writes_the_versioned_template case_install_skill_flag_writes_the_versioned_template
	run_case install_skill_twice_leaves_it_untouched case_install_skill_twice_leaves_it_untouched
	run_case skill_edited_is_refused_without_force case_skill_edited_is_refused_without_force
	run_case skill_edited_is_replaced_with_force case_skill_edited_is_replaced_with_force
	run_case skip_skill_writes_nothing_and_says_so case_skip_skill_writes_nothing_and_says_so
	run_case skill_dry_run_plans_without_writing case_skill_dry_run_plans_without_writing
	run_case skill_prompt_answered_yes_writes_it case_skill_prompt_answered_yes_writes_it
	run_case skill_prompt_answered_no_writes_nothing case_skill_prompt_answered_no_writes_nothing
	run_case skill_prompt_without_an_answer_writes_nothing case_skill_prompt_without_an_answer_writes_nothing
	run_case skill_step_writes_only_skill_md case_skill_step_writes_only_skill_md
	run_case wizard_without_a_terminal_fails_closed case_wizard_without_a_terminal_fails_closed
	run_case wizard_installs_with_the_answers case_wizard_installs_with_the_answers
	run_case wizard_detects_the_previous_version_as_the_default case_wizard_detects_the_previous_version_as_the_default
	run_case wizard_declining_the_summary_installs_nothing case_wizard_declining_the_summary_installs_nothing
	run_case wizard_never_creates_the_owner case_wizard_never_creates_the_owner
	run_case wizard_skill_answer_yes_installs_the_skill case_wizard_skill_answer_yes_installs_the_skill
	run_case wizard_custom_directory_is_honored case_wizard_custom_directory_is_honored
	run_case wizard_dry_run_prints_the_plan_and_installs_nothing case_wizard_dry_run_prints_the_plan_and_installs_nothing
	run_case wizard_rejects_an_unexpected_service_answer case_wizard_rejects_an_unexpected_service_answer
	run_case wizard_eof_on_an_open_pty_refuses case_wizard_eof_on_an_open_pty_refuses
	run_case pty_arguments_with_a_quote_are_passed_intact case_pty_arguments_with_a_quote_are_passed_intact

	printf '\n%d passed, %d failed, %d skipped\n' "$TESTS_PASSED" "$TESTS_FAILED" "$TESTS_SKIPPED"
	if [ "$TESTS_FAILED" -ne 0 ]; then
		exit 1
	fi
	exit 0
}

main "$@"
