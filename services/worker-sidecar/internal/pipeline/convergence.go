package pipeline

import (
	"context"
	"fmt"
	"log"
	"path"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/opengits/worker-sidecar/internal/armor"
	"github.com/opengits/worker-sidecar/internal/concept"
	"github.com/opengits/worker-sidecar/internal/mdpat"
	"github.com/opengits/worker-sidecar/internal/mdx"
	"github.com/opengits/worker-sidecar/internal/platform/client"
)

const (
	sentinelBegin = "===CONTENT_BEGIN==="
	sentinelEnd   = "===CONTENT_END==="
)

var fenceOpenLangRe = mdpat.FenceOpenLangRe
var fenceCloseRe = mdpat.FenceCloseBareRe

func ExtractBySentinel(text string) string {
	res, _ := StripPayloadShell(text)
	return res
}

func extractBySentinel(text string) string {
	return ExtractBySentinel(text)
}

type LlmTextResult = client.LlmTextResult

type LlmCompleter = client.LlmCompleter

type ConceptManifest = concept.ExtractedManifestResult

func ExtractConceptManifest(rawContent string, docPath string) ConceptManifest {
	return concept.ExtractConceptManifest(rawContent, docPath)
}

type MdxConvergencePipeline struct {
	LlmClient            LlmCompleter
	RepairPurpose        string
	DocPath              string
	Refs                 []armor.ArmorFileRef
	FallbackBuilder      func() string
	Validator            func(string) (bool, string)
	ArchitectureSkeleton string
	CodeResolver         armor.CodeSlotResolver
	FocusSymbols         map[string]bool
	DeduplicateSpans     bool
	ASTOutline           armor.ASTOutlineFunc
	SyntaxValid          armor.SyntaxValidFunc
	FenceAnchorStamper   func(string) string
	IsFinalChapter       bool
	VerifiedSymbols      []string
}

// StandardConvergenceConfig captures unified defaults so every MDX write path enforces identical healing, grounding, AST hydration, and validation.
type StandardConvergenceConfig struct {
	LlmClient            LlmCompleter
	RepairPurpose        string
	DocPath              string
	Refs                 []armor.ArmorFileRef
	FallbackBuilder      func() string
	Validator            func(string) (bool, string)
	ArchitectureSkeleton string
	CodeResolver         armor.CodeSlotResolver
	FocusSymbols         map[string]bool
	DeduplicateSpans     *bool
	ASTOutline           armor.ASTOutlineFunc
	SyntaxValid          armor.SyntaxValidFunc
	FenceAnchorStamper   func(string) string
	IsFinalChapter       bool
	VerifiedSymbols      []string
}

// NewStandardConvergencePipeline constructs a pipeline with unified defaults (mdx_repair, mdx.ValidateDetailed, and span deduplication enabled).
func NewStandardConvergencePipeline(cfg StandardConvergenceConfig) MdxConvergencePipeline {
	repairPurpose := cfg.RepairPurpose
	if repairPurpose == "" {
		repairPurpose = "mdx_repair"
	}
	validator := cfg.Validator
	if validator == nil {
		validator = mdx.ValidateDetailed
	}
	dedup := true
	if cfg.DeduplicateSpans != nil {
		dedup = *cfg.DeduplicateSpans
	}
	return MdxConvergencePipeline{
		LlmClient:            cfg.LlmClient,
		RepairPurpose:        repairPurpose,
		DocPath:              cfg.DocPath,
		Refs:                 cfg.Refs,
		FallbackBuilder:      cfg.FallbackBuilder,
		Validator:            validator,
		ArchitectureSkeleton: cfg.ArchitectureSkeleton,
		CodeResolver:         cfg.CodeResolver,
		FocusSymbols:         cfg.FocusSymbols,
		DeduplicateSpans:     dedup,
		ASTOutline:           cfg.ASTOutline,
		SyntaxValid:          cfg.SyntaxValid,
		FenceAnchorStamper:   cfg.FenceAnchorStamper,
		IsFinalChapter:       cfg.IsFinalChapter,
		VerifiedSymbols:      cfg.VerifiedSymbols,
	}
}

type MdxConvergenceResult struct {
	FinalContent    string
	CleanMdx        string
	Manifest        *ConceptManifest
	WasRepaired     bool
	WasFallbackUsed bool
	OriginalLength  int
	FinalLength     int
	ValidationError string
}

type stageProcessResult struct {
	raw               string
	resolved          string
	manifest          ConceptManifest
	frontmatterPrefix string
	cleanMdx          string
	finalContent      string
	valid             bool
	verr              string
}

