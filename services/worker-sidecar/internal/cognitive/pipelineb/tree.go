package pipelineb

import (
	"fmt"
	"path"
	"sort"
	"strings"
	"sync"

	"github.com/opengits/worker-sidecar/internal/atlas"
)

type RepoTreeNode struct {
	Path       string          `json:"path"`
	Name       string          `json:"name"`
	Children   []*RepoTreeNode `json:"children,omitempty"`
	FileCount  int             `json:"fileCount"`
	LOC        int             `json:"loc"`
	LangDist   map[string]int  `json:"langDist,omitempty"`
	Hotness    int             `json:"hotness"`
	StructHash string          `json:"structHash,omitempty"`
	Files      []FileMap       `json:"files,omitempty"`

	leafMu   sync.Mutex
	leafIdx  map[string]*FileMap
	leafList []FileMap
}

func BuildRepoTree(files []FileMap, repoName string) *RepoTreeNode {
	root := &RepoTreeNode{Path: "", Name: repoName}
	for i := range files {
		f := files[i]
		node := root
		parts := strings.Split(strings.Trim(f.Path, "/"), "/")
		for _, seg := range parts[:len(parts)-1] {
			if seg == "" {
				continue
			}
			child := node.findChild(seg)
			if child == nil {
				child = &RepoTreeNode{Path: joinPath(node.Path, seg), Name: seg}
				node.Children = append(node.Children, child)
			}
			node = child
		}
		node.Files = append(node.Files, f)
	}
	collapseSingleChains(root)
	RollupTree(root)
	return root
}

func (n *RepoTreeNode) findChild(name string) *RepoTreeNode {
	for _, c := range n.Children {
		if c.Name == name {
			return c
		}
	}
	return nil
}

func joinPath(base, seg string) string {
	if base == "" {
		return seg
	}
	return base + "/" + seg
}

func collapseSingleChains(n *RepoTreeNode) {
	for _, c := range n.Children {
		collapseSingleChains(c)
	}
	for len(n.Children) == 1 && len(n.Files) == 0 && n.Path != "" {
		only := n.Children[0]
		n.Name = n.Name + "/" + only.Name
		n.Path = only.Path
		n.Files = only.Files
		n.Children = only.Children
	}
}

func RollupTree(n *RepoTreeNode) {
	n.LangDist = map[string]int{}
	n.FileCount = len(n.Files)
	n.LOC = 0
	n.Hotness = 0
	directPaths := make([]string, 0, len(n.Files))
	for _, f := range n.Files {
		n.LOC += f.LOC
		n.Hotness += f.Hotness
		ext := extOf(f.Path)
		n.LangDist[ext]++
		if !f.IsTest && !f.IsConfig && !f.IsDoc {
			directPaths = append(directPaths, f.Path)
		}
	}
	childNames := make([]string, 0, len(n.Children))
	for _, c := range n.Children {
		RollupTree(c)
		n.FileCount += c.FileCount
		n.LOC += c.LOC
		n.Hotness += c.Hotness
		childNames = append(childNames, c.Name)
		for k, v := range c.LangDist {
			n.LangDist[k] += v
		}
	}
	// Preserve canonical StructHash set at full-tree build time so PruneTree / FilterByPrefix
	// / thematic sampling clones never mutate the physical directory fingerprint.
	if n.StructHash == "" {
		n.StructHash = atlas.ComputeDirStructHash(directPaths, childNames)
	}
}

// DirStructHash returns the canonical structural fingerprint or computes it on demand for older caches.
func (n *RepoTreeNode) DirStructHash() string {
	if n == nil {
		return ""
	}
	if n.StructHash != "" {
		return n.StructHash
	}
	directPaths := make([]string, 0, len(n.Files))
	for _, f := range n.Files {
		if !f.IsTest && !f.IsConfig && !f.IsDoc {
			directPaths = append(directPaths, f.Path)
		}
	}
	childNames := make([]string, 0, len(n.Children))
	for _, c := range n.Children {
		childNames = append(childNames, c.Name)
	}
	return atlas.ComputeDirStructHash(directPaths, childNames)
}

// CollectDirStructHashes indexes every directory node's structural hash in a single in-memory pass.
func CollectDirStructHashes(root *RepoTreeNode) map[string]string {
	out := make(map[string]string)
	var walk func(*RepoTreeNode)
	walk = func(n *RepoTreeNode) {
		if n == nil {
			return
		}
		out[atlas.NormalizeDirPath(n.Path)] = n.DirStructHash()
		for _, c := range n.Children {
			walk(c)
		}
	}
	walk(root)
	return out
}

func RenderSkeleton(n *RepoTreeNode) string {
	var sb strings.Builder
	root := skipRootWrapper(n)
	writeNodeLine(&sb, "", root)
	renderChildrenAt(&sb, root, "  ", 1, 1)
	return sb.String()
}

