package transcription

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log"
	"maps"
	"strings"
	"time"

	"github.com/opengits/worker-sidecar/internal/armor"
	"github.com/opengits/worker-sidecar/internal/chapter"
	"github.com/opengits/worker-sidecar/internal/cluster"
	"github.com/opengits/worker-sidecar/internal/ingest"
	"github.com/opengits/worker-sidecar/internal/mdpat"
	"github.com/opengits/worker-sidecar/internal/platform/client"
)

const (
	bookAuditTimeout            = 10 * time.Minute
	bookAuditMaxRepairs         = 5
	bookAuditDigestIntroChars   = 260
	bookAuditDigestSummaryChars = 180
	bookAuditDigestSnippetLines = 25
	bookAuditAnchoredRatioFloor = 0.5
	bookAuditEnrichMaxSlots     = 2

	// Exceeds bookAuditTimeout so active audits are never preempted, while crashed leases remain recoverable.
	bookAuditStaleClaim  = 15 * time.Minute
	bookAuditMaxAttempts = 3

	// The failure status is written on its own deadline: the audit's context is usually already over.
	bookAuditStatusWriteTimeout = 5 * time.Second
)

const (
	bookAuditStatusRunning              = "running"
	bookAuditStatusDone                 = "done"
	bookAuditStatusFailed               = "failed"
	bookAuditStatusSkippedConflict      = "skipped_conflict"
	bookAuditStatusSkippedNoLLM         = "skipped_no_llm"
	bookAuditStatusSkippedNoAuthor      = "skipped_no_author"
	bookAuditStatusSkippedNoCommitStore = "skipped_no_commit_store"
)

var bookAuditRetryableStatuses = []string{
	bookAuditStatusFailed,
	bookAuditStatusSkippedNoLLM,
	bookAuditStatusSkippedNoAuthor,
	bookAuditStatusSkippedNoCommitStore,
}

const (
	bookDefectIntroMismatch    = "intro_mismatch"
	bookDefectThinCode         = "thin_code"
	bookDefectPeripheralOnly   = "peripheral_only"
	bookDefectUngroundedSource = "ungrounded_source_selection"
	bookAuditStubDocMinLOC     = 30
)

type bookAuditDefect struct {
	ChapterPath   string `json:"chapterPath"`
	IssueType     string `json:"issueType"`
	TargetSection string `json:"targetSection"`
	FixHint       string `json:"fixHint"`
	forced        bool
}

type atlasChapterInsight struct {
	ChapterPath    string `json:"chapterPath"`
	Label          string `json:"label"`
	Responsibility string `json:"responsibility"`
}

type bookAuditAIResponse struct {
	Defects       []bookAuditDefect     `json:"defects"`
	AtlasInsights []atlasChapterInsight `json:"atlasInsights,omitempty"`
}

type bookAuditChapterDigest struct {
	Path                 string
	Title                string
	Files                []string
	CharCount            int
	CodeBlocks           int
	AnchoredCount        int
	PreciseAnchoredCount int
	DuplicateAnchorCount int
	MermaidCount         int
	GroundedMermaidCount int
	Residuals            int
	Intro                string
	Summary              string
	Snippet              string
	HasSourceFiles       bool
	Candidates           []string
	MainCodeBlocks       int
	MainAnchored         int
	DeepDives            int
	MainDenseParas       int
}

func newBookAuditPrep(prep *PrepareResult) *PrepareResult {
	snapshot := *prep
	snapshot.Doc.RepoProfile = maps.Clone(prep.Doc.RepoProfile)
	return &snapshot
}

func bookAuditScopeOf(prep *PrepareResult) BookAuditScope {
	return BookAuditScope{RepositoryID: prep.Doc.RepositoryID, OwnerUserID: prep.Doc.OwnerUserID}
}

