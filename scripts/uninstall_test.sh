#!/usr/bin/env bash
#
# Offline suite for scripts/uninstall.sh (F6-T6). It runs the uninstaller in a
# throwaway HOME/XDG sandbox with the service managers stubbed, so no case can
# touch the host: the DB, the env file, the skill and the binary are all fixtures
# created under the sandbox.
#
# The contract under test is S13 (owner decision, odd/tasks/install-release.md):
#   - no flags removes ONLY the program footprint (binary + unit/agent) and
#     reports what it left, with exact paths;
#   - --purge-data deletes the DB, its backups and the .env behind a DOUBLE gate:
#     dry-run by default (--yes is required) and an interactive confirmation read
#     from /dev/tty, which a pipe cannot satisfy;
#   - the skill under ~/.hermes/skills/ is NOT part of that flag: it has its own
#     --purge-skill with its own gate.
#
# The tty gate is exercised through a real pty (util-linux/BSD `script`), never by
# an injected file path: a test-only override of a security gate is a backdoor in
# production. Two pty outcomes are pinned: input that ends without an answer must
# refuse, and an answer other than `yes` must refuse.
#
# Must run under bash 3.2 (stock macOS): no associative arrays, no ${var^^}.
# shellcheck disable=SC2329 # every case and assert is dispatched by name from run_case
#
# Usage: bash scripts/uninstall_test.sh

set -uo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
UNINSTALLER="${ROOT}/scripts/uninstall.sh"

WORK=""
STUBS=""
TESTS_PASSED=0
TESTS_FAILED=0
TESTS_SKIPPED=0
# Sentinel for "this host has no usable `script`": deliberately NOT 2, because 2 is
# the script's own usage-error status and a real usage regression must fail loudly.
NO_SCRIPT_STATUS=97
CASE_INDEX=0
CASE_NAME=""

# Per-case state, reset by run_case.
SANDBOX=""
OUT=""
STATUS=0
SERVICE_LOG=""
# Absolute path to bash: the hermetic-PATH cases must still find an interpreter.
BASH_BIN=""

cleanup() {
	if [ -n "${WORK}" ] && [ -d "${WORK}" ]; then
		chmod -R u+rwX "${WORK}" 2>/dev/null || true
		rm -rf "${WORK}" 2>/dev/null || true
	fi
}
trap cleanup EXIT

# ---------------------------------------------------------------------------
# assertions
# ---------------------------------------------------------------------------

# skip_case reports a case the host cannot prove and keeps it out of the pass count:
# a missing test tool is not a product defect and must never redden the suite.
skip_case() {
	TESTS_SKIPPED=$((TESTS_SKIPPED + 1))
	printf 'skip - %s (%s)\n' "${CASE_NAME}" "$1"
}

fail_msg() {
	printf '      %s\n' "$*"
	return 1
}

show_output() {
	printf '%s\n' "${OUT}" | sed 's/^/      | /'
}

assert_status_zero() {
	if [ "${STATUS}" -ne 0 ]; then
		fail_msg "expected exit 0, got ${STATUS}"
		show_output
		return 1
	fi
}

assert_status_is() {
	local want="$1"
	if [ "${STATUS}" -ne "${want}" ]; then
		fail_msg "expected exit ${want}, got ${STATUS}"
		show_output
		return 1
	fi
}

assert_status_nonzero() {
	if [ "${STATUS}" -eq 0 ]; then
		fail_msg "expected a non-zero exit, got 0"
		show_output
		return 1
	fi
}

assert_output_contains() {
	local needle="$1"
	case "${OUT}" in
	*"${needle}"*) : ;;
	*)
		fail_msg "expected output to contain: ${needle}"
		show_output
		return 1
		;;
	esac
}

assert_output_not_contains() {
	local needle="$1"
	case "${OUT}" in
	*"${needle}"*)
		fail_msg "expected output NOT to contain: ${needle}"
		show_output
		return 1
		;;
	esac
}

assert_path_absent() {
	if [ -e "$1" ]; then
		fail_msg "expected $1 to be absent"
		return 1
	fi
}

assert_path_present() {
	if [ ! -e "$1" ]; then
		fail_msg "expected $1 to exist"
		return 1
	fi
}

# assert_nothing_removed is the dry-run invariant: every footprint file is still
# there and the service manager was never invoked.
assert_nothing_removed() {
	assert_path_present "${SANDBOX}/home/.local/bin/crm-ai-business" || return 1
	assert_path_present "${SANDBOX}/home/.config/systemd/user/crm-ai-business.service" || return 1
	assert_service_not_invoked || return 1
}

assert_service_log_contains() {
	local needle="$1"
	if [ ! -e "${SERVICE_LOG}" ]; then
		fail_msg "expected the service manager log to contain '${needle}', but it was never invoked"
		return 1
	fi
	if ! grep -Fq -- "${needle}" "${SERVICE_LOG}"; then
		fail_msg "expected the service manager log to contain: ${needle}"
		sed 's/^/      > /' "${SERVICE_LOG}"
		return 1
	fi
}

assert_service_not_invoked() {
	if [ -s "${SERVICE_LOG}" ]; then
		fail_msg "expected no systemctl/loginctl/launchctl call, got:"
		sed 's/^/      > /' "${SERVICE_LOG}"
		return 1
	fi
}

