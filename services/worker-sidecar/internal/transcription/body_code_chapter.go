package transcription

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/opengits/worker-sidecar/internal/archive"
	"github.com/opengits/worker-sidecar/internal/chapter"
	"github.com/opengits/worker-sidecar/internal/cognitive"
	"github.com/opengits/worker-sidecar/internal/doc"
	"github.com/opengits/worker-sidecar/internal/pipeline"
	"github.com/opengits/worker-sidecar/internal/platform/client"
)

var (
	errClosingBarrierWaiting = errors.New("closing chapter waiting for in-flight preceding chapters")
	closingBarrierYield      = 2500 * time.Millisecond
)

func resolveClosingChapterMeta(prep *PrepareResult) (isClosing bool, chapterOrder int, totalChapters int) {
	if prep == nil || prep.Doc.RepoProfile == nil {
		return false, 1, 0
	}
	allSnapshots := chapter.ParseModuleSnapshots(prep.Doc.RepoProfile["codeClusters"])
	totalChapters = len(allSnapshots)
	if totalChapters <= 1 {
		return false, 1, totalChapters
	}
	snapshot := chapter.ResolveModuleSnapshotFromList(allSnapshots, prep.Doc.Path, prep.Doc.Title)
	chapterOrder = 1
	if numMatch := docPathDigitsRe.FindString(filepath.Base(prep.Doc.Path)); numMatch != "" {
		if n, err := strconv.Atoi(numMatch); err == nil && n > 0 {
			chapterOrder = n
		}
	}
	role := ""
	if snapshot != nil {
		if snapshot.TeachingOrder > 0 {
			chapterOrder = snapshot.TeachingOrder
		} else if snapshot.ChapterNo > 0 {
			chapterOrder = snapshot.ChapterNo
		}
		role = cognitive.NormalizeChapterRole(snapshot.ChapterRole)
	}
	isClosing = role == cognitive.ChapterRoleClosingSynthesis || chapterOrder >= totalChapters
	return isClosing, chapterOrder, totalChapters
}

