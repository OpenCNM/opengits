package transcription

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/opengits/worker-sidecar/internal/doc"
	"github.com/opengits/worker-sidecar/internal/mdx"
	"github.com/opengits/worker-sidecar/internal/pipeline"
	"github.com/opengits/worker-sidecar/internal/platform/client"
	"github.com/opengits/worker-sidecar/internal/platform/policy"
	"github.com/opengits/worker-sidecar/internal/transform"
)

type TranscriptionExecutionContext struct {
	Cfg         Config
	Deps        BodyDeps
	Prep        *PrepareResult
	RequestedBy string
	Content     string
	HadOriginal bool
	Reporter    *progressReporter
	GatewayVars func(map[string]any) map[string]any
}

type TranscriptionStrategy interface {
	Name() string
	Match(env TranscriptionExecutionContext) bool
	Execute(ctx context.Context, env TranscriptionExecutionContext) (BodyOutcome, string, error)
}

type virtualCodeChapterStrategy struct{}

func (virtualCodeChapterStrategy) Name() string { return "virtual_code_chapter" }

func (virtualCodeChapterStrategy) Match(env TranscriptionExecutionContext) bool {
	return env.Prep != nil && env.Prep.Doc.VirtualChapter
}

func (virtualCodeChapterStrategy) Execute(ctx context.Context, env TranscriptionExecutionContext) (BodyOutcome, string, error) {
	return runCodeChapterTranscription(ctx, env.Cfg, env.Deps, env.Prep, env.RequestedBy)
}

type jitTranslateStrategy struct{}

func (jitTranslateStrategy) Name() string { return "jit_translate" }

func (jitTranslateStrategy) Match(env TranscriptionExecutionContext) bool {
	return env.Prep != nil && !env.Prep.Effective.ForceEnhance && env.HadOriginal
}

func (jitTranslateStrategy) Execute(ctx context.Context, env TranscriptionExecutionContext) (BodyOutcome, string, error) {
	prep := env.Prep
	deps := env.Deps
	content := env.Content
	needLang := prep.Effective.TargetLanguage != nil && *prep.Effective.TargetLanguage != "" && *prep.Effective.TargetLanguage != "none"

	if !needLang || !prep.Doc.IsMarkdown {
		if !prep.Doc.IsMarkdown {
			content = transform.EnsureCodeWrappedAsMdx(prep.Doc.Path, content)
		}
		prep.GenerationLevel = doc.GenerationLevelOriginal
		return BodyDone, content, nil
	}

	env.Reporter.Report(ctx, "正在请求模型生成译文...", 20, true)
	llmCtx := env.Reporter.WrapContext(ctx, 20, 85, "文档翻译")
	uid := env.RequestedBy
	res, err := withLlmRetry(ctx, func() (LlmTextResult, error) {
		return deps.Llm.Complete(llmCtx, "doc_translate", env.GatewayVars(map[string]any{"content": content}), &uid)
	})
	if err == nil && pipeline.IsTruncatedFinishReason(res.FinishReason) {
		err = errors.New("doc_translate completion truncated by token limit")
	}
	if err != nil {
		if isDeferrableErr(err) {
			return BodyDeferred, "", err
		}
		return BodyFailed, "", err
	}
	translated, err := translatedTextOrOriginal(res.Text, content)
	if err != nil {
		return BodyFailed, "", err
	}

	targetLang := derefStrPtr(prep.Effective.TargetLanguage)
	env.Reporter.Report(ctx, "正在采样质检译文完整度...", 88, true)
	verifiedText, degraded := VerifyAndHealTranslation(ctx, deps.Llm, translated, content, targetLang, &uid)
	if degraded {
		return BodyFailed, "", fmt.Errorf("translation fidelity verification failed for %s", prep.Doc.Path)
	}
	translated = verifiedText

	env.Reporter.Report(ctx, "正在执行 AST 校验与装甲收敛...", 90, true)
	converged, convErr := runStrategyConvergence(ctx, deps, prep.Doc.Path, translated, &uid)
	if convErr != nil {
		return BodyFailed, "", convErr
	}
	prep.ContentDegraded = false
	prep.GenerationLevel = doc.GenerationLevelTranslated
	return BodyDone, converged, nil
}

