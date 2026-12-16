package pipelineb

import (
	"context"
	"fmt"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/opengits/worker-sidecar/internal/cognitive"
)

func planDegenerate(plan []PlanChapter, root *RepoTreeNode, thematic bool) bool {
	if thematic {
		if len(plan) == 0 {
			return true
		}
		codeBearing := repoIsCodeBearing(root)
		for idx, ch := range plan {
			if !chapterHasResolvableTarget(ch, root) {
				return true
			}
			if _, _, broad := findBroadThematicTarget(ch, root); broad {
				return true
			}
			if !chapterMeetsThematicEvidence(idx, ch, root, codeBearing) {
				return true
			}
		}
		if codeBearing && thematicPlanMissesAllPackageHubs(plan, root) != nil {
			return true
		}
		return false
	}
	if root.FileCount <= 3 {
		return len(plan) < 2
	}
	if len(plan) < 3 {
		return true
	}
	rootName := root.Name
	distinct := map[string]bool{}
	rootHits := 0
	for _, ch := range plan {
		for _, tp := range ch.TargetPaths {
			if tp == rootName || tp == "." {
				rootHits++
			} else if sub := findSubtree(root, tp); sub != nil && sub != root {
				distinct[sub.Path] = true
			}
		}
	}
	if rootHits > len(plan)/2 {
		return true
	}
	minDistinct := max(1, min(len(root.Children), 3))
	return len(distinct) < minDistinct
}

func normalizeTargetPath(rootName, path string) string {
	p := strings.TrimSpace(path)
	p = strings.Trim(p, "`")
	p = strings.TrimSpace(p)
	for len(p) > 0 && (strings.HasPrefix(p, "./") || strings.HasPrefix(p, "/")) {
		p = strings.TrimPrefix(p, "./")
		p = strings.TrimPrefix(p, "/")
	}
	if rootName != "" && p != rootName {
		p = strings.TrimPrefix(p, rootName+"/")
	}
	return p
}

func normalizePlanPaths(plan []PlanChapter, root *RepoTreeNode) {
	for i := range plan {
		for j, tp := range plan[i].TargetPaths {
			plan[i].TargetPaths[j] = normalizeTargetPath(root.Name, tp)
		}
		for j, ff := range plan[i].FocusFiles {
			plan[i].FocusFiles[j] = cleanFocusFileToken(root, ff)
		}
	}
}

func cleanFocusFileToken(root *RepoTreeNode, raw string) string {
	p := strings.TrimSpace(raw)
	p = strings.Trim(p, "`\"'")
	p = strings.TrimSpace(p)
	if i := strings.IndexByte(p, '#'); i >= 0 {
		p = strings.TrimSpace(p[:i])
	}
	p = filepath.ToSlash(p)
	for len(p) > 0 && (strings.HasPrefix(p, "./") || strings.HasPrefix(p, "/")) {
		p = strings.TrimPrefix(p, "./")
		p = strings.TrimPrefix(p, "/")
	}
	p = strings.TrimRight(p, "/")
	if root != nil && root.Path == "" && root.Name != "" && p != root.Name {
		p = strings.TrimPrefix(p, root.Name+"/")
	}
	return p
}

func normalizeFocusFile(rootName, p string) string {
	p = normalizeTargetPath(rootName, p)
	if i := strings.IndexByte(p, '#'); i >= 0 {
		p = strings.TrimSpace(p[:i])
	}
	return p
}

func isDirectorySubtreeMatch(sub, root *RepoTreeNode) bool {
	if sub == nil || sub == root {
		return false
	}
	if len(sub.Children) > 0 || len(sub.Files) > 1 {
		return true
	}
	return len(sub.Files) == 1 && sub.Files[0].Path != sub.Path
}

