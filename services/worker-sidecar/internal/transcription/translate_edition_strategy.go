package transcription

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"

	"github.com/opengits/worker-sidecar/internal/chapter"
	"github.com/opengits/worker-sidecar/internal/doc"
	"github.com/opengits/worker-sidecar/internal/mdx"
)

const (
	translateChunkMaxLen = 28000
	translateChunkMinLen = 12000
)

var errSourceChapterNotReady = errors.New("source chapter not yet transcribed; deferring translation")

func sourceTranslationRepoIDs(prep *PrepareResult) []string {
	if prep == nil || prep.Doc.RepoProfile == nil {
		return nil
	}
	var ids []string
	seen := make(map[string]bool, 2)
	// Star-topology SSOT prefers root mother edition first so sibling translations never chain-drift.
	for _, key := range []string{"translationOfRepositoryId", "sourceRepositoryIdForTranslation"} {
		if raw, ok := prep.Doc.RepoProfile[key].(string); ok {
			trimmed := strings.TrimSpace(raw)
			if trimmed != "" && trimmed != prep.Doc.RepositoryID && !seen[trimmed] {
				seen[trimmed] = true
				ids = append(ids, trimmed)
			}
		}
	}
	return ids
}

func isTranslatedEditionPrep(prep *PrepareResult) bool {
	return len(sourceTranslationRepoIDs(prep)) > 0
}

type editionTranslateStrategy struct{}

func (editionTranslateStrategy) Name() string { return "edition_translate" }

func (editionTranslateStrategy) Match(env TranscriptionExecutionContext) bool {
	return isTranslatedEditionPrep(env.Prep)
}

