#!/usr/bin/env bash
#
# Offline test suite for scripts/install.sh (F6 T1/T2, odd/tasks/install-release.md).
#
# No network and no release server: `curl` and `uname` are stubs placed first on
# PATH for every case, so the suite exercises the installer's real control flow
# (version gate, platform detection, checksum gate, atomic install, dry-run)
# against fixtures built at runtime in a sandbox. The user-level service of T2 is
# exercised the same way: `systemctl`, `loginctl` and `systemd-analyze` are stubs
# that log their arguments, so the suite asserts what the installer ASKED FOR
# (unit written, daemon-reload, enable --now, linger) without a systemd session —
# and one case runs with a private PATH that carries no systemd tool at all, which
# is the only way to prove the degradation path: `command -v systemctl` searches
# every PATH entry, so merely dropping the stub would still find the host's real
# binary.
#
# Usage: bash scripts/install_test.sh
# Exit 0 only when every case passes. Each case prints one line:
#   ok - <case name>     /     FAIL - <case name>
# and a failure prints the observed status and output indented below it.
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

WORK=""
STUBS=""
FIXTURES=""
# A PATH that holds only the tools the installer needs and NO systemd tool: used
# by the degradation case, where the host's real systemctl must not be reachable.
NO_SYSTEMD_PATH=""

CASE_INDEX=0
TESTS_PASSED=0
TESTS_FAILED=0

# Per-case state, set by run_case and the case body.
SANDBOX=""
CURL_LOG=""
CURL_ARGS_LOG=""
SERVICE_LOG=""
STUB_DIR=""
HERMETIC_PATH=0
FAKE_SYSTEMCTL_EXIT=""
FAKE_LOGINCTL_EXIT=""
FAKE_SYSTEMD_ANALYZE_EXIT=""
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
	cat >"$STUBS/systemctl" <<'STUB'
#!/usr/bin/env bash
set -uo pipefail
if [ -n "${FAKE_SERVICE_LOG:-}" ]; then printf 'systemctl %s\n' "$*" >>"$FAKE_SERVICE_LOG"; fi
if [ -n "${FAKE_SYSTEMCTL_EXIT:-}" ]; then
	printf 'systemctl: simulated failure\n' >&2
	exit "$FAKE_SYSTEMCTL_EXIT"
fi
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

	chmod +x "$STUBS/curl" "$STUBS/uname" "$STUBS/systemctl" "$STUBS/loginctl" "$STUBS/systemd-analyze"

	build_path_without_systemd "$NO_SYSTEMD_PATH" || return 1
}

