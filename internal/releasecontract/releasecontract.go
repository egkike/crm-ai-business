// Package releasecontract holds the only automated check that the three files defining
// a published release still agree with each other.
//
// Why this package exists: a release is assembled from three files that name the same
// artifacts, and until this package none of them could see the others.
//
//   - `.goreleaser.yml` names the archive, the checksums file and the platform matrix;
//   - `scripts/install.sh` builds its download URLs from its own constants
//     (`RELEASE_BASE_URL`, `ASSET_NAME`, `CHECKSUMS_NAME`, `SUPPORTED_PLATFORMS`);
//   - `.github/workflows/release.yml` decides WHEN a release happens, and the installer
//     addresses it at `.../releases/download/v<VERSION>/`, which only exists for a tag
//     that starts with `v`.
//
// Nothing at runtime crosses those files. A rename on either side publishes fine and
// the operator discovers it on a clean VPS as an installer that refuses to install. The
// agreement therefore lives here, as a test: it runs wherever `go test` runs, which
// includes the release workflow's own suite gate BEFORE anything is published.
//
// Scope discipline: this package asserts the CONTRACT, never a policy. It does not
// decide the names, the formats or the platforms — it reports when the three files
// disagree about them, and names the field so the operator fixes the intended side.
package releasecontract

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
)

// sha256HexLength is what the installer accepts for a digest (scripts/install.sh rejects
// anything that is not 64 hexadecimal characters), so the checksum algorithm is part of
// the contract and not an implementation detail of GoReleaser.
const sha256HexLength = 64

// installerConstants are the installer's half of the contract, read verbatim from
// scripts/install.sh. The placeholders are kept RAW (`${PROG_NAME}_${VERSION}...`): the
// expected GoReleaser template is derived from them, never retyped, so a change on the
// installer side moves the expectation instead of leaving it pinned to an old copy.
type installerConstants struct {
	progName       string
	supported      []string
	releaseBaseURL string
	assetTemplate  string
	checksumsName  string
	releaseURL     string
}

// goreleaserConfig is the publishing half, read from the YAML without a YAML dependency:
// the file is small, flat and owned by this repository, and adding a parser dependency to
// check a filename contract would cost more than it buys.
type goreleaserConfig struct {
	projectName  string
	binary       string
	archiveName  string
	formats      []string
	checksumName string
	algorithm    string
	goos         []string
	goarch       []string
	// ignoresPresent records that the config excludes platforms from the matrix it
	// advertises. The bare goos×goarch product cannot represent that, so instead of
	// counting an excluded platform as covered — the exact silent 404 this package
	// exists to prevent — the check refuses and asks to be taught the exclusion.
	ignoresPresent bool
}

var (
	progNamePattern    = regexp.MustCompile(`(?m)^readonly PROG_NAME="([^"]+)"$`)
	supportedPattern   = regexp.MustCompile(`(?m)^readonly SUPPORTED_PLATFORMS="([^"]+)"$`)
	baseURLPattern     = regexp.MustCompile(`(?m)^readonly RELEASE_BASE_URL="([^"]+)"$`)
	assetPattern       = regexp.MustCompile(`(?m)^[ \t]+ASSET_NAME="([^"]+)"$`)
	checksumsPattern   = regexp.MustCompile(`(?m)^[ \t]+CHECKSUMS_NAME="([^"]+)"$`)
	releaseURLPattern  = regexp.MustCompile(`(?m)^[ \t]+RELEASE_URL="([^"]+)"$`)
	downloadPathSuffix = "/releases/download"
)

// placeholders maps the installer's shell variables to the GoReleaser template fields
// that carry the same value. A placeholder with no entry here is a divergence, not a
// detail: it means the installer names an artifact out of parts the release config never
// produces.
var placeholders = []struct{ shell, template string }{
	{"${PROG_NAME}", "{{ .ProjectName }}"},
	{"${VERSION}", "{{ .Version }}"},
	{"${PLATFORM_OS}", "{{ .Os }}"},
	{"${PLATFORM_ARCH}", "{{ .Arch }}"},
}

