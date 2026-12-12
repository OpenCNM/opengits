package llmstream

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	DefaultActivityTimeout = 45 * time.Second
	DefaultPingInterval    = 10 * time.Second
)

type Engine struct {
	httpClient      *http.Client
	activityTimeout time.Duration
	pingInterval    time.Duration
}

func NewEngine(httpClient *http.Client) *Engine {
	if httpClient == nil {
		transport := &http.Transport{
			MaxIdleConns:        64,
			MaxIdleConnsPerHost: 32,
			IdleConnTimeout:     90 * time.Second,
		}
		httpClient = &http.Client{
			Transport: transport,
			Timeout:   0, // Request context and activity watchdog bound stream lifetime.
		}
	}
	return &Engine{
		httpClient:      httpClient,
		activityTimeout: DefaultActivityTimeout,
		pingInterval:    DefaultPingInterval,
	}
}

func (e *Engine) SetActivityTimeout(d time.Duration) {
	e.activityTimeout = d
}

func (e *Engine) SetPingInterval(d time.Duration) {
	e.pingInterval = d
}

type streamState struct {
	callID            string
	encoder           StreamEncoder
	normalizer        *StreamNormalizer
	finishReason      string
	totalPromptTokens int
	totalCompTokens   int
	outcome           string
	errCode           string
	streamErr         error
}

func (s *streamState) emitPart(part NormalizedPart) error {
	var writeErr error
	switch part.Kind {
	case "content":
		if writeErr = s.encoder.WriteTextDelta(part.Text); writeErr == nil {
			s.normalizer.RecordEventWritten("content")
		}
	case "reasoning":
		if writeErr = s.encoder.WriteReasoningDelta(part.Text); writeErr == nil {
			s.normalizer.RecordEventWritten("reasoning")
		}
	case "tool_call":
		if writeErr = s.encoder.WriteToolCall(part.ToolID, part.ToolName, part.ToolArgs); writeErr == nil {
			s.normalizer.RecordEventWritten("tool_call")
		}
	case "finish":
		if part.Finish != "" {
			s.finishReason = part.Finish
		}
		if part.PromptTok > 0 {
			s.totalPromptTokens = part.PromptTok
		}
		if part.CompTok > 0 {
			s.totalCompTokens = part.CompTok
		}
	}
	if writeErr != nil {
		log.Printf("[llm-stream] encoder write error: call=%s kind=%s err=%v", s.callID, part.Kind, writeErr)
		s.outcome = "error"
		s.errCode = "STREAM_WRITE_ERROR"
		s.streamErr = fmt.Errorf("encoder write %s failed: %w", part.Kind, writeErr)
		return s.streamErr
	}
	return nil
}

func (s *streamState) recordCancellation(ctx, activityCtx context.Context, timedOut bool, timeout time.Duration, cause error) {
	if timedOut {
		s.outcome = "error"
		s.errCode = "ACTIVITY_TIMEOUT"
		s.streamErr = fmt.Errorf("stream activity timeout after %v", timeout)
		return
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		s.outcome = "error"
		s.errCode = "STREAM_TIMEOUT"
		s.streamErr = ctx.Err()
		return
	}
	s.outcome = "cancelled"
	s.errCode = "STREAM_CANCELLED"
	if cause != nil {
		s.streamErr = cause
	} else if activityCtx.Err() != nil {
		s.streamErr = activityCtx.Err()
	} else {
		s.streamErr = context.Canceled
	}
}

func (s *streamState) finalize(startTime time.Time) error {
	if s.outcome == "success" {
		usage := StreamUsage{
			PromptTokens:     s.totalPromptTokens,
			CompletionTokens: s.totalCompTokens,
			TotalTokens:      s.totalPromptTokens + s.totalCompTokens,
		}
		if writeErr := s.encoder.WriteFinish(s.finishReason, usage); writeErr != nil {
			log.Printf("[llm-stream] finish write error: call=%s err=%v", s.callID, writeErr)
			s.outcome = "error"
			s.streamErr = fmt.Errorf("encoder write finish failed: %w", writeErr)
		}
	} else {
		if s.errCode == "" {
			s.errCode = "STREAM_ERROR"
		}
		errMsg := "stream terminated abnormally"
		if s.streamErr != nil {
			errMsg = s.streamErr.Error()
		} else {
			s.streamErr = errors.New(errMsg)
		}
		writeEncoderError(s.callID, s.encoder, s.errCode, errMsg)
	}

	duration := time.Since(startTime)
	parts := s.normalizer.PartsHistogram()
	events := s.normalizer.EventsHistogram()

	if parts.Content != events.ChunkContent || parts.Reasoning != events.ChunkReasoning || parts.ToolCall != events.ToolCall {
		log.Printf("[llm-stream] CONSERVATION_MISMATCH: call=%s parts={content:%d,reasoning:%d,toolCall:%d} events={content:%d,reasoning:%d,toolCall:%d}",
			s.callID,
			parts.Content, parts.Reasoning, parts.ToolCall,
			events.ChunkContent, events.ChunkReasoning, events.ToolCall,
		)
	}

	log.Printf("[llm-stream] call=%s duration_ms=%d parts={content:%d,reasoning:%d,toolCall:%d,unknown:%d} events={content:%d,reasoning:%d,toolCall:%d} outcome=%s",
		s.callID, duration.Milliseconds(),
		parts.Content, parts.Reasoning, parts.ToolCall, parts.Unknown,
		events.ChunkContent, events.ChunkReasoning, events.ToolCall,
		s.outcome,
	)

	return s.streamErr
}

