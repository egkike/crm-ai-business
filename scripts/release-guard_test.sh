#!/usr/bin/env bash
#
# Self-test for scripts/release-guard.sh (F6 T15, odd/tasks/install-release.md).
#
# The guard exists because the failure it prevents is SILENT: a release whose panel
# bundle was never copied still compiles, because `//go:embed all:webdist` matches the
# versioned `.gitkeep` (internal/webassets/embed.go). Every later check stays green while
# the published binary serves a panel without styles.
#
# A guard that cannot fail proves nothing, so every case here builds its own throwaway
# `webdist` and asserts the guard goes RED with a message naming the cause, or GREEN with
# exactly one bundle. Nothing is read from the repository's own `webdist`: on a fresh
# clone it is empty (that is a legal DEVELOPMENT state) and this suite must not depend on
# whether somebody ran the web build in this checkout.
#
# Usage: bash scripts/release-guard_test.sh
# Exit 0 only when every case passes. Each case prints one line:
#   ok - <case name>     /     FAIL - <case name>
# and a failure prints the observed status and output indented below it.
#
# It must run under bash 3.2 (macOS ships that), so no bash-4 features here.

set -uo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
GUARD="${RELEASE_GUARD_UNDER_TEST:-${ROOT}/scripts/release-guard.sh}"

CASES_PASSED=0
CASES_FAILED=0

SANDBOX=""
GUARD_STATUS=0
GUARD_OUTPUT=""

pass() {
	CASES_PASSED=$((CASES_PASSED + 1))
	printf 'ok - %s\n' "$1"
}

fail() {
	CASES_FAILED=$((CASES_FAILED + 1))
	printf 'FAIL - %s\n' "$1"
	printf '%s\n' "$2" | sed 's/^/       /'
}

# new_sandbox creates a tree with the one directory the guard reads, plus the versioned
# placeholder a fresh clone carries.
new_sandbox() {
	SANDBOX="$(mktemp -d "${TMPDIR:-/tmp}/release-guard-test.XXXXXX")" || {
		printf 'cannot create a sandbox under %s\n' "${TMPDIR:-/tmp}" >&2
		exit 1
	}
	mkdir -p "${SANDBOX}/internal/webassets/webdist/_astro" || exit 1
	: >"${SANDBOX}/internal/webassets/webdist/.gitkeep"
}

drop_sandbox() {
	if [ -n "${SANDBOX}" ] && [ -d "${SANDBOX}" ]; then
		rm -rf "${SANDBOX}"
	fi
	SANDBOX=""
}

# add_bundle writes one stylesheet the way Astro names it: <name>.<hash>.css.
add_bundle() {
	printf '/* %s */\n' "$1" >"${SANDBOX}/internal/webassets/webdist/_astro/design-layer.$1.css"
}

# add_dangling_bundle writes a stylesheet NAME whose target does not exist: the leftover
# of a deleted or half-copied build. `-e` is false for it while the glob still lists it.
add_dangling_bundle() {
	ln -s "${SANDBOX}/internal/webassets/webdist/_astro/gone.$1.css" \
		"${SANDBOX}/internal/webassets/webdist/_astro/design-layer.$1.css"
}

run_guard() {
	# A guard that never launched is a HARNESS failure, not a red case (R2-004): a
	# directory or missing path cannot be run by bash (126/127), and counting that as
	# "the guard refused" would make a broken harness look like a caught defect.
	if [ ! -f "${GUARD}" ] || [ ! -r "${GUARD}" ]; then
		printf 'harness error: release guard not runnable at %s\n' "${GUARD}" >&2
		exit 2
	fi
	GUARD_OUTPUT="$(bash "${GUARD}" "$@" 2>&1)"
	GUARD_STATUS=$?
	if [ "${GUARD_STATUS}" -eq 126 ] || [ "${GUARD_STATUS}" -eq 127 ]; then
		printf 'harness error: release guard failed to launch (status %s): %s\n' "${GUARD_STATUS}" "${GUARD_OUTPUT}" >&2
		exit 2
	fi
}

