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
		t.Fatalf("could not read %s: %v (the release contract check needs the whole tree)", path, err)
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
		t.Fatalf("the release name contract is broken (%d divergence(s)):\n  %s",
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
				t.Fatalf("expected exactly 1 divergence, got %d:\n  %s",
					len(violations), strings.Join(violations, "\n  "))
			}
			if !strings.Contains(violations[0], test.wantNaming) {
				t.Fatalf("the divergence does not name %q, which is what the operator needs to read to fix it:\n  %s",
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
		t.Fatalf("expected at least 2 divergences (project_name and algorithm), got %d:\n  %s",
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
		t.Fatalf("reordering a block that is not the matrix cannot break the contract (%d divergence(s)):\n  %s",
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
				t.Fatalf("a valid YAML shape cannot be read as a divergence (%d):\n  %s",
					len(violations), strings.Join(violations, "\n  "))
			}
		})
	}
}

// TestCheckAcceptsTheDocumentedParserShapes pins R1-yaml-parser-fragility in the
// ACCEPT direction: the shapes parseGoreleaser's doc comment declares readable must
// stay readable, so a refactor of the config cannot be read as a rename. Quoted keys
// and values, a quoted list item, deeper indentation inside a list item and a dash-only
// list item with its body on the next line are all ordinary YAML a maintainer writes
// without thinking about this parser.
func TestCheckAcceptsTheDocumentedParserShapes(t *testing.T) {
	installer := repoFile(t, filepath.Join("scripts", "install.sh"))
	workflow := repoFile(t, filepath.Join(".github", "workflows", "release.yml"))
	goreleaser := repoFile(t, ".goreleaser.yml")

	tests := []struct {
		name       string
		goreleaser string
	}{
		{
			name: "a quoted scalar value and a quoted key",
			goreleaser: func() string {
				g := replaceOnce(t, goreleaser, "project_name: crm-ai-business", `"project_name": "crm-ai-business"`)
				return replaceOnce(t, g, "  algorithm: sha256", `  "algorithm": "sha256"`)
			}(),
		},
		{
			name:       "a quoted list item",
			goreleaser: replaceOnce(t, goreleaser, "      - tar.gz", `      - "tar.gz"`),
		},
		{
			name:       "deeper indentation inside a list item",
			goreleaser: replaceOnce(t, goreleaser, "    goos:\n      - linux\n      - darwin\n", "      goos:\n          - linux\n          - darwin\n"),
		},
		{
			name:       "a dash-only list item with its body on the next line",
			goreleaser: replaceOnce(t, goreleaser, "  - id: crm-ai-business\n", "  -\n    id: crm-ai-business\n"),
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if violations := Check(installer, test.goreleaser, workflow); len(violations) != 0 {
				t.Fatalf("a documented YAML shape cannot be read as a divergence (%d):\n  %s",
					len(violations), strings.Join(violations, "\n  "))
			}
		})
	}
}

// TestCheckRefusesAYAMLFormOutsideItsBoundary pins R2-003: the parser reads a
// documented subset of YAML, and a value outside it must fail CLOSED with a message
// that says so. Reporting it as a name divergence would send the operator hunting a
// rename that never happened — the one failure mode a boundary must not have.
func TestCheckRefusesAYAMLFormOutsideItsBoundary(t *testing.T) {
	installer := repoFile(t, filepath.Join("scripts", "install.sh"))
	workflow := repoFile(t, filepath.Join(".github", "workflows", "release.yml"))

	blockScalar := replaceOnce(t, repoFile(t, ".goreleaser.yml"),
		"    name_template: \"{{ .ProjectName }}_{{ .Version }}_{{ .Os }}_{{ .Arch }}\"\n",
		"    name_template: >-\n      {{ .ProjectName }}_{{ .Version }}_{{ .Os }}_{{ .Arch }}\n")

	violations := Check(installer, blockScalar, workflow)
	if len(violations) != 1 {
		t.Fatalf("expected exactly 1 violation for the block scalar, got %d:\n  %s",
			len(violations), strings.Join(violations, "\n  "))
	}
	if !strings.Contains(violations[0], "block scalar") {
		t.Fatalf("the violation has to name the construct outside the parser's boundary:\n  %s", violations[0])
	}
	if !strings.Contains(violations[0], "outside the YAML subset") {
		t.Fatalf("the violation has to say the failure is the parser's boundary, not a rename:\n  %s", violations[0])
	}
}

// TestCheckRequiresExactlyOneArchiveFormat pins R3-extra-formats-uncompared: the
// installer builds ONE asset name from one extension, so a config that declares
// tar.gz AND zip publishes an artifact nothing installs while the check compares only
// formats[0]. The contract demands exactly one format instead of silently reading the
// first of several.
func TestCheckRequiresExactlyOneArchiveFormat(t *testing.T) {
	installer := repoFile(t, filepath.Join("scripts", "install.sh"))
	workflow := repoFile(t, filepath.Join(".github", "workflows", "release.yml"))
	twoFormats := replaceOnce(t, repoFile(t, ".goreleaser.yml"),
		"      - tar.gz\n", "      - tar.gz\n      - zip\n")

	violations := Check(installer, twoFormats, workflow)
	if len(violations) != 1 {
		t.Fatalf("expected exactly 1 divergence for the two archive formats, got %d:\n  %s",
			len(violations), strings.Join(violations, "\n  "))
	}
	if !strings.Contains(violations[0], "formats") || !strings.Contains(violations[0], "zip") {
		t.Fatalf("the divergence has to name formats and the extra format:\n  %s", violations[0])
	}
}

