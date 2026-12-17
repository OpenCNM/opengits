package transcription

import (
	"context"
	"fmt"
	"log"
	"path"
	"regexp"
	"strconv"
	"strings"
	"sync"

	"github.com/opengits/worker-sidecar/internal/armor"
	"github.com/opengits/worker-sidecar/internal/chapter"
	"github.com/opengits/worker-sidecar/internal/cognitive"
	"github.com/opengits/worker-sidecar/internal/mdpat"
	"github.com/opengits/worker-sidecar/internal/pipeline"
	"github.com/opengits/worker-sidecar/internal/platform/client"
	"github.com/opengits/worker-sidecar/internal/platform/metrics"
)

type GroundingGateOutcome string

const (
	GroundingPassed       GroundingGateOutcome = "passed"
	GroundingSlotRepaired GroundingGateOutcome = "slot_repaired"
	GroundingRewritten    GroundingGateOutcome = "rewritten"
	GroundingRejected     GroundingGateOutcome = "rejected"
)

type GroundingLedger struct {
	DocPath       string
	CallID        string
	RewriteCallID string
	Outcome       GroundingGateOutcome
	AnchorsIn     int
	Grounded      int
	Disambiguated int
	Snapped       int
	Invalid       int
	Retries       int
	Slots         int
	Report        cognitive.GroundingReport
	MainAnchored  int
	DeepAnchored  int
	DeepBlocks    int
	DeepDives     int
	DenseParas    int
	BriefState    string
	StylePackID   string
	PolishState   string
	StyleSlop     armor.StyleSlopMetrics
}

func normalizeStylePackMetricLabel(packID string) string {
	trimmed := strings.ToLower(strings.TrimSpace(packID))
	if trimmed == "" {
		return "none"
	}
	return trimmed
}

// recordStyleSlopMetrics aggregates read-only prose slop counters into the sidecar metrics snapshot
// keyed by StylePack ID so per-pack regressions can be observed with zero DB write overhead.
func recordStyleSlopMetrics(packID string, slop armor.StyleSlopMetrics) {
	label := normalizeStylePackMetricLabel(packID)
	metrics.IncLabel("transcription.style_slop.chapters", label)
	if slop.ProseUnits > 0 {
		metrics.Add("transcription.style_slop.prose_units{"+label+"}", uint64(slop.ProseUnits))
	}
	if slop.NegParallelismCount > 0 {
		metrics.Add("transcription.style_slop.neg_parallelism{"+label+"}", uint64(slop.NegParallelismCount))
	}
	if slop.PreachyTailCount > 0 {
		metrics.Add("transcription.style_slop.preachy_tails{"+label+"}", uint64(slop.PreachyTailCount))
	}
	if slop.FillerPhraseCount > 0 {
		metrics.Add("transcription.style_slop.fillers{"+label+"}", uint64(slop.FillerPhraseCount))
	}
	if slop.MaxBoldLeadBulletRun > 3 {
		metrics.IncLabel("transcription.style_slop.bold_run_gt3", label)
	}
}

func (l GroundingLedger) LogLine() string {
	polishState := strings.TrimSpace(l.PolishState)
	if polishState == "" {
		polishState = "skipped"
	}
	return fmt.Sprintf(
		"[grounding] doc=%s call=%s rewrite_call=%s outcome=%s anchors_in=%d grounded=%d disambiguated=%d snapped=%d invalid=%d retries=%d slots=%d main_anchored=%d deep_anchored=%d deep_blocks=%d deep_dives=%d dense_paras=%d brief_state=%s style_pack=%s polish_state=%s prose_units=%d slop_neg_par=%.2f slop_bold_run=%d slop_list_ratio=%.3f slop_preachy_tails=%d slop_fillers=%.2f slop_emdash=%.2f slop_para_sd=%.2f",
		l.DocPath, l.CallID, l.RewriteCallID, l.Outcome,
		l.AnchorsIn, l.Grounded, l.Disambiguated, l.Snapped, l.Invalid, l.Retries, l.Slots,
		l.MainAnchored, l.DeepAnchored, l.DeepBlocks, l.DeepDives, l.DenseParas, l.BriefState,
		normalizeStylePackMetricLabel(l.StylePackID), polishState,
		l.StyleSlop.ProseUnits, l.StyleSlop.NegParallelismPerK, l.StyleSlop.MaxBoldLeadBulletRun,
		l.StyleSlop.ListLineRatio, l.StyleSlop.PreachyTailCount, l.StyleSlop.FillerPhrasePerK,
		l.StyleSlop.EmDashPerK, l.StyleSlop.ParaLenStdDevNorm,
	)
}

func groundingHasHallucination(report cognitive.GroundingReport) bool {
	return len(report.HallucinatedFiles) > 0 || len(report.HallucinatedSymbols) > 0 || len(report.UnverifiedSnippets) > 0
}

type GroundingRejectError struct {
	DocPath             string
	HallucinatedFiles   []string
	HallucinatedSymbols []cognitive.SymbolClaim
	UnverifiedSnippets  []cognitive.SnippetGroundingError
	ResidualSlots       []armor.ResidualSlot
}

