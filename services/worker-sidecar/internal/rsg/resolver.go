package rsg

import (
	"encoding/json"
	"path"
	"sort"
	"strings"

	"github.com/opengits/worker-sidecar/internal/cognitive"
)

func PickDeterministicCandidate(candidates []string, currentFilePath string) string {
	return cognitive.PickDeterministicCandidate(candidates, currentFilePath)
}

func ParsePsr4Aliases(composerFiles []SourceFileInput) []Psr4Alias {
	var aliases []Psr4Alias
	for _, file := range composerFiles {
		if file.Content == "" {
			continue
		}
		var parsed struct {
			Autoload struct {
				PSR4 map[string]interface{} `json:"psr-4"`
			} `json:"autoload"`
		}
		if err := json.Unmarshal([]byte(file.Content), &parsed); err != nil {
			continue
		}
		for rawPrefix, rawDirs := range parsed.Autoload.PSR4 {
			var rawDir string
			switch v := rawDirs.(type) {
			case string:
				rawDir = v
			case []interface{}:
				if len(v) > 0 {
					if s, ok := v[0].(string); ok {
						rawDir = s
					}
				}
			}
			if rawPrefix == "" || rawDir == "" {
				continue
			}

			normalize := func(val string) string {
				s := strings.ReplaceAll(val, "\\", "/")
				s = strings.TrimRight(s, "/")
				if s != "" {
					return s + "/"
				}
				return ""
			}

			prefix := normalize(rawPrefix)
			dir := normalize(rawDir)
			if prefix == "" || prefix == "/" || dir == "" || dir == "/" {
				continue
			}
			aliases = append(aliases, Psr4Alias{Prefix: prefix, Dir: dir})
		}
	}

	sort.Slice(aliases, func(i, j int) bool {
		return aliases[i].Prefix < aliases[j].Prefix
	})
	return aliases
}

func (d *LanguageDefinitions) ResolveImportTarget(
	importStr string,
	currentFilePath string,
	filePathSet map[string]bool,
	psr4Aliases []Psr4Alias,
	tsAliases ...[]TsAlias,
) string {
	return d.resolveImportTargetWithCargo(importStr, currentFilePath, filePathSet, nil, nil, psr4Aliases, tsAliases...)
}

func BuildBasenameIndex(sortedPaths []string) map[string][]string {
	idx := make(map[string][]string, len(sortedPaths))
	for _, knownPath := range sortedPaths {
		knownFilename := path.Base(knownPath)
		baseFilename := knownFilename
		if dotIdx := strings.LastIndex(knownFilename, "."); dotIdx > 0 {
			baseFilename = knownFilename[:dotIdx]
		}
		idx[baseFilename] = append(idx[baseFilename], knownPath)
	}
	return idx
}

func (d *LanguageDefinitions) resolveImportTarget(
	importStr string,
	currentFilePath string,
	filePathSet map[string]bool,
	basenameIdx map[string][]string,
	psr4Aliases []Psr4Alias,
	tsAliases ...[]TsAlias,
) string {
	return d.resolveImportTargetWithCargo(importStr, currentFilePath, filePathSet, basenameIdx, nil, psr4Aliases, tsAliases...)
}

type importResolutionContext struct {
	basenameIdx map[string][]string
	cargoIdx    *CargoWorkspaceIndex
	goIdx       *goPkgIndex
	psr4Aliases []Psr4Alias
	tsIndex     *TsConfigIndex
	tsAliases   []TsAlias
}

func (d *LanguageDefinitions) resolveImportTargetWithCargo(
	importStr string,
	currentFilePath string,
	filePathSet map[string]bool,
	basenameIdx map[string][]string,
	cargoIdx *CargoWorkspaceIndex,
	psr4Aliases []Psr4Alias,
	tsAliases ...[]TsAlias,
) string {
	var ts []TsAlias
	for _, group := range tsAliases {
		ts = append(ts, group...)
	}
	return d.resolveImportTargetWithContext(importStr, currentFilePath, filePathSet, importResolutionContext{
		basenameIdx: basenameIdx,
		cargoIdx:    cargoIdx,
		psr4Aliases: psr4Aliases,
		tsAliases:   ts,
	})
}