// Run initial drafts and repaired outputs through the identical pipeline so validation never drifts.
func (p *MdxConvergencePipeline) processStages1to5(ctx context.Context, draft string, uid *string, isTruncated bool) stageProcessResult {
	validateFn := p.Validator
	if validateFn == nil {
		validateFn = mdx.ValidateDetailed
	}

	// Fail blank drafts before skeleton injection when ArchitectureSkeleton is set so skeletons never mask empty LLM output.
	if strings.TrimSpace(draft) == "" && strings.TrimSpace(p.ArchitectureSkeleton) != "" {
		verr := "empty llm completion (skeleton rescue suppressed)"
		if isTruncated {
			verr = "output truncated by token limit with empty completion"
		}
		return stageProcessResult{valid: false, verr: verr}
	}

	raw, strippedShell := StripPayloadShell(draft)
	if strippedShell != "" {
		log.Printf("[convergence-pipeline] Stripped payload shell '%s' for %s", strippedShell, p.DocPath)
	}

	// Fail closed if an unpeeled JSON wrapper survives shell stripping so raw JSON never persists as MDX.
	if HasUnpeeledJSONShell(raw) {
		return stageProcessResult{
			raw:   raw,
			valid: false,
			verr:  "unpeeled JSON payload shell detected: output contains unparsed JSON container instead of markdown",
		}
	}

	if p.CodeResolver != nil && len(p.Refs) > 0 {
		if len(p.FocusSymbols) > 0 || p.DeduplicateSpans || p.ASTOutline != nil {
			raw = armor.HydrateCodeSlotsAndSnapWithOptions(raw, p.Refs, p.CodeResolver, armor.HydrateOptions{
				FocusSymbols:     p.FocusSymbols,
				DeduplicateSpans: p.DeduplicateSpans,
				ASTOutline:       p.ASTOutline,
				SyntaxValid:      p.SyntaxValid,
			})
		} else {
			raw = armor.HydrateCodeSlotsAndSnap(raw, p.Refs, p.CodeResolver)
		}
	}

	resolved := armor.ResolveFileHandles(raw, p.Refs)
	if p.FenceAnchorStamper != nil {
		resolved = p.FenceAnchorStamper(resolved)
	}

	sanitized := armor.SanitizeMdxForCompilation(resolved)
	sanitized = armor.NormalizeDeepDiveBlocks(sanitized)

	if p.IsFinalChapter {
		sanitized = armor.PruneTerminalCliffhanger(sanitized)
	}

	sanitized = p.HealMdxMermaidBlocks(ctx, sanitized, uid)
	sanitized = SanitizeExplorableWidgetBlocks(sanitized, p.Refs)

	sanitized = BalanceCodeFences(sanitized)

	manifest := ExtractConceptManifest(sanitized, p.DocPath)
	// Re-extract companion manifest from pre-sanitized text because SanitizeMdxForCompilation strips XML blocks.
	rawManifest := ExtractConceptManifest(resolved, p.DocPath)
	if len(manifest.Concepts) == 0 && len(rawManifest.Concepts) > 0 {
		manifest.Concepts = rawManifest.Concepts
	}
	if len(manifest.Quizzes) == 0 && len(rawManifest.Quizzes) > 0 {
		manifest.Quizzes = rawManifest.Quizzes
	}
	if len(manifest.Takeaways) == 0 && len(rawManifest.Takeaways) > 0 {
		manifest.Takeaways = rawManifest.Takeaways
	}
	if manifest.Summary == "" && rawManifest.Summary != "" {
		manifest.Summary = rawManifest.Summary
	}

	cleanMdx := sanitized
	var frontmatterPrefix string
	if manifest.HasFrontmatter {
		if manifest.CleanMdx != "" {
			frontmatterPrefix = extractFrontmatterPrefix(sanitized, manifest.CleanMdx)
			cleanMdx = manifest.CleanMdx
		} else if fmPrefix := extractFrontmatterPrefix(sanitized, ""); fmPrefix != "" {
			frontmatterPrefix = fmPrefix
			if manifest.CleanContent != "" && !strings.HasPrefix(strings.TrimSpace(manifest.CleanContent), "---") {
				cleanMdx = manifest.CleanContent
			} else {
				cleanMdx = strings.TrimSpace(strings.TrimPrefix(sanitized, fmPrefix))
			}
		} else if manifest.CleanContent != "" {
			cleanMdx = manifest.CleanContent
		}
	} else if manifest.CleanContent != "" {
		cleanMdx = manifest.CleanContent
	}
	if strings.TrimSpace(cleanMdx) == "" && strings.TrimSpace(sanitized) != "" && !manifest.HasFrontmatter {
		cleanMdx = sanitized
	}
	finalContent := frontmatterPrefix + cleanMdx

	var valid bool
	var verr string
	if strings.TrimSpace(cleanMdx) == "" {
		valid = false
		verr = "empty mdx content"
	} else if HasUnpeeledJSONShell(cleanMdx) {
		valid = false
		verr = "unpeeled JSON payload shell detected: output contains unparsed JSON container instead of markdown"
	} else {
		// Deterministically heal prose braces, deep-dive spacing, and void HTML tags at write time before validation.
		healedMdx, healErr := healMdxPreservingJsxAttrTags(cleanMdx)
		if healErr != nil {
			valid = false
			verr = healErr.Error()
		} else {
			cleanMdx = healedMdx
			finalContent = frontmatterPrefix + cleanMdx

			if isTruncated {
				valid = false
				verr = "output truncated by token limit"
			} else {
				valid, verr = validateFn(cleanMdx)
				if !valid && strings.Contains(verr, "Expected a closing tag for") {
					if autoClosed, ok := TryAutoCloseTags(cleanMdx, verr, validateFn); ok {
						log.Printf("[convergence-pipeline] Auto-closed unclosed container tag for %s", p.DocPath)
						diff := autoClosed[len(cleanMdx):]
						cleanMdx = autoClosed
						finalContent = finalContent + diff
						valid = true
						verr = ""
					}
				}
				if valid {
					if truncReason := detectTruncatedTrailingProse(cleanMdx); truncReason != "" {
						valid = false
						verr = truncReason
					}
				}
			}
		}
	}

	return stageProcessResult{
		raw:               raw,
		resolved:          resolved,
		manifest:          manifest,
		frontmatterPrefix: frontmatterPrefix,
		cleanMdx:          cleanMdx,
		finalContent:      finalContent,
		valid:             valid,
		verr:              verr,
	}
}

const surgicalLineWindowRadius = 15

func (p *MdxConvergencePipeline) trySurgicalLinePatch(
	ctx context.Context,
	fullContent string,
	errLine int,
	errMsg string,
	repairPurpose string,
	uid *string,
) (string, bool) {
	lines := strings.Split(fullContent, "\n")
	totalLines := len(lines)
	if errLine < 1 || errLine > totalLines {
		return "", false
	}

	windowSize := surgicalLineWindowRadius
	startLine := errLine - windowSize
	if startLine < 1 {
		startLine = 1
	}
	endLine := errLine + windowSize
	if endLine > totalLines {
		endLine = totalLines
	}

	snippetLines := lines[startLine-1 : endLine]
	snippet := strings.Join(snippetLines, "\n")

	log.Printf("[convergence-pipeline] Performing surgical line-window patch for %s around line %d (lines %d-%d)", p.DocPath, errLine, startLine, endLine)

	repairVars := map[string]any{
		"compileError": fmt.Sprintf("Syntax error around line %d: %s. (Note: Repair ONLY the syntax inside this snippet; return ONLY the repaired snippet between ===CONTENT_BEGIN=== and ===CONTENT_END=== without modifying explanations or code outside the syntax bug.)", errLine, errMsg),
		"mdxSource":    snippet,
	}

	repairCtx, repairCancel := context.WithTimeout(ctx, 45*time.Second)
	repRes, repErr := p.LlmClient.Complete(repairCtx, repairPurpose, repairVars, uid)
	repairCancel()

	if repErr != nil || IsTruncatedFinishReason(repRes.FinishReason) || strings.TrimSpace(repRes.Text) == "" {
		return "", false
	}

	repairedSnippet, _ := StripPayloadShell(repRes.Text)
	if strings.TrimSpace(repairedSnippet) == "" {
		return "", false
	}

	repairedSliceLines := strings.Split(repairedSnippet, "\n")
	newLines := make([]string, 0, (startLine-1)+len(repairedSliceLines)+(totalLines-endLine))
	newLines = append(newLines, lines[:startLine-1]...)
	newLines = append(newLines, repairedSliceLines...)
	newLines = append(newLines, lines[endLine:]...)

	return strings.Join(newLines, "\n"), true
}