func (e *GroundingRejectError) Error() string {
	parts := make([]string, 0, len(e.HallucinatedFiles)+len(e.HallucinatedSymbols)+len(e.UnverifiedSnippets)+len(e.ResidualSlots))
	for _, f := range e.HallucinatedFiles {
		parts = append(parts, fmt.Sprintf("file '%s' not in repository", f))
	}
	for _, s := range e.HallucinatedSymbols {
		parts = append(parts, fmt.Sprintf("symbol '%s' not declared in '%s'", s.Symbol, s.File))
	}
	for _, u := range e.UnverifiedSnippets {
		parts = append(parts, fmt.Sprintf("unverified snippet in '%s': %s", u.File, u.Reason))
	}
	for _, r := range e.ResidualSlots {
		parts = append(parts, fmt.Sprintf("unhydrated code slot remains (block #%d, %s)", r.BlockIndex, r.Kind))
	}
	return fmt.Sprintf("hallucinations persist after rewrite for %s: %s", e.DocPath, strings.Join(parts, "; "))
}

func buildGroundingIndexWithDeps(
	ctx context.Context,
	archiveRoot, graphDir, owner, repo, sha, branch string,
	chapterFilePaths []string,
	snippets []armor.ArmorAllocatedSnippet,
	graphRepo cognitive.GraphArtifactRepo,
	extractSymbols func(content, filePath string) []cognitive.SymbolEntry,
) cognitive.GroundingIndex {
	if graphRepo != nil && graphDir != "" && owner != "" && repo != "" && sha != "" {
		if lz, err := cognitive.OpenSemanticGraphArtifactLazy(graphDir, owner, repo, sha); err == nil {
			_ = lz.Close()
		} else if _, lerr := cognitive.LoadSemanticGraphArtifact(graphDir, owner, repo, sha); lerr != nil {
			if persisted, derr := graphRepo.LoadArtifact(ctx, owner, repo, sha); derr == nil && persisted != nil {
				_, _ = cognitive.SaveSemanticGraphArtifact(graphDir, owner, repo, sha, persisted)
			}
		}
	}

	idx := buildGroundingIndex(graphDir, owner, repo, sha, chapterFilePaths)
	snippetByPath := make(map[string]string, len(snippets))
	for _, s := range snippets {
		cleanP, _ := mdpat.SplitPathAnchor(s.Path)
		if cleanP != "" && s.Snippet != "" && snippetByPath[cleanP] == "" {
			snippetByPath[cleanP] = s.Snippet
		}
	}

	if archiveRoot != "" && owner != "" && repo != "" {
		var archiveCache sync.Map
		idx.ReadFile = func(cleanPath string) (string, bool) {
			cleanP, _ := mdpat.SplitPathAnchor(cleanPath)
			if cleanP == "" {
				cleanP = strings.TrimLeft(strings.ReplaceAll(cleanPath, "\\", "/"), "/")
			}
			if cleanP == "" {
				return "", false
			}
			if cached, ok := archiveCache.Load(cleanP); ok {
				raw, _ := cached.(string)
				return raw, raw != ""
			}
			var raw string
			for _, ref := range []string{sha, branch} {
				if ref == "" {
					continue
				}
				if raw = chapter.ReadLocalArchiveFile(archiveRoot, owner, repo, ref, cleanP); raw != "" {
					break
				}
			}
			if raw == "" {
				raw = snippetByPath[cleanP]
			}
			archiveCache.Store(cleanP, raw)
			return raw, raw != ""
		}
	} else if len(snippetByPath) > 0 {
		idx.FileContents = snippetByPath
	}

	if extractSymbols == nil || len(chapterFilePaths) == 0 && len(snippets) == 0 {
		return idx
	}

	candSet := make(map[string]bool, len(chapterFilePaths)+len(snippets))
	var candPaths []string
	for _, rawP := range chapterFilePaths {
		cleanP, _ := mdpat.SplitPathAnchor(rawP)
		if cleanP != "" && !candSet[cleanP] {
			candSet[cleanP] = true
			candPaths = append(candPaths, cleanP)
		}
	}
	for cleanP := range snippetByPath {
		if !candSet[cleanP] {
			candSet[cleanP] = true
			candPaths = append(candPaths, cleanP)
		}
	}

	newFileSymbols := make(map[string][]cognitive.SymbolEntry)
	for _, cleanP := range candPaths {
		if len(idx.SymbolsByFile[cleanP]) > 0 {
			continue
		}
		var raw string
		if idx.ReadFile != nil {
			if cachedRaw, ok := idx.ReadFile(cleanP); ok {
				raw = cachedRaw
			}
		}
		if raw == "" {
			raw = snippetByPath[cleanP]
		}
		if raw == "" {
			continue
		}
		syms := extractSymbols(raw, cleanP)
		if len(syms) == 0 {
			continue
		}
		if idx.SymbolsByFile == nil {
			idx.SymbolsByFile = make(map[string][]cognitive.SymbolEntry)
		}
		idx.SymbolsByFile[cleanP] = syms
		newFileSymbols[cleanP] = syms
	}

	if len(newFileSymbols) > 0 {
		if incRepo, ok := graphRepo.(cognitive.IncrementalGraphRepo); ok && owner != "" && repo != "" && sha != "" {
			if merged, err := incRepo.MergeFileSymbols(ctx, owner, repo, sha, newFileSymbols); err == nil && merged != nil && graphDir != "" {
				_, _ = cognitive.SaveSemanticGraphArtifact(graphDir, owner, repo, sha, merged)
			}
		}
	}
	return idx
}

