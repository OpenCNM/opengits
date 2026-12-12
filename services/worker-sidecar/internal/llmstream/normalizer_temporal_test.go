package llmstream

import (
	"bytes"
	"context"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func captureEngineLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	buf := &bytes.Buffer{}
	log.SetOutput(buf)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	return buf
}

func TestFrame1AnomalyTemporal(t *testing.T) {
	buf := captureEngineLog(t)
	n := NewStreamNormalizer("call-f1")

	parts, err := n.ParseOpenAIChunk([]byte(`{"choices":[{"delta":{"role":"assistant"}}]}`))
	require.NoError(t, err)
	require.Len(t, parts, 1)
	assert.Equal(t, "other", parts[0].Kind, "无效载荷帧归类 other（丢帧不阻断流）")
	assert.Contains(t, buf.String(), "FRAME_1_ANOMALY: call=call-f1", "首帧异常必须即刻告警（actual_keys 指认）")
	assert.Contains(t, buf.String(), "actual_keys=[choices]")

	parts, err = n.ParseOpenAIChunk([]byte(`{"choices":[{"delta":{"content":"ok"}}]}`))
	require.NoError(t, err)
	require.Len(t, parts, 1)
	assert.Equal(t, "content", parts[0].Kind)

	before := strings.Count(buf.String(), "FRAME_1_ANOMALY")
	parts, err = n.ParseOpenAIChunk([]byte(`{"choices":[{"delta":{"role":"assistant"}}]}`))
	require.NoError(t, err)
	require.Len(t, parts, 1)
	assert.Equal(t, "other", parts[0].Kind)
	assert.Equal(t, before, strings.Count(buf.String(), "FRAME_1_ANOMALY"), "frame-1 告警不刷屏")
}

