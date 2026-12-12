package llmstream

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type dummyFlusher struct {
	flushed bool
}

func (f *dummyFlusher) Flush() {
	f.flushed = true
}

func TestEncoders(t *testing.T) {
	t.Run("AiSdkEncoder format verification", func(t *testing.T) {
		buf := &bytes.Buffer{}
		flusher := &dummyFlusher{}
		enc := NewAiSdkEncoder(buf, flusher)

		require.NoError(t, enc.WriteTextDelta("Hello world"))
		require.NoError(t, enc.WriteReasoningDelta("Thinking step 1"))
		require.NoError(t, enc.WriteToolCall("tc1", "search", map[string]any{"q": "go"}))
		require.NoError(t, enc.WriteFinish("stop", StreamUsage{PromptTokens: 10, CompletionTokens: 20}))
		require.NoError(t, enc.WritePing())

		output := buf.String()
		lines := strings.Split(strings.TrimSpace(output), "\n")

		assert.Contains(t, lines, "0:\"Hello world\"")
		assert.Contains(t, lines, "b:\"Thinking step 1\"")
		assert.True(t, strings.HasPrefix(lines[2], "9:{"))
		assert.Contains(t, output, "d:{\"finishReason\":\"stop\",\"usage\":{\"completionTokens\":20,\"promptTokens\":10}}")
		assert.Contains(t, output, ": ping")
		assert.True(t, flusher.flushed)
	})

	t.Run("NdjsonEncoder format verification", func(t *testing.T) {
		buf := &bytes.Buffer{}
		flusher := &dummyFlusher{}
		enc := NewNdjsonEncoder(buf, flusher)

		require.NoError(t, enc.WriteTextDelta("Hello ndjson"))
		require.NoError(t, enc.WriteReasoningDelta("Reasoning ndjson"))
		require.NoError(t, enc.WriteFinish("stop", StreamUsage{PromptTokens: 5, CompletionTokens: 15, TotalTokens: 20}))
		require.NoError(t, enc.WritePing())

		output := buf.String()
		assert.Contains(t, output, `{"delta":"Hello ndjson","kind":"content","type":"chunk"}`)
		assert.Contains(t, output, `{"delta":"Reasoning ndjson","kind":"reasoning","type":"chunk"}`)
		assert.Contains(t, output, `{"finishReason":"stop","ok":true,"type":"done"`)
		assert.Contains(t, output, `{"type":"ping"}`)
	})
}

func TestNormalizer(t *testing.T) {
	tests := []struct {
		name     string
		chunk    string
		wantKind string
		wantText string
	}{
		{
			name:     "OpenAI content chunk",
			chunk:    `{"choices":[{"delta":{"content":"foo"}}]}`,
			wantKind: "content",
			wantText: "foo",
		},
		{
			name:     "DeepSeek reasoning_content chunk",
			chunk:    `{"choices":[{"delta":{"reasoning_content":"think bar"}}]}`,
			wantKind: "reasoning",
			wantText: "think bar",
		},
		{
			name:     "Qwen reasoning chunk",
			chunk:    `{"choices":[{"delta":{"reasoning":"think baz"}}]}`,
			wantKind: "reasoning",
			wantText: "think baz",
		},
		{
			name:     "Finish reason stop",
			chunk:    `{"choices":[{"finish_reason":"stop"}]}`,
			wantKind: "finish",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			normalizer := NewStreamNormalizer("test-call")
			parts, err := normalizer.ParseOpenAIChunk([]byte(tt.chunk))
			require.NoError(t, err)
			require.Len(t, parts, 1)
			assert.Equal(t, tt.wantKind, parts[0].Kind)
			if tt.wantText != "" {
				assert.Equal(t, tt.wantText, parts[0].Text)
			}
		})
	}

	t.Run("Anthropic parsing", func(t *testing.T) {
		normalizer := NewStreamNormalizer("test-call")
		parts1, err := normalizer.ParseAnthropicChunk("content_block_delta", []byte(`{"delta":{"type":"text_delta","text":"anthropic text"}}`))
		require.NoError(t, err)
		require.Len(t, parts1, 1)
		assert.Equal(t, "content", parts1[0].Kind)
		assert.Equal(t, "anthropic text", parts1[0].Text)

		parts2, err := normalizer.ParseAnthropicChunk("content_block_delta", []byte(`{"delta":{"type":"thinking_delta","thinking":"anthropic thought"}}`))
		require.NoError(t, err)
		require.Len(t, parts2, 1)
		assert.Equal(t, "reasoning", parts2[0].Kind)
		assert.Equal(t, "anthropic thought", parts2[0].Text)
	})
}

