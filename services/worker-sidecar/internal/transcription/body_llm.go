package transcription

import (
	"context"
	"errors"
	"math/rand"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/opengits/worker-sidecar/internal/armor"
	"github.com/opengits/worker-sidecar/internal/pipeline"
)

const alreadyInTargetSentinel = "<ALREADY_IN_TARGET_LANGUAGE>"

// Empty completion fails closed so untranslated source never passes as translated; sentinel means target language.
func translatedTextOrOriginal(raw, original string) (string, error) {
	if strings.Contains(raw, alreadyInTargetSentinel) {
		return original, nil
	}
	if strings.TrimSpace(raw) == "" {
		return "", errors.New("doc_translate returned empty completion (reasoning model budget burn?)")
	}
	return ensureDisclaimerFormat(extractBySentinel(raw)), nil
}

type llmTranscriptionOutcome struct {
	text                string
	archivable          bool
	degradedToTranslate bool
}

// Missing key and length truncation fail closed; archivable=false marks target-language sentinel pass-through.
func transcribeLlm(ctx context.Context, deps BodyDeps, uid string, needLang bool, content string, gatewayVars func(map[string]any) map[string]any) (llmTranscriptionOutcome, error) {
	if needLang {
		res, err := withLlmRetry(ctx, func() (LlmTextResult, error) {
			return deps.Llm.Complete(ctx, "doc_transcribe_enhance_localize", gatewayVars(map[string]any{"content": content}), &uid)
		})
		if err == nil && !pipeline.IsTruncatedFinishReason(res.FinishReason) {
			out, terr := translatedTextOrOriginal(res.Text, content)
			if terr == nil && !strings.Contains(res.Text, alreadyInTargetSentinel) {
				_, body := splitFrontmatter(out)
				recordStyleSlopMetrics(stylePackLabelFromVars(gatewayVars(nil)), armor.MeasureStyleSlop(body))
			}
			return llmTranscriptionOutcome{text: out, archivable: true}, terr
		}
		if err != nil && isNoFallbackLlmErr(err) {
			return llmTranscriptionOutcome{}, err
		}
		res2, err2 := withLlmRetry(ctx, func() (LlmTextResult, error) {
			return deps.Llm.Complete(ctx, "doc_translate", gatewayVars(map[string]any{"content": content}), &uid)
		})
		if err2 == nil && !pipeline.IsTruncatedFinishReason(res2.FinishReason) {
			out, terr := translatedTextOrOriginal(res2.Text, content)
			return llmTranscriptionOutcome{text: out, archivable: true, degradedToTranslate: true}, terr
		}
		if err2 == nil {
			err2 = errors.New("doc_translate completion truncated by token limit")
		}
		if err == nil {
			err = err2
		}
		return llmTranscriptionOutcome{}, err
	}
	res, err := withLlmRetry(ctx, func() (LlmTextResult, error) {
		return deps.Llm.Complete(ctx, "doc_enhance", gatewayVars(map[string]any{"content": content}), &uid)
	})
	if err != nil {
		return llmTranscriptionOutcome{}, err
	}
	if pipeline.IsTruncatedFinishReason(res.FinishReason) {
		return llmTranscriptionOutcome{}, errors.New("doc_enhance completion truncated by token limit")
	}
	if strings.TrimSpace(res.Text) == "" {
		return llmTranscriptionOutcome{}, errors.New("doc_enhance returned empty completion")
	}
	out := extractBySentinel(res.Text)
	_, body := splitFrontmatter(out)
	recordStyleSlopMetrics(stylePackLabelFromVars(gatewayVars(nil)), armor.MeasureStyleSlop(body))
	return llmTranscriptionOutcome{text: out, archivable: true}, nil
}

func stylePackLabelFromVars(vars map[string]any) string {
	if vars == nil {
		return ""
	}
	if id, ok := vars["stylePackId"].(string); ok && strings.TrimSpace(id) != "" {
		return strings.TrimSpace(id)
	}
	if snap, ok := vars["stylePack"].(map[string]any); ok {
		if id, ok := snap["id"].(string); ok && strings.TrimSpace(id) != "" {
			return strings.TrimSpace(id)
		}
	}
	return ""
}

func transcribeChunk(ctx context.Context, deps BodyDeps, prep *PrepareResult, uid string, needLang bool, condensation string, chunk string, gatewayVars func(map[string]any) map[string]any) (llmTranscriptionOutcome, error) {
	return transcribeLlm(ctx, deps, uid, needLang, chunk, gatewayVars)
}

func transcribeSingle(ctx context.Context, deps BodyDeps, prep *PrepareResult, uid string, needLang bool, transformed string, gatewayVars func(map[string]any) map[string]any) (llmTranscriptionOutcome, BodyOutcome, error) {
	res, err := transcribeLlm(ctx, deps, uid, needLang, transformed, gatewayVars)
	if err != nil {
		if isDeferrableErr(err) {
			return llmTranscriptionOutcome{}, BodyDeferred, err
		}
		return llmTranscriptionOutcome{}, BodyFailed, err
	}
	return res, BodyDone, nil
}

type llmUsageWrapper struct {
	inner LlmGatewayAPI
	total *int64
}

func (w *llmUsageWrapper) Complete(ctx context.Context, purpose string, variables map[string]any, userId *string) (LlmTextResult, error) {
	res, err := w.inner.Complete(ctx, purpose, variables, userId)
	if err == nil && res.Usage.TotalTokens > 0 {
		atomic.AddInt64(w.total, int64(res.Usage.TotalTokens))
	}
	return res, err
}

// Full jitter spreads concurrent retry timestamps to prevent thundering-herd retries.
func computeJitteredBackoff(attempt int, baseBackoff time.Duration, maxBackoff time.Duration) time.Duration {
	if maxBackoff <= 0 {
		return 0
	}
	if baseBackoff <= 0 {
		baseBackoff = 1 * time.Second
	}
	if attempt < 0 {
		attempt = 0
	}
	shift := attempt
	if shift > 30 {
		shift = 30
	}
	capDuration := baseBackoff * (1 << shift)
	if capDuration > maxBackoff || capDuration <= 0 {
		capDuration = maxBackoff
	}
	return time.Duration(rand.Float64() * float64(capDuration))
}

func withLlmRetry(ctx context.Context, fn func() (LlmTextResult, error)) (LlmTextResult, error) {
	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 {
			backoff := computeJitteredBackoff(attempt, 1*time.Second, 8*time.Second)
			if raw := strings.TrimSpace(os.Getenv("TRANSCRIPTION_RETRY_BACKOFF_MS")); raw != "" {
				if ms, err := strconv.Atoi(raw); err == nil && ms >= 0 {
					backoff = time.Duration(ms) * time.Millisecond
				}
			}
			select {
			case <-ctx.Done():
				return LlmTextResult{}, ctx.Err()
			case <-time.After(backoff):
			}
		}
		res, err := fn()
		if err == nil {
			return res, nil
		}
		lastErr = err
		if !isRetryableGatewayErr(err) {
			return res, err
		}
	}
	return LlmTextResult{}, lastErr
}