func bookAuditScopeHash(scope BookAuditScope, rows []ChapterScopeRow) string {
	h := sha256.New()
	fmt.Fprintf(h, "scope\x00%s\n", scope.identity())
	for _, r := range rows {
		contentID := "-"
		if r.ContentID != nil {
			contentID = *r.ContentID
		}
		fmt.Fprintf(h, "%s\x00%s\n", r.Path, contentID)
	}
	return hex.EncodeToString(h.Sum(nil))
}

func (c *TranscriptionCoordinator) maybeRunBookAudit(prep *PrepareResult, requestedBy string) {
	if isTranslatedEditionPrep(prep) {
		return
	}
	store, ok := c.deps.Store.(BookAuditStore)
	if !ok || prep.Doc.RepositoryID == "" || prep.Doc.RepoProfile == nil {
		return
	}
	if _, hasClusters := prep.Doc.RepoProfile["codeClusters"]; !hasClusters {
		return
	}
	snapshot := newBookAuditPrep(prep)
	cfg, deps := c.cfg, c.deps
	prefProvider, prefModel := prep.PreferredProvider, prep.ExplicitModel
	go func() {
		defer func() {
			if r := recover(); r != nil {
				log.Printf("[book-audit] panic recovered for repo %s: %v", snapshot.Doc.RepositoryID, r)
			}
		}()
		ctx, cancel := context.WithTimeout(context.Background(), bookAuditTimeout)
		defer cancel()
		ctx = client.WithModelOverride(ctx, prefProvider, prefModel)
		claimed, err := runBookAuditOnce(ctx, cfg, deps, store, snapshot, requestedBy)
		if err != nil {
			log.Printf("[book-audit] failed for repo %s: %v", snapshot.Doc.RepositoryID, err)
			if claimed {
				markBookAuditFailed(store, snapshot)
			}
		}
	}()
}

// markBookAuditFailed records the failure on its own deadline. It runs after the audit failed, usually
// because its context expired; reusing that context would leave the claim "running" until the
// stale-claim lease frees it.
func markBookAuditFailed(store BookAuditStore, prep *PrepareResult) {
	ctx, cancel := context.WithTimeout(context.Background(), bookAuditStatusWriteTimeout)
	defer cancel()
	markBookAuditStatus(ctx, store, prep, bookAuditStatusFailed)
}

func markBookAuditStatus(ctx context.Context, store BookAuditStore, prep *PrepareResult, status string) {
	if err := store.MarkBookAuditStatus(ctx, bookAuditScopeOf(prep), status); err != nil {
		log.Printf("[book-audit] mark status %q degraded for repo %s: %v", status, prep.Doc.RepositoryID, err)
	}
}

func runBookAuditOnce(ctx context.Context, cfg Config, deps BodyDeps, store BookAuditStore, prep *PrepareResult, requestedBy string) (claimed bool, err error) {
	scope := bookAuditScopeOf(prep)
	unsettled, err := store.CountUnsettledChapters(ctx, scope)
	if err != nil {
		return false, fmt.Errorf("count unsettled chapters: %w", err)
	}
	if unsettled > 0 {
		return false, nil
	}
	rows, err := store.ListChapterScope(ctx, scope)
	if err != nil {
		return false, fmt.Errorf("chapter scope: %w", err)
	}
	scopeHash := bookAuditScopeHash(scope, rows)

	// Acquire advisory lock only across the DB claim transaction, then release immediately
	// so long-running LLM audit/repair calls never pin a pgxpool connection; the 15m DB lease guards execution.
	unlock, locked, err := store.TryLockBookAudit(ctx, scope)
	if err != nil {
		return false, fmt.Errorf("audit lock: %w", err)
	}
	if !locked {
		return false, nil
	}

	// Released on every exit of the claim, a panic included: a session advisory lock that outlives the
	// claim keeps this scope locked until its pooled connection is recycled.
	claimed, err = func() (bool, error) {
		defer unlock()
		return store.TryClaimBookAudit(ctx, scope, scopeHash, time.Now().Add(-bookAuditStaleClaim), bookAuditMaxAttempts)
	}()
	if err != nil {
		return false, fmt.Errorf("claim: %w", err)
	}
	if !claimed {
		return false, nil
	}
	finalStatus, atlasInsights, err := runBookAudit(ctx, cfg, deps, store, prep, requestedBy)
	if err != nil {
		return true, err
	}
	if err := store.MarkBookAuditStatus(ctx, scope, finalStatus); err != nil {
		return true, fmt.Errorf("mark status %q: %w", finalStatus, err)
	}
	// Single-writer whole-book convergence tail: feed verified L2 directory responsibilities & subgroups back to RepoAtlasNode.
	convergeRepoAtlasFromEdition(ctx, cfg, deps, store, prep, atlasInsights)
	return true, nil
}

