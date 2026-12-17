package transcription

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"sort"
	"strings"

	"github.com/opengits/worker-sidecar/internal/armor"
	"github.com/opengits/worker-sidecar/internal/chapter"
	"github.com/opengits/worker-sidecar/internal/chunker"
	"github.com/opengits/worker-sidecar/internal/cluster"
	"github.com/opengits/worker-sidecar/internal/concept"
	"github.com/opengits/worker-sidecar/internal/mdpat"
)

func bookAuditAIReview(ctx context.Context, llm LlmGatewayAPI, docs []BookAuditDoc, digests []bookAuditChapterDigest, existingAtlas, uid string) ([]bookAuditDefect, map[string]atlasChapterInsight, error) {
	var outline []string
	for i, d := range digests {
		outline = append(outline, fmt.Sprintf("%d. %s (%s)", i+1, d.Title, d.Path))
	}
	var sb strings.Builder
	for i, d := range digests {
		fmt.Fprintf(&sb, "### Chapter %d: %s [%s]\n", i+1, d.Title, d.Path)
		if len(d.Files) > 0 {
			shown := d.Files
			if len(shown) > 8 {
				shown = shown[:8]
			}
			fmt.Fprintf(&sb, "- files: %s\n", strings.Join(shown, ", "))
		}
		fmt.Fprintf(&sb, "- chars: %d, code blocks: %d (mainline: %d, mainline anchored: %d, anchored: %d), deep-dive blocks: %d, mainline dense paras: %d, residual slots: %d, has allocated source files: %v\n",
			d.CharCount, d.CodeBlocks, d.MainCodeBlocks, d.MainAnchored, d.AnchoredCount, d.DeepDives, d.MainDenseParas, d.Residuals, d.HasSourceFiles)
		if d.Intro != "" {
			fmt.Fprintf(&sb, "- intro: %s\n", d.Intro)
		}
		if d.Snippet != "" {
			fmt.Fprintf(&sb, "- first code snippet:\n%s\n", d.Snippet)
		}
		if d.Summary != "" {
			fmt.Fprintf(&sb, "- summary: %s\n", d.Summary)
		}
		if len(d.Candidates) > 0 {
			fmt.Fprintf(&sb, "- deterministic signals: %s\n", strings.Join(d.Candidates, "; "))
		}
		sb.WriteString("\n")
	}
	vars := map[string]any{
		"chapterOutline": strings.Join(outline, "\n"),
		"chaptersDigest": sb.String(),
	}
	if trimmed := strings.TrimSpace(existingAtlas); trimmed != "" {
		vars["existingAtlas"] = trimmed
	}
	res, err := withLlmRetry(ctx, func() (LlmTextResult, error) {
		return llm.Complete(ctx, "book_final_audit", vars, &uid)
	})
	if err != nil {
		return nil, nil, err
	}
	var resp bookAuditAIResponse
	if err := json.Unmarshal([]byte(normalizeSlotRepairJSON(res.Text)), &resp); err != nil {
		return nil, nil, fmt.Errorf("parse audit JSON: %w", err)
	}
	paths := make(map[string]bool, len(docs))
	for _, d := range docs {
		paths[d.Path] = true
	}
	valid := make([]bookAuditDefect, 0, len(resp.Defects))
	for _, d := range resp.Defects {
		if !paths[d.ChapterPath] {
			continue
		}
		switch d.IssueType {
		case bookDefectIntroMismatch, bookDefectThinCode, bookDefectPeripheralOnly:
		default:
			continue
		}
		valid = append(valid, d)
	}
	insights := make(map[string]atlasChapterInsight, len(resp.AtlasInsights))
	for _, ins := range resp.AtlasInsights {
		cp := strings.TrimSpace(ins.ChapterPath)
		if !paths[cp] {
			continue
		}
		ins.ChapterPath = cp
		ins.Label = collapseWhitespace(ins.Label)
		ins.Responsibility = collapseWhitespace(ins.Responsibility)
		if ins.Responsibility == "" {
			continue
		}
		insights[cp] = ins
	}
	return valid, insights, nil
}

func mergeBookAuditDefects(forced, aiDefects []bookAuditDefect) []bookAuditDefect {
	seen := make(map[string]bool, len(forced)+len(aiDefects))
	merged := append([]bookAuditDefect(nil), forced...)
	for _, d := range forced {
		seen[d.ChapterPath+"#"+d.IssueType] = true
	}
	for _, d := range aiDefects {
		key := d.ChapterPath + "#" + d.IssueType
		if seen[key] {
			continue
		}
		seen[key] = true
		merged = append(merged, d)
	}
	sort.SliceStable(merged, func(i, j int) bool { return merged[i].ChapterPath < merged[j].ChapterPath })
	return merged
}

