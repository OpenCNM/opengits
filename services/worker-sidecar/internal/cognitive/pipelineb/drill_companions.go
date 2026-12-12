package pipelineb

import (
	"path"
	"sort"
	"strings"

	"github.com/opengits/worker-sidecar/internal/cognitive"
)

const MaxCompanionsPerLesson = 10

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

const astEdgeCompanionPriority = 10000

var genericImportDirSegments = map[string]struct{}{
	"src": {}, "lib": {}, "internal": {}, "pkg": {}, "cmd": {},
	"public": {}, "dist": {}, "build": {}, "types": {}, "node_modules": {},
}

// Rank direct AST edges (+10000) above depth proximity and block cross-subsystem matches; thematic mode runs AST pass only.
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
	for _, lf := range allLeaves {
		if !primarySet[lf.Path] {
			unselected = append(unselected, lf)
		}
	}
	if len(unselected) == 0 {
		return
	}

	sort.Slice(unselected, func(i, j int) bool {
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

	mounted := make(map[string]bool, len(unselected))
	passLimit := 2
	if thematic {
		passLimit = 1
	}
	for pass := 0; pass < passLimit; pass++ {
		for _, u := range unselected {
			if mounted[u.Path] {
				continue
			}
			bestChIdx, bestFileIdx := -1, -1
			bestScore := -1

			for chIdx := range chapters {
				for fIdx := range chapters[chIdx].Files {
					pFile := &chapters[chIdx].Files[fIdx]
					if len(pFile.CompanionFiles) >= MaxCompanionsPerLesson {
						continue
					}
					depth := commonDirDepth(u.Path, pFile.Path)
					if depth <= 0 {
						continue
					}
					uSub, pSub := subsystemIndexOf(u.Path), subsystemIndexOf(pFile.Path)
					score := -1
					if pass == 0 {
						if uSub < 0 || uSub != pSub {
							continue
						}
						if !hasAstEdge(u, pFile.Path, primaryImports[pFile.Path], callAdj) {
							continue
						}
						score = astEdgeCompanionPriority + depth*100 - len(pFile.CompanionFiles)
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

func hasAstEdge(u FileMap, pPath string, pImports []string, callAdj map[string]map[string]bool) bool {
	if callAdj != nil && (callAdj[u.Path][pPath] || callAdj[pPath][u.Path]) {
		return true
	}
	for _, imp := range u.Imports {
		if importMatchesFile(imp, pPath) {
			return true
		}
	}
	for _, imp := range pImports {
		if importMatchesFile(imp, u.Path) {
			return true
		}
	}
	return false
}

// Ignore generic segments (src, lib, etc.) to prevent weak false-positive import edges.
func importMatchesFile(imp, filePath string) bool {
	imp = strings.Trim(strings.TrimSpace(imp), "\"'")
	if i := strings.LastIndexByte(imp, '/'); i >= 0 {
		imp = imp[i+1:]
	}
	if imp == "" {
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
