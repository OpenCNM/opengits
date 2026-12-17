package pipelineb

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/opengits/worker-sidecar/internal/atlas"
	"github.com/opengits/worker-sidecar/internal/cognitive"
	"github.com/opengits/worker-sidecar/internal/platform/client"
	"github.com/opengits/worker-sidecar/internal/platform/httpx"
	"github.com/opengits/worker-sidecar/internal/rsg"
	"github.com/opengits/worker-sidecar/internal/sse"
)

type PreviousOutlineChapter struct {
	Index     int      `json:"index,omitempty"`
	PartTitle string   `json:"partTitle,omitempty"`
	Title     string   `json:"title"`
	Files     []string `json:"files,omitempty"`
}

type TreeOutlineRequest struct {
	Owner            string                   `json:"owner"`
	Repo             string                   `json:"repo"`
	SHA              string                   `json:"sha,omitempty"`
	RepoDir          string                   `json:"repoDir,omitempty"`
	Token            string                   `json:"token,omitempty"`
	GitHubToken      string                   `json:"githubToken,omitempty"`
	TargetLanguage   string                   `json:"targetLanguage,omitempty"`
	FileCap          int                      `json:"fileCap,omitempty"`
	Prefix           string                   `json:"prefix,omitempty"`
	UserID           string                   `json:"userId,omitempty"`
	ExcludedPaths    []string                 `json:"excludedPaths,omitempty"`
	CustomPrompt     string                   `json:"customPrompt,omitempty"`
	PreviousOutline  []PreviousOutlineChapter `json:"previousOutline,omitempty"`
	Pacing           string                   `json:"pacing,omitempty"`
	TeachingDepth       string `json:"teachingDepth,omitempty"`
	LearnerArchetype    string `json:"learnerArchetype,omitempty"`
	TranscriptionPreset string `json:"transcriptionPreset,omitempty"`
	BudgetMs            int64  `json:"budgetMs,omitempty"`
	Retry             bool                     `json:"retry,omitempty"`
	RollupLevel       int                      `json:"rollupLevel,omitempty"`
	PreferredProvider    string                   `json:"preferredProvider,omitempty"`
	PreferredModel       string                   `json:"preferredModel,omitempty"`
	StrictPreferredModel bool                     `json:"strictPreferredModel,omitempty"`
}

type Handler struct {
	patternsFn func() cognitive.Patterns
	defsFn     func() *rsg.LanguageDefinitions
	ensureDir  func(ctx context.Context, owner, repo, sha string) (string, error)
	planner    PlannerModel
	model      OutlineModel
	sampler    OutlineSampler
	plannerFor func(userId string) PlannerModel
	modelFor   func(userId string) OutlineModel
	samplerFor func(userId string) OutlineSampler
	CacheDir    string
	ArchiveRoot string
	atlasStore  atlas.Store
	statDir     func(owner, repo, sha string) bool
	prep       *PrepTracker

	GitHubToken           string
	GitHubAPIBase         string
	UserAgent             string
	treeFetcher           func(ctx context.Context, apiBase, owner, repo, sha, token, userAgent string) (*client.GitTreeResponse, error)
	blobFetcher           func(ctx context.Context, apiBase, owner, repo, sha string, paths []string, token, userAgent string) (map[string]string, error)
	concurrentBlobFetcher func(ctx context.Context, apiBase, owner, repo, sha string, paths []string, token, userAgent string) (map[string]string, bool, error)
	pingInterval          time.Duration
}

func NewHandler(
	patternsFn func() cognitive.Patterns,
	defsFn func() *rsg.LanguageDefinitions,
	ensureDir func(ctx context.Context, owner, repo, sha string) (string, error),
	planner PlannerModel,
	model OutlineModel,
	sampler ...OutlineSampler,
) *Handler {
	var s OutlineSampler
	if len(sampler) > 0 {
		s = sampler[0]
	}
	return &Handler{
		patternsFn: patternsFn, defsFn: defsFn, ensureDir: ensureDir,
		planner: planner, model: model, sampler: s,
		plannerFor:            func(string) PlannerModel { return planner },
		modelFor:              func(string) OutlineModel { return model },
		samplerFor:            func(string) OutlineSampler { return s },
		prep:                  NewPrepTracker(),
		treeFetcher:           client.GithubFetchTreeRecursive,
		blobFetcher:           client.GithubBatchGetBlobsGraphQL,
		concurrentBlobFetcher: client.GithubConcurrentBatchGetBlobsGraphQL,
	}
}

