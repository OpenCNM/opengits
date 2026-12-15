package pipelineb

import (
	"path"
	"sort"
	"strings"

	"github.com/opengits/worker-sidecar/internal/cognitive"
)

const (
	MaxCompanionsPerLesson         = 10
	thematicMaxCompanionsPerLesson = 4
)

func commonDirDepth(p1, p2 string) int {
	d1 := strings.Split(strings.Trim(path.Dir(p1), "/."), "/")
	d2 := strings.Split(strings.Trim(path.Dir(p2), "/."), "/")
	if len(d1) == 1 && d1[0] == "" {
		d1 = nil
	}
	if len(d2) == 1 && d2[0] == "" {
		d2 = nil
	}
	if len(d1) == 0 && len(d2) == 0 {
		return 1
	}
	if len(d1) == 0 || len(d2) == 0 {
		return 0
	}
	depth := 0
	minLen := len(d1)
	if len(d2) < minLen {
		minLen = len(d2)
	}
	for i := 0; i < minLen; i++ {
		if d1[i] == d2[i] {
			depth++
		} else {
			break
		}
	}
	return depth
}

const (
	astEdgeCompanionPriority       = 10000
	importEdgeCompanionPriority    = 12000
	conjugatePairCompanionPriority = 15000
)

var headerExts = map[string]bool{
	".h": true, ".hpp": true, ".hh": true, ".hxx": true, ".d.ts": true,
}

func splitExtAndStem(filePath string) (dir, stem, ext string) {
	dir = path.Dir(filePath)
	base := path.Base(filePath)
	lower := strings.ToLower(base)
	if strings.HasSuffix(lower, ".d.ts") {
		return dir, strings.ToLower(base[:len(base)-len(".d.ts")]), ".d.ts"
	}
	e := strings.ToLower(path.Ext(base))
	return dir, strings.ToLower(strings.TrimSuffix(base, path.Ext(base))), e
}

// languageFamily groups the extensions whose header and implementation may form a conjugate pair.
func languageFamily(ext string) string {
	switch ext {
	case ".h", ".hpp", ".hh", ".hxx", ".c", ".cc", ".cpp", ".cxx", ".m", ".mm":
		return "c"
	case ".d.ts", ".ts", ".tsx", ".js":
		return "ts"
	}
	return ""
}

func sameStemHeaderImpl(p1, p2 string) bool {
	if p1 == "" || p2 == "" || p1 == p2 {
		return false
	}
	_, s1, e1 := splitExtAndStem(p1)
	_, s2, e2 := splitExtAndStem(p2)
	family := languageFamily(e1)
	return s1 != "" && s1 == s2 && family != "" && family == languageFamily(e2) && headerExts[e1] != headerExts[e2]
}

// conjugateHeaderImplPair detects same-directory interface/implementation pairs (e.g. src/sds.c <-> src/sds.h).
func conjugateHeaderImplPair(p1, p2 string) bool {
	if p1 == "" || p2 == "" || p1 == p2 {
		return false
	}
	return path.Dir(p1) == path.Dir(p2) && sameStemHeaderImpl(p1, p2)
}

var genericImportDirSegments = map[string]struct{}{
	"src": {}, "lib": {}, "internal": {}, "pkg": {}, "cmd": {},
	"public": {}, "dist": {}, "build": {}, "types": {}, "node_modules": {},
}

// Rank direct AST edges (+10000) above depth proximity and block cross-subsystem matches — except declared
// header/impl pairs and outbound imports, which belong to the primary wherever they live; thematic mode runs AST pass only.
func AttachSubtreeCompanionsWithMap(chapters []cognitive.OutlineChapter, root *RepoTreeNode, m *RepoMap, subsystems []SubsystemSpec, thematic ...bool) {
	th := false
	if len(thematic) > 0 {
		th = thematic[0]
	}
	attachSubtreeCompanions(chapters, root, m, subsystems, th)
}

