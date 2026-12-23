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
//
// Voice: every operator-facing diagnostic here is English, the same voice as
// `scripts/install.sh` (whose refusals are declared as English, parseable lines),
// `scripts/release-guard.sh` and the release workflow step names. The whole release
// pipeline reads as one voice so a failed release is not debugged in two languages.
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

// checksumAlgorithm names the digest on the publisher's side; the installer side is
// sha256HexLength. Both halves of the contract have a name, and every message derives
// from them instead of retyping the literal.
const checksumAlgorithm = "sha256"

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
	// unsupported lists the values written in a YAML form outside the parser's
	// documented subset (see parseGoreleaser). Check refuses them by name instead of
	// comparing the fields they were supposed to fill.
	unsupported []unsupportedForm
}

// unsupportedForm is one value the line-oriented reader does not understand: the key it
// belongs to and the construct it uses.
type unsupportedForm struct {
	key  string
	form string
}

// installerConstantPattern is the ONE rule every installer constant is read by: any
// leading whitespace, an optional `readonly`, and the quoted value to end of line. The
// constants are not all written the same way — `readonly PROG_NAME` at column 0 sits next
// to assignments inside a function — and reading them by column would report a moved
// definition as a missing template on a file that still agrees.
func installerConstantPattern(name string) *regexp.Regexp {
	return regexp.MustCompile(`(?m)^[ \t]*(?:readonly[ \t]+)?` + name + `="([^"]+)"$`)
}

