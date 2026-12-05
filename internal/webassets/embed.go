// Package webassets embeds the panel's compiled DESIGN LAYER — the Astro build of
// `web/` — and answers the one stylesheet that ships with it.
//
// Why an embed and not a directory: the binary must ship the panel's CSS, and a path on
// disk would make the deployment depend on a build step nobody verified (AGENTS.md: the
// panel is static assets embedded in the Go binary). Why the Odd shape — a tree plus a
// globbed name — and not a fixed file name: Astro writes the bundle with a CONTENT HASH
// in the name (`_astro/design-layer.<hash>.css`), which is what makes the immutable cache
// of C7 honest. A hardcoded name would break on every asset change; a directory listing at
// request time would put the build's layout into the hot path.
//
// The placeholder `webdist/.gitkeep` is versioned and everything else under `webdist/` is
// gitignored: generated assets are never committed, and `//go:embed all:webdist` still
// compiles before the first `pnpm --dir web build`.
//
// # The build step, and the trap it carries
//
// The documented step is `pnpm --dir web build && cp -r web/dist/. internal/webassets/webdist/`.
// `cp` does not remove what a previous build left: after a CSS change the tree holds the
// OLD bundle next to the new one, and the ambiguity rule above then refuses to start. That
// is the rule working, not a bug, and the remedy is to empty `webdist/` (keeping .gitkeep)
// before copying. The alternative — always taking the newest bundle — would make a
// half-published dist invisible, which is the failure this package exists to prevent.
package webassets

import (
	"embed"
	"fmt"
	"io/fs"
	"sort"
	"strings"
	"sync"
)

// distRoot is the directory inside the embed whose contents the panel serves at /assets/.
const distRoot = "webdist"

// stylesheetGlob is where Astro puts the CSS bundle: web/dist/_astro/<name>.<hash>.css,
// copied verbatim into webdist.
const stylesheetGlob = "_astro/*.css"

// embedded is the build output. The placeholder keeps it non-empty before any build, so
// this directive never fails and a fresh clone compiles.
//
//go:embed all:webdist
var embedded embed.FS

var (
	resolveOnce sync.Once
	tree        fs.FS
	stylesheet  string
	resolveErr  error
)

// Embedded answers the panel's static tree and the stylesheet's path INSIDE that tree
// (empty when no build has been copied in). Resolution happens once per process.
//
// Three sizes are legal and each one has a defined answer:
//
//   - ZERO bundles: no `web/dist` build has been copied into webdist — development, and
//     CI before the web step. The tree is served, the path is empty and documents render
//     without a <link>. It is a state, never a crash, and it is visible in the page.
//   - EXACTLY ONE: that bundle.
//   - MORE THAN ONE: an AMBIGUOUS asset set and a fail-closed error. Picking one — the
//     newest, the first alphabetically — would serve a stale or half-published design
//     layer while the operator has no way to see which one won. The composition root
//     turns this into a refusal to start.
//
// The path is deliberately NOT a URL: the /assets/ mount point belongs to
// internal/web, the package that owns the routes, so the embedded assets stay
// mount-agnostic.
func Embedded() (fs.FS, string, error) {
	resolveOnce.Do(func() { tree, stylesheet, resolveErr = resolve(embedded, distRoot) })
	return tree, stylesheet, resolveErr
}

// resolve is the tested core of Embedded: the tree rooted at base and the stylesheet path
// (relative to that root) of the single CSS bundle inside it.
func resolve(source fs.FS, base string) (fs.FS, string, error) {
	tree, err := fs.Sub(source, base)
	if err != nil {
		return nil, "", fmt.Errorf("recursos del panel: no existe el directorio embebido %q: %w", base, err)
	}
	// fs.Sub is lazy for a filesystem that does not implement it, so the root is checked
	// explicitly: a missing tree must be an error here, never "zero bundles" later.
	if _, err := fs.Stat(tree, "."); err != nil {
		return nil, "", fmt.Errorf("recursos del panel: no se pudo abrir el directorio embebido %q: %w", base, err)
	}

	matches, err := fs.Glob(tree, stylesheetGlob)
	if err != nil {
		return nil, "", fmt.Errorf("recursos del panel: no se pudo inspeccionar %q: %w", stylesheetGlob, err)
	}
	switch len(matches) {
	case 0:
		return tree, "", nil
	case 1:
		return tree, matches[0], nil
	default:
		sort.Strings(matches)
		return nil, "", fmt.Errorf(
			"recursos del panel: %d hojas de estilo en %s/%s (%s); el conjunto es ambiguo y se esperaba exactamente una — compilá con `pnpm --dir web build` y copiá web/dist limpio",
			len(matches), base, stylesheetGlob, strings.Join(matches, ", "))
	}
}