type aiEnhanceStrategy struct{}

func (aiEnhanceStrategy) Name() string { return "ai_enhance" }

func (aiEnhanceStrategy) Match(env TranscriptionExecutionContext) bool {
	return true
}

func (s aiEnhanceStrategy) Execute(ctx context.Context, env TranscriptionExecutionContext) (BodyOutcome, string, error) {
	prep := env.Prep
	content := env.Content
	deps := env.Deps
	uid := env.RequestedBy

	if !prep.Doc.IsMarkdown || !prep.Doc.EnableAIEnhance {
		if !prep.Doc.IsMarkdown {
			content = transform.EnsureCodeWrappedAsMdx(prep.Doc.Path, content)
		}
		prep.GenerationLevel = doc.GenerationLevelOriginal
		return BodyDone, content, nil
	}

	if deps.Llm == nil {
		return BodyFailed, "", errors.New("llm gateway client not configured")
	}

	transformed := content
	fp := prep.Fingerprint
	savedChunks, _ := deps.Store.CheckpointLoad(ctx, prep.Doc.ID, fp)

	needLang := prep.Effective.TargetLanguage != nil && *prep.Effective.TargetLanguage != "" && *prep.Effective.TargetLanguage != "none"
	condensation := "balanced"
	if v := prep.Effective.AICondensation; v != nil && *v != "" {
		condensation = *v
	}

	var finalContent string
	degradedToTranslate := false
	if len(transformed) > chunkMaxLen {
		fc, degTrans, outcome, err := executeMultiChunkTranscription(ctx, env, transformed, savedChunks, fp, needLang, condensation)
		if err != nil {
			return outcome, "", err
		}
		finalContent = fc
		degradedToTranslate = degTrans
	} else {
		env.Reporter.Report(ctx, "正在请求模型生成转录正文...", 20, true)
		singleCtx := env.Reporter.WrapContext(ctx, 20, 85, "文档转录")
		llmRes, outcome, err := transcribeSingle(singleCtx, deps, prep, uid, needLang, transformed, env.GatewayVars)
		if err != nil {
			return outcome, "", err
		}
		if llmRes.text != transformed {
			_ = deps.Store.CheckpointSave(ctx, prep.Doc.ID, uid, fp, 0, 1, llmRes.text)
		}
		finalContent = llmRes.text
		degradedToTranslate = llmRes.degradedToTranslate
	}

	if needLang {
		targetLang := derefStrPtr(prep.Effective.TargetLanguage)
		env.Reporter.Report(ctx, "正在采样质检译文完整度...", 88, true)
		verifiedText, degraded := VerifyAndHealTranslation(ctx, deps.Llm, finalContent, transformed, targetLang, &uid)
		if degraded {
			return BodyFailed, "", fmt.Errorf("translation fidelity verification failed for %s", prep.Doc.Path)
		}
		finalContent = verifiedText
	}

	env.Reporter.Report(ctx, "正在执行 AST 校验与装甲收敛...", 90, true)

	converged, convErr := runStrategyConvergence(ctx, deps, prep.Doc.Path, finalContent, &uid)
	if convErr != nil {
		return BodyFailed, "", convErr
	}
	prep.ContentDegraded = false
	if degradedToTranslate {
		// Downgrade to translated level when doc_transcribe_enhance_localize fell back to plain doc_translate.
		prep.GenerationLevel = doc.GenerationLevelTranslated
	} else {
		prep.GenerationLevel = doc.GenerationLevelEnhanced
	}
	return BodyDone, converged, nil
}