# ---------------------------------------------------------------------------
# fixtures and sandbox paths
# ---------------------------------------------------------------------------

binary_path() { printf '%s\n' "${SANDBOX}/home/.local/bin/crm-ai-business"; }
unit_path() { printf '%s\n' "${SANDBOX}/home/.config/systemd/user/crm-ai-business.service"; }
env_path() { printf '%s\n' "${SANDBOX}/home/.config/crm-ai-business/env"; }
data_dir() { printf '%s\n' "${SANDBOX}/home/.local/share/crm-ai-business"; }
db_path() { printf '%s\n' "$(data_dir)/crm.db"; }
skill_dir() { printf '%s\n' "${SANDBOX}/home/.hermes/skills/recepcionista-negocio"; }
plist_path() { printf '%s\n' "${SANDBOX}/home/Library/LaunchAgents/com.crm-ai-business.server.plist"; }
launchd_log_dir() { printf '%s\n' "${SANDBOX}/home/Library/Logs/crm-ai-business"; }

# write_binary plants a fake installed binary. It is a plain file: the uninstaller
# never executes it, it only removes it.
write_binary() {
	mkdir -p "${SANDBOX}/home/.local/bin"
	printf '#!/bin/sh\nexit 0\n' >"$(binary_path)"
	chmod +x "$(binary_path)"
}

write_unit() {
	mkdir -p "${SANDBOX}/home/.config/systemd/user"
	printf '[Unit]\nDescription=crm-ai-business\n' >"$(unit_path)"
}

write_env() {
	mkdir -p "${SANDBOX}/home/.config/crm-ai-business"
	{
		printf '# Environment for the crm-ai-business user service\n'
		printf '# MCP_PORT=3001\n'
	} >"$(env_path)"
	chmod 600 "$(env_path)"
}

# write_db plants the DB with its WAL sidecars, exactly the three files a live
# SQLite database in WAL mode leaves behind.
write_db() {
	mkdir -p "$(data_dir)"
	printf 'SQLite format 3\000' >"$(db_path)"
	printf 'wal' >"$(db_path)-wal"
	printf 'shm' >"$(db_path)-shm"
}

write_backup() {
	mkdir -p "$(data_dir)/backups"
	printf 'backup' >"$(data_dir)/backups/crm.db.2026-12-10.bak"
}

write_skill() {
	mkdir -p "$(skill_dir)"
	printf -- '---\nname: recepcionista-negocio\n---\n' >"$(skill_dir)/SKILL.md"
}

# write_footprint is the state a successful installation leaves: binary, unit,
# env file, DB with sidecars, a backup and the Hermes skill.
write_footprint() {
	write_binary
	write_unit
	write_env
	write_db
	write_backup
	write_skill
}

write_plist() {
	mkdir -p "${SANDBOX}/home/Library/LaunchAgents"
	printf '<?xml version="1.0"?><plist/>\n' >"$(plist_path)"
}

# ---------------------------------------------------------------------------
# stubs
# ---------------------------------------------------------------------------

write_stubs() {
	STUBS="${WORK}/stubs"
	mkdir -p "${STUBS}"

	cat >"${STUBS}/uname" <<'STUB'
#!/bin/sh
case "${1:-}" in
-s) printf '%s\n' "${FAKE_UNAME_S:-Linux}" ;;
-m) printf '%s\n' "${FAKE_UNAME_M:-x86_64}" ;;
*) printf '%s\n' "${FAKE_UNAME_S:-Linux}" ;;
esac
STUB

	# systemctl and loginctl log the call and honour an injected exit code, so the
	# best-effort degradation is testable: a failed stop must not fail the uninstall.
	cat >"${STUBS}/systemctl" <<'STUB'
#!/bin/sh
printf 'systemctl %s\n' "$*" >>"${FAKE_SERVICE_LOG}"
exit "${FAKE_SYSTEMCTL_EXIT:-0}"
STUB

	cat >"${STUBS}/loginctl" <<'STUB'
#!/bin/sh
printf 'loginctl %s\n' "$*" >>"${FAKE_SERVICE_LOG}"
exit "${FAKE_LOGINCTL_EXIT:-0}"
STUB

	cat >"${STUBS}/launchctl" <<'STUB'
#!/bin/sh
printf 'launchctl %s\n' "$*" >>"${FAKE_SERVICE_LOG}"
case "${1:-}" in
bootout) exit "${FAKE_LAUNCHCTL_BOOTOUT_EXIT:-0}" ;;
bootstrap) exit "${FAKE_LAUNCHCTL_BOOTSTRAP_EXIT:-0}" ;;
load) exit "${FAKE_LAUNCHCTL_LOAD_EXIT:-0}" ;;
esac
exit 0
STUB

	chmod +x "${STUBS}/uname" "${STUBS}/systemctl" "${STUBS}/loginctl" "${STUBS}/launchctl"
}