// TestCheckAcceptsEveryInstallerConstantShape pins R3-installer-regex-indent: all the
// installer constants are read by ONE rule — any column, with or without `readonly` —
// so moving a definition to column 0 is not reported as a missing template on a file
// that still agrees.
func TestCheckAcceptsEveryInstallerConstantShape(t *testing.T) {
	workflow := repoFile(t, filepath.Join(".github", "workflows", "release.yml"))
	goreleaser := repoFile(t, ".goreleaser.yml")
	installer := repoFile(t, filepath.Join("scripts", "install.sh"))

	moved := replaceOnce(t, installer, "\tASSET_NAME=", "ASSET_NAME=")
	moved = replaceOnce(t, moved, "\tCHECKSUMS_NAME=", "  CHECKSUMS_NAME=")
	moved = replaceOnce(t, moved, "\tRELEASE_URL=", "RELEASE_URL=")
	moved = replaceOnce(t, moved, "readonly PROG_NAME=", "\tPROG_NAME=")

	if violations := Check(moved, goreleaser, workflow); len(violations) != 0 {
		t.Fatalf("the column of an installer constant cannot break the contract (%d divergence(s)):\n  %s",
			len(violations), strings.Join(violations, "\n  "))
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
		t.Fatalf("expected exactly 1 divergence for the second pattern, got %d:\n  %s",
			len(violations), strings.Join(violations, "\n  "))
	}
	if !strings.Contains(violations[0], "release-*") {
		t.Fatalf("the divergence has to name the pattern that does not belong:\n  %s", violations[0])
	}
}

// TestCheckIgnoresTagsOutsideTheTriggerBlock pins R3-tag-trigger-first-match: only a
// `tags:` key INSIDE the workflow's `on:` trigger block decides when a release starts.
// A `tags:` key from another block appearing earlier in the file (a docker metadata
// step, for instance) is not a trigger and must not be reported as one.
func TestCheckIgnoresTagsOutsideTheTriggerBlock(t *testing.T) {
	installer := repoFile(t, filepath.Join("scripts", "install.sh"))
	goreleaser := repoFile(t, ".goreleaser.yml")
	workflow := replaceOnce(t, repoFile(t, filepath.Join(".github", "workflows", "release.yml")),
		"on:\n  push:\n    tags: [\"v*\"]\n",
		"x-docker-metadata:\n  tags: [\"type=ref,event=tag\"]\n\non:\n  push:\n    tags: [\"v*\"]\n")

	if violations := Check(installer, goreleaser, workflow); len(violations) != 0 {
		t.Fatalf("a tags: key outside the on: block cannot be read as the release trigger (%d divergence(s)):\n  %s",
			len(violations), strings.Join(violations, "\n  "))
	}
}

// TestCheckReadsAFlowMappingTrigger pins the other half of R3-tag-trigger-first-match:
// the flow-mapping form of a trigger is valid YAML and must be read, not reported as an
// unreadable workflow.
func TestCheckReadsAFlowMappingTrigger(t *testing.T) {
	installer := repoFile(t, filepath.Join("scripts", "install.sh"))
	goreleaser := repoFile(t, ".goreleaser.yml")
	workflow := repoFile(t, filepath.Join(".github", "workflows", "release.yml"))

	tests := []struct {
		name     string
		workflow string
	}{
		{
			name: "flow mapping as the on value",
			workflow: replaceOnce(t, workflow,
				"on:\n  push:\n    tags: [\"v*\"]\n",
				"on: {push: {tags: [\"v*\"]}}\n"),
		},
		{
			name: "flow mapping as the event value",
			workflow: replaceOnce(t, workflow,
				"on:\n  push:\n    tags: [\"v*\"]\n",
				"on:\n  push: {tags: [\"v*\"]}\n"),
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if violations := Check(installer, goreleaser, test.workflow); len(violations) != 0 {
				t.Fatalf("a flow-mapping trigger is valid YAML and cannot be read as a divergence (%d):\n  %s",
					len(violations), strings.Join(violations, "\n  "))
			}
		})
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
		t.Fatalf("expected exactly 1 divergence for the ignore, got %d:\n  %s",
			len(violations), strings.Join(violations, "\n  "))
	}
	if !strings.Contains(violations[0], "ignore") {
		t.Fatalf("the divergence has to name the `ignore` key it cannot subtract:\n  %s", violations[0])
	}
}

// replaceOnce fails the test when the anchor is absent: a mutation test whose fixture
// silently stops matching is a green test proving nothing.
func replaceOnce(t *testing.T, source, old, replacement string) string {
	t.Helper()
	if !strings.Contains(source, old) {
		t.Fatalf("the fixture does not contain %q: the real file changed and this case no longer proves anything", old)
	}
	return strings.Replace(source, old, replacement, 1)
}
