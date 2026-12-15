package rsg

import (
	"encoding/json"
	"path"
	"sort"
	"strings"
)

type TsAlias struct {
	Prefix   string
	Target   string
	IsExact  bool
	ScopeDir string
}

type TsConfigEntry struct {
	ConfigPath string
	Dir        string
	BaseURL    string
	HasBaseURL bool
	Aliases    []TsAlias
}

// TsConfigIndex resolves tsconfig/jsconfig path aliases scoped to each monorepo package directory.
type TsConfigIndex struct {
	byDir map[string]*TsConfigEntry
}

type rawTsConfigDoc struct {
	Extends         json.RawMessage `json:"extends"`
	CompilerOptions struct {
		BaseURL *string             `json:"baseUrl"`
		Paths   map[string][]string `json:"paths"`
	} `json:"compilerOptions"`
}

func isTsConfigPath(filePath string) bool {
	normalized := cleanRelDir(strings.TrimPrefix(strings.ReplaceAll(filePath, "\\", "/"), "./"))
	if normalized == "" {
		return false
	}
	base := strings.ToLower(path.Base(normalized))
	return base == "tsconfig.json" ||
		base == "jsconfig.json" ||
		(strings.HasPrefix(base, "tsconfig.") && strings.HasSuffix(base, ".json")) ||
		(strings.HasPrefix(base, "jsconfig.") && strings.HasSuffix(base, ".json"))
}

func tsConfigPriority(filePath string) int {
	base := strings.ToLower(path.Base(strings.ReplaceAll(filePath, "\\", "/")))
	switch base {
	case "tsconfig.json":
		return 3
	case "jsconfig.json":
		return 2
	case "tsconfig.base.json":
		return 1
	default:
		return 0
	}
}