func auditAuthorID(prep *PrepareResult, requestedBy string) string {
	if author := strings.TrimSpace(requestedBy); author != "" {
		return author
	}
	if prep.Doc.OwnerUserID != nil {
		return strings.TrimSpace(*prep.Doc.OwnerUserID)
	}
	return ""
}

// Aggregates defects per chapter in memory for one regate and one canonical swap, preventing partial overwrites.
func repairBookAuditDefects(ctx context.Context, cfg Config, deps BodyDeps, store BookAuditStore, prep *PrepareResult, docs []BookAuditDoc, digests []bookAuditChapterDigest, defects []bookAuditDefect, uid, authorID string) (string, error) {
	commitStore, ok := store.(BookAuditCommitStore)
	if !ok {
		log.Printf("[book-audit] store lacks commit capability for repo %s, repairs skipped (skipped_no_commit_store)", prep.Doc.RepositoryID)
		return bookAuditStatusSkippedNoCommitStore, nil
	}
	// Pre-check skips doomed LLM repair calls on PENDING/public repos; authoritative guard lives in swap CAS.
	under, err := store.RepositoryUnderReviewOrPublic(ctx, prep.Doc.RepositoryID)
	if err != nil {
		return "", fmt.Errorf("review-state guard: %w", err)
	}
	if under {
		log.Printf("[book-audit] repo %s under review or public, repairs skipped (skipped_conflict)", prep.Doc.RepositoryID)
		return bookAuditStatusSkippedConflict, nil
	}

	var snapshots []cluster.ModuleSnapshot
	if prep.Doc.RepoProfile != nil {
		snapshots = chapter.ParseModuleSnapshots(prep.Doc.RepoProfile["codeClusters"])
	}
	digestByPath := make(map[string]bookAuditChapterDigest, len(digests))
	for _, dg := range digests {
		digestByPath[dg.Path] = dg
	}
	docByID := make(map[string]BookAuditDoc, len(docs))
	filesByPath := map[string][]string{}
	for _, d := range docs {
		docByID[d.Path] = d
		if resolved := chapter.ResolveModuleSnapshotFromList(snapshots, d.Path, d.Title); resolved != nil {
			filesByPath[d.Path] = resolved.Files
		}
	}

	repairedChapters, appliedDefects := 0, 0
	for i := 0; i < len(defects); {
		j := i
		for j < len(defects) && defects[j].ChapterPath == defects[i].ChapterPath {
			j++
		}
		chapterDefects := defects[i:j]
		i = j

		doc, ok := docByID[chapterDefects[0].ChapterPath]
		if !ok {
			continue
		}
		working := doc
		applied := 0
		for _, defect := range chapterDefects {
			var patched string
			var err error
			switch defect.IssueType {
			case bookDefectIntroMismatch:
				patched, err = repairChapterIntro(ctx, deps.Llm, prep, working, defect, uid)
			case bookDefectThinCode:
				patched, err = enrichChapterCode(ctx, cfg, deps, prep, working, defect, uid)
			case bookDefectPeripheralOnly:
				// Only run code enrichment when the chapter actually lacks anchored source evidence;
				// chapters flagged solely for prose symbol density should not get redundant tail sections.
				if dg, hasDigest := digestByPath[defect.ChapterPath]; hasDigest &&
					dg.MainAnchored >= 2 &&
					dg.MainCodeBlocks > 0 &&
					float64(dg.MainAnchored)/float64(dg.MainCodeBlocks) >= bookAuditAnchoredRatioFloor {
					continue
				}
				patched, err = enrichChapterCode(ctx, cfg, deps, prep, working, defect, uid)
			}
			if err != nil {
				log.Printf("[book-audit] repair %s (%s) failed, defect left untreated: %v", defect.ChapterPath, defect.IssueType, err)
				continue
			}
			working.Content = patched
			applied++
		}
		if applied == 0 {
			continue
		}
		regated, rerr := regateChapterContent(ctx, cfg, deps, prep, doc.Path, doc.GitSha, working.Content)
		if rerr != nil {
			log.Printf("[book-audit] regate %s failed, keeping original: %v", doc.Path, rerr)
			continue
		}
		swapped, cerr := commitAuditedChapter(ctx, cfg, commitStore, prep, doc, filesByPath[doc.Path], regated, authorID, deps.OnIndexRefresh)
		if cerr != nil {
			log.Printf("[book-audit] writeback %s failed, keeping original: %v", doc.Path, cerr)
			continue
		}
		if !swapped {
			log.Printf("[book-audit] writeback %s skipped: chapter changed concurrently or repo entered review", doc.Path)
			continue
		}
		repairedChapters++
		appliedDefects += applied
	}
	log.Printf("[book-audit] repo %s: %d chapters repaired (%d defects applied of %d)",
		prep.Doc.RepositoryID, repairedChapters, appliedDefects, len(defects))
	return bookAuditStatusDone, nil
}