# assert_red requires a non-zero status AND a message naming the cause: a guard that
# fails for the wrong reason is as useless as one that passes.
assert_red() {
	local name="$1" expected="$2"
	if [ "${GUARD_STATUS}" -eq 0 ]; then
		fail "${name}" "expected a non-zero status, got 0; output:
${GUARD_OUTPUT}"
		return
	fi
	case "${GUARD_OUTPUT}" in
	*"${expected}"*)
		pass "${name}"
		;;
	*)
		fail "${name}" "status ${GUARD_STATUS} was right but the message never said '${expected}'; output:
${GUARD_OUTPUT}"
		;;
	esac
}

assert_green() {
	local name="$1"
	if [ "${GUARD_STATUS}" -ne 0 ]; then
		fail "${name}" "expected status 0, got ${GUARD_STATUS}; output:
${GUARD_OUTPUT}"
		return
	fi
	pass "${name}"
}

# --- the criterion ------------------------------------------------------------

case_assets_refuses_a_placeholder_only_tree() {
	# The exact state of a fresh clone, and the state a `goreleaser` run by hand builds
	# from: the binary compiles, the panel is absent.
	new_sandbox
	run_guard assets --root "${SANDBOX}"
	assert_red "assets refuses a webdist with only .gitkeep" "no stylesheet"
	drop_sandbox
}

case_assets_refuses_two_bundles() {
	# A stale bundle left next to a fresh one: the runtime refuses this set too
	# (internal/webassets/embed.go treats more than one as ambiguous), so the guard
	# reuses that rule instead of inventing a second one.
	new_sandbox
	add_bundle abc123
	add_bundle def456
	run_guard assets --root "${SANDBOX}"
	assert_red "assets refuses two bundles as ambiguous" "ambiguous"
	drop_sandbox
}

case_assets_accepts_exactly_one_bundle() {
	new_sandbox
	add_bundle abc123
	run_guard assets --root "${SANDBOX}"
	assert_green "assets accepts exactly one bundle"
	drop_sandbox
}

case_assets_names_the_bundle_it_accepts() {
	new_sandbox
	add_bundle abc123
	run_guard assets --root "${SANDBOX}"
	if [ "${GUARD_STATUS}" -ne 0 ]; then
		fail "assets names the bundle it accepts" "expected status 0, got ${GUARD_STATUS}; output:
${GUARD_OUTPUT}"
		drop_sandbox
		return
	fi
	case "${GUARD_OUTPUT}" in
	*design-layer.abc123.css*)
		pass "assets names the bundle it accepts"
		;;
	*)
		fail "assets names the bundle it accepts" "the success message does not name the shipped bundle, so an operator cannot tell AT ALL which one went out; output:
${GUARD_OUTPUT}"
		;;
	esac
	drop_sandbox
}

case_assets_refuses_a_missing_webdist() {
	new_sandbox
	rm -rf "${SANDBOX}/internal/webassets/webdist"
	run_guard assets --root "${SANDBOX}"
	assert_red "assets refuses a missing webdist" "does not exist"
	drop_sandbox
}

case_assets_ignores_a_non_css_asset_in_astro() {
	# Only the stylesheet decides: an Astro build that emits its JS or font chunks only
	# must not be read as a panel bundle, and must not be counted as a second one either.
	new_sandbox
	add_bundle abc123
	printf '/* not a stylesheet */\n' >"${SANDBOX}/internal/webassets/webdist/_astro/hoisted.abc123.js"
	run_guard assets --root "${SANDBOX}"
	assert_green "assets ignores non-CSS assets in _astro"
	drop_sandbox
}

# --- the interface ------------------------------------------------------------

case_assets_refuses_a_dangling_stylesheet_symlink() {
	# A dangling `*.css` symlink under _astro is a leftover of a previous bundle: it is
	# listed by the glob but `[ -e ]` is false for it, so counting only existing files
	# skips it and a fresh bundle next to it reads as the only one.
	new_sandbox
	add_bundle abc123
	add_dangling_bundle stale999
	run_guard assets --root "${SANDBOX}"
	assert_red "assets refuses a dangling stylesheet symlink next to a fresh bundle" "dangling symlink"
	drop_sandbox
}