func writeEncoderError(callID string, encoder StreamEncoder, code, message string) {
	if err := encoder.WriteError(code, message); err != nil {
		log.Printf("[llm-stream] failed to write error frame: call=%s code=%s err=%v", callID, code, err)
	}
}

func (e *Engine) Stream(ctx context.Context, req StreamRequest, encoder StreamEncoder) error {
	callID := req.CallID
	if callID == "" {
		callID = fmt.Sprintf("llm-%d", time.Now().UnixNano()%1000000)
	}

	if req.Model.APIKey == "" {
		writeEncoderError(callID, encoder, "MISSING_API_KEY", "API Key is required")
		return errors.New("missing api key")
	}
	if req.Model.ModelID == "" {
		writeEncoderError(callID, encoder, "INVALID_PARAM", "Model ID is required")
		return errors.New("missing model id")
	}

	// Bind the HTTP request to activityCtx so watchdog timeouts abort blocked body reads immediately.
	activityCtx, cancelActivity := context.WithCancel(ctx)
	defer cancelActivity()

	upstreamReq, err := e.buildUpstreamRequest(activityCtx, req)
	if err != nil {
		writeEncoderError(callID, encoder, "REQUEST_BUILD_FAILED", err.Error())
		return err
	}

	startTime := time.Now()
	resp, err := e.httpClient.Do(upstreamReq)
	if err != nil {
		if errors.Is(ctx.Err(), context.Canceled) {
			writeEncoderError(callID, encoder, "STREAM_CANCELLED", err.Error())
			return fmt.Errorf("upstream request cancelled: %w", err)
		}
		writeEncoderError(callID, encoder, "UPSTREAM_UNREACHABLE", err.Error())
		return fmt.Errorf("upstream request failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		rawBody, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		errMsg := fmt.Sprintf("upstream returned status %d: %s", resp.StatusCode, string(rawBody))
		writeEncoderError(callID, encoder, "UPSTREAM_ERROR", errMsg)
		return errors.New(errMsg)
	}

	var activityTimedOut atomic.Bool
	watchdogTimer := time.AfterFunc(e.activityTimeout, func() {
		log.Printf("[llm-stream] ACTIVITY_TIMEOUT: call=%s no data for %v, aborting", callID, e.activityTimeout)
		activityTimedOut.Store(true)
		cancelActivity()
	})
	defer watchdogTimer.Stop()

	normalizer := NewStreamNormalizer(callID)
	pingCtx, cancelPing := context.WithCancel(activityCtx)
	defer cancelPing()

	var pingWg sync.WaitGroup
	if e.pingInterval > 0 {
		pingTicker := time.NewTicker(e.pingInterval)
		defer pingTicker.Stop()

		pingWg.Add(1)
		go func() {
			defer pingWg.Done()
			for {
				select {
				case <-pingCtx.Done():
					return
				case <-pingTicker.C:
					if err := encoder.WritePing(); err != nil {
						log.Printf("[llm-stream] ping write error: call=%s err=%v", callID, err)
						return
					}
					normalizer.RecordEventWritten("ping")
				}
			}
		}()
	}

	reader := bufio.NewReader(resp.Body)
	isAnthropic := strings.ToLower(req.Model.APIFormat) == "anthropic"
	var currentEventType string
	state := &streamState{
		callID:       callID,
		encoder:      encoder,
		normalizer:   normalizer,
		finishReason: "stop",
		// Summary ledger row must never report "success" after read error, timeout, cancel, or write error.
		outcome: "success",
	}

streamLoop:
	for {
		if activityCtx.Err() != nil {
			state.recordCancellation(ctx, activityCtx, activityTimedOut.Load(), e.activityTimeout, activityCtx.Err())
			break
		}

		line, readErr := readCappedLine(reader, maxUpstreamLineBytes, callID)
		if len(line) > 0 {
			watchdogTimer.Reset(e.activityTimeout)
			line = strings.TrimSpace(line)

			switch {
			case line == "":
				currentEventType = ""
			case strings.HasPrefix(line, "event:"):
				currentEventType = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
			case strings.HasPrefix(line, "data:"):
				dataStr := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
				if dataStr == "[DONE]" {
					if activityCtx.Err() != nil {
						state.recordCancellation(ctx, activityCtx, activityTimedOut.Load(), e.activityTimeout, activityCtx.Err())
					}
					break streamLoop
				}
				if dataStr == "" {
					break
				}
				if activityCtx.Err() != nil {
					state.recordCancellation(ctx, activityCtx, activityTimedOut.Load(), e.activityTimeout, activityCtx.Err())
					break streamLoop
				}

				var parts []NormalizedPart
				var parseErr error
				if isAnthropic {
					parts, parseErr = normalizer.ParseAnthropicChunk(currentEventType, []byte(dataStr))
				} else {
					parts, parseErr = normalizer.ParseOpenAIChunk([]byte(dataStr))
				}
				if parseErr == nil {
					for _, part := range parts {
						if err := state.emitPart(part); err != nil {
							break streamLoop
						}
					}
				}
			}
		}

		if readErr != nil {
			if activityCtx.Err() != nil || errors.Is(readErr, context.Canceled) {
				state.recordCancellation(ctx, activityCtx, activityTimedOut.Load(), e.activityTimeout, readErr)
				break
			}
			if errors.Is(readErr, io.EOF) {
				break
			}
			log.Printf("[llm-stream] read error: call=%s err=%v", callID, readErr)
			state.outcome = "error"
			state.errCode = "STREAM_READ_ERROR"
			state.streamErr = fmt.Errorf("upstream read error: %w", readErr)
			break
		}
	}

	// Stop background ping writes before emitting the terminal frame so terminal output is strictly last.
	cancelPing()
	pingWg.Wait()

	if state.outcome == "success" && activityCtx.Err() != nil {
		state.recordCancellation(ctx, activityCtx, activityTimedOut.Load(), e.activityTimeout, activityCtx.Err())
	}

	return state.finalize(startTime)
}

func (e *Engine) buildUpstreamRequest(ctx context.Context, req StreamRequest) (*http.Request, error) {
	isAnthropic := strings.ToLower(req.Model.APIFormat) == "anthropic"

	if isAnthropic {
		url := strings.TrimRight(req.Model.BaseURL, "/")
		if url == "" {
			url = "https://api.anthropic.com"
		}
		url += "/v1/messages"

		bodyMap := map[string]any{
			"model":      req.Model.ModelID,
			"messages":   req.Messages,
			"stream":     true,
			"max_tokens": 4096,
		}
		if req.System != "" {
			bodyMap["system"] = req.System
		}
		if req.Temperature != nil {
			bodyMap["temperature"] = *req.Temperature
		}
		if req.MaxTokens != nil {
			bodyMap["max_tokens"] = *req.MaxTokens
		}

		b, err := json.Marshal(bodyMap)
		if err != nil {
			return nil, err
		}

		httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(b))
		if err != nil {
			return nil, err
		}
		httpReq.Header.Set("Content-Type", "application/json")
		httpReq.Header.Set("x-api-key", req.Model.APIKey)
		httpReq.Header.Set("anthropic-version", "2023-06-01")
		return httpReq, nil
	}

	baseURL := strings.TrimRight(req.Model.BaseURL, "/")
	if baseURL == "" {
		baseURL = "https://api.openai.com/v1"
	}
	url := baseURL
	if !strings.HasSuffix(url, "/chat/completions") {
		url += "/chat/completions"
	}

	messages := make([]map[string]any, 0, len(req.Messages)+1)
	if req.System != "" {
		messages = append(messages, map[string]any{
			"role":    "system",
			"content": req.System,
		})
	}
	for _, m := range req.Messages {
		msgMap := map[string]any{
			"role":    m.Role,
			"content": m.Content,
		}
		if m.Name != "" {
			msgMap["name"] = m.Name
		}
		if m.ToolCallID != "" {
			msgMap["tool_call_id"] = m.ToolCallID
		}
		messages = append(messages, msgMap)
	}

	bodyMap := map[string]any{
		"model":          req.Model.ModelID,
		"messages":       messages,
		"stream":         true,
		"stream_options": map[string]any{"include_usage": true},
	}
	if req.Temperature != nil {
		bodyMap["temperature"] = *req.Temperature
	}
	if req.MaxTokens != nil {
		bodyMap["max_tokens"] = *req.MaxTokens
	}
	if len(req.Tools) > 0 {
		bodyMap["tools"] = req.Tools
	}

	b, err := json.Marshal(bodyMap)
	if err != nil {
		return nil, err
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Authorization", "Bearer "+req.Model.APIKey)
	return httpReq, nil
}