func (d *LanguageDefinitions) resolveFileLanguage(filePath string) string {
	if d != nil {
		if lang := d.DetectLanguage(filePath); lang != nil && lang.Name != "" {
			return lang.Name
		}
	}
	ext := ExtractExtension(filePath)
	switch ext {
	case ".ts", ".tsx", ".mts", ".cts":
		return "typescript"
	case ".js", ".jsx", ".mjs", ".cjs":
		return "javascript"
	case ".go":
		return "go"
	case ".rs":
		return "rust"
	case ".py", ".pyw", ".pyi":
		return "python"
	case ".php":
		return "php"
	case ".rb":
		return "ruby"
	}
	return ""
}

func (d *LanguageDefinitions) resolveImportTargetWithContext(
	importStr string,
	currentFilePath string,
	filePathSet map[string]bool,
	rctx importResolutionContext,
) string {
	if importStr == "" || currentFilePath == "" {
		return ""
	}

	normalizedCurrent := cleanRelDir(strings.TrimPrefix(strings.ReplaceAll(currentFilePath, "\\", "/"), "./"))
	fileLang := d.resolveFileLanguage(normalizedCurrent)

	if fileLang == "rust" || strings.HasSuffix(strings.ToLower(normalizedCurrent), ".rs") {
		if resolved, handled := rctx.cargoIdx.ResolveRustImport(importStr, normalizedCurrent, filePathSet); handled {
			return resolved
		}
	}

	if fileLang == "go" && rctx.goIdx != nil && !strings.HasPrefix(importStr, ".") {
		if targetFiles, _ := rctx.goIdx.resolveImportFiles(importStr, normalizedCurrent); len(targetFiles) > 0 {
			return pickGoPkgRepresentativeFile(targetFiles, normalizedCurrent)
		}
		// Non-relative Go imports that fail package-directory resolution are stdlib or external 3P modules.
		return ""
	}

	normalizedImport := strings.ReplaceAll(importStr, "\\", "/")
	normalizedImport = strings.ReplaceAll(normalizedImport, "::", "/")
	normalizedImport = strings.TrimSuffix(normalizedImport, "*")
	currentDir := ""
	if idx := strings.LastIndex(normalizedCurrent, "/"); idx >= 0 {
		currentDir = normalizedCurrent[:idx]
	}

	resolveBaseCandidates := func(base string) string {
		if base == "" {
			return ""
		}
		if filePathSet[base] {
			return base
		}
		for _, ext := range d.ResolvableExtensions {
			if filePathSet[base+ext] {
				return base + ext
			}
			if filePathSet[base+"/index"+ext] {
				return base + "/index" + ext
			}
		}
		if filePathSet[base+"/__init__.py"] {
			return base + "/__init__.py"
		}
		if filePathSet[base+"/mod.rs"] {
			return base + "/mod.rs"
		}
		return ""
	}

	if filePathSet[normalizedImport] {
		return normalizedImport
	}

	// Bare JS/TS package names ("react", "client", "path") are external packages, never implicit same-dir files.
	allowSameDirBare := fileLang != "typescript" && fileLang != "javascript" && fileLang != "go"
	if currentDir != "" && (allowSameDirBare || strings.HasPrefix(normalizedImport, ".")) {
		sameDirCandidate := currentDir + "/" + normalizedImport
		if filePathSet[sameDirCandidate] {
			return sameDirCandidate
		}
		for _, ext := range d.ResolvableExtensions {
			if filePathSet[sameDirCandidate+ext] {
				return sameDirCandidate + ext
			}
		}
	}

	if strings.HasPrefix(normalizedImport, ".") {
		relImport := normalizedImport
		if fileLang == "python" && !strings.HasPrefix(relImport, "./") && !strings.HasPrefix(relImport, "../") {
			relImport = normalizePythonRelativeImport(relImport)
		}
		var parts []string
		if currentDir != "" {
			parts = append(parts, strings.Split(currentDir, "/")...)
		}
		parts = append(parts, strings.Split(relImport, "/")...)

		var resolvedParts []string
		for _, p := range parts {
			if p == "" || p == "." {
				continue
			}
			if p == ".." {
				if len(resolvedParts) > 0 {
					resolvedParts = resolvedParts[:len(resolvedParts)-1]
				}
			} else {
				resolvedParts = append(resolvedParts, p)
			}
		}
		resolvedBase := strings.Join(resolvedParts, "/")
		if hit := resolveBaseCandidates(resolvedBase); hit != "" {
			return hit
		}
	}

	activeAliases, scopedEntry := selectActiveTsAliases(rctx.tsIndex, rctx.tsAliases, normalizedCurrent)
	for _, alias := range activeAliases {
		if alias.IsExact {
			if normalizedImport == alias.Prefix {
				if hit := resolveBaseCandidates(alias.Target); hit != "" {
					return hit
				}
			}
			continue
		}
		if strings.HasPrefix(normalizedImport, alias.Prefix) {
			rest := strings.TrimPrefix(normalizedImport, alias.Prefix)
			base := joinRel(alias.Target, rest)
			if hit := resolveBaseCandidates(base); hit != "" {
				return hit
			}
		}
	}
	if scopedEntry != nil && scopedEntry.HasBaseURL && !strings.HasPrefix(normalizedImport, ".") {
		if hit := resolveBaseCandidates(joinRel(scopedEntry.BaseURL, normalizedImport)); hit != "" {
			return hit
		}
	}

	normalizedAlias := normalizedImport
	hasScopeOwner := scopedEntry != nil && scopedEntry.Dir != ""
	if strings.HasPrefix(normalizedAlias, "~/") {
		rest := strings.TrimPrefix(normalizedAlias, "~/")
		if hasScopeOwner {
			if hit := resolveBaseCandidates(joinRel(scopedEntry.Dir, rest)); hit != "" {
				return hit
			}
		}
		normalizedAlias = rest
	} else if strings.HasPrefix(normalizedAlias, "crate/") {
		normalizedAlias = "src/" + strings.TrimPrefix(normalizedAlias, "crate/")
	} else if strings.HasPrefix(normalizedAlias, "@/") && !hasTsAliasPrefix(activeAliases, "@/") {
		rest := strings.TrimPrefix(normalizedAlias, "@/")
		if hasScopeOwner {
			if hit := resolveBaseCandidates(joinRel(scopedEntry.Dir, "src/"+rest)); hit != "" {
				return hit
			}
		} else {
			normalizedAlias = "src/" + rest
		}
	}

	if hit := resolveBaseCandidates(normalizedAlias); hit != "" && hit != normalizedCurrent {
		return hit
	}

	for _, alias := range rctx.psr4Aliases {
		if strings.HasPrefix(normalizedImport, alias.Prefix) {
			candidateBase := alias.Dir + normalizedImport[len(alias.Prefix):]
			if filePathSet[candidateBase] {
				return candidateBase
			}
			if filePathSet[candidateBase+".php"] {
				return candidateBase + ".php"
			}
		}
	}

	if strings.Contains(normalizedImport, ".") && !strings.HasPrefix(normalizedImport, ".") {
		dotAsPath := strings.ReplaceAll(normalizedImport, ".", "/")
		if filePathSet[dotAsPath] {
			return dotAsPath
		}
		for _, ext := range d.ResolvableExtensions {
			if filePathSet[dotAsPath+ext] {
				return dotAsPath + ext
			}
			if filePathSet["src/"+dotAsPath+ext] {
				return "src/" + dotAsPath + ext
			}
			if filePathSet["src/main/java/"+dotAsPath+ext] {
				return "src/main/java/" + dotAsPath + ext
			}
		}
		if filePathSet[dotAsPath+"/__init__.py"] {
			return dotAsPath + "/__init__.py"
		}
		if filePathSet["src/"+dotAsPath+"/__init__.py"] {
			return "src/" + dotAsPath + "/__init__.py"
		}
	}

	// Guard against external/stdlib/3P packages falsely matching local files via basenameIdx[lastSegment].
	if isExternalOrUnresolvedPkgImport(fileLang, importStr, normalizedImport) {
		return ""
	}

	if strings.Contains(normalizedImport, "/") || strings.HasPrefix(normalizedImport, ".") {
		lastSegment := path.Base(normalizedImport)
		if lastSegment != "" && lastSegment != "." && lastSegment != "/" {
			var candidates []string
			if rctx.basenameIdx != nil {
				candidates = append(candidates, rctx.basenameIdx[lastSegment]...)

				filtered := candidates[:0]
				for _, c := range candidates {
					if c != normalizedCurrent {
						filtered = append(filtered, c)
					}
				}
				candidates = filtered
			} else {
				for knownPath := range filePathSet {
					knownFilename := path.Base(knownPath)
					baseFilename := knownFilename
					if dotIdx := strings.LastIndex(knownFilename, "."); dotIdx > 0 {
						baseFilename = knownFilename[:dotIdx]
					}
					if baseFilename == lastSegment && knownPath != normalizedCurrent {
						candidates = append(candidates, knownPath)
					}
				}
			}
			if len(candidates) > 0 {
				return PickDeterministicCandidate(candidates, normalizedCurrent)
			}
		}
	}

	return ""
}