func parseTsConfigExtends(raw json.RawMessage) []string {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return nil
	}
	var single string
	if err := json.Unmarshal(raw, &single); err == nil {
		if s := strings.TrimSpace(single); s != "" {
			return []string{s}
		}
		return nil
	}
	var list []string
	if err := json.Unmarshal(raw, &list); err == nil {
		out := make([]string, 0, len(list))
		for _, item := range list {
			if s := strings.TrimSpace(item); s != "" {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

func resolveTsTargetJoin(baseDir, rawTarget string) (string, bool) {
	cleaned := strings.TrimSpace(strings.ReplaceAll(rawTarget, "\\", "/"))
	if cleaned == "" {
		return "", false
	}
	joined := cleaned
	if baseDir != "" {
		joined = baseDir + "/" + cleaned
	}
	norm := path.Clean(joined)
	if norm == ".." || strings.HasPrefix(norm, "../") {
		return "", false
	}
	if norm == "." {
		return "", true
	}
	return strings.Trim(norm, "/"), true
}

func resolveExtendsPath(childPath, extRef string, docs map[string]rawTsConfigDoc) (string, bool) {
	ref := strings.TrimSpace(strings.ReplaceAll(extRef, "\\", "/"))
	if ref == "" {
		return "", false
	}
	childDir := cleanRelDir(path.Dir(childPath))
	candidates := make([]string, 0, 4)
	appendCandidate := func(target string, ok bool) {
		if !ok || target == "" {
			return
		}
		candidates = append(candidates, target)
		if !strings.HasSuffix(strings.ToLower(target), ".json") {
			candidates = append(candidates, target+".json")
		}
	}
	appendCandidate(resolveTsTargetJoin(childDir, ref))
	if !strings.HasPrefix(ref, ".") {
		if norm := cleanRelDir(ref); norm != "" {
			appendCandidate(norm, true)
		}
	}
	for _, cand := range candidates {
		if _, ok := docs[cand]; ok {
			return cand, true
		}
	}
	return "", false
}

func sortTsAliases(aliases []TsAlias) {
	sort.SliceStable(aliases, func(i, j int) bool {
		if len(aliases[i].Prefix) != len(aliases[j].Prefix) {
			return len(aliases[i].Prefix) > len(aliases[j].Prefix)
		}
		if len(aliases[i].ScopeDir) != len(aliases[j].ScopeDir) {
			return len(aliases[i].ScopeDir) > len(aliases[j].ScopeDir)
		}
		return aliases[i].Prefix < aliases[j].Prefix
	})
}

func BuildTsConfigIndex(configFiles []SourceFileInput) *TsConfigIndex {
	docs := make(map[string]rawTsConfigDoc)
	var configPaths []string

	for _, file := range configFiles {
		normPath := cleanRelDir(strings.TrimPrefix(strings.ReplaceAll(file.Path, "\\", "/"), "./"))
		if normPath == "" || strings.TrimSpace(file.Content) == "" {
			continue
		}
		if !strings.HasSuffix(strings.ToLower(normPath), ".json") {
			continue
		}
		var doc rawTsConfigDoc
		cleaned := stripJsonTrailingCommas(stripJsoncComments(file.Content))
		if err := json.Unmarshal([]byte(cleaned), &doc); err != nil {
			continue
		}
		docs[normPath] = doc
		if isTsConfigPath(normPath) {
			configPaths = append(configPaths, normPath)
		}
	}
	sort.Strings(configPaths)

	type resolvedConfig struct {
		baseURL    string
		hasBaseURL bool
		byPattern  map[string][]TsAlias
		order      []string
	}
	resolvedCache := make(map[string]*resolvedConfig, len(docs))

	var resolveDoc func(cfgPath string, visiting map[string]bool) *resolvedConfig
	resolveDoc = func(cfgPath string, visiting map[string]bool) *resolvedConfig {
		if cached, ok := resolvedCache[cfgPath]; ok {
			return cached
		}
		if visiting[cfgPath] {
			return &resolvedConfig{byPattern: map[string][]TsAlias{}}
		}
		doc, ok := docs[cfgPath]
		if !ok {
			return &resolvedConfig{byPattern: map[string][]TsAlias{}}
		}
		visiting[cfgPath] = true
		defer delete(visiting, cfgPath)

		res := &resolvedConfig{
			byPattern: make(map[string][]TsAlias),
		}
		mergePattern := func(pattern string, items []TsAlias) {
			if _, exists := res.byPattern[pattern]; !exists {
				res.order = append(res.order, pattern)
			}
			copied := make([]TsAlias, len(items))
			copy(copied, items)
			res.byPattern[pattern] = copied
		}

		for _, extRef := range parseTsConfigExtends(doc.Extends) {
			parentPath, found := resolveExtendsPath(cfgPath, extRef, docs)
			if !found {
				continue
			}
			parentRes := resolveDoc(parentPath, visiting)
			if parentRes.hasBaseURL {
				res.baseURL = parentRes.baseURL
				res.hasBaseURL = true
			}
			for _, pat := range parentRes.order {
				mergePattern(pat, parentRes.byPattern[pat])
			}
		}

		cfgDir := cleanRelDir(path.Dir(cfgPath))
		pathsBase := cfgDir
		if doc.CompilerOptions.BaseURL != nil {
			if joined, ok := resolveTsTargetJoin(cfgDir, *doc.CompilerOptions.BaseURL); ok {
				res.baseURL = joined
				res.hasBaseURL = true
				pathsBase = joined
			}
		}

		if len(doc.CompilerOptions.Paths) > 0 {
			patterns := make([]string, 0, len(doc.CompilerOptions.Paths))
			for pat := range doc.CompilerOptions.Paths {
				patterns = append(patterns, pat)
			}
			sort.Strings(patterns)

			for _, pattern := range patterns {
				targets := doc.CompilerOptions.Paths[pattern]
				isWildcard := strings.HasSuffix(pattern, "/*") || strings.HasSuffix(pattern, "*")
				prefix := pattern
				if isWildcard {
					prefix = strings.TrimSuffix(pattern, "*")
				}
				var parsed []TsAlias
				seen := make(map[string]bool)
				for _, rawTarget := range targets {
					rawTrimmed := strings.TrimSpace(rawTarget)
					if rawTrimmed == "" {
						continue
					}
					if isWildcard {
						rawTrimmed = strings.TrimSuffix(rawTrimmed, "*")
					}
					target, ok := resolveTsTargetJoin(pathsBase, rawTrimmed)
					if !ok {
						continue
					}
					// Keep root wildcard target ("./*") only when it resolves cleanly; bare "" without wildcard is invalid.
					if !isWildcard && target == "" {
						continue
					}
					key := prefix + "->" + target
					if seen[key] {
						continue
					}
					seen[key] = true
					parsed = append(parsed, TsAlias{
						Prefix:   prefix,
						Target:   target,
						IsExact:  !isWildcard,
						ScopeDir: cfgDir,
					})
				}
				if len(parsed) > 0 {
					mergePattern(pattern, parsed)
				}
			}
		}

		resolvedCache[cfgPath] = res
		return res
	}

	idx := &TsConfigIndex{
		byDir: make(map[string]*TsConfigEntry, len(configPaths)),
	}
	for _, cfgPath := range configPaths {
		cfgDir := cleanRelDir(path.Dir(cfgPath))
		if existing, exists := idx.byDir[cfgDir]; exists {
			if tsConfigPriority(cfgPath) <= tsConfigPriority(existing.ConfigPath) {
				continue
			}
		}
		resolved := resolveDoc(cfgPath, make(map[string]bool))
		var aliases []TsAlias
		for _, pat := range resolved.order {
			for _, a := range resolved.byPattern[pat] {
				a.ScopeDir = cfgDir
				aliases = append(aliases, a)
			}
		}
		sortTsAliases(aliases)
		idx.byDir[cfgDir] = &TsConfigEntry{
			ConfigPath: cfgPath,
			Dir:        cfgDir,
			BaseURL:    resolved.baseURL,
			HasBaseURL: resolved.hasBaseURL,
			Aliases:    aliases,
		}
	}
	return idx
}

func (idx *TsConfigIndex) EntryForFile(filePath string) *TsConfigEntry {
	if idx == nil || len(idx.byDir) == 0 || filePath == "" {
		return nil
	}
	norm := cleanRelDir(strings.TrimPrefix(strings.ReplaceAll(filePath, "\\", "/"), "./"))
	dir := cleanRelDir(path.Dir(norm))
	for {
		if entry, ok := idx.byDir[dir]; ok {
			return entry
		}
		if dir == "" {
			return nil
		}
		parent := cleanRelDir(path.Dir(dir))
		if parent == dir {
			return nil
		}
		dir = parent
	}
}

func ParseTsConfigAliases(configFiles []SourceFileInput) []TsAlias {
	idx := BuildTsConfigIndex(configFiles)
	if idx == nil || len(idx.byDir) == 0 {
		return nil
	}
	dirs := make([]string, 0, len(idx.byDir))
	for d := range idx.byDir {
		dirs = append(dirs, d)
	}
	sort.Strings(dirs)

	var aliases []TsAlias
	for _, d := range dirs {
		aliases = append(aliases, idx.byDir[d].Aliases...)
	}
	sortTsAliases(aliases)
	return aliases
}

func stripJsoncComments(src string) string {
	var b strings.Builder
	b.Grow(len(src))
	inString := false
	escaped := false
	for i := 0; i < len(src); i++ {
		c := src[i]
		if inString {
			b.WriteByte(c)
			if escaped {
				escaped = false
			} else if c == '\\' {
				escaped = true
			} else if c == '"' {
				inString = false
			}
			continue
		}
		switch {
		case c == '"':
			inString = true
			b.WriteByte(c)
		case c == '/' && i+1 < len(src) && src[i+1] == '/':
			for i < len(src) && src[i] != '\n' {
				i++
			}
			if i < len(src) {
				b.WriteByte('\n')
			}
		case c == '/' && i+1 < len(src) && src[i+1] == '*':
			i += 2
			for i+1 < len(src) && !(src[i] == '*' && src[i+1] == '/') {
				i++
			}
			i++
		default:
			b.WriteByte(c)
		}
	}
	return b.String()
}

func stripJsonTrailingCommas(src string) string {
	var b strings.Builder
	b.Grow(len(src))
	inString := false
	escaped := false
	for i := 0; i < len(src); i++ {
		c := src[i]
		if inString {
			b.WriteByte(c)
			if escaped {
				escaped = false
			} else if c == '\\' {
				escaped = true
			} else if c == '"' {
				inString = false
			}
			continue
		}
		if c == '"' {
			inString = true
			b.WriteByte(c)
			continue
		}
		if c == ',' {
			j := i + 1
			for j < len(src) && (src[j] == ' ' || src[j] == '\t' || src[j] == '\n' || src[j] == '\r') {
				j++
			}
			if j < len(src) && (src[j] == '}' || src[j] == ']') {
				continue
			}
		}
		b.WriteByte(c)
	}
	return b.String()
}