// IsTruncatedFinishReason reports whether a provider finish_reason indicates output token truncation.
func IsTruncatedFinishReason(reason string) bool {
	switch strings.ToLower(strings.TrimSpace(reason)) {
	case "length", "max_tokens", "max_output_tokens", "model_context_window_exceeded", "incomplete", "length_limit":
		return true
	default:
		return false
	}
}

func (p *MdxConvergencePipeline) Execute(ctx context.Context, rawDraft string, uid *string, isTokenTruncated ...bool) MdxConvergenceResult {
	if ctx == nil {
		ctx = context.Background()
	}
	truncated := len(isTokenTruncated) > 0 && isTokenTruncated[0]
	r := p.processStages1to5(ctx, rawDraft, uid, truncated)

	if r.valid {
		return MdxConvergenceResult{
			FinalContent:    r.finalContent,
			CleanMdx:        r.cleanMdx,
			Manifest:        &r.manifest,
			WasRepaired:     false,
			WasFallbackUsed: false,
			OriginalLength:  len(rawDraft),
			FinalLength:     len(r.finalContent),
			ValidationError: "",
		}
	}

	firstError := r.verr

	// Token-truncated or structurally mid-sentence truncated outputs lack missing trailing sections;
	// never clear truncation status with syntax repair.
	isTruncatedOutput := truncated || strings.HasPrefix(r.verr, "output truncated")
	if !isTruncatedOutput && p.LlmClient != nil && strings.TrimSpace(r.finalContent) != "" {
		repairPurpose := p.RepairPurpose
		if repairPurpose == "" {
			repairPurpose = "mdx_repair"
		}

		// Validate ran against cleanMdx (frontmatter stripped), so resolve and patch cleanMdx
		// to keep error line numbers exact and prevent surgical edits from mutating YAML frontmatter.
		errLine := ExtractErrorLine(r.verr, r.cleanMdx)
		cleanLineCount := strings.Count(r.cleanMdx, "\n") + 1
		useSurgicalWindow := errLine > 0 && cleanLineCount > surgicalLineWindowRadius*2+1
		needFullRepair := !useSurgicalWindow

		if useSurgicalWindow {
			if patchedClean, ok := p.trySurgicalLinePatch(ctx, r.cleanMdx, errLine, r.verr, repairPurpose, uid); ok {
				repR := p.processStages1to5(ctx, r.frontmatterPrefix+patchedClean, uid, false)
				if repR.valid {
					log.Printf("[convergence-pipeline] Surgical line-window repair SUCCEEDED for %s at line %d", p.DocPath, errLine)
					return MdxConvergenceResult{
						FinalContent:    repR.finalContent,
						CleanMdx:        repR.cleanMdx,
						Manifest:        &repR.manifest,
						WasRepaired:     true,
						WasFallbackUsed: false,
						OriginalLength:  len(rawDraft),
						FinalLength:     len(repR.finalContent),
						ValidationError: "",
					}
				}
				log.Printf("[convergence-pipeline] Surgical repair candidate invalid for %s: %s (escalating to full repair for cross-window structure)", p.DocPath, repR.verr)
				// Only escalate to full repair when the surgical LLM call succeeded cleanly yet cross-window
				// structure remained unbalanced; transport/truncation/empty failures fail fast in 1 call.
				needFullRepair = true
			}
		}

		if needFullRepair {
			log.Printf("[convergence-pipeline] MDX validation failed for %s (%s), attempting targeted full repair with %s", p.DocPath, r.verr, repairPurpose)
			repairVars := map[string]any{
				"compileError": r.verr,
				"mdxSource":    r.finalContent,
			}
			repairCtx, repairCancel := context.WithTimeout(ctx, 45*time.Second)
			repRes, repErr := p.LlmClient.Complete(repairCtx, repairPurpose, repairVars, uid)
			repairCancel()
			if repErr == nil && !IsTruncatedFinishReason(repRes.FinishReason) {
				repR := p.processStages1to5(ctx, repRes.Text, uid, false)
				if repR.valid {
					return MdxConvergenceResult{
						FinalContent:    repR.finalContent,
						CleanMdx:        repR.cleanMdx,
						Manifest:        &repR.manifest,
						WasRepaired:     true,
						WasFallbackUsed: false,
						OriginalLength:  len(rawDraft),
						FinalLength:     len(repR.finalContent),
						ValidationError: "",
					}
				}
				log.Printf("[convergence-pipeline] MDX full repair produced invalid syntax for %s: %s", p.DocPath, repR.verr)
			} else {
				log.Printf("[convergence-pipeline] MDX full repair invocation failed or truncated for %s: err=%v, finishReason=%s", p.DocPath, repErr, repRes.FinishReason)
			}
		}
	}

	if p.FallbackBuilder != nil {
		fallbackContent := strings.TrimSpace(p.FallbackBuilder())
		if fallbackContent != "" {
			log.Printf("[convergence-pipeline] Falling back to deterministic builder for %s", p.DocPath)
			fbManifest := ExtractConceptManifest(fallbackContent, p.DocPath)
			fbClean := fallbackContent
			if fbManifest.HasFrontmatter && fbManifest.CleanMdx != "" {
				fbClean = fbManifest.CleanMdx
			} else if fbManifest.CleanContent != "" {
				fbClean = fbManifest.CleanContent
			}
			return MdxConvergenceResult{
				FinalContent:    fallbackContent,
				CleanMdx:        fbClean,
				Manifest:        &fbManifest,
				WasRepaired:     false,
				WasFallbackUsed: true,
				OriginalLength:  len(rawDraft),
				FinalLength:     len(fallbackContent),
				ValidationError: firstError,
			}
		}
	}

	return MdxConvergenceResult{
		FinalContent:    r.finalContent,
		CleanMdx:        r.cleanMdx,
		Manifest:        &r.manifest,
		WasRepaired:     false,
		WasFallbackUsed: false,
		OriginalLength:  len(rawDraft),
		FinalLength:     len(r.finalContent),
		ValidationError: firstError,
	}
}