// Check compares the three files and returns one message per divergence, each naming the
// file and the field an operator has to look at. An empty result means they agree.
func Check(installerSh, goreleaserYAML, releaseWorkflowYAML string) []string {
	var violations []string
	add := func(format string, args ...any) {
		violations = append(violations, fmt.Sprintf(format, args...))
	}

	installer := parseInstaller(installerSh)
	publisher := parseGoreleaser(goreleaserYAML)

	// 1. The product name. The installer builds every artifact name from PROG_NAME and
	// the archive ships a binary by that name at its root.
	if publisher.projectName != installer.progName {
		add(".goreleaser.yml: project_name es %q pero scripts/install.sh nombra los artefactos con PROG_NAME=%q",
			publisher.projectName, installer.progName)
	}

	// 2. The extracted binary. install.sh runs "${INSTALL_DIR}/<binary>" after extracting,
	// so a renamed binary is a release that installs nothing.
	if publisher.binary != installer.progName {
		add(".goreleaser.yml: builds.binary es %q pero scripts/install.sh ejecuta %q después de extraer",
			publisher.binary, installer.progName)
	}

	// 3. The archive: the installer's ASSET_NAME template versus the publisher's name
	// template plus its format.
	expectedAsset, err := deriveTemplate(installer.assetTemplate)
	if err != nil {
		add("scripts/install.sh: %v", err)
	} else if len(publisher.formats) == 0 {
		add(".goreleaser.yml: archives no declara formats; scripts/install.sh espera %q", expectedAsset)
	} else {
		publishedAsset := publisher.archiveName + "." + publisher.formats[0]
		if publishedAsset != expectedAsset {
			add(".goreleaser.yml: el asset publicado sería %q (name_template %q con formats[0]=%q) pero scripts/install.sh construye ASSET_NAME=%q",
				publishedAsset, publisher.archiveName, publisher.formats[0], expectedAsset)
		}
	}

	// 4. The checksums file name, same shape.
	expectedChecksums, err := deriveTemplate(installer.checksumsName)
	if err != nil {
		add("scripts/install.sh: %v", err)
	} else if publisher.checksumName != expectedChecksums {
		add(".goreleaser.yml: checksum.name_template es %q pero scripts/install.sh construye CHECKSUMS_NAME=%q",
			publisher.checksumName, expectedChecksums)
	}

	// 5. The digest algorithm. The installer verifies a 64-character hexadecimal SHA256
	// and refuses anything else. An ABSENT algorithm is reported on purpose rather than
	// accepted as GoReleaser's default: the release states the algorithm the installer
	// verifies instead of inheriting one silently.
	if publisher.algorithm != "sha256" {
		add(".goreleaser.yml: checksum.algorithm es %q pero scripts/install.sh verifica digest %d hexadecimales (sha256)",
			publisher.algorithm, sha256HexLength)
	}

	// 6. The platform matrix, as a set: the installer offers SUPPORTED_PLATFORMS and a
	// release that omits one of them is a 404 the operator cannot diagnose.
	if missing, extra := comparePlatforms(installer.supported, publisher.goos, publisher.goarch); len(missing) > 0 || len(extra) > 0 {
		add(".goreleaser.yml: la matriz os/arch no coincide con SUPPORTED_PLATFORMS de scripts/install.sh: falta(n) %v, sobra(n) %v (matrix publicada: %v, soportada: %v)",
			missing, extra, platformSet(publisher.goos, publisher.goarch), installer.supported)
	}
	if publisher.ignoresPresent {
		add(".goreleaser.yml: builds declara `ignore`/`ignores`, que saca plataformas de la matriz publicada, pero scripts/install.sh sigue ofreciendo SUPPORTED_PLATFORMS completo y este contrato no resta exclusiones: enseñáselo a internal/releasecontract antes de publicar (un excluido cuenta como cubierto y el operador recibe un 404 que no puede diagnosticar)")
	}

	// 7. The download path. The installer addresses releases/download/v<VERSION>/; a base
	// URL pointing anywhere else (releases/latest, a mirror) publishes where nobody looks.
	if !strings.HasSuffix(installer.releaseBaseURL, downloadPathSuffix) {
		add("scripts/install.sh: RELEASE_BASE_URL (%q) no termina en %q, que es la ruta bajo la que publica el release",
			installer.releaseBaseURL, downloadPathSuffix)
	}

	// 8. The tag prefix. The installer prefixes the version with `v` itself, so the
	// workflow must trigger on tags that carry it.
	if !strings.Contains(installer.releaseURL, "/v${VERSION}") {
		add("scripts/install.sh: RELEASE_URL (%q) ya no antepone 'v' a la versión, pero el tag publicado sí lo lleva",
			installer.releaseURL)
	}
	if tags := parseTagTriggers(releaseWorkflowYAML); len(tags) == 0 {
		add(".github/workflows/release.yml: no se pudo leer el patrón de tags que dispara el release; scripts/install.sh construye %q",
			installer.releaseURL)
	} else {
		// EVERY trigger has to start with `v`: a release published by a tag the
		// installer cannot address is a 404, and a second pattern next to `v*` is
		// exactly how that happens.
		for _, tag := range tags {
			if !strings.HasPrefix(tag, "v") {
				add(".github/workflows/release.yml: el patrón de tags %q no empieza con 'v', pero scripts/install.sh construye %q (la ruta releases/download/v<VERSION>/ sólo existe para un tag con 'v')",
					tag, installer.releaseURL)
			}
		}
	}

	return violations
}

