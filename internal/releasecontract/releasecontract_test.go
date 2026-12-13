package releasecontract

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// repoFile reads one of the release-path files from the repository root. The test
// package lives two directories below the root (internal/releasecontract), so every
// assertion is made against the bytes that will actually ship, never a copy.
func repoFile(t *testing.T, name string) string {
	t.Helper()
	path := filepath.Join("..", "..", name)
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("no se pudo leer %s: %v (el guard del contrato de release necesita el árbol completo)", path, err)
	}
	return string(content)
}

// TestReleaseContractHoldsInThisRepository is the assertion that keeps a published
// release installable: the GoReleaser config, the installer and the release workflow
// are three files that must name the same artifacts. Nothing at runtime compares them
// — a rename publishes fine and breaks the operator's install — so this test is the
// only place the agreement is checked, and it runs wherever `go test` runs, including
// the release workflow's own suite gate before publishing.
func TestReleaseContractHoldsInThisRepository(t *testing.T) {
	installer := repoFile(t, filepath.Join("scripts", "install.sh"))
	goreleaser := repoFile(t, ".goreleaser.yml")
	workflow := repoFile(t, filepath.Join(".github", "workflows", "release.yml"))

	violations := Check(installer, goreleaser, workflow)
	if len(violations) != 0 {
		t.Fatalf("el contrato de nombres del release no se cumple (%d divergencia(s)):\n  %s",
			len(violations), strings.Join(violations, "\n  "))
	}
}

// TestCheckDetectsDrift proves the test above can fail. A contract check that only
// ever says "ok" is decoration: every case here starts from the REAL files and makes
// one surgical change, the kind a rename or a hurried edit produces, then requires
// exactly one violation naming that field. The real files are the fixture on purpose —
// a hand-written YAML sample would drift from the shipping file and stop proving
// anything about it.
func TestCheckDetectsDrift(t *testing.T) {
	installer := repoFile(t, filepath.Join("scripts", "install.sh"))
	goreleaser := repoFile(t, ".goreleaser.yml")
	workflow := repoFile(t, filepath.Join(".github", "workflows", "release.yml"))

	const (
		archiveTemplate  = `{{ .ProjectName }}_{{ .Version }}_{{ .Os }}_{{ .Arch }}`
		checksumTemplate = `{{ .ProjectName }}_{{ .Version }}_checksums.txt`
		baseURL          = `readonly RELEASE_BASE_URL="https://github.com/${REPO_SLUG}/releases/download"`
		tagTrigger       = `tags: ["v*"]`
	)

	tests := []struct {
		name        string
		installer   string
		goreleaser  string
		workflow    string
		wantNaming  string
		description string
	}{
		{
			name:       "project name renamed in goreleaser",
			goreleaser: replaceOnce(t, goreleaser, "project_name: crm-ai-business", "project_name: otro-producto"),
			wantNaming: "project_name",
		},
		{
			name:       "binary renamed in goreleaser",
			goreleaser: replaceOnce(t, goreleaser, "binary: crm-ai-business", "binary: otro-binario"),
			wantNaming: "binary",
		},
		{
			name:       "archive name template changed",
			goreleaser: replaceOnce(t, goreleaser, archiveTemplate, `{{ .ProjectName }}-{{ .Version }}-{{ .Os }}-{{ .Arch }}`),
			wantNaming: "name_template",
		},
		{
			name:       "archive format changed",
			goreleaser: replaceOnce(t, goreleaser, "      - tar.gz", "      - zip"),
			wantNaming: "formats",
		},
		{
			name:       "checksums name template changed",
			goreleaser: replaceOnce(t, goreleaser, checksumTemplate, `{{ .ProjectName }}_{{ .Version }}_sha256.txt`),
			wantNaming: "checksums",
		},
		{
			name:       "checksum algorithm changed",
			goreleaser: replaceOnce(t, goreleaser, "algorithm: sha256", "algorithm: sha512"),
			wantNaming: "sha256",
		},
		{
			name:       "a platform dropped from the matrix",
			goreleaser: replaceOnce(t, goreleaser, "      - darwin\n", ""),
			wantNaming: "darwin",
		},
		{
			name:       "an extra platform added to the matrix",
			goreleaser: replaceOnce(t, goreleaser, "      - arm64\n", "      - arm64\n      - riscv64\n"),
			wantNaming: "riscv64",
		},
		{
			name:       "release base URL points somewhere else",
			installer:  replaceOnce(t, installer, baseURL, `readonly RELEASE_BASE_URL="https://github.com/${REPO_SLUG}/releases/latest"`),
			wantNaming: "releases/download",
		},
		{
			name:       "installer stops prefixing the tag with v",
			installer:  replaceOnce(t, installer, `RELEASE_URL="${RELEASE_BASE_URL}/v${VERSION}"`, `RELEASE_URL="${RELEASE_BASE_URL}/${VERSION}"`),
			wantNaming: "RELEASE_URL",
		},
		{
			name:       "workflow triggers on a tag the installer cannot address",
			workflow:   replaceOnce(t, workflow, tagTrigger, `tags: ["release-*"]`),
			wantNaming: "tags",
		},
		{
			name:       "installer gains a placeholder the templates never learned",
			installer:  replaceOnce(t, installer, `ASSET_NAME="${PROG_NAME}_${VERSION}_${PLATFORM_OS}_${PLATFORM_ARCH}.tar.gz"`, `ASSET_NAME="${PROG_NAME}_${VERSION}_${PLATFORM_OS}_${MACHINE}.tar.gz"`),
			wantNaming: "MACHINE",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			// A case that does not mutate a file uses the real one: the point of the
			// table is that exactly ONE input diverges.
			input := func(mutated, real string) string {
				if mutated == "" {
					return real
				}
				return mutated
			}
			violations := Check(input(test.installer, installer), input(test.goreleaser, goreleaser), input(test.workflow, workflow))
			if len(violations) != 1 {
				t.Fatalf("se esperaba exactamente 1 divergencia, se obtuvieron %d:\n  %s",
					len(violations), strings.Join(violations, "\n  "))
			}
			if !strings.Contains(violations[0], test.wantNaming) {
				t.Fatalf("la divergencia no nombra %q, que es lo que el operador necesita leer para arreglarla:\n  %s",
					test.wantNaming, violations[0])
			}
		})
	}
}

