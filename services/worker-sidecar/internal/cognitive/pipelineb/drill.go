package pipelineb

import (
	"context"
	"fmt"
	"log"
	"os"
	"sort"
	"strconv"
	"sync"
	"time"

	"github.com/opengits/worker-sidecar/internal/cluster"
	"github.com/opengits/worker-sidecar/internal/cognitive"
)

const (
	thematicBroadContainerThreshold = 200
	thematicStubDocMinLOC           = 30
	onDemandSubtreeASTMaxFiles      = 60
)

type SubtreeEnricherFunc func(ctx context.Context, files []FileMap) ([]FileMap, []ASTCallEdge)

type subtreeEnricherCtxKey struct{}

func WithSubtreeEnricher(ctx context.Context, fn SubtreeEnricherFunc) context.Context {
	if fn == nil {
		return ctx
	}
	return context.WithValue(ctx, subtreeEnricherCtxKey{}, fn)
}

func subtreeEnricherFromContext(ctx context.Context) SubtreeEnricherFunc {
	if ctx == nil {
		return nil
	}
	fn, _ := ctx.Value(subtreeEnricherCtxKey{}).(SubtreeEnricherFunc)
	return fn
}

type PlanChapter struct {
	ModuleTitle string   `json:"moduleTitle,omitempty"`
	Name        string   `json:"name"`
	Summary     string   `json:"summary"`
	ChapterRole string   `json:"chapterRole,omitempty"`
	ThesisRole  string   `json:"thesisRole,omitempty"`
	TargetPaths []string `json:"targetPaths"`
	FocusFiles  []string `json:"focusFiles,omitempty"`
	Phase       string   `json:"phase"`
	DrillDown   bool     `json:"drillDown"`
}

type planResponse struct {
	Chapters       []PlanChapter                 `json:"chapters"`
	NeedRoll       []string                      `json:"needRollup"`
	CurriculumMode string                        `json:"curriculumMode"`
	IntentMode     string                        `json:"intentMode,omitempty"`
	BookBrief      *cognitive.BookNarrativeBrief `json:"bookBrief,omitempty"`
}

type PlannerModel interface {
	Plan(ctx context.Context, skeleton string, rollups map[string]string, feedback string, targetLanguage string) (string, error)
}

type DrillResult struct {
	Chapters       []cognitive.OutlineChapter
	Plan           []PlanChapter
	BookBrief      *cognitive.BookNarrativeBrief `json:"bookBrief,omitempty"`
	DroppedPlan    []string
	SkippedTrees   []string
	Replanned      bool
	DroppedPaths   []string
	Duration       time.Duration
	CurriculumMode string
	Thematic       bool
	Diagnostics    PipelineDiagnostics `json:"diagnostics,omitempty"`
}

// Unwrap preserves underlying gateway error codes for errors.As while carrying diagnostics on fail-closed abort.
type PlanErrorWithDiagnostics struct {
	Err         error
	Diagnostics PipelineDiagnostics
}

func (e *PlanErrorWithDiagnostics) Error() string { return e.Err.Error() }

func (e *PlanErrorWithDiagnostics) Unwrap() error { return e.Err }

type PipelineDiagnostics struct {
	NeedRollupRequested       int    `json:"needRollupRequested,omitempty"`
	NeedRollupCapped          bool   `json:"needRollupCapped,omitempty"`
	PlanDegenerateTriggered   bool   `json:"planDegenerateTriggered,omitempty"`
	PlanDegenerateRecovered   bool   `json:"planDegenerateRecovered,omitempty"`
	UncoveredSubsystemCount   int    `json:"uncoveredSubsystemCount,omitempty"`
	HubRecallMissedSubsystems int    `json:"hubRecallMissedSubsystems,omitempty"`
	NeedRollupQuota           int    `json:"needRollupQuota,omitempty"`
	NeedRollupDepth           int    `json:"needRollupDepth,omitempty"`
	IntentMode                string `json:"intentMode,omitempty"`
	TruncatedSalvaged         bool   `json:"truncatedSalvaged,omitempty"`
	ContinuationFailed        bool   `json:"continuationFailed,omitempty"`
}