// Unwrap single-child root wrappers holding <10% direct files so monorepo-wrapped repos expose real subsystems.
func skipRootWrapper(n *RepoTreeNode) *RepoTreeNode {
	for len(n.Children) == 1 && float64(len(n.Files))/float64(n.Children[0].FileCount+1) < 0.1 {
		n = n.Children[0]
	}
	return n
}

func RenderSubtreeSkeleton(n *RepoTreeNode, depth int) string {
	var sb strings.Builder
	writeNodeLine(&sb, "", n)
	renderChildrenAt(&sb, n, "  ", 1, depth)
	return sb.String()
}

func RenderSamplingSkeleton(n *RepoTreeNode, maxTotalFiles ...int) string {
	budget := 160
	if len(maxTotalFiles) > 0 && maxTotalFiles[0] > 0 {
		budget = maxTotalFiles[0]
	}
	var sb strings.Builder
	root := skipRootWrapper(n)
	writeNodeLine(&sb, "", root)
	if len(root.Files) > 0 {
		sortedRoot := sortFilesForSampling(root.Files)
		limit := 10
		if len(sortedRoot) < limit {
			limit = len(sortedRoot)
		}
		if limit > budget {
			limit = budget
		}
		for i := 0; i < limit; i++ {
			renderFileSampleLine(&sb, "  ", sortedRoot[i])
			budget--
		}
		if len(sortedRoot) > limit {
			fmt.Fprintf(&sb, "  ... (+%d more root files)\n", len(sortedRoot)-limit)
		}
	}
	renderSamplingChildrenAt(&sb, root, "  ", 1, 3, &budget)
	return sb.String()
}

func renderSamplingChildrenAt(sb *strings.Builder, n *RepoTreeNode, indent string, level, depth int, budget *int) {
	if level > depth || *budget <= 0 {
		return
	}
	kids := append([]*RepoTreeNode(nil), n.Children...)
	sort.Slice(kids, func(i, j int) bool { return kids[i].Name < kids[j].Name })
	for _, c := range kids {
		if *budget <= 0 {
			break
		}
		writeNodeLine(sb, indent, c)
		if len(c.Files) > 0 {
			sorted := sortFilesForSampling(c.Files)
			limit := 6
			if len(sorted) < limit {
				limit = len(sorted)
			}
			if limit > *budget {
				limit = *budget
			}
			for i := 0; i < limit; i++ {
				renderFileSampleLine(sb, indent+"  ", sorted[i])
				*budget--
			}
			if len(sorted) > limit {
				fmt.Fprintf(sb, "%s  ... (+%d more files in %s)\n", indent, len(sorted)-limit, c.Name)
			}
		}
		renderSamplingChildrenAt(sb, c, indent+"  ", level+1, depth, budget)
	}
}

func RenderStratifiedSamplingSkeleton(n *RepoTreeNode, subsystems []SubsystemSpec, maxTotalFiles int) string {
	if len(subsystems) == 0 {
		return RenderSamplingSkeleton(n, maxTotalFiles)
	}
	budget := 160
	if maxTotalFiles > 0 {
		budget = maxTotalFiles
	}

	var sb strings.Builder
	root := skipRootWrapper(n)
	writeNodeLine(&sb, "", root)

	files := root.LeafFiles()
	byPrefix := make(map[string][]FileMap, len(subsystems)+1)
	prefixOf := make(map[string]*SubsystemSpec, len(subsystems))
	for i := range subsystems {
		prefixOf[subsystems[i].Prefix] = &subsystems[i]
	}
	prefixes := subsystemPrefixes(subsystems)
	var rootFiles []FileMap
	for _, f := range files {
		owner := longestMatchingPrefix(f.Path, prefixes)
		if owner == "" {
			rootFiles = append(rootFiles, f)
			continue
		}
		byPrefix[owner] = append(byPrefix[owner], f)
	}

	type bucket struct {
		label  string
		spec   *SubsystemSpec
		files  []FileMap
		cursor int
	}
	buckets := make([]bucket, 0, len(subsystems)+1)
	if len(rootFiles) > 0 {
		buckets = append(buckets, bucket{label: "(root)", files: sortFilesForSampling(rootFiles)})
	}
	for _, s := range subsystems {
		if s.IsAuxiliary {
			continue
		}
		fs := sortFilesForSampling(byPrefix[s.Prefix])
		if len(fs) == 0 {
			continue
		}
		buckets = append(buckets, bucket{label: s.Name, spec: &s, files: fs})
	}

	const guaranteedPerSubsystem = 3
	for bi := range buckets {
		b := &buckets[bi]
		if budget <= 0 {
			break
		}
		if b.spec != nil {
			fmt.Fprintf(&sb, "  %s | files:%d | loc:%d\n", b.label, b.spec.FileCount, b.spec.EstLOC)
		}
		take := min(guaranteedPerSubsystem, len(b.files), budget)
		for i := 0; i < take; i++ {
			renderFileSampleLine(&sb, "    ", b.files[i])
			budget--
		}
		b.cursor = take
	}

	for budget > 0 {
		progressed := false
		for i := range buckets {
			if budget <= 0 {
				break
			}
			b := &buckets[i]
			if b.cursor < len(b.files) {
				renderFileSampleLine(&sb, "    ", b.files[b.cursor])
				b.cursor++
				budget--
				progressed = true
			}
		}
		if !progressed {
			break
		}
	}
	return sb.String()
}