# build_hermetic_path builds a PATH directory holding the tools the uninstaller
# needs and, on purpose, NOT the service managers. That is how "systemctl is not
# installed" is expressed without ever letting the host's real systemctl through:
# a plain /usr/bin segment would find it and touch the host.
build_hermetic_path() {
	local dir="${WORK}/hermetic" tool=""
	if [ ! -d "${dir}" ]; then
		mkdir -p "${dir}"
		for tool in id sed find sort tail dirname basename rm rmdir mkdir cat chmod; do
			if command -v "${tool}" >/dev/null 2>&1; then
				ln -s "$(command -v "${tool}")" "${dir}/${tool}" 2>/dev/null || true
			fi
		done
		cp "${STUBS}/uname" "${dir}/uname"
		chmod +x "${dir}/uname"
	fi
	printf '%s\n' "${dir}"
}

# run_uninstall invokes the script under test in the sandbox. stdin is /dev/null,
# so a case that reaches the interactive gate without a pty gets EOF, not a hang.
run_uninstall() {	OUT="$(
		env -u XDG_CONFIG_HOME -u XDG_DATA_HOME -u MCP_DB_PATH \
			HOME="${SANDBOX}/home" \
			TMPDIR="${SANDBOX}/tmp" \
			FAKE_SERVICE_LOG="${SERVICE_LOG}" \
			PATH="${STUBS}:${PATH}" \
			bash "${UNINSTALLER}" "$@" 2>&1 </dev/null
	)"
	STATUS=$?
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

# run_uninstall_with_tty runs the uninstaller under a real pty and feeds it
# $1 followed by a newline as the answer to the interactive gate; an empty $1
# closes the pty's input instead, which is how "no answer" is simulated.
# The child's exit status travels inside the pty as a sentinel because BSD script
# does not report it.
run_uninstall_with_tty() {
	local answer="$1" style="" inner=""
	shift
	# STATUS is set before bailing out: a launcher that returns 2 without touching it
	# leaves the caller reading the PREVIOUS run's status and walking past the check.
	if ! style="$(script_style)"; then
		STATUS="${NO_SCRIPT_STATUS}"
		OUT=""
		return "${NO_SCRIPT_STATUS}"
	fi
	inner="bash '${UNINSTALLER}'"
	local arg
	for arg in "$@"; do
		inner="${inner} '${arg}'"
	done
	inner="${inner}; printf '__STATUS:%s\\n' \$?"

	local raw=""
	if [ -n "${answer}" ]; then
		# Same pty contract as the smoke: BSD/macOS `script` closes the pty the
		# moment its stdin hits EOF, and the uninstaller asks for the answer only
		# after teardown. Keep the input side open on a FIFO, write the single
		# answer, and hold the FIFO open until the reader exits (or a bounded wait
		# expires, so a hung uninstaller fails instead of hanging the suite).
		local pty_in="${SANDBOX}/pty.in" rawfile="${SANDBOX}/pty.raw"
		local script_pid="" ticks=0 tick="0.05" max_ticks=200
		if ! sleep 0.05 2>/dev/null; then
			tick="1"
			max_ticks=15
		fi
		rm -f "${pty_in}" "${rawfile}"
		if ! mkfifo "${pty_in}"; then
			STATUS=1
			OUT="uninstall_test: could not create the pty FIFO ${pty_in}"
			return 0
		fi
		if [ "${style}" = "gnu" ]; then
			env -u XDG_CONFIG_HOME -u XDG_DATA_HOME -u MCP_DB_PATH \
				HOME="${SANDBOX}/home" TMPDIR="${SANDBOX}/tmp" \
				FAKE_SERVICE_LOG="${SERVICE_LOG}" PATH="${STUBS}:${PATH}" \
				script -q -e -c "${inner}" /dev/null <"${pty_in}" >"${rawfile}" 2>&1 &
		else
			env -u XDG_CONFIG_HOME -u XDG_DATA_HOME -u MCP_DB_PATH \
				HOME="${SANDBOX}/home" TMPDIR="${SANDBOX}/tmp" \
				FAKE_SERVICE_LOG="${SERVICE_LOG}" PATH="${STUBS}:${PATH}" \
				script -q /dev/null sh -c "${inner}" <"${pty_in}" >"${rawfile}" 2>&1 &
		fi
		script_pid=$!
		exec 3<>"${pty_in}"
		printf '%s\n' "${answer}" >&3 || true
		while kill -0 "${script_pid}" 2>/dev/null; do
			if [ "${ticks}" -ge "${max_ticks}" ]; then
				kill -TERM "${script_pid}" 2>/dev/null || true
				sleep "${tick}" 2>/dev/null || sleep 1
				kill -KILL "${script_pid}" 2>/dev/null || true
				break
			fi
			sleep "${tick}" 2>/dev/null || sleep 1
			ticks=$((ticks + 1))
		done
		exec 3>&-
		wait "${script_pid}" 2>/dev/null || true
		raw="$(cat "${rawfile}" 2>/dev/null || true)"
	else
		if [ "${style}" = "gnu" ]; then
			raw="$(env -u XDG_CONFIG_HOME -u XDG_DATA_HOME -u MCP_DB_PATH \
				HOME="${SANDBOX}/home" TMPDIR="${SANDBOX}/tmp" \
				FAKE_SERVICE_LOG="${SERVICE_LOG}" PATH="${STUBS}:${PATH}" \
				script -q -e -c "${inner}" /dev/null </dev/null 2>&1)"
		else
			raw="$(env -u XDG_CONFIG_HOME -u XDG_DATA_HOME -u MCP_DB_PATH \
				HOME="${SANDBOX}/home" TMPDIR="${SANDBOX}/tmp" \
				FAKE_SERVICE_LOG="${SERVICE_LOG}" PATH="${STUBS}:${PATH}" \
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

# use_darwin switches the stubs to a macOS platform so the launchd branch runs.
use_darwin() {
	export FAKE_UNAME_S="Darwin"
	export FAKE_UNAME_M="arm64"
}

# ---------------------------------------------------------------------------
# cases
# ---------------------------------------------------------------------------

# S13: the default is a dry run. Nothing is removed and no service command runs.
case_default_is_a_dry_run() {
	write_footprint
	run_uninstall
	assert_status_zero || return 1
	assert_output_contains "dry-run: nothing is removed" || return 1
	assert_nothing_removed || return 1
	assert_path_present "$(db_path)" || return 1
	assert_path_present "$(env_path)" || return 1
	assert_path_present "$(skill_dir)" || return 1
}

# S13: the report names what stays, with exact paths.
case_dry_run_reports_what_it_leaves_with_exact_paths() {
	write_footprint
	run_uninstall
	assert_status_zero || return 1
	assert_output_contains "left: database: $(db_path)" || return 1
	assert_output_contains "left: environment file: $(env_path)" || return 1
	assert_output_contains "left: skill: $(skill_dir)" || return 1
}

# S13: --yes removes only the program footprint.
case_yes_removes_binary_and_unit_only() {
	write_footprint
	run_uninstall --yes
	assert_status_zero || return 1
	assert_path_absent "$(binary_path)" || return 1
	assert_path_absent "$(unit_path)" || return 1
	assert_path_present "$(db_path)" || return 1
	assert_path_present "$(db_path)-wal" || return 1
	assert_path_present "$(env_path)" || return 1
	assert_path_present "$(data_dir)/backups/crm.db.2026-12-10.bak" || return 1
	assert_path_present "$(skill_dir)" || return 1
}

# S13: what --yes leaves is still reported, path by path.
case_yes_reports_what_it_leaves() {
	write_footprint
	run_uninstall --yes
	assert_status_zero || return 1
	assert_output_contains "removed: $(binary_path)" || return 1
	assert_output_contains "left: database: $(db_path)" || return 1
	assert_output_contains "left: environment file: $(env_path)" || return 1
	assert_output_contains "left: skill: $(skill_dir)" || return 1
}

# The service is stopped and disabled before its unit disappears.
case_yes_stops_and_disables_the_systemd_unit() {
	write_footprint
	run_uninstall --yes
	assert_status_zero || return 1
	assert_service_log_contains "systemctl --user disable --now crm-ai-business.service" || return 1
	assert_path_absent "$(unit_path)" || return 1
}

# Phase policy: the binary is the contract, the service is best-effort. A failing
# systemctl must not fail the uninstall nor keep the unit on disk.
case_failing_systemctl_degrades_with_a_warning() {
	write_footprint
	export FAKE_SYSTEMCTL_EXIT=1
	run_uninstall --yes
	assert_status_zero || return 1
	assert_output_contains "warning: service skipped:" || return 1
	assert_path_absent "$(unit_path)" || return 1
	assert_path_absent "$(binary_path)" || return 1
}

# The same degradation when the tool is not installed at all.
case_missing_systemctl_degrades_with_a_warning() {
	write_footprint
	local hermetic=""
	hermetic="$(build_hermetic_path)"
	OUT="$(
		env -u XDG_CONFIG_HOME -u XDG_DATA_HOME -u MCP_DB_PATH \
			HOME="${SANDBOX}/home" TMPDIR="${SANDBOX}/tmp" \
			FAKE_SERVICE_LOG="${SERVICE_LOG}" \
			PATH="${hermetic}" \
			"${BASH_BIN}" "${UNINSTALLER}" --yes 2>&1 </dev/null
	)"
	STATUS=$?
	assert_status_zero || return 1
	assert_output_contains "warning: service skipped:" || return 1
	assert_path_absent "$(unit_path)" || return 1
	assert_path_absent "$(binary_path)" || return 1
}