func lookupLeafFilePath(root *RepoTreeNode, leaves []FileMap, leafIdx map[string]*FileMap, clean string) string {
	if clean == "" {
		return ""
	}
	if _, ok := leafIdx[clean]; ok {
		return clean
	}
	if root != nil && root.Path != "" && !strings.HasPrefix(clean, root.Path+"/") {
		withScope := root.Path + "/" + clean
		if _, ok := leafIdx[withScope]; ok {
			return withScope
		}
	}
	if root != nil && root.Path != "" {
		if slash := strings.IndexByte(clean, '/'); slash > 0 {
			tail := clean[slash+1:]
			if strings.HasPrefix(tail, root.Path+"/") {
				if _, ok := leafIdx[tail]; ok {
					return tail
				}
			}
		}
	}
	if root != nil && root.Name != "" {
		stripped := strings.TrimPrefix(clean, root.Name+"/")
		if stripped != clean {
			if _, ok := leafIdx[stripped]; ok {
				return stripped
			}
		}
	}
	if strings.Contains(clean, "/") {
		var suffixMatch string
		count := 0
		for _, f := range leaves {
			if strings.HasSuffix(f.Path, "/"+clean) {
				suffixMatch = f.Path
				count++
				if count > 1 {
					break
				}
			}
		}
		if count == 1 {
			return suffixMatch
		}
	}
	return ""
}

func resolveFocusTargets(root *RepoTreeNode, rawFocus []string) (validFiles []string, rescuedTargets []string) {
	if root == nil || len(rawFocus) == 0 {
		return nil, nil
	}
	leaves, leafIdx := root.leafFilesIndexed()
	leafByPath := make(map[string]FileMap, len(leaves))
	for _, lf := range leaves {
		leafByPath[lf.Path] = lf
	}
	seenFiles := make(map[string]bool, len(rawFocus))
	seenTargets := make(map[string]bool)
	var testFallbackFiles []string

	addFile := func(p string) {
		if p == "" || seenFiles[p] || len(validFiles) >= drillChapterFileCap {
			return
		}
		seenFiles[p] = true
		validFiles = append(validFiles, p)
	}

	for _, ff := range rawFocus {
		clean := cleanFocusFileToken(root, ff)
		if clean == "" {
			continue
		}

		if strings.ContainsAny(clean, "*?") {
			var matched []FileMap
			for _, f := range leaves {
				if f.IsTest || f.IsConfig {
					continue
				}
				if MatchRepoGlob(clean, f.Path) ||
					(root.Path != "" && MatchRepoGlob(root.Path+"/"+clean, f.Path)) ||
					(root.Path != "" && strings.HasPrefix(f.Path, root.Path+"/") && MatchRepoGlob(clean, strings.TrimPrefix(f.Path, root.Path+"/"))) {
					matched = append(matched, f)
				}
			}
			sort.Slice(matched, func(i, j int) bool {
				if matched[i].Hotness != matched[j].Hotness {
					return matched[i].Hotness > matched[j].Hotness
				}
				if matched[i].LOC != matched[j].LOC {
					return matched[i].LOC > matched[j].LOC
				}
				return matched[i].Path < matched[j].Path
			})
			for _, mf := range matched {
				addFile(mf.Path)
			}
			continue
		}

		if resolved := lookupLeafFilePath(root, leaves, leafIdx, clean); resolved != "" {
			// Keep unit-test files out of primary chapter file lists when production source files are present;
			// tests already feed into first-hand intentBrief invariants separately.
			if lf, ok := leafByPath[resolved]; (ok && lf.IsTest) || cognitive.IsTestFilePath(resolved) {
				if !seenFiles[resolved] {
					seenFiles[resolved] = true
					testFallbackFiles = append(testFallbackFiles, resolved)
				}
				continue
			}
			addFile(resolved)
			continue
		}

		if sub := findSubtree(root, clean); isDirectorySubtreeMatch(sub, root) {
			if !seenTargets[clean] {
				seenTargets[clean] = true
				rescuedTargets = append(rescuedTargets, clean)
			}
			continue
		}
		dirPrefix := clean
		if root.Path != "" && !strings.HasPrefix(dirPrefix, root.Path+"/") {
			dirPrefix = root.Path + "/" + clean
		}
		var dirFiles []FileMap
		for _, f := range leaves {
			if f.IsTest || f.IsConfig {
				continue
			}
			if strings.HasPrefix(f.Path, clean+"/") || strings.HasPrefix(f.Path, dirPrefix+"/") {
				dirFiles = append(dirFiles, f)
			}
		}
		if len(dirFiles) > 0 {
			for _, df := range sortFilesThematic(dirFiles) {
				addFile(df.Path)
			}
		}
	}
	if len(validFiles) == 0 && len(testFallbackFiles) > 0 {
		if len(testFallbackFiles) > drillChapterFileCap {
			testFallbackFiles = testFallbackFiles[:drillChapterFileCap]
		}
		validFiles = testFallbackFiles
	}
	return validFiles, rescuedTargets
}