func runCodeChapterTranscription(ctx context.Context, cfg Config, deps BodyDeps, prep *PrepareResult, requestedBy string) (BodyOutcome, string, error) {
	reporter := newProgressReporter(deps.Store, prep.Doc.ID, 3*time.Second)

	// Closing-chapter soft barrier: let Ch1..Ch(N-1) run fully parallel, and defer only the final chapter
	// while siblings are still QUEUED/RUNNING so closing_synthesis receives verified cross-chapter receipts.
	var chapterReceiptsSection string
	if isClosing, closeOrder, totalCount := resolveClosingChapterMeta(prep); isClosing && totalCount > 1 {
		if receiptStore, ok := deps.Store.(ChapterReceiptStore); ok && receiptStore != nil && prep.Doc.RepositoryID != "" {
			barrier, bErr := receiptStore.InspectSiblingBarrier(ctx, prep.Doc.RepositoryID, prep.Doc.OwnerUserID, prep.Doc.ID)
			if bErr == nil {
				if barrier.QueuedSiblings > 0 || barrier.RunningSiblings > 0 {
					reporter.Report(ctx, "等待前序章节完成以汇合全书回执...", 5, true)
					log.Printf("[code-chapter] closing barrier deferring %s (queued=%d running=%d completed=%d)",
						prep.Doc.Path, barrier.QueuedSiblings, barrier.RunningSiblings, len(barrier.CompletedSiblings))
					// Yield briefly only when no queued siblings exist to avoid hot re-claim loops while never deadlocking concurrency=1.
					if barrier.QueuedSiblings == 0 && closingBarrierYield > 0 {
						select {
						case <-ctx.Done():
							return BodyDeferred, "", ctx.Err()
						case <-time.After(closingBarrierYield):
						}
					}
					return BodyDeferred, "", errClosingBarrierWaiting
				}
				receipts := make([]ChapterReceipt, 0, len(barrier.CompletedSiblings))
				for _, sib := range barrier.CompletedSiblings {
					sibOrder := parseChapterOrderFromPathOrTitle(sib.Path, sib.Title)
					if closeOrder > 1 && sibOrder >= closeOrder {
						continue
					}
					receipts = append(receipts, ExtractChapterReceipt(sibOrder, sib.Path, sib.Title, sib.Content))
				}
				chapterReceiptsSection = FormatChapterReceiptsSection(receipts)
			}
		}
	}

	reporter.Report(ctx, "正在准备章节材料与上下文...", 15, true)

	mat := collectChapterGroundingMaterials(ctx, cfg, deps, prep, prep.Doc.Path, prep.Doc.Title, prep.Doc.Repository.GitSha)
	snapshot := mat.snapshot
	allSnapshots := mat.allSnapshots
	chapterOrder := mat.chapterOrder
	totalChapters := mat.totalChapters
	isFinalChapter := mat.isFinalChapter
	chapterTitle := mat.chapterTitle
	chapterDesc := mat.chapterDesc
	directories := mat.directories
	filePaths := mat.filePaths
	ref := mat.ref
	snippets := mat.snippets
	refs := mat.refs
	groundingIndex := mat.groundingIndex
	ranks := mat.ranks
	readArchiveFile := mat.readArchiveFile
	executionSpine := mat.executionSpine
	focusSymbols := mat.focusSymbols
	focusList := mat.focusList
	cog := mat.cog
	architectureSkeleton := mat.architectureSkeleton

	nextChapterTitle := ""
	if !isFinalChapter && totalChapters > 0 {
		nextOrder := chapterOrder + 1
		for _, s := range allSnapshots {
			order := s.TeachingOrder
			if order <= 0 {
				order = s.ChapterNo
			}
			if order == nextOrder {
				nextChapterTitle = s.Title
				break
			}
		}
		if nextChapterTitle == "" && chapterOrder < len(allSnapshots) {
			nextChapterTitle = allSnapshots[chapterOrder].Title
		}
	}

	if len(filePaths) > 0 && len(snippets) == 0 {
		return BodyFailed,
			fmt.Sprintf("code-chapter archive files unreadable for %s (expected %d files, got 0)", prep.Doc.Path, len(filePaths)),
			fmt.Errorf("code-chapter archive files unreadable for %s (expected %d files, got 0)", prep.Doc.Path, len(filePaths))
	}

	evidence := chapter.BuildChapterEvidence(snippets, chapter.EvidenceOptions{
		SymbolsByFile: groundingIndex.SymbolsByFile,
		Ranks:         ranks,
		ReadFile:      readArchiveFile,
	})
	filesSummary := evidence.FilesSummary

	executionSpineSection := chapter.FormatExecutionSpineSection(executionSpine)
	var repoTreePaths []string
	if nodes, ok := archive.TreeFromArchive(cfg.ArchiveRoot, prep.Doc.Repository.Owner, prep.Doc.Repository.Repo, ref); ok {
		repoTreePaths = make([]string, 0, len(nodes))
		for _, n := range nodes {
			if n.Type == "blob" && n.Path != "" {
				repoTreePaths = append(repoTreePaths, n.Path)
			}
		}
	}
	commitIntents := fetchChapterCommitIntents(ctx, deps, prep.Doc.Repository.Owner, prep.Doc.Repository.Repo, ref, filePaths)
	intentBrief := chapter.BuildChapterIntentBrief(chapter.IntentOptions{
		ChapterFiles:  filePaths,
		FocusSymbols:  focusList,
		SymbolsByFile: groundingIndex.SymbolsByFile,
		ReadFile:      readArchiveFile,
		RepoTreePaths: repoTreePaths,
		CommitIntents: commitIntents,
	})
	intentBriefSection := chapter.FormatChapterIntentSection(intentBrief)

	scaffold := ""
	if snapshot != nil && cog.Phase != "" {
		scaffold = BuildCognitiveScaffoldSection(cog, chapterOrder)
	}
	if executionSpineSection != "" {
		if scaffold != "" {
			scaffold = scaffold + "\n\n" + executionSpineSection
		} else {
			scaffold = executionSpineSection
		}
	}
	if intentBriefSection != "" {
		if scaffold != "" {
			scaffold = scaffold + "\n\n" + intentBriefSection
		} else {
			scaffold = intentBriefSection
		}
	}

	var precedentItems []UpstreamPrecedentItem
	if deps.Store != nil && prep.Doc.RepositoryID != "" {
		items, err := deps.Store.GetUpstreamChapterPrecedents(ctx, prep.Doc.RepositoryID, cog.UpstreamModules, chapterOrder)
		if err == nil && len(items) > 0 {
			precedentItems = items
		}
	}
	if len(precedentItems) == 0 && len(allSnapshots) > 0 {
		precedentItems = ExtractPrecedentsFromSnapshots(allSnapshots, cog.UpstreamModules, chapterOrder)
	}
	upstreamTerminology := BuildUpstreamTerminologySection(precedentItems)
	if chapterReceiptsSection != "" {
		if upstreamTerminology != "" {
			upstreamTerminology = chapterReceiptsSection + "\n\n" + upstreamTerminology
		} else {
			upstreamTerminology = chapterReceiptsSection
		}
	}

	targetLang := "zh"
	if prep.Effective.TargetLanguage != nil && *prep.Effective.TargetLanguage != "" && *prep.Effective.TargetLanguage != "none" {
		targetLang = *prep.Effective.TargetLanguage
	}

	teachingDepth := "standard"
	if prep.Effective.TeachingDepth != nil && strings.TrimSpace(*prep.Effective.TeachingDepth) != "" {
		teachingDepth = strings.ToLower(strings.TrimSpace(*prep.Effective.TeachingDepth))
	} else if td, ok := prep.Doc.RepoProfile["teachingDepth"].(string); ok && strings.TrimSpace(td) != "" {
		teachingDepth = strings.ToLower(strings.TrimSpace(td))
	} else if prep.Effective.TranscriptionPreset != nil && *prep.Effective.TranscriptionPreset != "" {
		if d, ok := presetTeachingDepth[*prep.Effective.TranscriptionPreset]; ok {
			teachingDepth = d
		}
	}

	stylePreset := ""
	if v := prep.Effective.TranscriptionPreset; v != nil && *v != "" {
		stylePreset = strings.TrimSpace(*v)
	} else if prep.Doc.RepoProfile != nil {
		if tp, ok := prep.Doc.RepoProfile["transcriptionPreset"].(string); ok && strings.TrimSpace(tp) != "" {
			stylePreset = strings.TrimSpace(tp)
		} else if ep, ok := prep.Doc.RepoProfile["editionPreset"].(string); ok && strings.TrimSpace(ep) != "" {
			stylePreset = strings.TrimSpace(ep)
		}
	}
	isFaithful := strings.EqualFold(stylePreset, "faithful")
	isCheatsheet := strings.EqualFold(stylePreset, "cheatsheet")

	stylePackSnapshot, stylePackID, allowedOpeningMoves := resolveEffectiveStylePack(prep, isFaithful || isCheatsheet)
	hasStylePack := stylePackSnapshot != nil || stylePackID != ""

	var bookBrief *cognitive.BookNarrativeBrief
	chapterRole := ""
	thesisRole := ""
	evidencePreference := ""
	bookBriefSection := ""
	if !isFaithful {
		bookBrief = extractBookBriefFromProfile(prep.Doc.RepoProfile)
		if snapshot != nil {
			chapterRole = cognitive.NormalizeChapterRole(snapshot.ChapterRole)
			thesisRole = cognitive.ClipThesisRole(snapshot.ThesisRole)
		}
		if bookBrief != nil {
			evidencePreference = strings.TrimSpace(bookBrief.EvidencePreference)
		}
		// Only treat the chapter as a single-chapter book when snapshots were actually loaded and count 1.
		effectiveTotalChapters := totalChapters
		if len(allSnapshots) == 0 {
			effectiveTotalChapters = 0
		}
		if hasStylePack {
			bookBriefSection = formatBookBriefSectionForChapterWithOptions(bookBrief, chapterRole, thesisRole, chapterOrder, effectiveTotalChapters, true)
		} else {
			bookBriefSection = formatBookBriefSectionForChapter(bookBrief, chapterRole, thesisRole, chapterOrder, effectiveTotalChapters)
		}
	}

	contractSlots, spineSlots := chapter.CountChapterSlotKinds(evidence.SlotMenu, focusSymbols)
	suggestedOpeningMove := chapter.SuggestOpeningMove(chapter.OpeningMoveInput{
		ChapterOrder:     chapterOrder,
		TotalChapters:    totalChapters,
		ChapterRole:      chapterRole,
		ContractSlots:    contractSlots,
		SpineSlots:       spineSlots,
		IntentInvariants: len(intentBrief.AuthorInvariants) + len(intentBrief.TestContracts),
		AllowedMoves:     allowedOpeningMoves,
	})

	isOpeningChapter := totalChapters > 1 && (chapterRole == cognitive.ChapterRoleOpeningThesis || chapterOrder == 1)

	vars := map[string]any{
		"chapterIndex":                chapterOrder,
		"totalChapters":               totalChapters,
		"isOpeningChapter":            isOpeningChapter,
		"isFinalChapter":              isFinalChapter,
		"nextChapterTitle":            nextChapterTitle,
		"chapterTitle":                chapterTitle,
		"chapterDescription":          chapterDesc,
		"targetLanguage":              targetLang,
		"teachingDepth":               teachingDepth,
		"moduleDirectories":           directories,
		"cognitiveScaffold":           scaffold,
		"executionSpineSection":       executionSpineSection,
		"intentBriefSection":          intentBriefSection,
		"architectureSkeletonSection": architectureSkeleton,
		"upstreamTerminologySection":  upstreamTerminology,
		"groundingFeedback":           "",
		"filesSummary":                filesSummary,
		"slotMenu":                    evidence.SlotMenu,
		"slotMenuText":                chapter.FormatSlotMenuWithPreference(evidence.SlotMenu, focusSymbols, evidencePreference),
		"chapterOutlineSection":       BuildChapterOutlineSection(allSnapshots, chapterOrder),
		"bookBriefSection":            bookBriefSection,
		"chapterRole":                 chapterRole,
		"evidencePreference":          evidencePreference,
		"suggestedOpeningMove":        suggestedOpeningMove,
	}
	if stylePackSnapshot != nil {
		vars["stylePack"] = stylePackSnapshot
	} else if stylePackID != "" {
		vars["stylePackId"] = stylePackID
	}
	if v := prep.Effective.CustomPrompt; v != nil && strings.TrimSpace(*v) != "" {
		vars["customPrompt"] = strings.TrimSpace(*v)
	}
	if stylePreset != "" {
		vars["stylePreset"] = stylePreset
	}

	var uid *string
	if strings.TrimSpace(requestedBy) != "" {
		uid = &requestedBy
	} else if prep.Doc.OwnerUserID != nil && strings.TrimSpace(*prep.Doc.OwnerUserID) != "" {
		uid = prep.Doc.OwnerUserID
	}

	reporter.Report(ctx, "正在规划教学结构并请求模型生成...", 20, true)
	llmCtx := reporter.WrapContext(ctx, 20, 85, "代码章节")
	llmRes, err := withLlmRetry(ctx, func() (LlmTextResult, error) {
		return deps.Llm.Complete(llmCtx, "code_chapter_lesson", vars, uid)
	})
	if err != nil {
		if isDeferrableErr(err) {
			return BodyDeferred, "", err
		}
		// Failed or empty LLM output fails closed rather than publishing a scaffold fallback.
		return BodyFailed, fmt.Sprintf("code-chapter LLM failed for %s: %v", prep.Doc.Path, err), fmt.Errorf("code-chapter llm: %w", err)
	}
	llmRes, err = recoverTruncatedLessonCompletion(ctx, llmCtx, deps.Llm, vars, uid, prep.Doc.Path, "primary", llmRes)
	if err != nil {
		if isDeferrableErr(err) {
			return BodyDeferred, "", err
		}
		return BodyFailed, fmt.Sprintf("code-chapter LLM failed for %s: %v", prep.Doc.Path, err), fmt.Errorf("code-chapter llm: %w", err)
	}
	if strings.TrimSpace(llmRes.Text) == "" {
		return BodyFailed,
			fmt.Sprintf("code-chapter empty completion for %s (finish_reason=%s — reasoning budget burn?)", prep.Doc.Path, llmRes.FinishReason),
			fmt.Errorf("code-chapter llm: empty completion (finish_reason=%s)", llmRes.FinishReason)
	}
	reporter.Report(ctx, "正在执行 AST 校验与装甲收敛...", 90, true)

	snappedSlots := 0
	// Omitting FallbackBuilder retains sanitized LLM text with ValidationError set for the final fail-closed gate.
	convPipeline := buildChapterConvergencePipeline(ctx, cfg, deps, prep, prep.Doc.Path, mat, true, &snappedSlots)

	isTruncated := pipeline.IsTruncatedFinishReason(llmRes.FinishReason)
	firstPass := convPipeline.Execute(ctx, llmRes.Text, uid, isTruncated)

	res, ledger, gateErr := runGroundingGate(groundingGateParams{
		Ctx:              ctx,
		Llm:              deps.Llm,
		RewriteCtx:       reporter.WrapContext(ctx, 92, 96, "定向重写"),
		Uid:              uid,
		Vars:             vars,
		Pipeline:         &convPipeline,
		Index:            groundingIndex,
		Ranks:            ranks,
		Refs:             refs,
		DocPath:          prep.Doc.Path,
		ChapterFilePaths: filePaths,
		FirstPass:        firstPass,
		FirstCallID:      llmRes.CallID,
		FirstBriefState:  llmRes.BriefState,
		SnappedSlots:     &snappedSlots,
		OnRewrite: func() {
			reporter.Report(ctx, "事实校验未通过，正在定向重写...", 92, true)
		},
	})
	if gateErr != nil {
		if isDeferrableErr(gateErr) {
			return BodyDeferred, "", gateErr
		}
		return BodyFailed, fmt.Sprintf("code-chapter grounding gate rejected %s: %v", prep.Doc.Path, gateErr), fmt.Errorf("code-chapter grounding: %w", gateErr)
	}
	effectiveStylePackLabel := stylePackID
	if effectiveStylePackLabel == "" && stylePackSnapshot != nil {
		if snapID, ok := stylePackSnapshot["id"].(string); ok {
			effectiveStylePackLabel = strings.TrimSpace(snapID)
		}
	}
	ledger.StylePackID = effectiveStylePackLabel
	recordStyleSlopMetrics(effectiveStylePackLabel, ledger.StyleSlop)
	log.Printf("%s", ledger.LogLine())

	// Final fail-closed gate rejects unrepairable JSX/frontmatter so broken MDX never reaches readers.
	if res.ValidationError != "" {
		return BodyFailed,
			fmt.Sprintf("code-chapter mdx convergence failed for %s: %s", prep.Doc.Path, res.ValidationError),
			fmt.Errorf("code-chapter mdx convergence: %s", res.ValidationError)
	}

	sourceFiles := intersectChapterSourceFiles(ledger.Report, filePaths)

	prep.Doc.Title = chapterTitle
	prep.Doc.SourceFiles = sourceFiles
	prep.GenerationLevel = doc.GenerationLevelCodeLesson
	return BodyDone, res.FinalContent, nil
}