# macOS: bootout before the agent file disappears, logs cleaned, footprint only.
case_yes_boots_out_the_launchd_agent() {
	use_darwin
	write_binary
	write_plist
	write_env
	write_db
	mkdir -p "$(launchd_log_dir)"
	printf 'log\n' >"$(launchd_log_dir)/crm-ai-business.out.log"
	run_uninstall --yes
	assert_status_zero || return 1
	assert_service_log_contains "launchctl bootout gui/" || return 1
	assert_path_absent "$(plist_path)" || return 1
	assert_path_absent "$(launchd_log_dir)" || return 1
	assert_path_present "$(db_path)" || return 1
	assert_path_present "$(env_path)" || return 1
}

# macOS without launchctl: same best-effort degradation.
case_launchd_missing_launchctl_degrades() {
	use_darwin
	write_binary
	write_plist
	write_env
	write_db
	local hermetic=""
	hermetic="$(build_hermetic_path)"
	OUT="$(
		env -u XDG_CONFIG_HOME -u XDG_DATA_HOME -u MCP_DB_PATH \
			HOME="${SANDBOX}/home" TMPDIR="${SANDBOX}/tmp" \
			FAKE_SERVICE_LOG="${SERVICE_LOG}" \
			PATH="${hermetic}" \
			"${BASH_BIN}" "${UNINSTALLER}" --yes 2>&1 </dev/null
	)"
	STATUS=$?
	assert_status_zero || return 1
	assert_output_contains "warning: service skipped:" || return 1
	assert_path_absent "$(plist_path)" || return 1
	assert_path_absent "$(binary_path)" || return 1
}