func runBookAudit(ctx context.Context, cfg Config, deps BodyDeps, store BookAuditStore, prep *PrepareResult, requestedBy string) (string, map[string]atlasChapterInsight, error) {
	repoId := prep.Doc.RepositoryID
	// Yields as retryable when LLM is absent so forced defects neither panic nor falsely mark done.
	if deps.Llm == nil {
		log.Printf("[book-audit] llm unavailable for repo %s, audit skipped", repoId)
		return bookAuditStatusSkippedNoLLM, nil, nil
	}
	authorID := auditAuthorID(prep, requestedBy)
	if authorID == "" {
		log.Printf("[book-audit] no author available for repo %s (shared docs, empty requester), audit skipped", repoId)
		return bookAuditStatusSkippedNoAuthor, nil, nil
	}
	docs, err := store.ListProcessedChapters(ctx, bookAuditScopeOf(prep))
	if err != nil {
		return "", nil, fmt.Errorf("list chapters: %w", err)
	}
	if len(docs) < 2 {
		return bookAuditStatusDone, nil, nil
	}

	var snapshots []cluster.ModuleSnapshot
	if prep.Doc.RepoProfile != nil {
		snapshots = chapter.ParseModuleSnapshots(prep.Doc.RepoProfile["codeClusters"])
	}
	filesByPath := map[string][]string{}
	for _, doc := range docs {
		if resolved := chapter.ResolveModuleSnapshotFromList(snapshots, doc.Path, doc.Title); resolved != nil {
			filesByPath[doc.Path] = resolved.Files
		}
	}

	fileLOCs := collectAllocatedDocLOCs(cfg, prep, docs, filesByPath)
	codeBearingRepo := auditRepoHasProductionCode(prep, filesByPath)
	digests, forced, _ := bookAuditHealthCheckWithScope(docs, filesByPath, fileLOCs, codeBearingRepo, len(docs))

	for _, d := range forced {
		if d.IssueType == bookDefectUngroundedSource {
			log.Printf("[book-audit] diag=%s repo=%s chapter=%s files=%v hint=%s",
				bookDefectUngroundedSource, repoId, d.ChapterPath, filesByPath[d.ChapterPath], d.FixHint)
		}
	}
	if hasUngroundedSourceDefect(forced) {
		return bookAuditStatusFailed, nil, nil
	}

	existingAtlasCtx := buildExistingAtlasContextForAudit(ctx, deps, prep, filesByPath)
	defects := forced
	aiDefects, atlasInsights, err := bookAuditAIReview(ctx, deps.Llm, docs, digests, existingAtlasCtx, requestedBy)
	if err != nil {
		log.Printf("[book-audit] AI review unavailable for repo %s (deterministic findings proceed): %v", repoId, err)
	} else {
		defects = mergeBookAuditDefects(forced, aiDefects)
	}
	if len(defects) == 0 {
		log.Printf("[book-audit] clean for repo %s (%d chapters)", repoId, len(docs))
		return bookAuditStatusDone, atlasInsights, nil
	}
	if len(defects) > bookAuditMaxRepairs {
		defects = defects[:bookAuditMaxRepairs]
	}

	repairStatus, repairErr := repairBookAuditDefects(ctx, cfg, deps, store, prep, docs, digests, defects, requestedBy, authorID)
	return repairStatus, atlasInsights, repairErr
}