// Force thinking off on a single retry when a thinking model burns the output budget into
// either an empty completion or a token-truncated partial draft (finish_reason=length).
func recoverTruncatedLessonCompletion(
	ctx context.Context,
	callCtx context.Context,
	llm LlmGatewayAPI,
	vars map[string]any,
	uid *string,
	docPath string,
	stageLabel string,
	first LlmTextResult,
) (LlmTextResult, error) {
	isEmpty := strings.TrimSpace(first.Text) == ""
	isTruncated := pipeline.IsTruncatedFinishReason(first.FinishReason)
	if !isTruncated && !(isEmpty && first.ReasoningChars > 0) {
		return first, nil
	}
	reason := "truncation_deescalation_recovery"
	if isEmpty {
		reason = "reasoning_budget_burn_recovery"
	}
	log.Printf("[code-chapter] %s truncated/empty for %s (finish=%s text_chars=%d reasoning_chars=%d) -> forcing thinking off and retrying once",
		stageLabel, docPath, first.FinishReason, len(first.Text), first.ReasoningChars)
	deescalatedCtx := client.WithThinkingHint(callCtx, client.LlmThinkingHint{
		Level:  "off",
		Reason: reason,
	})
	retryRes, retryErr := withLlmRetry(ctx, func() (LlmTextResult, error) {
		return llm.Complete(deescalatedCtx, "code_chapter_lesson", vars, uid)
	})
	if retryErr != nil {
		if isDeferrableErr(retryErr) {
			return LlmTextResult{}, retryErr
		}
		return first, nil
	}
	if strings.TrimSpace(retryRes.Text) != "" && (isEmpty || !pipeline.IsTruncatedFinishReason(retryRes.FinishReason)) {
		return retryRes, nil
	}
	return first, nil
}