func chapterHasResolvableTarget(ch PlanChapter, root *RepoTreeNode) bool {
	if root == nil {
		return false
	}
	for _, tp := range ch.TargetPaths {
		if tp == root.Name || tp == "." || findSubtree(root, tp) != nil {
			return true
		}
	}
	vf, rt := resolveFocusTargets(root, ch.FocusFiles)
	return len(vf) > 0 || len(rt) > 0
}

// extractUnicodeChapterTokens extracts language-agnostic tokens (ASCII sub-tokens and CJK/Unicode terms) from a chapter claim.
func extractUnicodeChapterTokens(ch PlanChapter) []string {
	var text strings.Builder
	text.WriteString(ch.Name)
	text.WriteByte(' ')
	text.WriteString(ch.Summary)
	if ch.ModuleTitle != "" {
		text.WriteByte(' ')
		text.WriteString(ch.ModuleTitle)
	}
	return extractUnicodeTokens(text.String())
}

// extractUnicodeTokens tokenizes mixed ASCII/CJK text into lowercased search tokens without regex.
func extractUnicodeTokens(input string) []string {
	if strings.TrimSpace(input) == "" {
		return nil
	}
	var tokens []string
	seen := make(map[string]bool)
	addTok := func(tok string) {
		tok = strings.ToLower(strings.Trim(tok, "_-./"))
		if tok == "" || seen[tok] {
			return
		}
		if len([]rune(tok)) < 2 {
			return
		}
		seen[tok] = true
		tokens = append(tokens, tok)
	}

	runes := []rune(input)
	n := len(runes)
	for i := 0; i < n; {
		r := runes[i]
		isAsciiIdent := (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-'
		if isAsciiIdent {
			start := i
			for i < n {
				c := runes[i]
				if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '-') {
					break
				}
				i++
			}
			word := strings.Trim(string(runes[start:i]), "_-")
			if len(word) >= 3 {
				addTok(word)
			}
			for _, part := range splitIdentifierParts(word) {
				if len(part) >= 3 {
					addTok(part)
				}
			}
			continue
		}
		if unicode.Is(unicode.Han, r) {
			start := i
			for i < n && unicode.Is(unicode.Han, runes[i]) {
				i++
			}
			han := runes[start:i]
			if len(han) >= 2 {
				if len(han) <= 4 {
					addTok(string(han))
				}
				for j := 0; j+1 < len(han); j++ {
					addTok(string(han[j : j+2]))
				}
			}
			continue
		}
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			start := i
			for i < n && (unicode.IsLetter(runes[i]) || unicode.IsDigit(runes[i])) && !unicode.Is(unicode.Han, runes[i]) {
				i++
			}
			word := string(runes[start:i])
			if len([]rune(word)) >= 2 {
				addTok(word)
			}
			continue
		}
		i++
	}
	return tokens
}

func fileChapterMatchScore(f FileMap, tokens []string) int {
	if len(tokens) == 0 {
		return 0
	}
	lowerPath := strings.ToLower(f.Path)
	var symBuilder strings.Builder
	for _, s := range effectiveSymbols(f) {
		symBuilder.WriteByte(' ')
		symBuilder.WriteString(strings.ToLower(s))
	}
	for _, imp := range f.Imports {
		symBuilder.WriteByte(' ')
		symBuilder.WriteString(strings.ToLower(imp))
	}
	syms := symBuilder.String()

	score := 0
	for _, tok := range tokens {
		if strings.Contains(lowerPath, tok) {
			score += 3
		}
		if syms != "" && strings.Contains(syms, tok) {
			score += 2
		}
	}
	return score
}

const (
	subtreeMapBudget   = 15 * time.Second
	subtreeMapFloor    = 5 * time.Second
	subtreeMapMaxFiles = 48
)

func partitionSubtreeWithModel(
	ctx context.Context,
	model OutlineModel,
	m *RepoMap,
	sub *RepoTreeNode,
	sortedLeaves []FileMap,
	claims []PlanChapter,
	chunkSize int,
	targetLanguage string,
) []cognitive.OutlineChapter {
	if len(claims) > 1 && len(sortedLeaves) > 0 && model != nil && ctx != nil && ctx.Err() == nil {
		if mapped := mapSubtreeClaimsWithModel(ctx, model, m, sub, sortedLeaves, claims, chunkSize, targetLanguage); len(mapped) == len(claims) {
			return mapped
		}
	}
	var callEdges []ASTCallEdge
	if m != nil {
		callEdges = m.CallEdges
	}
	return partitionSubtreeForChaptersWithBasenames(sortedLeaves, claims, chunkSize, callEdges, buildRepoBasenameCount(m, sortedLeaves))
}

