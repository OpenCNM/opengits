package pipelineb

import (
	"encoding/json"
	"path"
	"path/filepath"
	"sort"
	"strings"
)

type ManifestPackageEdge struct {
	FromPrefix  string `json:"fromPrefix"`
	ToPrefix    string `json:"toPrefix"`
	PackageName string `json:"packageName,omitempty"`
}

type WorkspaceManifestDAG struct {
	Edges         []ManifestPackageEdge
	InDegree      map[string]int
	OutDegree     map[string]int
	Centrality    map[string]int
	PrefixByName  map[string]string
	NameByPrefix  map[string]string
}

const (
	maxManifestBlobsToRead = 120
	maxManifestBlobBytes   = 64 << 10
)

func IsWorkspaceManifestPath(relPath string) bool {
	p := strings.TrimPrefix(filepath.ToSlash(strings.TrimSpace(relPath)), "/")
	if p == "" {
		return false
	}
	segs := strings.Split(p, "/")
	depth := len(segs) - 1
	if depth < 1 || depth > 2 {
		return false
	}
	if isAuxiliaryDirName(segs[depth-1]) {
		return false
	}
	return isMonorepoManifestBasename(segs[depth])
}

func BuildWorkspaceManifestDAG(manifestBlobs map[string]string, specs []SubsystemSpec) *WorkspaceManifestDAG {
	if len(manifestBlobs) == 0 || len(specs) == 0 {
		return nil
	}

	prefixes := subsystemPrefixes(specs)
	dag := &WorkspaceManifestDAG{
		InDegree:     make(map[string]int),
		OutDegree:    make(map[string]int),
		Centrality:   make(map[string]int),
		PrefixByName: make(map[string]string),
		NameByPrefix: make(map[string]string),
	}

	type parsedManifest struct {
		prefix string
		name   string
		deps   []string
	}
	parsed := make([]parsedManifest, 0, len(manifestBlobs))

	manifestPaths := make([]string, 0, len(manifestBlobs))
	for p := range manifestBlobs {
		manifestPaths = append(manifestPaths, p)
	}
	sort.Strings(manifestPaths)

	for _, rawPath := range manifestPaths {
		content := manifestBlobs[rawPath]
		if strings.TrimSpace(content) == "" {
			continue
		}
		clean := strings.TrimPrefix(filepath.ToSlash(strings.TrimSpace(rawPath)), "/")
		owner := longestMatchingPrefix(clean, prefixes)
		if owner == "" {
			continue
		}
		base := strings.ToLower(path.Base(clean))
		var name string
		var deps []string
		switch base {
		case "cargo.toml":
			name, deps = parseCargoManifestDeps(content)
		case "package.json":
			name, deps = parsePackageJSONDeps(content)
		case "go.mod":
			name, deps = parseGoModDeps(content)
		case "pyproject.toml":
			name, deps = parsePyprojectManifestDeps(content)
		default:
			continue
		}
		if name != "" {
			registerWorkspacePackageName(dag, name, owner)
		}
		// Also register the subsystem directory basename as fallback package identifier when manifest omits explicit name.
		if dirBase := path.Base(owner); dirBase != "" {
			if _, exists := dag.PrefixByName[normalizeManifestPkgKey(dirBase)]; !exists {
				dag.PrefixByName[normalizeManifestPkgKey(dirBase)] = owner
			}
		}
		parsed = append(parsed, parsedManifest{prefix: owner, name: name, deps: deps})
	}

	if len(parsed) == 0 {
		return nil
	}

	edgeSeen := make(map[string]bool)
	for _, pm := range parsed {
		for _, dep := range pm.deps {
			target, ok := resolveWorkspaceDepPrefix(dag, dep)
			if !ok || target == "" || target == pm.prefix {
				continue
			}
			key := pm.prefix + "->" + target
			if edgeSeen[key] {
				continue
			}
			edgeSeen[key] = true
			dag.Edges = append(dag.Edges, ManifestPackageEdge{
				FromPrefix:  pm.prefix,
				ToPrefix:    target,
				PackageName: dep,
			})
			dag.OutDegree[pm.prefix]++
			dag.InDegree[target]++
		}
	}

	// Weight in-degree 3x over out-degree so foundational shared crates/packages rank ahead of leaf consumers.
	for _, s := range specs {
		in := dag.InDegree[s.Prefix]
		out := dag.OutDegree[s.Prefix]
		if in > 0 || out > 0 {
			dag.Centrality[s.Prefix] = in*3 + out
		}
	}

	sort.Slice(dag.Edges, func(i, j int) bool {
		if dag.Edges[i].FromPrefix != dag.Edges[j].FromPrefix {
			return dag.Edges[i].FromPrefix < dag.Edges[j].FromPrefix
		}
		return dag.Edges[i].ToPrefix < dag.Edges[j].ToPrefix
	})
	return dag
}