# Nothing installed: an uninstall that finds nothing is a success that says so.
case_nothing_installed_is_not_a_failure() {
	mkdir -p "${SANDBOX}/home"
	run_uninstall --yes
	assert_status_zero || return 1
	assert_output_contains "already absent" || return 1
}

# A custom --install-dir is honored, both in the plan and in the removal.
case_custom_install_dir_is_honored() {
	mkdir -p "${SANDBOX}/opt/bin"
	printf '#!/bin/sh\nexit 0\n' >"${SANDBOX}/opt/bin/crm-ai-business"
	chmod +x "${SANDBOX}/opt/bin/crm-ai-business"
	run_uninstall --yes --install-dir "${SANDBOX}/opt/bin"
	assert_status_zero || return 1
	assert_path_absent "${SANDBOX}/opt/bin/crm-ai-business" || return 1
}

# S13 gate, first half: --purge-data without --yes is still a dry run.
case_purge_data_without_yes_is_a_dry_run() {
	write_footprint
	run_uninstall --purge-data
	assert_status_zero || return 1
	assert_output_contains "dry-run: nothing is removed" || return 1
	assert_output_contains "would purge: $(db_path)" || return 1
	assert_path_present "$(db_path)" || return 1
	assert_path_present "$(env_path)" || return 1
}

# S13 gate, second half: a pty whose input ends without an answer must refuse.
case_purge_data_without_a_tty_answer_is_refused() {
	write_footprint
	run_uninstall_with_tty "" --yes --purge-data
	if [ "${STATUS}" -eq "${NO_SCRIPT_STATUS}" ]; then
		skip_case "no usable 'script' on this host"
		return 0
	fi
	assert_status_nonzero || return 1
	assert_output_contains "confirmation refused" || return 1
	assert_path_present "$(db_path)" || return 1
	assert_path_present "$(env_path)" || return 1
	assert_path_present "$(binary_path)" || return 1
	assert_path_present "$(unit_path)" || return 1
}

# An explicit answer that is not `yes` must refuse just the same.
case_purge_data_with_a_negative_answer_is_refused() {
	write_footprint
	run_uninstall_with_tty "no" --yes --purge-data
	if [ "${STATUS}" -eq "${NO_SCRIPT_STATUS}" ]; then
		skip_case "no usable 'script' on this host"
		return 0
	fi
	assert_status_nonzero || return 1
	assert_output_contains "confirmation refused" || return 1
	assert_path_present "$(db_path)" || return 1
	assert_path_present "$(env_path)" || return 1
}

# A piped `yes` on stdin is not a confirmation: the gate reads /dev/tty only, so a
# run detached from any controlling terminal cannot satisfy it. `setsid` is the
# portable way to detach; where it is missing the pty cases above carry the proof.
case_piped_yes_is_not_a_confirmation() {
	write_footprint
	if ! command -v setsid >/dev/null 2>&1; then
		TESTS_SKIPPED=$((TESTS_SKIPPED + 1))
		printf 'skip - %s (no setsid on this host)\n' "${CASE_NAME}"
		return 0
	fi
	OUT="$(
		printf 'yes\n' | env -u XDG_CONFIG_HOME -u XDG_DATA_HOME -u MCP_DB_PATH \
			HOME="${SANDBOX}/home" TMPDIR="${SANDBOX}/tmp" \
			FAKE_SERVICE_LOG="${SERVICE_LOG}" PATH="${STUBS}:${PATH}" \
			setsid -w bash "${UNINSTALLER}" --yes --purge-data 2>&1
	)"
	STATUS=$?
	assert_status_nonzero || return 1
	assert_output_contains "confirmation refused" || return 1
	# A refusal must read like a decision, not like a crash: bash reports a failed
	# redirection itself, prefixed with the script path, and that diagnostic both
	# leaks the internals and hides the real reason.
	assert_output_not_contains "scripts/uninstall.sh:" || return 1
	assert_path_present "$(db_path)" || return 1
	assert_path_present "$(env_path)" || return 1
}

# The gate answered by a human at a terminal: DB, sidecars, backups and env go.
case_purge_data_with_a_tty_yes_deletes_data_and_env() {
	write_footprint
	run_uninstall_with_tty "yes" --yes --purge-data
	if [ "${STATUS}" -eq "${NO_SCRIPT_STATUS}" ]; then
		skip_case "no usable 'script' on this host"
		return 0
	fi
	assert_status_zero || return 1
	assert_path_absent "$(db_path)" || return 1
	assert_path_absent "$(db_path)-wal" || return 1
	assert_path_absent "$(db_path)-shm" || return 1
	assert_path_absent "$(data_dir)/backups/crm.db.2026-12-10.bak" || return 1
	assert_path_absent "$(env_path)" || return 1
	assert_path_absent "$(binary_path)" || return 1
	assert_output_contains "purged: $(db_path)" || return 1
}