func mapSubtreeClaimsWithModel(
	ctx context.Context,
	model OutlineModel,
	m *RepoMap,
	sub *RepoTreeNode,
	sortedLeaves []FileMap,
	claims []PlanChapter,
	chunkSize int,
	targetLanguage string,
) []cognitive.OutlineChapter {
	k := len(claims)
	if k <= 1 || len(sortedLeaves) == 0 || model == nil {
		return nil
	}
	if chunkSize <= 0 {
		chunkSize = drillChapterFileCap
	}
	budget := subtreeMapBudget
	if d, ok := ctx.Deadline(); ok {
		rem := time.Until(d) - outlineArmorReserve
		if rem < budget {
			budget = rem
		}
	}
	if budget < subtreeMapFloor {
		return nil
	}

	limit := min(len(sortedLeaves), subtreeMapMaxFiles)
	cands := make([]FileMap, limit)
	candSet := make(map[string]bool, limit)
	leafByPath := make(map[string]FileMap, len(sortedLeaves))
	for i := 0; i < limit; i++ {
		cands[i] = sortedLeaves[i]
		candSet[sortedLeaves[i].Path] = true
	}
	for _, f := range sortedLeaves {
		leafByPath[f.Path] = f
	}

	subName := "subtree"
	if sub != nil && sub.Name != "" {
		subName = sub.Name
	}
	repoName := subName
	if m != nil && m.RepoName != "" {
		repoName = m.RepoName + "/" + subName
	}
	var subEdges []ASTCallEdge
	if m != nil {
		for _, ce := range m.CallEdges {
			if candSet[ce.Caller] && candSet[ce.Callee] {
				subEdges = append(subEdges, ce)
			}
		}
	}
	subMap := &RepoMap{
		RepoName:  repoName,
		Files:     cands,
		Tree:      BuildRepoTree(cands, repoName),
		CallEdges: subEdges,
	}
	for _, f := range cands {
		subMap.TotalLOC += f.LOC
	}

	var sb strings.Builder
	fmt.Fprintf(&sb, "【子树多章精准映射模式】：当前代码子树有 %d 个规划章节，请严格按顺序输出恰好 %d 个章节（JSON 对象 {\"chapters\":[...]}）。", k, k)
	fmt.Fprintf(&sb, "为每一章从上方地图挑选最契合该章标题与摘要的 1~%d 个真实文件路径（不同章节尽量分配互不重叠的文件；若文件数少于章节数可用 path#Symbol）。严禁编造路径或增删章节数：\n", chunkSize)
	for i, ch := range claims {
		fmt.Fprintf(&sb, "%d. %s", i+1, ch.Name)
		if ch.Summary != "" {
			fmt.Fprintf(&sb, " — %s", ch.Summary)
		}
		sb.WriteByte('\n')
	}

	mapCtx, cancel := context.WithTimeout(ctx, budget)
	raw, err := model.Complete(mapCtx, ModelRequest{
		RepoMap:             subMap,
		TargetLanguage:      targetLanguage,
		ContinuationPrompt:  sb.String(),
		UseFlatCandidateMap: true,
	})
	cancel()
	if err != nil && raw == "" {
		return nil
	}
	parsed, _ := ParseOutlineJSON(raw)
	if len(parsed) == 0 {
		parsed = SalvageOutlineChapters(raw)
	}
	if len(parsed) != k {
		return nil
	}

	usedKeys := make(map[string]bool, limit)
	out := make([]cognitive.OutlineChapter, k)
	for ci, pch := range parsed {
		var files []cognitive.ChapterFile
		for _, cf := range pch.Files {
			clean := strings.TrimPrefix(filepath.ToSlash(strings.TrimSpace(cf.Path)), "/")
			anchor := strings.TrimSpace(cf.Anchor)
			if i := strings.IndexByte(clean, '#'); i >= 0 {
				if anchor == "" {
					anchor = strings.TrimSpace(clean[i+1:])
				}
				clean = strings.TrimSpace(clean[:i])
			}
			fm, ok := leafByPath[clean]
			if !ok {
				continue
			}
			key := fm.Path
			if anchor != "" {
				key = fm.Path + "#" + strings.ToLower(anchor)
			}
			if usedKeys[key] {
				continue
			}
			usedKeys[key] = true
			files = append(files, cognitive.ChapterFile{Path: fm.Path, Anchor: anchor})
			if len(files) >= chunkSize {
				break
			}
		}
		if len(files) == 0 {
			return nil
		}
		out[ci] = cognitive.OutlineChapter{Files: files}
	}
	return out
}