func subsystemPrefixes(subsystems []SubsystemSpec) []string {
	out := make([]string, 0, len(subsystems))
	for _, s := range subsystems {
		out = append(out, s.Prefix)
	}
	return out
}

func sortFilesForSampling(files []FileMap) []FileMap {
	out := append([]FileMap(nil), files...)
	sort.Slice(out, func(i, j int) bool {
		sI, sJ := scoreSamplingFile(out[i]), scoreSamplingFile(out[j])
		if sI != sJ {
			return sI > sJ
		}
		return out[i].Path < out[j].Path
	})
	return out
}

func scoreSamplingFile(f FileMap) int {
	score := 0
	if f.IsConfig {
		score += 50
	}
	if isExplicitEntryPointLocal(f.Path) || isEntrypointPath(f.Path) {
		score += 45
	}
	if f.IsDoc {
		score += 30
	}
	if !f.IsTest {
		score += 20
	}
	if !f.IsTest && !f.IsDoc && !f.IsConfig {
		if isPackageEponymousFile(f.Path) {
			score += 35
		} else if isPublicFacadeEntry(f.Path) {
			score += 20
		}
		score += substantiveLOCBonus(f.LOC) / 2
	} else if f.LOC > 50 {
		score += 10
	}
	return score
}

func renderFileSampleLine(sb *strings.Builder, indent string, f FileMap) {
	fmt.Fprintf(sb, "%s- %s | loc:%d", indent, f.Path, f.LOC)
	if f.IsConfig {
		sb.WriteString(" | config")
	} else if f.IsDoc {
		sb.WriteString(" | doc")
	} else if f.IsTest {
		sb.WriteString(" | test")
	}
	sb.WriteByte('\n')
}

func writeNodeLine(sb *strings.Builder, indent string, n *RepoTreeNode) {
	fmt.Fprintf(sb, "%s%s | files:%d | loc:%d | hot:%d", indent, n.Name, n.FileCount, n.LOC, n.Hotness)
	if len(n.LangDist) > 0 {
		sb.WriteString(" | " + renderLangDist(n.LangDist))
	}
	sb.WriteByte('\n')
}

func renderChildrenAt(sb *strings.Builder, n *RepoTreeNode, indent string, level, depth int) {
	if level > depth {
		return
	}
	kids := append([]*RepoTreeNode(nil), n.Children...)
	sort.Slice(kids, func(i, j int) bool { return kids[i].Name < kids[j].Name })
	for _, c := range kids {
		writeNodeLine(sb, indent, c)
		renderChildrenAt(sb, c, indent+"  ", level+1, depth)
	}
}

func renderLangDist(d map[string]int) string {
	type kv struct {
		k string
		v int
	}
	var list []kv
	for k, v := range d {
		list = append(list, kv{k, v})
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].v != list[j].v {
			return list[i].v > list[j].v
		}
		return list[i].k < list[j].k
	})
	parts := make([]string, 0, len(list))
	for i, e := range list {
		if i >= 4 {
			break
		}
		parts = append(parts, fmt.Sprintf("%s×%d", e.k, e.v))
	}
	return strings.Join(parts, " ")
}

func extOf(p string) string {
	if i := strings.LastIndexByte(p, '.'); i >= 0 && strings.IndexByte(p[i+1:], '/') < 0 {
		return p[i:]
	}
	return "(none)"
}

// Re-sorts tree leaves lexicographically because directory traversal interleaves root files and subtrees; returned slice/map are read-only.
func (n *RepoTreeNode) LeafFiles() []FileMap {
	if n == nil {
		return nil
	}
	n.leafMu.Lock()
	defer n.leafMu.Unlock()
	if n.leafList == nil {
		n.leafList = n.collectLeafFiles()
	}
	return n.leafList
}

func (n *RepoTreeNode) collectLeafFiles() []FileMap {
	var out []FileMap
	var walk func(*RepoTreeNode)
	walk = func(node *RepoTreeNode) {
		out = append(out, node.Files...)
		for _, c := range node.Children {
			walk(c)
		}
	}
	walk(n)
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out
}