func (editionTranslateStrategy) Execute(ctx context.Context, env TranscriptionExecutionContext) (BodyOutcome, string, error) {
	prep := env.Prep
	deps := env.Deps
	if deps.Llm == nil {
		return BodyFailed, "", errors.New("llm gateway client not configured")
	}

	sourceStore, ok := deps.Store.(TranslatedSourceStore)
	if !ok || sourceStore == nil {
		return BodyFailed, "", errors.New("translated source reader not configured")
	}

	candidateIDs := sourceTranslationRepoIDs(prep)
	var sourceMdx string
	var sourceStatus string
	var lookupErr error

	for _, srcRepoID := range candidateIDs {
		c, st, err := sourceStore.GetTranslatedSourceDocument(ctx, srcRepoID, prep.Doc.Path)
		if err != nil {
			lookupErr = err
			continue
		}
		if st != "" {
			sourceStatus = st
			sourceMdx = c
			if st == DocStatusProcessed && strings.TrimSpace(c) != "" {
				break
			}
		}
	}

	if sourceStatus == "" {
		if lookupErr != nil {
			return BodyFailed, "", fmt.Errorf("load source chapter %s failed: %w", prep.Doc.Path, lookupErr)
		}
		return BodyFailed, "", fmt.Errorf("source chapter not found for translation: %s", prep.Doc.Path)
	}

	if sourceStatus != DocStatusProcessed || strings.TrimSpace(sourceMdx) == "" {
		if sourceStatus == DocStatusUnprocessed || sourceStatus == DocStatusProcessing {
			return BodyDeferred, "", errSourceChapterNotReady
		}
		return BodyFailed, "", fmt.Errorf("source chapter unavailable (status=%s) for %s", sourceStatus, prep.Doc.Path)
	}

	targetLang := derefStrPtr(prep.Effective.TargetLanguage)
	if targetLang == "" && prep.Doc.RepoProfile != nil {
		if rawLang, ok := prep.Doc.RepoProfile["targetLanguage"].(string); ok {
			targetLang = strings.TrimSpace(rawLang)
		}
	}
	if targetLang == "" || targetLang == "none" {
		return BodyFailed, "", errors.New("targetLanguage missing for edition translation")
	}

	if snapshot := chapter.ResolveModuleSnapshotFromProfile(prep.Doc.RepoProfile, prep.Doc.Path, prep.Doc.Title); snapshot != nil && len(snapshot.Files) > 0 {
		prep.Doc.SourceFiles = snapshot.Files
	}

	env.Reporter.SetChunkLabel("存量轻量翻译")
	env.Reporter.Report(ctx, "正在提取代码块并轻量翻译...", 20, true)
	maskedMdx, frozenSlots := FreezeFencedCodeSlots(sourceMdx)
	sourceHash := normalizeContentHash(sourceMdx, "")
	if sourceHash != "" {
		prep.Fingerprint = normalizeContentHash(prep.Fingerprint+"\x00"+sourceHash, targetLang)
	}
	glossary := ""
	if prep.Doc.RepoProfile != nil {
		if rawGlossary, ok := prep.Doc.RepoProfile["translationGlossary"].(string); ok {
			glossary = strings.TrimSpace(rawGlossary)
		}
	}

	uid := env.RequestedBy
	fp := prep.Fingerprint
	var translatedMasked string
	if len(maskedMdx) > translateChunkMaxLen {
		savedChunks, _ := deps.Store.CheckpointLoad(ctx, prep.Doc.ID, fp)
		out, outcome, err := translateMaskedChunks(ctx, env, maskedMdx, savedChunks, fp, targetLang, glossary)
		if err != nil {
			return outcome, "", err
		}
		translatedMasked = out
	} else {
		singleCtx := env.Reporter.WrapContext(ctx, 20, 88, "存量轻量翻译")
		out, outcome, err := translateSingleMaskedMdx(singleCtx, deps, uid, targetLang, glossary, maskedMdx)
		if err != nil {
			return outcome, "", err
		}
		translatedMasked = out
	}

	rehydrated, missing := RehydrateFencedCodeSlots(translatedMasked, frozenSlots)
	if len(missing) > 0 && len(maskedMdx) <= translateChunkMaxLen {
		log.Printf("[edition-translate] retrying single-shot translation due to missing code slots %v for %s", missing, prep.Doc.Path)
		retryCtx := env.Reporter.WrapContext(ctx, 50, 88, "补充槽位校验")
		retried, outcome, err := translateMaskedMdxWithRetry(retryCtx, deps, uid, targetLang, glossary, maskedMdx, missing, "")
		if err != nil {
			return outcome, "", err
		}
		rehydrated, missing = RehydrateFencedCodeSlots(retried, frozenSlots)
	}
	if len(missing) > 0 {
		return BodyFailed, "", fmt.Errorf("translated chapter dropped frozen code slots %v for %s", missing, prep.Doc.Path)
	}

	env.Reporter.Report(ctx, "正在执行译文 MDX 校验...", 92, true)
	pipeline := MdxConvergencePipeline{
		LlmClient:     deps.Llm,
		RepairPurpose: "mdx_repair",
		DocPath:       prep.Doc.Path,
		Validator: func(source string) (bool, string) {
			if deps.Web != nil {
				v, msg, verr := deps.Web.ValidateMdx(ctx, source)
				if verr == nil {
					return v, msg
				}
			}
			return mdx.ValidateDetailed(source)
		},
	}
	convRes := pipeline.Execute(ctx, rehydrated, &uid)
	if convRes.ValidationError != "" {
		return BodyFailed, "", fmt.Errorf("translated mdx validation failed for %s: %s", prep.Doc.Path, convRes.ValidationError)
	}

	if sourceHash != "" {
		if hashRecorder, ok := deps.Store.(TranslatedSourceHashRecorder); ok && hashRecorder != nil {
			_ = hashRecorder.RecordTranslatedSourceHash(ctx, prep.Doc.RepositoryID, prep.Doc.Path, sourceHash)
		}
	}

	prep.ContentDegraded = false
	prep.GenerationLevel = doc.GenerationLevelTranslated
	return BodyDone, convRes.FinalContent, nil
}

