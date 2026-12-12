package rsg

import (
	"path"
	"sort"
	"strings"
)

type goModEntry struct {
	rootDir    string
	modulePath string
}

type goFileMeta struct {
	path        string
	isTest      bool
	pkgName     string
	imports     []ImportRecord
	methodLines map[int]bool
}

type goPkgIndex struct {
	filesByDir        map[string][]string
	pkgNameByDir      map[string]string
	methodLinesByFile map[string]map[int]bool
	qualTargetsByFile map[string]map[string][]string
	dotTargetsByFile  map[string][][]string
	mods              []goModEntry
	inferredMods      []string
	dirOrder          []string
}

func buildGoPkgIndex(
	goModFiles []SourceFileInput,
	goFiles []goFileMeta,
	excludeTests bool,
) *goPkgIndex {
	idx := &goPkgIndex{
		filesByDir:        make(map[string][]string),
		pkgNameByDir:      make(map[string]string),
		methodLinesByFile: make(map[string]map[int]bool, len(goFiles)),
		qualTargetsByFile: make(map[string]map[string][]string, len(goFiles)),
		dotTargetsByFile:  make(map[string][][]string),
		mods:              parseGoModModules(goModFiles),
	}
	if len(goFiles) == 0 {
		return idx
	}

	for _, gf := range goFiles {
		if len(gf.methodLines) > 0 {
			idx.methodLinesByFile[gf.path] = gf.methodLines
		}
		if gf.isTest {
			continue
		}
		dir := path.Dir(gf.path)
		idx.filesByDir[dir] = append(idx.filesByDir[dir], gf.path)
		if idx.pkgNameByDir[dir] == "" && gf.pkgName != "" && !strings.HasSuffix(gf.pkgName, "_test") {
			idx.pkgNameByDir[dir] = gf.pkgName
		}
	}
	for dir, list := range idx.filesByDir {
		sort.Strings(list)
		idx.filesByDir[dir] = list
		idx.dirOrder = append(idx.dirOrder, dir)
	}

	sort.Slice(idx.dirOrder, func(i, j int) bool {
		if len(idx.dirOrder[i]) != len(idx.dirOrder[j]) {
			return len(idx.dirOrder[i]) > len(idx.dirOrder[j])
		}
		return idx.dirOrder[i] < idx.dirOrder[j]
	})

	if len(idx.mods) == 0 {
		idx.inferredMods = inferGoModulePrefixes(goFiles, idx.dirOrder)
	}

	for _, gf := range goFiles {
		if excludeTests && gf.isTest {
			continue
		}
		if len(gf.imports) == 0 {
			continue
		}
		qualMap := make(map[string][]string, len(gf.imports))
		for _, imp := range gf.imports {
			if imp.Module == "" || imp.Blank {
				continue
			}
			targetFiles, defaultPkg := idx.resolveImportFiles(imp.Module, gf.path)
			if len(targetFiles) == 0 {
				continue
			}
			if imp.Dot {
				idx.dotTargetsByFile[gf.path] = append(idx.dotTargetsByFile[gf.path], targetFiles)
			}
			if len(imp.Bindings) > 0 {
				for _, b := range imp.Bindings {
					if b != "" && b != "_" && b != "." {
						qualMap[b] = targetFiles
					}
				}
			} else if !imp.Dot && defaultPkg != "" {
				qualMap[defaultPkg] = targetFiles
			}
		}
		if len(qualMap) > 0 {
			idx.qualTargetsByFile[gf.path] = qualMap
		}
	}

	return idx
}

func parseGoModModules(files []SourceFileInput) []goModEntry {
	var mods []goModEntry
	for _, f := range files {
		if path.Base(f.Path) != "go.mod" || f.Content == "" {
			continue
		}
		root := path.Dir(f.Path)
		for _, line := range strings.Split(f.Content, "\n") {
			if idx := strings.Index(line, "//"); idx >= 0 {
				line = line[:idx]
			}
			fields := strings.Fields(line)
			if len(fields) >= 2 && fields[0] == "module" {
				modPath := strings.Trim(fields[1], `"'`+"`")
				if modPath != "" {
					mods = append(mods, goModEntry{rootDir: root, modulePath: modPath})
				}
				break
			}
		}
	}
	sort.Slice(mods, func(i, j int) bool {
		if len(mods[i].modulePath) != len(mods[j].modulePath) {
			return len(mods[i].modulePath) > len(mods[j].modulePath)
		}
		return mods[i].modulePath < mods[j].modulePath
	})
	return mods
}

