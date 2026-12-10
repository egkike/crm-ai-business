#!/usr/bin/env bash
#
# Offline test suite for scripts/install.sh (F6 T1, odd/tasks/install-release.md).
#
# No network and no release server: `curl` and `uname` are stubs placed first on
# PATH for every case, so the suite exercises the installer's real control flow
# (version gate, platform detection, checksum gate, atomic install, dry-run)
# against fixtures built at runtime in a sandbox.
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

CASE_INDEX=0
TESTS_PASSED=0
TESTS_FAILED=0

# Per-case state, set by run_case and the case body.
SANDBOX=""
CURL_LOG=""
CURL_ARGS_LOG=""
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

	chmod +x "$STUBS/curl" "$STUBS/uname"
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

	envargs=()
	if [ "$clear_version" -eq 1 ]; then
		envargs+=(-u VERSION)
	fi
	envargs+=(
		PATH="${STUBS}${PATH_EXTRA}:${PATH}"
		HOME="${SANDBOX}/home"
		TMPDIR="${SANDBOX}/tmp"
		FAKE_FIXTURE_DIR="${FIXDIR}"
		FAKE_CURL_LOG="${CURL_LOG}"
		FAKE_CURL_ARGS_LOG="${CURL_ARGS_LOG}"
		FAKE_CURL_TRANSPORT_FAIL="${TRANSPORT_FAIL}"
		FAKE_CURL_EXIT="${CURL_EXIT}"
		FAKE_CURL_STATUS="${STATUS_HTTP:-}"
		FAKE_UNAME_S="${SET_OS}"
		FAKE_UNAME_M="${SET_ARCH}"
	)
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
owns the loop, so a 503 must still be retried instead of failing the install on the
first attempt of a rollout blip.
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

	printf '\n%d passed, %d failed\n' "$TESTS_PASSED" "$TESTS_FAILED"
	if [ "$TESTS_FAILED" -ne 0 ]; then
		exit 1
	fi
	exit 0
}

main "$@"