func (h *Handler) SetSampler(sampler OutlineSampler) *Handler {
	h.sampler = sampler
	h.samplerFor = func(string) OutlineSampler { return sampler }
	return h
}

func (h *Handler) SetGitHubConfig(token, apiBase, userAgent string) *Handler {
	h.GitHubToken = token
	h.GitHubAPIBase = apiBase
	h.UserAgent = userAgent
	return h
}

// Clear concurrentBlobFetcher when legacy fetchers are injected so test doubles take effect.
func (h *Handler) SetFetchers(
	treeFetcher func(ctx context.Context, apiBase, owner, repo, sha, token, userAgent string) (*client.GitTreeResponse, error),
	blobFetcher func(ctx context.Context, apiBase, owner, repo, sha string, paths []string, token, userAgent string) (map[string]string, error),
) *Handler {
	h.treeFetcher = treeFetcher
	h.blobFetcher = blobFetcher
	h.concurrentBlobFetcher = nil
	return h
}

func (h *Handler) SetConcurrentBlobFetcher(
	f func(ctx context.Context, apiBase, owner, repo, sha string, paths []string, token, userAgent string) (map[string]string, bool, error),
) *Handler {
	h.concurrentBlobFetcher = f
	return h
}

func (h *Handler) SetArchiveStat(statDir func(owner, repo, sha string) bool) *Handler {
	h.statDir = statDir
	return h
}

func (h *Handler) WithUserFactories(
	plannerFor func(userId string) PlannerModel,
	modelFor func(userId string) OutlineModel,
	samplerFor ...func(userId string) OutlineSampler,
) *Handler {
	h.plannerFor = plannerFor
	h.modelFor = modelFor
	if len(samplerFor) > 0 && samplerFor[0] != nil {
		h.samplerFor = samplerFor[0]
	}
	return h
}

type reqModelOverrides struct {
	UserID              string
	CustomPrompt        string
	Pacing              string
	TeachingDepth       string
	LearnerArchetype    string
	TranscriptionPreset string
	Prefix              string
	PreviousOutline     string
}

func overridesFromReq(req TreeOutlineRequest) reqModelOverrides {
	return reqModelOverrides{
		UserID:              req.UserID,
		CustomPrompt:        req.CustomPrompt,
		Pacing:              req.Pacing,
		TeachingDepth:       req.TeachingDepth,
		LearnerArchetype:    req.LearnerArchetype,
		TranscriptionPreset: req.TranscriptionPreset,
		Prefix:              req.Prefix,
	}
}

func (h *Handler) samplerForReq(ov reqModelOverrides) OutlineSampler {
	var base OutlineSampler
	if h.samplerFor != nil {
		base = h.samplerFor(ov.UserID)
	} else {
		base = h.sampler
	}
	if base == nil {
		return nil
	}
	if gs, ok := base.(*GatewaySampler); ok {
		clone := *gs
		if ov.CustomPrompt != "" {
			clone.CustomPrompt = ov.CustomPrompt
		}
		if ov.TeachingDepth != "" {
			clone.TeachingDepth = ov.TeachingDepth
		}
		if ov.LearnerArchetype != "" {
			clone.LearnerArchetype = ov.LearnerArchetype
		}
		if ov.TranscriptionPreset != "" {
			clone.TranscriptionPreset = ov.TranscriptionPreset
		}
		return &clone
	}
	return base
}

