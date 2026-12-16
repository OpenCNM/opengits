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
	astEdgeCompanionPriority         = 10000
	importEdgeCompanionPriority      = 12000
	stemPrefixImportCompanionPriority = 13500
	conjugatePairCompanionPriority   = 15000
)

// vendoredRootPrefix returns the "<vendoredSeg>/<pkg>" prefix when a path lives inside a vendored directory
// (e.g. "deps/hiredis/sds.c" -> "deps/hiredis") so unrelated vendored libs never cross-attach each other.
func vendoredRootPrefix(rel string) string {
	clean := strings.TrimPrefix(path.Clean(rel), "/")
	segs := strings.Split(strings.ToLower(clean), "/")
	for i := 0; i < len(segs)-1; i++ {
		if vendoredDirSegments[segs[i]] {
			if i+1 < len(segs)-1 {
				return strings.Join(segs[:i+2], "/")
			}
			return strings.Join(segs[:i+1], "/")
		}
	}
	return ""
}

// Standard C/POSIX system header basenames that must never alias a vendored shim in another directory
// when Tree-sitter normalizes `#include <assert.h>` to bare `"assert.h"`.
var standardSystemHeaderBasenames = map[string]bool{
	"assert.h": true, "ctype.h": true, "errno.h": true, "fcntl.h": true,
	"float.h": true, "inttypes.h": true, "limits.h": true, "locale.h": true,
	"math.h": true, "pthread.h": true, "setjmp.h": true, "signal.h": true,
	"stdarg.h": true, "stdbool.h": true, "stddef.h": true, "stdint.h": true,
	"stdio.h": true, "stdlib.h": true, "string.h": true, "strings.h": true,
	"time.h": true, "unistd.h": true,
}

func isSameDirStemPrefixPair(primaryPath, candidatePath string) bool {
	d1, s1, _ := splitExtAndStem(primaryPath)
	d2, s2, _ := splitExtAndStem(candidatePath)
	return d1 == d2 && s1 != "" && len(s2) > len(s1)+1 && strings.HasPrefix(s2, s1+"_")
}

var headerExts = map[string]bool{
	".h": true, ".hpp": true, ".hh": true, ".hxx": true,
	".d.ts": true, ".d.mts": true, ".d.cts": true,
}

func splitExtAndStem(filePath string) (dir, stem, ext string) {
	dir = path.Dir(filePath)
	base := path.Base(filePath)
	lower := strings.ToLower(base)
	for _, declExt := range []string{".d.ts", ".d.mts", ".d.cts"} {
		if strings.HasSuffix(lower, declExt) {
			return dir, strings.ToLower(base[:len(base)-len(declExt)]), declExt
		}
	}
	e := strings.ToLower(path.Ext(base))
	return dir, strings.ToLower(strings.TrimSuffix(base, path.Ext(base))), e
}

func languageFamily(ext string) string {
	switch ext {
	case ".h", ".hpp", ".hh", ".hxx", ".c", ".cc", ".cpp", ".cxx", ".m", ".mm":
		return "c"
	case ".d.ts", ".d.mts", ".d.cts", ".ts", ".tsx", ".mts", ".cts", ".js", ".jsx", ".mjs", ".cjs":
		return "ts"
	}
	return ""
}

func isCppOnlyHeaderExt(ext string) bool {
	return ext == ".hpp" || ext == ".hh" || ext == ".hxx"
}

func isPureCOrObjCImplExt(ext string) bool {
	return ext == ".c" || ext == ".m"
}