const drillChapterFileCap = 8

const thematicRollupFileBudget = 12

// Cap default drill concurrency <=2 to avoid saturating the upstream LLM gateway.
const DefaultDrillConcurrency = 2

func DrillConcurrency() int {
	if v := os.Getenv("DRILL_CONCURRENCY"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			return n
		}
	}
	return DefaultDrillConcurrency
}

type ProgressStep struct {
	Stage    string  `json:"stage"`
	Title    string  `json:"title"`
	Detail   string  `json:"detail"`
	Progress float64 `json:"progress,omitempty"`
}

type ProgressCallback func(step ProgressStep)

const (
	TeachingDepthOverview = "overview"
	TeachingDepthStandard = "standard"
	TeachingDepthDeep     = "deep"

	StylePresetCheatsheet = "cheatsheet"
)

const (
	RollupLevelMax               = 3
	rollupQuotaL0, rollupDepthL0 = 3, 1
	rollupQuotaL1, rollupDepthL1 = 4, 1
	rollupQuotaL2, rollupDepthL2 = 5, 2
	rollupQuotaL3, rollupDepthL3 = 8, 2
)

func RollupBudgetForLevel(level int) (quota, depth int) {
	if level < 0 {
		level = 0
	}
	if level > RollupLevelMax {
		level = RollupLevelMax
	}
	switch level {
	case 1:
		return rollupQuotaL1, rollupDepthL1
	case 2:
		return rollupQuotaL2, rollupDepthL2
	case 3:
		return rollupQuotaL3, rollupDepthL3
	default:
		return rollupQuotaL0, rollupDepthL0
	}
}

func RunDrill(ctx context.Context, m *RepoMap, planner PlannerModel, model OutlineModel, patterns cognitive.Patterns, targetLanguage string, teachingDepth string, rollupLevel int, progressFn ...ProgressCallback) (*DrillResult, error) {
	start := time.Now()
	var cb ProgressCallback
	if len(progressFn) > 0 && progressFn[0] != nil {
		cb = progressFn[0]
	}
	subsystems := DiscoverSubsystemsForRepoMap(m, patterns)
	res, err := runDrillLevel(ctx, m, planner, model, patterns, targetLanguage, teachingDepth, subsystems, cb, rollupLevel)
	if err != nil {
		return nil, err
	}
	res.Duration = time.Since(start)
	return res, nil
}