// Prefers full-repo semantic graph to avoid false hallucinations; missing/corrupt graph fails open to chapter files.
func buildGroundingIndex(graphDir, owner, repo, sha string, chapterFilePaths []string) cognitive.GroundingIndex {
	if graphDir == "" || owner == "" || repo == "" || sha == "" {
		return cognitive.GroundingIndex{Paths: append([]string(nil), chapterFilePaths...)}
	}
	if lz, lerr := cognitive.OpenSemanticGraphArtifactLazy(graphDir, owner, repo, sha); lerr == nil {
		idx, ierr := groundingIndexFromLazy(lz, chapterFilePaths, graphDir, owner, repo, sha)
		_ = lz.Close()
		if ierr == nil {
			return idx
		}
	}
	artifact, err := cognitive.LoadSemanticGraphArtifact(graphDir, owner, repo, sha)
	if err != nil || artifact == nil {
		log.Printf("[grounding] semantic graph artifact unavailable for %s/%s@%s, fail-open to chapter file scope: %v", owner, repo, sha, err)
		return cognitive.GroundingIndex{Paths: append([]string(nil), chapterFilePaths...)}
	}
	paths := make([]string, 0, len(artifact.Nodes)+len(chapterFilePaths))
	seen := make(map[string]bool, len(artifact.Nodes)+len(chapterFilePaths))
	for _, node := range artifact.Nodes {
		if node.Path != "" && !seen[node.Path] {
			seen[node.Path] = true
			paths = append(paths, node.Path)
		}
	}
	for _, p := range chapterFilePaths {
		if p != "" && !seen[p] {
			seen[p] = true
			paths = append(paths, p)
		}
	}
	return cognitive.GroundingIndex{Paths: paths, SymbolsByFile: artifact.SymbolsByFile}
}

// Missing or v2 call edges return nil so symbol ranking falls back cleanly to declaration order.
func loadChapterCallEdges(graphDir, owner, repo, sha string) []cognitive.CallEdge {
	if graphDir == "" || owner == "" || repo == "" || sha == "" {
		return nil
	}
	lz, err := cognitive.OpenSemanticGraphArtifactLazy(graphDir, owner, repo, sha)
	if err != nil {
		return nil
	}
	defer func() {
		_ = lz.Close()
	}()
	edges, err := lz.CallEdges()
	if err != nil {
		return nil
	}
	return edges
}

func groundingIndexFromLazy(lz *cognitive.LazyArtifact, chapterFilePaths []string, graphDir, owner, repo, sha string) (cognitive.GroundingIndex, error) {
	nodes, err := lz.Nodes()
	if err != nil {
		return cognitive.GroundingIndex{}, err
	}
	paths := make([]string, 0, len(nodes)+len(chapterFilePaths))
	seen := make(map[string]bool, len(nodes)+len(chapterFilePaths))
	for _, node := range nodes {
		if node.Path != "" && !seen[node.Path] {
			seen[node.Path] = true
			paths = append(paths, node.Path)
		}
	}
	wantChapterFiles := make(map[string]bool, len(chapterFilePaths)*2)
	for _, p := range chapterFilePaths {
		if p != "" && !seen[p] {
			seen[p] = true
			paths = append(paths, p)
		}
		if clean, _ := mdpat.SplitPathAnchor(p); clean != "" {
			wantChapterFiles[clean] = true
		}
		if p != "" {
			wantChapterFiles[p] = true
		}
	}

	// Only eagerly decode symbols for this chapter's files; external files load on demand
	// via LookupFileSymbols instead of issuing O(repoFiles) pread + json.Unmarshal per chapter.
	lazyFiles := make(map[string]bool)
	for _, f := range lz.Files() {
		lazyFiles[f] = true
	}
	symbolsByFile := make(map[string][]cognitive.SymbolEntry, len(wantChapterFiles))
	for f := range wantChapterFiles {
		if !lazyFiles[f] {
			continue
		}
		entries, serr := lz.SymbolsForFile(f)
		if serr != nil {
			return cognitive.GroundingIndex{}, serr
		}
		symbolsByFile[f] = entries
	}

	// Readers of SymbolsByFile take no lock, so it is never written after construction: a lazy load
	// keeps its result in a memo that only this lookup touches, under its own mutex.
	memo := make(map[string][]cognitive.SymbolEntry)
	var lookupMu sync.Mutex
	lookupMiss := make(map[string]bool)
	lookupFn := func(file string) []cognitive.SymbolEntry {
		if !lazyFiles[file] {
			return nil
		}
		lookupMu.Lock()
		defer lookupMu.Unlock()
		if cached, ok := memo[file]; ok {
			return cached
		}
		if lookupMiss[file] {
			return nil
		}
		l, lerr := cognitive.OpenSemanticGraphArtifactLazy(graphDir, owner, repo, sha)
		if lerr != nil {
			lookupMiss[file] = true
			return nil
		}
		entries, serr := l.SymbolsForFile(file)
		_ = l.Close()
		if serr != nil {
			lookupMiss[file] = true
			return nil
		}
		memo[file] = entries
		return entries
	}

	return cognitive.GroundingIndex{
		Paths:             paths,
		SymbolsByFile:     symbolsByFile,
		LookupFileSymbols: lookupFn,
	}, nil
}