func translateMaskedMdxWithRetry(
	ctx context.Context,
	deps BodyDeps,
	uid string,
	targetLang string,
	glossary string,
	maskedContent string,
	missing []int,
	driftHint string,
) (string, BodyOutcome, error) {
	vars := map[string]any{
		"targetLanguage": targetLang,
		"content":        maskedContent,
	}
	if glossary != "" {
		vars["glossary"] = glossary
	}
	if len(missing) > 0 {
		vars["missingSlotsHint"] = formatMissingSlotTokens(missing)
	}
	if driftHint != "" {
		vars["structuralDriftHint"] = driftHint
	}
	res, err := withLlmRetry(ctx, func() (LlmTextResult, error) {
		return deps.Llm.Complete(ctx, "tutorial_mdx_translate", vars, &uid)
	})
	if err != nil {
		if isDeferrableErr(err) {
			return "", BodyDeferred, err
		}
		return "", BodyFailed, err
	}
	if res.FinishReason == "length" {
		return "", BodyFailed, errors.New("tutorial_mdx_translate completion truncated by token limit")
	}
	if strings.TrimSpace(res.Text) == "" {
		return "", BodyFailed, errors.New("tutorial_mdx_translate returned empty completion")
	}
	return extractBySentinel(res.Text), BodyDone, nil
}

func translateSingleMaskedMdx(
	ctx context.Context,
	deps BodyDeps,
	uid string,
	targetLang string,
	glossary string,
	maskedContent string,
) (string, BodyOutcome, error) {
	expected := findCodeSlotIndices(maskedContent)
	out, outcome, err := translateMaskedMdxWithRetry(ctx, deps, uid, targetLang, glossary, maskedContent, nil, "")
	if err != nil {
		return "", outcome, err
	}
	missing := missingCodeSlotsFromExpected(out, expected)
	driftHint := VerifyTranslationStructure(maskedContent, out)
	if len(missing) > 0 || driftHint != "" {
		retried, rOutcome, rErr := translateMaskedMdxWithRetry(ctx, deps, uid, targetLang, glossary, maskedContent, missing, driftHint)
		if rErr != nil {
			return "", rOutcome, rErr
		}
		if stillMissing := missingCodeSlotsFromExpected(retried, expected); len(stillMissing) > 0 {
			return "", BodyFailed, fmt.Errorf("chunk dropped frozen code slots %v", stillMissing)
		}
		if stillDrift := VerifyTranslationStructure(maskedContent, retried); stillDrift != "" {
			return "", BodyFailed, fmt.Errorf("translated segment failed 1:1 structural conservation: %s", stillDrift)
		}
		return retried, BodyDone, nil
	}
	return out, BodyDone, nil
}

func translateMaskedChunks(
	ctx context.Context,
	env TranscriptionExecutionContext,
	maskedMdx string,
	savedChunks map[int]string,
	fp string,
	targetLang string,
	glossary string,
) (string, BodyOutcome, error) {
	chunks := splitMarkdownIntoChunksWithOptions(maskedMdx, translateChunkMaxLen, translateChunkMinLen)
	results := make([]string, len(chunks))
	var missing []int
	var savedIndices []int
	for i := range chunks {
		if s, ok := savedChunks[i]; ok && s != "" {
			results[i] = s
			savedIndices = append(savedIndices, i)
		} else {
			missing = append(missing, i)
		}
	}
	env.Reporter.InitChunks(len(chunks), savedIndices)

	var firstErr error
	var firstOutcome = BodyFailed
	var mu sync.Mutex
	var wg sync.WaitGroup
	sem := make(chan struct{}, effectiveChunkConcurrency())

	for _, i := range missing {
		chunk := chunks[i]
		wg.Add(1)
		go func(idx int, c string) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				return
			}
			defer func() { <-sem }()

			mu.Lock()
			stopped := firstErr != nil
			mu.Unlock()
			if stopped {
				return
			}

			chunkCtx := env.Reporter.WrapChunkContext(ctx, idx, len(chunks))
			out, outcome, err := translateSingleMaskedMdx(chunkCtx, env.Deps, env.RequestedBy, targetLang, glossary, c)
			if err != nil {
				mu.Lock()
				if firstErr == nil {
					firstErr = err
					firstOutcome = outcome
				}
				mu.Unlock()
				return
			}
			env.Reporter.MarkChunkDone(ctx, idx)
			_ = env.Deps.Store.CheckpointSave(ctx, env.Prep.Doc.ID, env.RequestedBy, fp, idx, len(chunks), out)
			results[idx] = out
		}(i, chunk)
	}
	wg.Wait()

	if firstErr != nil {
		return "", firstOutcome, firstErr
	}
	return joinMarkdownChunks(results), BodyDone, nil
}