type KeyDataStructure struct {
	Name        string `json:"name"`
	Subsystem   string `json:"subsystem"`
	Description string `json:"description"`
	FilePath    string `json:"filePath"`
}

type GroundingAudit struct {
	TotalProposed     int  `json:"totalProposed"`
	KeptCount         int  `json:"keptCount"`
	DiscardedCount    int  `json:"discardedCount"`
	FallbackTriggered bool `json:"fallbackTriggered"`
}

func normalizeOverviewPath(p string) string {
	p = strings.ReplaceAll(p, "\\", "/")
	p = strings.TrimPrefix(p, "./")
	return strings.TrimPrefix(p, "/")
}

func GroundKeyDataStructures(raw []KeyDataStructure, filePathInTree func(string) bool, fallback func() []KeyDataStructure) ([]KeyDataStructure, GroundingAudit) {
	audit := GroundingAudit{TotalProposed: len(raw)}
	if filePathInTree == nil {
		audit.KeptCount = len(raw)
		return raw, audit
	}

	verified := make([]KeyDataStructure, 0, len(raw))
	for _, ds := range raw {
		if strings.TrimSpace(ds.FilePath) == "" || filePathInTree(normalizeOverviewPath(ds.FilePath)) {
			verified = append(verified, ds)
		} else {
			audit.DiscardedCount++
		}
	}
	audit.KeptCount = len(verified)

	if len(verified) == 0 && len(raw) > 0 {
		audit.FallbackTriggered = true
		if fallback != nil {
			fb := fallback()
			return fb, audit
		}
	}
	return verified, audit
}

func (p *MdxConvergencePipeline) HealMdxMermaidBlocks(ctx context.Context, content string, uid *string) string {
	if strings.TrimSpace(content) == "" {
		return content
	}

	lines := strings.Split(content, "\n")
	type blockPos struct {
		startLine int
		endLine   int
		rawCode   string
	}

	var blocks []blockPos
	inMermaid := false
	blockStart := -1
	var blockLines []string

	for i, line := range lines {
		if !inMermaid {
			if mdpat.MermaidFenceOpenRe.MatchString(line) {
				inMermaid = true
				blockStart = i
				blockLines = nil
			}
		} else {
			if mdpat.FenceCloseRe.MatchString(line) {
				blocks = append(blocks, blockPos{
					startLine: blockStart,
					endLine:   i,
					rawCode:   strings.Join(blockLines, "\n"),
				})
				inMermaid = false
			} else {
				blockLines = append(blockLines, line)
			}
		}
	}

	if inMermaid {
		blocks = append(blocks, blockPos{
			startLine: blockStart,
			endLine:   len(lines) - 1,
			rawCode:   strings.Join(blockLines, "\n"),
		})
	}

	if len(blocks) == 0 {
		if strings.TrimSpace(p.ArchitectureSkeleton) != "" && !isDummySkeleton(p.ArchitectureSkeleton) {
			return injectMermaidSkeleton(lines, strings.TrimSpace(p.ArchitectureSkeleton))
		}
		return content
	}

	verifiedSymSet, groundedPathSet := buildVerifiedMermaidGrounding(p.VerifiedSymbols, p.Refs, p.ArchitectureSkeleton)

	for bIdx := len(blocks) - 1; bIdx >= 0; bIdx-- {
		b := blocks[bIdx]
		healed, ok := HealMermaidSyntax(b.rawCode)
		if ok && isMermaidGrounded(healed, verifiedSymSet, groundedPathSet) {
			var replacement []string
			replacement = append(replacement, "```mermaid")
			replacement = append(replacement, strings.Split(healed, "\n")...)
			replacement = append(replacement, "```")

			var newLines []string
			newLines = append(newLines, lines[:b.startLine]...)
			newLines = append(newLines, replacement...)
			newLines = append(newLines, lines[b.endLine+1:]...)
			lines = newLines
			continue
		}

		if p.LlmClient != nil && ctx != nil {
			doctorRepaired, err := RepairMermaidWithLlm(ctx, p.LlmClient, b.rawCode, uid)
			if err == nil && doctorRepaired != "" && isMermaidGrounded(doctorRepaired, verifiedSymSet, groundedPathSet) {
				var replacement []string
				replacement = append(replacement, "```mermaid")
				replacement = append(replacement, strings.Split(doctorRepaired, "\n")...)
				replacement = append(replacement, "```")

				var newLines []string
				newLines = append(newLines, lines[:b.startLine]...)
				newLines = append(newLines, replacement...)
				newLines = append(newLines, lines[b.endLine+1:]...)
				lines = newLines
				continue
			}
		}

		if strings.TrimSpace(p.ArchitectureSkeleton) != "" && !isDummySkeleton(p.ArchitectureSkeleton) {
			cleanSkel := strings.TrimSpace(p.ArchitectureSkeleton)
			var newLines []string
			newLines = append(newLines, lines[:b.startLine]...)
			newLines = append(newLines, cleanSkel)
			newLines = append(newLines, lines[b.endLine+1:]...)
			lines = newLines
			continue
		}

		var newLines []string
		newLines = append(newLines, lines[:b.startLine]...)
		newLines = append(newLines, lines[b.endLine+1:]...)
		lines = newLines
	}

	return strings.Join(lines, "\n")
}