// parseInstaller reads the constants that build the download URLs. A missing constant is
// reported by Check as a divergence through the derived template, so this parse stays
// quiet on absence instead of panicking on an empty file.
func parseInstaller(source string) installerConstants {
	return installerConstants{
		progName:       firstGroup(progNamePattern, source),
		supported:      strings.Fields(firstGroup(supportedPattern, source)),
		releaseBaseURL: firstGroup(baseURLPattern, source),
		assetTemplate:  firstGroup(assetPattern, source),
		checksumsName:  firstGroup(checksumsPattern, source),
		releaseURL:     firstGroup(releaseURLPattern, source),
	}
}

// parseGoreleaser reads the flat parts of the config the contract depends on. It tracks
// the enclosing top-level block (`builds`, `archives`, `checksum`) because `name_template`
// and friends appear under more than one of them.
func parseGoreleaser(source string) goreleaserConfig {
	var config goreleaserConfig
	block, listKey := "", ""

	for _, raw := range strings.Split(source, "\n") {
		line := strings.TrimRight(raw, " \t\r")
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		indent := len(line) - len(strings.TrimLeft(line, " \t"))

		if indent == 0 {
			block, listKey = "", ""
			key, value, ok := splitKey(trimmed)
			if !ok {
				continue
			}
			if value == "" {
				block = key
				continue
			}
			if key == "project_name" {
				config.projectName = value
			}
			continue
		}

		if strings.HasPrefix(trimmed, "- ") {
			item := unquote(strings.TrimSpace(strings.TrimPrefix(trimmed, "- ")))
			if item == "" || strings.Contains(item, ":") {
				continue
			}
			switch {
			case block == "archives" && listKey == "formats":
				config.formats = append(config.formats, item)
			case block == "builds" && listKey == "goos":
				config.goos = append(config.goos, item)
			case block == "builds" && listKey == "goarch":
				config.goarch = append(config.goarch, item)
			}
			continue
		}

		key, value, ok := splitKey(trimmed)
		if !ok {
			continue
		}
		// Any scalar key ends the list context: a list item belongs to the LAST key
		// that opened a list, and reading it otherwise makes the parse depend on the
		// order of unrelated keys (`env` moving below `goos` would make CGO_ENABLED=0
		// look like a platform).
		listKey = ""
		switch block {
		case "builds":
			switch key {
			case "binary":
				config.binary = value
			case "goos", "goarch":
				listKey = key
			case "ignore", "ignores":
				config.ignoresPresent = true
			}
		case "archives":
			switch key {
			case "name_template":
				config.archiveName = value
			case "formats":
				if value == "" {
					listKey = key
				} else {
					config.formats = append(config.formats, sequence(value)...)
				}
			}
		case "checksum":
			switch key {
			case "name_template":
				config.checksumName = value
			case "algorithm":
				config.algorithm = value
			}
		}
	}

	return config
}

// deriveTemplate turns the installer's shell template into the GoReleaser template it
// must equal. An unmapped placeholder is an error rather than a shrug: it means one side
// learned a naming part the other never produces.
func deriveTemplate(shellTemplate string) (string, error) {
	if shellTemplate == "" {
		return "", fmt.Errorf("no se encontró la plantilla del nombre del artefacto (ASSET_NAME/CHECKSUMS_NAME)")
	}
	derived := shellTemplate
	for _, placeholder := range placeholders {
		derived = strings.ReplaceAll(derived, placeholder.shell, placeholder.template)
	}
	if start := strings.Index(derived, "${"); start >= 0 {
		end := strings.Index(derived[start:], "}")
		if end < 0 {
			return "", fmt.Errorf("la plantilla %q tiene un placeholder sin cerrar", shellTemplate)
		}
		name := derived[start : start+end+1]
		return "", fmt.Errorf("la plantilla %q usa el placeholder %s, que no tiene equivalente en las plantillas de .goreleaser.yml: decile a internal/releasecontract cómo se llama ese campo antes de publicar",
			shellTemplate, name)
	}
	return derived, nil
}