func bookAuditHealthCheck(docs []BookAuditDoc, filesByPath map[string][]string, totalChapters int) ([]bookAuditChapterDigest, []bookAuditDefect, []bookAuditDefect) {
	return bookAuditHealthCheckWithLOC(docs, filesByPath, nil, totalChapters)
}

func bookAuditHealthCheckWithLOC(docs []BookAuditDoc, filesByPath map[string][]string, fileLOC map[string]int, totalChapters int) ([]bookAuditChapterDigest, []bookAuditDefect, []bookAuditDefect) {
	return bookAuditHealthCheckWithScope(docs, filesByPath, fileLOC, auditRepoHasProductionCode(nil, filesByPath), totalChapters)
}

func bookAuditHealthCheckWithScope(docs []BookAuditDoc, filesByPath map[string][]string, fileLOC map[string]int, codeBearingRepo bool, totalChapters int) ([]bookAuditChapterDigest, []bookAuditDefect, []bookAuditDefect) {
	digests := make([]bookAuditChapterDigest, 0, len(docs))
	var forced, candidates []bookAuditDefect
	pat := ingest.DefaultPatterns()

	for idx, doc := range docs {
		allocFiles := filesByPath[doc.Path]
		prodFiles := filterAuditProdFiles(allocFiles, pat)
		d := bookAuditChapterDigest{
			Path: doc.Path, Title: doc.Title, Files: prodFiles, CharCount: len(doc.Content),
			HasSourceFiles: len(allocFiles) > 0,
		}
		blocks := armor.EnumerateFencedBlocks(doc.Content)
		seenResolvedHeaders := make(map[string]bool)
		chapterAnchorSymbols := make(map[string]bool)
		var mermaidBlocks []string
		exemptIllustrative := 0
		anchoredSnippet := ""
		fallbackSnippet := ""
		for _, b := range blocks {
			if b.Lang == "mermaid" {
				d.MermaidCount++
				mermaidBlocks = append(mermaidBlocks, stripFenceFromBlock(b))
				continue
			}
			isResolved := armor.IsResolvedFenceHeader(b.FirstLine)
			if !isResolved && exemptIllustrative < armor.MaxIllustrativeContrastFencesPerChapter && armor.IsIllustrativeContrastFence(b.FirstLine, b.Body) {
				exemptIllustrative++
				continue
			}
			d.CodeBlocks++
			if isResolved {
				d.AnchoredCount++
				normHdr := strings.TrimSpace(b.FirstLine)
				if armor.HasPreciseFenceAnchor(b.FirstLine) {
					d.PreciseAnchoredCount++
					if seenResolvedHeaders[normHdr] {
						d.DuplicateAnchorCount++
					} else {
						seenResolvedHeaders[normHdr] = true
					}
				}
				if m := resolvedFenceSymbolRe.FindStringSubmatch(normHdr); len(m) >= 3 && m[2] != "" {
					chapterAnchorSymbols[m[2]] = true
				}
				if anchoredSnippet == "" && !b.BodyDroppable {
					anchoredSnippet = truncateLines(strings.TrimSpace(stripFenceFromBlock(b)), bookAuditDigestSnippetLines)
				}
			}
			if fallbackSnippet == "" && !b.BodyDroppable {
				fallbackSnippet = truncateLines(strings.TrimSpace(stripFenceFromBlock(b)), bookAuditDigestSnippetLines)
			}
		}
		if anchoredSnippet != "" {
			d.Snippet = anchoredSnippet
		} else {
			d.Snippet = fallbackSnippet
		}
		for _, mb := range mermaidBlocks {
			if matched, _ := chapter.VerifyMermaidAgainstSymbols(mb, chapterAnchorSymbols); matched > 0 {
				d.GroundedMermaidCount++
			}
		}
		d.Residuals = len(armor.ScanResidualCodeSlots(doc.Content))
		d.Intro = truncateRunes(firstProseParagraph(doc.Content), bookAuditDigestIntroChars)
		d.Summary = truncateRunes(lastProseParagraph(doc.Content), bookAuditDigestSummaryChars)
		layers := armor.MeasureLayers(doc.Content)
		d.MainCodeBlocks = layers.MainBlocks
		d.MainAnchored = layers.MainAnchored
		d.DeepDives = layers.DeepDives
		d.MainDenseParas = layers.DenseParas

		var docCandidates []bookAuditDefect
		if idx > 0 && len(allocFiles) > 0 && codeBearingRepo {
			if reason := checkUngroundedSourceSelection(allocFiles, fileLOC, d.AnchoredCount, pat); reason != "" {
				ungrounded := bookAuditDefect{
					ChapterPath: doc.Path, IssueType: bookDefectUngroundedSource,
					FixHint: reason, forced: true,
				}
				forced = append(forced, ungrounded)
				d.Candidates = append(d.Candidates, fmt.Sprintf("[%s] %s", bookDefectUngroundedSource, reason))
			}
		}
		if d.HasSourceFiles {
			switch {
			case d.CodeBlocks == 0:
				forced = append(forced, bookAuditDefect{
					ChapterPath: doc.Path, IssueType: bookDefectThinCode,
					TargetSection: "", FixHint: "chapter cites zero code blocks despite allocated source files",
					forced: true,
				})
			case d.MainCodeBlocks == 0:
				forced = append(forced, bookAuditDefect{
					ChapterPath: doc.Path, IssueType: bookDefectThinCode,
					TargetSection: "", FixHint: "all code blocks sit inside collapsed deep-dive blocks; the mainline carries no source evidence",
					forced: true,
				})
			case d.MainCodeBlocks <= 1:
				docCandidates = append(docCandidates, bookAuditDefect{
					ChapterPath: doc.Path, IssueType: bookDefectThinCode,
					TargetSection: "", FixHint: "only one code block; judge whether enrichment is needed",
				})
			}

			if d.MainCodeBlocks > 0 && float64(d.MainAnchored)/float64(d.MainCodeBlocks) < bookAuditAnchoredRatioFloor {
				docCandidates = append(docCandidates, bookAuditDefect{
					ChapterPath: doc.Path, IssueType: bookDefectPeripheralOnly,
					TargetSection: "", FixHint: "most mainline code blocks lack real source anchors",
				})
			} else if d.CodeBlocks >= 2 && d.PreciseAnchoredCount == 0 {
				docCandidates = append(docCandidates, bookAuditDefect{
					ChapterPath: doc.Path, IssueType: bookDefectPeripheralOnly,
					TargetSection: "", FixHint: "code blocks only carry bare file paths with zero #Symbol or (Lx-Ly) source anchors",
				})
			}
			if d.MainDenseParas >= 2 {
				docCandidates = append(docCandidates, bookAuditDefect{
					ChapterPath: doc.Path, IssueType: bookDefectPeripheralOnly,
					TargetSection: "", FixHint: fmt.Sprintf("mainline prose has %d symbol/capsule-dense paragraphs", d.MainDenseParas),
				})
			}
			// Only flag duplicate blocks carrying explicit (Lx-Ly) line coordinates so synthetic symbol-only fixtures stay clean.
			if d.DuplicateAnchorCount > 0 {
				d.Candidates = append(d.Candidates, fmt.Sprintf("[duplicate_code_span] chapter repeats %d identical source-code anchor blocks", d.DuplicateAnchorCount))
			}
		}
		outOfBoundsRef := 0
		for _, reg := range armor.SplitFencedRegions(doc.Content) {
			if reg.IsFence {
				continue
			}
			for _, n := range mdpat.FindChapterRefs(reg.Text) {
				if n < 1 || n > totalChapters {
					outOfBoundsRef = n
					break
				}
			}
			if outOfBoundsRef != 0 {
				break
			}
		}
		if outOfBoundsRef != 0 {
			docCandidates = append(docCandidates, bookAuditDefect{
				ChapterPath: doc.Path, IssueType: bookDefectIntroMismatch,
				TargetSection: "intro", FixHint: fmt.Sprintf("references chapter %d beyond the %d-chapter outline", outOfBoundsRef, totalChapters),
			})
		}
		for _, cand := range docCandidates {
			d.Candidates = append(d.Candidates, fmt.Sprintf("[%s] %s", cand.IssueType, cand.FixHint))
			candidates = append(candidates, cand)
		}
		digests = append(digests, d)
	}
	return digests, forced, candidates
}