var resolvedFenceSymbolRe = regexp.MustCompile("(?m)^[ \\t]{0,3}(?:`{3,}|~{3,})[a-zA-Z0-9_-]*[ \\t]*(?://|#|--)[ \\t]*([^\\s#]+)#([a-zA-Z0-9_$]+)(?:[ \\t]+\\([Ll](\\d+)(?:(?:[ \\t]*-[ \\t]*|[ \\t]*:[ \\t]*)[Ll]?(\\d+))?\\))?(?:[ \\t]+.*)?$")

func parseClaimLinePtr(raw string) *int {
	if raw == "" {
		return nil
	}
	n, err := strconv.Atoi(raw)
	if err != nil {
		invalid := -1
		return &invalid
	}
	return &n
}

func symbolClaimDedupKey(c cognitive.SymbolClaim) string {
	sLine, eLine := "", ""
	if c.Line != nil {
		sLine = strconv.Itoa(*c.Line)
	}
	if c.EndLine != nil {
		eLine = strconv.Itoa(*c.EndLine)
	}
	if sLine == "" && eLine == "" {
		return c.File + "#" + c.Symbol
	}
	return fmt.Sprintf("%s#%s@%s-%s", c.File, c.Symbol, sLine, eLine)
}

func extractSymbolClaims(mdxContent string) []cognitive.SymbolClaim {
	claims := make([]cognitive.SymbolClaim, 0)
	seen := make(map[string]bool)
	appendClaim := func(c cognitive.SymbolClaim) {
		if c.Symbol == "" {
			return
		}
		key := symbolClaimDedupKey(c)
		if seen[key] {
			return
		}
		seen[key] = true
		claims = append(claims, c)
	}

	for _, m := range resolvedFenceSymbolRe.FindAllStringSubmatch(mdxContent, -1) {
		hdr, ok := armor.ParseResolvedFenceHeader(m[0])
		if !ok || hdr.Symbol == "" {
			continue
		}
		appendClaim(cognitive.SymbolClaim{
			File:    hdr.Path,
			Symbol:  hdr.Symbol,
			Line:    parseClaimLinePtr(m[3]),
			EndLine: parseClaimLinePtr(m[4]),
		})
	}

	for _, cite := range armor.ExtractProseCodeCitations(mdxContent) {
		if cite.Symbol == "" {
			continue
		}
		claim := cognitive.SymbolClaim{
			File:   cite.File,
			Symbol: cite.Symbol,
		}
		if cite.HasLineRange && !cite.InvalidLines {
			st := cite.StartLine
			claim.Line = &st
			if cite.EndLine != cite.StartLine || strings.Contains(cite.Raw, "-") {
				en := cite.EndLine
				claim.EndLine = &en
			}
		}
		appendClaim(claim)
	}
	return claims
}

