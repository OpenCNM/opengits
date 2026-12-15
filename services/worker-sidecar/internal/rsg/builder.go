package rsg

import (
	"context"
	"math"
	"path"
	"runtime"
	"sort"
	"strings"
	"sync"
	"unicode/utf8"
)

func boundedSourcePrefix(content string, maxBytes int) string {
	if maxBytes <= 0 || len(content) <= maxBytes {
		return content
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(content[cut]) {
		cut--
	}
	if cut <= 0 {
		return ""
	}
	if idx := strings.LastIndexByte(content[:cut], '\n'); idx > 0 {
		cut = idx + 1
	}
	return content[:cut]
}

// Round-robin parse budget across top-level directories, subdividing monorepo workspaces by crate/package dir.
func selectParseBudgetPaths(sortedPaths []string, d *LanguageDefinitions, budget int) map[string]bool {
	parseable := make([]string, 0, len(sortedPaths))
	topCounts := make(map[string]int)
	for _, p := range sortedPaths {
		if d.DetectLanguage(p) == nil {
			continue
		}
		parseable = append(parseable, p)
		top := p
		if i := strings.IndexByte(p, '/'); i >= 0 {
			top = p[:i]
		}
		topCounts[top]++
	}

	subdivideThreshold := budget / 2
	if subdivideThreshold < 1 {
		subdivideThreshold = 1
	}

	byBucket := make(map[string][]string)
	var order []string
	for _, p := range parseable {
		parts := strings.SplitN(p, "/", 3)
		bucket := parts[0]
		if len(parts) >= 2 && topCounts[parts[0]] > subdivideThreshold {
			bucket = parts[0] + "/" + parts[1]
		}
		if _, ok := byBucket[bucket]; !ok {
			order = append(order, bucket)
		}
		byBucket[bucket] = append(byBucket[bucket], p)
	}
	selected := make(map[string]bool, budget)
	for idx := 0; len(selected) < budget; idx++ {
		progressed := false
		for _, bucket := range order {
			list := byBucket[bucket]
			if idx < len(list) {
				selected[list[idx]] = true
				progressed = true
				if len(selected) >= budget {
					return selected
				}
			}
		}
		if !progressed {
			return selected
		}
	}
	return selected
}

func selectParseBudget(sortedFiles []SourceFileInput, d *LanguageDefinitions, budget int, maxBytes int) map[string]bool {
	paths := make([]string, len(sortedFiles))
	for i, f := range sortedFiles {
		paths[i] = f.Path
	}
	return selectParseBudgetPaths(paths, d, budget)
}

func (d *LanguageDefinitions) BuildSemanticGraph(files []SourceFileInput) (*RepositorySemanticGraph, error) {
	g, _, err := d.buildSemanticGraphCollecting(context.Background(), files)
	return g, err
}

func (d *LanguageDefinitions) buildSemanticGraphCollecting(ctx context.Context, files []SourceFileInput) (*RepositorySemanticGraph, []extractionSnapshot, error) {
	var cargoFiles []SourceFileInput
	var goModFiles []SourceFileInput
	sortedFiles := make([]SourceFileInput, 0, len(files))
	for _, f := range files {
		base := path.Base(strings.ReplaceAll(f.Path, "\\", "/"))
		if base == "Cargo.toml" {
			cargoFiles = append(cargoFiles, f)
			continue
		}
		if base == "go.mod" {
			goModFiles = append(goModFiles, f)
			continue
		}
		sortedFiles = append(sortedFiles, f)
	}
	sort.Slice(sortedFiles, func(i, j int) bool {
		return sortedFiles[i].Path < sortedFiles[j].Path
	})

	maxParse := d.Config.MaxParseFiles
	if maxParse <= 0 {
		maxParse = 3000
	}

	filePathSet := make(map[string]bool, len(sortedFiles))
	allPaths := make([]string, len(sortedFiles))
	var composerFiles []SourceFileInput
	var tsConfigFiles []SourceFileInput

	for i, f := range sortedFiles {
		filePathSet[f.Path] = true
		allPaths[i] = f.Path
		lowerPath := strings.ToLower(f.Path)
		if strings.HasSuffix(lowerPath, "composer.json") {
			composerFiles = append(composerFiles, f)
		}
		if isTsConfigPath(f.Path) {
			tsConfigFiles = append(tsConfigFiles, f)
		}
	}

	psr4Aliases := ParsePsr4Aliases(composerFiles)
	tsIndex := BuildTsConfigIndex(tsConfigFiles)
	tsAliases := ParseTsConfigAliases(tsConfigFiles)
	cargoIdx := ParseCargoWorkspaces(cargoFiles)

	basenameIdx := BuildBasenameIndex(allPaths)

	type fileInfo struct {
		path    string
		lang    string
		imports []string
		isTest  bool
		skipped bool
		ast     *FileAstExtraction
	}

	maxBytes := d.Config.MaxParseFileBytes
	if maxBytes <= 0 {
		maxBytes = 1024 * 1024
	}

	parseEligible := selectParseBudget(sortedFiles, d, maxParse, maxBytes)

	fileInfos := make([]fileInfo, len(sortedFiles))
	snaps := make([]*extractionSnapshot, len(sortedFiles))
	var parseIndices []int
	for i, f := range sortedFiles {
		lang := d.DetectLanguage(f.Path)
		langName := "unknown"
		if lang != nil {
			langName = lang.Name
		}
		isTest := d.IsTestFile(f.Path)
		if !parseEligible[f.Path] {
			fileInfos[i] = fileInfo{
				path:    f.Path,
				lang:    langName,
				skipped: true,
				isTest:  isTest,
			}
			continue
		}
		fileInfos[i] = fileInfo{
			path:   f.Path,
			lang:   langName,
			isTest: isTest,
		}
		parseIndices = append(parseIndices, i)
	}

	if len(parseIndices) > 0 {
		workers := min(runtime.GOMAXPROCS(0), 4)
		if workers < 1 {
			workers = 1
		}
		if workers > len(parseIndices) {
			workers = len(parseIndices)
		}

		jobsCh := make(chan int, len(parseIndices))
		for _, idx := range parseIndices {
			jobsCh <- idx
		}
		close(jobsCh)

		var wg sync.WaitGroup
		for w := 0; w < workers; w++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for i := range jobsCh {
					if ctx != nil && ctx.Err() != nil {
						return
					}
					f := sortedFiles[i]
					parseContent := boundedSourcePrefix(f.Content, maxBytes)
					snapSha := f.Sha
					// Never alias truncated prefixes under full-file f.Sha in the global AST cache.
					if snapSha == "" || len(parseContent) != len(f.Content) {
						snapSha = ComputeContentSha(parseContent)
					}
					ast := d.ExtractFileAstWithSha(parseContent, f.Path, snapSha)
					fileInfos[i].imports = ast.RawImports
					fileInfos[i].ast = ast

					snaps[i] = &extractionSnapshot{
						Key:        MakeAstCacheKey(snapSha, fileInfos[i].lang),
						Extraction: ast,
					}
				}
			}()
		}
		wg.Wait()
		if ctx != nil {
			if err := ctx.Err(); err != nil {
				return nil, nil, err
			}
		}
	}

	bundleSnapshots := make([]extractionSnapshot, 0, len(parseIndices))
	for _, i := range parseIndices {
		if snaps[i] != nil {
			bundleSnapshots = append(bundleSnapshots, *snaps[i])
		}
	}

	symbolsByFile := make(map[string][]SymbolEntry, len(allPaths))
	traitMethodLinesByFile := make(map[string]map[int]bool)
	goFileInfos := make([]goFileMeta, 0)
	for _, fi := range fileInfos {
		if fi.ast != nil && len(fi.ast.Symbols) > 0 {
			symbolsByFile[fi.path] = fi.ast.Symbols
		}
		if fi.ast != nil && len(fi.ast.TraitMethodLines) > 0 {
			tl := make(map[int]bool, len(fi.ast.TraitMethodLines))
			for _, ln := range fi.ast.TraitMethodLines {
				tl[ln] = true
			}
			traitMethodLinesByFile[fi.path] = tl
		}
		if fi.lang != "go" {
			continue
		}
		meta := goFileMeta{
			path:   fi.path,
			isTest: fi.isTest,
		}
		if fi.ast != nil {
			meta.pkgName = fi.ast.PackageName
			meta.imports = fi.ast.Imports
			if len(fi.ast.MethodLines) > 0 {
				meta.methodLines = make(map[int]bool, len(fi.ast.MethodLines))
				for _, ln := range fi.ast.MethodLines {
					meta.methodLines[ln] = true
				}
			}
		}
		goFileInfos = append(goFileInfos, meta)
	}

	// Build goPkgIdx before file-level Edges & ComputePageRank so intra-repo Go package imports produce real file edges.
	goPkgIdx := buildGoPkgIndex(goModFiles, goFileInfos, d.Config.ExcludeTestsFromEdges)

	// Memoize pure import resolution across edge-building and binding passes to avoid repeated O(files) suffix scans.
	resolveMemo := make(map[string]string)
	resolveImport := func(importStr, currentPath string) string {
		key := importStr + "\x00" + currentPath
		if t, ok := resolveMemo[key]; ok {
			return t
		}
		t := d.resolveImportTargetWithContext(importStr, currentPath, filePathSet, importResolutionContext{
			basenameIdx: basenameIdx,
			cargoIdx:    cargoIdx,
			goIdx:       goPkgIdx,
			psr4Aliases: psr4Aliases,
			tsIndex:     tsIndex,
			tsAliases:   tsAliases,
		})
		resolveMemo[key] = t
		return t
	}

	adjacencyMap := make(map[string][]string, len(allPaths))
	reverseAdjacencyMap := make(map[string][]string, len(allPaths))
	for _, p := range allPaths {
		adjacencyMap[p] = nil
		reverseAdjacencyMap[p] = nil
	}

	var edges []SemanticGraphEdge
	droppedTestEdges := 0
	unresolvedImportCount := 0

	for _, fi := range fileInfos {
		if d.Config.ExcludeTestsFromEdges && fi.isTest {
			droppedTestEdges += len(fi.imports)
			if fi.ast != nil {
				droppedTestEdges += len(fi.ast.ModDecls)
			}
			continue
		}

		resolvedTargetSet := make(map[string]bool)
		if fi.lang == "go" && fi.ast != nil && len(fi.ast.Imports) > 0 {
			for _, imp := range fi.ast.Imports {
				if imp.Module == "" {
					continue
				}
				if strings.HasPrefix(imp.Module, ".") {
					target := resolveImport(imp.Module, fi.path)
					if target != "" && target != fi.path {
						resolvedTargetSet[target] = true
					} else if target == "" {
						unresolvedImportCount++
					}
					continue
				}
				targets := goPkgIdx.resolveGoImportTargetsForEdges(fi.path, imp, fi.ast.CallSites, symbolsByFile)
				if len(targets) > 0 {
					for _, t := range targets {
						if t != "" && t != fi.path {
							resolvedTargetSet[t] = true
						}
					}
				} else {
					unresolvedImportCount++
				}
			}
		} else {
			for _, rawImp := range fi.imports {
				target := resolveImport(rawImp, fi.path)
				if target != "" && target != fi.path {
					resolvedTargetSet[target] = true
				} else if target == "" {
					unresolvedImportCount++
				}
			}
		}
		if fi.ast != nil && fi.lang == "rust" {
			for _, modName := range fi.ast.ModDecls {
				if target := ResolveRustModDecl(modName, fi.path, filePathSet); target != "" && target != fi.path {
					resolvedTargetSet[target] = true
				}
			}
		}

		targets := make([]string, 0, len(resolvedTargetSet))
		for t := range resolvedTargetSet {
			targets = append(targets, t)
		}
		sort.Strings(targets)

		adjacencyMap[fi.path] = targets
		for _, t := range targets {
			reverseAdjacencyMap[t] = append(reverseAdjacencyMap[t], fi.path)
			edges = append(edges, SemanticGraphEdge{Source: fi.path, Target: t})
		}
	}

	damping := d.Config.DampingFactor
	if damping == 0 {
		damping = 0.85
	}
	iters := d.Config.PagerankIterations
	if iters <= 0 {
		iters = 30
	}
	pageRankMap := ComputePageRank(allPaths, adjacencyMap, damping, iters)

	coreQuantile := d.Config.CoreContractInDegreeQuantile
	if coreQuantile == 0 {
		coreQuantile = 0.75
	}
	backboneQuantile := d.Config.BackbonePageRankQuantile
	if backboneQuantile == 0 {
		backboneQuantile = 0.70
	}
	coreContractThreshold, backboneThreshold := ComputeThresholds(
		allPaths,
		reverseAdjacencyMap,
		pageRankMap,
		coreQuantile,
		backboneQuantile,
	)

	importedBindings := make(map[string]map[string]map[string]bool)
	bindingTargetsBySource := make(map[string]map[string]string)
	bindingAliasesBySource := make(map[string]map[string]string)
	moduleTargetsBySource := make(map[string]map[string]string)

	for _, fi := range fileInfos {
		if fi.ast == nil {
			continue
		}
		if d.Config.ExcludeTestsFromEdges && fi.isTest {
			continue
		}
		if fi.lang == "rust" && len(fi.ast.ModDecls) > 0 {
			for _, modName := range fi.ast.ModDecls {
				if target := ResolveRustModDecl(modName, fi.path, filePathSet); target != "" && target != fi.path {
					if moduleTargetsBySource[fi.path] == nil {
						moduleTargetsBySource[fi.path] = make(map[string]string)
					}
					moduleTargetsBySource[fi.path][modName] = target
				}
			}
		}
		if len(fi.ast.Imports) > 0 {
			for _, imp := range fi.ast.Imports {
				target := resolveImport(imp.Module, fi.path)
				if target != "" && target != fi.path {
					if bindingTargetsBySource[fi.path] == nil {
						bindingTargetsBySource[fi.path] = make(map[string]string)
					}
					if importedBindings[target] == nil {
						importedBindings[target] = make(map[string]map[string]bool)
					}
					modStem := imp.Module
					if idx := strings.LastIndex(modStem, "::"); idx >= 0 {
						modStem = modStem[idx+2:]
					} else if idx := strings.LastIndex(modStem, "/"); idx >= 0 {
						modStem = modStem[idx+1:]
					}
					if modStem != "" {
						if moduleTargetsBySource[fi.path] == nil {
							moduleTargetsBySource[fi.path] = make(map[string]string)
						}
						moduleTargetsBySource[fi.path][modStem] = target
					}
					for _, b := range imp.Bindings {
						bindingTargetsBySource[fi.path][b] = target
						if importedBindings[target][b] == nil {
							importedBindings[target][b] = make(map[string]bool)
						}
						importedBindings[target][b][fi.path] = true
					}
					for localAlias, origName := range imp.Aliases {
						bindingTargetsBySource[fi.path][localAlias] = target
						if bindingAliasesBySource[fi.path] == nil {
							bindingAliasesBySource[fi.path] = make(map[string]string)
						}
						bindingAliasesBySource[fi.path][localAlias] = origName
					}
				}
			}
		}
	}

	for _, fi := range fileInfos {
		if fi.lang != "go" || fi.ast == nil || len(fi.ast.CallSites) == 0 {
			continue
		}
		if d.Config.ExcludeTestsFromEdges && fi.isTest {
			continue
		}
		for _, cs := range fi.ast.CallSites {
			if !cs.IsSelector || cs.Qualifier == "" {
				continue
			}
			if targetFile, ok := goPkgIdx.resolveQualifiedCall(fi.path, cs.Qualifier, cs.Name, symbolsByFile); ok {
				if importedBindings[targetFile] == nil {
					importedBindings[targetFile] = make(map[string]map[string]bool)
				}
				if importedBindings[targetFile][cs.Name] == nil {
					importedBindings[targetFile][cs.Name] = make(map[string]bool)
				}
				importedBindings[targetFile][cs.Name][fi.path] = true
			}
		}
	}

	var callEdges []CallEdge
	unresolvedCallSites := 0
	for _, fi := range fileInfos {
		if fi.ast == nil || len(fi.ast.CallSites) == 0 {
			continue
		}
		if d.Config.ExcludeTestsFromEdges && fi.isTest {
			continue
		}
		fileSyms := symbolsByFile[fi.path]
		var funcs []SymbolEntry
		sameFileFuncs := make(map[string]bool)
		sameFileTypes := make(map[string]bool)
		for _, s := range fileSyms {
			if s.Kind == "function" {
				funcs = append(funcs, s)
				sameFileFuncs[s.Name] = true
			} else {
				sameFileTypes[s.Name] = true
			}
		}

		for _, cs := range fi.ast.CallSites {
			var callerFunc *SymbolEntry
			for _, fn := range funcs {
				if fn.StartLine <= cs.Line && cs.Line <= fn.EndLine {
					if callerFunc == nil || fn.StartLine > callerFunc.StartLine {
						f := fn
						callerFunc = &f
					}
				}
			}
			if callerFunc == nil {
				continue
			}

			if callerFunc.Name == cs.Name && cs.Line == callerFunc.StartLine {
				continue
			}

			if fi.lang == "go" {
				if resolvedEdges, ok := goPkgIdx.resolveGoCallEdges(fi.path, callerFunc.Name, cs, sameFileFuncs, symbolsByFile); ok {
					callEdges = append(callEdges, resolvedEdges...)
					continue
				}
				unresolvedCallSites++
				continue
			}

			if !cs.IsSelector {
				if targetFile := bindingTargetsBySource[fi.path][cs.Name]; targetFile != "" {
					calleeName := cs.Name
					if orig := bindingAliasesBySource[fi.path][cs.Name]; orig != "" && orig != "*" {
						calleeName = orig
					}
					if hasCallableSymbol(symbolsByFile[targetFile], calleeName) {
						callEdges = append(callEdges, CallEdge{
							CallerFile:   fi.path,
							CallerSymbol: callerFunc.Name,
							CalleeFile:   targetFile,
							CalleeSymbol: calleeName,
							Line:         cs.Line,
						})
						continue
					}
				}
				if sameFileFuncs[cs.Name] {
					callEdges = append(callEdges, CallEdge{
						CallerFile:   fi.path,
						CallerSymbol: callerFunc.Name,
						CalleeFile:   fi.path,
						CalleeSymbol: cs.Name,
						Line:         cs.Line,
					})
					continue
				}
				unresolvedCallSites++
				continue
			}

			// Enforce qualifier ownership on selector calls across all languages so prelude/trait methods
			// like Default::default(), Other::from_str(), s.as_str(), or v.is_empty() never create false edges.
			qual := cs.Qualifier
			if qual == "" {
				unresolvedCallSites++
				continue
			}
			if qual == "self" || qual == "Self" || qual == "this" || sameFileTypes[qual] {
				if sameFileFuncs[cs.Name] {
					callEdges = append(callEdges, CallEdge{
						CallerFile:   fi.path,
						CallerSymbol: callerFunc.Name,
						CalleeFile:   fi.path,
						CalleeSymbol: cs.Name,
						Line:         cs.Line,
					})
					continue
				}
				unresolvedCallSites++
				continue
			}

			if targetFile := resolveQualifiedImportTarget(fi.path, qual, bindingTargetsBySource[fi.path], moduleTargetsBySource[fi.path], resolveImport); targetFile != "" && targetFile != fi.path {
				calleeName := cs.Name
				if orig := bindingAliasesBySource[fi.path][cs.Name]; orig != "" && orig != "*" {
					calleeName = orig
				}
				if hasCallableSymbol(symbolsByFile[targetFile], calleeName) {
					callEdges = append(callEdges, CallEdge{
						CallerFile:   fi.path,
						CallerSymbol: callerFunc.Name,
						CalleeFile:   targetFile,
						CalleeSymbol: calleeName,
						Line:         cs.Line,
					})
					continue
				}
			}
			unresolvedCallSites++
		}
	}

	symbolDefiners := make(map[string][]string)
	for p, syms := range symbolsByFile {
		for _, s := range syms {
			if s.Kind == "type" && s.Exported {
				symbolDefiners[s.Name] = append(symbolDefiners[s.Name], p)
			}
		}
	}
	var softEdges []SoftGraphEdge
	softRefHitByTarget := make(map[string]map[string]map[string]bool)
	ambiguousSoftRefs := 0
	seenSoftPairs := make(map[string]bool)
	for _, fi := range fileInfos {
		if fi.ast == nil || len(fi.ast.ReferencedConstants) == 0 {
			continue
		}
		if d.Config.ExcludeTestsFromEdges && fi.isTest {
			continue
		}
		ownNames := make(map[string]bool)
		for _, s := range symbolsByFile[fi.path] {
			ownNames[s.Name] = true
		}
		for _, constant := range fi.ast.ReferencedConstants {
			if ownNames[constant] {
				continue
			}
			candidates := symbolDefiners[constant]
			var filtered []string
			for _, cand := range candidates {
				if cand != fi.path {
					filtered = append(filtered, cand)
				}
			}
			if len(filtered) == 0 {
				continue
			}
			if len(filtered) > 1 {
				ambiguousSoftRefs++
				continue
			}
			targetPath := filtered[0]
			pairKey := fi.path + "->" + targetPath + ":" + constant
			if !seenSoftPairs[pairKey] {
				seenSoftPairs[pairKey] = true
				softEdges = append(softEdges, SoftGraphEdge{
					Source: fi.path,
					Target: targetPath,
					Kind:   "symbol_reference",
				})
				if softRefHitByTarget[targetPath] == nil {
					softRefHitByTarget[targetPath] = make(map[string]map[string]bool)
				}
				if softRefHitByTarget[targetPath][constant] == nil {
					softRefHitByTarget[targetPath][constant] = make(map[string]bool)
				}
				softRefHitByTarget[targetPath][constant][fi.path] = true
			}
		}
	}

	goldenRatio := d.Config.GoldenSymbolRatio
	if goldenRatio <= 0 {
		goldenRatio = 0.15
	}
	minImporters := d.Config.GoldenSymbolMinImporters
	if minImporters <= 0 {
		minImporters = 2
	}

	type goldenCandidate struct {
		targetFile string
		name       string
		kind       string
		score      float64
		importers  int
	}
	var candidates []goldenCandidate
	for targetFile, symMap := range importedBindings {
		targetSyms := symbolsByFile[targetFile]
		symDefMap := make(map[string]SymbolEntry, len(targetSyms))
		for _, s := range targetSyms {
			symDefMap[s.Name] = s
		}
		for symName, importersSet := range symMap {
			symDef, ok := symDefMap[symName]
			if !ok {
				continue
			}
			if len(importersSet) < minImporters {
				continue
			}
			score := 0.0
			for imp := range importersSet {
				score += pageRankMap[imp]
			}
			candidates = append(candidates, goldenCandidate{
				targetFile: targetFile,
				name:       symName,
				kind:       symDef.Kind,
				score:      score,
				importers:  len(importersSet),
			})
		}
	}

	// When explicit multi-file import bindings are absent or sparse, supplement from resolved
	// cross-file CallEdges, SoftEdges, and single-importer bindings weighted by caller PageRank.
	if len(candidates) == 0 {
		supportersByTarget := make(map[string]map[string]bool)
		addSupporter := func(file, sym, caller string) {
			if file == "" || sym == "" || caller == "" || file == caller {
				return
			}
			key := file + "::" + sym
			if supportersByTarget[key] == nil {
				supportersByTarget[key] = make(map[string]bool)
			}
			supportersByTarget[key][caller] = true
		}
		for _, ce := range callEdges {
			if ce.CallerFile != ce.CalleeFile {
				addSupporter(ce.CalleeFile, ce.CalleeSymbol, ce.CallerFile)
			}
		}
		for targetFile, symMap := range importedBindings {
			for symName, importersSet := range symMap {
				for imp := range importersSet {
					addSupporter(targetFile, symName, imp)
				}
			}
		}
		for targetFile, symMap := range softRefHitByTarget {
			for symName, refs := range symMap {
				for ref := range refs {
					addSupporter(targetFile, symName, ref)
				}
			}
		}

		for targetKey, supSet := range supportersByTarget {
			idx := strings.Index(targetKey, "::")
			if idx <= 0 {
				continue
			}
			targetFile := targetKey[:idx]
			symName := targetKey[idx+2:]
			var symDef *SymbolEntry
			for i := range symbolsByFile[targetFile] {
				if symbolsByFile[targetFile][i].Name == symName {
					symDef = &symbolsByFile[targetFile][i]
					break
				}
			}
			if symDef == nil {
				continue
			}
			// Skip AST-marked trait-impl boilerplate in sparse GoldenSymbols supplement when non-trait domain symbols exist.
			if traitMethodLinesByFile[targetFile][symDef.StartLine] && len(supportersByTarget) > 1 {
				continue
			}
			score := pageRankMap[targetFile] * 0.5
			for sup := range supSet {
				score += pageRankMap[sup]
			}
			candidates = append(candidates, goldenCandidate{
				targetFile: targetFile,
				name:       symName,
				kind:       symDef.Kind,
				score:      score,
				importers:  len(supSet),
			})
		}
	}

	sort.Slice(candidates, func(i, j int) bool {
		if candidates[i].score != candidates[j].score {
			return candidates[i].score > candidates[j].score
		}
		if candidates[i].targetFile != candidates[j].targetFile {
			return candidates[i].targetFile < candidates[j].targetFile
		}
		return candidates[i].name < candidates[j].name
	})

	keep := int(math.Ceil(float64(len(candidates)) * goldenRatio))
	if keep < 1 && len(candidates) > 0 {
		keep = 1
	}

	goldenSet := make(map[string]bool)
	var goldenSymbols []GoldenSymbol
	for i := 0; i < keep && i < len(candidates); i++ {
		c := candidates[i]
		goldenSet[c.targetFile+"::"+c.name] = true
		goldenSymbols = append(goldenSymbols, GoldenSymbol{
			File:      c.targetFile,
			Name:      c.name,
			Kind:      c.kind,
			Score:     c.score,
			Importers: c.importers,
		})
	}

	for path, syms := range symbolsByFile {
		decorated := make([]SymbolEntry, len(syms))
		for idx, s := range syms {
			key := path + "::" + s.Name
			if goldenSet[key] {
				importersCount := len(importedBindings[path][s.Name])
				s.Golden = true
				s.Importers = importersCount
			}
			decorated[idx] = s
		}
		symbolsByFile[path] = decorated
	}

	nodesRecord := make(map[string]*SemanticGraphNode, len(allPaths))
	nodeList := make([]*SemanticGraphNode, 0, len(allPaths))
	var entryPoints []string
	var coreContractNodes []string
	var pipelineNodes []string
	var backboneNodes []string

	registryFallbackFiles := 0
	skippedFiles := 0
	astParsedFiles := 0

	for i, p := range allPaths {
		fi := fileInfos[i]
		inDeg := len(reverseAdjacencyMap[p])
		outDeg := len(adjacencyMap[p])
		prScore := pageRankMap[p]

		isIsolatedEntry := d.IsIsolatedNamedEntry(p)
		role, isEntryPoint, isBackbone := ClassifyNodeRole(
			p, inDeg, outDeg, prScore,
			coreContractThreshold, backboneThreshold, isIsolatedEntry,
		)

		if isEntryPoint {
			entryPoints = append(entryPoints, p)
		}
		if role == RoleCoreContract {
			coreContractNodes = append(coreContractNodes, p)
		} else if role == RolePipelineFlow {
			pipelineNodes = append(pipelineNodes, p)
		}
		if isBackbone {
			backboneNodes = append(backboneNodes, p)
		}

		imports := adjacencyMap[p]
		if imports == nil {
			imports = []string{}
		}
		importedBy := reverseAdjacencyMap[p]
		if importedBy == nil {
			importedBy = []string{}
		}

		nodeSyms := symbolsByFile[p]
		if nodeSyms == nil {
			nodeSyms = []SymbolEntry{}
		}

		node := &SemanticGraphNode{
			Path:         p,
			Language:     fi.lang,
			InDegree:     inDeg,
			OutDegree:    outDeg,
			PageRank:     prScore,
			Role:         role,
			ImportedBy:   importedBy,
			Imports:      imports,
			IsBackbone:   isBackbone,
			IsEntryPoint: isEntryPoint,
			Symbols:      nodeSyms,
		}
		nodesRecord[p] = node
		nodeList = append(nodeList, node)

		if fi.skipped {
			skippedFiles++
		} else {
			astParsedFiles++
		}
	}

	if goldenSymbols == nil {
		goldenSymbols = []GoldenSymbol{}
	}
	if callEdges == nil {
		callEdges = []CallEdge{}
	}
	if softEdges == nil {
		softEdges = []SoftGraphEdge{}
	}

	return &RepositorySemanticGraph{
		Nodes:             nodesRecord,
		NodeList:          nodeList,
		Edges:             edges,
		SoftEdges:         softEdges,
		GoldenSymbols:     goldenSymbols,
		CallEdges:         callEdges,
		EntryPoints:       entryPoints,
		BackboneNodes:     backboneNodes,
		CoreContractNodes: coreContractNodes,
		PipelineNodes:     pipelineNodes,
		SymbolsByFile:     symbolsByFile,
		Meta: SemanticGraphMeta{
			TotalFiles:                  len(allPaths),
			ASTParsedFiles:              astParsedFiles,
			RegistryFallbackFiles:       registryFallbackFiles,
			SkippedFiles:                skippedFiles,
			DroppedTestEdges:            droppedTestEdges,
			UnresolvedImportCount:       unresolvedImportCount,
			SoftEdgeCount:               len(softEdges),
			AmbiguousSoftReferenceCount: ambiguousSoftRefs,
			UnresolvedCallSiteCount:     unresolvedCallSites,
			GrammarsUsed:                []string{},
		},
	}, bundleSnapshots, nil
}