func resolveEffectiveStylePack(prep *PrepareResult, disabled bool) (snapshot map[string]any, packID string, allowedMoves []string) {
	if prep == nil || disabled {
		return nil, "", nil
	}
	snapshot, packID, allowedMoves = extractStylePackFromProfile(prep.Doc.RepoProfile, false)
	if prep.Effective.StylePackId != nil && strings.TrimSpace(*prep.Effective.StylePackId) != "" {
		overrideID := strings.TrimSpace(*prep.Effective.StylePackId)
		if snapshot != nil {
			if snapID, ok := snapshot["id"].(string); !ok || !strings.EqualFold(strings.TrimSpace(snapID), overrideID) {
				snapshot = nil
				allowedMoves = nil
			}
		}
		packID = overrideID
	}
	return snapshot, packID, allowedMoves
}

func extractStylePackFromProfile(profile map[string]any, disabled bool) (snapshot map[string]any, packID string, allowedMoves []string) {
	if disabled {
		return nil, "", nil
	}
	if profile != nil {
		if rawSnap, ok := profile["stylePackSnapshot"].(map[string]any); ok && len(rawSnap) > 0 {
			snapshot = rawSnap
		} else if rawSnap, ok := profile["stylePack"].(map[string]any); ok && len(rawSnap) > 0 {
			snapshot = rawSnap
		}
		if rawID, ok := profile["stylePackId"].(string); ok && strings.TrimSpace(rawID) != "" {
			packID = strings.TrimSpace(rawID)
		}
	}
	if snapshot == nil && packID == "" {
		if envPack := strings.TrimSpace(os.Getenv("OPENGITS_EXPERIMENT_STYLE_PACK_ID")); envPack != "" {
			packID = envPack
		}
	}
	if snapshot != nil {
		if mg, ok := snapshot["moveGrammar"].(map[string]any); ok {
			if rawMoves, ok := mg["openingMoves"].([]any); ok {
				for _, m := range rawMoves {
					if s, ok := m.(string); ok && strings.TrimSpace(s) != "" {
						allowedMoves = append(allowedMoves, strings.TrimSpace(s))
					}
				}
			}
		}
	}
	return snapshot, packID, allowedMoves
}