// Guards one-time lazy leaf index construction across concurrent readers on an immutable tree.
func (n *RepoTreeNode) leafFilesIndexed() ([]FileMap, map[string]*FileMap) {
	n.leafMu.Lock()
	defer n.leafMu.Unlock()
	if n.leafIdx == nil {
		if n.leafList == nil {
			n.leafList = n.collectLeafFiles()
		}
		files := n.leafList
		idx := make(map[string]*FileMap, len(files))
		for i := range files {
			idx[files[i].Path] = &files[i]
		}
		n.leafIdx = idx
	}
	return n.leafList, n.leafIdx
}

func cloneFileMap(f FileMap) FileMap {
	c := f
	if f.Types != nil {
		c.Types = append([]string(nil), f.Types...)
	}
	if f.Exports != nil {
		c.Exports = append([]string(nil), f.Exports...)
	}
	if f.TopSymbols != nil {
		c.TopSymbols = append([]string(nil), f.TopSymbols...)
	}
	if f.Imports != nil {
		c.Imports = append([]string(nil), f.Imports...)
	}
	return c
}

// Clone returns an independent deep copy of the tree with lazy leaf indexes cleared.
func (n *RepoTreeNode) Clone() *RepoTreeNode {
	if n == nil {
		return nil
	}
	c := &RepoTreeNode{
		Path:       n.Path,
		Name:       n.Name,
		FileCount:  n.FileCount,
		LOC:        n.LOC,
		Hotness:    n.Hotness,
		StructHash: n.StructHash,
	}
	if n.LangDist != nil {
		c.LangDist = make(map[string]int, len(n.LangDist))
		for k, v := range n.LangDist {
			c.LangDist[k] = v
		}
	}
	if len(n.Files) > 0 {
		c.Files = make([]FileMap, len(n.Files))
		for i, f := range n.Files {
			c.Files[i] = cloneFileMap(f)
		}
	}
	if len(n.Children) > 0 {
		c.Children = make([]*RepoTreeNode, len(n.Children))
		for i, ch := range n.Children {
			c.Children[i] = ch.Clone()
		}
	}
	return c
}

// FilterByPrefix returns a deep-cloned subtree containing only files under prefix.
func (n *RepoTreeNode) FilterByPrefix(prefix, repoName string) *RepoTreeNode {
	if n == nil {
		return nil
	}
	cloned := n.Clone()
	if repoName != "" {
		cloned.Name = repoName
	}
	prefix = strings.Trim(path.Clean(strings.ReplaceAll(prefix, "\\", "/")), "/ ")
	if prefix == "" || prefix == "." {
		return cloned
	}

	var filterNode func(node *RepoTreeNode) bool
	filterNode = func(node *RepoTreeNode) bool {
		var keptFiles []FileMap
		for _, f := range node.Files {
			if pathInPrefixScope(f.Path, prefix) {
				keptFiles = append(keptFiles, f)
			}
		}
		node.Files = keptFiles

		var keptChildren []*RepoTreeNode
		for _, child := range node.Children {
			if filterNode(child) {
				keptChildren = append(keptChildren, child)
			}
		}
		node.Children = keptChildren
		return len(node.Files) > 0 || len(node.Children) > 0
	}

	filterNode(cloned)
	collapseSingleChains(cloned)
	RollupTree(cloned)
	return cloned
}

func pathInPrefixScope(p, prefix string) bool {
	if prefix == "" {
		return true
	}
	clean := strings.TrimPrefix(path.Clean(strings.ReplaceAll(strings.TrimSpace(p), "\\", "/")), "/")
	return clean == prefix || strings.HasPrefix(clean, prefix+"/")
}

const (
	thematicSkeletonBudget    = 60
	thematicSparseSymbolRatio = 0.1
	thematicTypesPreview      = 6
)

// Treats empty denominator (no non-test/non-config files) as sparse so callers always include fallback file visibility.
func HasSparseAstSymbols(root *RepoTreeNode) bool {
	var total, withSymbols int
	for _, f := range root.LeafFiles() {
		if f.IsTest || f.IsConfig {
			continue
		}
		total++
		if len(f.Exports) > 0 {
			withSymbols++
		}
	}
	if total == 0 {
		return true
	}
	return float64(withSymbols)/float64(total) < thematicSparseSymbolRatio
}

const maxWorkspaceOverviewSubsystems = 25

