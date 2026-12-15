package pipelineb

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"sort"
	"strings"
	"time"

	"github.com/opengits/worker-sidecar/internal/cognitive"
	"github.com/opengits/worker-sidecar/internal/platform/client"
)

func hasAnyFocusFiles(plan []PlanChapter) bool {
	for _, ch := range plan {
		if len(ch.FocusFiles) > 0 {
			return true
		}
	}
	return false
}

// Detects thematic focusFiles plans that only select peripheral micro-files inside large code subsystems.
func thematicPlanMissesAllPackageHubs(plan []PlanChapter, root *RepoTreeNode) *HubRecallFeedback {
	if root == nil || !hasAnyFocusFiles(plan) {
		return nil
	}
	leaves := root.LeafFiles()
	specs := DiscoverSubsystems(SubsystemSourcesFromLeaves(leaves), nil)
	if len(specs) == 0 {
		return nil
	}
	// Only inspect chapters that explicitly pinned focusFiles (directory targetPaths already drill by ranked hub order).
	var focusChapters []cognitive.OutlineChapter
	for _, ch := range plan {
		if len(ch.FocusFiles) == 0 {
			continue
		}
		vf, _ := resolveFocusTargets(root, ch.FocusFiles)
		if len(vf) == 0 {
			continue
		}
		cfiles := make([]cognitive.ChapterFile, 0, len(vf))
		for _, p := range vf {
			cfiles = append(cfiles, cognitive.ChapterFile{Path: p})
		}
		focusChapters = append(focusChapters, cognitive.OutlineChapter{Name: ch.Name, Files: cfiles})
	}
	if len(focusChapters) == 0 {
		return nil
	}
	return EvaluateOutlineHubRecall(focusChapters, leaves, specs)
}

func hasProductionEvidence(f FileMap) bool {
	return !f.IsTest && !f.IsConfig && !f.IsDoc
}

func isSubstantiveThematicFile(f FileMap) bool {
	return hasProductionEvidence(f) || (f.IsDoc && f.LOC >= thematicStubDocMinLOC)
}

// Compute physical production-code share aligned with ingest TextOnlyRatioThreshold (1 - 0.7 = 0.3)
// so pure documentation repositories are not forced into code-chapter convergence rules.
func repoIsCodeBearing(root *RepoTreeNode) bool {
	if root == nil {
		return false
	}
	prodFiles, contentFiles := 0, 0
	for _, f := range root.LeafFiles() {
		if f.IsConfig || f.IsTest {
			continue
		}
		contentFiles++
		if hasProductionEvidence(f) {
			prodFiles++
		}
	}
	if prodFiles == 0 || contentFiles == 0 {
		return false
	}
	return float64(prodFiles)/float64(contentFiles) >= 0.3
}

func chapterExplicitlyTargetsDocsOrTests(ch PlanChapter, resolved []FileMap) bool {
	if len(ch.FocusFiles) == 0 {
		return false
	}
	for _, f := range resolved {
		if f.IsDoc && f.LOC < thematicStubDocMinLOC {
			return false
		}
	}
	return len(resolved) > 0
}

func findBroadThematicTarget(ch PlanChapter, root *RepoTreeNode) (string, *RepoTreeNode, bool) {
	if root == nil || len(ch.FocusFiles) > 0 {
		return "", nil, false
	}
	for _, tp := range ch.TargetPaths {
		var sub *RepoTreeNode
		if tp == root.Name || tp == "." {
			sub = root
		} else {
			sub = findSubtree(root, tp)
		}
		if sub != nil && sub.FileCount > thematicBroadContainerThreshold && len(sub.Children) > 0 {
			return tp, sub, true
		}
	}
	return "", nil, false
}

func resolvedChapterCandidateFiles(ch PlanChapter, root *RepoTreeNode) []FileMap {
	if root == nil {
		return nil
	}
	leaves, leafIdx := root.leafFilesIndexed()
	var out []FileMap
	if len(ch.FocusFiles) > 0 {
		vf, rt := resolveFocusTargets(root, ch.FocusFiles)
		for _, p := range vf {
			if fm, ok := leafIdx[p]; ok {
				out = append(out, *fm)
			}
		}
		for _, tp := range rt {
			if sub := findSubtree(root, tp); sub != nil {
				out = append(out, sub.LeafFiles()...)
			}
		}
		if len(out) > 0 || len(ch.TargetPaths) == 0 {
			return out
		}
	}
	for _, tp := range ch.TargetPaths {
		var sub *RepoTreeNode
		if tp == root.Name || tp == "." {
			sub = root
		} else {
			sub = findSubtree(root, tp)
		}
		if sub == nil {
			continue
		}
		if sub == root {
			out = append(out, leaves...)
		} else {
			out = append(out, sub.LeafFiles()...)
		}
	}
	return out
}