func EnsureMermaidArchitecture(content string, skeleton string) string {
	return EnsureGroundedMermaidArchitecture(content, skeleton, nil)
}

func EnsureGroundedMermaidArchitecture(content string, skeleton string, verifiedSymbols []string) string {
	pipeline := MdxConvergencePipeline{
		ArchitectureSkeleton: skeleton,
		VerifiedSymbols:      verifiedSymbols,
	}
	return pipeline.HealMdxMermaidBlocks(context.Background(), content, nil)
}

func isDummySkeleton(skeleton string) bool {
	clean := strings.TrimSpace(skeleton)
	if clean == "" {
		return true
	}
	symbols := extractSkeletonSymbols(clean)
	return len(symbols) == 0
}

var skeletonLabelRe = mdpat.SkeletonLabelRe

func extractSkeletonSymbols(skeleton string) []string {
	lines := strings.Split(skeleton, "\n")
	var symbols []string
	seen := make(map[string]bool)

	for _, line := range lines {
		trim := strings.TrimSpace(line)
		if strings.HasPrefix(trim, "subgraph ") {
			continue
		}
		if strings.HasSuffix(trim, ` Core"]`) || strings.HasSuffix(trim, ` Core"])`) {
			continue
		}

		matches := skeletonLabelRe.FindAllStringSubmatch(trim, -1)
		for _, m := range matches {
			raw := m[1]
			if raw == "" {
				raw = m[2]
			}
			raw = strings.TrimSpace(raw)
			if idx := strings.Index(raw, "<br/>"); idx >= 0 {
				raw = raw[:idx]
			}
			raw = strings.TrimSuffix(raw, "()")
			if idx := strings.Index(raw, " ("); idx >= 0 {
				raw = raw[:idx]
			}
			raw = strings.TrimPrefix(raw, "Prerequisite: ")
			raw = strings.TrimPrefix(raw, "Dependent: ")
			clean := strings.TrimSpace(raw)
			lower := strings.ToLower(clean)
			if len(clean) >= 2 && !seen[lower] && lower != "flowchart" && lower != "td" && lower != "lr" && lower != "subgraph" && lower != "end" && lower != "graph" && lower != "empty" && lower != "module architecture" {
				seen[lower] = true
				symbols = append(symbols, clean)
			}
		}
	}
	return symbols
}

func injectMermaidSkeleton(lines []string, skeleton string) string {
	firstH2Idx := -1
	for i, line := range lines {
		trim := strings.TrimSpace(line)
		if strings.HasPrefix(trim, "## ") {
			firstH2Idx = i
			break
		}
	}

	if firstH2Idx >= 0 {
		insertIdx := firstH2Idx + 1
		for insertIdx < len(lines) && strings.TrimSpace(lines[insertIdx]) == "" {
			insertIdx++
		}
		for insertIdx < len(lines) && strings.TrimSpace(lines[insertIdx]) != "" && !strings.HasPrefix(strings.TrimSpace(lines[insertIdx]), "#") {
			insertIdx++
		}
		var result []string
		result = append(result, lines[:insertIdx]...)
		result = append(result, "", skeleton)
		result = append(result, lines[insertIdx:]...)
		return strings.Join(result, "\n")
	}

	firstH1Idx := -1
	for i, line := range lines {
		trim := strings.TrimSpace(line)
		if strings.HasPrefix(trim, "# ") {
			firstH1Idx = i
			break
		}
	}

	if firstH1Idx >= 0 {
		insertIdx := firstH1Idx + 1
		for insertIdx < len(lines) && (strings.TrimSpace(lines[insertIdx]) == "" || strings.HasPrefix(strings.TrimSpace(lines[insertIdx]), ">")) {
			insertIdx++
		}
		for insertIdx < len(lines) && strings.TrimSpace(lines[insertIdx]) != "" && !strings.HasPrefix(strings.TrimSpace(lines[insertIdx]), "#") {
			insertIdx++
		}
		var result []string
		result = append(result, lines[:insertIdx]...)
		result = append(result, "", skeleton)
		result = append(result, lines[insertIdx:]...)
		return strings.Join(result, "\n")
	}

	return skeleton + "\n\n" + strings.Join(lines, "\n")
}

func extractFrontmatterPrefix(sanitized string, cleanMdx string) string {
	if idx := strings.Index(sanitized, cleanMdx); idx > 0 {
		return sanitized[:idx]
	}
	trimmed := strings.TrimPrefix(sanitized, "\ufeff")
	if !strings.HasPrefix(trimmed, "---") {
		return ""
	}
	nl := strings.IndexByte(trimmed, '\n')
	if nl < 0 {
		return ""
	}
	pos := nl + 1
	for pos < len(trimmed) {
		lineEnd := strings.IndexByte(trimmed[pos:], '\n')
		var line string
		if lineEnd < 0 {
			line = trimmed[pos:]
			lineEnd = len(trimmed) - pos
		} else {
			line = trimmed[pos : pos+lineEnd]
		}
		if strings.TrimRight(line, " \t\r") == "---" {
			prefixEnd := pos + lineEnd
			for prefixEnd < len(trimmed) && (trimmed[prefixEnd] == '\n' || trimmed[prefixEnd] == '\r') {
				prefixEnd++
			}
			leadOffset := len(sanitized) - len(trimmed)
			return sanitized[:leadOffset+prefixEnd]
		}
		pos += lineEnd + 1
	}
	return ""
}

type jsxAttrMask struct {
	token    string
	original string
}

// Masks JSX opening/self-closing tags carrying `={...}` attributes so write-time mdx.HealSource cures prose `{`/`}` while preserving malformed JSX attributes for Layer 2 repair.
func healMdxPreservingJsxAttrTags(src string) (string, error) {
	if strings.TrimSpace(src) == "" {
		return src, nil
	}
	masked, masks := maskJsxExprAttrTags(src)
	healed, err := mdx.HealSource(masked)
	if err != nil {
		return "", err
	}
	for i := len(masks) - 1; i >= 0; i-- {
		healed = strings.ReplaceAll(healed, masks[i].token, masks[i].original)
	}
	return healed, nil
}