# S13: --purge-data never touches the skill. It has its own flag and its own gate.
case_purge_data_leaves_the_skill_alone() {
	write_footprint
	run_uninstall_with_tty "yes" --yes --purge-data
	if [ "${STATUS}" -eq "${NO_SCRIPT_STATUS}" ]; then
		skip_case "no usable 'script' on this host"
		return 0
	fi
	assert_status_zero || return 1
	assert_path_present "$(skill_dir)/SKILL.md" || return 1
	assert_output_contains "left: skill: $(skill_dir)" || return 1
}

# S13: --purge-skill has its own gate, so --purge-data alone must not remove it.
case_purge_skill_with_its_own_gate_removes_only_the_skill() {
	write_footprint
	run_uninstall_with_tty "yes" --yes --purge-skill
	if [ "${STATUS}" -eq "${NO_SCRIPT_STATUS}" ]; then
		skip_case "no usable 'script' on this host"
		return 0
	fi
	assert_status_zero || return 1
	assert_path_absent "$(skill_dir)/SKILL.md" || return 1
	assert_path_present "$(db_path)" || return 1
	assert_path_present "$(env_path)" || return 1
}

# --purge-skill without --yes is a dry run, exactly like --purge-data.
case_purge_skill_without_yes_is_a_dry_run() {
	write_footprint
	run_uninstall --purge-skill
	assert_status_zero || return 1
	assert_output_contains "would purge: $(skill_dir)" || return 1
	assert_path_present "$(skill_dir)/SKILL.md" || return 1
}

# The DB location follows MCP_DB_PATH from the env file, exactly as the product
# resolves it: purging the default path while the operator pointed elsewhere
# would delete the wrong file and keep the real one.
case_purge_data_honors_mcp_db_path_from_the_env_file() {
	write_footprint
	mkdir -p "${SANDBOX}/elsewhere"
	printf 'SQLite format 3\000' >"${SANDBOX}/elsewhere/other.db"
	printf 'MCP_DB_PATH=%s\n' "${SANDBOX}/elsewhere/other.db" >"$(env_path)"
	chmod 600 "$(env_path)"
	run_uninstall_with_tty "yes" --yes --purge-data
	if [ "${STATUS}" -eq "${NO_SCRIPT_STATUS}" ]; then
		skip_case "no usable 'script' on this host"
		return 0
	fi
	assert_status_zero || return 1
	assert_path_absent "${SANDBOX}/elsewhere/other.db" || return 1
	assert_path_present "$(db_path)" || return 1
}

# Fail closed: a relative MCP_DB_PATH is refused by the product, so the uninstall
# refuses to guess which file it means and deletes nothing.
case_relative_mcp_db_path_is_refused() {
	write_footprint
	printf 'MCP_DB_PATH=relative/crm.db\n' >"$(env_path)"
	chmod 600 "$(env_path)"
	run_uninstall_with_tty "yes" --yes --purge-data
	if [ "${STATUS}" -eq "${NO_SCRIPT_STATUS}" ]; then
		skip_case "no usable 'script' on this host"
		return 0
	fi
	assert_status_nonzero || return 1
	assert_output_contains "error:" || return 1
	assert_path_present "$(db_path)" || return 1
}

# A backup whose NAME carries a newline is one path, not several arguments: the
# NUL-separated listing is what makes that true, so this case is the pin for it.
# A backup whose NAME carries a newline is one path, not several arguments. It sits
# NEXT TO the database and starts with the database file name, so it matches the
# `<db>*.bak` glob: the backups/ subtree is purged as a directory and would hide a
# broken per-file enumeration, while this glob has no such net.
case_backup_with_a_newline_in_its_name_is_purged_intact() {
	write_footprint
	local weird=""
	weird="$(data_dir)/crm.db$(printf '\nweird').bak"
	printf 'backup' >"${weird}"
	run_uninstall_with_tty "yes" --yes --purge-data
	if [ "${STATUS}" -eq "${NO_SCRIPT_STATUS}" ]; then
		skip_case "no usable 'script' on this host"
		return 0
	fi
	assert_status_zero || return 1
	assert_path_absent "${weird}" || return 1
	assert_path_absent "$(db_path)" || return 1
}

# A backup outside the product data directory is NOT guessed at: it is reported
# as left, so the operator knows it is still there.
case_backup_outside_the_data_dir_is_reported_as_left() {
	write_footprint
	printf 'copy' >"${SANDBOX}/home/crm.db.manual.bak"
	run_uninstall_with_tty "yes" --yes --purge-data
	if [ "${STATUS}" -eq "${NO_SCRIPT_STATUS}" ]; then
		skip_case "no usable 'script' on this host"
		return 0
	fi
	assert_status_zero || return 1
	assert_path_present "${SANDBOX}/home/crm.db.manual.bak" || return 1
}

# A dry run creates nothing: no temporary file, no log, no directory.
case_dry_run_writes_nothing_new() {
	write_footprint
	local before after
	before="$(cd "${SANDBOX}" && find . | sort)"
	run_uninstall --purge-data
	after="$(cd "${SANDBOX}" && find . | sort)"
	if [ "${before}" != "${after}" ]; then
		fail_msg "the dry run changed the tree:"
		diff <(printf '%s\n' "${before}") <(printf '%s\n' "${after}") | sed 's/^/      /'
		return 1
	fi
}