func fetchChapterCommitIntents(ctx context.Context, deps BodyDeps, owner, repo, ref string, filePaths []string) []chapter.CommitIntent {
	if len(filePaths) == 0 || strings.TrimSpace(owner) == "" || strings.TrimSpace(repo) == "" || strings.TrimSpace(ref) == "" {
		return nil
	}
	prodFiles := make([]string, 0, len(filePaths))
	for _, f := range filePaths {
		if !cognitive.IsAuxiliaryPath(f) && !cognitive.IsGeneratedCodeArtifact(f) {
			prodFiles = append(prodFiles, f)
		}
	}
	if len(prodFiles) == 0 {
		return nil
	}
	if deps.FetchCommitIntents != nil {
		return deps.FetchCommitIntents(ctx, owner, repo, ref, prodFiles)
	}
	token := strings.TrimSpace(os.Getenv("GITHUB_TOKEN"))
	if token == "" {
		token = strings.TrimSpace(os.Getenv("OCTOKIT_PERSONAL_ACCESS_TOKEN"))
	}
	if token == "" {
		return nil
	}
	apiBase := strings.TrimSpace(os.Getenv("GITHUB_API_BASE"))
	raw := client.FetchMultiLineFileCommits(ctx, apiBase, token, owner, repo, ref, prodFiles)
	if len(raw) == 0 {
		return nil
	}
	out := make([]chapter.CommitIntent, 0, len(raw))
	for _, r := range raw {
		out = append(out, chapter.CommitIntent{
			File:    r.File,
			Sha:     r.Sha,
			Subject: r.Subject,
			Body:    r.Body,
		})
	}
	return out
}