func formatPreviousOutline(items []PreviousOutlineChapter) string {
	if len(items) == 0 {
		return ""
	}
	var sb strings.Builder
	for i, item := range items {
		title := strings.TrimSpace(item.Title)
		if title == "" {
			continue
		}
		idx := item.Index
		if idx <= 0 {
			idx = i + 1
		}
		part := strings.TrimSpace(item.PartTitle)
		if part != "" {
			fmt.Fprintf(&sb, "%d. [%s] %s", idx, part, title)
		} else {
			fmt.Fprintf(&sb, "%d. %s", idx, title)
		}
		if len(item.Files) > 0 {
			limit := min(len(item.Files), 5)
			fmt.Fprintf(&sb, " (files: %s)", strings.Join(item.Files[:limit], ", "))
		}
		sb.WriteByte('\n')
		if sb.Len() >= 2500 {
			break
		}
	}
	return strings.TrimSpace(sb.String())
}

func (h *Handler) plannerForReq(ov reqModelOverrides) PlannerModel {
	var base PlannerModel
	if h.plannerFor != nil {
		base = h.plannerFor(ov.UserID)
	} else {
		base = h.planner
	}
	if base == nil {
		return nil
	}
	if gp, ok := base.(*GatewayPlanner); ok {
		clone := *gp
		if ov.CustomPrompt != "" {
			clone.CustomPrompt = ov.CustomPrompt
		}
		if ov.Pacing != "" {
			clone.Pacing = ov.Pacing
		}
		if ov.TeachingDepth != "" {
			clone.TeachingDepth = ov.TeachingDepth
		}
		if ov.LearnerArchetype != "" {
			clone.LearnerArchetype = ov.LearnerArchetype
		}
		if ov.TranscriptionPreset != "" {
			clone.TranscriptionPreset = ov.TranscriptionPreset
		}
		if ov.PreviousOutline != "" {
			clone.PreviousOutline = ov.PreviousOutline
		}
		return &clone
	}
	return base
}

func (h *Handler) modelForReq(ov reqModelOverrides) OutlineModel {
	var base OutlineModel
	if h.modelFor != nil {
		base = h.modelFor(ov.UserID)
	} else {
		base = h.model
	}
	if base == nil {
		return nil
	}
	if gm, ok := base.(*GatewayModel); ok {
		clone := *gm
		if ov.CustomPrompt != "" {
			clone.CustomPrompt = ov.CustomPrompt
		}
		if ov.TeachingDepth != "" {
			clone.TeachingDepth = ov.TeachingDepth
		}
		if ov.LearnerArchetype != "" {
			clone.LearnerArchetype = ov.LearnerArchetype
		}
		if ov.Pacing != "" {
			clone.Pacing = ov.Pacing
		}
		if ov.TranscriptionPreset != "" {
			clone.TranscriptionPreset = ov.TranscriptionPreset
		}
		if ov.Prefix != "" {
			clone.Prefix = ov.Prefix
		}
		if ov.PreviousOutline != "" {
			clone.PreviousOutline = ov.PreviousOutline
		}
		return &clone
	}
	return base
}