func normalizePythonRelativeImport(imp string) string {
	dots := 0
	for dots < len(imp) && imp[dots] == '.' {
		dots++
	}
	rest := strings.ReplaceAll(imp[dots:], ".", "/")
	var prefix string
	if dots <= 1 {
		prefix = "."
	} else {
		ups := make([]string, dots-1)
		for i := range ups {
			ups[i] = ".."
		}
		prefix = strings.Join(ups, "/")
	}
	if rest == "" {
		return prefix
	}
	return prefix + "/" + rest
}

func selectActiveTsAliases(tsIndex *TsConfigIndex, flat []TsAlias, normalizedCurrent string) ([]TsAlias, *TsConfigEntry) {
	if tsIndex != nil {
		if entry := tsIndex.EntryForFile(normalizedCurrent); entry != nil {
			return entry.Aliases, entry
		}
	}
	if len(flat) == 0 {
		return nil, nil
	}
	curDir := cleanRelDir(path.Dir(normalizedCurrent))
	bestLen := -1
	var matched []TsAlias
	for _, a := range flat {
		if a.ScopeDir == "" {
			continue
		}
		if curDir == a.ScopeDir || strings.HasPrefix(curDir, a.ScopeDir+"/") {
			if len(a.ScopeDir) > bestLen {
				bestLen = len(a.ScopeDir)
				matched = matched[:0]
				matched = append(matched, a)
			} else if len(a.ScopeDir) == bestLen {
				matched = append(matched, a)
			}
		}
	}
	if len(matched) > 0 {
		return matched, nil
	}
	var root []TsAlias
	for _, a := range flat {
		if a.ScopeDir == "" {
			root = append(root, a)
		}
	}
	return root, nil
}

// Non-relative imports in languages with package namespaces/manifests that failed exact, alias, and module resolution
// are stdlib or 3rd-party dependencies and must never fall back to basename matching against local files.
func isExternalOrUnresolvedPkgImport(fileLang, rawImport, normalizedImport string) bool {
	if normalizedImport == "" {
		return true
	}
	lowerRaw := strings.ToLower(strings.TrimSpace(rawImport))
	for _, scheme := range []string{"node:", "bun:", "deno:", "npm:", "jsr:", "http://", "https://", "package:", "dart:", "std::", "core::", "alloc::"} {
		if strings.HasPrefix(lowerRaw, scheme) {
			return true
		}
	}
	if strings.HasPrefix(normalizedImport, ".") {
		return false
	}
	if fileLang != "" {
		return true
	}
	return false
}

// Yield convention fallbacks when tsconfig explicitly declares the same prefix.
func hasTsAliasPrefix(aliases []TsAlias, prefix string) bool {
	for _, a := range aliases {
		if a.Prefix == prefix {
			return true
		}
	}
	return false
}