func isLikelyGoStdlibImport(impModule string) bool {
	if impModule == "" || strings.HasPrefix(impModule, ".") {
		return false
	}
	firstSeg := impModule
	if idx := strings.IndexByte(impModule, '/'); idx >= 0 {
		firstSeg = impModule[:idx]
	}
	return !strings.Contains(firstSeg, ".")
}

func inferGoModulePrefixes(goFiles []goFileMeta, dirOrder []string) []string {
	prefixSet := make(map[string]bool)
	for _, gf := range goFiles {
		for _, imp := range gf.imports {
			if imp.Module == "" || strings.HasPrefix(imp.Module, ".") || isLikelyGoStdlibImport(imp.Module) {
				continue
			}
			for _, dir := range dirOrder {
				if dir == "." || !strings.Contains(dir, "/") {
					continue
				}
				if strings.HasSuffix(imp.Module, "/"+dir) {
					prefix := strings.TrimSuffix(imp.Module, "/"+dir)
					if prefix != "" {
						prefixSet[prefix] = true
					}
					break
				}
			}
		}
	}
	prefixes := make([]string, 0, len(prefixSet))
	for p := range prefixSet {
		prefixes = append(prefixes, p)
	}
	sort.Slice(prefixes, func(i, j int) bool {
		if len(prefixes[i]) != len(prefixes[j]) {
			return len(prefixes[i]) > len(prefixes[j])
		}
		return prefixes[i] < prefixes[j]
	})
	return prefixes
}

func (g *goPkgIndex) resolveImportFiles(impModule, currentPath string) ([]string, string) {
	if impModule == "" {
		return nil, ""
	}

	for _, m := range g.mods {
		var relDir string
		if impModule == m.modulePath {
			relDir = m.rootDir
		} else if strings.HasPrefix(impModule, m.modulePath+"/") {
			sub := strings.TrimPrefix(impModule, m.modulePath+"/")
			if m.rootDir == "." {
				relDir = sub
			} else {
				relDir = m.rootDir + "/" + sub
			}
		} else {
			continue
		}
		if files := g.filesByDir[relDir]; len(files) > 0 {
			return files, g.defaultPkgName(relDir, impModule)
		}
	}

	for _, prefix := range g.inferredMods {
		if strings.HasPrefix(impModule, prefix+"/") {
			relDir := strings.TrimPrefix(impModule, prefix+"/")
			if files := g.filesByDir[relDir]; len(files) > 0 {
				return files, g.defaultPkgName(relDir, impModule)
			}
		}
	}

	if strings.HasPrefix(impModule, ".") {
		relDir := path.Clean(path.Join(path.Dir(currentPath), impModule))
		if files := g.filesByDir[relDir]; len(files) > 0 {
			return files, g.defaultPkgName(relDir, impModule)
		}
	}

	if len(g.mods) == 0 && len(g.inferredMods) == 0 && strings.Contains(impModule, "/") && !isLikelyGoStdlibImport(impModule) {
		for _, dir := range g.dirOrder {
			if dir == "." {
				continue
			}
			if impModule == dir || (strings.Contains(dir, "/") && strings.HasSuffix(impModule, "/"+dir)) {
				return g.filesByDir[dir], g.defaultPkgName(dir, impModule)
			}
		}
	}

	return nil, ""
}