func extractBookBriefFromProfile(profile map[string]any) *cognitive.BookNarrativeBrief {
	if profile == nil {
		return nil
	}
	raw, ok := profile["bookBrief"]
	if !ok || raw == nil {
		return nil
	}
	encoded, err := json.Marshal(raw)
	if err != nil {
		return nil
	}
	return cognitive.DecodeBookBrief(encoded)
}

// The brief's directives are authored by the outline model for the user's angle; this projection only routes each
// directive to the chapter whose LLM-assigned role it belongs to, so no angle-specific arc is ever imposed here.
func formatBookBriefSection(brief *cognitive.BookNarrativeBrief, chapterRole, thesisRole string, totalChapters int) string {
	return formatBookBriefSectionForChapter(brief, chapterRole, thesisRole, 0, totalChapters)
}

func formatBookBriefSectionForChapter(brief *cognitive.BookNarrativeBrief, chapterRole, thesisRole string, chapterOrder, totalChapters int) string {
	return formatBookBriefSectionForChapterWithOptions(brief, chapterRole, thesisRole, chapterOrder, totalChapters, false)
}

func formatBookBriefSectionForChapterWithOptions(brief *cognitive.BookNarrativeBrief, chapterRole, thesisRole string, chapterOrder, totalChapters int, hasStylePack bool) string {
	role := cognitive.NormalizeChapterRole(chapterRole)
	thesisRole = cognitive.ClipThesisRole(thesisRole)
	if brief == nil && role == "" && thesisRole == "" {
		return ""
	}
	var sb strings.Builder
	sb.WriteString("[BOOK-LEVEL NARRATIVE CONTRACT — FOLLOW ACROSS ALL SECTIONS]\n")
	if brief != nil {
		if brief.ArchitectPersona != "" {
			fmt.Fprintf(&sb, "- Book Architect Persona: %s\n", brief.ArchitectPersona)
		}
		if brief.MacroThesis != "" {
			fmt.Fprintf(&sb, "- Overarching Book Thesis: %s\n", brief.MacroThesis)
		}
		if len(brief.EvaluationAxes) > 0 {
			fmt.Fprintf(&sb, "- Governing Evaluation Axes: %s\n", strings.Join(brief.EvaluationAxes, " | "))
		}
		if brief.EvidencePreference != "" {
			fmt.Fprintf(&sb, "- Primary Evidence Priority: %s\n", brief.EvidencePreference)
		}
	}

	single := totalChapters == 1
	if single && brief != nil {
		fmt.Fprintf(&sb, "- This Chapter's Role in Book Arc: Single-chapter complete guide (combines opening overview, core dissection, and closing synthesis)\n")
	} else if roleLabel := formatChapterRoleForPrompt(role); roleLabel != "" {
		fmt.Fprintf(&sb, "- This Chapter's Role in Book Arc: %s\n", roleLabel)
	}
	if thesisRole != "" {
		fmt.Fprintf(&sb, "- This Chapter's Specific Thesis Responsibility: %s\n", thesisRole)
	}
	if brief == nil {
		return strings.TrimSpace(sb.String())
	}

	// The only chapter of a book is both its opening and its closing, whatever single role it was labelled with.
	opening := role == cognitive.ChapterRoleOpeningThesis || single
	closing := role == cognitive.ChapterRoleClosingSynthesis || single
	if opening && brief.OpeningDirective != "" {
		fmt.Fprintf(&sb, "- Opening Chapter Directive (MANDATORY): %s\n", brief.OpeningDirective)
	}
	if closing && brief.ClosingDirective != "" {
		fmt.Fprintf(&sb, "- Final Chapter Synthesis Directive (MANDATORY): %s\n", brief.ClosingDirective)
	}
	if (role != cognitive.ChapterRoleOpeningThesis || single) && len(brief.ChapterLensProtocol) > 0 {
		if hasStylePack {
			fmt.Fprintf(&sb, "- Book Angle Reference Beat (adapt ordering to [CRAFT STYLE CONTRACT]): %s\n", strings.Join(brief.ChapterLensProtocol, " -> "))
		} else {
			fmt.Fprintf(&sb, "- Mandatory Chapter Dissection Protocol: %s\n", strings.Join(brief.ChapterLensProtocol, " -> "))
		}
	}
	if len(brief.ConceptPillars) > 0 {
		writeConceptPillarsGuidance(&sb, brief.ConceptPillars, opening, closing, chapterOrder, totalChapters)
	}
	return strings.TrimSpace(sb.String())
}