func buildSubtreeCallNeighbors(pool []FileMap, callEdges []ASTCallEdge, repoBasenameCount ...map[string]int) map[string]map[string]bool {
	inPool := make(map[string]bool, len(pool))
	var basenameCount map[string]int
	if len(repoBasenameCount) > 0 && repoBasenameCount[0] != nil {
		basenameCount = repoBasenameCount[0]
	} else {
		basenameCount = make(map[string]int, len(pool))
		for _, f := range pool {
			basenameCount[strings.ToLower(path.Base(f.Path))]++
		}
	}
	for _, f := range pool {
		inPool[f.Path] = true
	}
	adj := make(map[string]map[string]bool, len(pool))
	addEdge := func(a, b string) {
		if a == b || !inPool[a] || !inPool[b] {
			return
		}
		if adj[a] == nil {
			adj[a] = make(map[string]bool)
		}
		if adj[b] == nil {
			adj[b] = make(map[string]bool)
		}
		adj[a][b] = true
		adj[b][a] = true
	}
	for _, ce := range callEdges {
		addEdge(ce.Caller, ce.Callee)
	}
	for i := range pool {
		for j := range pool {
			if i == j {
				continue
			}
			for _, imp := range pool[i].Imports {
				if importMatchesFile(imp, pool[i].Path, pool[j].Path, basenameCount) {
					addEdge(pool[i].Path, pool[j].Path)
					break
				}
			}
		}
	}
	return adj
}

func fileSymbolTokenSet(f FileMap) map[string]bool {
	syms := effectiveSymbols(f)
	if len(syms) == 0 && len(f.Imports) == 0 {
		return nil
	}
	out := make(map[string]bool, len(syms)+len(f.Imports))
	for _, s := range syms {
		if n := strings.ToLower(strings.TrimSpace(s)); n != "" {
			out[n] = true
		}
	}
	for _, imp := range f.Imports {
		if n := strings.ToLower(strings.TrimSpace(imp)); n != "" {
			out[n] = true
		}
	}
	return out
}

func fileCohesionWithBucket(
	cand FileMap,
	candSyms map[string]bool,
	bucketFiles []FileMap,
	symSets []map[string]bool,
	callNeighbors map[string]map[string]bool,
) int {
	if len(bucketFiles) == 0 {
		return 0
	}
	best := 0
	candDir := path.Dir(cand.Path)
	for bi, bf := range bucketFiles {
		score := 0
		if callNeighbors[cand.Path][bf.Path] {
			score += 120
		}
		if candDir == path.Dir(bf.Path) {
			score += 80
		} else if d := commonDirDepth(cand.Path, bf.Path); d > 0 {
			score += d * 20
		}
		if len(candSyms) > 0 && len(symSets[bi]) > 0 {
			shared := 0
			for tok := range candSyms {
				if symSets[bi][tok] {
					shared++
				}
			}
			score += min(shared, 4) * 30
		}
		if score > best {
			best = score
		}
	}
	return best
}

// partitionSubtreeForChapters partitions a subtree claimed by multiple chapters using language-agnostic
// token overlap, directory clustering, and AST call/symbol cohesion rather than ASCII-only score slicing.
func partitionSubtreeForChapters(sortedLeaves []FileMap, claims []PlanChapter, chunkSize int, callEdges ...ASTCallEdge) []cognitive.OutlineChapter {
	return partitionSubtreeForChaptersWithBasenames(sortedLeaves, claims, chunkSize, callEdges, nil)
}