func pickGoPkgRepresentativeFile(targetFiles []string, currentPath string) string {
	var nonSelf []string
	for _, tf := range targetFiles {
		if tf != "" && tf != currentPath {
			nonSelf = append(nonSelf, tf)
		}
	}
	if len(nonSelf) == 0 {
		return ""
	}
	if len(nonSelf) == 1 {
		return nonSelf[0]
	}
	dirBase := path.Base(path.Dir(nonSelf[0]))
	for _, tf := range nonSelf {
		base := path.Base(tf)
		if base == dirBase+".go" {
			return tf
		}
	}
	var nonDoc []string
	for _, tf := range nonSelf {
		if path.Base(tf) != "doc.go" {
			nonDoc = append(nonDoc, tf)
		}
	}
	if len(nonDoc) > 0 {
		return PickDeterministicCandidate(nonDoc, currentPath)
	}
	return PickDeterministicCandidate(nonSelf, currentPath)
}

func (g *goPkgIndex) resolveGoImportTargetsForEdges(
	callerPath string,
	imp ImportRecord,
	callSites []CallSite,
	symbolsByFile map[string][]SymbolEntry,
) []string {
	if g == nil || imp.Module == "" {
		return nil
	}
	targetFiles, defaultPkg := g.resolveImportFiles(imp.Module, callerPath)
	if len(targetFiles) == 0 {
		return nil
	}

	var matched []string
	matchedSet := make(map[string]bool)
	addMatched := func(tf string) {
		if tf != "" && tf != callerPath && !matchedSet[tf] {
			matchedSet[tf] = true
			matched = append(matched, tf)
		}
	}

	if !imp.Blank && len(callSites) > 0 {
		qualifiers := make(map[string]bool)
		if len(imp.Bindings) > 0 {
			for _, b := range imp.Bindings {
				if b != "" && b != "_" && b != "." {
					qualifiers[b] = true
				}
			}
		} else if !imp.Dot && defaultPkg != "" {
			qualifiers[defaultPkg] = true
		}

		for _, cs := range callSites {
			if imp.Dot && !cs.IsSelector {
				for _, tf := range targetFiles {
					if tf == callerPath {
						continue
					}
					for _, ts := range symbolsByFile[tf] {
						if ts.Name == cs.Name && ts.Exported && !g.isReceiverMethod(tf, ts) {
							addMatched(tf)
							break
						}
					}
				}
				continue
			}
			if cs.IsSelector && cs.Qualifier != "" && qualifiers[cs.Qualifier] {
				if tf, ok := g.resolveQualifiedCall(callerPath, cs.Qualifier, cs.Name, symbolsByFile); ok {
					addMatched(tf)
				}
			}
		}
	}

	if len(matched) > 0 {
		return matched
	}
	if rep := pickGoPkgRepresentativeFile(targetFiles, callerPath); rep != "" {
		return []string{rep}
	}
	return nil
}

func (g *goPkgIndex) defaultPkgName(dir, impModule string) string {
	if name := g.pkgNameByDir[dir]; name != "" {
		return name
	}
	return path.Base(impModule)
}

func (g *goPkgIndex) resolveGoCallEdges(
	callerPath, callerSymbol string,
	cs CallSite,
	sameFileSyms map[string]bool,
	symbolsByFile map[string][]SymbolEntry,
) ([]CallEdge, bool) {
	if cs.IsSelector {
		if cs.Qualifier != "" {
			if targetFile, ok := g.resolveQualifiedCall(callerPath, cs.Qualifier, cs.Name, symbolsByFile); ok {
				return []CallEdge{{
					CallerFile:   callerPath,
					CallerSymbol: callerSymbol,
					CalleeFile:   targetFile,
					CalleeSymbol: cs.Name,
					Line:         cs.Line,
				}}, true
			}
			// Never fall back to same-file symbols when a qualifier explicitly targets an imported package.
			if g.qualTargetsByFile[callerPath][cs.Qualifier] != nil {
				return nil, false
			}
		}
		if sameFileSyms[cs.Name] {
			return []CallEdge{{
				CallerFile:   callerPath,
				CallerSymbol: callerSymbol,
				CalleeFile:   callerPath,
				CalleeSymbol: cs.Name,
				Line:         cs.Line,
			}}, true
		}
		return nil, false
	}

	if sameFileSyms[cs.Name] {
		return []CallEdge{{
			CallerFile:   callerPath,
			CallerSymbol: callerSymbol,
			CalleeFile:   callerPath,
			CalleeSymbol: cs.Name,
			Line:         cs.Line,
		}}, true
	}
	if targetFile, ok := g.resolveSamePkgOrDotCall(callerPath, cs.Name, symbolsByFile); ok {
		return []CallEdge{{
			CallerFile:   callerPath,
			CallerSymbol: callerSymbol,
			CalleeFile:   targetFile,
			CalleeSymbol: cs.Name,
			Line:         cs.Line,
		}}, true
	}
	return nil, false
}