func TestEngine_StreamWithMockUpstream(t *testing.T) {
	mockServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "Bearer sk-test", r.Header.Get("Authorization"))
		assert.Equal(t, "application/json", r.Header.Get("Content-Type"))

		flusher, ok := w.(http.Flusher)
		require.True(t, ok)

		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		flusher.Flush()

		fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"reasoning_content\":\"I think...\"}}]}\n\n")
		flusher.Flush()
		time.Sleep(10 * time.Millisecond)

		fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":\"Hello world\"}}]}\n\n")
		flusher.Flush()
		time.Sleep(10 * time.Millisecond)

		fmt.Fprintf(w, "data: {\"choices\":[{\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":8,\"completion_tokens\":16}}\n\n")
		flusher.Flush()

		fmt.Fprintf(w, "data: [DONE]\n\n")
		flusher.Flush()
	}))
	defer mockServer.Close()

	engine := NewEngine(mockServer.Client())
	engine.SetActivityTimeout(5 * time.Second)
	engine.SetPingInterval(100 * time.Millisecond)

	req := StreamRequest{
		Model: ModelConfig{
			Provider: "openai",
			ModelID:  "gpt-4o",
			APIKey:   "sk-test",
			BaseURL:  mockServer.URL,
		},
		Messages: []ChatMessage{
			{Role: "user", Content: "Hi"},
		},
		CallID: "call-123",
	}

	buf := &bytes.Buffer{}
	flusher := &dummyFlusher{}
	encoder := NewAiSdkEncoder(buf, flusher)

	err := engine.Stream(context.Background(), req, encoder)
	require.NoError(t, err)

	out := buf.String()
	assert.Contains(t, out, "b:\"I think...\"")
	assert.Contains(t, out, "0:\"Hello world\"")
	assert.Contains(t, out, "d:{\"finishReason\":\"stop\"")
	assert.Contains(t, out, "e:{\"finishReason\":\"stop\"")
	assert.Contains(t, out, "\"isContinued\":false")
}

func TestHandler_HandleStream(t *testing.T) {
	mockServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		flusher := w.(http.Flusher)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		flusher.Flush()
		fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":\"ok from handler\"}}]}\n\n")
		fmt.Fprintf(w, "data: [DONE]\n\n")
		flusher.Flush()
	}))
	defer mockServer.Close()

	engine := NewEngine(mockServer.Client())
	handler := NewHandler(engine)

	reqPayload := StreamRequest{
		Model: ModelConfig{
			Provider: "openai",
			ModelID:  "gpt-4o",
			APIKey:   "sk-key",
			BaseURL:  mockServer.URL,
		},
		Messages:     []ChatMessage{{Role: "user", Content: "test"}},
		StreamFormat: "ai-sdk",
		CallID:       "call-abc",
	}
	body, _ := json.Marshal(reqPayload)

	httpReq := httptest.NewRequest(http.MethodPost, "/v1/llm/stream", bytes.NewReader(body))
	w := httptest.NewRecorder()

	handler.HandleStream(w, httpReq)

	assert.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, "text/plain; charset=utf-8", w.Header().Get("Content-Type"))
	assert.Equal(t, "v1", w.Header().Get("x-vercel-ai-data-stream"))
	assert.Equal(t, "call-abc", w.Header().Get("x-llm-call-id"))
	assert.Contains(t, w.Body.String(), "0:\"ok from handler\"")
}