func chapterMeetsThematicEvidence(idx int, ch PlanChapter, root *RepoTreeNode, codeBearing bool) bool {
	resolved := resolvedChapterCandidateFiles(ch, root)
	if len(resolved) == 0 {
		return false
	}
	if idx == 0 || !codeBearing || chapterExplicitlyTargetsDocsOrTests(ch, resolved) {
		for _, f := range resolved {
			if isSubstantiveThematicFile(f) || (len(ch.FocusFiles) > 0 && f.IsTest) {
				return true
			}
		}
		return false
	}
	for _, f := range resolved {
		if hasProductionEvidence(f) {
			return true
		}
	}
	return false
}

func collectBroadContainerRollups(plan []PlanChapter, root *RepoTreeNode, rollupDepth int, into map[string]string) map[string]string {
	if root == nil {
		return into
	}
	for _, ch := range plan {
		tp, sub, broad := findBroadThematicTarget(ch, root)
		if !broad {
			continue
		}
		if into == nil {
			into = make(map[string]string)
		}
		if _, exists := into[tp]; !exists {
			into[tp] = renderWorkspaceSubtreeRollup(sub, max(rollupDepth, 1))
		}
	}
	return into
}

func renderWorkspaceSubtreeRollup(sub *RepoTreeNode, depth int) string {
	base := RenderSubtreeSkeletonWithFiles(sub, depth, thematicRollupFileBudget)
	leaves := sub.LeafFiles()
	specs := DiscoverSubsystems(SubsystemSourcesFromLeaves(leaves), nil)
	if len(specs) == 0 {
		return base
	}
	var nested []SubsystemSpec
	for _, sp := range specs {
		if sp.Prefix != sub.Path && strings.HasPrefix(sp.Prefix, sub.Path+"/") {
			nested = append(nested, sp)
		}
	}
	if len(nested) == 0 {
		return base
	}
	var sb strings.Builder
	sb.WriteString(base)
	sb.WriteString("discoveredChildSubsystems:\n")
	limit := min(len(nested), 15)
	for i := 0; i < limit; i++ {
		fmt.Fprintf(&sb, "  - %s (files:%d, estLoc:%d)\n", nested[i].Prefix, nested[i].FileCount, nested[i].EstLOC)
	}
	return sb.String()
}

func enrichAndFilterThematicSubtree(ctx context.Context, m *RepoMap, subLeaves []FileMap) []FileMap {
	if len(subLeaves) == 0 {
		return subLeaves
	}
	if enricher := subtreeEnricherFromContext(ctx); enricher != nil && subtreeNeedsOnDemandAST(subLeaves) {
		updated, newEdges := enricher(ctx, subLeaves)
		if len(updated) > 0 {
			byPath := make(map[string]FileMap, len(updated))
			for _, u := range updated {
				byPath[u.Path] = u
			}
			for i := range subLeaves {
				if u, ok := byPath[subLeaves[i].Path]; ok {
					subLeaves[i] = u
				}
			}
			if m != nil && len(newEdges) > 0 {
				m.CallEdges = append(m.CallEdges, newEdges...)
			}
		}
	}
	hasProd := false
	for _, f := range subLeaves {
		if hasProductionEvidence(f) {
			hasProd = true
			break
		}
	}
	if !hasProd {
		return subLeaves
	}
	filtered := make([]FileMap, 0, len(subLeaves))
	for _, f := range subLeaves {
		if f.IsDoc && f.LOC < thematicStubDocMinLOC {
			continue
		}
		filtered = append(filtered, f)
	}
	if len(filtered) > 0 {
		return filtered
	}
	return subLeaves
}

