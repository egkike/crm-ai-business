package webassets

import (
	"io/fs"
	"strings"
	"testing"
	"testing/fstest"
)

// TestResolveSizes pins the three legal sizes of the asset set (C1/C8 of
// odd/tasks/internal-panel.md): zero bundles is a development STATE (empty path, no
// error), exactly one is the bundle, and two are an ambiguous set that must fail closed
// instead of serving a design layer nobody chose.
func TestResolveSizes(t *testing.T) {
	cases := []struct {
		name       string
		files      fstest.MapFS
		wantSheet  string
		wantErrSub string
	}{
		{
			name: "cero hojas es un estado, no un error",
			files: fstest.MapFS{
				"webdist/.gitkeep": &fstest.MapFile{},
			},
			wantSheet: "",
		},
		{
			name: "una hoja es la del build",
			files: fstest.MapFS{
				"webdist/.gitkeep":                       &fstest.MapFile{},
				"webdist/_astro/design-layer.abc123.css": &fstest.MapFile{Data: []byte("body{}")},
				"webdist/design-layer/index.html":        &fstest.MapFile{Data: []byte("<html></html>")},
			},
			wantSheet: "_astro/design-layer.abc123.css",
		},
		{
			name: "dos hojas son un conjunto ambiguo",
			files: fstest.MapFS{
				"webdist/_astro/design-layer.abc123.css": &fstest.MapFile{Data: []byte("a{}")},
				"webdist/_astro/design-layer.def456.css": &fstest.MapFile{Data: []byte("b{}")},
			},
			wantErrSub: "conjunto es ambiguo",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tree, sheet, err := resolve(tc.files, "webdist")

			if tc.wantErrSub != "" {
				if err == nil {
					t.Fatalf("resolve() = nil error, se espera el rechazo del conjunto ambiguo")
				}
				if !strings.Contains(err.Error(), tc.wantErrSub) {
					t.Fatalf("resolve() error = %q, se espera que mencione %q", err, tc.wantErrSub)
				}
				if tree != nil || sheet != "" {
					t.Fatalf("resolve() ambiguo devolvió árbol y hoja (%v, %q); debe fallar cerrado", tree, sheet)
				}
				return
			}

			if err != nil {
				t.Fatalf("resolve() error inesperado: %v", err)
			}
			if sheet != tc.wantSheet {
				t.Fatalf("resolve() hoja = %q, se espera %q", sheet, tc.wantSheet)
			}
			// The tree must be rooted at webdist, so the panel serves /assets/<path>
			// without a second prefix.
			if tc.wantSheet != "" {
				if _, err := fs.Stat(tree, tc.wantSheet); err != nil {
					t.Fatalf("el árbol resuelto no contiene %q: %v", tc.wantSheet, err)
				}
				return
			}
			if _, err := fs.Stat(tree, ".gitkeep"); err != nil {
				t.Fatalf("el árbol resuelto no está enraizado en webdist: %v", err)
			}
		})
	}
}

// TestResolveRefusesAMissingTree pins the fail-closed answer for an embed that has no
// distRoot at all: a missing asset tree is an error, never "zero bundles".
func TestResolveRefusesAMissingTree(t *testing.T) {
	tree, sheet, err := resolve(fstest.MapFS{"otro/.gitkeep": &fstest.MapFile{}}, "webdist")
	if err == nil {
		t.Fatalf("resolve() = nil error, se espera el rechazo de un árbol ausente")
	}
	if tree != nil || sheet != "" {
		t.Fatalf("resolve() devolvió árbol y hoja (%v, %q) sobre un árbol ausente", tree, sheet)
	}
}

// TestEmbeddedSeesTheCommittedPlaceholder keeps the production path honest: the embed
// directive must compile against the versioned placeholder, and a tree without a build
// must answer "no stylesheet" instead of failing.
func TestEmbeddedSeesTheCommittedPlaceholder(t *testing.T) {
	tree, sheet, err := Embedded()
	if err != nil {
		t.Fatalf("Embedded() error inesperado: %v", err)
	}
	if tree == nil {
		t.Fatalf("Embedded() devolvió un árbol nil")
	}
	if _, statErr := fs.Stat(tree, "."); statErr != nil {
		t.Fatalf("el árbol embebido no se puede abrir: %v", statErr)
	}
	// When a real build was copied in, the sheet must be the single CSS bundle under
	// _astro/; when it was not, it is empty. Anything else is the ambiguity the resolver
	// already refuses, so here only the shape is asserted.
	if sheet != "" && !strings.HasPrefix(sheet, "_astro/") {
		t.Fatalf("Embedded() hoja = %q, se espera una ruta bajo _astro/", sheet)
	}
}