func registerWorkspacePackageName(dag *WorkspaceManifestDAG, name, prefix string) {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" {
		return
	}
	if _, ok := dag.NameByPrefix[prefix]; !ok {
		dag.NameByPrefix[prefix] = trimmed
	}
	norm := normalizeManifestPkgKey(trimmed)
	if _, exists := dag.PrefixByName[norm]; !exists {
		dag.PrefixByName[norm] = prefix
	}
	if strings.HasPrefix(trimmed, "@") {
		if slash := strings.IndexByte(trimmed, '/'); slash > 0 && slash+1 < len(trimmed) {
			short := normalizeManifestPkgKey(trimmed[slash+1:])
			if _, exists := dag.PrefixByName[short]; !exists {
				dag.PrefixByName[short] = prefix
			}
		}
	}
}

func resolveWorkspaceDepPrefix(dag *WorkspaceManifestDAG, dep string) (string, bool) {
	trimmed := strings.TrimSpace(dep)
	if trimmed == "" {
		return "", false
	}
	if target, ok := dag.PrefixByName[normalizeManifestPkgKey(trimmed)]; ok {
		return target, true
	}
	if strings.Contains(trimmed, "/") && !strings.HasPrefix(trimmed, "@") {
		// Go module paths may match by exact module path or final path segment only when exact match succeeds.
		if target, ok := dag.PrefixByName[strings.ToLower(trimmed)]; ok {
			return target, true
		}
	}
	return "", false
}

func normalizeManifestPkgKey(name string) string {
	lower := strings.ToLower(strings.TrimSpace(name))
	if strings.Contains(lower, "/") {
		return lower
	}
	return strings.ReplaceAll(lower, "_", "-")
}

func stripTomlLineComment(line string) string {
	var inSingle, inDouble, escaped bool
	for i := 0; i < len(line); i++ {
		ch := line[i]
		if escaped {
			escaped = false
			continue
		}
		if inDouble && ch == '\\' {
			escaped = true
			continue
		}
		if ch == '\'' && !inDouble {
			inSingle = !inSingle
			continue
		}
		if ch == '"' && !inSingle {
			inDouble = !inDouble
			continue
		}
		if ch == '#' && !inSingle && !inDouble {
			return line[:i]
		}
	}
	return line
}

func unquoteTomlValue(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if len(trimmed) < 2 {
		return ""
	}
	q := trimmed[0]
	if (q == '"' || q == '\'') && trimmed[len(trimmed)-1] == q {
		return strings.TrimSpace(trimmed[1 : len(trimmed)-1])
	}
	return ""
}

func isCargoDepSection(section string) bool {
	if section == "dependencies" || section == "build-dependencies" {
		return true
	}
	if strings.HasPrefix(section, "dependencies.") || strings.HasPrefix(section, "build-dependencies.") {
		return true
	}
	if strings.HasPrefix(section, "target.") &&
		(strings.HasSuffix(section, ".dependencies") || strings.Contains(section, ".dependencies.")) {
		return true
	}
	return false
}