// TestCheckReportsEveryDriftAtOnce pins the shape of the report: one broken line must
// not hide the next one, because an operator fixing a release reads the whole list in
// a single pass instead of rerunning the suite per field.
func TestCheckReportsEveryDriftAtOnce(t *testing.T) {
	installer := repoFile(t, filepath.Join("scripts", "install.sh"))
	goreleaser := replaceOnce(t, repoFile(t, ".goreleaser.yml"),
		"project_name: crm-ai-business", "project_name: otro-producto")
	goreleaser = replaceOnce(t, goreleaser, "algorithm: sha256", "algorithm: sha512")
	workflow := repoFile(t, filepath.Join(".github", "workflows", "release.yml"))

	violations := Check(installer, goreleaser, workflow)
	if len(violations) < 2 {
		t.Fatalf("se esperaban al menos 2 divergencias (project_name y algorithm), se obtuvieron %d:\n  %s",
			len(violations), strings.Join(violations, "\n  "))
	}
}

// TestCheckDoesNotDependOnKeyOrder pins the parser's independence from the layout of the
// file: a list item belongs to the last key that OPENED a list, so moving an unrelated
// block (here `env`, whose item is `CGO_ENABLED=0`) next to the platform matrix must not
// turn that item into a platform. Without this the contract would go red for a change
// that breaks nothing, and the natural reaction — editing the expectation — would be the
// wrong fix.
func TestCheckDoesNotDependOnKeyOrder(t *testing.T) {
	installer := repoFile(t, filepath.Join("scripts", "install.sh"))
	workflow := repoFile(t, filepath.Join(".github", "workflows", "release.yml"))

	const envBlock = "    env:\n      - CGO_ENABLED=0\n"
	reordered := replaceOnce(t, repoFile(t, ".goreleaser.yml"), envBlock, "")
	reordered = replaceOnce(t, reordered, "    goarch:\n", envBlock+"    goarch:\n")

	if violations := Check(installer, reordered, workflow); len(violations) != 0 {
		t.Fatalf("reordenar un bloque que no es la matriz no puede romper el contrato (%d divergencia(s)):\n  %s",
			len(violations), strings.Join(violations, "\n  "))
	}
}