func TestAnthropicFrame1DriftDetection(t *testing.T) {
	tests := []struct {
		name           string
		frames         []struct{ event, data string }
		wantAnomaly    bool
		wantAnomalyCnt int
		wantSubstrings []string
		wantRawKeys    []string
	}{
		{
			name: "frame-1 content_block_delta drifted text field logs actual_keys and delta_keys",
			frames: []struct{ event, data string }{
				{"content_block_delta", `{"delta":{"type":"text_delta","content":"drifted-field"}}`},
				{"content_block_delta", `{"delta":{"type":"text_delta","content":"second-drifted"}}`},
			},
			wantAnomaly:    true,
			wantAnomalyCnt: 1,
			wantSubstrings: []string{"FRAME_1_ANOMALY: call=call-anth-drift", "provider=anthropic", "event=content_block_delta", "actual_keys=[delta]", "delta_keys=[content type]"},
			wantRawKeys:    []string{"delta"},
		},
		{
			name: "frame-1 content_block_delta drifted thinking field logs actual_keys",
			frames: []struct{ event, data string }{
				{"content_block_delta", `{"delta":{"type":"thinking_delta","thought":"drifted-thought"}}`},
			},
			wantAnomaly:    true,
			wantAnomalyCnt: 1,
			wantSubstrings: []string{"FRAME_1_ANOMALY: call=call-anth-drift", "actual_keys=[delta]", "delta_keys=[thought type]"},
			wantRawKeys:    []string{"delta"},
		},
		{
			name: "frame-1 unknown event shape logs actual_keys",
			frames: []struct{ event, data string }{
				{"unexpected_event", `{"payload":"x","status":"ok"}`},
			},
			wantAnomaly:    true,
			wantAnomalyCnt: 1,
			wantSubstrings: []string{"FRAME_1_ANOMALY: call=call-anth-drift", "event=unexpected_event", "actual_keys=[payload status]"},
			wantRawKeys:    []string{"payload", "status"},
		},
		{
			name: "lifecycle message_start then drifted first delta still logs anomaly once",
			frames: []struct{ event, data string }{
				{"message_start", `{"type":"message_start","message":{"id":"msg_1"}}`},
				{"content_block_start", `{"type":"content_block_start","content_block":{"type":"text"}}`},
				{"content_block_delta", `{"delta":{"type":"text_delta","body":"wrong"}}`},
				{"content_block_delta", `{"delta":{"type":"text_delta","body":"wrong-again"}}`},
			},
			wantAnomaly:    true,
			wantAnomalyCnt: 1,
			wantSubstrings: []string{"FRAME_1_ANOMALY: call=call-anth-drift", "actual_keys=[delta]", "delta_keys=[body type]"},
		},
		{
			name: "valid anthropic lifecycle sequence produces zero Frame-1 anomalies",
			frames: []struct{ event, data string }{
				{"message_start", `{"type":"message_start","message":{"id":"msg_1"}}`},
				{"content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text"}}`},
				{"content_block_delta", `{"delta":{"type":"text_delta","text":"valid"}}`},
				{"content_block_stop", `{"type":"content_block_stop"}`},
				{"message_delta", `{"delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":5}}`},
				{"message_stop", `{"type":"message_stop"}`},
			},
			wantAnomaly:    false,
			wantAnomalyCnt: 0,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			buf := captureEngineLog(t)
			n := NewStreamNormalizer("call-anth-drift")

			var firstParts []NormalizedPart
			for i, f := range tt.frames {
				parts, err := n.ParseAnthropicChunk(f.event, []byte(f.data))
				require.NoError(t, err)
				if i == 0 {
					firstParts = parts
				}
			}

			logs := buf.String()
			assert.Equal(t, tt.wantAnomalyCnt, strings.Count(logs, "FRAME_1_ANOMALY"))
			if tt.wantAnomaly {
				for _, sub := range tt.wantSubstrings {
					assert.Contains(t, logs, sub)
				}
				if len(tt.wantRawKeys) > 0 {
					require.Len(t, firstParts, 1)
					assert.Equal(t, "other", firstParts[0].Kind)
					assert.Equal(t, tt.wantRawKeys, firstParts[0].RawKeys)
				}
			} else {
				assert.NotContains(t, logs, "FRAME_1_ANOMALY")
			}
		})
	}
}

func TestNormalizerHistogramConservation(t *testing.T) {
	t.Run("parser only increments partsHistogram while eventsHistogram stays zero until RecordEventWritten", func(t *testing.T) {
		n := NewStreamNormalizer("call-hist")

		steps := []struct {
			name string
			data string
		}{
			{"content-1", `{"choices":[{"delta":{"content":"a"}}]}`},
			{"content-2", `{"choices":[{"delta":{"content":"b"}}]}`},
			{"content-3", `{"choices":[{"delta":{"content":"c"}}]}`},
			{"reasoning-1", `{"choices":[{"delta":{"reasoning_content":"think-1"}}]}`},
			{"reasoning-2", `{"choices":[{"delta":{"reasoning":"think-2"}}]}`},
			{"tool-call", `{"choices":[{"delta":{"tool_calls":[{"id":"t1","function":{"name":"f","arguments":"{}"}}]}}]}`},
			{"invalid-json", `{"choices":[{"delta":`},
			{"other-no-payload", `{"choices":[{"delta":{"role":"user"}}]}`},
		}
		for _, s := range steps {
			if s.name == "invalid-json" {
				_, err := n.ParseOpenAIChunk([]byte(s.data))
				require.Error(t, err, "非法 JSON 必须报错（计 Unknown）")
				continue
			}
			_, err := n.ParseOpenAIChunk([]byte(s.data))
			require.NoError(t, err, "step %s", s.name)
		}

		parts := n.PartsHistogram()
		events := n.EventsHistogram()

		assert.Equal(t, 3, parts.Content)
		assert.Equal(t, 2, parts.Reasoning)
		assert.Equal(t, 1, parts.ToolCall)
		assert.Equal(t, 1, parts.Other)
		assert.Equal(t, 1, parts.Unknown)
		assert.Equal(t, EventsHistogram{}, events, "ParseOpenAIChunk must never pre-increment eventsHistogram")

		n.RecordEventWritten("content")
		n.RecordEventWritten("reasoning")
		n.RecordEventWritten("tool_call")
		events = n.EventsHistogram()
		assert.Equal(t, 1, events.ChunkContent)
		assert.Equal(t, 1, events.ChunkReasoning)
		assert.Equal(t, 1, events.ToolCall)
	})

	t.Run("engine conservation ledger matches succeeding encoder writes", func(t *testing.T) {
		buf := captureEngineLog(t)
		mockServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			flusher := w.(http.Flusher)
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"reasoning_content\":\"r1\",\"content\":\"c1\"}}]}\n\n")
			fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"id\":\"tc1\",\"function\":{\"name\":\"f\",\"arguments\":\"{}\"}}]}}]}\n\n")
			fmt.Fprintf(w, "data: [DONE]\n\n")
			flusher.Flush()
		}))
		defer mockServer.Close()

		engine := NewEngine(mockServer.Client())
		out := &bytes.Buffer{}
		err := engine.Stream(context.Background(), StreamRequest{
			Model:    ModelConfig{Provider: "openai", ModelID: "gpt-4o", APIKey: "sk-test", BaseURL: mockServer.URL},
			Messages: []ChatMessage{{Role: "user", Content: "hi"}},
			CallID:   "call-hist-e2e",
		}, NewNdjsonEncoder(out, &dummyFlusher{}))
		require.NoError(t, err)

		logs := buf.String()
		assert.Contains(t, logs, "parts={content:1,reasoning:1,toolCall:1,unknown:0} events={content:1,reasoning:1,toolCall:1} outcome=success")
		assert.NotContains(t, logs, "CONSERVATION_MISMATCH")
	})
}

func TestEngineAbnormalUpstreamOutcomeError(t *testing.T) {
	buf := captureEngineLog(t)

	mockServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		flusher, ok := w.(http.Flusher)
		require.True(t, ok)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		flusher.Flush()
		fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":\"partial-1\"}}]}\n\n")
		flusher.Flush()
		fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":\"partial-2\"}}]}\n\n")
		flusher.Flush()
		panic(http.ErrAbortHandler)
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
		Messages: []ChatMessage{{Role: "user", Content: "Hi"}},
		CallID:   "call-abrupt",
	}

	out := &bytes.Buffer{}
	encoder := NewAiSdkEncoder(out, &dummyFlusher{})
	err := engine.Stream(context.Background(), req, encoder)

	assert.Contains(t, out.String(), "partial-1")
	assert.Contains(t, out.String(), `3:{`)
	assert.NotContains(t, out.String(), `"finishReason"`)
	require.Error(t, err, "中途断连必须 fail-closed 返回非 nil 错误")

	summary := buf.String()
	require.Equal(t, 1, strings.Count(summary, "parts={"), "断连收尾必须恰 1 条聚合 summary（单写账本）")
	assert.Contains(t, summary, "call=call-abrupt")
	assert.Contains(t, summary, "outcome=error", "中途断连的 summary 不得伪装 success（观测诚实性）")
}
