package pipelineb

import (
	"path"
	"sort"
	"strings"

	"github.com/opengits/worker-sidecar/internal/cognitive"
	"github.com/opengits/worker-sidecar/internal/mdpat"
)

const (
	overviewDocBonus            = 200
	overviewEntryBonus          = 180
	overviewFacadeBonus         = 60
	overviewTestPenalty         = 100
	overviewDeepInternalPen     = 120
	deepHotBonusHigh            = 120
	deepHotBonusMid             = 60
	deepLocBonus                = 60
	deepSpecBonus               = 150
	facadeExportThreshold       = 6
	cheatsheetExampleBonus      = 500
	cheatsheetPublicFacadeBonus = 380
	cheatsheetConfigBonus       = 100
	cheatsheetDeepInternalPen   = 200
	cheatsheetTestPenalty       = 250
)

func scoreSubtreeFileWithPreset(f FileMap, teachingDepth string, stylePreset string, thematic bool) int {
	score := scoreSubtreeFile(f, teachingDepth, thematic)
	if stylePreset != StylePresetCheatsheet {
		return score
	}
	if isExamplePath(f.Path) {
		score += cheatsheetExampleBonus
	}
	if isPublicFacadeEntry(f.Path) || (len(f.Exports) >= facadeExportThreshold && !isDeepInternalPath(f.Path)) {
		score += cheatsheetPublicFacadeBonus
	}
	if f.IsConfig && !thematic {
		score += cheatsheetConfigBonus
	}
	if isDeepInternalPath(f.Path) && !isExamplePath(f.Path) {
		score -= cheatsheetDeepInternalPen
	}
	if f.IsTest {
		score -= cheatsheetTestPenalty
	}
	return score
}

// filterChapterCandidateFiles restricts Depth-2 chapter candidate slots to the exact
// code/doc domain accepted by SanitizeAndIntersectOutline so configs never consume chapter budget.
func filterChapterCandidateFiles(files []FileMap, patterns cognitive.Patterns) []FileMap {
	out := make([]FileMap, 0, len(files))
	for _, f := range files {
		if f.IsTest || mdpat.IsRunRecordDump(f.Path) {
			continue
		}
		if patterns == nil {
			if !f.IsConfig {
				out = append(out, f)
			}
			continue
		}
		if patterns.IsNonContentDir(f.Path) ||
			patterns.IsNonContentFile(f.Path) ||
			patterns.IsBinaryOrArchiveFile(f.Path) ||
			patterns.IsTestFile(f.Path) {
			continue
		}
		if patterns.IsCodeFile(f.Path) || patterns.IsDocFile(f.Path) {
			out = append(out, f)
		}
	}
	return out
}

func scoreSubtreeFile(f FileMap, teachingDepth string, thematic bool) int {
	score := 0
	if thematic {
		if f.IsDoc {
			if f.LOC < thematicStubDocMinLOC {
				score -= 300
			} else {
				score -= 200
			}
		} else if !f.IsTest && !f.IsConfig {
			// Keep production source above stub docs or config files when AST fields were not extracted.
			score += 40
			if f.LOC >= thematicStubDocMinLOC {
				score += 20
			}
		}
	}
	if f.IsDoc && !thematic {
		score += 500
	}
	switch f.Layer {
	case LayerFoundation:
		score += 150
	case LayerPipeline:
		score += 100
	case LayerInterface:
		score += 80
	}
	expCount := len(f.Exports)
	if expCount > 12 {
		expCount = 12
	}
	score += expCount * 10

	if f.Hotness > 100 {
		score += 100
	} else if f.Hotness > 0 {
		score += f.Hotness
	}
	if !f.IsTest && !f.IsDoc && !f.IsConfig {
		switch {
		case f.LOC >= 8000:
			score += 45
		case f.LOC >= 1500:
			score += 70
		case f.LOC >= 700:
			score += 60
		case f.LOC >= 300:
			score += 45
		case f.LOC >= 50:
			score += 30
		}
		if isPackageEponymousFile(f.Path) {
			score += 40
		} else if isEntrypointPath(f.Path) {
			score += 25
		}
	} else if f.LOC >= 50 && f.LOC <= 800 {
		score += 30
	}
	if f.IsTest {
		score -= 150
	}
	switch teachingDepth {
	case TeachingDepthOverview:
		if f.IsDoc {
			score += overviewDocBonus
		}
		if isEntrypointPath(f.Path) {
			score += overviewEntryBonus
		}
		if len(f.Exports) >= facadeExportThreshold {
			score += overviewFacadeBonus
		}
		if f.IsTest {
			score -= overviewTestPenalty
		}
		if isDeepInternalPath(f.Path) {
			score -= overviewDeepInternalPen
		}
	case TeachingDepthDeep:
		if !f.IsTest {
			if f.Hotness >= 60 {
				score += deepHotBonusHigh
			} else if f.Hotness >= 30 {
				score += deepHotBonusMid
			}
			if f.LOC >= 300 {
				score += deepLocBonus
			}
		}
		if isSpecInvariantPath(f.Path) {
			score += deepSpecBonus
		}
	}
	return score
}