func attachSubtreeCompanions(chapters []cognitive.OutlineChapter, root *RepoTreeNode, m *RepoMap, subsystems []SubsystemSpec, thematic bool) {
	if len(chapters) == 0 || root == nil {
		return
	}

	primarySet := make(map[string]bool)
	for _, ch := range chapters {
		for _, f := range ch.Files {
			if f.Path != "" {
				primarySet[f.Path] = true
			}
		}
	}

	allLeaves := root.LeafFiles()
	var unselected []FileMap
	seen := make(map[string]bool, len(allLeaves))
	basenameCount := make(map[string]int, len(allLeaves))
	for _, lf := range allLeaves {
		seen[lf.Path] = true
		basenameCount[strings.ToLower(path.Base(lf.Path))]++
		if !primarySet[lf.Path] {
			unselected = append(unselected, lf)
		}
	}
	for p := range primarySet {
		if !seen[p] {
			seen[p] = true
			basenameCount[strings.ToLower(path.Base(p))]++
		}
	}
	if len(unselected) == 0 {
		return
	}

	// Companions are mounted in iteration order, so the order decides which candidates consume the per-file budget
	// first: thematic slices follow causal centrality (Hotness), the full tour follows implementation weight (LOC).
	sort.Slice(unselected, func(i, j int) bool {
		if thematic && unselected[i].Hotness != unselected[j].Hotness {
			return unselected[i].Hotness > unselected[j].Hotness
		}
		if unselected[i].LOC != unselected[j].LOC {
			return unselected[i].LOC > unselected[j].LOC
		}
		return unselected[i].Path < unselected[j].Path
	})

	var callAdj map[string]map[string]bool
	primaryImports := map[string][]string{}
	if m != nil {
		if len(m.CallEdges) > 0 {
			callAdj = make(map[string]map[string]bool, len(m.CallEdges))
			for _, e := range m.CallEdges {
				if callAdj[e.Caller] == nil {
					callAdj[e.Caller] = make(map[string]bool)
				}
				callAdj[e.Caller][e.Callee] = true
			}
		}
		for _, f := range m.Files {
			primaryImports[f.Path] = f.Imports
		}
	}

	subsystemExists := len(subsystems) > 0
	prefixIndex := make(map[string]int, len(subsystems))
	prefixes := make([]string, 0, len(subsystems))
	for i, s := range subsystems {
		if _, dup := prefixIndex[s.Prefix]; !dup {
			prefixIndex[s.Prefix] = i
			prefixes = append(prefixes, s.Prefix)
		}
	}
	subsystemIndexOf := func(p string) int {
		best := longestMatchingPrefix(p, prefixes)
		if best == "" {
			return -1
		}
		return prefixIndex[best]
	}

	var excludeHints []string
	if m != nil {
		excludeHints = m.ExcludeHints
	}

	mounted := make(map[string]bool, len(unselected))
	passLimit := 2
	maxCompanions := MaxCompanionsPerLesson
	if thematic {
		passLimit = 1
		maxCompanions = thematicMaxCompanionsPerLesson
	}
	// Pre-pass: deterministically pair same-directory header/impl conjugates (e.g. sds.c <-> sds.h)
	// before lower-priority call edges can consume the companion budget.
	for _, u := range unselected {
		if mounted[u.Path] {
			continue
		}
		if thematic && len(excludeHints) > 0 && matchesExcludeHint(u.Path, excludeHints) {
			continue
		}
		for chIdx := range chapters {
			for fIdx := range chapters[chIdx].Files {
				pFile := &chapters[chIdx].Files[fIdx]
				if len(pFile.CompanionFiles) >= maxCompanions {
					continue
				}
				if thematic && isVendoredPath(u.Path) && !isVendoredPath(pFile.Path) {
					continue
				}
				if conjugateHeaderImplPair(u.Path, pFile.Path) {
					pFile.CompanionFiles = append(pFile.CompanionFiles, u.Path)
					mounted[u.Path] = true
					break
				}
			}
			if mounted[u.Path] {
				break
			}
		}
	}
	for pass := 0; pass < passLimit; pass++ {
		for _, u := range unselected {
			if mounted[u.Path] {
				continue
			}
			if thematic && len(excludeHints) > 0 && matchesExcludeHint(u.Path, excludeHints) {
				continue
			}
			bestChIdx, bestFileIdx := -1, -1
			bestScore := -1

			for chIdx := range chapters {
				for fIdx := range chapters[chIdx].Files {
					pFile := &chapters[chIdx].Files[fIdx]
					if len(pFile.CompanionFiles) >= maxCompanions {
						continue
					}
					if thematic && isVendoredPath(u.Path) && !isVendoredPath(pFile.Path) {
						continue
					}
					depth := commonDirDepth(u.Path, pFile.Path)
					uSub, pSub := subsystemIndexOf(u.Path), subsystemIndexOf(pFile.Path)
					score := -1
					if pass == 0 {
						var prio int
						if thematic {
							prio = thematicOutboundPriority(u, pFile.Path, primaryImports[pFile.Path], callAdj, basenameCount)
						} else {
							prio = explicitPairPriority(u.Path, u.Imports, primaryImports[pFile.Path], pFile.Path, basenameCount)
							if prio == 0 && hasAstEdge(u, pFile.Path, primaryImports[pFile.Path], callAdj, basenameCount) {
								prio = astEdgeCompanionPriority
							}
						}
						if prio == 0 {
							continue
						}
						// A conjugate or outbound import is a declared fact about the primary file and outranks directory
						// and subsystem locality: an include/ <-> src/ split must not hide a primary's own header.
						if prio < importEdgeCompanionPriority && (depth <= 0 || uSub < 0 || uSub != pSub) {
							continue
						}
						score = prio + depth*100 - len(pFile.CompanionFiles)
					} else {
						if subsystemExists {
							if uSub != pSub {
								continue
							}
							if uSub < 0 && commonDirDepth(u.Path, pFile.Path) < 2 {
								continue
							}
						}
						score = depth*100 - len(pFile.CompanionFiles)
					}
					if score > bestScore {
						bestScore = score
						bestChIdx = chIdx
						bestFileIdx = fIdx
					}
				}
			}

			if bestChIdx >= 0 && bestFileIdx >= 0 {
				chapters[bestChIdx].Files[bestFileIdx].CompanionFiles = append(
					chapters[bestChIdx].Files[bestFileIdx].CompanionFiles,
					u.Path,
				)
				mounted[u.Path] = true
			}
		}
	}

	for chIdx := range chapters {
		for fIdx := range chapters[chIdx].Files {
			comps := chapters[chIdx].Files[fIdx].CompanionFiles
			if len(comps) > 1 {
				sort.Strings(comps)
			}
		}
	}
}