func TestNormalizerMalformedFrames(t *testing.T) {
	tests := []struct {
		name     string
		chunk    string
		wantKind string
		wantFin  string
		wantTok  int
	}{
		{name: "choices first element null", chunk: `{"choices":[null]}`, wantKind: "unknown"},
		{name: "choices is object not array", chunk: `{"choices":{"a":1}}`, wantKind: "other"},
		{name: "delta null with finish_reason", chunk: `{"choices":[{"finish_reason":"stop"}]}`, wantKind: "finish", wantFin: "stop"},
		{name: "delta null without finish_reason", chunk: `{"choices":[{"index":0}]}`, wantKind: "other"},
		{name: "usage-only final frame", chunk: `{"usage":{"prompt_tokens":5,"completion_tokens":7}}`, wantKind: "finish", wantFin: "stop", wantTok: 7},
		{name: "content non-string tolerated", chunk: `{"choices":[{"delta":{"content":123}}]}`, wantKind: "other"},
		{name: "tool_calls first null falls to other", chunk: `{"choices":[{"delta":{"tool_calls":[null]}}]}`, wantKind: "other"},
		{name: "tool function null still tool_call", chunk: `{"choices":[{"delta":{"tool_calls":[{"id":"t1"}]}}]}`, wantKind: "tool_call"},
		{name: "usage non-object ignored", chunk: `{"usage":[1,2],"choices":[{"delta":{"content":"x"}}]}`, wantKind: "content"},
		{name: "finish_reason non-string tolerated", chunk: `{"choices":[{"delta":{},"finish_reason":42}]}`, wantKind: "other"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			n := NewStreamNormalizer("mal-test")
			parts, err := n.ParseOpenAIChunk([]byte(tt.chunk))
			require.NoError(t, err)
			require.Len(t, parts, 1)
			assert.Equal(t, tt.wantKind, parts[0].Kind)
			if tt.wantFin != "" {
				assert.Equal(t, tt.wantFin, parts[0].Finish)
			}
			if tt.wantTok != 0 {
				assert.Equal(t, tt.wantTok, parts[0].CompTok)
			}
		})
	}

	t.Run("invalid json errors as unknown", func(t *testing.T) {
		n := NewStreamNormalizer("mal-test")
		parts, err := n.ParseOpenAIChunk([]byte(`{"choices":`))
		require.Error(t, err)
		assert.Empty(t, parts)
		assert.Equal(t, 1, n.PartsHistogram().Unknown)
	})

	t.Run("anthropic delta null falls to other", func(t *testing.T) {
		n := NewStreamNormalizer("mal-test")
		parts, err := n.ParseAnthropicChunk("content_block_delta", []byte(`{"delta":null}`))
		require.NoError(t, err)
		require.Len(t, parts, 1)
		assert.Equal(t, "other", parts[0].Kind)
	})
}