func auditRepoHasProductionCode(prep *PrepareResult, filesByPath map[string][]string) bool {
	if prep != nil && prep.Doc.RepoProfile != nil {
		if mode, ok := prep.Doc.RepoProfile["ingestMode"].(string); ok {
			switch strings.TrimSpace(mode) {
			case "text_only":
				return false
			case "code_only", "hybrid":
				return true
			}
		}
		if rt, ok := prep.Doc.RepoProfile["repoType"].(string); ok && strings.TrimSpace(rt) == "docs" {
			return false
		}
		if ratio, ok := prep.Doc.RepoProfile["docCodeRatio"].(map[string]any); ok {
			if cf, ok := ratio["codeFiles"]; ok {
				switch v := cf.(type) {
				case int:
					return v > 0
				case float64:
					return v > 0
				}
			}
		}
	}

	pat := ingest.DefaultPatterns()
	for _, files := range filesByPath {
		for _, fp := range files {
			if pat.IsTestFile(fp) {
				return true
			}
			if !pat.IsDocFile(fp) && !pat.IsConfigFile(fp) {
				return true
			}
		}
	}
	return false
}

func checkUngroundedSourceSelection(allocFiles []string, fileLOC map[string]int, anchoredCount int, pat *ingest.Patterns) string {
	if len(allocFiles) == 0 || pat == nil {
		return ""
	}
	prodCount, testCount, docCount, stubDocCount, configCount := 0, 0, 0, 0, 0
	for _, fp := range allocFiles {
		switch {
		case pat.IsTestFile(fp):
			testCount++
		case pat.IsDocFile(fp):
			docCount++
			if fileLOC != nil {
				if loc, ok := fileLOC[fp]; ok && loc < bookAuditStubDocMinLOC {
					stubDocCount++
				}
			}
		case pat.IsConfigFile(fp):
			configCount++
		default:
			prodCount++
		}
	}
	if prodCount > 0 {
		return ""
	}
	if testCount == len(allocFiles) {
		return "non-overview chapter allocated 100% test files with zero production source code"
	}
	if stubDocCount > 0 && testCount+stubDocCount+configCount == len(allocFiles) {
		return fmt.Sprintf("non-overview chapter allocated only <%d LOC doc stub(s) with zero production source code", bookAuditStubDocMinLOC)
	}
	if fileLOC == nil && docCount > 0 && anchoredCount == 0 && testCount+docCount+configCount == len(allocFiles) {
		return "non-overview chapter allocated only doc/test files with zero anchored source blocks"
	}
	return ""
}