func parseCargoManifestDeps(content string) (pkgName string, deps []string) {
	section := ""
	depSeen := make(map[string]bool)
	addDep := func(d string) {
		d = strings.TrimSpace(strings.Trim(d, `"'`))
		if d == "" || depSeen[d] {
			return
		}
		depSeen[d] = true
		deps = append(deps, d)
	}

	for _, rawLine := range strings.Split(content, "\n") {
		clean := strings.TrimSpace(stripTomlLineComment(rawLine))
		if clean == "" {
			continue
		}
		if strings.HasPrefix(clean, "[") {
			if strings.HasPrefix(clean, "[[") {
				if end := strings.Index(clean, "]]"); end > 2 {
					section = strings.TrimSpace(clean[2:end])
				}
			} else if end := strings.IndexByte(clean, ']'); end > 1 {
				section = strings.TrimSpace(clean[1:end])
			}
			// Handle subtable form `[dependencies.codex-protocol]`.
			if strings.HasPrefix(section, "dependencies.") {
				sub := strings.TrimPrefix(section, "dependencies.")
				if dot := strings.IndexByte(sub, '.'); dot >= 0 {
					sub = sub[:dot]
				}
				addDep(sub)
			}
			continue
		}
		eq := strings.IndexByte(clean, '=')
		if eq <= 0 {
			continue
		}
		key := strings.TrimSpace(clean[:eq])
		val := strings.TrimSpace(clean[eq+1:])
		if section == "package" && key == "name" && pkgName == "" {
			pkgName = unquoteTomlValue(val)
			continue
		}
		if !isCargoDepSection(section) {
			continue
		}
		// Dotted key form `codex-core.workspace = true` -> dependency key is `codex-core`.
		if dot := strings.IndexByte(key, '.'); dot > 0 && !strings.HasPrefix(key, `"`) && !strings.HasPrefix(key, `'`) {
			key = strings.TrimSpace(key[:dot])
		}
		// Inline table `alias = { package = "real-crate", ... }` prefers declared package name.
		if strings.Contains(val, "package") {
			if realPkg := extractInlineTomlField(val, "package"); realPkg != "" {
				addDep(realPkg)
				continue
			}
		}
		addDep(key)
	}
	return pkgName, deps
}

func extractInlineTomlField(inlineTable, field string) string {
	idx := strings.Index(inlineTable, field)
	for idx >= 0 {
		rest := strings.TrimSpace(inlineTable[idx+len(field):])
		if strings.HasPrefix(rest, "=") {
			val := strings.TrimSpace(rest[1:])
			if len(val) > 0 && (val[0] == '"' || val[0] == '\'') {
				q := val[0]
				if end := strings.IndexByte(val[1:], q); end >= 0 {
					return strings.TrimSpace(val[1 : 1+end])
				}
			}
		}
		next := strings.Index(inlineTable[idx+len(field):], field)
		if next < 0 {
			break
		}
		idx = idx + len(field) + next
	}
	return ""
}

func parsePackageJSONDeps(content string) (pkgName string, deps []string) {
	var parsed struct {
		Name                 string            `json:"name"`
		Dependencies         map[string]string `json:"dependencies"`
		PeerDependencies     map[string]string `json:"peerDependencies"`
		OptionalDependencies map[string]string `json:"optionalDependencies"`
	}
	if err := json.Unmarshal([]byte(content), &parsed); err != nil {
		return "", nil
	}
	seen := make(map[string]bool)
	for _, group := range []map[string]string{parsed.Dependencies, parsed.PeerDependencies, parsed.OptionalDependencies} {
		for dep := range group {
			if dep != "" && !seen[dep] {
				seen[dep] = true
				deps = append(deps, dep)
			}
		}
	}
	sort.Strings(deps)
	return strings.TrimSpace(parsed.Name), deps
}

func parseGoModDeps(content string) (modName string, deps []string) {
	inRequire := false
	seen := make(map[string]bool)
	addDep := func(d string) {
		d = strings.TrimSpace(strings.Trim(d, `"`))
		if d == "" || seen[d] {
			return
		}
		seen[d] = true
		deps = append(deps, d)
	}
	for _, rawLine := range strings.Split(content, "\n") {
		if idx := strings.Index(rawLine, "//"); idx >= 0 {
			rawLine = rawLine[:idx]
		}
		line := strings.TrimSpace(rawLine)
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "module ") && modName == "" {
			fields := strings.Fields(line)
			if len(fields) >= 2 {
				modName = strings.Trim(fields[1], `"`)
			}
			continue
		}
		if line == ")" {
			inRequire = false
			continue
		}
		if strings.HasPrefix(line, "require (") || line == "require(" {
			inRequire = true
			continue
		}
		if strings.HasPrefix(line, "require ") {
			fields := strings.Fields(strings.TrimPrefix(line, "require "))
			if len(fields) >= 1 && fields[0] != "(" {
				addDep(fields[0])
			}
			continue
		}
		if inRequire {
			fields := strings.Fields(line)
			if len(fields) >= 1 {
				addDep(fields[0])
			}
		}
	}
	return modName, deps
}