// Skips StoreDocumentMetadata because reconstructing concepts without frontmatter would overwrite the concept graph.
func commitAuditedChapter(ctx context.Context, cfg Config, commitStore BookAuditCommitStore, prep *PrepareResult, doc BookAuditDoc, sourceFiles []string, patched, authorID string, onIndexRefresh func(string)) (bool, error) {
	body := concept.ExtractConceptManifest(patched, doc.Path).CleanContent
	if strings.TrimSpace(body) == "" {
		return false, fmt.Errorf("repaired content is empty for %s", doc.Path)
	}
	chunkPrep := *prep
	chunkPrep.Doc = prep.Doc
	chunkPrep.Doc.Path = doc.Path
	chunkPrep.Doc.Title = doc.Title
	chunkPrep.Doc.SourceFiles = sourceFiles
	chunks := chunkInProcess(cfg, &chunkPrep, body)
	if len(chunks) > 0 {
		if _, err := commitStore.ReplaceDocumentChunks(ctx, doc.ID, chunks, ReplaceChunksOpts{
			DocPath:           doc.Path,
			DefaultBranch:     cfg.DefaultBranch,
			BlueprintRole:     chunker.DeriveDocumentRole(body),
			StageForCASCommit: true,
		}); err != nil {
			return false, fmt.Errorf("replace chunks for %s: %w", doc.Path, err)
		}
	}
	lang := normalizeContentLang(doc.Lang)
	if lang == "" {
		lang = normalizeContentLang(derefStrPtr(prep.Effective.TargetLanguage))
	}
	model := ""
	if doc.GenerationModel != nil {
		model = *doc.GenerationModel
	}
	contentID, err := commitStore.UpsertContentLayer(ctx, normalizeContentHash(body, lang), "", body, lang, model)
	if err != nil {
		return false, fmt.Errorf("content layer for %s: %w", doc.Path, err)
	}
	if err := commitStore.AttachContentChunks(ctx, contentID, doc.ID); err != nil {
		return false, fmt.Errorf("attach chunks for %s: %w", doc.Path, err)
	}
	swapped, err := commitStore.SwapAuditedChapterTx(ctx, BookAuditSwapInput{
		DocumentID:        doc.ID,
		RepositoryID:      prep.Doc.RepositoryID,
		NewContentID:      contentID,
		Content:           body,
		ExpectedContentID: doc.ContentID,
		ExpectedUpdatedAt: doc.UpdatedAt,
		AuthorID:          authorID,
		DualWrite:         cfg.ContentDualWrite,
	})
	if err != nil || !swapped {
		return swapped, err
	}
	if !cfg.ContentDualWrite {
		if err := commitStore.DeleteLegacyChunks(ctx, doc.ID); err != nil {
			log.Printf("[book-audit] legacy chunk cleanup degraded for %s: %v", doc.Path, err)
		}
	}
	if reanchorStore, ok := commitStore.(ConceptReanchorStore); ok {
		if err := reanchorStore.ReanchorConceptChunks(ctx, doc.ID); err != nil {
			log.Printf("[book-audit] concept reanchor degraded for %s: %v", doc.Path, err)
		}
	}
	if onIndexRefresh != nil {
		onIndexRefresh(prep.Doc.RepositoryID)
	}
	return true, nil
}

func chapterOrderOfPath(path string) string {
	digits := docPathDigitsRe.FindString(baseName(path))
	if digits == "" {
		return "1"
	}
	return digits
}

func baseName(p string) string {
	if idx := strings.LastIndex(p, "/"); idx >= 0 {
		return p[idx+1:]
	}
	return p
}