func hasUngroundedSourceDefect(defects []bookAuditDefect) bool {
	for _, d := range defects {
		if d.IssueType == bookDefectUngroundedSource {
			return true
		}
	}
	return false
}

func collectAllocatedDocLOCs(cfg Config, prep *PrepareResult, docs []BookAuditDoc, filesByPath map[string][]string) map[string]int {
	if cfg.ArchiveRoot == "" || prep == nil || prep.Doc.Repository.Owner == "" || prep.Doc.Repository.Repo == "" {
		return nil
	}
	pat := ingest.DefaultPatterns()
	docSha := map[string]string{}
	defaultRef := ""
	if prep.Doc.Repository.GitSha != nil && *prep.Doc.Repository.GitSha != "" {
		defaultRef = *prep.Doc.Repository.GitSha
	} else if prep.Doc.Repository.Branch != "" {
		defaultRef = prep.Doc.Repository.Branch
	}
	for _, doc := range docs {
		if doc.GitSha != nil && *doc.GitSha != "" {
			docSha[doc.Path] = *doc.GitSha
		} else if defaultRef != "" {
			docSha[doc.Path] = defaultRef
		}
	}

	locs := make(map[string]int)
	for _, doc := range docs {
		ref := docSha[doc.Path]
		if ref == "" {
			continue
		}
		for _, fp := range filesByPath[doc.Path] {
			if _, seen := locs[fp]; seen || !pat.IsDocFile(fp) {
				continue
			}
			raw := chapter.ReadLocalArchiveFile(cfg.ArchiveRoot, prep.Doc.Repository.Owner, prep.Doc.Repository.Repo, ref, fp)
			if raw == "" && prep.Doc.Repository.Branch != "" && prep.Doc.Repository.Branch != ref {
				raw = chapter.ReadLocalArchiveFile(cfg.ArchiveRoot, prep.Doc.Repository.Owner, prep.Doc.Repository.Repo, prep.Doc.Repository.Branch, fp)
			}
			if raw != "" {
				locs[fp] = strings.Count(raw, "\n") + 1
			}
		}
	}
	if len(locs) == 0 {
		return nil
	}
	return locs
}