func isEntrypointPath(p string) bool {
	base := path.Base(p)
	return strings.HasPrefix(base, "index.") ||
		strings.HasPrefix(base, "main.") ||
		base == "lib.rs" ||
		base == "mod.rs" ||
		base == "__init__.py"
}

func hasNamedPathSegment(p string, names ...string) bool {
	parts := strings.Split(strings.ToLower(path.Clean(strings.ReplaceAll(p, "\\", "/"))), "/")
	for _, seg := range parts {
		for _, want := range names {
			if seg == want {
				return true
			}
		}
	}
	return false
}

func isExamplePath(p string) bool {
	return hasNamedPathSegment(p, "examples", "example", "demo", "demos", "quickstart", "samples")
}

func isPublicFacadeEntry(p string) bool {
	if isEntrypointPath(p) {
		return true
	}
	if isDeepInternalPath(p) {
		return false
	}
	base := strings.ToLower(path.Base(p))
	stem := strings.TrimSuffix(base, path.Ext(base))
	switch stem {
	case "api", "client", "sdk", "cli", "app", "server", "router", "routes", "exports", "public", "types", "schema", "config":
		return true
	default:
		return false
	}
}

func isDeepInternalPath(p string) bool {
	if strings.Contains(p, "/internal/") ||
		strings.HasPrefix(p, "internal/") ||
		strings.Contains(p, "/.internal/") {
		return true
	}
	return strings.Count(p, "/") >= 4
}

// Split basename on . - _ tokens so "inspect" never false-matches "spec".
func isSpecInvariantPath(p string) bool {
	base := path.Base(p)
	for _, tok := range strings.FieldsFunc(base, func(r rune) bool {
		return r == '.' || r == '-' || r == '_'
	}) {
		switch tok {
		case "spec", "specs", "specification", "invariant", "invariants":
			return true
		}
	}
	return false
}

func sortSubtreeFilesForContext(files []FileMap, teachingDepth string, stylePreset string, thematic bool) []FileMap {
	sorted := make([]FileMap, len(files))
	copy(sorted, files)
	sort.SliceStable(sorted, func(i, j int) bool {
		si := scoreSubtreeFileWithPreset(sorted[i], teachingDepth, stylePreset, thematic)
		sj := scoreSubtreeFileWithPreset(sorted[j], teachingDepth, stylePreset, thematic)
		if si != sj {
			return si > sj
		}
		return sorted[i].Path < sorted[j].Path
	})
	return sorted
}

func sortSubtreeFilesByRelevance(files []FileMap, teachingDepth string, thematic bool) []FileMap {
	return sortSubtreeFilesForContext(files, teachingDepth, "", thematic)
}

// Limit mixed subtrees to 1 doc per chapter via FIFO deferral so doc clusters never crowd out source files.
func chunkFilesIntoOutlineChapters(files []FileMap, chunkSize int) []cognitive.OutlineChapter {
	if len(files) == 0 {
		return nil
	}
	if chunkSize <= 0 {
		chunkSize = drillChapterFileCap
	}

	hasDoc, hasCode := false, false
	for _, f := range files {
		if f.IsDoc {
			hasDoc = true
		} else {
			hasCode = true
		}
	}
	if !hasDoc || !hasCode {
		return sequentialChunk(files, chunkSize)
	}
	codePerChunk := chunkSize - 1
	if codePerChunk < 1 {
		codePerChunk = 1
	}
	docPaths := make(map[string]bool)
	for _, f := range files {
		if f.IsDoc {
			docPaths[f.Path] = true
		}
	}

	var res []cognitive.OutlineChapter
	var deferred []FileMap
	var cur []cognitive.ChapterFile
	curHasDoc := false

	flush := func() {
		if len(cur) == 0 {
			return
		}
		if !curHasDoc && len(deferred) > 0 {
			cur = append(cur, cognitive.ChapterFile{Path: deferred[0].Path})
			deferred = deferred[1:]
			curHasDoc = true
		}
		res = append(res, cognitive.OutlineChapter{Files: cur})
		cur = nil
		curHasDoc = false
	}

	for _, f := range files {
		if f.IsDoc {
			if curHasDoc || len(deferred) > 0 {
				deferred = append(deferred, f)
				continue
			}
			cur = append(cur, cognitive.ChapterFile{Path: f.Path})
			curHasDoc = true
			continue
		}
		if len(cur) >= codePerChunk+boolToInt(curHasDoc) {
			flush()
		}
		cur = append(cur, cognitive.ChapterFile{Path: f.Path})
	}
	flush()

	return backfillCodeIntoUnderfilledChunks(res, chunkSize, docPaths)
}