case_assets_refuses_a_lone_dangling_stylesheet_symlink() {
	# The other direction of the same rest: a dangling symlink as the ONLY match must not
	# be read as "zero stylesheets, the panel was never copied in" — the cause is the
	# broken entry, and the message has to name it.
	new_sandbox
	add_dangling_bundle stale999
	run_guard assets --root "${SANDBOX}"
	assert_red "assets refuses a lone dangling stylesheet symlink" "dangling symlink"
	drop_sandbox
}

case_guard_names_the_release_workflow_step_it_mirrors() {
	# R2-002: the remedy for an empty bundle lives on ONE side — the release workflow
	# step that builds and copies the panel — and the guard names it instead of
	# retyping the command. This case pins the reference so a renamed step cannot drift.
	local step="web build (pnpm, frozen lockfile)" guard_text workflow_text

	if [ ! -f "${ROOT}/.github/workflows/release.yml" ]; then
		fail "the guard names the release workflow step it mirrors" "missing ${ROOT}/.github/workflows/release.yml"
		return
	fi
	guard_text="$(cat "${GUARD}")"
	workflow_text="$(cat "${ROOT}/.github/workflows/release.yml")"
	case "${guard_text}" in
	*"${step}"*) ;;
	*)
		fail "the guard names the release workflow step it mirrors" "the guard never names the workflow step '${step}', so the operator is sent to a copy of the command instead of the single source"
		return
		;;
	esac
	case "${workflow_text}" in
	*"- name: ${step}"*)
		pass "the guard names the release workflow step it mirrors"
		;;
	*)
		fail "the guard names the release workflow step it mirrors" "release.yml has no step named '${step}', so the remedy the guard points at no longer exists"
		;;
	esac
}

case_harness_distinguishes_a_launch_failure_from_red() {
	# R2-004: a guard that never launched is a HARNESS failure, not a red case. A
	# directory is a path the interpreter cannot start (status 126) and a missing path is
	# 127; neither may be counted as the guard refusing.
	local sandbox="" output="" status=0

	new_sandbox
	sandbox="${SANDBOX}"
	mkdir -p "${sandbox}/not-a-script"
	output="$(RELEASE_GUARD_UNDER_TEST="${sandbox}/not-a-script" bash "${BASH_SOURCE[0]}" 2>&1)" || status=$?
	if [ "${status}" -eq 0 ]; then
		fail "the harness distinguishes a launch failure from red" "a guard that cannot be launched exited 0; output:
${output}"
		drop_sandbox
		return
	fi
	case "${output}" in
	*"harness error"*)
		pass "the harness distinguishes a launch failure from red"
		;;
	*)
		fail "the harness distinguishes a launch failure from red" "status ${status} was non-zero but the harness never said 'harness error'; output:
${output}"
		;;
	esac
	drop_sandbox
}

case_guard_rejects_an_unknown_check() {
	new_sandbox
	run_guard nonsense --root "${SANDBOX}"
	assert_red "the guard rejects an unknown check" "usage"
	drop_sandbox
}

case_guard_rejects_a_checkless_invocation() {
	new_sandbox
	run_guard --root "${SANDBOX}"
	assert_red "the guard refuses to run without a check" "usage"
	drop_sandbox
}

case_guard_rejects_a_root_without_a_value() {
	new_sandbox
	run_guard assets --root
	assert_red "the guard rejects --root without a directory" "--root needs a directory"
	drop_sandbox
}

main() {
	case_assets_refuses_a_placeholder_only_tree
	case_assets_refuses_two_bundles
	case_assets_accepts_exactly_one_bundle
	case_assets_names_the_bundle_it_accepts
	case_assets_refuses_a_missing_webdist
	case_assets_ignores_a_non_css_asset_in_astro
	case_assets_refuses_a_dangling_stylesheet_symlink
	case_assets_refuses_a_lone_dangling_stylesheet_symlink
	case_guard_names_the_release_workflow_step_it_mirrors
	case_harness_distinguishes_a_launch_failure_from_red
	case_guard_rejects_an_unknown_check
	case_guard_rejects_a_checkless_invocation
	case_guard_rejects_a_root_without_a_value

	printf '\n%d passed, %d failed\n' "${CASES_PASSED}" "${CASES_FAILED}"
	if [ "${CASES_FAILED}" -ne 0 ]; then
		exit 1
	fi
	exit 0
}

main "$@"