# An unknown flag is never ignored.
case_unknown_flag_is_a_usage_error() {
	write_footprint
	run_uninstall --nuke-everything
	assert_status_is 2 || return 1
	assert_output_contains "for usage" || return 1
	assert_nothing_removed || return 1
}

# Without --purge-data nothing is deleted, but the report must still name the LIVE
# database: naming the default while the environment file points elsewhere tells the
# operator about a file that is not the one in use.
case_report_names_the_real_db_path_without_purge() {
	write_footprint
	mkdir -p "${SANDBOX}/elsewhere"
	printf 'SQLite format 3\000' >"${SANDBOX}/elsewhere/other.db"
	printf 'MCP_DB_PATH=%s\n' "${SANDBOX}/elsewhere/other.db" >"$(env_path)"
	chmod 600 "$(env_path)"
	run_uninstall
	assert_status_zero || return 1
	assert_output_contains "left: database: ${SANDBOX}/elsewhere/other.db" || return 1
	assert_output_not_contains "left: database: $(db_path)" || return 1
	assert_path_present "${SANDBOX}/elsewhere/other.db" || return 1
}

# Each of the four MCP_DB_PATH shapes the product refuses is refused here too, and
# none of them deletes anything.
case_trailing_slash_db_path_is_refused() {
	write_footprint
	printf 'MCP_DB_PATH=%s/\n' "$(data_dir)/crm.db" >"$(env_path)"
	chmod 600 "$(env_path)"
	run_uninstall_with_tty "yes" --yes --purge-data
	if [ "${STATUS}" -eq "${NO_SCRIPT_STATUS}" ]; then skip_case "no usable 'script' on this host"; return 0; fi
	assert_status_nonzero || return 1
	assert_output_contains "ends with a slash" || return 1
	assert_path_present "$(db_path)" || return 1
	assert_path_present "$(env_path)" || return 1
}

case_query_db_path_is_refused() {
	write_footprint
	printf 'MCP_DB_PATH=%s?mode=ro\n' "$(data_dir)/crm.db" >"$(env_path)"
	chmod 600 "$(env_path)"
	run_uninstall_with_tty "yes" --yes --purge-data
	if [ "${STATUS}" -eq "${NO_SCRIPT_STATUS}" ]; then skip_case "no usable 'script' on this host"; return 0; fi
	assert_status_nonzero || return 1
	assert_output_contains "query syntax" || return 1
	assert_path_present "$(db_path)" || return 1
}

case_fragment_db_path_is_refused() {
	write_footprint
	printf 'MCP_DB_PATH=%s#frag\n' "$(data_dir)/crm.db" >"$(env_path)"
	chmod 600 "$(env_path)"
	run_uninstall_with_tty "yes" --yes --purge-data
	if [ "${STATUS}" -eq "${NO_SCRIPT_STATUS}" ]; then skip_case "no usable 'script' on this host"; return 0; fi
	assert_status_nonzero || return 1
	assert_output_contains "query syntax" || return 1
	assert_path_present "$(db_path)" || return 1
}

case_root_db_path_is_refused() {
	write_footprint
	printf 'MCP_DB_PATH=/\n' >"$(env_path)"
	chmod 600 "$(env_path)"
	run_uninstall_with_tty "yes" --yes --purge-data
	if [ "${STATUS}" -eq "${NO_SCRIPT_STATUS}" ]; then skip_case "no usable 'script' on this host"; return 0; fi
	assert_status_nonzero || return 1
	assert_output_contains "refusing to purge the filesystem root" || return 1
	assert_path_present "$(db_path)" || return 1
}

# An empty --install-dir is a form error in both of its spellings: silently falling
# back to the default would remove a binary the operator never named.
case_empty_install_dir_is_a_usage_error() {
	write_footprint
	run_uninstall --yes --install-dir ""
	assert_status_is 2 || return 1
	assert_output_contains "non-empty directory" || return 1
	assert_path_present "$(binary_path)" || return 1
	run_uninstall --yes --install-dir=
	assert_status_is 2 || return 1
	assert_path_present "$(binary_path)" || return 1
}

# The help enumerates the four refusals, so an operator reading only --help can
# predict the reasons resolve_db_path enforces.
case_help_enumerates_the_db_refusals() {
	mkdir -p "${SANDBOX}/home"
	run_uninstall --help
	assert_status_zero || return 1
	assert_output_contains "a RELATIVE path" || return 1
	assert_output_contains "ending in a SLASH" || return 1
	assert_output_contains "'?' or '#'" || return 1
	assert_output_contains "the filesystem root" || return 1
}

case_help_exits_zero_and_documents_both_gates() {
	mkdir -p "${SANDBOX}/home"
	run_uninstall --help
	assert_status_zero || return 1
	assert_output_contains "--purge-data" || return 1
	assert_output_contains "--purge-skill" || return 1
	assert_output_contains "/dev/tty" || return 1
}

# ---------------------------------------------------------------------------
# runner
# ---------------------------------------------------------------------------