func TestNormalizerMultiFieldOpenAIChunk(t *testing.T) {
	tests := []struct {
		name      string
		chunks    []string
		wantParts []NormalizedPart
		wantHist  PartsHistogram
	}{
		{
			name: "reasoning_content + content + finish_reason length + usage in single chunk",
			chunks: []string{
				`{"choices":[{"delta":{"reasoning_content":"step 1","content":"final text"},"finish_reason":"length"}],"usage":{"prompt_tokens":12,"completion_tokens":4096}}`,
			},
			wantParts: []NormalizedPart{
				{Kind: "reasoning", Text: "step 1"},
				{Kind: "content", Text: "final text"},
				{Kind: "finish", Finish: "length", PromptTok: 12, CompTok: 4096},
			},
			wantHist: PartsHistogram{Reasoning: 1, Content: 1},
		},
		{
			name: "reasoning + content + tool_calls + finish_reason tool_calls + usage",
			chunks: []string{
				`{"choices":[{"delta":{"reasoning":"ponder","content":"calling","tool_calls":[{"id":"tc-1","function":{"name":"lookup","arguments":"{\"k\":1}"}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":5,"completion_tokens":9}}`,
			},
			wantParts: []NormalizedPart{
				{Kind: "reasoning", Text: "ponder"},
				{Kind: "content", Text: "calling"},
				{Kind: "tool_call", ToolID: "tc-1", ToolName: "lookup", ToolArgs: `{"k":1}`},
				{Kind: "finish", Finish: "tool_calls", PromptTok: 5, CompTok: 9},
			},
			wantHist: PartsHistogram{Reasoning: 1, Content: 1, ToolCall: 1},
		},
		{
			name: "trailing choices empty usage chunk preserves earlier finish_reason length",
			chunks: []string{
				`{"choices":[{"delta":{"content":"cutoff"},"finish_reason":"length"}]}`,
				`{"choices":[],"usage":{"prompt_tokens":20,"completion_tokens":100}}`,
			},
			wantParts: []NormalizedPart{
				{Kind: "content", Text: "cutoff"},
				{Kind: "finish", Finish: "length"},
				{Kind: "finish", Finish: "length", PromptTok: 20, CompTok: 100},
			},
			wantHist: PartsHistogram{Content: 1},
		},
		{
			name: "multiple tool calls in one delta",
			chunks: []string{
				`{"choices":[{"delta":{"tool_calls":[{"id":"t1","function":{"name":"fn1","arguments":"{}"}},null,{"id":"t2","function":{"name":"fn2","arguments":"{}"}}]}}]}`,
			},
			wantParts: []NormalizedPart{
				{Kind: "tool_call", ToolID: "t1", ToolName: "fn1", ToolArgs: "{}"},
				{Kind: "tool_call", ToolID: "t2", ToolName: "fn2", ToolArgs: "{}"},
			},
			wantHist: PartsHistogram{ToolCall: 2},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			n := NewStreamNormalizer("multi-test")
			var got []NormalizedPart
			for _, raw := range tt.chunks {
				parts, err := n.ParseOpenAIChunk([]byte(raw))
				require.NoError(t, err)
				got = append(got, parts...)
			}
			require.Len(t, got, len(tt.wantParts))
			for i, want := range tt.wantParts {
				assert.Equal(t, want.Kind, got[i].Kind)
				assert.Equal(t, want.Text, got[i].Text)
				assert.Equal(t, want.ToolID, got[i].ToolID)
				assert.Equal(t, want.ToolName, got[i].ToolName)
				assert.Equal(t, want.ToolArgs, got[i].ToolArgs)
				assert.Equal(t, want.Finish, got[i].Finish)
				assert.Equal(t, want.PromptTok, got[i].PromptTok)
				assert.Equal(t, want.CompTok, got[i].CompTok)
			}
			assert.Equal(t, tt.wantHist, n.PartsHistogram())
			assert.Equal(t, EventsHistogram{}, n.EventsHistogram(), "parser alone must not increment eventsHistogram")
		})
	}
}

type failingStreamEncoder struct {
	mu              sync.Mutex
	inner           StreamEncoder
	failOnKind      string
	failAfterWrites int
	writeCount      int
	failOnFinish    bool
	finishCalled    bool
	errorCalled     bool
	lastErrorCode   string
}

func (f *failingStreamEncoder) WriteTextDelta(text string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failOnKind == "content" {
		f.writeCount++
		if f.writeCount > f.failAfterWrites {
			return errors.New("write text failed")
		}
	}
	return f.inner.WriteTextDelta(text)
}

func (f *failingStreamEncoder) WriteReasoningDelta(reasoning string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failOnKind == "reasoning" {
		f.writeCount++
		if f.writeCount > f.failAfterWrites {
			return errors.New("write reasoning failed")
		}
	}
	return f.inner.WriteReasoningDelta(reasoning)
}

func (f *failingStreamEncoder) WriteToolCall(id, name string, args any) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failOnKind == "tool_call" {
		f.writeCount++
		if f.writeCount > f.failAfterWrites {
			return errors.New("write tool call failed")
		}
	}
	return f.inner.WriteToolCall(id, name, args)
}

func (f *failingStreamEncoder) WriteFinish(finishReason string, usage StreamUsage) error {
	f.mu.Lock()
	f.finishCalled = true
	fail := f.failOnFinish
	f.mu.Unlock()
	if fail {
		return errors.New("write finish failed")
	}
	return f.inner.WriteFinish(finishReason, usage)
}