func RenderThematicSkeleton(root *RepoTreeNode, maxFiles int) string {
	var sb strings.Builder
	sb.WriteString(RenderSkeleton(root))

	budget := thematicSkeletonBudget
	if maxFiles > 0 {
		budget = maxFiles
	}

	leaves := root.LeafFiles()
	workspaceMode := HasWorkspaceSubsystems(leaves)
	var subsystems []SubsystemSpec
	if workspaceMode {
		subsystems = DiscoverSubsystems(SubsystemSourcesFromLeaves(leaves), nil)
		renderWorkspaceSubsystemOverview(&sb, leaves, subsystems)
	}

	symbolFiles := make([]FileMap, 0, len(leaves))
	for _, f := range leaves {
		if !f.IsTest && !f.IsConfig && (len(f.Exports) > 0 || len(f.TopSymbols) > 0) {
			symbolFiles = append(symbolFiles, f)
		}
	}
	if len(symbolFiles) > 0 {
		selectedSymbols := symbolFiles
		if workspaceMode && len(symbolFiles) > budget && len(subsystems) > 0 {
			selectedSymbols = selectProportionalThematicFiles(symbolFiles, leaves, subsystems, budget, true)
		} else {
			selectedSymbols = sortFilesThematic(symbolFiles)
			if len(selectedSymbols) > budget {
				selectedSymbols = selectedSymbols[:budget]
			}
		}
		sb.WriteString("=== 定向符号索引(高信噪比 AST 提取文件) ===\n")
		for _, f := range selectedSymbols {
			writeThematicSymbolLine(&sb, f)
		}
	}

	if HasSparseAstSymbols(root) {
		if workspaceMode || len(leaves) > thematicSkeletonBudget {
			if len(subsystems) == 0 {
				subsystems = DiscoverSubsystems(SubsystemSourcesFromLeaves(leaves), nil)
			}
			renderWorkspaceProportionalFallback(&sb, leaves, subsystems, budget)
		} else {
			renderThematicFallback(&sb, leaves, budget)
		}
	}
	return sb.String()
}

type subsystemBucketStats struct {
	key       string
	files     []FileMap
	prodFiles int
	prodLOC   int
	astWeight int
	weight    float64
}

func buildSubsystemBuckets(candidates []FileMap, allLeaves []FileMap, subsystems []SubsystemSpec) []*subsystemBucketStats {
	prefixes := subsystemPrefixes(subsystems)
	byKey := make(map[string]*subsystemBucketStats)
	ensureBucket := func(key string) *subsystemBucketStats {
		if b, ok := byKey[key]; ok {
			return b
		}
		b := &subsystemBucketStats{key: key}
		byKey[key] = b
		return b
	}
	bucketKeyFor := func(path string) string {
		if owner := longestMatchingPrefix(path, prefixes); owner != "" {
			return owner
		}
		return thematicTopSegment(path)
	}

	// Score production weight across all leaves so AST-sparse or unparsed buckets keep true LOC proportions.
	for i := range allLeaves {
		f := allLeaves[i]
		b := ensureBucket(bucketKeyFor(f.Path))
		if !f.IsTest && !f.IsConfig && !f.IsDoc {
			b.prodFiles++
			b.prodLOC += f.LOC
			b.astWeight += f.Hotness + effectiveSymbolCount(f)
		}
	}
	for i := range candidates {
		b := ensureBucket(bucketKeyFor(candidates[i].Path))
		b.files = append(b.files, candidates[i])
	}

	out := make([]*subsystemBucketStats, 0, len(byKey))
	for _, b := range byKey {
		if len(b.files) == 0 {
			continue
		}
		if b.prodFiles > 0 {
			b.weight = float64(max(b.prodLOC, 1)) + float64(b.astWeight)*40.0
		}
		out = append(out, b)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].weight != out[j].weight {
			return out[i].weight > out[j].weight
		}
		if out[i].prodLOC != out[j].prodLOC {
			return out[i].prodLOC > out[j].prodLOC
		}
		return out[i].key < out[j].key
	})
	return out
}

func renderWorkspaceSubsystemOverview(sb *strings.Builder, leaves []FileMap, subsystems []SubsystemSpec) {
	if len(subsystems) == 0 {
		return
	}
	buckets := buildSubsystemBuckets(leaves, leaves, subsystems)
	var nestedProd []*subsystemBucketStats
	hasNested := false
	for _, b := range buckets {
		if b.prodFiles == 0 {
			continue
		}
		if strings.Contains(b.key, "/") {
			hasNested = true
		}
		nestedProd = append(nestedProd, b)
	}
	if !hasNested || len(nestedProd) == 0 {
		return
	}
	sb.WriteString("=== 工作区子系统分布(按生产代码规模与核心度加权) ===\n")
	limit := min(len(nestedProd), maxWorkspaceOverviewSubsystems)
	for i := 0; i < limit; i++ {
		b := nestedProd[i]
		fmt.Fprintf(sb, "  %s | prodFiles:%d | prodLoc:%d | hot:%d\n", b.key, b.prodFiles, b.prodLOC, b.astWeight)
	}
	if len(nestedProd) > limit {
		fmt.Fprintf(sb, "  ... (+%d more workspace subsystems)\n", len(nestedProd)-limit)
	}
}