func (g *goPkgIndex) resolveQualifiedCall(callerPath, qual, symName string, symbolsByFile map[string][]SymbolEntry) (string, bool) {
	qualMap := g.qualTargetsByFile[callerPath]
	if qualMap == nil {
		return "", false
	}
	targetFiles := qualMap[qual]
	if len(targetFiles) == 0 {
		return "", false
	}
	var matches []string
	for _, tf := range targetFiles {
		if tf == callerPath {
			continue
		}
		for _, ts := range symbolsByFile[tf] {
			if ts.Name == symName && ts.Exported && !g.isReceiverMethod(tf, ts) {
				matches = append(matches, tf)
				break
			}
		}
	}
	if len(matches) == 0 {
		return "", false
	}
	if len(matches) == 1 {
		return matches[0], true
	}
	return PickDeterministicCandidate(matches, callerPath), true
}

func (g *goPkgIndex) resolveSamePkgOrDotCall(callerPath, symName string, symbolsByFile map[string][]SymbolEntry) (string, bool) {
	dir := path.Dir(callerPath)
	var samePkgMatches []string
	for _, tf := range g.filesByDir[dir] {
		if tf == callerPath {
			continue
		}
		for _, ts := range symbolsByFile[tf] {
			if ts.Name == symName && !g.isReceiverMethod(tf, ts) {
				samePkgMatches = append(samePkgMatches, tf)
				break
			}
		}
	}
	if len(samePkgMatches) == 1 {
		return samePkgMatches[0], true
	}
	if len(samePkgMatches) > 1 {
		return PickDeterministicCandidate(samePkgMatches, callerPath), true
	}

	var dotMatches []string
	for _, targetFiles := range g.dotTargetsByFile[callerPath] {
		for _, tf := range targetFiles {
			if tf == callerPath {
				continue
			}
			for _, ts := range symbolsByFile[tf] {
				if ts.Name == symName && ts.Exported && !g.isReceiverMethod(tf, ts) {
					dotMatches = append(dotMatches, tf)
					break
				}
			}
		}
	}
	if len(dotMatches) == 1 {
		return dotMatches[0], true
	}
	if len(dotMatches) > 1 {
		return PickDeterministicCandidate(dotMatches, callerPath), true
	}
	return "", false
}

func (g *goPkgIndex) isReceiverMethod(filePath string, ts SymbolEntry) bool {
	if ts.Kind != "function" {
		return false
	}
	return g.methodLinesByFile[filePath][ts.StartLine]
}

func hasCallableSymbol(syms []SymbolEntry, name string) bool {
	for _, s := range syms {
		if s.Kind == "function" && s.Name == name {
			return true
		}
	}
	return false
}

func resolveQualifiedImportTarget(
	currentPath, qual string,
	bindings, modTargets map[string]string,
	resolveImport func(string, string) string,
) string {
	if qual == "" {
		return ""
	}
	if tf := bindings[qual]; tf != "" {
		return tf
	}
	if tf := modTargets[qual]; tf != "" {
		return tf
	}
	if strings.Contains(qual, "::") {
		if tf := resolveImport(qual, currentPath); tf != "" {
			return tf
		}
		lastSeg := qual[strings.LastIndex(qual, "::")+2:]
		if tf := bindings[lastSeg]; tf != "" {
			return tf
		}
		if tf := modTargets[lastSeg]; tf != "" {
			return tf
		}
	}
	return ""
}
