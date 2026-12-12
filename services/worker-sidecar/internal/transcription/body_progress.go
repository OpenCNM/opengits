package transcription

import (
	"context"
	"fmt"
	"log"
	"sync"
	"time"

	"github.com/opengits/worker-sidecar/internal/platform/client"
)

type progressReporter struct {
	store       BodyStore
	docID       string
	interval    time.Duration
	chunkLabel  string
	mu          sync.Mutex
	lastUpdate  time.Time
	maxProgress int
	totalChunks int
	chunkProg   map[int]float64
}

func newProgressReporter(store BodyStore, docID string, interval time.Duration) *progressReporter {
	return &progressReporter{
		store:     store,
		docID:     docID,
		interval:  interval,
		chunkProg: make(map[int]float64),
	}
}

func (r *progressReporter) InitChunks(total int, savedIndices []int) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.totalChunks = total
	for _, idx := range savedIndices {
		r.chunkProg[idx] = 1.0
	}
}

func (r *progressReporter) SetChunkLabel(label string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.chunkLabel = label
	r.mu.Unlock()
}

func (r *progressReporter) MarkChunkDone(ctx context.Context, chunkIdx int) {
	if r == nil || r.store == nil || r.docID == "" {
		return
	}
	r.mu.Lock()
	r.chunkProg[chunkIdx] = 1.0
	prog := r.calcMultiChunkProgress(20, 85)
	if prog > r.maxProgress {
		r.maxProgress = prog
	} else {
		prog = r.maxProgress
	}
	r.lastUpdate = time.Now()
	completed := r.countCompletedChunks()
	total := r.totalChunks
	label := r.chunkLabel
	if label == "" {
		label = "分块转录"
	}
	r.mu.Unlock()

	step := fmt.Sprintf("%s (已完成 %d/%d 块)...", label, completed, total)
	_ = r.store.UpdateProgress(ctx, r.docID, step, prog)
}

func (r *progressReporter) countCompletedChunks() int {
	completed := 0
	for _, f := range r.chunkProg {
		if f >= 0.999 {
			completed++
		}
	}
	return completed
}

func (r *progressReporter) calcMultiChunkProgress(baseProgress, maxProgress int) int {
	if r.totalChunks <= 0 {
		return baseProgress
	}
	var sum float64
	for _, f := range r.chunkProg {
		sum += f
	}
	frac := sum / float64(r.totalChunks)
	if frac > 1.0 {
		frac = 1.0
	}
	return baseProgress + int(float64(maxProgress-baseProgress)*frac)
}

func (r *progressReporter) Report(ctx context.Context, step string, progress int, force bool) {
	if r == nil || r.store == nil || r.docID == "" {
		return
	}
	r.mu.Lock()
	now := time.Now()
	if !force && now.Sub(r.lastUpdate) < r.interval {
		r.mu.Unlock()
		return
	}
	if progress < r.maxProgress {
		progress = r.maxProgress
	} else {
		r.maxProgress = progress
	}
	r.lastUpdate = now
	r.mu.Unlock()

	_ = r.store.UpdateProgress(ctx, r.docID, step, progress)
}

func (r *progressReporter) WrapContext(ctx context.Context, baseProgress int, maxProgress int, stepPrefix string) context.Context {
	if r == nil || r.store == nil || r.docID == "" {
		return ctx
	}
	return client.WithStreamProgress(ctx, func(p client.LlmStreamProgress) {
		r.mu.Lock()
		now := time.Now()
		if now.Sub(r.lastUpdate) < r.interval {
			r.mu.Unlock()
			return
		}
		r.lastUpdate = now

		step := ""
		chars := p.ContentChars
		prog := baseProgress
		span := maxProgress - baseProgress
		if span <= 0 {
			span = 1
		}

		if p.Stage == "thinking" {
			chars = p.ReasoningChars
			step = fmt.Sprintf("%s: 正在深度思考 (%d 字符)...", stepPrefix, p.ReasoningChars)
			thinkSpan := span / 4
			ratio := float64(p.ReasoningChars) / (float64(p.ReasoningChars) + 1500.0)
			prog = baseProgress + int(float64(thinkSpan)*ratio)
		} else {
			step = fmt.Sprintf("%s: 正在生成课时正文 (%d 字符)...", stepPrefix, p.ContentChars)
			genBase := baseProgress + span/4
			genSpan := (maxProgress - 1) - genBase
			if genSpan <= 0 {
				genSpan = 1
			}
			ratio := float64(p.ContentChars) / (float64(p.ContentChars) + 3000.0)
			prog = genBase + int(float64(genSpan)*ratio)
		}

		if prog < r.maxProgress {
			prog = r.maxProgress
		} else {
			r.maxProgress = prog
		}
		r.mu.Unlock()

		log.Printf("[transcription-progress] doc=%s stage=%s chars=%d elapsed_s=%.1f prog=%d%%",
			r.docID, p.Stage, chars, float64(p.ElapsedMs)/1000.0, prog)
		_ = r.store.UpdateProgress(ctx, r.docID, step, prog)
	})
}

func (r *progressReporter) WrapChunkContext(ctx context.Context, chunkIdx, totalChunks int) context.Context {
	if r == nil || r.store == nil || r.docID == "" {
		return ctx
	}
	return client.WithStreamProgress(ctx, func(p client.LlmStreamProgress) {
		r.mu.Lock()
		now := time.Now()
		if now.Sub(r.lastUpdate) < r.interval {
			r.mu.Unlock()
			return
		}
		r.lastUpdate = now

		var chunkFrac float64
		step := ""
		chars := p.ContentChars
		label := r.chunkLabel
		if label == "" {
			label = "分块转录"
		}
		if p.Stage == "thinking" {
			chars = p.ReasoningChars
			ratio := float64(p.ReasoningChars) / (float64(p.ReasoningChars) + 1500.0)
			chunkFrac = 0.05 + 0.20*ratio
			step = fmt.Sprintf("%s (第 %d/%d 块): 正在深度思考 (%d 字符)...", label, chunkIdx+1, totalChunks, p.ReasoningChars)
		} else {
			ratio := float64(p.ContentChars) / (float64(p.ContentChars) + 3000.0)
			chunkFrac = 0.25 + 0.70*ratio
			step = fmt.Sprintf("%s (第 %d/%d 块): 正在生成正文 (%d 字符)...", label, chunkIdx+1, totalChunks, p.ContentChars)
		}

		r.chunkProg[chunkIdx] = chunkFrac
		prog := r.calcMultiChunkProgress(20, 85)
		if prog < r.maxProgress {
			prog = r.maxProgress
		} else {
			r.maxProgress = prog
		}
		r.mu.Unlock()

		log.Printf("[transcription-progress] doc=%s chunk=%d/%d stage=%s chars=%d elapsed_s=%.1f prog=%d%%",
			r.docID, chunkIdx+1, totalChunks, p.Stage, chars, float64(p.ElapsedMs)/1000.0, prog)
		_ = r.store.UpdateProgress(ctx, r.docID, step, prog)
	})
}