// Translates internal chapter-role enum values into human-readable guidance so snake_case protocol tokens
// never leak into reader-facing tutorial prose.
func formatChapterRoleForPrompt(role string) string {
	switch role {
	case cognitive.ChapterRoleOpeningThesis:
		return "Opening overview chapter (establishes the book thesis, panoramic pillars map, and reading coordinates)"
	case cognitive.ChapterRoleCoreDissection:
		return "Core topic dissection chapter (deep-dives the pillars owned by this chapter)"
	case cognitive.ChapterRoleClosingSynthesis:
		return "Closing synthesis chapter (consolidates verified cross-chapter receipts longitudinally by pillar)"
	default:
		return ""
	}
}

func writeConceptPillarsGuidance(sb *strings.Builder, pillars []cognitive.BookConceptPillar, opening, closing bool, chapterOrder, totalChapters int) {
	switch {
	case opening && !closing:
		sb.WriteString("- Book-Wide Concept Pillars Map (MANDATORY: present this full panoramic map upfront before diving into details so readers see the whole structure and reading coordinates first):\n")
	case closing:
		sb.WriteString("- Book-Wide Concept Pillars Synthesis (MANDATORY: organize the final synthesis longitudinally by these pillars, mapping each pillar to verified file#symbol or usage receipts across chapters, core takeaways, and boundaries/caveats):\n")
	default:
		sb.WriteString("- Book-Wide Concept Pillars (cover the pillars owned by this chapter thoroughly following the chapter protocol above, and echo related pillars concisely):\n")
	}
	for _, p := range pillars {
		if strings.TrimSpace(p.Name) == "" {
			continue
		}
		owned := false
		var refStrs []string
		for _, ch := range p.ChapterRefs {
			if ch > 0 && (totalChapters <= 0 || ch <= totalChapters) {
				refStrs = append(refStrs, fmt.Sprintf("Ch%d", ch))
				if chapterOrder > 0 && ch == chapterOrder {
					owned = true
				}
			}
		}
		tag := ""
		if !opening && !closing && chapterOrder > 0 {
			if owned {
				tag = " [PRIMARY IN THIS CHAPTER]"
			} else {
				tag = " [BOOK CONTEXT]"
			}
		}
		refSuffix := ""
		if len(refStrs) > 0 {
			refSuffix = fmt.Sprintf(" (%s)", strings.Join(refStrs, ", "))
		}
		focus := p.EffectiveFocus()
		takeaway := p.EffectiveTakeaway()
		switch {
		case focus != "" && takeaway != "":
			fmt.Fprintf(sb, "  * %s%s%s — Focus: %s | Takeaway: %s\n", p.Name, tag, refSuffix, focus, takeaway)
		case focus != "":
			fmt.Fprintf(sb, "  * %s%s%s — Focus: %s\n", p.Name, tag, refSuffix, focus)
		case takeaway != "":
			fmt.Fprintf(sb, "  * %s%s%s — Takeaway: %s\n", p.Name, tag, refSuffix, takeaway)
		default:
			fmt.Fprintf(sb, "  * %s%s%s\n", p.Name, tag, refSuffix)
		}
	}
}