func maskJsxExprAttrTags(src string) (string, []jsxAttrMask) {
	fenceRanges := armor.FindCodeFenceIndices(src)
	n := len(src)
	var out strings.Builder
	var masks []jsxAttrMask
	lastCopied := 0
	fenceIdx := 0

	for i := 0; i < n; {
		for fenceIdx < len(fenceRanges) && i >= fenceRanges[fenceIdx][1] {
			fenceIdx++
		}
		if fenceIdx < len(fenceRanges) && i >= fenceRanges[fenceIdx][0] {
			i = fenceRanges[fenceIdx][1]
			continue
		}

		limit := n
		if fenceIdx < len(fenceRanges) {
			limit = fenceRanges[fenceIdx][0]
		}

		if src[i] == '`' && !isEscapedByte(src, i) {
			end, _ := armor.ScanInlineCodeSpanEnd(src, i, limit)
			i = end
			continue
		}

		if src[i] != '<' {
			i++
			continue
		}

		if end, handled := armor.ScanHTMLCommentEnd(src, i, limit); handled {
			i = end
			continue
		}

		tagEnd, hasExprAttr, ok := scanJsxOpenTagWithExprAttr(src, i, limit)
		if !ok || !hasExprAttr {
			i++
			continue
		}

		token := uniqueJsxMaskToken(src, len(masks))
		masks = append(masks, jsxAttrMask{
			token:    token,
			original: src[i:tagEnd],
		})
		out.WriteString(src[lastCopied:i])
		out.WriteString(token)
		lastCopied = tagEnd
		i = tagEnd
	}

	if len(masks) == 0 {
		return src, nil
	}
	out.WriteString(src[lastCopied:])
	return out.String(), masks
}

func uniqueJsxMaskToken(src string, idx int) string {
	for salt := 0; ; salt++ {
		tok := fmt.Sprintf("MDXJSXATTRTAGMASK%dS%dEND", idx, salt)
		if !strings.Contains(src, tok) {
			return tok
		}
	}
}

func isEscapedByte(s string, pos int) bool {
	bs := 0
	for p := pos - 1; p >= 0 && s[p] == '\\'; p-- {
		bs++
	}
	return bs%2 == 1
}