func allocateProportionalQuotas(buckets []*subsystemBucketStats, budget int, isFallback bool) []int {
	quotas := make([]int, len(buckets))
	if budget <= 0 || len(buckets) == 0 {
		return quotas
	}

	remaining := budget
	if isFallback {
		// Cap zero-production buckets (e.g., docs/) to tiny overview slots instead of 1:1 round-robin against code crates.
		nonProdCap := max(1, budget/20)
		nonProdUsed := 0
		for i, b := range buckets {
			if b.weight > 0 || nonProdUsed >= nonProdCap {
				continue
			}
			quotas[i] = 1
			nonProdUsed++
			remaining--
			if remaining <= 0 {
				return quotas
			}
		}
	}

	totalWeight := 0.0
	prodIdx := make([]int, 0, len(buckets))
	for i, b := range buckets {
		if b.weight > 0 && len(b.files) > quotas[i] {
			totalWeight += b.weight
			prodIdx = append(prodIdx, i)
		}
	}
	if totalWeight == 0 || len(prodIdx) == 0 {
		for remaining > 0 {
			progressed := false
			for i, b := range buckets {
				if quotas[i] < len(b.files) && remaining > 0 {
					quotas[i]++
					remaining--
					progressed = true
				}
			}
			if !progressed {
				break
			}
		}
		return quotas
	}

	type remEntry struct {
		idx int
		rem float64
	}
	rems := make([]remEntry, 0, len(prodIdx))
	initialRem := remaining
	for _, i := range prodIdx {
		exact := (buckets[i].weight / totalWeight) * float64(initialRem)
		floorQ := min(int(exact), len(buckets[i].files))
		quotas[i] += floorQ
		remaining -= floorQ
		rems = append(rems, remEntry{idx: i, rem: exact - float64(floorQ)})
	}
	sort.SliceStable(rems, func(a, b int) bool {
		if rems[a].rem != rems[b].rem {
			return rems[a].rem > rems[b].rem
		}
		return buckets[rems[a].idx].weight > buckets[rems[b].idx].weight
	})
	for remaining > 0 {
		progressed := false
		for _, r := range rems {
			if quotas[r.idx] < len(buckets[r.idx].files) && remaining > 0 {
				quotas[r.idx]++
				remaining--
				progressed = true
			}
		}
		if !progressed {
			break
		}
	}
	return quotas
}

func selectProportionalThematicFiles(candidates, allLeaves []FileMap, subsystems []SubsystemSpec, budget int, preferSymbols bool) []FileMap {
	buckets := buildSubsystemBuckets(candidates, allLeaves, subsystems)
	for _, b := range buckets {
		if preferSymbols {
			b.files = sortFilesThematic(b.files)
		} else {
			sort.SliceStable(b.files, func(i, j int) bool {
				if b.files[i].IsDoc != b.files[j].IsDoc {
					return !b.files[i].IsDoc
				}
				if b.files[i].Hotness != b.files[j].Hotness {
					return b.files[i].Hotness > b.files[j].Hotness
				}
				if b.files[i].LOC != b.files[j].LOC {
					return b.files[i].LOC > b.files[j].LOC
				}
				return b.files[i].Path < b.files[j].Path
			})
		}
	}

	quotas := allocateProportionalQuotas(buckets, budget, !preferSymbols)
	out := make([]FileMap, 0, budget)
	for bi, b := range buckets {
		take := min(quotas[bi], len(b.files))
		out = append(out, b.files[:take]...)
	}
	return out
}

func renderWorkspaceProportionalFallback(sb *strings.Builder, leaves []FileMap, subsystems []SubsystemSpec, budget int) {
	unextracted := make([]FileMap, 0, len(leaves))
	for _, f := range leaves {
		if f.IsTest || f.IsConfig || len(f.Exports) > 0 || len(f.TopSymbols) > 0 {
			continue
		}
		unextracted = append(unextracted, f)
	}
	if len(unextracted) == 0 {
		return
	}
	selected := selectProportionalThematicFiles(unextracted, leaves, subsystems, budget, false)
	if len(selected) == 0 {
		return
	}
	sb.WriteString("=== 代表性文件清单(未提取符号,按子系统配额轮转) ===\n")
	for _, f := range selected {
		fmt.Fprintf(sb, "%s | loc:%d\n", f.Path, f.LOC)
	}
}

const promptSpotlightMaxFiles = 40
const promptSpotlightSiblingsPerDir = 3