run_case() {
	CASE_NAME="$1"
	local fn="$2"
	CASE_INDEX=$((CASE_INDEX + 1))
	SANDBOX="${WORK}/cases/${CASE_INDEX}"
	SERVICE_LOG="${SANDBOX}/service.log"
	mkdir -p "${SANDBOX}/home" "${SANDBOX}/tmp"
	: >"${SERVICE_LOG}"
	OUT=""
	STATUS=0
	unset FAKE_UNAME_S FAKE_UNAME_M \
		FAKE_SYSTEMCTL_EXIT FAKE_LOGINCTL_EXIT \
		FAKE_LAUNCHCTL_BOOTOUT_EXIT FAKE_LAUNCHCTL_BOOTSTRAP_EXIT FAKE_LAUNCHCTL_LOAD_EXIT

	local before_skip="${TESTS_SKIPPED}"
	if "${fn}"; then
		if [ "${TESTS_SKIPPED}" -eq "${before_skip}" ]; then
			printf 'ok - %s\n' "${CASE_NAME}"
			TESTS_PASSED=$((TESTS_PASSED + 1))
		fi
	else
		printf 'FAIL - %s\n' "${CASE_NAME}"
		TESTS_FAILED=$((TESTS_FAILED + 1))
	fi
}

main() {
	if [ ! -f "${UNINSTALLER}" ]; then
		printf 'uninstall_test: error: %s not found\n' "${UNINSTALLER}" >&2
		exit 1
	fi
	WORK="$(mktemp -d "${TMPDIR:-/tmp}/uninstall-test.XXXXXX")" || {
		printf 'uninstall_test: error: could not create a temporary directory\n' >&2
		exit 1
	}
	write_stubs
	BASH_BIN="$(command -v bash)" || {
		printf 'uninstall_test: error: bash is not on PATH\n' >&2
		exit 1
	}

	run_case default_is_a_dry_run case_default_is_a_dry_run
	run_case dry_run_reports_what_it_leaves_with_exact_paths case_dry_run_reports_what_it_leaves_with_exact_paths
	run_case yes_removes_binary_and_unit_only case_yes_removes_binary_and_unit_only
	run_case yes_reports_what_it_leaves case_yes_reports_what_it_leaves
	run_case yes_stops_and_disables_the_systemd_unit case_yes_stops_and_disables_the_systemd_unit
	run_case failing_systemctl_degrades_with_a_warning case_failing_systemctl_degrades_with_a_warning
	run_case missing_systemctl_degrades_with_a_warning case_missing_systemctl_degrades_with_a_warning
	run_case yes_boots_out_the_launchd_agent case_yes_boots_out_the_launchd_agent
	run_case launchd_missing_launchctl_degrades case_launchd_missing_launchctl_degrades
	run_case nothing_installed_is_not_a_failure case_nothing_installed_is_not_a_failure
	run_case custom_install_dir_is_honored case_custom_install_dir_is_honored
	run_case purge_data_without_yes_is_a_dry_run case_purge_data_without_yes_is_a_dry_run
	run_case purge_data_without_a_tty_answer_is_refused case_purge_data_without_a_tty_answer_is_refused
	run_case purge_data_with_a_negative_answer_is_refused case_purge_data_with_a_negative_answer_is_refused
	run_case piped_yes_is_not_a_confirmation case_piped_yes_is_not_a_confirmation
	run_case purge_data_with_a_tty_yes_deletes_data_and_env case_purge_data_with_a_tty_yes_deletes_data_and_env
	run_case purge_data_leaves_the_skill_alone case_purge_data_leaves_the_skill_alone
	run_case purge_skill_with_its_own_gate_removes_only_the_skill case_purge_skill_with_its_own_gate_removes_only_the_skill
	run_case purge_skill_without_yes_is_a_dry_run case_purge_skill_without_yes_is_a_dry_run
	run_case purge_data_honors_mcp_db_path_from_the_env_file case_purge_data_honors_mcp_db_path_from_the_env_file
	run_case relative_mcp_db_path_is_refused case_relative_mcp_db_path_is_refused
	run_case backup_with_a_newline_in_its_name_is_purged_intact case_backup_with_a_newline_in_its_name_is_purged_intact
	run_case backup_outside_the_data_dir_is_reported_as_left case_backup_outside_the_data_dir_is_reported_as_left
	run_case dry_run_writes_nothing_new case_dry_run_writes_nothing_new
	run_case unknown_flag_is_a_usage_error case_unknown_flag_is_a_usage_error
	run_case report_names_the_real_db_path_without_purge case_report_names_the_real_db_path_without_purge
	run_case trailing_slash_db_path_is_refused case_trailing_slash_db_path_is_refused
	run_case query_db_path_is_refused case_query_db_path_is_refused
	run_case fragment_db_path_is_refused case_fragment_db_path_is_refused
	run_case root_db_path_is_refused case_root_db_path_is_refused
	run_case empty_install_dir_is_a_usage_error case_empty_install_dir_is_a_usage_error
	run_case help_enumerates_the_db_refusals case_help_enumerates_the_db_refusals
	run_case help_exits_zero_and_documents_both_gates case_help_exits_zero_and_documents_both_gates

	printf '\n%d passed, %d failed, %d skipped\n' "${TESTS_PASSED}" "${TESTS_FAILED}" "${TESTS_SKIPPED}"
	if [ "${TESTS_FAILED}" -ne 0 ]; then
		exit 1
	fi
	exit 0
}

main "$@"