func verifyGrounding(mdxContent string, index cognitive.GroundingIndex) cognitive.GroundingReport {
	claimedFiles := cognitive.ExtractClaimedPathsFromMdx(mdxContent)
	symbolClaims := extractSymbolClaims(mdxContent)
	report := cognitive.VerifyFactGrounding(claimedFiles, symbolClaims, index)

	hallucinatedSymKeys := make(map[string]bool, len(report.HallucinatedSymbols))
	for _, h := range report.HallucinatedSymbols {
		cleanFile, _ := mdpat.SplitPathAnchor(h.File)
		if cleanFile == "" {
			cleanFile = h.File
		}
		hallucinatedSymKeys[cleanFile+"#"+h.Symbol] = true
	}

	archiveLinesCache := make(map[string][]string)
	hasArchiveBackend := index.ReadFile != nil || len(index.FileContents) > 0
	lookupArchiveLines := func(physicalFile string) ([]string, bool) {
		if physicalFile == "" {
			return nil, false
		}
		if lines, ok := archiveLinesCache[physicalFile]; ok {
			return lines, len(lines) > 0
		}
		var raw string
		if index.FileContents != nil {
			raw = index.FileContents[physicalFile]
		}
		if raw == "" && index.ReadFile != nil {
			if r, ok := index.ReadFile(physicalFile); ok {
				raw = r
			}
		}
		if strings.TrimSpace(raw) == "" {
			archiveLinesCache[physicalFile] = nil
			return nil, false
		}
		lines := normalizeArchiveLines(raw)
		archiveLinesCache[physicalFile] = lines
		return lines, len(lines) > 0
	}

	exactFileSet := make(map[string]struct{}, len(index.Paths))
	for _, p := range index.Paths {
		exactFileSet[p] = struct{}{}
	}
	resolvedFileCache := make(map[string]string)
	resolvePhysicalFile := func(rawPath string) (string, bool) {
		if rawPath == "" {
			return "", false
		}
		if cached, ok := resolvedFileCache[rawPath]; ok {
			return cached, cached != ""
		}
		if base, _ := mdpat.SplitPathAnchor(rawPath); base != "" {
			clean := strings.TrimPrefix(strings.ReplaceAll(base, "\\", "/"), "./")
			if _, exists := exactFileSet[clean]; exists {
				resolvedFileCache[rawPath] = clean
				return clean, true
			}
		}
		v := cognitive.VerifyFileGrounding([]string{rawPath}, index)
		if len(v.GroundedFiles) == 0 {
			resolvedFileCache[rawPath] = ""
			return "", false
		}
		physical, _ := mdpat.SplitPathAnchor(v.GroundedFiles[0])
		resolvedFileCache[rawPath] = physical
		return physical, physical != ""
	}

	// Reject any unhydrated [File 99] / [99] numeric handles surviving hydration/resolution.
	for _, r := range armor.ScanUnhydratedHandles(mdxContent) {
		report.UnverifiedSnippets = append(report.UnverifiedSnippets, cognitive.SnippetGroundingError{
			File:   r.Snippet,
			Reason: "unhydrated numeric file handle cannot be verified against repository",
		})
	}

	// Verify line bounds on prose code: links, inline backtick line spans, and <CodeAnchor> JSX attributes.
	for _, cite := range armor.ExtractProseCodeCitations(mdxContent) {
		if cite.InvalidLines {
			target := cite.File
			if target == "" {
				target = "<CodeAnchor>"
			}
			report.UnverifiedSnippets = append(report.UnverifiedSnippets, cognitive.SnippetGroundingError{
				File:   target,
				Reason: fmt.Sprintf("invalid line range specification in %s", cite.Raw),
			})
			continue
		}
		if cite.File == "" {
			reason := "CodeAnchor specifies lines without file or path attribute"
			if cite.Symbol != "" {
				reason = fmt.Sprintf("CodeAnchor references symbol '%s' without file or path attribute", cite.Symbol)
			}
			report.UnverifiedSnippets = append(report.UnverifiedSnippets, cognitive.SnippetGroundingError{
				File:   "<CodeAnchor>",
				Reason: reason,
			})
			continue
		}
		if !cite.HasLineRange {
			continue
		}
		if cite.Symbol != "" {
			continue
		}
		if !cite.ValidLineRange {
			st, en := cite.StartLine, cite.EndLine
			report.UnverifiedSnippets = append(report.UnverifiedSnippets, cognitive.SnippetGroundingError{
				File:    cite.File,
				Reason:  fmt.Sprintf("line range (L%d-L%d) is invalid for [1, N]-indexed lines", st, en),
				Line:    &st,
				EndLine: &en,
			})
			continue
		}
		physical, ok := resolvePhysicalFile(cite.File)
		if !ok {
			continue
		}
		if srcLines, hasArchive := lookupArchiveLines(physical); hasArchive {
			if cite.EndLine > len(srcLines) {
				st, en := cite.StartLine, cite.EndLine
				report.UnverifiedSnippets = append(report.UnverifiedSnippets, cognitive.SnippetGroundingError{
					File:    physical,
					Reason:  fmt.Sprintf("line range (L%d-L%d) outside archive bounds [1, %d]", st, en, len(srcLines)),
					Line:    &st,
					EndLine: &en,
				})
			}
		} else if hasArchiveBackend {
			st, en := cite.StartLine, cite.EndLine
			report.UnverifiedSnippets = append(report.UnverifiedSnippets, cognitive.SnippetGroundingError{
				File:    physical,
				Reason:  fmt.Sprintf("source file unavailable in archive to verify line range (L%d-L%d)", st, en),
				Line:    &st,
				EndLine: &en,
			})
		}
	}

	type symRangeKey struct {
		file      string
		symbol    string
		hasStart  bool
		startLine int
		hasEnd    bool
		endLine   int
	}
	groundedSymExact := make(map[symRangeKey]string, len(report.GroundedSymbols))
	groundedSymAny := make(map[string]string, len(report.GroundedSymbols))
	for _, sym := range report.GroundedSymbols {
		normFile := strings.Trim(strings.ReplaceAll(sym.File, "\\", "/"), "/")
		resolvedPhysical, _ := mdpat.SplitPathAnchor(sym.ResolvedFile)
		if resolvedPhysical == "" {
			resolvedPhysical = sym.ResolvedFile
		}
		if resolvedPhysical == "" || normFile == "" || sym.Symbol == "" {
			continue
		}
		baseKey := normFile + "#" + sym.Symbol
		if groundedSymAny[baseKey] == "" {
			groundedSymAny[baseKey] = resolvedPhysical
		}
		k := symRangeKey{file: normFile, symbol: sym.Symbol}
		if sym.Line != nil {
			k.hasStart = true
			k.startLine = *sym.Line
		}
		if sym.EndLine != nil {
			k.hasEnd = true
			k.endLine = *sym.EndLine
		}
		groundedSymExact[k] = resolvedPhysical
	}

	// Verify non-diagram path-headed code fences against archive line bounds and body content.
	for _, b := range armor.EnumerateFencedBlocks(mdxContent) {
		hdr, ok := armor.ParseResolvedFenceHeader(b.FirstLine)
		if !ok {
			continue
		}
		var physical string
		var grounded bool
		if hdr.Symbol != "" {
			normPath := strings.Trim(strings.ReplaceAll(hdr.Path, "\\", "/"), "/")
			if hdr.HasLineRange {
				if p, ok := groundedSymExact[symRangeKey{file: normPath, symbol: hdr.Symbol, hasStart: true, startLine: hdr.StartLine, hasEnd: true, endLine: hdr.EndLine}]; ok {
					physical, grounded = p, true
				} else if hdr.StartLine == hdr.EndLine {
					if p, ok := groundedSymExact[symRangeKey{file: normPath, symbol: hdr.Symbol, hasStart: true, startLine: hdr.StartLine}]; ok {
						physical, grounded = p, true
					}
				}
			}
			if !grounded {
				if p, ok := groundedSymAny[normPath+"#"+hdr.Symbol]; ok {
					physical, grounded = p, true
				}
			}
		}
		if !grounded {
			physical, grounded = resolvePhysicalFile(hdr.Path)
		}
		if !grounded {
			continue
		}
		if hdr.HasLineRange && !hdr.ValidLineRange {
			if hdr.Symbol == "" {
				st, en := hdr.StartLine, hdr.EndLine
				report.UnverifiedSnippets = append(report.UnverifiedSnippets, cognitive.SnippetGroundingError{
					File:    physical,
					Reason:  fmt.Sprintf("line range (L%d-L%d) is invalid for [1, N]-indexed lines", st, en),
					Line:    &st,
					EndLine: &en,
				})
			}
			continue
		}
		if hdr.Symbol != "" && (hallucinatedSymKeys[hdr.Path+"#"+hdr.Symbol] || hallucinatedSymKeys[physical+"#"+hdr.Symbol]) {
			continue
		}
		srcLines, hasArchive := lookupArchiveLines(physical)
		if !hasArchive {
			if hasArchiveBackend {
				report.UnverifiedSnippets = append(report.UnverifiedSnippets, cognitive.SnippetGroundingError{
					File:   physical,
					Reason: "source file missing or empty in archive for code block verification",
				})
			}
			continue
		}
		reqStart, reqEnd := 0, 0
		if hdr.HasLineRange {
			reqStart, reqEnd = hdr.StartLine, hdr.EndLine
		} else if hdr.Symbol != "" {
			if s, e, found := lookupSymbolRange(index, physical, hdr.Symbol); found {
				reqStart, reqEnd = s, e
			}
		}
		if matched, reason := verifyFenceBodyMatchesArchive(srcLines, stripFenceFromBlock(b), reqStart, reqEnd); !matched {
			var sPtr, ePtr *int
			if reqStart > 0 {
				s, e := reqStart, reqEnd
				sPtr, ePtr = &s, &e
			}
			report.UnverifiedSnippets = append(report.UnverifiedSnippets, cognitive.SnippetGroundingError{
				File:    physical,
				Reason:  reason,
				Line:    sPtr,
				EndLine: ePtr,
			})
		}
	}

	return report
}