func collectPromptSpotlightFiles(leaves []FileMap, leafIdx map[string]*FileMap, scopePrefix, customPrompt, repoName string, excludeHints []string, maxFiles int) []FileMap {
	if len(leaves) == 0 || strings.TrimSpace(customPrompt) == "" {
		return nil
	}
	if maxFiles <= 0 {
		maxFiles = promptSpotlightMaxFiles
	}
	if leafIdx == nil {
		idx := make(map[string]*FileMap, len(leaves))
		for i := range leaves {
			idx[leaves[i].Path] = &leaves[i]
		}
		leafIdx = idx
	}
	matched := MatchPromptPathsInLeaves(customPrompt, leaves, scopePrefix)
	scoutFiles := ScoutRetrievePromptFilesForRepo(customPrompt, leaves, scopePrefix, repoName, maxFiles)
	if len(matched) == 0 && len(scoutFiles) == 0 {
		return nil
	}

	byDir := make(map[string][]FileMap)
	for _, f := range leaves {
		if f.IsTest || f.IsConfig || f.IsDoc {
			continue
		}
		d := path.Dir(f.Path)
		byDir[d] = append(byDir[d], f)
	}
	for d, list := range byDir {
		byDir[d] = sortFilesThematic(list)
	}

	seen := make(map[string]bool, maxFiles)
	spotlight := make([]FileMap, 0, maxFiles)
	addFile := func(f FileMap) {
		if seen[f.Path] || len(spotlight) >= maxFiles {
			return
		}
		seen[f.Path] = true
		spotlight = append(spotlight, f)
	}

	for _, mp := range matched {
		if fm, ok := leafIdx[mp]; ok {
			addFile(*fm)
		}
	}
	for _, mp := range matched {
		if len(spotlight) >= maxFiles {
			break
		}
		sibs := byDir[path.Dir(mp)]
		addedSib := 0
		for _, sib := range sibs {
			if len(spotlight) >= maxFiles || addedSib >= promptSpotlightSiblingsPerDir {
				break
			}
			if !seen[sib.Path] {
				addFile(sib)
				addedSib++
			}
		}
	}
	for _, sf := range scoutFiles {
		if len(spotlight) >= maxFiles {
			break
		}
		if matchesExcludeHint(sf.Path, excludeHints) {
			continue
		}
		addFile(sf)
	}
	return spotlight
}

func RenderThematicSkeletonForPrompt(root *RepoTreeNode, maxFiles int, customPrompt string) string {
	return RenderThematicSkeletonForPromptWithTopics(root, maxFiles, customPrompt, nil, nil)
}

func RenderThematicSkeletonForPromptWithTopics(root *RepoTreeNode, maxFiles int, customPrompt string, topics []ResolvedIntentTopic, excludeHints []string) string {
	base := RenderThematicSkeleton(root, maxFiles)
	if root == nil || strings.TrimSpace(customPrompt) == "" {
		return base
	}
	leaves, leafIdx := root.leafFilesIndexed()
	spotlight := collectPromptSpotlightFiles(leaves, leafIdx, root.Path, customPrompt, root.Name, excludeHints, promptSpotlightMaxFiles)

	var sb strings.Builder
	sb.WriteString(base)
	if !strings.HasSuffix(base, "\n") {
		sb.WriteByte('\n')
	}

	topicFileSeen := make(map[string]bool)
	if len(topics) > 0 {
		sb.WriteString("=== 用户点名主题的确定性物理源码锚点(必须覆盖,优先一等主源码) ===\n")
		for _, t := range topics {
			if len(t.Files) == 0 {
				continue
			}
			fmt.Fprintf(&sb, "- [%s]: %s\n", t.Topic, strings.Join(t.Files, ", "))
			for _, p := range t.Files {
				if topicFileSeen[p] {
					continue
				}
				topicFileSeen[p] = true
				if f, ok := leafIdx[p]; ok {
					fmt.Fprintf(&sb, "  %s | loc:%d | hot:%d", f.Path, f.LOC, f.Hotness)
					if syms := effectiveSymbols(*f); len(syms) > 0 {
						sb.WriteString(" | exports:" + thematicExportsPreview(syms))
					}
					if len(f.Imports) > 0 {
						sb.WriteString(" | imports:" + previewSymbolList(f.Imports, 4))
					}
					sb.WriteByte('\n')
				}
			}
		}
	}

	if len(spotlight) > 0 {
		extra := make([]FileMap, 0, len(spotlight))
		for _, f := range spotlight {
			if !topicFileSeen[f.Path] {
				extra = append(extra, f)
			}
		}
		if len(extra) > 0 {
			const depthTwoSpotlightTokenBudget = 2400
			spotText, added := renderSpotlightLines(extra, depthTwoSpotlightTokenBudget)
			if added > 0 {
				sb.WriteString("=== 用户点名路径与同包核心源码(确定性物理展开) ===\n")
				sb.WriteString(strings.TrimPrefix(spotText, spotlightSectionHeader))
			}
		}
	}
	return sb.String()
}