func (f *failingStreamEncoder) WritePing() error {
	return f.inner.WritePing()
}

func (f *failingStreamEncoder) WriteError(code, message string) error {
	f.mu.Lock()
	f.errorCalled = true
	f.lastErrorCode = code
	f.mu.Unlock()
	return f.inner.WriteError(code, message)
}

func (f *failingStreamEncoder) Flush() {
	f.inner.Flush()
}

func TestEngineFailClosedTermination(t *testing.T) {
	tests := []struct {
		name               string
		streamFormat       string
		apiFormat          string
		activityTimeout    time.Duration
		cancelAfterChunk   bool
		failOnKind         string
		failAfterWrites    int
		failOnFinish       bool
		serveFn            func(t *testing.T, w http.ResponseWriter, r *http.Request, flusher http.Flusher)
		wantErr            bool
		wantOutcomeLog     string
		wantMismatchLog    bool
		wantContains       []string
		wantNotContains    []string
		wantErrCode        string
		wantFinishNotCalls bool
	}{
		{
			name:         "mid-stream read abort emits ai-sdk error frame and never finishReason stop",
			streamFormat: "ai-sdk",
			serveFn: func(t *testing.T, w http.ResponseWriter, r *http.Request, flusher http.Flusher) {
				fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":\"chunk-1\"}}]}\n\n")
				flusher.Flush()
				panic(http.ErrAbortHandler)
			},
			wantErr:         true,
			wantOutcomeLog:  "outcome=error",
			wantContains:    []string{`0:"chunk-1"`, `3:{`, `"STREAM_READ_ERROR"`},
			wantNotContains: []string{`"finishReason"`, `d:{`, `e:{`},
		},
		{
			name:         "mid-stream read abort emits ndjson error frame and never ok true",
			streamFormat: "ndjson",
			serveFn: func(t *testing.T, w http.ResponseWriter, r *http.Request, flusher http.Flusher) {
				fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":\"chunk-1\"}}]}\n\n")
				flusher.Flush()
				panic(http.ErrAbortHandler)
			},
			wantErr:         true,
			wantOutcomeLog:  "outcome=error",
			wantContains:    []string{`"delta":"chunk-1"`, `"type":"error"`, `"ok":false`, `"STREAM_READ_ERROR"`},
			wantNotContains: []string{`"finishReason"`, `"type":"done"`, `"ok":true`},
		},
		{
			name:            "mid-stream activity timeout emits ACTIVITY_TIMEOUT error frame and never WriteFinish",
			streamFormat:    "ndjson",
			activityTimeout: 40 * time.Millisecond,
			serveFn: func(t *testing.T, w http.ResponseWriter, r *http.Request, flusher http.Flusher) {
				fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":\"before-stall\"}}]}\n\n")
				flusher.Flush()
				select {
				case <-r.Context().Done():
				case <-time.After(2 * time.Second):
				}
			},
			wantErr:         true,
			wantOutcomeLog:  "outcome=error",
			wantContains:    []string{`"delta":"before-stall"`, `"type":"error"`, `"ok":false`, `"ACTIVITY_TIMEOUT"`},
			wantNotContains: []string{`"finishReason"`, `"type":"done"`, `"ok":true`},
		},
		{
			name:             "mid-stream context cancel emits STREAM_CANCELLED error frame and never WriteFinish",
			streamFormat:     "ai-sdk",
			cancelAfterChunk: true,
			serveFn: func(t *testing.T, w http.ResponseWriter, r *http.Request, flusher http.Flusher) {
				fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":\"before-cancel\"}}]}\n\n")
				flusher.Flush()
				select {
				case <-r.Context().Done():
				case <-time.After(2 * time.Second):
				}
			},
			wantErr:         true,
			wantOutcomeLog:  "outcome=cancelled",
			wantContains:    []string{`0:"before-cancel"`, `3:{`, `"STREAM_CANCELLED"`},
			wantNotContains: []string{`"finishReason"`, `d:{`, `e:{`},
		},
		{
			name:               "encoder WriteTextDelta error aborts stream and logs conservation mismatch",
			streamFormat:       "ndjson",
			failOnKind:         "content",
			failAfterWrites:    1,
			wantFinishNotCalls: true,
			serveFn: func(t *testing.T, w http.ResponseWriter, r *http.Request, flusher http.Flusher) {
				fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":\"c1\"}}]}\n\n")
				fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":\"c2\"}}]}\n\n")
				fmt.Fprintf(w, "data: [DONE]\n\n")
				flusher.Flush()
			},
			wantErr:         true,
			wantOutcomeLog:  "outcome=error",
			wantMismatchLog: true,
			wantErrCode:     "STREAM_WRITE_ERROR",
			wantContains:    []string{`"delta":"c1"`, `"type":"error"`, `"ok":false`, `"STREAM_WRITE_ERROR"`},
			wantNotContains: []string{`"delta":"c2"`, `"finishReason"`, `"ok":true`},
		},
		{
			name:               "encoder WriteReasoningDelta error logs conservation mismatch",
			streamFormat:       "ndjson",
			failOnKind:         "reasoning",
			failAfterWrites:    0,
			wantFinishNotCalls: true,
			serveFn: func(t *testing.T, w http.ResponseWriter, r *http.Request, flusher http.Flusher) {
				fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"reasoning_content\":\"r1\",\"content\":\"c1\"}}]}\n\n")
				fmt.Fprintf(w, "data: [DONE]\n\n")
				flusher.Flush()
			},
			wantErr:         true,
			wantOutcomeLog:  "outcome=error",
			wantMismatchLog: true,
			wantErrCode:     "STREAM_WRITE_ERROR",
			wantNotContains: []string{`"delta":"r1"`, `"delta":"c1"`, `"finishReason"`},
		},
		{
			name:               "encoder WriteToolCall error logs conservation mismatch",
			streamFormat:       "ndjson",
			failOnKind:         "tool_call",
			failAfterWrites:    0,
			wantFinishNotCalls: true,
			serveFn: func(t *testing.T, w http.ResponseWriter, r *http.Request, flusher http.Flusher) {
				fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"id\":\"tc1\",\"function\":{\"name\":\"fn\",\"arguments\":\"{}\"}}]}}]}\n\n")
				fmt.Fprintf(w, "data: [DONE]\n\n")
				flusher.Flush()
			},
			wantErr:         true,
			wantOutcomeLog:  "outcome=error",
			wantMismatchLog: true,
			wantErrCode:     "STREAM_WRITE_ERROR",
			wantNotContains: []string{`"finishReason"`, `"ok":true`},
		},
		{
			name:         "encoder WriteFinish error returns non-nil error and outcome=error",
			streamFormat: "ndjson",
			failOnFinish: true,
			serveFn: func(t *testing.T, w http.ResponseWriter, r *http.Request, flusher http.Flusher) {
				fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\n")
				fmt.Fprintf(w, "data: [DONE]\n\n")
				flusher.Flush()
			},
			wantErr:        true,
			wantOutcomeLog: "outcome=error",
			wantContains:   []string{`"delta":"ok"`},
		},
		{
			name:         "multi-field OpenAI chunk end-to-end preserves reasoning + content + finish_reason length + usage",
			streamFormat: "ndjson",
			serveFn: func(t *testing.T, w http.ResponseWriter, r *http.Request, flusher http.Flusher) {
				fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"reasoning_content\":\"think\",\"content\":\"answer\"},\"finish_reason\":\"length\"}],\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":50}}\n\n")
				fmt.Fprintf(w, "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":50}}\n\n")
				fmt.Fprintf(w, "data: [DONE]\n\n")
				flusher.Flush()
			},
			wantErr:        false,
			wantOutcomeLog: "outcome=success",
			wantContains: []string{
				`"delta":"think"`,
				`"kind":"reasoning"`,
				`"delta":"answer"`,
				`"kind":"content"`,
				`"finishReason":"length"`,
				`"promptTokens":10`,
				`"completionTokens":50`,
				`"totalTokens":60`,
				`"ok":true`,
			},
		},
		{
			name:         "Anthropic stream preserves thinking, text, stop_reason max_tokens, and usage",
			streamFormat: "ndjson",
			apiFormat:    "anthropic",
			serveFn: func(t *testing.T, w http.ResponseWriter, r *http.Request, flusher http.Flusher) {
				fmt.Fprintf(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_1\"}}\n\n")
				fmt.Fprintf(w, "event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"thinking\"}}\n\n")
				fmt.Fprintf(w, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"delta\":{\"type\":\"thinking_delta\",\"thinking\":\"anth-think\"}}\n\n")
				fmt.Fprintf(w, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"delta\":{\"type\":\"text_delta\",\"text\":\"anth-text\"}}\n\n")
				fmt.Fprintf(w, "event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"max_tokens\"},\"usage\":{\"output_tokens\":42}}\n\n")
				fmt.Fprintf(w, "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
				flusher.Flush()
			},
			wantErr:        false,
			wantOutcomeLog: "outcome=success",
			wantContains: []string{
				`"delta":"anth-think"`,
				`"delta":"anth-text"`,
				`"finishReason":"max_tokens"`,
				`"completionTokens":42`,
				`"ok":true`,
			},
			wantNotContains: []string{"FRAME_1_ANOMALY"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			logBuf := captureEngineLog(t)

			mockServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				flusher, ok := w.(http.Flusher)
				require.True(t, ok)
				w.Header().Set("Content-Type", "text/event-stream")
				w.WriteHeader(http.StatusOK)
				flusher.Flush()
				tt.serveFn(t, w, r, flusher)
			}))
			defer mockServer.Close()

			engine := NewEngine(mockServer.Client())
			if tt.activityTimeout > 0 {
				engine.SetActivityTimeout(tt.activityTimeout)
			} else {
				engine.SetActivityTimeout(5 * time.Second)
			}
			engine.SetPingInterval(200 * time.Millisecond)

			req := StreamRequest{
				Model: ModelConfig{
					Provider:  "test",
					ModelID:   "test-model",
					APIKey:    "sk-test",
					BaseURL:   mockServer.URL,
					APIFormat: tt.apiFormat,
				},
				Messages:     []ChatMessage{{Role: "user", Content: "Hi"}},
				StreamFormat: tt.streamFormat,
				CallID:       "call-fc-test",
			}

			outBuf := &bytes.Buffer{}
			var baseEnc StreamEncoder
			if tt.streamFormat == "ndjson" {
				baseEnc = NewNdjsonEncoder(outBuf, &dummyFlusher{})
			} else {
				baseEnc = NewAiSdkEncoder(outBuf, &dummyFlusher{})
			}

			var failEnc *failingStreamEncoder
			enc := baseEnc
			if tt.failOnKind != "" || tt.failOnFinish {
				failEnc = &failingStreamEncoder{
					inner:           baseEnc,
					failOnKind:      tt.failOnKind,
					failAfterWrites: tt.failAfterWrites,
					failOnFinish:    tt.failOnFinish,
				}
				enc = failEnc
			}

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if tt.cancelAfterChunk {
				go func() {
					time.Sleep(30 * time.Millisecond)
					cancel()
				}()
			}

			err := engine.Stream(ctx, req, enc)
			if tt.wantErr {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}

			out := outBuf.String()
			logs := logBuf.String()
			for _, sub := range tt.wantContains {
				assert.Contains(t, out, sub)
			}
			for _, sub := range tt.wantNotContains {
				assert.NotContains(t, out, sub)
				assert.NotContains(t, logs, sub)
			}
			assert.Contains(t, logs, tt.wantOutcomeLog)
			if tt.wantMismatchLog {
				assert.Contains(t, logs, "CONSERVATION_MISMATCH")
			} else {
				assert.NotContains(t, logs, "CONSERVATION_MISMATCH")
			}
			if failEnc != nil {
				if tt.wantFinishNotCalls {
					assert.False(t, failEnc.finishCalled, "WriteFinish must never be called after write error")
				}
				if tt.wantErrCode != "" {
					assert.True(t, failEnc.errorCalled)
					assert.Equal(t, tt.wantErrCode, failEnc.lastErrorCode)
				}
			}
		})
	}
}