// Converges strategy-generated MDX through NewStandardConvergencePipeline without a raw-source fallback so unrepairable drafts fail closed.
func runStrategyConvergence(ctx context.Context, deps BodyDeps, docPath, source string, uid *string) (string, error) {
	convPipeline := pipeline.NewStandardConvergencePipeline(pipeline.StandardConvergenceConfig{
		LlmClient: deps.Llm,
		DocPath:   docPath,
		Validator: func(s string) (bool, string) {
			if deps.Web != nil {
				v, msg, err := deps.Web.ValidateMdx(ctx, s)
				if err == nil {
					return v, msg
				}
			}
			return mdx.ValidateDetailed(s)
		},
	})
	convRes := convPipeline.Execute(ctx, source, uid)
	if convRes.WasFallbackUsed || convRes.ValidationError != "" {
		return "", fmt.Errorf("mdx convergence failed for %s: %s", docPath, convRes.ValidationError)
	}
	return convRes.FinalContent, nil
}

type chunkExecResult struct {
	text                string
	archivable          bool
	degradedToTranslate bool
	outcome             BodyOutcome
}

// runCheckpointedChunks executes missing markdown chunks concurrently under the
// bounded chunk semaphore, preserving checkpoint resume, progress reporting,
// and first-error short-circuit semantics across transcription and translation.
func runCheckpointedChunks(
	ctx context.Context,
	env TranscriptionExecutionContext,
	chunks []string,
	savedChunks map[int]string,
	fp string,
	process func(chunkCtx context.Context, idx int, chunk string) (chunkExecResult, error),
) (string, bool, BodyOutcome, error) {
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
	firstOutcome := BodyFailed
	var degradedToTranslate bool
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
			res, err := process(chunkCtx, idx, c)
			if err != nil {
				mu.Lock()
				if firstErr == nil {
					firstErr = err
					if res.outcome != BodyDone {
						firstOutcome = res.outcome
					} else if isDeferrableErr(err) {
						firstOutcome = BodyDeferred
					}
				}
				mu.Unlock()
				results[idx] = c
				return
			}
			if res.degradedToTranslate {
				mu.Lock()
				degradedToTranslate = true
				mu.Unlock()
			}
			env.Reporter.MarkChunkDone(ctx, idx)
			if res.archivable {
				// Never checkpoint source-fallback chunks so resume retries LLM processing instead of skipping them.
				_ = env.Deps.Store.CheckpointSave(ctx, env.Prep.Doc.ID, env.RequestedBy, fp, idx, len(chunks), res.text)
			}
			results[idx] = res.text
		}(i, chunk)
	}
	wg.Wait()

	if firstErr != nil {
		return "", degradedToTranslate, firstOutcome, firstErr
	}
	return joinMarkdownChunks(results), degradedToTranslate, BodyDone, nil
}

func executeMultiChunkTranscription(
	ctx context.Context,
	env TranscriptionExecutionContext,
	transformed string,
	savedChunks map[int]string,
	fp string,
	needLang bool,
	condensation string,
) (string, bool, BodyOutcome, error) {
	chunks := splitMarkdownIntoChunks(transformed)
	return runCheckpointedChunks(ctx, env, chunks, savedChunks, fp, func(chunkCtx context.Context, _ int, c string) (chunkExecResult, error) {
		chunkRes, err := transcribeChunk(chunkCtx, env.Deps, env.Prep, env.RequestedBy, needLang, condensation, c, env.GatewayVars)
		if err != nil {
			return chunkExecResult{}, err
		}
		return chunkExecResult{
			text:                chunkRes.text,
			archivable:          chunkRes.archivable,
			degradedToTranslate: chunkRes.degradedToTranslate,
		}, nil
	})
}

type TranscriptionStrategyDispatcher struct {
	strategies []TranscriptionStrategy
}

func NewTranscriptionStrategyDispatcher(strategies ...TranscriptionStrategy) *TranscriptionStrategyDispatcher {
	return &TranscriptionStrategyDispatcher{strategies: strategies}
}

func DefaultTranscriptionStrategyDispatcher() *TranscriptionStrategyDispatcher {
	return NewTranscriptionStrategyDispatcher(
		editionTranslateStrategy{},
		virtualCodeChapterStrategy{},
		jitTranslateStrategy{},
		aiEnhanceStrategy{},
	)
}