func renderThematicFallback(sb *strings.Builder, leaves []FileMap, budget int) {
	buckets := map[string][]FileMap{}
	for _, f := range leaves {
		if f.IsTest || f.IsConfig || len(f.Exports) > 0 || len(f.TopSymbols) > 0 {
			continue
		}
		seg := thematicTopSegment(f.Path)
		buckets[seg] = append(buckets[seg], f)
	}
	if len(buckets) == 0 {
		return
	}
	names := make([]string, 0, len(buckets))
	for k := range buckets {
		names = append(names, k)
	}
	sort.Strings(names)
	// Bucket-sort by LOC desc then Path asc before round-robin because LeafFiles order is purely lexicographic.
	for _, k := range names {
		b := buckets[k]
		sort.SliceStable(b, func(i, j int) bool {
			if b[i].LOC != b[j].LOC {
				return b[i].LOC > b[j].LOC
			}
			return b[i].Path < b[j].Path
		})
		buckets[k] = b
	}
	cursors := make(map[string]int, len(names))
	sb.WriteString("=== 代表性文件清单(未提取符号,按分区配额轮转) ===\n")
	remaining := budget
	for remaining > 0 {
		progressed := false
		for _, name := range names {
			if remaining <= 0 {
				break
			}
			b := buckets[name]
			if cursors[name] >= len(b) {
				continue
			}
			f := b[cursors[name]]
			fmt.Fprintf(sb, "%s | loc:%d\n", f.Path, f.LOC)
			cursors[name]++
			remaining--
			progressed = true
		}
		if !progressed {
			break
		}
	}
}

func thematicTopSegment(path string) string {
	p := strings.Trim(path, "/")
	if i := strings.IndexByte(p, '/'); i >= 0 {
		return p[:i]
	}
	return "(root)"
}

func effectiveSymbols(f FileMap) []string {
	if len(f.Exports) > 0 {
		return f.Exports
	}
	return f.TopSymbols
}

func effectiveSymbolCount(f FileMap) int {
	return len(effectiveSymbols(f))
}

func writeThematicSymbolLine(sb *strings.Builder, f FileMap) {
	sb.WriteString(f.Path)
	if f.Layer >= LayerFoundation && f.Layer <= LayerInterface {
		fmt.Fprintf(sb, " | layer:%s", multiScaleLayerTag(f.Layer))
	}
	fmt.Fprintf(sb, " | hot:%d", f.Hotness)
	if len(f.Types) > 0 {
		fmt.Fprintf(sb, " | types:%s", previewSymbolList(f.Types, thematicTypesPreview))
	}
	fmt.Fprintf(sb, " | exports:%s", thematicExportsPreview(effectiveSymbols(f)))
	if f.FileDoc != "" {
		fmt.Fprintf(sb, " | doc:%s", f.FileDoc)
	}
	sb.WriteByte('\n')
}

func previewSymbolList(items []string, capLimit int) string {
	parts := make([]string, 0, min(len(items), capLimit))
	for _, e := range items {
		if e == "" {
			continue
		}
		parts = append(parts, e)
		if len(parts) >= capLimit {
			break
		}
	}
	return strings.Join(parts, ",")
}

func thematicExportsPreview(exports []string) string {
	return previewSymbolList(exports, 8)
}

func RenderSubtreeSkeletonWithFiles(n *RepoTreeNode, depth, fileBudget int) string {
	var sb strings.Builder
	writeNodeLine(&sb, "", n)
	if fileBudget > 0 && len(n.Files) > 0 {
		writeThematicFileLines(&sb, "  ", sortFilesThematic(n.Files), fileBudget)
	}
	renderChildrenAtWithFiles(&sb, n, "  ", 1, depth, fileBudget)
	return sb.String()
}

func renderChildrenAtWithFiles(sb *strings.Builder, n *RepoTreeNode, indent string, level, depth, fileBudget int) {
	if level > depth {
		return
	}
	kids := append([]*RepoTreeNode(nil), n.Children...)
	sort.Slice(kids, func(i, j int) bool { return kids[i].Name < kids[j].Name })
	for _, c := range kids {
		writeNodeLine(sb, indent, c)
		if fileBudget > 0 && len(c.Files) > 0 {
			writeThematicFileLines(sb, indent+"  ", sortFilesThematic(c.Files), fileBudget)
		}
		renderChildrenAtWithFiles(sb, c, indent+"  ", level+1, depth, fileBudget)
	}
}

func writeThematicFileLines(sb *strings.Builder, indent string, files []FileMap, budget int) {
	limit := min(len(files), budget)
	for i := 0; i < limit; i++ {
		fmt.Fprintf(sb, "%s- %s | loc:%d\n", indent, files[i].Path, files[i].LOC)
	}
}

func sortFilesThematic(files []FileMap) []FileMap {
	out := append([]FileMap(nil), files...)
	sort.Slice(out, func(i, j int) bool {
		if out[i].Hotness != out[j].Hotness {
			return out[i].Hotness > out[j].Hotness
		}
		si, sj := effectiveSymbolCount(out[i]), effectiveSymbolCount(out[j])
		if si != sj {
			return si > sj
		}
		if out[i].LOC != out[j].LOC {
			return out[i].LOC > out[j].LOC
		}
		return out[i].Path < out[j].Path
	})
	return out
}
