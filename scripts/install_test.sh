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

WORK=""
STUBS=""
FIXTURES=""

CASE_INDEX=0
TESTS_PASSED=0
TESTS_FAILED=0

# Per-case state, set by run_case and the case body.
SANDBOX=""
CURL_LOG=""
FIXDIR=""
SET_OS="Linux"
SET_ARCH="x86_64"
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

# sha256_of prints the lowercase hex digest of a file, with whichever tool the
# host provides (the installer itself has the same fallback).
sha256_of() {
	if command -v sha256sum >/dev/null 2>&1; then
		sha256sum "$1" | awk '{print $1}'
	else
		shasum -a 256 "$1" | awk '{print $1}'
	fi
}

write_stubs() {
	mkdir -p "$STUBS"

	# curl stub: maps the URL's last path segment to a fixture file. A URL with
	# no fixture fails the way `curl --fail` does (exit 22).
	cat >"$STUBS/curl" <<'STUB'
#!/usr/bin/env bash
set -uo pipefail
out=""
url=""
while [ "$#" -gt 0 ]; do
	case "$1" in
	--output | -o)
		out="$2"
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
fixture="${FAKE_FIXTURE_DIR:-}/${url##*/}"
if [ -z "$out" ] || [ ! -f "$fixture" ]; then
	printf 'curl-stub: 404 for %s\n' "$url" >&2
	exit 22
fi
cp "$fixture" "$out"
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
build_fixtures() {
	local build="$WORK/build" ok="$FIXTURES/ok" corrupt="$FIXTURES/corrupt"
	local no_checksums="$FIXTURES/no-checksums" no_line="$FIXTURES/no-asset-line"
	local darwin="$FIXTURES/darwin-arm64"
	local asset="${1}"
	local digest=""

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
	cp "${ok}/${asset}" "${darwin}/crm-ai-business_${VERSION_UNDER_TEST}_darwin_arm64.tar.gz"
	cp "${ok}/${_checksums_name}" "${darwin}/${_checksums_name}"
	printf '%s  %s\n' "$digest" "crm-ai-business_${VERSION_UNDER_TEST}_darwin_arm64.tar.gz" \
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
	printf '%s  %s\n' "$digest" "crm-ai-business_${VERSION_UNDER_TEST}_plan9_mips.tar.gz" >"${no_line}/${_checksums_name}"
}

_checksums_name=""

# run_install invokes the installer in the current sandbox with the current case
# environment and records the combined output in OUT and the status in STATUS.
run_install() {
	OUT="$(env \
		-u VERSION \
		PATH="${STUBS}:${PATH}" \
		HOME="${SANDBOX}/home" \
		TMPDIR="${SANDBOX}/tmp" \
		FAKE_FIXTURE_DIR="${FIXDIR}" \
		FAKE_CURL_LOG="${CURL_LOG}" \
		FAKE_UNAME_S="${SET_OS}" \
		FAKE_UNAME_M="${SET_ARCH}" \
		bash "$INSTALLER" "$@" 2>&1)"
	STATUS=$?
	return 0
}

run_case() {
	local name="$1" fn="$2"

	CASE_INDEX=$((CASE_INDEX + 1))
	SANDBOX="${WORK}/cases/${CASE_INDEX}"
	mkdir -p "${SANDBOX}/home" "${SANDBOX}/tmp"
	CURL_LOG="${SANDBOX}/curl.log"
	FIXDIR="${FIXTURES}/ok"
	SET_OS="Linux"
	SET_ARCH="x86_64"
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
	assert_dir_empty "$dir" || return 1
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

case_dry_run_writes_nothing() {
	local dir="${SANDBOX}/install"
	mkdir -p "$dir"
	run_install --version "$VERSION_UNDER_TEST" --dry-run --install-dir "$dir"
	assert_status_zero || return 1
	assert_output_contains 'dry-run' || return 1
	assert_output_contains "${dir}/crm-ai-business" || return 1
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
	_checksums_name="crm-ai-business_${VERSION_UNDER_TEST}_checksums.txt"

	write_stubs || exit 1
	build_fixtures "crm-ai-business_${VERSION_UNDER_TEST}_linux_amd64.tar.gz" || exit 1

	run_case help_exits_zero case_help_exits_zero
	run_case unknown_flag_aborts case_unknown_flag_aborts
	run_case missing_version_aborts case_missing_version_aborts
	run_case unsupported_os_aborts case_unsupported_os_aborts
	run_case unsupported_arch_aborts case_unsupported_arch_aborts
	run_case checksum_mismatch_aborts case_checksum_mismatch_aborts
	run_case checksums_missing_aborts case_checksums_missing_aborts
	run_case checksums_without_asset_line_aborts case_checksums_without_asset_line_aborts
	run_case dry_run_writes_nothing case_dry_run_writes_nothing
	run_case happy_path_installs case_happy_path_installs
	run_case reinstall_same_version_is_noop case_reinstall_same_version_is_noop
	run_case darwin_arm64_asset_selected case_darwin_arm64_asset_selected
	run_case unwritable_install_dir_aborts case_unwritable_install_dir_aborts
	run_case probe_kills_the_child_it_started case_probe_kills_the_child_it_started

	printf '\n%d passed, %d failed\n' "$TESTS_PASSED" "$TESTS_FAILED"
	if [ "$TESTS_FAILED" -ne 0 ]; then
		exit 1
	fi
	exit 0
}

main "$@"