func partitionSubtreeForChaptersWithBasenames(sortedLeaves []FileMap, claims []PlanChapter, chunkSize int, callEdges []ASTCallEdge, repoBasenameCount map[string]int) []cognitive.OutlineChapter {
	k := len(claims)
	if k <= 1 || len(sortedLeaves) == 0 {
		return chunkFilesIntoOutlineChapters(sortedLeaves, chunkSize)
	}
	if chunkSize <= 0 {
		chunkSize = drillChapterFileCap
	}

	primaryPool := make([]FileMap, 0, len(sortedLeaves))
	for _, f := range sortedLeaves {
		if !f.IsTest && !f.IsConfig {
			primaryPool = append(primaryPool, f)
		}
	}
	if len(primaryPool) == 0 {
		primaryPool = sortedLeaves
	}

	tokensByClaim := make([][]string, k)
	for i, ch := range claims {
		tokensByClaim[i] = extractUnicodeChapterTokens(ch)
	}

	callNeighbors := buildSubtreeCallNeighbors(primaryPool, callEdges, repoBasenameCount)
	poolSymSets := make([]map[string]bool, len(primaryPool))
	for i, f := range primaryPool {
		poolSymSets[i] = fileSymbolTokenSet(f)
	}

	buckets := make([][]cognitive.ChapterFile, k)
	bucketFileMaps := make([][]FileMap, k)
	bucketSymSets := make([][]map[string]bool, k)
	usedIdx := make([]bool, len(primaryPool))
	seededDirs := make(map[string]bool, k)

	assignToBucket := func(ci, fi int) {
		usedIdx[fi] = true
		f := primaryPool[fi]
		buckets[ci] = append(buckets[ci], cognitive.ChapterFile{Path: f.Path})
		bucketFileMaps[ci] = append(bucketFileMaps[ci], f)
		bucketSymSets[ci] = append(bucketSymSets[ci], poolSymSets[fi])
		seededDirs[path.Dir(f.Path)] = true
	}

	if len(primaryPool) >= k {
		// Seed each chapter with either its best lexical match or a distinct directory cluster.
		for ci := 0; ci < k; ci++ {
			bestIdx, bestScore := -1, -1
			for fi, f := range primaryPool {
				if usedIdx[fi] {
					continue
				}
				sc := fileChapterMatchScore(f, tokensByClaim[ci]) * 10
				if !seededDirs[path.Dir(f.Path)] {
					sc += 5
				}
				if sc > bestScore {
					bestScore = sc
					bestIdx = fi
				}
			}
			if bestIdx >= 0 {
				assignToBucket(ci, bestIdx)
			}
		}

		// Expand chapters using lexical overlap plus directory and AST/symbol cohesion with each chapter's seed.
		// Multi-chapter opening_thesis chapters stay light-evidence (<= 3 files) so core dissection chapters retain implementation files.
		const openingThesisSubtreeFileCap = 3
		perCap := min(chunkSize, max(1, (len(primaryPool)+k-1)/k))
		for round := 1; round < perCap; round++ {
			progressed := false
			for ci := 0; ci < k; ci++ {
				claimCap := perCap
				if k >= 3 && claims[ci].ChapterRole == cognitive.ChapterRoleOpeningThesis && claimCap > openingThesisSubtreeFileCap {
					claimCap = openingThesisSubtreeFileCap
				}
				if len(buckets[ci]) >= claimCap {
					continue
				}
				bestIdx, bestScore := -1, -1
				for fi, f := range primaryPool {
					if usedIdx[fi] {
						continue
					}
					lex := fileChapterMatchScore(f, tokensByClaim[ci]) * 10
					coh := fileCohesionWithBucket(f, poolSymSets[fi], bucketFileMaps[ci], bucketSymSets[ci], callNeighbors)
					sc := lex + coh
					if sc > bestScore {
						bestScore = sc
						bestIdx = fi
					}
				}
				if bestIdx >= 0 {
					assignToBucket(ci, bestIdx)
					progressed = true
				}
			}
			if !progressed {
				break
			}
		}

		out := make([]cognitive.OutlineChapter, k)
		for ci := 0; ci < k; ci++ {
			out[ci] = cognitive.OutlineChapter{Files: buckets[ci]}
		}
		return out
	}

	// When fewer files than claims exist, assign each file to its best-matching claim before splitting symbol anchors.
	claimAssigned := make([]bool, k)
	for range primaryPool {
		bestCi, bestFi, bestScore := -1, -1, -1
		for ci := 0; ci < k; ci++ {
			if claimAssigned[ci] {
				continue
			}
			for fi, f := range primaryPool {
				if usedIdx[fi] {
					continue
				}
				sc := fileChapterMatchScore(f, tokensByClaim[ci])
				if sc > bestScore {
					bestScore = sc
					bestCi = ci
					bestFi = fi
				}
			}
		}
		if bestCi >= 0 && bestFi >= 0 {
			claimAssigned[bestCi] = true
			assignToBucket(bestCi, bestFi)
		}
	}

	usedSym := make(map[string]bool)
	for ci := 0; ci < k; ci++ {
		if len(buckets[ci]) > 0 {
			continue
		}
		bestPath, bestAnchor, bestScore := "", "", -1
		for _, f := range primaryPool {
			for _, sym := range effectiveSymbols(f) {
				key := f.Path + "#" + strings.ToLower(sym)
				if usedSym[key] {
					continue
				}
				sc := 0
				lowSym := strings.ToLower(sym)
				for _, tok := range tokensByClaim[ci] {
					if strings.Contains(lowSym, tok) {
						sc += 3
					} else if strings.Contains(strings.ToLower(f.Path), tok) {
						sc += 1
					}
				}
				if sc > bestScore {
					bestScore = sc
					bestPath = f.Path
					bestAnchor = sym
				}
			}
		}
		if bestPath != "" && bestAnchor != "" {
			usedSym[bestPath+"#"+strings.ToLower(bestAnchor)] = true
			buckets[ci] = append(buckets[ci], cognitive.ChapterFile{Path: bestPath, Anchor: bestAnchor})
			continue
		}
		f := primaryPool[ci%len(primaryPool)]
		buckets[ci] = append(buckets[ci], cognitive.ChapterFile{Path: f.Path})
	}

	out := make([]cognitive.OutlineChapter, k)
	for ci := 0; ci < k; ci++ {
		out[ci] = cognitive.OutlineChapter{Files: buckets[ci]}
	}
	return out
}

