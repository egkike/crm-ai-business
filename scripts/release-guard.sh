#!/usr/bin/env bash
#
# Release guard: the panel bundle must be in the Go tree BEFORE a release ships
# (F6 T15, odd/tasks/install-release.md).
#
# Why this exists: `//go:embed all:webdist` (internal/webassets/embed.go) matches the
# versioned `.gitkeep`, so the binary compiles with NO panel at all. Nothing downstream
# notices: `go vet`, `go test -race`, `goreleaser check` and `goreleaser release` all stay
# green while the published binary serves a panel without styles, and the operator only
# finds out after installing it on a clean VPS.
#
# Two callers, one rule:
#   - `.github/workflows/release.yml` runs `assets` right after it copies `web/dist` in;
#   - `.goreleaser.yml` runs the same check as a `before.hook`, so a `goreleaser` invoked
#     BY HAND (outside CI, the case a workflow cannot protect) fails here too.
#
# The rule is not new: it is the runtime's own (embed.go — zero stylesheets is a legal
# development state, MORE than one is an ambiguous set the panel refuses to start with).
# For a RELEASE zero is not legal, which is the whole point of a separate guard.
#
# The name contract (.goreleaser.yml <-> scripts/install.sh) is checked by
# `go test ./internal/releasecontract`, not here: it needs no build tree, and it runs in
# the release workflow's suite gate before anything is published.
#
# Usage: bash scripts/release-guard.sh assets [--root DIR]
# Exit 0 when the tree can ship; non-zero with a message naming the cause otherwise.
#
# It must run under bash 3.2 (macOS ships that), so no bash-4 features here.

set -uo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ROOT=""
CHECK=""

die() {
	printf 'release guard: %s\n' "$*" >&2
	exit 1
}

usage() {
	cat >&2 <<'USAGE'
usage: bash scripts/release-guard.sh assets [--root DIR]

  assets        refuse unless internal/webassets/webdist carries exactly one
                stylesheet bundle (the one the panel serves)
  --root DIR    check the tree rooted at DIR instead of this repository
USAGE
}

while [ "$#" -gt 0 ]; do
	case "$1" in
	assets)
		CHECK="assets"
		shift
		;;
	--root)
		[ "$#" -ge 2 ] || {
			usage
			die "--root needs a directory"
		}
		ROOT="$2"
		shift 2
		;;
	-h | --help)
		usage
		exit 0
		;;
	*)
		usage
		exit 2
		;;
	esac
done

[ -n "${CHECK}" ] || {
	usage
	exit 2
}

if [ -z "${ROOT}" ]; then
	ROOT="$(cd "${SCRIPT_DIR}/.." && pwd)"
fi

# guard_assets applies the release criterion to one tree.
guard_assets() {
	local webdist="${ROOT}/internal/webassets/webdist"
	local path bundle="" count=0 dangling=0 dangling_path=""

	[ -d "${webdist}" ] || die "assets: ${webdist} does not exist; the embedded tree is missing, so the panel cannot ship"

	# A glob that matches nothing stays literal, so its existence is probed rather than
	# counted: `_astro/*.css` with no build must read as zero, never as one stray name.
	# A DANGLING symlink is listed by the glob while `[ -e ]` is false for it; ignoring
	# it would hide a stale leftover next to a fresh bundle (or report zero on a tree
	# whose only entry is broken), so it is counted and named as its own cause.
	for path in "${webdist}/_astro/"*.css; do
		if [ -L "${path}" ] && [ ! -e "${path}" ]; then
			dangling=$((dangling + 1))
			[ -n "${dangling_path}" ] || dangling_path="${path}"
			continue
		fi
		[ -e "${path}" ] || continue
		count=$((count + 1))
		[ -n "${bundle}" ] || bundle="${path}"
	done

	if [ "${dangling}" -gt 0 ]; then
		die "assets: dangling symlink under ${webdist}/_astro — ${dangling_path##*/} points to a target that does not exist (leftover of an interrupted or previous build); remove it and rebuild the panel via the 'web build (pnpm, frozen lockfile)' step in .github/workflows/release.yml"
	fi

	if [ "${count}" -eq 0 ]; then
		die "assets: no stylesheet under ${webdist}/_astro — the panel bundle was never copied in, and //go:embed all:webdist would embed only .gitkeep: this release would ship a binary WITHOUT styles while every other check stays green. Run the 'web build (pnpm, frozen lockfile)' step in .github/workflows/release.yml (or the equivalent local build and copy into internal/webassets/webdist) before releasing"
	fi

	if [ "${count}" -gt 1 ]; then
		die "assets: ${count} stylesheets under ${webdist}/_astro — the set is ambiguous (internal/webassets/embed.go refuses it at startup) and a stale bundle from a previous build is the usual cause: empty the tree, keeping .gitkeep, and copy web/dist again. Bundles: $(printf '%s ' "${webdist}/_astro/"*.css)"
	fi

	printf 'release guard: assets ok - %s\n' "${bundle##*/}"
}

case "${CHECK}" in
assets) guard_assets ;;
*)
	usage
	exit 2
	;;
esac