func (d *TranscriptionStrategyDispatcher) Dispatch(ctx context.Context, env TranscriptionExecutionContext) (BodyOutcome, string, error) {
	for _, s := range d.strategies {
		if s.Match(env) {
			return s.Execute(ctx, env)
		}
	}
	return BodyDone, env.Content, nil
}

type TranscriptionCoordinator struct {
	cfg        Config
	deps       BodyDeps
	dispatcher *TranscriptionStrategyDispatcher
}

func NewTranscriptionCoordinator(cfg Config, deps BodyDeps) *TranscriptionCoordinator {
	return &TranscriptionCoordinator{
		cfg:        cfg,
		deps:       deps,
		dispatcher: DefaultTranscriptionStrategyDispatcher(),
	}
}

func (c *TranscriptionCoordinator) Coordinate(ctx context.Context, jobId, documentId, requestedBy, optionsJSON string) (BodyOutcome, string) {
	// Frame-1 budget preflight rejects before prepare/CAS; non-budget preflight errors fail open to gateway check.
	if bp, ok := c.deps.Store.(BudgetProbeStore); ok && bp != nil {
		if err := bp.CheckLlmBudget(ctx, requestedBy); err != nil {
			if isDeferrableErr(err) {
				return BodyDeferred, ""
			}
			log.Printf("[transcription-body] budget precheck unavailable for %s: %v (gateway gate remains authoritative)", documentId, err)
		}
	}

	prep, outcome, errMsg := c.runPrepare(ctx, documentId, requestedBy, optionsJSON)
	if outcome != BodyDone || prep == nil {
		return outcome, errMsg
	}
	ctx = client.WithStrictModelOverride(ctx, prep.PreferredProvider, prep.ExplicitModel, prep.StrictPreferredModel)
	switch prep.Outcome {
	case "noop":
		return BodyDone, ""
	case "fingerprint-hit":
		if c.deps.FinalizeStore != nil && prep.Model != "" {
			_ = c.deps.FinalizeStore.RecordTranscriptionModel(ctx, repoIdOf(prep), prep.Model)
		}
		c.syncLlmEdgesAsync(prep, requestedBy)
		return BodyDone, ""
	}

	content, err := c.acquireContent(ctx, prep)
	if err != nil {
		log.Printf("[transcription-body] transform failed for %s: %v", prep.Doc.Path, err)
		return BodyFailed, fmt.Sprintf("transform failed: %v", err)
	}

	stopHeartbeat, locked, err := c.acquireLockAndHeartbeat(ctx, prep.Doc.ID, prep.Effective.ForceEnhance)
	if err != nil {
		log.Printf("[transcription-body] CAS lock failed for %s: %v", prep.Doc.ID, err)
		return BodyFailed, fmt.Sprintf("cas lock failed: %v", err)
	}
	if !locked {
		return BodyDone, ""
	}
	defer stopHeartbeat()

	var llmUsageTotal int64
	execDeps := c.deps
	if execDeps.Llm != nil {
		execDeps.Llm = &llmUsageWrapper{inner: execDeps.Llm, total: &llmUsageTotal}
	}

	reporter := newProgressReporter(execDeps.Store, prep.Doc.ID, 3*time.Second)
	reporter.Report(ctx, "正在准备转录材料...", 15, true)

	hadOriginal := strings.TrimSpace(derefStrPtr(prep.Doc.Content)) != ""
	env := TranscriptionExecutionContext{
		Cfg:         c.cfg,
		Deps:        execDeps,
		Prep:        prep,
		RequestedBy: requestedBy,
		Content:     content,
		HadOriginal: hadOriginal,
		Reporter:    reporter,
		GatewayVars: buildGatewayVars(prep),
	}

	stratOutcome, finalContent, bodyErr := c.dispatcher.Dispatch(ctx, env)

	if bodyErr != nil {
		if stratOutcome == BodyDeferred || isDeferrableErr(bodyErr) {
			// Leaves Document in PROCESSING on budget/rate-limit or source-pending deferral to avoid UI polling flicker.
			return BodyDeferred, ""
		}
		persistedMsg := formatTranscriptionError(bodyErr)
		if err := c.deps.Store.ClearProcessingStatus(ctx, documentId, DocStatusError, persistedMsg); err != nil {
			log.Printf("[transcription-body] status writeback to ERROR failed for %s: %v (stale-reaper will recover)", documentId, err)
		}
		return BodyFailed, persistedMsg
	}
	_ = stratOutcome

	return c.finalizeAndSettle(ctx, prep, finalContent, requestedBy, llmUsageTotal)
}