func stripFenceFromBlock(b armor.FencedBlockView) string {
	content := b.Body
	lines := strings.Split(strings.TrimRight(content, "\n"), "\n")
	if len(lines) > 0 {
		last := strings.TrimSpace(lines[len(lines)-1])
		if len(last) >= 3 && (last[0] == '`' || last[0] == '~') && strings.Trim(last, "`~") == "" {
			lines = lines[:len(lines)-1]
		}
	}
	return strings.Join(lines, "\n")
}

func truncateLines(s string, maxLines int) string {
	lines := strings.Split(s, "\n")
	if len(lines) <= maxLines {
		return s
	}
	return strings.Join(lines[:maxLines], "\n") + "\n// ... (truncated)"
}

func truncateRunes(s string, max int) string {
	runes := []rune(s)
	if len(runes) <= max {
		return s
	}
	return string(runes[:max]) + "…"
}

func firstProseParagraph(content string) string {
	_, body := splitFrontmatter(content)
	for _, para := range strings.Split(body, "\n\n") {
		p := strings.TrimSpace(para)
		if p != "" && !strings.HasPrefix(p, "```") && !strings.HasPrefix(p, "#") {
			return p
		}
	}
	return ""
}

func lastProseParagraph(content string) string {
	_, body := splitFrontmatter(content)
	regions := armor.SplitLayerRegions(body)
	for i := len(regions) - 1; i >= 0; i-- {
		reg := regions[i]
		if reg.IsFence || reg.IsDeepDive {
			continue
		}
		normalized := strings.ReplaceAll(reg.Text, "\r\n", "\n")
		paras := strings.Split(normalized, "\n\n")
		for j := len(paras) - 1; j >= 0; j-- {
			p := trimDeepDiveBoundaryLines(paras[j])
			if p != "" && !strings.HasPrefix(p, "```") && !strings.HasPrefix(p, "~~~") && !strings.HasPrefix(p, "#") {
				return p
			}
		}
	}
	return ""
}

func trimDeepDiveBoundaryLines(para string) string {
	lines := strings.Split(strings.TrimSpace(para), "\n")
	start := 0
	for start < len(lines) && strings.EqualFold(strings.TrimSpace(lines[start]), "</details>") {
		start++
	}
	end := len(lines)
	for end > start && strings.EqualFold(strings.TrimSpace(lines[end-1]), "</details>") {
		end--
	}
	return strings.TrimSpace(strings.Join(lines[start:end], "\n"))
}

func splitFrontmatter(content string) (frontmatter, body string) {
	t := strings.TrimLeft(content, "\n")
	if !strings.HasPrefix(t, "---") {
		return "", content
	}
	if idx := strings.Index(t[3:], "\n---"); idx >= 0 {
		end := idx + 3 + 4
		rest := t[end:]
		return t[:end], strings.TrimLeft(rest, "\n")
	}
	return "", content
}