func runDrillLevel(
	ctx context.Context,
	m *RepoMap,
	planner PlannerModel,
	model OutlineModel,
	patterns cognitive.Patterns,
	targetLanguage string,
	teachingDepth string,
	subsystems []SubsystemSpec,
	cb ProgressCallback,
	rollupLevel int,
) (*DrillResult, error) {
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	root := skipRootWrapper(m.Tree)

	stylePreset := ""
	if pa, ok := model.(presetContextAware); ok {
		stylePreset = pa.StylePreset()
	} else if pa, ok := planner.(presetContextAware); ok {
		stylePreset = pa.StylePreset()
	}

	quota, rollupDepth := RollupBudgetForLevel(rollupLevel)
	planResp, replanned, planDiag, err := obtainPlan(ctx, planner, root, targetLanguage, quota, rollupDepth)
	if err != nil {
		return nil, &PlanErrorWithDiagnostics{Err: fmt.Errorf("plan: %w", err), Diagnostics: planDiag}
	}

	thematic := planResp.IntentMode == "thematic_slice"

	effectiveCap := DrillSubtreeFileCap()

	if planResp.CurriculumMode == "single" {
		thematicSingleFocus := thematic && hasAnyFocusFiles(planResp.Chapters)
		if !thematicSingleFocus {
			if m.Tree.FileCount <= 800 {
				singleIntent := resolveEffectiveOutlineIntent(ctx, model)
				if thematic {
					singleIntent.Kind = OutlineIntentThematicCustom
					singleIntent.Mode = IntentModeThematicSlice
					singleIntent.Thematic = true
				} else {
					singleIntent.Kind = OutlineIntentFullTour
					singleIntent.Mode = IntentModeFullRepo
					singleIntent.Thematic = false
				}
				res, err := RunWithIntent(ctx, m, model, patterns, targetLanguage, singleIntent)
				if err != nil {
					return nil, fmt.Errorf("single mode run: %w", err)
				}
				AttachSubtreeCompanionsWithMap(res.Chapters, m.Tree, m, subsystems, thematic)
				// The returned chapters come from outline_map_v1, so its own brief is the one consistent with them.
				brief := res.BookBrief
				if brief == nil {
					brief = planResp.BookBrief
				}
				return &DrillResult{
					Chapters:       res.Chapters,
					Plan:           planResp.Chapters,
					BookBrief:      brief,
					Replanned:      replanned,
					DroppedPaths:   res.DroppedPaths,
					CurriculumMode: "single",
					Diagnostics:    planDiag,
					Thematic:       thematic,
				}, nil
			} else {
				log.Printf("[pipelineb] Guardrail repo size (%d files) exceeds single mode capacity, overriding to matrix mode\n", m.Tree.FileCount)
				planResp.CurriculumMode = "matrix"
			}
		}
	}

	plan := planResp.Chapters

	validPlan := make([]PlanChapter, 0, len(plan))
	droppedPlan := []string{}
	pathSet := map[string]bool{}
	var targets []string

	for _, ch := range plan {
		valid := ch.TargetPaths[:0:0]
		validSeen := make(map[string]bool, len(ch.TargetPaths))
		for _, tp := range ch.TargetPaths {
			sub := findSubtree(root, tp)
			if sub != nil {
				if !validSeen[tp] {
					validSeen[tp] = true
					valid = append(valid, tp)
				}
				if !pathSet[tp] {
					pathSet[tp] = true
					targets = append(targets, tp)
				}
			}
		}
		validFocus, rescuedTargets := resolveFocusTargets(root, ch.FocusFiles)
		for _, rt := range rescuedTargets {
			if !validSeen[rt] {
				validSeen[rt] = true
				valid = append(valid, rt)
			}
			if !pathSet[rt] {
				pathSet[rt] = true
				targets = append(targets, rt)
			}
		}
		ch.FocusFiles = validFocus
		if len(valid) == 0 && len(validFocus) == 0 {
			droppedPlan = append(droppedPlan, ch.Name)
			continue
		}
		ch.TargetPaths = valid
		validPlan = append(validPlan, ch)
	}
	plan = validPlan

	if cb != nil {
		cb(ProgressStep{
			Stage:  "plan",
			Title:  "宏观课程划分完成",
			Detail: fmt.Sprintf("规划出总览课与 %d 个核心子模块", len(validPlan)),
		})
	}

	// Pass full LeafFiles universe to sanitizer because subtree drill extracts files beyond the initial map subset.
	universe, _ := m.Tree.leafFilesIndexed()
	allNodes := make([]cluster.GitNode, 0, len(universe))
	allCandidates := make([]cognitive.CandidateOutlineFile, 0, len(universe))
	for _, f := range universe {
		allNodes = append(allNodes, cluster.GitNode{Path: f.Path, Type: "blob"})
		allCandidates = append(allCandidates, cognitive.CandidateOutlineFile{Path: f.Path, IsDoc: f.IsDoc})
	}

	byPath := map[string][]cognitive.OutlineChapter{}
	skipped := []string{}

	if os.Getenv("DRILL_LLM_SUBTREE") == "1" {
		type subResult struct {
			path     string
			chapters []cognitive.OutlineChapter
			failed   bool
		}
		subCh := make(chan subResult, len(targets))
		var wg sync.WaitGroup
		drillSem := make(chan struct{}, DrillConcurrency())
		totalTargets := len(targets)

		for idx, tp := range targets {
			wg.Add(1)
			go func(targetIdx int, path string) {
				defer wg.Done()
				select {
				case drillSem <- struct{}{}:
				case <-ctx.Done():
					subCh <- subResult{path: path, failed: true}
					return
				}
				defer func() { <-drillSem }()

				if ctx.Err() != nil {
					subCh <- subResult{path: path, failed: true}
					return
				}

				if cb != nil {
					cb(ProgressStep{
						Stage:  "drill",
						Title:  fmt.Sprintf("子课程下钻 (%d/%d)", targetIdx+1, totalTargets),
						Detail: fmt.Sprintf("正在规划: %s", path),
					})
				}

				sub := findSubtree(root, path)
				if sub == nil {
					subCh <- subResult{path: path, failed: true}
					return
				}
				var allSubLeaves []FileMap
				if sub == root {
					allSubLeaves = sub.Files
				} else {
					allSubLeaves = sub.LeafFiles()
				}
				if len(allSubLeaves) == 0 {
					subCh <- subResult{path: path, failed: true}
					return
				}

				leaves := capFiles(allSubLeaves, effectiveCap, thematic)
				subMap := &RepoMap{RepoName: m.RepoName + "/" + sub.Name, Files: leaves, Tree: sub}
				for _, f := range leaves {
					subMap.TotalLOC += f.LOC
				}
				res, err := Run(ctx, subMap, model, patterns, targetLanguage)
				if err != nil || len(res.Chapters) == 0 {
					res, err = Run(ctx, subMap, model, patterns, targetLanguage)
					if err != nil || len(res.Chapters) == 0 {
						subCh <- subResult{path: path, failed: true}
						return
					}
				}
				if cb != nil {
					cb(ProgressStep{
						Stage:  "drill",
						Title:  fmt.Sprintf("子课程下钻 (%d/%d)", targetIdx+1, totalTargets),
						Detail: fmt.Sprintf("完成规划: %s", path),
					})
				}
				subCh <- subResult{path: path, chapters: res.Chapters}
			}(idx, tp)
		}
		wg.Wait()
		close(subCh)

		for r := range subCh {
			if r.failed {
				skipped = append(skipped, r.path)
				continue
			}
			byPath[r.path] = r.chapters
		}
		sort.Strings(skipped)
	} else {
		claimingChapters := make(map[string][]PlanChapter, len(targets))
		for _, pch := range plan {
			if len(pch.FocusFiles) > 0 {
				continue
			}
			for _, tp := range pch.TargetPaths {
				claimingChapters[tp] = append(claimingChapters[tp], pch)
			}
		}
		totalTargets := len(targets)
		for idx, tp := range targets {
			if cb != nil {
				cb(ProgressStep{
					Stage:  "drill",
					Title:  fmt.Sprintf("子课程下钻 (%d/%d)", idx+1, totalTargets),
					Detail: fmt.Sprintf("拓扑装配: %s", tp),
				})
			}
			sub := findSubtree(root, tp)
			if sub == nil {
				skipped = append(skipped, tp)
				continue
			}
			var allSubLeaves []FileMap
			if sub == root {
				allSubLeaves = sub.Files
			} else {
				allSubLeaves = sub.LeafFiles()
			}
			if len(allSubLeaves) == 0 {
				skipped = append(skipped, tp)
				continue
			}
			// Thematic mode skips doc/config entry biases so selection follows AST symbol signal instead of README dominance.
			if thematic {
				allSubLeaves = enrichAndFilterThematicSubtree(ctx, m, allSubLeaves)
			}
			chapterLeaves := filterChapterCandidateFiles(allSubLeaves, patterns)
			sortedLeaves := sortSubtreeFilesForContext(chapterLeaves, teachingDepth, stylePreset, thematic)
			claims := claimingChapters[tp]
			if len(claims) > 1 {
				byPath[tp] = partitionSubtreeWithModel(ctx, model, m, sub, sortedLeaves, claims, drillChapterFileCap, targetLanguage)
			} else {
				byPath[tp] = chunkFilesIntoOutlineChapters(sortedLeaves, drillChapterFileCap)
			}
		}
		sort.Strings(skipped)
	}

	// Claim shared subtree outlines per chapter in order instead of cloning so cross-chapter dedup does not wipe chapters.
	next := map[string]int{}
	lastClaim := map[string]int{}
	var chapters []cognitive.OutlineChapter
	for _, pch := range plan {
		var files []cognitive.ChapterFile
		if len(pch.FocusFiles) > 0 {
			for _, p := range pch.FocusFiles {
				files = append(files, cognitive.ChapterFile{Path: p})
			}
		} else {
			for _, tp := range pch.TargetPaths {
				pool := byPath[tp]
				i := next[tp]
				if i < len(pool) {
					for _, f := range pool[i].Files {
						if len(files) >= drillChapterFileCap {
							break
						}
						files = append(files, f)
					}
					next[tp] = i + 1
					lastClaim[tp] = len(chapters)
				}
			}
		}
		if len(files) == 0 {
			continue
		}
		chapters = append(chapters, cognitive.OutlineChapter{
			Name:        pch.Name,
			Summary:     pch.Summary,
			Files:       files,
			PartTitle:   pch.ModuleTitle,
			ChapterRole: pch.ChapterRole,
			ThesisRole:  pch.ThesisRole,
		})
	}
	for _, tp := range targets {
		pool := byPath[tp]
		if idx, ok := lastClaim[tp]; ok {
			for i := next[tp]; i < len(pool); i++ {
				for _, f := range pool[i].Files {
					if len(chapters[idx].Files) >= drillChapterFileCap {
						break
					}
					chapters[idx].Files = append(chapters[idx].Files, f)
				}
			}
		}
	}

	// Drill into distinct AST symbol anchors or sibling files before sanitization when chapters share one file.
	allCandidates = stabilizeChapterAnchorsAndCandidates(chapters, root, allCandidates)

	var sanOpts []cognitive.SanitizeOption
	if thematic {
		sanOpts = append(sanOpts, cognitive.WithoutReadmeBackfill())
	}
	san := cognitive.SanitizeAndIntersectOutline(chapters, allNodes, "", targetLanguage, allCandidates, patterns, sanOpts...)
	chapters = san.Sanitized
	droppedPaths := san.DroppedPaths

	AttachSubtreeCompanionsWithMap(chapters, m.Tree, m, subsystems, thematic)

	observabilityCustomPrompt := ""
	if ca, ok := model.(teachingContextAware); ok {
		_, observabilityCustomPrompt = ca.TeachingContext()
	} else if ca, ok := planner.(teachingContextAware); ok {
		_, observabilityCustomPrompt = ca.TeachingContext()
	}
	if stylePreset != StylePresetCheatsheet {
		if fb := evaluateSubsystemCoverage(subsystems, chapters, "", teachingDepth, observabilityCustomPrompt); fb != nil {
			planDiag.UncoveredSubsystemCount = len(fb.MissingSubsystems)
			log.Printf("[pipelineb] CoverageGate depth2 warning: uncovered core subsystems %v (summary: %s) — observability only, no replan\n",
				fb.MissingSubsystems, subsystemCoverageSummary(subsystems, chapters, ""))
		}
		if hubFB := EvaluateOutlineHubRecall(chapters, universe, subsystems); hubFB != nil {
			planDiag.HubRecallMissedSubsystems = len(hubFB.MissedSubsystems)
			log.Printf("[pipelineb] HubRecallGate depth2 warning: targeted subsystems missing top-3 hubs %v (recommended=%v)\n",
				hubFB.MissedSubsystems, hubFB.RecommendedHubs)
		}
	}

	if cb != nil {
		cb(ProgressStep{
			Stage:  "assemble",
			Title:  "课程树装配完成",
			Detail: fmt.Sprintf("已汇编 %d 个教学章节并完成全集物理装甲校验", len(chapters)),
		})
	}

	return &DrillResult{
		Chapters:       chapters,
		Plan:           plan,
		BookBrief:      planResp.BookBrief,
		DroppedPlan:    droppedPlan,
		SkippedTrees:   skipped,
		Replanned:      replanned,
		DroppedPaths:   droppedPaths,
		CurriculumMode: planResp.CurriculumMode,
		Diagnostics:    planDiag,
		Thematic:       thematic,
	}, nil
}