func (c *TranscriptionCoordinator) runPrepare(ctx context.Context, documentId, requestedBy, optionsJSON string) (*PrepareResult, BodyOutcome, string) {
	if c.deps.PrepareFunc == nil {
		log.Printf("[transcription-body] prepare executor not configured for %s", documentId)
		return nil, BodyFailed, "prepare executor not configured"
	}
	prepareOpts := doc.PrepareOptions{UserID: requestedBy}
	if optionsJSON != "" && optionsJSON != "null" {
		var o struct {
			Enhance              bool   `json:"enhance"`
			Model                string `json:"model"`
			PreferredProvider    string `json:"preferredProvider"`
			StrictPreferredModel bool   `json:"strictPreferredModel"`
			TargetLanguage       string `json:"targetLanguage"`
			CustomPrompt         string `json:"customPrompt"`
			TranscriptionPreset  string `json:"transcriptionPreset"`
			StylePackId          string `json:"stylePackId"`
			AICondensation       string `json:"aiCondensation"`
			TeachingDepth        string `json:"teachingDepth"`
		}
		if err := json.Unmarshal([]byte(optionsJSON), &o); err != nil {
			log.Printf("[transcription-body] job options unmarshal failed for %s: %v", documentId, err)
		} else {
			prepareOpts.ForceEnhance = o.Enhance
			prepareOpts.Model = o.Model
			prepareOpts.PreferredProvider = o.PreferredProvider
			prepareOpts.StrictPreferredModel = o.StrictPreferredModel
			prepareOpts.TargetLanguage = o.TargetLanguage
			prepareOpts.CustomPrompt = o.CustomPrompt
			prepareOpts.TranscriptionPreset = o.TranscriptionPreset
			prepareOpts.StylePackId = o.StylePackId
			prepareOpts.AICondensation = o.AICondensation
			prepareOpts.TeachingDepth = o.TeachingDepth
		}
	}
	prep, err := c.deps.PrepareFunc(ctx, documentId, requestedBy, prepareOpts)
	if err != nil {
		log.Printf("[transcription-body] prepare failed for %s: %v", documentId, err)
		return nil, BodyFailed, fmt.Sprintf("prepare failed: %v", err)
	}
	switch prep.Outcome {
	case "noop", "fingerprint-hit", "ready":
		return prep, BodyDone, ""
	default:
		return nil, BodyFailed, fmt.Sprintf("prepare unknown outcome: %s", prep.Outcome)
	}
}

// backgroundEdgeSyncs bounds the edge extractions that run after a chapter reports done, so a batch
// of chapters does not hit the gateway at once, and lets shutdown wait for them.
var backgroundEdgeSyncs = newBoundedBackground(4)

// boundedBackground runs units of work with a concurrency limit. A unit waits for a slot instead of
// giving up: a dropped edge extraction leaves the chapter's concept edges stale until the chapter is
// finalized again.
type boundedBackground struct {
	slots     chan struct{}
	running   sync.WaitGroup
	drainOnce sync.Once
	draining  chan struct{}
}

func newBoundedBackground(slots int) *boundedBackground {
	return &boundedBackground{slots: make(chan struct{}, slots), draining: make(chan struct{})}
}

func (b *boundedBackground) submit(fn func()) {
	b.running.Add(1)
	go func() {
		defer b.running.Done()
		select {
		case b.slots <- struct{}{}:
			// A slot taken while a drain began must be given back: nothing new starts after it.
			select {
			case <-b.draining:
				<-b.slots
				return
			default:
			}
		case <-b.draining:
			return
		}
		defer func() { <-b.slots }()
		fn()
	}()
}