func isAsciiLetterByte(b byte) bool {
	return (b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z')
}

func isJsxTagNameByte(b byte) bool {
	return isAsciiLetterByte(b) || (b >= '0' && b <= '9') || b == '-' || b == '.'
}

func scanJsxOpenTagWithExprAttr(src string, start int, limit int) (int, bool, bool) {
	p := start + 1
	if p >= limit || !isAsciiLetterByte(src[p]) {
		return 0, false, false
	}
	for p < limit && isJsxTagNameByte(src[p]) {
		p++
	}
	if p >= limit || (src[p] != ' ' && src[p] != '\t' && src[p] != '\n' && src[p] != '\r') {
		return 0, false, false
	}

	var quote byte
	braceDepth := 0
	hasExprAttr := false

	for p < limit {
		ch := src[p]
		if quote != 0 {
			if ch == quote && !isEscapedByte(src, p) {
				quote = 0
			}
			p++
			continue
		}

		switch ch {
		case '"', '\'', '`':
			quote = ch
		case '=':
			if braceDepth == 0 {
				q := p + 1
				for q < limit && (src[q] == ' ' || src[q] == '\t') {
					q++
				}
				if q < limit && src[q] == '{' {
					hasExprAttr = true
				}
			}
		case '{':
			braceDepth++
		case '}':
			if braceDepth > 0 {
				braceDepth--
			}
		case '\n':
			if braceDepth > 0 && p+1 < limit && src[p+1] == '\n' {
				return 0, false, false
			}
		case '<':
			if braceDepth == 0 {
				return 0, false, false
			}
		case '>':
			if braceDepth == 0 {
				return p + 1, hasExprAttr, true
			}
		}
		p++
	}
	return 0, false, false
}

var (
	mermaidUrlRe           = regexp.MustCompile("https?://[^\\s\"'`<>()\\[\\]]+")
	mermaidFilePathRe      = regexp.MustCompile(`\b([A-Za-z0-9_./-]+\.[A-Za-z0-9]{1,10})\b`)
	mermaidBacktickSymRe   = regexp.MustCompile("`([A-Za-z_][A-Za-z0-9_.:-]*)`")
	mermaidCallSymRe       = regexp.MustCompile(`\b([A-Za-z_][A-Za-z0-9_]*)\(`)
	mermaidQualifiedSymRe  = regexp.MustCompile(`\b([A-Za-z_][A-Za-z0-9_]*(?:\.|::)[A-Za-z_][A-Za-z0-9_]*)\b`)
	mermaidSnakeSymRe      = regexp.MustCompile(`\b([A-Za-z][a-z0-9]*(?:_[A-Za-z0-9]+)+)\b`)
	mermaidCamelSymRe      = regexp.MustCompile(`\b([a-z][a-z0-9]*[A-Z][A-Za-z0-9]*)\b`)
	mermaidPascalHumpSymRe = regexp.MustCompile(`\b([A-Z][a-z0-9]+[A-Z][a-z0-9][A-Za-z0-9]*)\b`)
	mermaidNodePrefixRe    = regexp.MustCompile(`(^|[\s;>|\-])([A-Za-z_][A-Za-z0-9_-]*)\s*(\[\(|\[\[|\(\[|\{\{|["'(\[{])`)
	mermaidHtmlBrRe        = regexp.MustCompile(`(?i)<br\s*/?>`)
)

var mermaidNonCodeTechTerms = map[string]bool{
	"javascript":      true,
	"typescript":      true,
	"websocket":       true,
	"websockets":      true,
	"postgresql":      true,
	"mongodb":         true,
	"graphql":         true,
	"github":          true,
	"gitlab":          true,
	"openai":          true,
	"chatgpt":         true,
	"fastapi":         true,
	"nextjs":          true,
	"nodejs":          true,
	"reactjs":         true,
	"vuejs":           true,
	"sqlite":          true,
	"mysql":           true,
	"devops":          true,
	"oauth":           true,
	"oauth2":          true,
	"grpc":            true,
	"macos":           true,
	"flowchart":       true,
	"subgraph":        true,
	"sequencediagram": true,
	"classdiagram":    true,
	"statediagram":    true,
	"erdiagram":       true,
	"gitgraph":        true,
	"classdef":        true,
	"linkstyle":       true,
	"acctitle":        true,
}

func buildVerifiedMermaidGrounding(verifiedSymbols []string, refs []armor.ArmorFileRef, skeleton string) (map[string]bool, map[string]bool) {
	symSet := make(map[string]bool)
	pathSet := make(map[string]bool)

	addPath := func(rawPath string) {
		norm := strings.ToLower(normalizeOverviewPath(rawPath))
		if norm == "" {
			return
		}
		pathSet[norm] = true
		if base := path.Base(norm); base != "" && base != "." {
			pathSet[base] = true
		}
	}

	addSym := func(rawSym string) {
		clean := strings.TrimSpace(rawSym)
		if clean == "" {
			return
		}
		if idx := strings.Index(clean, "<br/>"); idx >= 0 {
			clean = clean[:idx]
		}
		clean = strings.TrimSuffix(strings.TrimSpace(clean), "()")
		if idx := strings.Index(clean, " ("); idx >= 0 {
			clean = clean[:idx]
		}
		clean = strings.TrimSpace(clean)
		if clean == "" {
			return
		}
		if strings.Contains(clean, "#") {
			parts := strings.SplitN(clean, "#", 2)
			if mdpat.EmbeddedCodeExtRe.MatchString(parts[0]) && !mdpat.PreservedTechNamesRe.MatchString(parts[0]) {
				addPath(parts[0])
			}
			clean = strings.TrimSpace(parts[1])
		} else if mdpat.EmbeddedCodeExtRe.MatchString(clean) && !mdpat.PreservedTechNamesRe.MatchString(clean) {
			addPath(clean)
		}
		lower := strings.ToLower(clean)
		if lower == "" {
			return
		}
		symSet[lower] = true
		if idx := strings.LastIndex(lower, "::"); idx >= 0 {
			symSet[lower[idx+2:]] = true
		}
		if idx := strings.LastIndex(lower, "."); idx >= 0 {
			symSet[lower[idx+1:]] = true
		}
	}

	for _, sym := range verifiedSymbols {
		addSym(sym)
	}
	for _, ref := range refs {
		if strings.TrimSpace(ref.Path) != "" {
			addPath(ref.Path)
		}
	}
	if strings.TrimSpace(skeleton) != "" {
		for _, m := range mermaidFilePathRe.FindAllString(skeleton, -1) {
			if mdpat.EmbeddedCodeExtRe.MatchString(m) && !mdpat.PreservedTechNamesRe.MatchString(m) {
				addPath(m)
			}
		}
	}

	return symSet, pathSet
}

func isMermaidGrounded(mermaidCode string, symSet map[string]bool, pathSet map[string]bool) bool {
	if len(symSet) == 0 && len(pathSet) == 0 {
		return true
	}

	for _, rawLine := range strings.Split(mermaidCode, "\n") {
		line := strings.TrimSpace(rawLine)
		if idx := strings.Index(line, "%%"); idx >= 0 {
			line = strings.TrimSpace(line[:idx])
		}
		if line == "" || mdpat.MermaidDiagramHeaderRe.MatchString(line) {
			continue
		}
		lower := strings.ToLower(line)
		if lower == "end" || strings.HasPrefix(lower, "classdef ") || strings.HasPrefix(lower, "style ") ||
			strings.HasPrefix(lower, "direction ") || strings.HasPrefix(lower, "click ") ||
			strings.HasPrefix(lower, "linkstyle ") || strings.HasPrefix(lower, "title ") ||
			strings.HasPrefix(lower, "acctitle:") {
			continue
		}

		cleanLine := mermaidHtmlBrRe.ReplaceAllString(line, " ")
		cleanLine = mermaidUrlRe.ReplaceAllString(cleanLine, " ")

		pathUngrounded := false
		// Verify file paths first when grounded paths exist, then mask them so extensions like `.go` are not treated as qualified symbols.
		cleanWithoutPaths := mermaidFilePathRe.ReplaceAllStringFunc(cleanLine, func(candidate string) string {
			if !mdpat.EmbeddedCodeExtRe.MatchString(candidate) || mdpat.PreservedTechNamesRe.MatchString(candidate) {
				return candidate
			}
			if len(pathSet) > 0 && !isPathGrounded(candidate, pathSet) {
				pathUngrounded = true
			}
			return " "
		})
		if pathUngrounded {
			return false
		}

		if len(symSet) == 0 {
			continue
		}

		// Strip synthetic Mermaid node IDs directly preceding label brackets/quotes (e.g. `fn1["Init()"]` -> `["Init()"]`).
		labelLine := mermaidNodePrefixRe.ReplaceAllString(cleanWithoutPaths, "$1$3")
		if strings.HasPrefix(lower, "subgraph ") {
			labelLine = strings.TrimSpace(labelLine[len("subgraph "):])
			// Strip bare subgraph alias before bracketed display title (`subgraph Mod["Title"]` -> `["Title"]`).
			if idx := strings.IndexAny(labelLine, `["`); idx > 0 {
				labelLine = labelLine[idx:]
			} else {
				// Pure subgraph titles without explicit brackets carry container phrasing rather than code symbols.
				continue
			}
		}

		for _, re := range []*regexp.Regexp{
			mermaidBacktickSymRe,
			mermaidCallSymRe,
			mermaidQualifiedSymRe,
			mermaidSnakeSymRe,
			mermaidCamelSymRe,
			mermaidPascalHumpSymRe,
		} {
			for _, m := range re.FindAllStringSubmatch(labelLine, -1) {
				tok := strings.TrimSpace(m[1])
				if tok == "" {
					continue
				}
				if !isMermaidSymbolGrounded(tok, symSet) {
					return false
				}
			}
		}
	}
	return true
}

func isPathGrounded(candidate string, pathSet map[string]bool) bool {
	norm := strings.ToLower(normalizeOverviewPath(candidate))
	if norm == "" {
		return true
	}
	if pathSet[norm] || pathSet[path.Base(norm)] {
		return true
	}
	for gp := range pathSet {
		if strings.HasSuffix(gp, "/"+norm) || strings.HasSuffix(norm, "/"+gp) {
			return true
		}
	}
	return false
}

func isMermaidSymbolGrounded(token string, symSet map[string]bool) bool {
	lower := strings.ToLower(strings.TrimSpace(token))
	if lower == "" || mermaidNonCodeTechTerms[lower] {
		return true
	}
	if symSet[lower] {
		return true
	}
	if idx := strings.LastIndex(lower, "::"); idx >= 0 {
		if symSet[lower[idx+2:]] {
			return true
		}
	}
	if idx := strings.LastIndex(lower, "."); idx >= 0 {
		if symSet[lower[idx+1:]] {
			return true
		}
	}
	return false
}

// detectTruncatedTrailingProse catches silent provider truncations where FinishReason is "stop"
// but the final prose paragraph ends mid-clause, with unclosed inline spans, or mid-sentence.
func detectTruncatedTrailingProse(cleanMdx string) string {
	trimmed := strings.TrimSpace(cleanMdx)
	if trimmed == "" {
		return ""
	}

	lines := strings.Split(trimmed, "\n")
	inFence := false
	fenceChar := byte(0)
	fenceLen := 0
	lastIdx := -1
	lastInFence := false

	for i, rawLine := range lines {
		line := strings.TrimSpace(rawLine)
		if line == "" {
			continue
		}
		if !inFence {
			if ch, n := parseFencePrefix(line); n >= 3 {
				inFence = true
				fenceChar = ch
				fenceLen = n
				lastIdx = i
				lastInFence = true
				continue
			}
			lastIdx = i
			lastInFence = false
		} else {
			if isFenceCloseLine(line, fenceChar, fenceLen) {
				inFence = false
				fenceChar = 0
				fenceLen = 0
				lastIdx = i
				lastInFence = true
				continue
			}
			lastIdx = i
			lastInFence = true
		}
	}

	if lastIdx < 0 || lastInFence {
		return ""
	}

	lastLine := strings.TrimSpace(lines[lastIdx])
	if lastLine == "" ||
		strings.HasPrefix(lastLine, "#") ||
		lastLine == "---" || lastLine == "***" || lastLine == "___" ||
		(strings.HasPrefix(lastLine, "|") && strings.HasSuffix(lastLine, "|")) ||
		strings.HasSuffix(lastLine, ">") {
		return ""
	}

	if hasUnclosedInlineCode(lastLine) {
		return "output truncated: unclosed inline code span at end of chapter"
	}
	if hasUnclosedBoldSpan(lastLine) {
		return "output truncated: unclosed bold span at end of chapter"
	}

	if strings.HasSuffix(lastLine, "->") || strings.HasSuffix(lastLine, "=>") {
		return "output truncated: trailing prose ends mid-clause"
	}
	lastRune, _ := utf8.DecodeLastRuneInString(lastLine)
	switch lastRune {
	case '，', ',', '、', '：', ':', '；', ';', '(', '（', '[', '【', '「', '『', '“', '《', '—', '–':
		return "output truncated: trailing prose ends mid-clause"
	}

	isListOrQuote := strings.HasPrefix(lastLine, "- ") ||
		strings.HasPrefix(lastLine, "* ") ||
		strings.HasPrefix(lastLine, "+ ") ||
		strings.HasPrefix(lastLine, ">") ||
		isOrderedListLine(lastLine)
	if !isListOrQuote && hasInteriorSentenceTerminator(lastLine) && !isValidSentenceCloser(lastRune) {
		return "output truncated: trailing multi-sentence prose lacks terminal punctuation"
	}

	return ""
}

func parseFencePrefix(line string) (byte, int) {
	if len(line) < 3 {
		return 0, 0
	}
	ch := line[0]
	if ch != '`' && ch != '~' {
		return 0, 0
	}
	n := 0
	for n < len(line) && line[n] == ch {
		n++
	}
	if n < 3 {
		return 0, 0
	}
	return ch, n
}

func isFenceCloseLine(line string, ch byte, minLen int) bool {
	if len(line) < minLen {
		return false
	}
	for i := 0; i < len(line); i++ {
		if line[i] != ch {
			return false
		}
	}
	return true
}

func hasUnclosedInlineCode(line string) bool {
	open := false
	for i := 0; i < len(line); i++ {
		if line[i] == '\\' && i+1 < len(line) {
			i++
			continue
		}
		if line[i] == '`' {
			open = !open
		}
	}
	return open
}

func hasUnclosedBoldSpan(line string) bool {
	// Strip inline code spans so literal "**" inside backticks is ignored.
	var b strings.Builder
	inCode := false
	for i := 0; i < len(line); i++ {
		if line[i] == '\\' && i+1 < len(line) {
			i++
			continue
		}
		if line[i] == '`' {
			inCode = !inCode
			continue
		}
		if !inCode {
			b.WriteByte(line[i])
		}
	}
	return strings.Count(b.String(), "**")%2 != 0
}

func isOrderedListLine(line string) bool {
	i := 0
	for i < len(line) && line[i] >= '0' && line[i] <= '9' {
		i++
	}
	return i > 0 && i+1 < len(line) && (line[i] == '.' || line[i] == ')') && line[i+1] == ' '
}

func hasInteriorSentenceTerminator(line string) bool {
	return strings.ContainsAny(line, "。！？") ||
		strings.Contains(line, ". ") ||
		strings.Contains(line, "! ") ||
		strings.Contains(line, "? ")
}

func isValidSentenceCloser(r rune) bool {
	switch r {
	case '。', '！', '？', '.', '!', '?', '”', '"', '’', '\'', '）', ')', '】', ']', '」', '』', '》', '`', '*', '_', '>':
		return true
	default:
		return false
	}
}