// Prefers the chapter's own gitSha so incremental repo updates do not hydrate old chapters with newer source.
func resolveChapterGitRef(docGitSha, repoGitSha *string, branch string) (sha string, ref string) {
	sha = strings.TrimSpace(derefStr(docGitSha))
	if sha == "" {
		sha = strings.TrimSpace(derefStr(repoGitSha))
	}
	ref = branch
	if sha != "" {
		ref = sha
	}
	return sha, ref
}

func insertSectionBeforeLastH2(content, section string) string {
	section = strings.TrimSpace(section)
	_, body := splitFrontmatter(content)
	bodyOffset := len(content) - len(body)
	h2s := findH2OffsetsOutsideFences(body)
	if len(h2s) == 0 {
		return strings.TrimRight(content, "\n") + "\n\n" + section + "\n"
	}
	insertAt := bodyOffset + h2s[len(h2s)-1]
	before := strings.TrimRight(content[:insertAt], "\n")
	after := strings.TrimLeft(content[insertAt:], "\n")
	if before == "" {
		return section + "\n\n" + after
	}
	return before + "\n\n" + section + "\n\n" + after
}

func enrichChapterCode(ctx context.Context, cfg Config, deps BodyDeps, prep *PrepareResult, doc BookAuditDoc, defect bookAuditDefect, uid string) (string, error) {
	snapshot := chapter.ResolveModuleSnapshotFromProfile(prep.Doc.RepoProfile, doc.Path, doc.Title)
	if snapshot == nil || len(snapshot.Files) == 0 {
		return "", fmt.Errorf("no allocated source files for %s", doc.Path)
	}
	sha, ref := resolveChapterGitRef(doc.GitSha, prep.Doc.Repository.GitSha, prep.Doc.Repository.Branch)
	refs := make([]armor.ArmorFileRef, 0, len(snapshot.Files))
	snippets := chapter.PackModuleFilesFromArchive(cfg.ArchiveRoot, prep.Doc.Repository.Owner, prep.Doc.Repository.Repo, ref, snapshot.Files)
	if len(snippets) > 0 {
		for _, s := range snippets {
			refs = append(refs, armor.ArmorFileRef{Path: s.Path})
		}
	} else {
		for _, p := range snapshot.Files {
			refs = append(refs, armor.ArmorFileRef{Path: p})
		}
	}

	index := buildGroundingIndexWithDeps(ctx, cfg.ArchiveRoot, cfg.SemanticGraphDir,
		prep.Doc.Repository.Owner, prep.Doc.Repository.Repo,
		sha, prep.Doc.Repository.Branch, snapshot.Files, snippets,
		deps.GraphRepo, deps.ExtractFileSymbols)

	callEdges := loadChapterCallEdges(cfg.SemanticGraphDir, prep.Doc.Repository.Owner, prep.Doc.Repository.Repo, sha)
	ranks := chapter.RankChapterSymbols(index.SymbolsByFile, callEdges, snapshot.Files)

	res, err := withLlmRetry(ctx, func() (LlmTextResult, error) {
		return deps.Llm.Complete(ctx, "chapter_code_enrich", map[string]any{
			"fileMenu":      buildSlotFileMenu(refs, index, ranks),
			"sectionTitles": sectionTitlesOf(doc.Content),
			"fixHint":       defect.FixHint,
		}, &uid)
	})
	if err != nil {
		return "", err
	}
	var payload struct {
		SectionTitle string `json:"sectionTitle"`
		LeadIn       string `json:"leadIn"`
		Slots        []struct {
			FileIndex   int    `json:"fileIndex"`
			Anchor      string `json:"anchor"`
			Aspect      string `json:"aspect"`
			Explanation string `json:"explanation"`
		} `json:"slots"`
	}
	if err := json.Unmarshal([]byte(normalizeSlotRepairJSON(res.Text)), &payload); err != nil {
		return "", fmt.Errorf("parse enrich JSON: %w", err)
	}
	title := strings.TrimSpace(payload.SectionTitle)
	if title == "" || len(payload.Slots) == 0 {
		return "", fmt.Errorf("enrich payload invalid")
	}
	lead := strings.TrimSpace(payload.LeadIn)
	if lead != "" && introRewriteContainsForbiddenSyntax(lead) {
		return "", fmt.Errorf("enrich leadIn contains fences or headings")
	}

	existingSymbols := extractExistingAnchoredSymbols(doc.Content)

	type acceptedSlot struct {
		fenceHeader string
		explanation string
	}
	accepted := make([]acceptedSlot, 0, bookAuditEnrichMaxSlots)
	seen := make(map[string]bool, bookAuditEnrichMaxSlots)
	for _, slot := range payload.Slots {
		anchor := strings.TrimSpace(slot.Anchor)
		aspect, err := validateSlotAnchor(slot.FileIndex, anchor, slot.Aspect, refs, index)
		if err != nil {
			return "", fmt.Errorf("slot rejected: %w", err)
		}
		// Never inject a hollow `:contract` function stub or re-anchor a symbol already present in the chapter.
		if aspect == "contract" && !strings.HasPrefix(anchor, "L") {
			aspect = "core"
		}
		if existingSymbols[anchor] {
			continue
		}
		key := fmt.Sprintf("%d#%s", slot.FileIndex, anchor)
		if seen[key] {
			continue
		}
		seen[key] = true
		expl := strings.TrimSpace(slot.Explanation)
		if expl != "" && introRewriteContainsForbiddenSyntax(expl) {
			return "", fmt.Errorf("slot explanation contains fences or headings")
		}
		cleanPath, _ := mdpat.SplitPathAnchor(refs[slot.FileIndex-1].Path)
		if cleanPath == "" {
			cleanPath = refs[slot.FileIndex-1].Path
		}
		accepted = append(accepted, acceptedSlot{
			fenceHeader: synthSlotFenceHeader(detectFenceLangForPath(cleanPath), slot.FileIndex, anchor, aspect),
			explanation: expl,
		})
		if len(accepted) >= bookAuditEnrichMaxSlots {
			break
		}
	}
	if len(accepted) == 0 {
		return "", fmt.Errorf("all proposed enrich slots already anchored in chapter")
	}

	var sb strings.Builder
	sb.WriteString("## " + title + "\n\n")
	if lead != "" {
		sb.WriteString(lead + "\n\n")
	}
	for _, item := range accepted {
		if item.explanation != "" {
			sb.WriteString(item.explanation + "\n\n")
		}
		sb.WriteString(item.fenceHeader + "\n```\n\n")
	}
	return insertSectionBeforeLastH2(doc.Content, sb.String()), nil
}

