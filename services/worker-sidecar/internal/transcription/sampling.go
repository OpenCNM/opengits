package transcription

import (
	"context"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/opengits/worker-sidecar/internal/mdpat"
	"github.com/opengits/worker-sidecar/internal/pipeline"
)

const (
	translationSampleSegmentRunes  = 300
	translationSampleMinProseRunes = 50
)

// Builds a single head + middle + tail prose sample outside frontmatter and fenced code so untranslated sections anywhere in a document cannot escape auditing.
func extractTranslationSampleSnippet(source string) string {
	if strings.TrimSpace(source) == "" {
		return ""
	}
	lines := strings.Split(source, "\n")
	inFrontmatter := false
	inCodeBlock := false
	var fenceChar byte
	fenceLen := 0

	var proseLines []string
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if i == 0 && (trimmed == "---" || trimmed == "+++") {
			inFrontmatter = true
			continue
		}
		if inFrontmatter {
			if trimmed == "---" || trimmed == "+++" {
				inFrontmatter = false
			}
			continue
		}
		if m := mdpat.FenceOpenRe.FindStringSubmatch(line); m != nil {
			fence := m[1]
			if !inCodeBlock {
				inCodeBlock = true
				fenceChar = fence[0]
				fenceLen = len(fence)
				continue
			}
			if fence[0] == fenceChar && len(fence) >= fenceLen && strings.TrimSpace(m[2]) == "" {
				inCodeBlock = false
				fenceChar = 0
				fenceLen = 0
				continue
			}
		}
		if inCodeBlock {
			continue
		}
		if cleaned := CleanProseLine(line); cleaned != "" {
			proseLines = append(proseLines, cleaned)
		}
	}

	if len(proseLines) == 0 {
		return ""
	}
	joined := strings.Join(proseLines, "\n")
	runes := []rune(joined)
	if len(runes) < translationSampleMinProseRunes {
		return ""
	}
	if len(runes) <= translationSampleSegmentRunes*3 {
		return joined
	}

	head := strings.TrimSpace(string(runes[:translationSampleSegmentRunes]))
	midStart := (len(runes) - translationSampleSegmentRunes) / 2
	mid := strings.TrimSpace(string(runes[midStart : midStart+translationSampleSegmentRunes]))
	tail := strings.TrimSpace(string(runes[len(runes)-translationSampleSegmentRunes:]))

	var segments []string
	for _, seg := range []string{head, mid, tail} {
		if seg != "" {
			segments = append(segments, seg)
		}
	}
	return strings.Join(segments, "\n---\n")
}

func SampleTranslationFidelity(ctx context.Context, llm LlmGatewayAPI, draft string, targetLanguage string, uid *string) (bool, string) {
	if llm == nil || strings.TrimSpace(draft) == "" || targetLanguage == "" || targetLanguage == "none" {
		return true, ""
	}

	snippet := extractTranslationSampleSnippet(draft)
	if snippet == "" {
		return true, ""
	}

	sampleCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	vars := map[string]any{
		"targetLanguage": targetLanguage,
		"snippet":        snippet,
	}

	res, err := llm.Complete(sampleCtx, "doc_translation_sample", vars, uid)
	if err != nil {
		log.Printf("[sampling-audit] translation sampling failed closed for targetLang=%s: %v", targetLanguage, err)
		return false, fmt.Sprintf("translation_sampling_error: %v", err)
	}

	text := strings.TrimSpace(res.Text)
	if text == "" {
		return false, "empty_translation_sample_response"
	}
	if strings.Contains(text, "<FAIL>") {
		return false, "untranslated_prose"
	}
	if pipeline.IsTruncatedFinishReason(res.FinishReason) && !strings.Contains(text, "<PASS>") {
		return false, "truncated_translation_sample_response"
	}

	return true, ""
}

func HealUntranslatedTail(ctx context.Context, llm LlmGatewayAPI, draft string, targetLanguage string, uid *string) (string, bool) {
	if llm == nil || strings.TrimSpace(draft) == "" || targetLanguage == "" || targetLanguage == "none" {
		return draft, false
	}

	tail := ExtractTailProse(draft, 400)
	if tail.RawSnippet == "" {
		return draft, false
	}

	patchCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	res, err := llm.Complete(patchCtx, "doc_translate", map[string]any{
		"content":        tail.RawSnippet,
		"targetLanguage": targetLanguage,
	}, uid)
	if err != nil || pipeline.IsTruncatedFinishReason(res.FinishReason) || strings.TrimSpace(res.Text) == "" {
		return draft, false
	}

	healedSnippet, herr := translatedTextOrOriginal(res.Text, tail.RawSnippet)
	if herr != nil || strings.TrimSpace(healedSnippet) == "" || healedSnippet == tail.RawSnippet {
		return draft, false
	}

	var splicedDraft string
	if idx := strings.LastIndex(draft, tail.RawSnippet); idx >= 0 {
		splicedDraft = draft[:idx] + healedSnippet + draft[idx+len(tail.RawSnippet):]
	} else if tail.StartLine > 0 {
		lines := strings.Split(draft, "\n")
		if tail.StartLine <= len(lines) {
			head := lines[:tail.StartLine-1]
			splicedDraft = strings.Join(append(head, healedSnippet), "\n")
		} else {
			return draft, false
		}
	} else {
		return draft, false
	}

	pass, _ := SampleTranslationFidelity(ctx, llm, splicedDraft, targetLanguage, uid)
	if !pass {
		return draft, false
	}

	return splicedDraft, true
}

// Preserves structured source when tail sampling + micro-heal fail rather than shipping half-translated output.
func VerifyAndHealTranslation(
	ctx context.Context,
	llm LlmGatewayAPI,
	draft string,
	originalCleanDoc string,
	targetLanguage string,
	uid *string,
) (string, bool) {
	if draft == originalCleanDoc || strings.TrimSpace(draft) == "" {
		return draft, false
	}

	pass, reason := SampleTranslationFidelity(ctx, llm, draft, targetLanguage, uid)
	if pass {
		return draft, false
	}
	if strings.HasPrefix(reason, "translation_sampling_error:") ||
		reason == "empty_translation_sample_response" ||
		reason == "truncated_translation_sample_response" {
		log.Printf("[sampling-audit] translation sampling failed closed (%s); skipping tail heal", reason)
		return originalCleanDoc, true
	}

	log.Printf("[sampling-audit] detected untranslated prose in translation draft (%s); triggering Layer 3 surgical healing...", reason)

	healed, ok := HealUntranslatedTail(ctx, llm, draft, targetLanguage, uid)
	if ok {
		log.Printf("[sampling-audit] surgical tail healing SUCCEEDED")
		return healed, false
	}

	log.Printf("[sampling-audit] surgical tail healing FAILED; preserving clean structured original document")
	return originalCleanDoc, true
}