func stabilizeChapterAnchorsAndCandidates(
	chapters []cognitive.OutlineChapter,
	root *RepoTreeNode,
	candidates []cognitive.CandidateOutlineFile,
) []cognitive.CandidateOutlineFile {
	if len(chapters) == 0 || root == nil {
		return candidates
	}
	leaves, leafIdx := root.leafFilesIndexed()
	byDir := make(map[string][]FileMap)
	for _, f := range leaves {
		if !f.IsTest && !f.IsConfig {
			d := path.Dir(f.Path)
			byDir[d] = append(byDir[d], f)
		}
	}
	for d, list := range byDir {
		byDir[d] = sortFilesThematic(list)
	}

	candSet := make(map[string]bool, len(candidates))
	for _, c := range candidates {
		if c.Anchor != "" {
			candSet[c.Path+"#"+strings.ToLower(c.Anchor)] = true
		}
	}
	registerAnchorCandidate := func(filePath, anchor string) {
		if anchor == "" {
			return
		}
		k := filePath + "#" + strings.ToLower(anchor)
		if !candSet[k] {
			candSet[k] = true
			candidates = append(candidates, cognitive.CandidateOutlineFile{
				Path:   filePath,
				Anchor: anchor,
				Kind:   "symbol",
			})
		}
	}

	usedKeys := make(map[string]bool)
	for ci := range chapters {
		uniqueCount := 0
		for _, f := range chapters[ci].Files {
			if f.Anchor != "" {
				registerAnchorCandidate(f.Path, f.Anchor)
			}
			k := f.Path
			if f.Anchor != "" {
				k = f.Path + "#" + strings.ToLower(f.Anchor)
			}
			if !usedKeys[k] {
				usedKeys[k] = true
				uniqueCount++
			}
		}
		if uniqueCount > 0 || len(chapters[ci].Files) == 0 {
			continue
		}

		rescued := false
		for fi := range chapters[ci].Files {
			fp := chapters[ci].Files[fi].Path
			if fm, ok := leafIdx[fp]; ok {
				for _, sym := range effectiveSymbols(*fm) {
					k := fp + "#" + strings.ToLower(sym)
					if !usedKeys[k] {
						usedKeys[k] = true
						chapters[ci].Files[fi].Anchor = sym
						registerAnchorCandidate(fp, sym)
						rescued = true
						break
					}
				}
			}
			if rescued {
				break
			}
		}
		if rescued {
			continue
		}

		for _, f := range chapters[ci].Files {
			for _, sib := range byDir[path.Dir(f.Path)] {
				if !usedKeys[sib.Path] {
					usedKeys[sib.Path] = true
					chapters[ci].Files = append(chapters[ci].Files, cognitive.ChapterFile{Path: sib.Path})
					rescued = true
					break
				}
			}
			if rescued {
				break
			}
		}
	}
	return candidates
}