func backfillCodeIntoUnderfilledChunks(res []cognitive.OutlineChapter, chunkSize int, docPaths map[string]bool) []cognitive.OutlineChapter {
	for i := 0; i+1 < len(res); i++ {
		for len(res[i].Files) < chunkSize {
			donors := res[i+1].Files
			firstCode, codeInDonor := -1, 0
			for k, f := range donors {
				if !docPaths[f.Path] {
					if firstCode < 0 {
						firstCode = k
					}
					codeInDonor++
				}
			}
			if firstCode < 0 || codeInDonor <= 1 {
				break
			}
			res[i].Files = append(res[i].Files, donors[firstCode])
			res[i+1].Files = append(donors[:firstCode:firstCode], donors[firstCode+1:]...)
		}
	}
	return res
}

func sequentialChunk(files []FileMap, chunkSize int) []cognitive.OutlineChapter {
	var res []cognitive.OutlineChapter
	for i := 0; i < len(files); i += chunkSize {
		end := i + chunkSize
		if end > len(files) {
			end = len(files)
		}
		var cfiles []cognitive.ChapterFile
		for _, f := range files[i:end] {
			cfiles = append(cfiles, cognitive.ChapterFile{Path: f.Path})
		}
		res = append(res, cognitive.OutlineChapter{Files: cfiles})
	}
	return res
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func docParentDensity(p string, density map[string]int) int {
	parent := ""
	if idx := strings.LastIndex(p, "/"); idx >= 0 {
		parent = p[:idx]
	}
	return density[parent]
}

func capFiles(files []FileMap, cap int, thematic bool) []FileMap {
	if len(files) <= cap {
		return files
	}
	byTop := map[string][]FileMap{}
	var order []string
	for _, f := range files {
		seg := subSegment(f.Path)
		if _, ok := byTop[seg]; !ok {
			order = append(order, seg)
		}
		byTop[seg] = append(byTop[seg], f)
	}
	out := make([]FileMap, 0, cap)
	if !thematic && cap > 0 {
		density := make(map[string]int)
		for _, f := range files {
			if f.IsDoc {
				continue
			}
			parts := strings.Split(f.Path, "/")
			for i := 0; i < len(parts); i++ {
				density[strings.Join(parts[:i], "/")]++
			}
		}
		bestIdx := -1
		bestDensity := -1
		for i, f := range files {
			if !f.IsDoc {
				continue
			}
			if d := docParentDensity(f.Path, density); d > bestDensity {
				bestDensity = d
				bestIdx = i
			}
		}
		if bestIdx >= 0 {
			out = append(out, files[bestIdx])
		}
	}
	taken := map[string]bool{}
	var skippedDocs []FileMap
	docTaken := false
	hasNonDoc := false
	for _, f := range files {
		if !f.IsDoc {
			hasNonDoc = true
			break
		}
	}
	for _, f := range out {
		taken[f.Path] = true
		if f.IsDoc {
			docTaken = true
		}
	}
	idx := make(map[string]int, len(order))
	for len(out) < cap {
		progressed := false
		for _, seg := range order {
			if len(out) >= cap {
				break
			}
			list := byTop[seg]
			i := idx[seg]
			if i < len(list) {
				if !taken[list[i].Path] {
					if list[i].IsDoc && docTaken && hasNonDoc {
						skippedDocs = append(skippedDocs, list[i])
					} else {
						out = append(out, list[i])
					}
					taken[list[i].Path] = true
					if list[i].IsDoc {
						docTaken = true
					}
				}
				idx[seg] = i + 1
				progressed = true
			}
		}
		if !progressed {
			break
		}
	}
	for _, f := range skippedDocs {
		if len(out) >= cap {
			break
		}
		out = append(out, f)
	}
	return out
}

func subSegment(rel string) string {
	rest := rel
	if i := strings.IndexByte(rest, '/'); i >= 0 {
		rest = rest[i+1:]
	}
	if i := strings.IndexByte(rest, '/'); i > 0 {
		return rest[:i]
	}
	return "(root)"
}