func subtreeNeedsOnDemandAST(leaves []FileMap) bool {
	codeFiles, parsed := 0, 0
	for _, f := range leaves {
		if f.IsTest || f.IsConfig || f.IsDoc {
			continue
		}
		codeFiles++
		if len(f.Exports) > 0 || len(f.TopSymbols) > 0 {
			parsed++
		}
	}
	if codeFiles == 0 {
		return false
	}
	return parsed == 0 || float64(parsed)/float64(codeFiles) < 0.2
}

// findUncoveredIntentTopics deterministically verifies that every resolved user topic
// has at least one of its physical repo files referenced by the planned chapters.
func findUncoveredIntentTopics(plan []PlanChapter, root *RepoTreeNode, topics []ResolvedIntentTopic) []ResolvedIntentTopic {
	if root == nil || len(topics) == 0 || len(plan) == 0 {
		return nil
	}
	_, leafIdx := root.leafFilesIndexed()
	coveredPaths := make(map[string]bool)
	for _, ch := range plan {
		for _, fm := range resolvedChapterCandidateFiles(ch, root) {
			coveredPaths[fm.Path] = true
		}
	}
	var missing []ResolvedIntentTopic
	for _, t := range topics {
		var existingFiles []string
		hit := false
		for _, p := range t.Files {
			if _, ok := leafIdx[p]; !ok {
				continue
			}
			existingFiles = append(existingFiles, p)
			if coveredPaths[p] {
				hit = true
				break
			}
		}
		if !hit && len(existingFiles) > 0 {
			missing = append(missing, ResolvedIntentTopic{
				Topic: t.Topic,
				Files: existingFiles,
			})
		}
	}
	return missing
}

func planFeedbackText(plan []PlanChapter, root *RepoTreeNode, thematic bool) string {
	return planFeedbackTextWithTopics(plan, root, thematic, nil)
}