var (
	progNamePattern    = installerConstantPattern("PROG_NAME")
	supportedPattern   = installerConstantPattern("SUPPORTED_PLATFORMS")
	baseURLPattern     = installerConstantPattern("RELEASE_BASE_URL")
	assetPattern       = installerConstantPattern("ASSET_NAME")
	checksumsPattern   = installerConstantPattern("CHECKSUMS_NAME")
	releaseURLPattern  = installerConstantPattern("RELEASE_URL")
	downloadPathSuffix = "/releases/download"
	blockScalarPattern = regexp.MustCompile(`^[|>][0-9+-]*$`)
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

	// 0. The parser's boundary. A value written in a form the reader does not accept
	// fails closed HERE, before any field is compared: reporting it as a name
	// divergence would send the operator hunting a rename that never happened.
	if len(publisher.unsupported) > 0 {
		for _, form := range publisher.unsupported {
			add(".goreleaser.yml: %s uses %s, which is outside the YAML subset releasecontract reads (documented on parseGoreleaser): teach internal/releasecontract this form before publishing",
				form.key, form.form)
		}
		return violations
	}

	// 1. The product name. The installer builds every artifact name from PROG_NAME and
	// the archive ships a binary by that name at its root.
	if publisher.projectName != installer.progName {
		add(".goreleaser.yml: project_name is %q but scripts/install.sh names its artifacts from PROG_NAME=%q",
			publisher.projectName, installer.progName)
	}

	// 2. The extracted binary. install.sh runs "${INSTALL_DIR}/<binary>" after extracting,
	// so a renamed binary is a release that installs nothing.
	if publisher.binary != installer.progName {
		add(".goreleaser.yml: builds.binary is %q but scripts/install.sh runs %q after extracting",
			publisher.binary, installer.progName)
	}

	// 3. The archive: the installer's ASSET_NAME template versus the publisher's name
	// template plus its format. EXACTLY ONE format is required: the installer builds a
	// single asset name, so a config that also publishes a second format ships an
	// artifact nothing installs while a formats[0]-only comparison stays green.
	expectedAsset, err := deriveTemplate(installer.assetTemplate)
	if err != nil {
		add("scripts/install.sh: %v", err)
	} else if len(publisher.formats) != 1 {
		add(".goreleaser.yml: archives declares %d formats %v but scripts/install.sh builds exactly one ASSET_NAME (%q); the contract requires exactly one archive format",
			len(publisher.formats), publisher.formats, expectedAsset)
	} else {
		publishedAsset := publisher.archiveName + "." + publisher.formats[0]
		if publishedAsset != expectedAsset {
			add(".goreleaser.yml: the published asset would be %q (name_template %q with formats[0]=%q) but scripts/install.sh builds ASSET_NAME=%q",
				publishedAsset, publisher.archiveName, publisher.formats[0], expectedAsset)
		}
	}

	// 4. The checksums file name, same shape.
	expectedChecksums, err := deriveTemplate(installer.checksumsName)
	if err != nil {
		add("scripts/install.sh: %v", err)
	} else if publisher.checksumName != expectedChecksums {
		add(".goreleaser.yml: checksum.name_template is %q but scripts/install.sh builds CHECKSUMS_NAME=%q",
			publisher.checksumName, expectedChecksums)
	}

	// 5. The digest algorithm. The installer verifies a 64-character hexadecimal SHA256
	// and refuses anything else. An ABSENT algorithm is reported on purpose rather than
	// accepted as GoReleaser's default: the release states the algorithm the installer
	// verifies instead of inheriting one silently.
	if publisher.algorithm != checksumAlgorithm {
		add(".goreleaser.yml: checksum.algorithm is %q but scripts/install.sh verifies a %d-hex-digit %s digest",
			publisher.algorithm, sha256HexLength, checksumAlgorithm)
	}

	// 6. The platform matrix, as a set: the installer offers SUPPORTED_PLATFORMS and a
	// release that omits one of them is a 404 the operator cannot diagnose.
	if missing, extra := comparePlatforms(installer.supported, publisher.goos, publisher.goarch); len(missing) > 0 || len(extra) > 0 {
		add(".goreleaser.yml: the os/arch matrix does not match SUPPORTED_PLATFORMS in scripts/install.sh: missing %v, extra %v (published matrix: %v, supported: %v)",
			missing, extra, platformSet(publisher.goos, publisher.goarch), installer.supported)
	}
	if publisher.ignoresPresent {
		add(".goreleaser.yml: builds declares `ignore`/`ignores`, which removes platforms from the published matrix, while scripts/install.sh still offers the full SUPPORTED_PLATFORMS. This contract does not subtract exclusions, so an excluded platform would count as covered and the operator would get a 404 that cannot be diagnosed. Teach internal/releasecontract to subtract them before publishing")
	}

	// 7. The download path. The installer addresses releases/download/v<VERSION>/; a base
	// URL pointing anywhere else (releases/latest, a mirror) publishes where nobody looks.
	if !strings.HasSuffix(installer.releaseBaseURL, downloadPathSuffix) {
		add("scripts/install.sh: RELEASE_BASE_URL (%q) does not end in %q, the path the release publishes under",
			installer.releaseBaseURL, downloadPathSuffix)
	}

	// 8. The tag prefix. The installer prefixes the version with `v` itself, so the
	// workflow must trigger on tags that carry it.
	if !strings.Contains(installer.releaseURL, "/v${VERSION}") {
		add("scripts/install.sh: RELEASE_URL (%q) no longer prefixes the version with 'v', but the published tag carries it",
			installer.releaseURL)
	}
	if tags := parseTagTriggers(releaseWorkflowYAML); len(tags) == 0 {
		add(".github/workflows/release.yml: could not read the tags trigger pattern that starts the release; scripts/install.sh builds %q",
			installer.releaseURL)
	} else {
		// EVERY trigger has to start with `v`: a release published by a tag the
		// installer cannot address is a 404, and a second pattern next to `v*` is
		// exactly how that happens.
		for _, tag := range tags {
			if !strings.HasPrefix(tag, "v") {
				add(".github/workflows/release.yml: the tags trigger %q does not start with 'v', but scripts/install.sh builds %q (the releases/download/v<VERSION>/ path only exists for a tag carrying 'v')",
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

// parseGoreleaser reads the flat parts of the config the contract depends on, tracking
// the enclosing top-level block (`builds`, `archives`, `checksum`) because
// `name_template` and friends appear under more than one of them.
//
// The parser reads a NAMED SUBSET of YAML — the file is small, flat and owned by this
// repository, and a parser dependency to check a filename contract would cost more than
// it buys:
//
//   - top-level scalar keys, and keys inside one of the three tracked blocks at ANY
//     indentation (a key's column is never part of the contract);
//   - block sequences (`- item` lines) under `formats`, `goos` and `goarch`, and the
//     flow-sequence form of those keys (`formats: [tar.gz]`);
//   - single-line scalars, quoted or not, with an optional trailing ` # comment`, and
//     quoted keys (`"algorithm": "sha256"`);
//   - mapping list items, skipped by shape (`- id: crm-ai-business`) and the dash-only
//     item whose body sits on the following lines (`-`).
//
// Anything outside that subset — a block scalar (`|`, `>`), a flow mapping (`{...}`), an
// anchor or alias, a quoted scalar spanning lines — is NOT guessed at: it is recorded in
// `unsupported` and Check refuses it as a parser-boundary failure, so the operator is
// never sent hunting a rename that did not happen.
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
			key, rawValue, ok := splitRaw(trimmed)
			if !ok {
				continue
			}
			if rawValue == "" {
				block = key
				continue
			}
			if key == "project_name" {
				config.projectName = unquote(rawValue)
			}
			continue
		}

		if strings.HasPrefix(trimmed, "- ") || trimmed == "-" {
			item := strings.TrimSpace(strings.TrimPrefix(trimmed, "-"))
			if item == "" {
				continue
			}
			if form := unsupportedValueForm(item); form != "" {
				config.unsupported = append(config.unsupported, unsupportedForm{key: listKey, form: form})
				continue
			}
			item = unquote(item)
			if strings.Contains(item, ":") {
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

		key, rawValue, ok := splitRaw(trimmed)
		if !ok {
			continue
		}
		if form := unsupportedValueForm(rawValue); form != "" {
			config.unsupported = append(config.unsupported, unsupportedForm{key: key, form: form})
			continue
		}
		value := unquote(rawValue)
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

// unsupportedValueForm names the YAML construct when a value is written in a shape the
// line-oriented reader does not accept, and returns "" for every shape it does read.
// This is what makes the parser's boundary explicit instead of implied.
func unsupportedValueForm(raw string) string {
	if raw == "" {
		return ""
	}
	switch raw[0] {
	case '{':
		return "a flow mapping"
	case '&', '*':
		return "an anchor or alias"
	case '|', '>':
		if blockScalarPattern.MatchString(raw) {
			return "a block scalar"
		}
	case '"', '\'':
		if len(raw) < 2 || raw[len(raw)-1] != raw[0] {
			return "a multi-line quoted scalar"
		}
	}
	return ""
}

// deriveTemplate turns the installer's shell template into the GoReleaser template it
// must equal. An unmapped placeholder is an error rather than a shrug: it means one side
// learned a naming part the other never produces.
func deriveTemplate(shellTemplate string) (string, error) {
	if shellTemplate == "" {
		return "", fmt.Errorf("could not find the artifact name template (ASSET_NAME/CHECKSUMS_NAME)")
	}
	derived := shellTemplate
	for _, placeholder := range placeholders {
		derived = strings.ReplaceAll(derived, placeholder.shell, placeholder.template)
	}
	if start := strings.Index(derived, "${"); start >= 0 {
		end := strings.Index(derived[start:], "}")
		if end < 0 {
			return "", fmt.Errorf("the template %q has an unclosed placeholder", shellTemplate)
		}
		name := derived[start : start+end+1]
		return "", fmt.Errorf("the template %q uses the placeholder %s, which has no counterpart in the .goreleaser.yml templates: teach internal/releasecontract that field's name before publishing",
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

// parseTagTriggers reads the tag patterns that start a release, and ONLY from the
// workflow's top-level `on:` trigger block: a `tags:` key anywhere else in the document
// (a docker metadata step, a label bag) is not a trigger and reading one would report a
// valid workflow as broken. The trigger is accepted in every shape a workflow
// legitimately uses — the inline list (`tags: ["v*"]`), the block list (`tags:` with
// `- v*` lines) and a flow mapping (`on: {push: {tags: [v*]}}` or
// `push: {tags: [v*]}`). Comment lines are dropped first: a commented-out trigger is not
// a trigger.
func parseTagTriggers(workflow string) []string {
	lines := strings.Split(workflow, "\n")
	for index := 0; index < len(lines); index++ {
		line := strings.TrimRight(lines[index], " \t\r")
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") || indentOf(line) != 0 {
			continue
		}
		key, rawValue, ok := splitRaw(trimmed)
		if !ok || key != "on" {
			continue
		}
		if rawValue != "" {
			return flowMappingTags(rawValue)
		}
		return tagsFromTriggerBlock(lines[index+1:])
	}
	return nil
}

// tagsFromTriggerBlock walks the body of the `on:` block. A key at the shallowest
// indentation of the block is an event (`push:`, `workflow_run:`); the trigger keys
// (branches, tags, paths) are its direct children, at ONE indentation deeper — anything
// nested deeper belongs to something else and is ignored. An event value that is a flow
// mapping (`push: {tags: [v*]}`) is read in place.
func tagsFromTriggerBlock(lines []string) []string {
	var tags []string
	eventIndent, keyIndent := -1, -1

	for index := 0; index < len(lines); index++ {
		line := strings.TrimRight(lines[index], " \t\r")
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		indent := indentOf(line)
		if indent == 0 {
			// The next top-level key ends the `on:` block.
			break
		}
		if eventIndent < 0 || indent <= eventIndent {
			eventIndent, keyIndent = indent, -1
			if _, rawValue, ok := splitRaw(trimmed); ok {
				tags = append(tags, flowMappingTags(rawValue)...)
			}
			continue
		}
		if keyIndent < 0 {
			keyIndent = indent
		}
		if indent != keyIndent {
			continue
		}
		key, rawValue, ok := splitRaw(trimmed)
		if !ok || key != "tags" {
			continue
		}
		if rawValue != "" {
			tags = append(tags, sequence(unquote(rawValue))...)
			continue
		}
		for inner := index + 1; inner < len(lines); inner++ {
			item := strings.TrimSpace(lines[inner])
			if item == "" || strings.HasPrefix(item, "#") {
				continue
			}
			if !strings.HasPrefix(item, "-") {
				break
			}
			if value := unquote(strings.TrimSpace(strings.TrimPrefix(item, "-"))); value != "" {
				tags = append(tags, value)
			}
			index = inner
		}
	}
	return tags
}

// flowMappingTags reads the tag patterns out of a flow mapping (`{push: {tags: [v*]}}`),
// descending into nested mappings because the event level (`push:`) wraps the trigger
// keys. A scalar value carries no tags and answers nil.
func flowMappingTags(value string) []string {
	trimmed := strings.TrimSpace(value)
	if !strings.HasPrefix(trimmed, "{") || !strings.HasSuffix(trimmed, "}") {
		return nil
	}
	body := strings.TrimSuffix(strings.TrimPrefix(trimmed, "{"), "}")
	for _, entry := range splitTopLevel(body, ',') {
		key, entryValue, ok := splitKey(strings.TrimSpace(entry))
		if !ok {
			continue
		}
		if key == "tags" {
			return sequence(entryValue)
		}
		if nested := flowMappingTags(entryValue); len(nested) > 0 {
			return nested
		}
	}
	return nil
}

// splitTopLevel splits a flow collection on a separator that is not inside a quoted
// string or a nested bracket, so `{push: {tags: [v*]}}` keeps its nesting intact.
func splitTopLevel(body string, separator byte) []string {
	var parts []string
	depth := 0
	var quote byte
	start := 0
	for index := 0; index < len(body); index++ {
		char := body[index]
		if quote != 0 {
			if char == quote {
				quote = 0
			}
			continue
		}
		switch char {
		case '"', '\'':
			quote = char
		case '{', '[':
			depth++
		case '}', ']':
			if depth > 0 {
				depth--
			}
		default:
			if char == separator && depth == 0 {
				parts = append(parts, body[start:index])
				start = index + 1
			}
		}
	}
	return append(parts, body[start:])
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

// splitRaw splits "key: value" at the FIRST colon, because template values contain
// colons of their own (`{{ .Version }}`) and quotation marks. A quoted key is unquoted
// here; the value stays RAW so the caller can tell a readable scalar from a construct
// outside the parser's subset. A trailing ` # comment` on an unquoted value is dropped:
// `algorithm: sha256 # pinned` declares sha256, and reading the comment as part of the
// value would report a divergence nobody wrote.
func splitRaw(line string) (key, rawValue string, ok bool) {
	index := strings.Index(line, ":")
	if index <= 0 {
		return "", "", false
	}
	key = unquote(strings.TrimSpace(line[:index]))
	rawValue = strings.TrimSpace(line[index+1:])
	if rawValue != "" && rawValue[0] != '"' && rawValue[0] != '\'' {
		if cut := strings.Index(rawValue, " #"); cut >= 0 {
			rawValue = strings.TrimSpace(rawValue[:cut])
		}
	}
	return key, rawValue, true
}

// splitKey splits and unquotes a scalar value.
func splitKey(line string) (key, value string, ok bool) {
	key, rawValue, ok := splitRaw(line)
	if !ok {
		return "", "", false
	}
	return key, unquote(rawValue), true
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

// indentOf counts the leading spaces and tabs of a line.
func indentOf(line string) int {
	return len(line) - len(strings.TrimLeft(line, " \t"))
}

// firstGroup returns the first capture of a pattern, or the empty string.
func firstGroup(pattern *regexp.Regexp, source string) string {
	match := pattern.FindStringSubmatch(source)
	if len(match) < 2 {
		return ""
	}
	return match[1]
}