func (h *Handler) HandleTreeOutline(w http.ResponseWriter, r *http.Request) {
	var req TreeOutlineRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		httpx.Error(w, http.StatusBadRequest, "invalid request body: "+err.Error())
		return
	}
	if req.Owner == "" || req.Repo == "" {
		httpx.Error(w, http.StatusBadRequest, "owner and repo are required")
		return
	}

	isStream := strings.Contains(r.Header.Get("Accept"), "text/event-stream") || r.URL.Query().Get("stream") == "1"

	var sw *sse.Writer
	var cb ProgressCallback
	if isStream {
		var sseErr error
		sw, sseErr = sse.NewWriter(w)
		if sseErr != nil {
			httpx.Error(w, http.StatusInternalServerError, "sse unsupported: "+sseErr.Error())
			return
		}
		cb = func(step ProgressStep) {
			_ = sw.SendEvent("", "step", step)
		}
		pInterval := 4 * time.Second
		if h.pingInterval > 0 {
			pInterval = h.pingInterval
		}
		ticker := time.NewTicker(pInterval)
		stopPing := make(chan struct{})
		var pingWg sync.WaitGroup
		pingWg.Add(1)
		go func() {
			defer pingWg.Done()
			for {
				select {
				case <-ticker.C:
					if err := sw.SendComment("ping"); err != nil {
						return
					}
				case <-stopPing:
					return
				case <-r.Context().Done():
					return
				}
			}
		}()
		defer func() {
			ticker.Stop()
			close(stopPing)
			pingWg.Wait()
		}()
	}

	sendError := func(status int, msg string) {
		if isStream && sw != nil {
			_ = sw.SendEvent("", "error", map[string]any{
				"message": msg,
				"status":  status,
			})
		} else {
			httpx.Error(w, status, msg)
		}
	}

	sendPipelineError := func(prefix string, err error) {
		var planErr *PlanErrorWithDiagnostics
		var diag *PipelineDiagnostics
		if errors.As(err, &planErr) {
			d := planErr.Diagnostics
			diag = &d
			log.Printf("[pipelineb] diag plan_failed repo=%s/%s sha=%s needRollupRequested=%d needRollupCapped=%v planDegenerateTriggered=%v planDegenerateRecovered=%v",
				req.Owner, req.Repo, req.SHA, d.NeedRollupRequested, d.NeedRollupCapped, d.PlanDegenerateTriggered, d.PlanDegenerateRecovered)
		}
		var gw *client.LlmGatewayError
		if errors.As(err, &gw) {
			status := gw.Status
			if status == 0 {
				status = client.MapLlmErrorCodeToStatus(gw.Code)
			}
			if isStream && sw != nil {
				payload := map[string]any{
					"message":         prefix + gw.Message,
					"upstreamMessage": gw.Message,
					"status":          status,
					"code":            gw.Code,
				}
				if gw.Provider != "" {
					payload["provider"] = gw.Provider
				}
				if gw.Model != "" {
					payload["model"] = gw.Model
				}
				if gw.UpstreamStatus > 0 {
					payload["upstreamStatus"] = gw.UpstreamStatus
				}
				if gw.UpstreamCode != "" {
					payload["upstreamCode"] = gw.UpstreamCode
				}
				if diag != nil {
					payload["diagnostics"] = *diag
				}
				_ = sw.SendEvent("", "error", payload)
			} else {
				httpx.Error(w, status, prefix+err.Error())
			}
			return
		}
		// Log full error internally and surface a path-redacted diagnostic reason so UI never shows a black-box error.
		log.Printf("[pipelineb] pipeline_error repo=%s/%s sha=%s err=%v", req.Owner, req.Repo, req.SHA, err)
		sendError(http.StatusInternalServerError, prefix+formatSafeOutlinePipelineError(err))
	}

	sendSuccess := func(status int, payload map[string]any) {
		if isStream && sw != nil {
			_ = sw.SendEvent("", "complete", payload)
		} else {
			httpx.WriteJSON(w, status, payload)
		}
	}

	lang := req.TargetLanguage
	// Reject "none" (doc-transcription sentinel) so generative outlines never instruct the LLM to write in "none".
	if lang == "" || lang == "none" {
		lang = "zh-CN"
	}

	patterns := h.patternsFn()
	modelExecRec := client.NewModelExecutionRecorder()
	reqCtx := client.WithStrictModelOverride(r.Context(), req.PreferredProvider, req.PreferredModel, req.StrictPreferredModel)
	reqCtx = client.WithModelExecutionRecorder(reqCtx, modelExecRec)

	var m *RepoMap
	var sampling *SamplingStats
	if h.CacheDir != "" && req.SHA != "" {
		if cache, err := LoadTreeMap(h.CacheDir, req.Owner, req.Repo, req.SHA); err == nil && cache.Tree != nil {
			candidate := cache.ToRepoMap(req.Repo)
			hasLocalSource := req.RepoDir != "" || (h.statDir != nil && h.statDir(req.Owner, req.Repo, req.SHA))
			if candidate != nil && cache.IsSampled() && hasLocalSource {
				log.Printf("[pipelineb] bypassing sampled treemap cache for %s/%s@%s: local archive available for full AST", req.Owner, req.Repo, req.SHA)
			} else {
				m = candidate
			}
			if cb != nil && m != nil {
				cb(ProgressStep{
					Stage:  "tree",
					Title:  "已读取仓库目录",
					Detail: fmt.Sprintf("共 %d 个文件", len(m.Files)),
				})
			}
		}
	}

	if m == nil && req.RepoDir != "" {
		if _, err := os.Stat(req.RepoDir); err != nil {
			sendError(http.StatusBadGateway, "repo dir unavailable: "+err.Error())
			return
		}
		var buildErr error
		m, buildErr = h.loadCachedOrBuild(req.RepoDir, req, patterns)
		if buildErr != nil {
			sendError(http.StatusBadGateway, "repo map build failed: "+buildErr.Error())
			return
		}
		if cb != nil && m != nil && m.Tree != nil {
			cb(ProgressStep{
				Stage:  "tree",
				Title:  "代码树本地提取完成",
				Detail: fmt.Sprintf("已感知 %d 个文件", m.Tree.FileCount),
			})
		}
	}

	if m == nil && req.RepoDir == "" && h.statDir != nil && req.SHA != "" && h.statDir(req.Owner, req.Repo, req.SHA) {
		if h.ensureDir == nil {
			sendError(http.StatusServiceUnavailable, "archive ensure not configured")
			return
		}
		dir, err := h.ensureDir(r.Context(), req.Owner, req.Repo, req.SHA)
		if err != nil {
			sendError(http.StatusBadGateway, "archive ensure failed: "+err.Error())
			return
		}
		if _, err := os.Stat(dir); err != nil {
			sendError(http.StatusBadGateway, "repo dir unavailable: "+err.Error())
			return
		}
		var buildErr error
		m, buildErr = h.loadCachedOrBuild(dir, req, patterns)
		if buildErr != nil {
			sendError(http.StatusBadGateway, "repo map build failed: "+buildErr.Error())
			return
		}
		if cb != nil && m != nil && m.Tree != nil {
			cb(ProgressStep{
				Stage:  "tree",
				Title:  "代码树归档提取完成",
				Detail: fmt.Sprintf("已感知 %d 个文件", m.Tree.FileCount),
			})
		}
	}

	if m == nil && req.RepoDir == "" && req.SHA != "" {
		key := PrepKey(req.Owner, req.Repo, req.SHA)
		if req.Retry {
			h.prep.Reset(key)
		}
		if failed, perr := h.prep.ConsumeFailed(key); failed {
			sendError(http.StatusBadGateway, "repo preparation failed: "+perr)
			return
		} else if st, _ := h.prep.Get(key); st == PrepStatusRunning {
			sendSuccess(http.StatusAccepted, map[string]any{
				"ok":           true,
				"preparing":    true,
				"status":       PrepStatusRunning,
				"detail":       "大型仓库首次解析：正在后台下载归档并构建代码地图，就绪后自动继续",
				"retryAfterMs": PrepPollIntervalMs,
			})
			return
		}

		treeMap, samplingStats, treeErr := h.tryTreeFirst(reqCtx, req, patterns, cb)
		if treeErr == nil && treeMap != nil && treeMap.Tree != nil {
			m = treeMap
			sampling = samplingStats
			// Only inline maps that parsed every content entry may enter the shared cache; partial or sampled
			// results stay per-request and are superseded by the archive build.
			if h.CacheDir != "" && req.Prefix == "" && sampling != nil && sampling.Strategy == SamplingStrategyFullAst {
				_, _ = SaveTreeMap(h.CacheDir, req.Owner, req.Repo, req.SHA, NewTreeMapCache(req.SHA, m, TreeMapSourceFullAst))
			}
		} else {
			if treeErr != nil && strings.Contains(treeErr.Error(), "truncated") {
				log.Printf("[pipelineb] diag tree_first_truncated repo=%s/%s sha=%s fallback=202_coldstart_archive",
					req.Owner, req.Repo, req.SHA)
			}
			if h.statDir != nil {
				h.launchPrep(req)
				sendSuccess(http.StatusAccepted, map[string]any{
					"ok":           true,
					"preparing":    true,
					"status":       PrepStatusRunning,
					"detail":       "大型仓库首次解析：正在后台下载归档并构建代码地图，就绪后自动继续",
					"retryAfterMs": PrepPollIntervalMs,
				})
				return
			}
			if h.ensureDir == nil {
				sendError(http.StatusServiceUnavailable, "archive ensure not configured")
				return
			}
			dir, err := h.ensureDir(r.Context(), req.Owner, req.Repo, req.SHA)
			if err != nil {
				sendError(http.StatusBadGateway, "archive ensure failed: "+err.Error())
				return
			}
			var buildErr error
			m, buildErr = h.loadCachedOrBuild(dir, req, patterns)
			if buildErr != nil {
				sendError(http.StatusBadGateway, "repo map build failed: "+buildErr.Error())
				return
			}
		}
	} else if m == nil && req.RepoDir == "" {
		if h.ensureDir == nil {
			sendError(http.StatusServiceUnavailable, "archive ensure not configured")
			return
		}
		dir, err := h.ensureDir(r.Context(), req.Owner, req.Repo, req.SHA)
		if err != nil {
			sendError(http.StatusBadGateway, "archive ensure failed: "+err.Error())
			return
		}
		var buildErr error
		m, buildErr = h.loadCachedOrBuild(dir, req, patterns)
		if buildErr != nil {
			sendError(http.StatusBadGateway, "repo map build failed: "+buildErr.Error())
			return
		}
	}

	// Snapshot canonical full-tree directory hashes BEFORE prefix scoping or auto-pruning excluded dirs
	// so surviving real directories keep their immutable full-repo fingerprints for L1 atlas seeding & 0-LLM hits.
	if m != nil && m.Tree != nil && len(m.DirStructHashes) == 0 {
		m.DirStructHashes = CollectDirStructHashes(m.Tree)
	}

	m = scopeMapToPrefix(m, req.Prefix)
	if strings.TrimSpace(req.Prefix) != "" && m != nil {
		m.IsScopedOrPruned = true
	}

	// Fail closed when map building leaves Tree nil instead of panicking on FileCount dereference.
	if m == nil || m.Tree == nil {
		sendError(http.StatusBadGateway, "repo map unavailable (build failed or empty archive)")
		return
	}

	if len(req.ExcludedPaths) > 0 {
		m.IsScopedOrPruned = true
		m.Tree = PruneTree(m.Tree, req.ExcludedPaths)
		m.Files = m.Tree.LeafFiles()
		m.TotalLOC = 0
		keptSet := make(map[string]bool, len(m.Files))
		for _, f := range m.Files {
			m.TotalLOC += f.LOC
			keptSet[f.Path] = true
		}
		filterRepoMapMetadata(m, func(p string) bool { return keptSet[p] }, func(pref string) bool {
			return !isPathExcluded(pref, req.ExcludedPaths)
		})
		m.EstTokens = estimateTokensFor(m)
	}

	m = h.enrichMapWithThematicSampling(reqCtx, m, req, patterns, cb)
	h.attachAtlasNodes(reqCtx, req, m)

	handlerBudget := 15 * time.Minute
	if req.BudgetMs > 0 {
		if d := time.Duration(req.BudgetMs) * time.Millisecond; d < handlerBudget {
			handlerBudget = d
		}
	}
	ctx, cancel := context.WithTimeout(reqCtx, handlerBudget)
	defer cancel()

	// Route depth using full Tree.FileCount rather than truncated len(Files) so large repos do not force depth 1.
	intent := ResolveOutlineIntent(req.CustomPrompt, req.Prefix)
	ctx = WithOutlineIntent(ctx, intent)
	ctx = WithIntentTopics(ctx, m.IntentTopics, m.ExcludeHints)

	ov := overridesFromReq(req)
	if req.CustomPrompt != "" && len(req.PreviousOutline) > 0 {
		ov.PreviousOutline = formatPreviousOutline(req.PreviousOutline)
	}
	plannerInst := h.plannerForReq(ov)
	modelInst := h.modelForReq(ov)

	effectiveCap := MaxFilesInMap(req.FileCap)
	if m.Tree.FileCount <= effectiveCap {
		if cb != nil {
			cb(ProgressStep{
				Stage:  "plan",
				Title:  "快速大纲生成",
				Detail: fmt.Sprintf("仓库规模适中 (%d 文件)，正在进行单阶段大纲生成", m.Tree.FileCount),
			})
		}
		res, err := RunWithIntent(ctx, m, modelInst, patterns, lang, intent)
		if err != nil {
			sendPipelineError("outline failed: ", err)
			return
		}
		subsystems := DiscoverSubsystemsForRepoMap(m, patterns)
		AttachSubtreeCompanionsWithMap(res.Chapters, m.Tree, m, subsystems, intent.IsThematic())
		macroTopo := BuildMacroTopology(m, "", 1, patterns)
		excludedFiles := ComputeExcludedFiles(m, res.Chapters, intent.IsThematic())
		depthOnePayload := map[string]any{
			"ok":            true,
			"depth":         1,
			"repo":          req.Repo,
			"macroTopology": macroTopo,
			"chapters":      res.Chapters,
			"droppedPaths":  res.DroppedPaths,
			"excludedFiles": excludedFiles,
			"stats": samplingStatsFields(map[string]any{
				"files":        len(m.Files),
				"allFiles":     m.Tree.FileCount,
				"durationMs":   res.Duration.Milliseconds(),
				"promptTokens": res.EstPromptTok,
				"diagnostics":  res.Diagnostics,
			}, sampling),
		}
		if res.BookBrief != nil {
			depthOnePayload["bookBrief"] = res.BookBrief
		}
		sendSuccess(http.StatusOK, attachModelExecutionMeta(depthOnePayload, modelExecRec))
		return
	}

	if h.defsFn != nil {
		ctx = WithSubtreeEnricher(ctx, h.makeSubtreeEnricher(req, patterns))
	}
	res, err := RunDrill(ctx, m, plannerInst, modelInst, patterns, lang, req.TeachingDepth, req.RollupLevel, cb)
	if err != nil {
		sendPipelineError("tree outline failed: ", err)
		return
	}

	if res.CurriculumMode == "single" {
		macroTopo := BuildMacroTopology(m, "", 1, patterns)
		excludedFiles := ComputeExcludedFiles(m, res.Chapters, res.Thematic)
		payload := map[string]any{
			"ok":            true,
			"depth":         1,
			"repo":          req.Repo,
			"macroTopology": macroTopo,
			"chapters":      res.Chapters,
			"droppedPaths":  res.DroppedPaths,
			"excludedFiles": excludedFiles,
			"stats": samplingStatsFields(map[string]any{
				"files": len(m.Files), "allFiles": m.Tree.FileCount,
				"durationMs":  res.Duration.Milliseconds(),
				"diagnostics": res.Diagnostics,
			}, sampling),
		}
		if res.BookBrief != nil {
			payload["bookBrief"] = res.BookBrief
		}
		sendSuccess(http.StatusOK, attachModelExecutionMeta(payload, modelExecRec))
		return
	}

	tree := BuildCourseTree(req.Repo, res, skipRootWrapper(m.Tree))
	tree.AttachTopologies(m, patterns)
	excludedFiles := ComputeExcludedFiles(m, res.Chapters, res.Thematic)
	payload := map[string]any{
		"ok":            true,
		"depth":         2,
		"repo":          req.Repo,
		"courseTree":    tree,
		"macroTopology": tree.MacroTopology,
		"chapters":      res.Chapters,
		"droppedPaths":  res.DroppedPaths,
		"excludedFiles": excludedFiles,
		"stats": samplingStatsFields(map[string]any{
			"files": len(m.Files), "allFiles": m.Tree.FileCount,
			"durationMs":  res.Duration.Milliseconds(),
			"diagnostics": res.Diagnostics,
		}, sampling),
	}
	if res.BookBrief != nil {
		payload["bookBrief"] = res.BookBrief
	}
	sendSuccess(http.StatusOK, attachModelExecutionMeta(payload, modelExecRec))
}