func parsePyprojectManifestDeps(content string) (pkgName string, deps []string) {
	section := ""
	collectingDeps := false
	seen := make(map[string]bool)
	addDep := func(spec string) {
		name := extractPep508Name(spec)
		if name == "" || seen[name] {
			return
		}
		seen[name] = true
		deps = append(deps, name)
	}
	for _, rawLine := range strings.Split(content, "\n") {
		clean := strings.TrimSpace(stripTomlLineComment(rawLine))
		if clean == "" {
			continue
		}
		if collectingDeps {
			for _, item := range extractQuotedTomlStrings(clean) {
				addDep(item)
			}
			if strings.Contains(clean, "]") {
				collectingDeps = false
			}
			continue
		}
		if strings.HasPrefix(clean, "[") {
			if end := strings.IndexByte(clean, ']'); end > 1 {
				section = strings.TrimSpace(clean[1:end])
			}
			continue
		}
		eq := strings.IndexByte(clean, '=')
		if eq <= 0 {
			continue
		}
		key := strings.TrimSpace(clean[:eq])
		val := strings.TrimSpace(clean[eq+1:])
		switch section {
		case "project", "tool.poetry":
			if key == "name" && pkgName == "" {
				pkgName = unquoteTomlValue(val)
			} else if section == "project" && key == "dependencies" {
				for _, item := range extractQuotedTomlStrings(val) {
					addDep(item)
				}
				if strings.HasPrefix(val, "[") && !strings.Contains(val, "]") {
					collectingDeps = true
				}
			}
		case "tool.poetry.dependencies":
			if !strings.EqualFold(key, "python") {
				addDep(key)
			}
		}
	}
	return pkgName, deps
}

func extractQuotedTomlStrings(s string) []string {
	var out []string
	var inSingle, inDouble, escaped bool
	start := -1
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if escaped {
			escaped = false
			continue
		}
		if inDouble && ch == '\\' {
			escaped = true
			continue
		}
		if ch == '"' && !inSingle {
			if !inDouble {
				inDouble = true
				start = i + 1
			} else {
				inDouble = false
				if v := strings.TrimSpace(s[start:i]); v != "" {
					out = append(out, v)
				}
			}
		} else if ch == '\'' && !inDouble {
			if !inSingle {
				inSingle = true
				start = i + 1
			} else {
				inSingle = false
				if v := strings.TrimSpace(s[start:i]); v != "" {
					out = append(out, v)
				}
			}
		}
	}
	return out
}

func extractPep508Name(spec string) string {
	s := strings.TrimSpace(spec)
	end := 0
	for end < len(s) {
		ch := s[end]
		if (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9') || ch == '-' || ch == '_' || ch == '.' {
			end++
			continue
		}
		break
	}
	return strings.TrimSpace(s[:end])
}

// Re-ranks subsystems by architectural centrality + LOC so foundational workspace packages stay primary.
func ApplyManifestCentrality(specs []SubsystemSpec, centrality map[string]int) []SubsystemSpec {
	if len(specs) == 0 || len(centrality) == 0 {
		return specs
	}
	out := make([]SubsystemSpec, len(specs))
	copy(out, specs)
	hasAny := false
	for i := range out {
		if c := centrality[out[i].Prefix]; c > 0 {
			out[i].Centrality = c
			hasAny = true
		}
		out[i].IsAuxiliary = false
	}
	if !hasAny {
		return specs
	}
	const centralityLOCWeight = 4000
	sort.SliceStable(out, func(i, j int) bool {
		si := out[i].EstLOC + out[i].Centrality*centralityLOCWeight
		sj := out[j].EstLOC + out[j].Centrality*centralityLOCWeight
		if si != sj {
			return si > sj
		}
		return out[i].EstLOC > out[j].EstLOC
	})
	if len(out) > maxDirectSubsystems {
		for i := primarySubsystemCap; i < len(out); i++ {
			out[i].IsAuxiliary = true
		}
	}
	return out
}