func planFeedbackTextWithTopics(plan []PlanChapter, root *RepoTreeNode, thematic bool, topics []ResolvedIntentTopic) string {
	if thematic {
		var unresolved []string
		var broadMsgs []string
		var noProdChapters []string
		childHints := make([]string, 0, 10)
		hintSeen := make(map[string]bool)
		addChildHint := func(p string) {
			if p == "" || hintSeen[p] || len(childHints) >= 10 {
				return
			}
			hintSeen[p] = true
			childHints = append(childHints, p)
		}

		codeBearing := repoIsCodeBearing(root)
		for idx, ch := range plan {
			for _, tp := range ch.TargetPaths {
				if tp != root.Name && tp != "." && findSubtree(root, tp) == nil {
					unresolved = append(unresolved, tp)
				}
			}
			if len(ch.FocusFiles) > 0 {
				vf, rt := resolveFocusTargets(root, ch.FocusFiles)
				if len(vf) == 0 && len(rt) == 0 {
					unresolved = append(unresolved, ch.FocusFiles...)
				}
			}
			if tp, sub, broad := findBroadThematicTarget(ch, root); broad {
				broadMsgs = append(broadMsgs, fmt.Sprintf("%s (%d files)", tp, sub.FileCount))
				specs := DiscoverSubsystems(SubsystemSourcesFromLeaves(sub.LeafFiles()), nil)
				for _, sp := range specs {
					if sp.Prefix != "" && sp.Prefix != tp && !sp.IsAuxiliary {
						addChildHint(sp.Prefix)
					}
				}
				if len(childHints) == 0 {
					kids := append([]*RepoTreeNode(nil), sub.Children...)
					sort.Slice(kids, func(i, j int) bool { return kids[i].LOC > kids[j].LOC })
					for _, k := range kids {
						addChildHint(k.Path)
					}
				}
			} else if chapterHasResolvableTarget(ch, root) && !chapterMeetsThematicEvidence(idx, ch, root, codeBearing) {
				noProdChapters = append(noProdChapters, ch.Name)
			}
		}
		var sb strings.Builder
		sb.WriteString("上次专题规划未通过物理校验:")
		if len(unresolved) > 0 {
			fmt.Fprintf(&sb, "以下 targetPaths/focusFiles 无法解析到骨架图与符号索引中的真实路径: %s;", strings.Join(unresolved, ", "))
		}
		if len(broadMsgs) > 0 {
			fmt.Fprintf(&sb, "以下目录容器过大(>%d 文件)禁止整包模糊切片,必须收敛到具体子系统或 focusFiles: %s;", thematicBroadContainerThreshold, strings.Join(broadMsgs, ", "))
		}
		if len(noProdChapters) > 0 {
			fmt.Fprintf(&sb, "以下非导论章节仅命中测试文件或 <%d 行短文档桩,必须指定真实生产源码或子系统: %s;", thematicStubDocMinLOC, strings.Join(noProdChapters, ", "))
		}
		if hubFB := thematicPlanMissesAllPackageHubs(plan, root); hubFB != nil {
			sb.WriteString(hubFB.Feedback)
			sb.WriteByte(';')
		}
		if missingTopics := findUncoveredIntentTopics(plan, root, topics); len(missingTopics) > 0 {
			parts := make([]string, 0, len(missingTopics))
			for _, mt := range missingTopics {
				limit := min(len(mt.Files), 3)
				parts = append(parts, fmt.Sprintf("%s -> [%s]", mt.Topic, strings.Join(mt.Files[:limit], ", ")))
			}
			fmt.Fprintf(&sb, "以下用户点名核心主题在物理仓库中存在真实源码但完全未被任何章节覆盖,必须为每个缺失主题纳入对应 focusFiles: %s;", strings.Join(parts, "; "))
		}
		if len(childHints) > 0 {
			fmt.Fprintf(&sb, "发现的高产子系统候选路径包括: %s;", strings.Join(childHints, ", "))
		} else if root != nil && len(root.Children) > 0 {
			sampleDirs := make([]string, 0, min(len(root.Children), 6))
			for _, c := range root.Children {
				if len(sampleDirs) >= 6 {
					break
				}
				sampleDirs = append(sampleDirs, c.Path)
			}
			if len(sampleDirs) > 0 {
				fmt.Fprintf(&sb, "可用真实子目录包括: %s;", strings.Join(sampleDirs, ", "))
			}
		}
		sb.WriteString("请逐字复制符号索引、子系统清单或骨架行中的精确路径标识。")
		return sb.String()
	}
	if root.FileCount <= 3 {
		return "上次大纲规划章数不足:请至少给出 2 个教学章,严格遵循输出结构。"
	}
	var unresolved []string
	rootHits := 0
	for _, ch := range plan {
		for _, tp := range ch.TargetPaths {
			if tp == root.Name || tp == "." {
				rootHits++
				continue
			}
			if findSubtree(root, tp) == nil {
				unresolved = append(unresolved, tp)
			}
		}
	}
	var sb strings.Builder
	sb.WriteString("上次大纲规划未通过物理校验:")
	if len(unresolved) > 0 {
		fmt.Fprintf(&sb, "以下 targetPaths 无法解析到骨架图中的真实分区: %s;", strings.Join(unresolved, ", "))
	}
	if rootHits > len(plan)/2 {
		fmt.Fprintf(&sb, "过半章节(%d 个目标)指向仓库根;", rootHits)
	}
	minDistinct := max(1, min(len(root.Children), 3))
	fmt.Fprintf(&sb, "请重新规划:targetPaths 严格从骨架图行原样复制路径标识(禁止仓库根名前缀、绝对路径或凭记忆改写),确保至少 %d 个不同分区被有效覆盖。", minDistinct)
	return sb.String()
}

// Fail fast on permanent auth/quota/config errors; retries cannot recover missing keys or invalid models.
func isPermanentGatewayConfigError(err error) bool {
	var gw *client.LlmGatewayError
	if !errors.As(err, &gw) {
		return false
	}
	return gw.IsPermanentUpstreamError()
}

func isRetryablePlanError(err error) bool {
	if err == nil {
		return false
	}
	var gw *client.LlmGatewayError
	if errors.As(err, &gw) {
		if gw.IsPermanentUpstreamError() {
			return false
		}
		return gw.IsGenerationFailed() || gw.IsOutputTruncated() || gw.IsTransient() || gw.IsRateLimited()
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "connection reset") ||
		strings.Contains(msg, "broken pipe") ||
		strings.Contains(msg, "stream closed") ||
		strings.Contains(msg, "eof") ||
		strings.Contains(msg, "timeout")
}