// comparePlatforms returns the platforms each side has and the other lacks, sorted so a
// failing run reads the same way every time.
func comparePlatforms(supported []string, goos, goarch []string) (missing, extra []string) {
	supportedSet := make(map[string]struct{}, len(supported))
	for _, platform := range supported {
		supportedSet[platform] = struct{}{}
	}
	publishedSet := make(map[string]struct{}, len(goos)*len(goarch))
	for _, os := range goos {
		for _, arch := range goarch {
			publishedSet[os+"/"+arch] = struct{}{}
		}
	}
	for _, platform := range supported {
		if _, ok := publishedSet[platform]; !ok {
			missing = append(missing, platform)
		}
	}
	for platform := range publishedSet {
		if _, ok := supportedSet[platform]; !ok {
			extra = append(extra, platform)
		}
	}
	sort.Strings(missing)
	sort.Strings(extra)
	return missing, extra
}

// platformSet lists the matrix the publisher would build, for the failure message.
func platformSet(goos, goarch []string) []string {
	set := make([]string, 0, len(goos)*len(goarch))
	for _, os := range goos {
		for _, arch := range goarch {
			set = append(set, os+"/"+arch)
		}
	}
	sort.Strings(set)
	return set
}

// tagTrigger reads the tag patterns that start a release, supporting the two shapes a
// workflow legitimately uses — the inline list (`tags: ["v*"]`) and the block list
// (`tags:` with `- v*` lines). Comment lines are dropped first: a commented-out trigger is
// not a trigger, and reading one would report a violation about a workflow nobody wrote.
func parseTagTriggers(workflow string) []string {
	var tags []string
	lines := strings.Split(workflow, "\n")
	for index := 0; index < len(lines); index++ {
		line := strings.TrimSpace(lines[index])
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, value, ok := splitKey(line)
		if !ok || key != "tags" {
			continue
		}
		if value != "" {
			return append(tags, sequence(value)...)
		}
		for inner := index + 1; inner < len(lines); inner++ {
			item := strings.TrimSpace(lines[inner])
			if item == "" || strings.HasPrefix(item, "#") {
				continue
			}
			if !strings.HasPrefix(item, "-") {
				break
			}
			tags = append(tags, unquote(strings.TrimSpace(strings.TrimPrefix(item, "-"))))
		}
		return tags
	}
	return tags
}

// sequence reads one scalar or an inline sequence (`[tar.gz]`, `["v*", "x"]`) and
// returns its items, so the flow form of a YAML list is not read as a single literal
// string — which would report a valid config as divergent and block a release.
func sequence(value string) []string {
	trimmed := strings.TrimSpace(value)
	if !strings.HasPrefix(trimmed, "[") || !strings.HasSuffix(trimmed, "]") {
		return []string{unquote(trimmed)}
	}
	body := strings.TrimSuffix(strings.TrimPrefix(trimmed, "["), "]")
	var items []string
	for _, item := range strings.Split(body, ",") {
		if item = unquote(strings.TrimSpace(item)); item != "" {
			items = append(items, item)
		}
	}
	return items
}

// splitKey splits "key: value" at the FIRST colon, because template values contain
// colons of their own (`{{ .Version }}`) and quotation marks. A trailing ` # comment` on
// an unquoted value is dropped: `algorithm: sha256 # pinned` declares sha256, and reading
// the comment as part of the value would report a divergence nobody wrote.
func splitKey(line string) (key, value string, ok bool) {
	index := strings.Index(line, ":")
	if index <= 0 {
		return "", "", false
	}
	key = strings.TrimSpace(line[:index])
	value = strings.TrimSpace(line[index+1:])
	if value != "" && value[0] != '"' && value[0] != '\'' {
		if cut := strings.Index(value, " #"); cut >= 0 {
			value = strings.TrimSpace(value[:cut])
		}
	}
	return key, unquote(value), true
}

// unquote strips the surrounding quotes GoReleaser and shell allow, and nothing else.
func unquote(value string) string {
	if len(value) >= 2 {
		if (value[0] == '"' && value[len(value)-1] == '"') || (value[0] == '\'' && value[len(value)-1] == '\'') {
			return value[1 : len(value)-1]
		}
	}
	return value
}

// firstGroup returns the first capture of a pattern, or the empty string.
func firstGroup(pattern *regexp.Regexp, source string) string {
	match := pattern.FindStringSubmatch(source)
	if len(match) < 2 {
		return ""
	}
	return match[1]
}