func sameStemHeaderImpl(p1, p2 string) bool {
	if p1 == "" || p2 == "" || p1 == p2 {
		return false
	}
	_, s1, e1 := splitExtAndStem(p1)
	_, s2, e2 := splitExtAndStem(p2)
	family := languageFamily(e1)
	if s1 == "" || s1 != s2 || family == "" || family != languageFamily(e2) || headerExts[e1] == headerExts[e2] {
		return false
	}
	if (isCppOnlyHeaderExt(e1) && isPureCOrObjCImplExt(e2)) || (isCppOnlyHeaderExt(e2) && isPureCOrObjCImplExt(e1)) {
		return false
	}
	return true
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
		// Unit-test files feed into intentBrief invariants; never mount them as companion source files.
		if !primarySet[lf.Path] && !lf.IsTest && !cognitive.IsTestFilePath(lf.Path) {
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

	// Rank candidates by causal centrality (Hotness) then implementation weight (LOC) uniformly across modes.
	sort.Slice(unselected, func(i, j int) bool {
		if unselected[i].Hotness != unselected[j].Hotness {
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
				if isVendoredPath(u.Path) && !isVendoredPath(pFile.Path) {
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
	// Pass 0 mounts by declared relation strength (conjugate > outbound import > AST edge) so low-Hotness headers
	// (e.g. include/foo.h with Hotness 0) are never crowded out by weaker high-Hotness edges.
	pass0Tiers := []int{conjugatePairCompanionPriority, stemPrefixImportCompanionPriority, importEdgeCompanionPriority, astEdgeCompanionPriority}
	for _, targetPrio := range pass0Tiers {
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
				if len(chapters) >= 3 && chapters[chIdx].ChapterRole == cognitive.ChapterRoleOpeningThesis {
					continue
				}
				for fIdx := range chapters[chIdx].Files {
					pFile := &chapters[chIdx].Files[fIdx]
					if len(pFile.CompanionFiles) >= maxCompanions {
						continue
					}
					if isVendoredPath(u.Path) && (!isVendoredPath(pFile.Path) || vendoredRootPrefix(u.Path) != vendoredRootPrefix(pFile.Path)) {
						continue
					}
					var prio int
					if thematic {
						prio = thematicOutboundPriority(u, pFile.Path, primaryImports[pFile.Path], callAdj, basenameCount)
					} else {
						prio = explicitPairPriority(u.Path, u.Imports, primaryImports[pFile.Path], pFile.Path, basenameCount)
						if prio == 0 && hasAstEdge(u, pFile.Path, primaryImports[pFile.Path], callAdj, basenameCount) {
							prio = astEdgeCompanionPriority
						}
					}
					if prio != targetPrio {
						continue
					}
					depth := commonDirDepth(u.Path, pFile.Path)
					uSub, pSub := subsystemIndexOf(u.Path), subsystemIndexOf(pFile.Path)
					// A declared conjugate or file-level outbound import outranks directory and subsystem locality:
					// an include/ <-> src/ split must not hide a primary's own header.
					if prio < importEdgeCompanionPriority && (depth <= 0 || uSub < 0 || uSub != pSub) {
						continue
					}
					score := prio + depth*100 - len(pFile.CompanionFiles)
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
	if passLimit > 1 {
		for _, u := range unselected {
			if mounted[u.Path] {
				continue
			}
			bestChIdx, bestFileIdx := -1, -1
			bestScore := -1

			for chIdx := range chapters {
				if len(chapters) >= 3 && chapters[chIdx].ChapterRole == cognitive.ChapterRoleOpeningThesis {
					continue
				}
				for fIdx := range chapters[chIdx].Files {
					pFile := &chapters[chIdx].Files[fIdx]
					if len(pFile.CompanionFiles) >= maxCompanions {
						continue
					}
					if isVendoredPath(u.Path) && (!isVendoredPath(pFile.Path) || vendoredRootPrefix(u.Path) != vendoredRootPrefix(pFile.Path)) {
						continue
					}
					depth := commonDirDepth(u.Path, pFile.Path)
					if depth <= 0 {
						continue
					}
					uSub, pSub := subsystemIndexOf(u.Path), subsystemIndexOf(pFile.Path)
					if subsystemExists {
						if uSub != pSub {
							continue
						}
						if uSub < 0 && depth < 2 {
							continue
						}
					}
					score := depth*100 - len(pFile.CompanionFiles)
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

// explicitPairPriority reports the strongest declared file-level relation between a candidate and a primary file:
// a header/impl conjugate (co-located, or split across trees such as include/ <-> src/ and proven by an include/import
// edge in either direction) ranks above a plain outbound import; bare package-directory fallbacks never qualify to
// bypass locality gates.
func explicitPairPriority(uPath string, uImports, pImports []string, pPath string, basenameCount map[string]int) int {
	if conjugateHeaderImplPair(uPath, pPath) {
		return conjugatePairCompanionPriority
	}
	outbound := false
	for _, imp := range pImports {
		if classifyImportMatch(imp, pPath, uPath, basenameCount) == importMatchDeclaredFile {
			outbound = true
			break
		}
	}
	if !sameStemHeaderImpl(uPath, pPath) {
		if outbound {
			if isSameDirStemPrefixPair(pPath, uPath) {
				return stemPrefixImportCompanionPriority
			}
			return importEdgeCompanionPriority
		}
		return 0
	}
	// The same stem in another tree is a namesake until an include/import edge makes it a conjugate.
	if outbound {
		return conjugatePairCompanionPriority
	}
	for _, imp := range uImports {
		if classifyImportMatch(imp, uPath, pPath, basenameCount) == importMatchDeclaredFile {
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

type importMatchKind int

const (
	importMatchNone importMatchKind = iota
	// importMatchPackageDir matches a bare non-generic package segment (kept inside locality gates).
	importMatchPackageDir
	// importMatchDeclaredFile matches a resolved relative path, path-qualified file/module, or co-located/unique basename.
	importMatchDeclaredFile
)

// importMatchesFile reports whether the specifier `imp`, written in `importerPath`, resolves to `filePath`.
func importMatchesFile(imp, importerPath, filePath string, basenameCount map[string]int) bool {
	return classifyImportMatch(imp, importerPath, filePath, basenameCount) != importMatchNone
}

func classifyImportMatch(rawImp, importerPath, filePath string, basenameCount map[string]int) importMatchKind {
	trimmed := strings.TrimSpace(rawImp)
	// System angle-bracket headers (<time.h>, <stdio.h>) belong to the toolchain, never repo-local files.
	if strings.HasPrefix(trimmed, "<") && strings.HasSuffix(trimmed, ">") {
		return importMatchNone
	}
	imp := strings.Trim(trimmed, "\"'")
	if imp == "" || filePath == "" {
		return importMatchNone
	}

	cleanTarget := strings.TrimPrefix(path.Clean(filePath), "/")
	lowerTarget := strings.ToLower(cleanTarget)
	targetDir := path.Dir(cleanTarget)
	if targetDir == "." {
		targetDir = ""
	}
	lowerTargetDir := strings.ToLower(targetDir)
	targetNoExt := strings.TrimSuffix(cleanTarget, path.Ext(cleanTarget))
	lowerTargetNoExt := strings.ToLower(targetNoExt)

	cleanImporter := strings.TrimPrefix(path.Clean(importerPath), "/")
	importerDir := path.Dir(cleanImporter)
	if importerDir == "." {
		importerDir = ""
	}

	// Relative specifiers resolve strictly against the importer's directory so ../common/util.h in pkgA
	// never aliases pkgB/common/util.h.
	if strings.HasPrefix(imp, "./") || strings.HasPrefix(imp, "../") {
		resolved := strings.TrimPrefix(path.Clean(path.Join(importerDir, imp)), "/")
		if resolved == "" || resolved == "." || strings.HasPrefix(resolved, "../") {
			return importMatchNone
		}
		lowerResolved := strings.ToLower(resolved)
		if strings.EqualFold(cleanTarget, resolved) || (path.Ext(resolved) == "" && strings.EqualFold(targetNoExt, resolved)) {
			return importMatchDeclaredFile
		}
		if path.Ext(resolved) == "" &&
			(strings.HasPrefix(lowerTarget, lowerResolved+"/index.") ||
				strings.EqualFold(cleanTarget, resolved+"/__init__.py") ||
				strings.EqualFold(cleanTarget, resolved+"/mod.rs") ||
				strings.EqualFold(targetDir, resolved)) {
			return importMatchDeclaredFile
		}
		return importMatchNone
	}

	// Alias and namespace prefixes (@/lib/auth, ~/utils, crate::foo::bar).
	mod := strings.TrimPrefix(strings.TrimPrefix(strings.ReplaceAll(imp, "::", "/"), "@/"), "~/")
	mod = strings.Trim(mod, "/")
	if mod == "" {
		return importMatchNone
	}
	lowerMod := strings.ToLower(mod)

	// Path-qualified specifier (Go packages, nested TS/alias barrels, C/C++ subdir headers).
	if strings.Contains(mod, "/") {
		if strings.EqualFold(cleanTarget, mod) || strings.HasSuffix(lowerTarget, "/"+lowerMod) {
			return importMatchDeclaredFile
		}
		if path.Ext(mod) == "" {
			if strings.EqualFold(targetNoExt, mod) || strings.HasSuffix(lowerTargetNoExt, "/"+lowerMod) {
				return importMatchDeclaredFile
			}
			if lowerTargetDir != "" && (lowerTargetDir == lowerMod ||
				strings.HasSuffix(lowerTargetDir, "/"+lowerMod) ||
				strings.HasSuffix(lowerMod, "/"+lowerTargetDir)) {
				return importMatchDeclaredFile
			}
			// Monorepo Go import (e.g. github.com/org/repo/internal/cognitive vs services/sidecar/internal/cognitive/types.go).
			modSegs := strings.Split(lowerMod, "/")
			dirSegs := strings.Split(lowerTargetDir, "/")
			if len(modSegs) >= 2 && len(dirSegs) >= 2 &&
				modSegs[len(modSegs)-1] == dirSegs[len(dirSegs)-1] &&
				modSegs[len(modSegs)-2] == dirSegs[len(dirSegs)-2] {
				return importMatchDeclaredFile
			}
			if last := path.Base(lowerMod); last != "" {
				if _, generic := genericImportDirSegments[last]; !generic && lowerTargetDir != "" {
					for _, seg := range dirSegs {
						if seg == last {
							return importMatchPackageDir
						}
					}
				}
			}
		}
		return importMatchNone
	}

	// Bare basename match: co-located with importer, or unique non-vendored non-system header across the repo tree.
	if strings.EqualFold(path.Base(cleanTarget), mod) {
		if importerDir == targetDir {
			return importMatchDeclaredFile
		}
		if basenameCount[lowerMod] == 1 && !standardSystemHeaderBasenames[lowerMod] && !isVendoredPath(cleanTarget) {
			return importMatchDeclaredFile
		}
		return importMatchNone
	}

	// Dotted module specifier (e.g. Python app.models.user -> app/models/user.py or app/models/user/__init__.py).
	if strings.Contains(mod, ".") && path.Ext(cleanTarget) != "" {
		dottedSlash := strings.ToLower(strings.ReplaceAll(mod, ".", "/"))
		if lowerTargetNoExt == dottedSlash || strings.HasSuffix(lowerTargetNoExt, "/"+dottedSlash) ||
			lowerTargetDir == dottedSlash || strings.HasSuffix(lowerTargetDir, "/"+dottedSlash) {
			return importMatchDeclaredFile
		}
	}

	if path.Ext(mod) != "" {
		return importMatchNone
	}
	if _, generic := genericImportDirSegments[lowerMod]; generic {
		return importMatchNone
	}
	for _, seg := range strings.Split(lowerTargetDir, "/") {
		if seg != "" && seg == lowerMod {
			return importMatchPackageDir
		}
	}
	return importMatchNone
}

func buildRepoBasenameCount(m *RepoMap, fallback []FileMap) map[string]int {
	var leaves []FileMap
	switch {
	case m != nil && m.Tree != nil:
		leaves = m.Tree.LeafFiles()
	case m != nil && len(m.Files) > 0:
		leaves = m.Files
	default:
		leaves = fallback
	}
	counts := make(map[string]int, len(leaves))
	for _, lf := range leaves {
		counts[strings.ToLower(path.Base(lf.Path))]++
	}
	return counts
}