func (h *Handler) SetAtlasStore(s atlas.Store) {
	h.atlasStore = s
}

// attachAtlasNodes loads persisted RepoAtlasNode cards in 1 indexed SELECT (<2ms).
// Structural freshness is derived on demand by comparing DirStructHash against m.DirStructHashes
// (Zero-Materialization: no MarkStale DB writes). On unpruned/unscoped canonical trees, non-curated
// orphan cards for directories that no longer exist are garbage-collected asynchronously.
func (h *Handler) attachAtlasNodes(ctx context.Context, req TreeOutlineRequest, m *RepoMap) {
	if h == nil || m == nil || req.Owner == "" || req.Repo == "" || atlas.IsWebDocOwner(req.Owner) {
		return
	}
	if m.Tree != nil && len(m.DirStructHashes) == 0 {
		m.DirStructHashes = CollectDirStructHashes(m.Tree)
	}
	if h.atlasStore == nil {
		return
	}
	readCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	nodes, err := h.atlasStore.ListNodes(readCtx, req.Owner, req.Repo)
	if err != nil || len(nodes) == 0 {
		return
	}

	treeHashes := m.DirStructHashes
	byPath := make(map[string]atlas.Node, len(nodes))
	var orphans []string
	for _, n := range nodes {
		norm := atlas.NormalizeDirPath(n.DirPath)
		if !m.IsScopedOrPruned && len(treeHashes) > 0 {
			if _, exists := treeHashes[norm]; !exists {
				if n.Confidence < atlas.ConfidenceCurated {
					orphans = append(orphans, norm)
				}
				continue
			}
		}
		byPath[norm] = n
	}
	m.AtlasNodes = byPath

	if len(orphans) > 0 {
		owner, repo := req.Owner, req.Repo
		store := h.atlasStore
		go func() {
			sctx, scancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer scancel()
			_ = store.DeleteOrphans(sctx, owner, repo, orphans)
		}()
	}
}