func obtainPlan(ctx context.Context, planner PlannerModel, root *RepoTreeNode, targetLanguage string, rollupQuota, rollupDepth int) (resp *planResponse, replanned bool, diag PipelineDiagnostics, err error) {
	if rollupQuota < 1 {
		rollupQuota = rollupQuotaL0
	}
	if rollupDepth < 1 {
		rollupDepth = rollupDepthL0
	}
	customPrompt := ""
	if ca, ok := planner.(teachingContextAware); ok {
		_, customPrompt = ca.TeachingContext()
	}
	intentTopicCtx, _ := IntentTopicsFromContext(ctx)
	skeleton := RenderSkeleton(root)
	if customPrompt != "" {
		skeleton = RenderThematicSkeletonForPromptWithTopics(root, thematicSkeletonBudget, customPrompt, intentTopicCtx.Topics, intentTopicCtx.ExcludeHints)
	}
	var raw string
	planCtx := ctx
	for attempt := 0; attempt < 2; attempt++ {
		raw, err = planner.Plan(planCtx, skeleton, nil, "", targetLanguage)
		if err == nil {
			break
		}
		if ctx.Err() != nil {
			return nil, false, diag, ctx.Err()
		}
		if !isRetryablePlanError(err) || attempt >= 1 {
			return nil, false, diag, err
		}
		var gwErr *client.LlmGatewayError
		if errors.As(err, &gwErr) && gwErr.IsOutputTruncated() {
			planCtx = client.WithThinkingHint(ctx, client.LlmThinkingHint{
				Escalation: "down",
				Reason:     "plan_output_truncated",
			})
		}
		select {
		case <-ctx.Done():
			return nil, false, diag, ctx.Err()
		case <-time.After(time.Duration(1<<attempt) * time.Second):
		}
	}
	resp, err = parsePlan(raw)
	if err != nil {
		return nil, false, diag, err
	}
	normalizePlanPaths(resp.Chapters, root)
	firstIntent := resp.IntentMode
	// Cap rollup requests deterministically at quota rather than rejecting the whole plan.
	diag.NeedRollupRequested = len(resp.NeedRoll)
	diag.NeedRollupCapped = len(resp.NeedRoll) > rollupQuota
	diag.NeedRollupQuota = rollupQuota
	diag.NeedRollupDepth = rollupDepth
	if len(resp.NeedRoll) > rollupQuota {
		resp.NeedRoll = resp.NeedRoll[:rollupQuota]
	}
	// Preserve rollups across feedback replan so replanning sees the same subtree context.
	var lastRollups map[string]string
	ctxIntent, hasCtxIntent := OutlineIntentFromContext(ctx)
	if len(resp.NeedRoll) > 0 {
		rollups := map[string]string{}
		for _, p := range resp.NeedRoll {
			if sub := findSubtree(root, p); sub != nil {
				if customPrompt != "" {
					rollups[p] = RenderSubtreeSkeletonWithFiles(sub, rollupDepth, thematicRollupFileBudget)
				} else {
					rollups[p] = RenderSubtreeSkeleton(sub, rollupDepth)
				}
			}
		}
		if p2, ok := tryReplanningWithRollups(ctx, planner, skeleton, rollups, targetLanguage, root); ok {
			// A replan answers about subtree detail and may omit the brief; the first plan's brief stays authoritative.
			if p2.BookBrief == nil {
				p2.BookBrief = resp.BookBrief
			}
			resp, replanned = p2, true
			applyPlanIntentMode(resp, customPrompt, ctxIntent, hasCtxIntent, firstIntent)
			lastRollups = rollups
		}
	}
	applyPlanIntentMode(resp, customPrompt, ctxIntent, hasCtxIntent, firstIntent)
	thematic := customPrompt != "" && resp.IntentMode == IntentModeThematicSlice
	diag.IntentMode = resp.IntentMode
	missingTopics := func(chaps []PlanChapter) []ResolvedIntentTopic {
		if !thematic || len(intentTopicCtx.Topics) == 0 {
			return nil
		}
		return findUncoveredIntentTopics(chaps, root, intentTopicCtx.Topics)
	}
	needsTopicRepair := len(missingTopics(resp.Chapters)) > 0
	if planDegenerate(resp.Chapters, root, thematic) || needsTopicRepair {
		diag.PlanDegenerateTriggered = true
		if thematic {
			lastRollups = collectBroadContainerRollups(resp.Chapters, root, rollupDepth, lastRollups)
		}
		log.Printf("[pipelineb] DrillPlan degenerate/uncovered-topics plan (root=%s, chapters=%d, missingTopics=%d) -> feedback replan\n", root.Name, len(resp.Chapters), len(missingTopics(resp.Chapters)))
		replanCtx := client.WithThinkingHint(ctx, client.LlmThinkingHint{
			Escalation: "up",
			Reason:     "plan_feedback_replan",
		})
		raw2, err2 := planner.Plan(replanCtx, skeleton, lastRollups, planFeedbackTextWithTopics(resp.Chapters, root, thematic, intentTopicCtx.Topics), targetLanguage)
		if err2 != nil {
			// Propagate transport/gateway errors verbatim on feedback replan instead of masking them as plan degeneration.
			if ctx.Err() != nil {
				return nil, false, diag, ctx.Err()
			}
			var gw2 *client.LlmGatewayError
			if errors.As(err2, &gw2) {
				return nil, false, diag, fmt.Errorf("feedback replan failed: %w", err2)
			}
		}
		if err2 == nil {
			if resp2, err3 := parsePlan(raw2); err3 == nil {
				normalizePlanPaths(resp2.Chapters, root)
				applyPlanIntentMode(resp2, customPrompt, ctxIntent, hasCtxIntent, resp.IntentMode)
				if !planDegenerate(resp2.Chapters, root, thematic) {
					if resp2.CurriculumMode == "" {
						resp2.CurriculumMode = "matrix"
					}
					diag.PlanDegenerateRecovered = true
					log.Printf("[pipelineb] DrillPlan feedback replan recovered (root=%s, chapters=%d)\n", root.Name, len(resp2.Chapters))
					if resp2.BookBrief == nil {
						resp2.BookBrief = resp.BookBrief
					}
					return resp2, true, diag, nil
				}
			}
		}
		// If the original plan only lacked topic coverage (not structurally degenerate), accept it rather than hard-failing.
		if needsTopicRepair && !planDegenerate(resp.Chapters, root, thematic) {
			if resp.CurriculumMode == "" {
				resp.CurriculumMode = "matrix"
			}
			return resp, replanned, diag, nil
		}
		log.Printf("[pipelineb] DrillPlan plan still degenerated after feedback retry -> fail-closed (root=%s)\n", root.Name)
		return nil, false, diag, fmt.Errorf("outline plan degenerated: 有效分区覆盖不足或过半指向根 (root=%s)", root.Name)
	}
	if resp.CurriculumMode == "" {
		resp.CurriculumMode = "matrix"
	}
	return resp, replanned, diag, nil
}