var nonSourceFenceLangSet = map[string]bool{
	"": true, "mermaid": true, "memory-layout": true, "state-stepper": true, "tradeoff-matrix": true,
	"text": true, "txt": true, "plain": true, "plaintext": true,
	"markdown": true, "md": true, "mdx": true, "bash": true, "sh": true, "zsh": true, "shell": true,
	"console": true, "terminal": true, "json": true, "jsonc": true, "yaml": true, "yml": true,
	"toml": true, "ini": true, "env": true, "diff": true, "csv": true, "xml": true, "http": true,
}

func isUnanchoredProgrammingFence(b armor.FencedBlockView) bool {
	if b.BodyDroppable {
		return false
	}
	lang := strings.ToLower(strings.TrimSpace(b.Lang))
	return !nonSourceFenceLangSet[lang]
}

// enforceCodeChapterAnchoredFloor rejects code chapters that emit unanchored programming blocks with zero
// grounded source anchors (preventing the illustrative-contrast exception from hiding fabricated repo code).
func enforceCodeChapterAnchoredFloor(mdxContent string, refs []armor.ArmorFileRef, report *cognitive.GroundingReport) {
	firstCodePath := ""
	for _, r := range refs {
		ext := strings.ToLower(path.Ext(r.Path))
		if ext != "" && ext != ".md" && ext != ".mdx" && ext != ".txt" && ext != ".rst" {
			firstCodePath = r.Path
			break
		}
	}
	if firstCodePath == "" {
		return
	}
	anchored := 0
	unanchored := 0
	for _, b := range armor.EnumerateFencedBlocks(mdxContent) {
		if armor.IsResolvedFenceHeader(b.FirstLine) {
			anchored++
		} else if isUnanchoredProgrammingFence(b) {
			unanchored++
		}
	}
	if unanchored > 0 && anchored == 0 {
		report.Valid = false
		report.UnverifiedSnippets = append(report.UnverifiedSnippets, cognitive.SnippetGroundingError{
			File:   firstCodePath,
			Reason: "chapter has unanchored source code blocks with zero [File N] grounded anchors",
		})
	}
}

type groundingGateParams struct {
	Ctx              context.Context
	Llm              LlmGatewayAPI
	RewriteCtx       context.Context
	Uid              *string
	Vars             map[string]any
	Pipeline         *MdxConvergencePipeline
	Index            cognitive.GroundingIndex
	Ranks            map[string]chapter.FileRank
	Refs             []armor.ArmorFileRef
	DocPath          string
	ChapterFilePaths []string
	FirstPass        MdxConvergenceResult
	FirstCallID      string
	FirstBriefState  string
	SnappedSlots     *int
	OnRewrite        func()
}