func attachModelExecutionMeta(payload map[string]any, rec *client.ModelExecutionRecorder) map[string]any {
	if rec == nil {
		return payload
	}
	provider, model, fallbackFrom := rec.Snapshot()
	if provider != "" {
		payload["actualProvider"] = provider
	}
	if model != "" {
		payload["actualModel"] = model
	}
	if fallbackFrom != "" {
		payload["fallbackFrom"] = fallbackFrom
	}
	return payload
}

// formatSafeOutlinePipelineError preserves actionable diagnostics (timeout, zero chapters,
// hallucination rejection, gateway transport error) while redacting host filesystem paths.
func formatSafeOutlinePipelineError(err error) string {
	if err == nil {
		return "internal outline pipeline error"
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "outline LLM timed out (deadline exceeded)"
	}
	msg := strings.TrimSpace(err.Error())
	lower := strings.ToLower(msg)
	switch {
	case strings.Contains(lower, "zero valid chapters"):
		return "model produced zero valid chapters (invalid JSON or thinking budget burn)"
	case strings.Contains(lower, "hallucination armor rejected all candidate paths"):
		return "hallucination armor rejected all candidate paths (no physical matches)"
	}
	// Strip host absolute paths while keeping the rest of the error intact.
	parts := strings.Fields(msg)
	for i, tok := range parts {
		if strings.HasPrefix(tok, "/Users/") ||
			strings.HasPrefix(tok, "/app/") ||
			strings.HasPrefix(tok, "/home/") ||
			strings.HasPrefix(tok, "/root/") ||
			strings.HasPrefix(tok, "/var/") ||
			strings.HasPrefix(tok, "/tmp/") {
			parts[i] = "<path>"
		}
	}
	sanitized := strings.Join(parts, " ")
	runes := []rune(sanitized)
	if len(runes) > 240 {
		sanitized = string(runes[:240]) + "…"
	}
	if sanitized == "" {
		return "internal outline pipeline error"
	}
	return sanitized
}