func applyPlanIntentMode(resp *planResponse, customPrompt string, ctxIntent OutlineIntent, hasCtxIntent bool, inherited string) {
	if resp == nil {
		return
	}
	if customPrompt == "" {
		resp.IntentMode = IntentModeFullRepo
		return
	}
	if resp.IntentMode == "" {
		switch {
		case inherited == IntentModeThematicSlice:
			resp.IntentMode = IntentModeThematicSlice
		case hasCtxIntent:
			resp.IntentMode = ctxIntent.WireMode()
		default:
			resp.IntentMode = IntentModeFullRepo
		}
		return
	}
	// Preserve upstream thematic intent once active so Depth-2 cannot silently revert to full_repo.
	if hasCtxIntent && ctxIntent.IsThematic() {
		resp.IntentMode = IntentModeThematicSlice
	}
}

func tryReplanningWithRollups(ctx context.Context, planner PlannerModel, skeleton string, rollups map[string]string, targetLanguage string, root *RepoTreeNode) (*planResponse, bool) {
	if len(rollups) == 0 {
		return nil, false
	}
	raw2, err2 := planner.Plan(ctx, skeleton, rollups, "", targetLanguage)
	if err2 != nil {
		return nil, false
	}
	resp2, err3 := parsePlan(raw2)
	if err3 != nil {
		return nil, false
	}
	normalizePlanPaths(resp2.Chapters, root)
	if resp2.CurriculumMode == "" {
		resp2.CurriculumMode = "matrix"
	}
	return resp2, true
}