// explicitPairPriority reports the strongest declared relation between a candidate and a primary file: a header/impl
// conjugate (co-located, or split across trees such as include/ <-> src/ and proven by an include/import edge in
// either direction) ranks above a plain outbound import; 0 means no declared relation.
func explicitPairPriority(uPath string, uImports, pImports []string, pPath string, basenameCount map[string]int) int {
	if conjugateHeaderImplPair(uPath, pPath) {
		return conjugatePairCompanionPriority
	}
	outbound := false
	for _, imp := range pImports {
		if importMatchesFile(imp, pPath, uPath, basenameCount) {
			outbound = true
			break
		}
	}
	if !sameStemHeaderImpl(uPath, pPath) {
		if outbound {
			return importEdgeCompanionPriority
		}
		return 0
	}
	// The same stem in another tree is a namesake until an include/import edge makes it a conjugate.
	if outbound {
		return conjugatePairCompanionPriority
	}
	for _, imp := range uImports {
		if importMatchesFile(imp, uPath, pPath, basenameCount) {
			return conjugatePairCompanionPriority
		}
	}
	return 0
}

// thematicOutboundPriority allows only header/impl conjugate pairs and outbound dependencies
// (never inbound callers like redis-cli.c -> sds.c or cluster.c -> server.h).
func thematicOutboundPriority(u FileMap, pPath string, pImports []string, callAdj map[string]map[string]bool, basenameCount map[string]int) int {
	if prio := explicitPairPriority(u.Path, u.Imports, pImports, pPath, basenameCount); prio > 0 {
		return prio
	}
	if callAdj != nil && callAdj[pPath][u.Path] {
		return astEdgeCompanionPriority
	}
	return 0
}

func hasAstEdge(u FileMap, pPath string, pImports []string, callAdj map[string]map[string]bool, basenameCount map[string]int) bool {
	if callAdj != nil && (callAdj[u.Path][pPath] || callAdj[pPath][u.Path]) {
		return true
	}
	for _, imp := range u.Imports {
		if importMatchesFile(imp, u.Path, pPath, basenameCount) {
			return true
		}
	}
	for _, imp := range pImports {
		if importMatchesFile(imp, pPath, u.Path, basenameCount) {
			return true
		}
	}
	return false
}

// importMatchesFile reports whether the specifier `imp`, written in `importerPath`, resolves to `filePath`. A
// path-qualified specifier resolves by path suffix. A bare specifier that carries an extension resolves by basename
// only when the file is co-located with the importer or the basename is unique in the tree (basenameCount), so a
// common header such as config.h never drags in an unrelated namesake. A bare extension-less specifier falls back to
// a non-generic package directory segment.
func importMatchesFile(imp, importerPath, filePath string, basenameCount map[string]int) bool {
	imp = strings.Trim(strings.TrimSpace(imp), "\"'<>")
	imp = strings.TrimPrefix(imp, "./")
	for strings.HasPrefix(imp, "../") {
		imp = strings.TrimPrefix(imp, "../")
	}
	if imp == "" {
		return false
	}
	cleanTarget := strings.TrimPrefix(filePath, "/")
	lowerTarget := strings.ToLower(cleanTarget)
	if path.Base(imp) != imp {
		return strings.EqualFold(cleanTarget, imp) || strings.HasSuffix(lowerTarget, "/"+strings.ToLower(imp))
	}
	if path.Ext(imp) == "" &&
		(strings.EqualFold(cleanTarget, imp) || strings.HasSuffix(lowerTarget, "/"+strings.ToLower(imp))) {
		return true
	}
	if strings.EqualFold(path.Base(cleanTarget), imp) {
		return path.Dir(importerPath) == path.Dir(cleanTarget) || basenameCount[strings.ToLower(imp)] == 1
	}
	if path.Ext(imp) != "" {
		return false
	}
	if _, generic := genericImportDirSegments[imp]; generic {
		return false
	}
	for _, seg := range strings.Split(path.Dir(filePath), "/") {
		if seg != "" && seg == imp {
			return true
		}
	}
	return false
}