func formatGroundingFeedbackWithIndex(report cognitive.GroundingReport, index cognitive.GroundingIndex, ranks map[string]chapter.FileRank) *string {
	base := cognitive.FormatGroundingFeedback(report)
	if base == nil || len(report.HallucinatedSymbols) == 0 {
		return base
	}
	var extra []string
	seenFiles := make(map[string]bool, len(report.HallucinatedSymbols))
	for _, h := range report.HallucinatedSymbols {
		cleanFile, _ := mdpat.SplitPathAnchor(h.File)
		if cleanFile == "" {
			cleanFile = h.File
		}
		if cleanFile == "" || seenFiles[cleanFile] {
			continue
		}
		seenFiles[cleanFile] = true
		entries := chapter.RankedFileSymbols(index.SymbolsByFile, ranks, cleanFile, 15)
		if len(entries) == 0 {
			extra = append(extra, fmt.Sprintf("- No AST symbols are indexed for '%s'; use a line range anchor (#Lx-Ly) instead of #Symbol.", cleanFile))
			continue
		}
		names := make([]string, 0, len(entries))
		for _, e := range entries {
			names = append(names, e.Name)
		}
		extra = append(extra, fmt.Sprintf("- Declared AST symbols in '%s' (or use #Lx-Ly): %s", cleanFile, strings.Join(names, ", ")))
	}
	if len(extra) == 0 {
		return base
	}
	combined := *base + "\n" + strings.Join(extra, "\n")
	return &combined
}

// Tier-4 gate: L1 snap pass -> L1.5 slot micro-repair -> single L2 rewrite -> L3 fail-closed rejection.
func runGroundingGate(p groundingGateParams) (MdxConvergenceResult, GroundingLedger, error) {
	report := verifyGrounding(p.FirstPass.FinalContent, p.Index)
	residuals := armor.ScanResidualCodeSlots(p.FirstPass.FinalContent)
	slotsDetected := len(residuals)
	if slotsDetected == 0 {
		enforceCodeChapterAnchoredFloor(p.FirstPass.FinalContent, p.Refs, &report)
	}

	if !groundingHasHallucination(report) && slotsDetected == 0 {
		return p.FirstPass, buildGroundingLedger(p, report, GroundingPassed, "", 0, slotsDetected, p.FirstPass.FinalContent), nil
	}

	if canSlotRepair(p.FirstPass.ValidationError, report, residuals) {
		if repaired, repairCallID, ok := p.trySlotLevelRepair(report, residuals); ok {
			repairedReport := verifyGrounding(repaired.FinalContent, p.Index)
			repairedResiduals := armor.ScanResidualCodeSlots(repaired.FinalContent)
			if len(repairedResiduals) == 0 {
				enforceCodeChapterAnchoredFloor(repaired.FinalContent, p.Refs, &repairedReport)
			}
			if repaired.ValidationError == "" && !groundingHasHallucination(repairedReport) && len(repairedResiduals) == 0 {
				return repaired, buildGroundingLedger(p, repairedReport, GroundingSlotRepaired, repairCallID, 0, slotsDetected, repaired.FinalContent), nil
			}
			log.Printf("[grounding] slot repair incomplete for %s (%d residuals remain), escalating to L2", p.DocPath, len(repairedResiduals))
		}
	}

	feedback := formatGroundingFeedbackWithIndex(report, p.Index, p.Ranks)
	if residualFeedback := formatResidualSlotsFeedback(residuals); residualFeedback != "" {
		if feedback == nil {
			combined := residualFeedback
			feedback = &combined
		} else {
			combined := *feedback + "\n" + residualFeedback
			feedback = &combined
		}
	}
	if feedback == nil {
		return p.FirstPass, buildGroundingLedger(p, report, GroundingPassed, "", 0, slotsDetected, p.FirstPass.FinalContent), nil
	}
	log.Printf("[grounding] rewrite triggered for %s: %d hallucinated files, %d hallucinated symbols, %d residual slots",
		p.DocPath, len(report.HallucinatedFiles), len(report.HallucinatedSymbols), slotsDetected)
	if p.OnRewrite != nil {
		p.OnRewrite()
	}
	// Sets skipMetaCompiler=true on L2 rewrite so targeted repair does not re-run the 40K planner.
	rewriteVars := make(map[string]any, len(p.Vars)+2)
	for k, v := range p.Vars {
		rewriteVars[k] = v
	}
	rewriteVars["groundingFeedback"] = *feedback
	rewriteVars["skipMetaCompiler"] = true
	rewriteCtx := client.WithThinkingHint(p.RewriteCtx, client.LlmThinkingHint{
		Escalation: "up",
		Reason:     "grounding_gate_rewrite",
	})
	rewriteRes, err := withLlmRetry(p.Ctx, func() (LlmTextResult, error) {
		return p.Llm.Complete(rewriteCtx, "code_chapter_lesson", rewriteVars, p.Uid)
	})
	if err != nil {
		return MdxConvergenceResult{}, GroundingLedger{}, err
	}
	rewriteRes, err = recoverTruncatedLessonCompletion(p.Ctx, p.RewriteCtx, p.Llm, rewriteVars, p.Uid, p.DocPath, "grounding_rewrite", rewriteRes)
	if err != nil {
		return MdxConvergenceResult{}, GroundingLedger{}, err
	}

	rewriteTruncated := pipeline.IsTruncatedFinishReason(rewriteRes.FinishReason)
	rewriteConv := p.Pipeline.Execute(p.Ctx, rewriteRes.Text, p.Uid, rewriteTruncated)
	rewriteReport := verifyGrounding(rewriteConv.FinalContent, p.Index)
	rewriteResiduals := armor.ScanResidualCodeSlots(rewriteConv.FinalContent)
	if len(rewriteResiduals) == 0 {
		enforceCodeChapterAnchoredFloor(rewriteConv.FinalContent, p.Refs, &rewriteReport)
	}
	if !groundingHasHallucination(rewriteReport) && len(rewriteResiduals) == 0 {
		return rewriteConv, buildGroundingLedger(p, rewriteReport, GroundingRewritten, rewriteRes.CallID, 1, slotsDetected, rewriteConv.FinalContent), nil
	}

	return rewriteConv, buildGroundingLedger(p, rewriteReport, GroundingRejected, rewriteRes.CallID, 1, slotsDetected, rewriteConv.FinalContent),
		&GroundingRejectError{
			DocPath:             p.DocPath,
			HallucinatedFiles:   append([]string(nil), rewriteReport.HallucinatedFiles...),
			HallucinatedSymbols: append([]cognitive.SymbolClaim(nil), rewriteReport.HallucinatedSymbols...),
			UnverifiedSnippets:  append([]cognitive.SnippetGroundingError(nil), rewriteReport.UnverifiedSnippets...),
			ResidualSlots:       append([]armor.ResidualSlot(nil), rewriteResiduals...),
		}
}