func detectFenceLangForPath(path string) string {
	return armor.DetectSourceLanguage(path)
}

func extractExistingAnchoredSymbols(content string) map[string]bool {
	out := make(map[string]bool)
	for _, b := range armor.EnumerateFencedBlocks(content) {
		if !armor.IsResolvedFenceHeader(b.FirstLine) {
			continue
		}
		if m := resolvedFenceSymbolRe.FindStringSubmatch(strings.TrimSpace(b.FirstLine)); len(m) >= 3 && m[2] != "" {
			out[m[2]] = true
		}
	}
	return out
}

func sectionTitlesOf(content string) string {
	var titles []string
	for _, reg := range armor.SplitFencedRegions(content) {
		if reg.IsFence {
			continue
		}
		for _, ln := range strings.Split(reg.Text, "\n") {
			t := strings.TrimSpace(ln)
			if strings.HasPrefix(t, "## ") {
				titles = append(titles, strings.TrimSpace(t[3:]))
				if len(titles) >= 20 {
					return strings.Join(titles, " | ")
				}
			}
		}
	}
	return strings.Join(titles, " | ")
}

func derefStr(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func regateChapterContent(ctx context.Context, cfg Config, deps BodyDeps, prep *PrepareResult, docPath string, docGitSha *string, content string) (string, error) {
	sha, _ := resolveChapterGitRef(docGitSha, prep.Doc.Repository.GitSha, prep.Doc.Repository.Branch)
	var shaPtr *string
	if sha != "" {
		shaPtr = &sha
	}
	mat := collectChapterGroundingMaterials(ctx, cfg, deps, prep, docPath, prep.Doc.Title, shaPtr)
	convPipeline := buildChapterConvergencePipeline(ctx, cfg, deps, prep, docPath, mat, true, nil)

	res := convPipeline.Execute(ctx, content, nil, false)
	if res.ValidationError != "" {
		return "", fmt.Errorf("regate validation: %s", res.ValidationError)
	}
	if residuals := armor.ScanResidualCodeSlots(res.FinalContent); len(residuals) > 0 {
		return "", fmt.Errorf("regate residual slots: %d", len(residuals))
	}
	if report := verifyGrounding(res.FinalContent, mat.groundingIndex); groundingHasHallucination(report) {
		return "", fmt.Errorf("regate hallucination persists")
	}
	return res.FinalContent, nil
}