func parsePlan(raw string) (*planResponse, error) {
	start := strings.Index(raw, "{")
	if start < 0 {
		return nil, errors.New("no JSON object in plan response")
	}
	// Decode only the first JSON object because models occasionally emit two consecutive objects.
	dec := json.NewDecoder(strings.NewReader(raw[start:]))
	var p planResponse
	if err := dec.Decode(&p); err != nil {
		return nil, fmt.Errorf("malformed plan JSON: %w", err)
	}
	if len(p.Chapters) == 0 {
		return nil, errors.New("zero plan chapters")
	}
	for i := range p.Chapters {
		c := &p.Chapters[i]
		if strings.TrimSpace(c.Name) == "" || (len(c.TargetPaths) == 0 && len(c.FocusFiles) == 0) {
			return nil, errors.New("invalid plan chapter (empty name, targets and focusFiles)")
		}
		c.ChapterRole = cognitive.NormalizeChapterRole(c.ChapterRole)
		c.ThesisRole = cognitive.ClipThesisRole(c.ThesisRole)
	}
	if p.BookBrief != nil && strings.TrimSpace(p.BookBrief.MacroThesis) == "" && strings.TrimSpace(p.BookBrief.ArchitectPersona) == "" {
		p.BookBrief = nil
	}
	return &p, nil
}

func findSubtree(root *RepoTreeNode, path string) *RepoTreeNode {
	if root == nil {
		return nil
	}
	path = normalizeTargetPath(root.Name, path)
	if path == "" || path == root.Name || path == "." {
		return root
	}
	if _, idx := root.leafFilesIndexed(); idx != nil {
		if f, ok := idx[path]; ok {
			return &RepoTreeNode{Path: f.Path, Name: f.Path, Files: []FileMap{*f}, FileCount: 1, LOC: f.LOC, Hotness: f.Hotness}
		}
		if root.Path != "" && !strings.HasPrefix(path, root.Path+"/") {
			if f, ok := idx[root.Path+"/"+path]; ok {
				return &RepoTreeNode{Path: f.Path, Name: f.Path, Files: []FileMap{*f}, FileCount: 1, LOC: f.LOC, Hotness: f.Hotness}
			}
		}
	}

	if found := findSubtreeExact(root, root.Path, path); found != nil {
		return found
	}

	if found := findSubtreeFuzzy(root, path); found != nil {
		return found
	}

	for _, f := range root.LeafFiles() {
		if strings.HasSuffix(f.Path, "/"+path) {
			return &RepoTreeNode{Path: f.Path, Name: f.Path, Files: []FileMap{f}, FileCount: 1, LOC: f.LOC, Hotness: f.Hotness}
		}
	}

	return nil
}

// Match collapsed chain prefixes bidirectionally so pre-collapse and post-collapse paths resolve the same subtree.
func collapsedEquivPaths(node *RepoTreeNode) []string {
	if node == nil || node.Path == "" {
		return nil
	}
	if !strings.Contains(node.Name, "/") || (node.Path != node.Name && !strings.HasSuffix(node.Path, "/"+node.Name)) {
		return []string{node.Path}
	}
	chainBase := strings.TrimSuffix(node.Path, node.Name)
	segs := strings.Split(node.Name, "/")
	out := make([]string, 0, len(segs))
	out = append(out, node.Path)
	for i := 1; i < len(segs); i++ {
		if segs[i-1] == "" {
			continue
		}
		out = append(out, chainBase+strings.Join(segs[:i], "/"))
	}
	return out
}

func findSubtreeExact(node *RepoTreeNode, rootPath, target string) *RepoTreeNode {
	if node == nil {
		return nil
	}
	for _, ep := range collapsedEquivPaths(node) {
		if ep == target || (rootPath != "" && ep == rootPath+"/"+target) {
			return node
		}
	}
	for _, child := range node.Children {
		if found := findSubtreeExact(child, rootPath, target); found != nil {
			return found
		}
	}
	return nil
}

func findSubtreeFuzzy(node *RepoTreeNode, target string) *RepoTreeNode {
	if node == nil {
		return nil
	}
	for _, ep := range collapsedEquivPaths(node) {
		if ep == target || strings.HasSuffix(ep, "/"+target) {
			return node
		}
	}
	if node.Path != "" && (node.Name == target || strings.HasSuffix(node.Name, "/"+target)) {
		return node
	}
	for _, child := range node.Children {
		if found := findSubtreeFuzzy(child, target); found != nil {
			return found
		}
	}
	return nil
}