// drain stops admitting queued units and waits for the running ones. It is safe to call again.
func (b *boundedBackground) drain(ctx context.Context) error {
	b.drainOnce.Do(func() { close(b.draining) })
	done := make(chan struct{})
	go func() {
		b.running.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// DrainLlmEdgeSyncs runs before the database pool closes: an extraction cut off by a closed pool
// leaves its chapter's edges stale.
func DrainLlmEdgeSyncs(ctx context.Context) error {
	return backgroundEdgeSyncs.drain(ctx)
}

func (c *TranscriptionCoordinator) syncLlmEdgesAsync(prep *PrepareResult, requestedBy string) {
	if prep == nil || prep.ReuseContent == "" || repoIdOf(prep) == "" {
		return
	}
	edgeStore, ok := c.deps.FinalizeStore.(LlmEdgesStore)
	if !ok || c.deps.Llm == nil {
		return
	}
	llm, store := c.deps.Llm, edgeStore
	repoId, docId, content, uid := repoIdOf(prep), prep.Doc.ID, prep.ReuseContent, requestedBy
	prefProvider, prefModel, strictPreferred := prep.PreferredProvider, prep.ExplicitModel, prep.StrictPreferredModel
	backgroundEdgeSyncs.submit(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		ctx = client.WithStrictModelOverride(ctx, prefProvider, prefModel, strictPreferred)
		SyncLlmEdgesForDocument(ctx, llm, store, repoId, docId, content, uid)
	})
}

func (c *TranscriptionCoordinator) acquireContent(ctx context.Context, prep *PrepareResult) (string, error) {
	content := derefStrPtr(prep.Doc.Content)
	if isTranslatedEditionPrep(prep) {
		return content, nil
	}
	if !prep.Doc.VirtualChapter && content == "" {
		return fetchDocContent(ctx, c.cfg, c.deps, prep)
	}
	return content, nil
}

func (c *TranscriptionCoordinator) acquireLockAndHeartbeat(ctx context.Context, documentId string, forceEnhance bool) (func(), bool, error) {
	ok, err := c.deps.Store.CasProcessing(ctx, documentId, forceEnhance)
	if err != nil {
		return func() {}, false, err
	}
	if !ok {
		return func() {}, false, nil
	}

	hbStop := make(chan struct{})
	var hbWG sync.WaitGroup
	hbWG.Add(1)
	// Tick well under the frontend 90s stall threshold so long pre-first-chunk LLM waits keep the lease fresh.
	const documentLeaseHeartbeatInterval = 25 * time.Second
	go func() {
		defer hbWG.Done()
		t := time.NewTicker(documentLeaseHeartbeatInterval)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-hbStop:
				return
			case <-t.C:
				hbCtx, hbCancel := context.WithTimeout(ctx, 5*time.Second)
				_ = c.deps.Store.HeartbeatDocument(hbCtx, documentId)
				hbCancel()
			}
		}
	}()
	var stopOnce sync.Once
	stopHeartbeat := func() {
		stopOnce.Do(func() {
			close(hbStop)
			hbWG.Wait()
		})
	}
	return stopHeartbeat, true, nil
}

func isZeroLlmOriginalPassThrough(prep *PrepareResult) bool {
	return prep != nil && prep.GenerationLevel == doc.GenerationLevelOriginal && !prep.ContentDegraded
}

