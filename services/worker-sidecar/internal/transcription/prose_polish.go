package transcription

import (
	"context"
	"log"
	"strings"

	"github.com/opengits/worker-sidecar/internal/armor"
	"github.com/opengits/worker-sidecar/internal/cognitive"
	"github.com/opengits/worker-sidecar/internal/mdx"
	"github.com/opengits/worker-sidecar/internal/pipeline"
	"github.com/opengits/worker-sidecar/internal/platform/metrics"
)

type chapterProsePolishParams struct {
	Ctx               context.Context
	Llm               LlmGatewayAPI
	Web               InternalWebAPI
	Uid               *string
	DocPath           string
	ChapterTitle      string
	TargetLang        string
	StylePreset       string
	StylePackID       string
	StylePackSnapshot map[string]any
	Content           string
	GroundingIndex    cognitive.GroundingIndex
}

// runChapterProsePolish executes Pass 2 bounded editorial polishing with physically locked
// frontmatter, code blocks, Mermaid diagrams, and explorable widgets.
// Fail-safe by design: any transport error, slot drop, structural drift, grounding regression,
// or MDX syntax error cleanly preserves Pass 1's already-verified chapter.
func runChapterProsePolish(p chapterProsePolishParams) (string, string) {
	if p.Llm == nil || strings.TrimSpace(p.Content) == "" {
		return p.Content, "skipped"
	}
	if p.StylePackSnapshot == nil && strings.TrimSpace(p.StylePackID) == "" {
		return p.Content, "skipped"
	}

	fm, body := splitFrontmatter(p.Content)
	if strings.TrimSpace(body) == "" {
		return p.Content, "skipped"
	}

	maskedBody, frozenSlots := FreezeAllFencedBlocks(body)
	if strings.TrimSpace(maskedBody) == "" {
		return p.Content, "skipped"
	}

	vars := map[string]any{
		"targetLanguage": p.TargetLang,
		"chapterTitle":   p.ChapterTitle,
		"stylePreset":    p.StylePreset,
		"content":        maskedBody,
	}
	if p.StylePackSnapshot != nil {
		vars["stylePack"] = p.StylePackSnapshot
	} else if strings.TrimSpace(p.StylePackID) != "" {
		vars["stylePackId"] = strings.TrimSpace(p.StylePackID)
	}

	polishRes, err := withLlmRetry(p.Ctx, func() (LlmTextResult, error) {
		return p.Llm.Complete(p.Ctx, "chapter_prose_polish", vars, p.Uid)
	})
	if err != nil {
		log.Printf("[prose-polish] fallback (llm_err) for %s: %v", p.DocPath, err)
		metrics.IncLabel("transcription.prose_polish", "fallback_llm_err")
		return p.Content, "fallback_llm_err"
	}
	if pipeline.IsTruncatedFinishReason(polishRes.FinishReason) {
		log.Printf("[prose-polish] fallback (truncated) for %s", p.DocPath)
		metrics.IncLabel("transcription.prose_polish", "fallback_truncated")
		return p.Content, "fallback_truncated"
	}
	extracted := strings.TrimSpace(unwrapFencedSlotSentinels(extractBySentinel(polishRes.Text)))
	if extracted == "" {
		log.Printf("[prose-polish] fallback (empty) for %s", p.DocPath)
		metrics.IncLabel("transcription.prose_polish", "fallback_empty")
		return p.Content, "fallback_empty"
	}

	if drift := VerifyPolishStructure(maskedBody, extracted); drift != "" {
		log.Printf("[prose-polish] fallback (structure:%s) for %s", drift, p.DocPath)
		metrics.IncLabel("transcription.prose_polish", "fallback_structure")
		return p.Content, "fallback_structure"
	}

	rehydratedBody, missing := RehydrateFencedCodeSlots(extracted, frozenSlots)
	if len(missing) > 0 || strings.Contains(rehydratedBody, codeSlotPrefix) {
		log.Printf("[prose-polish] fallback (missing_slots:%v) for %s", missing, p.DocPath)
		metrics.IncLabel("transcription.prose_polish", "fallback_slots")
		return p.Content, "fallback_slots"
	}

	rehydratedFull := rehydratedBody
	if fm != "" {
		rehydratedFull = fm + "\n\n" + strings.TrimLeft(rehydratedBody, "\n")
	}

	// Re-verify Tier-4 fact grounding so prose edits can never introduce hallucinated files/symbols.
	polishReport := verifyGrounding(rehydratedFull, p.GroundingIndex)
	if groundingHasHallucination(polishReport) || len(armor.ScanResidualCodeSlots(rehydratedFull)) > 0 {
		log.Printf("[prose-polish] fallback (grounding_regression: files=%d syms=%d unverified=%d) for %s",
			len(polishReport.HallucinatedFiles), len(polishReport.HallucinatedSymbols), len(polishReport.UnverifiedSnippets), p.DocPath)
		metrics.IncLabel("transcription.prose_polish", "fallback_grounding")
		return p.Content, "fallback_grounding"
	}

	// Verify MDX syntax deterministically before accepting the polished draft.
	if ok, msg := validatePolishedMdx(p.Ctx, p.Web, rehydratedFull); !ok {
		log.Printf("[prose-polish] fallback (mdx_invalid:%s) for %s", msg, p.DocPath)
		metrics.IncLabel("transcription.prose_polish", "fallback_mdx")
		return p.Content, "fallback_mdx"
	}

	metrics.IncLabel("transcription.prose_polish", "applied")
	return rehydratedFull, "applied"
}

func validatePolishedMdx(ctx context.Context, web InternalWebAPI, content string) (bool, string) {
	if web != nil {
		if valid, msg, err := web.ValidateMdx(ctx, content); err == nil {
			return valid, msg
		}
	}
	return mdx.ValidateDetailed(content)
}