// TestCheckAcceptsTheOtherValidYAMLShapes pins the two shapes a workflow or a GoReleaser
// config legitimately takes and a line-oriented parser can easily misread. Each of these
// used to be reported as a divergence, which BLOCKS a release: a guard that rejects a
// valid config is a guard the next maintainer weakens instead of trusting.
func TestCheckAcceptsTheOtherValidYAMLShapes(t *testing.T) {
	installer := repoFile(t, filepath.Join("scripts", "install.sh"))
	workflow := repoFile(t, filepath.Join(".github", "workflows", "release.yml"))
	goreleaser := repoFile(t, ".goreleaser.yml")

	tests := []struct {
		name       string
		goreleaser string
		workflow   string
	}{
		{
			name:       "formats declared as an inline sequence",
			goreleaser: replaceOnce(t, goreleaser, "    formats:\n      - tar.gz\n", "    formats: [tar.gz]\n"),
			workflow:   workflow,
		},
		{
			name:       "checksum algorithm carries a trailing comment",
			goreleaser: replaceOnce(t, goreleaser, "  algorithm: sha256\n", "  algorithm: sha256 # checked by the installer as 64 hexadecimal chars\n"),
			workflow:   workflow,
		},
		{
			name:       "tags declared as a block sequence",
			goreleaser: goreleaser,
			workflow:   replaceOnce(t, workflow, `    tags: ["v*"]`, "    tags:\n      - v*"),
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if violations := Check(installer, test.goreleaser, test.workflow); len(violations) != 0 {
				t.Fatalf("una forma válida de YAML no puede leerse como divergencia (%d):\n  %s",
					len(violations), strings.Join(violations, "\n  "))
			}
		})
	}
}

// TestCheckRequiresEveryTriggerToCarryV is the other side of the tag rule: adding a
// second trigger pattern next to `v*` publishes a release under a tag the installer can
// never address, so reading only the first pattern is not enough.
func TestCheckRequiresEveryTriggerToCarryV(t *testing.T) {
	installer := repoFile(t, filepath.Join("scripts", "install.sh"))
	goreleaser := repoFile(t, ".goreleaser.yml")
	workflow := replaceOnce(t, repoFile(t, filepath.Join(".github", "workflows", "release.yml")),
		`tags: ["v*"]`, `tags: ["v*", "release-*"]`)

	violations := Check(installer, goreleaser, workflow)
	if len(violations) != 1 {
		t.Fatalf("se esperaba exactamente 1 divergencia por el segundo patrón, se obtuvieron %d:\n  %s",
			len(violations), strings.Join(violations, "\n  "))
	}
	if !strings.Contains(violations[0], "release-*") {
		t.Fatalf("la divergencia tiene que nombrar el patrón que sobra:\n  %s", violations[0])
	}
}

// TestCheckRefusesAnIgnoreItCannotSubtract pins the honest answer to a platform the
// config excludes: `ignore`/`ignores` is invisible to a bare goos×goarch product, so
// counting an excluded platform as covered is the same silent 404 the assets guard
// prevents. The check must refuse loudly and name the construct instead of guessing.
func TestCheckRefusesAnIgnoreItCannotSubtract(t *testing.T) {
	installer := repoFile(t, filepath.Join("scripts", "install.sh"))
	workflow := repoFile(t, filepath.Join(".github", "workflows", "release.yml"))
	ignoring := replaceOnce(t, repoFile(t, ".goreleaser.yml"),
		"    env:\n", "    ignore:\n      - goos: darwin\n        goarch: arm64\n    env:\n")

	violations := Check(installer, ignoring, workflow)
	if len(violations) != 1 {
		t.Fatalf("se esperaba exactamente 1 divergencia por el ignore, se obtuvieron %d:\n  %s",
			len(violations), strings.Join(violations, "\n  "))
	}
	if !strings.Contains(violations[0], "ignore") {
		t.Fatalf("la divergencia tiene que nombrar la clave `ignore`, que no sabe restar:\n  %s", violations[0])
	}
}

// replaceOnce fails the test when the anchor is absent: a mutation test whose fixture
// silently stops matching is a green test proving nothing.
func replaceOnce(t *testing.T, source, old, replacement string) string {
	t.Helper()
	if !strings.Contains(source, old) {
		t.Fatalf("el fixture no contiene %q: el archivo real cambió y este caso ya no prueba nada", old)
	}
	return strings.Replace(source, old, replacement, 1)
}