func (c *TranscriptionCoordinator) finalizeAndSettle(ctx context.Context, prep *PrepareResult, finalContent, requestedBy string, llmUsageTotal int64) (BodyOutcome, string) {
	documentId := prep.Doc.ID
	if c.deps.FinalizeStore == nil {
		log.Printf("[transcription-body] finalize store not configured for %s", documentId)
		if err := c.deps.Store.ClearProcessingStatus(ctx, documentId, DocStatusError, "finalize store not configured"); err != nil {
			log.Printf("[transcription-body] status writeback to ERROR failed for %s: %v", documentId, err)
		}
		return BodyFailed, "finalize store not configured"
	}
	effectiveModel := prep.Model
	if isZeroLlmOriginalPassThrough(prep) {
		effectiveModel = ""
	}
	if err := Finalize(ctx, c.cfg, c.deps.FinalizeStore, prep, finalContent, requestedBy, effectiveModel); err != nil {
		log.Printf("[transcription-body] finalize(go) failed for %s: %v", documentId, err)
		if wbErr := c.deps.Store.ClearProcessingStatus(ctx, documentId, DocStatusError, truncate(err.Error(), 500)); wbErr != nil {
			log.Printf("[transcription-body] status writeback to ERROR failed for %s: %v (stale-reaper will recover)", documentId, wbErr)
		}
		return BodyFailed, truncate(err.Error(), 500)
	}
	if llmUsageTotal > 0 {
		if recorder, ok := c.deps.FinalizeStore.(interface {
			RecordTranscriptionTokens(ctx context.Context, repositoryId string, tokens int) error
		}); ok {
			_ = recorder.RecordTranscriptionTokens(ctx, repoIdOf(prep), int(llmUsageTotal))
		}
	}
	// Synchronous, within the job: the chapter reports done only once its edges are in place.
	if llmEdgeStore, ok := c.deps.FinalizeStore.(LlmEdgesStore); ok {
		SyncLlmEdgesForDocument(ctx, c.deps.Llm, llmEdgeStore, repoIdOf(prep), documentId, finalContent, requestedBy)
	}
	if c.deps.OnIndexRefresh != nil {
		c.deps.OnIndexRefresh(repoIdOf(prep))
	}
	_ = c.deps.Store.ClearCheckpoint(ctx, documentId)
	_ = c.deps.Store.NotifyDone(ctx, documentId, requestedBy)
	_ = c.deps.Store.UpdateProgress(ctx, documentId, "编纂完成", 100)
	c.maybeRunBookAudit(prep, requestedBy)
	return BodyDone, ""
}

func buildGatewayVars(prep *PrepareResult) func(extra map[string]any) map[string]any {
	condensation := "balanced"
	if v := prep.Effective.AICondensation; v != nil && *v != "" {
		condensation = *v
	}
	return func(extra map[string]any) map[string]any {
		vars := map[string]any{
			"targetLanguage":   derefStrPtr(prep.Effective.TargetLanguage),
			"condensationMode": condensation,
			"content":          "",
		}
		stylePreset := ""
		if v := prep.Effective.TranscriptionPreset; v != nil {
			vars["stylePreset"] = *v
			stylePreset = strings.TrimSpace(*v)
		}
		isDisabledPreset := strings.EqualFold(stylePreset, "cheatsheet") || strings.EqualFold(stylePreset, "faithful")
		if snap, packID, _ := resolveEffectiveStylePack(prep, isDisabledPreset); snap != nil {
			vars["stylePack"] = snap
		} else if packID != "" {
			vars["stylePackId"] = packID
		}
		if v := prep.Effective.CustomPrompt; v != nil {
			vars["customPrompt"] = *v
		}
		if prep.Effective.TeachingDepth != nil && *prep.Effective.TeachingDepth != "" {
			vars["teachingDepth"] = *prep.Effective.TeachingDepth
		} else if prep.Effective.TranscriptionPreset != nil && *prep.Effective.TranscriptionPreset != "" {
			if d, ok := presetTeachingDepth[*prep.Effective.TranscriptionPreset]; ok {
				vars["teachingDepth"] = d
			}
		}
		for k, v := range extra {
			vars[k] = v
		}
		return vars
	}
}

func chunkConcurrencyFromEnv() int {
	if v := os.Getenv("TRANSCRIPTION_CHUNK_CONCURRENCY"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 1 && n <= 16 {
			return n
		}
	}
	return 3
}

func effectiveChunkConcurrency() int {
	return policy.ResolveTranscriptionChunkConcurrency(
		policy.CachedTranscriptionChunkConcurrency(),
		chunkConcurrencyFromEnv(),
	)
}