func formatResidualSlotsFeedback(residuals []armor.ResidualSlot) string {
	if len(residuals) == 0 {
		return ""
	}
	lines := []string{
		"[UNHYDRATED CODE SLOT DEFECTS — MANDATORY FIX]",
		"The following code blocks remain unhydrated placeholders or defective empty blocks:",
	}
	for _, r := range residuals {
		where := fmt.Sprintf("code block #%d", r.BlockIndex)
		if r.BlockIndex == 0 {
			where = "a standalone placeholder in prose"
		}
		lines = append(lines, fmt.Sprintf("- %s (%s): %s", where, r.Kind, r.Snippet))
	}
	lines = append(lines, "Fix each defective block: put its [File N#anchor(:aspect)] handle ON the fence opening line (e.g. ```ts // [File 2#InitScheduler:core]) with an empty body, or remove the block entirely. NEVER write file paths or (Lx-Ly) inside a CODE_SLOT comment.")
	return strings.Join(lines, "\n")
}

func normalizeBriefState(raw string) string {
	switch strings.TrimSpace(raw) {
	case "plan":
		return "plan"
	case "arc":
		return "arc"
	default:
		return ""
	}
}

func buildGroundingLedger(p groundingGateParams, report cognitive.GroundingReport, outcome GroundingGateOutcome, rewriteCallID string, retries int, slotsDetected int, content string) GroundingLedger {
	fuzzy := 0
	for _, w := range report.Warnings {
		if strings.HasPrefix(w, "Fuzzy-aligned") {
			fuzzy++
		}
	}
	snapped := 0
	if p.SnappedSlots != nil {
		snapped = *p.SnappedSlots
	}
	_, body := splitFrontmatter(content)
	layers := armor.MeasureLayers(body)
	slop := armor.MeasureStyleSlop(body)
	return GroundingLedger{
		DocPath:       p.DocPath,
		CallID:        p.FirstCallID,
		RewriteCallID: rewriteCallID,
		BriefState:    normalizeBriefState(p.FirstBriefState),
		Outcome:       outcome,
		AnchorsIn:     len(report.GroundedFiles) + len(report.HallucinatedFiles) + len(report.GroundedSymbols) + len(report.HallucinatedSymbols) + len(report.UnverifiedSnippets),
		Grounded:      len(report.GroundedFiles) + len(report.GroundedSymbols),
		Disambiguated: len(report.AmbiguousAlignments) + fuzzy,
		Snapped:       snapped,
		Invalid:       len(report.HallucinatedFiles) + len(report.HallucinatedSymbols) + len(report.UnverifiedSnippets),
		Retries:       retries,
		Slots:         slotsDetected,
		Report:        report,
		MainAnchored:  layers.MainAnchored,
		DeepAnchored:  layers.DeepAnchored,
		DeepBlocks:    layers.DeepBlocks,
		DeepDives:     layers.DeepDives,
		DenseParas:    layers.DenseParas,
		StyleSlop:     slop,
	}
}

// Intersects grounded paths with chapter files so full-repo graph hits never leak into chapter SourceFiles.
func intersectChapterSourceFiles(report cognitive.GroundingReport, chapterFilePaths []string) []string {
	if len(report.GroundedFiles) == 0 {
		return chapterFilePaths
	}
	scope := make(map[string]bool, len(chapterFilePaths))
	for _, p := range chapterFilePaths {
		scope[p] = true
	}
	out := make([]string, 0, len(chapterFilePaths))
	seen := make(map[string]bool, len(report.GroundedFiles))
	for _, p := range report.GroundedFiles {
		base, _ := mdpat.SplitPathAnchor(p)
		if base != "" && scope[base] && !seen[base] {
			seen[base] = true
			out = append(out, base)
		}
	}
	if len(out) == 0 {
		return chapterFilePaths
	}
	return out
}