# build_path_without_systemd creates a private PATH holding every tool the
# installer needs and NO systemd tool. Symlinks to the host's own binaries keep it
# cheap; the release stubs are copied so the fake server is what runs. The tool
# list is explicit on purpose: a missing entry fails this suite loudly instead of
# silently turning the degradation case into a different test.
build_path_without_systemd() {
	local dir="$1" tool="" resolved="" missing=""

	mkdir -p "$dir"
	for tool in bash env awk cmp cp cat chmod dirname grep gzip head id mktemp mkdir mv rm sleep tar tr wc; do
		resolved="$(command -v "$tool" 2>/dev/null)" || resolved=""
		if [ -z "$resolved" ]; then
			missing="${missing} ${tool}"
			continue
		fi
		ln -sf "$resolved" "${dir}/${tool}"
	done
	for tool in sha256sum shasum; do
		resolved="$(command -v "$tool" 2>/dev/null)" || resolved=""
		if [ -n "$resolved" ]; then
			ln -sf "$resolved" "${dir}/${tool}"
		fi
	done
	cp "$STUBS/curl" "$STUBS/uname" "$dir/"
	chmod +x "${dir}/curl" "${dir}/uname"

	if [ -n "$missing" ]; then
		fail_msg "the no-systemd PATH is missing tools:${missing}"
		return 1
	fi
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
invoke_installer() {
	local clear_version="$1"
	shift
	local -a envargs

	# The `-u` options must come BEFORE the assignments: GNU env stops parsing
	# options at the first operand, and `PATH=...` is one.
	envargs=(-u XDG_DATA_HOME)
	if [ "$clear_version" -eq 1 ]; then
		envargs+=(-u VERSION)
	fi
	if [ -z "$XDG_CONFIG_FOR_TEST" ]; then
		envargs+=(-u XDG_CONFIG_HOME)
	fi
	envargs+=(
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
		FAKE_LOGINCTL_EXIT="${FAKE_LOGINCTL_EXIT}"
		FAKE_SYSTEMD_ANALYZE_EXIT="${FAKE_SYSTEMD_ANALYZE_EXIT}"
	)
	if [ -n "$XDG_CONFIG_FOR_TEST" ]; then
		envargs+=(XDG_CONFIG_HOME="$XDG_CONFIG_FOR_TEST")
	fi
	OUT="$(env "${envargs[@]}" bash "$INSTALLER" "$@" 2>&1)"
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

run_case() {
	local name="$1" fn="$2"

	CASE_INDEX=$((CASE_INDEX + 1))
	SANDBOX="${WORK}/cases/${CASE_INDEX}"
	mkdir -p "${SANDBOX}/home" "${SANDBOX}/tmp"
	CURL_LOG="${SANDBOX}/curl.log"
	CURL_ARGS_LOG="${SANDBOX}/curl-args.log"
	SERVICE_LOG="${SANDBOX}/service.log"
	STUB_DIR="$STUBS"
	HERMETIC_PATH=0
	XDG_CONFIG_FOR_TEST=""
	FAKE_SYSTEMCTL_EXIT=""
	FAKE_LOGINCTL_EXIT=""
	FAKE_SYSTEMD_ANALYZE_EXIT=""
	FIXDIR="${FIXTURES}/ok"
	SET_OS="Linux"
	SET_ARCH="x86_64"
	PATH_EXTRA=""
	TRANSPORT_FAIL=""
	CURL_EXIT=""
	OUT=""
	STATUS=0

	if "$fn"; then
		printf 'ok - %s\n' "$name"
		TESTS_PASSED=$((TESTS_PASSED + 1))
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
	assert_no_download || return 1
	assert_path_absent "${SANDBOX}/home/.local/bin" || return 1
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
	run_install --version "$VERSION_UNDER_TEST" --download-timeout abc
	assert_status_nonzero || return 1
	assert_output_contains 'invalid --download-timeout' || return 1
	assert_no_download || return 1

	run_install --version "$VERSION_UNDER_TEST" --download-timeout 0
	assert_status_nonzero || return 1
	assert_output_contains 'must be greater than 0' || return 1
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
	STUB_DIR="$NO_SYSTEMD_PATH"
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

# A refusing systemctl is a refusal, not a silent success: the unit is in place and
# the message says how to inspect the service.
case_systemctl_failure_is_reported() {
	FAKE_SYSTEMCTL_EXIT=1

	run_install --version "$VERSION_UNDER_TEST"
	assert_status_nonzero || return 1
	assert_output_contains 'systemctl --user daemon-reload failed' || return 1
	assert_output_contains 'journalctl --user -u crm-ai-business.service' || return 1
	if [ ! -f "$(service_unit_path)" ]; then
		fail_msg "the unit should be on disk when systemctl refuses; the refusal must name it"
		return 1
	fi
	return 0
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

main() {
	WORK="$(mktemp -d "${TMPDIR:-/tmp}/install-test.XXXXXX")" || {
		printf 'FAIL - setup: could not create a temporary directory\n' >&2
		exit 1
	}
	STUBS="${WORK}/stubs"
	FIXTURES="${WORK}/fixtures"

	NO_SYSTEMD_PATH="${WORK}/path-without-systemd"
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
	run_case systemctl_failure_is_reported case_systemctl_failure_is_reported
	run_case unit_matches_the_versioned_template case_unit_matches_the_versioned_template

	printf '\n%d passed, %d failed\n' "$TESTS_PASSED" "$TESTS_FAILED"
	if [ "$TESTS_FAILED" -ne 0 ]; then
		exit 1
	fi
	exit 0
}

main "$@"
