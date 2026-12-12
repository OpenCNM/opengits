package llmstream

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log"
	"sort"
	"sync"
)

type PartsHistogram struct {
	Content   int `json:"content"`
	Reasoning int `json:"reasoning"`
	ToolCall  int `json:"toolCall"`
	Other     int `json:"other"`
	Unknown   int `json:"unknown"`
}

type EventsHistogram struct {
	ChunkContent   int `json:"chunkContent"`
	ChunkReasoning int `json:"chunkReasoning"`
	ToolCall       int `json:"toolCall"`
	Ping           int `json:"ping"`
}

type NormalizedPart struct {
	Kind      string
	Text      string
	ToolID    string
	ToolName  string
	ToolArgs  any
	Finish    string
	PromptTok int
	CompTok   int
	RawKeys   []string
}

// Typed structs avoid per-frame map reflection while degrading mismatched JSON field types to zero values.

type lenientString struct {
	v  string
	ok bool
}

func (s *lenientString) UnmarshalJSON(b []byte) error {
	if len(b) > 0 && b[0] == '"' {
		var x string
		if err := json.Unmarshal(b, &x); err == nil {
			s.v, s.ok = x, true
		}
	}
	return nil
}

type lenientFloat struct {
	v float64
}

func (f *lenientFloat) UnmarshalJSON(b []byte) error {
	var x float64
	if err := json.Unmarshal(b, &x); err == nil {
		f.v = x
	}
	return nil
}

type openAIUsage struct {
	PromptTokens     lenientFloat `json:"prompt_tokens"`
	CompletionTokens lenientFloat `json:"completion_tokens"`
}

type openAIToolFunction struct {
	Name      lenientString `json:"name"`
	Arguments any           `json:"arguments"`
}

type openAIToolCall struct {
	ID       lenientString       `json:"id"`
	Function *openAIToolFunction `json:"function"`
}

type openAIDelta struct {
	ReasoningContent lenientString     `json:"reasoning_content"`
	Reasoning        lenientString     `json:"reasoning"`
	Content          lenientString     `json:"content"`
	ToolCalls        []*openAIToolCall `json:"tool_calls"`
}

type openAIChoice struct {
	FinishReason lenientString `json:"finish_reason"`
	Delta        *openAIDelta  `json:"delta"`
}

type openAIChunk struct {
	Usage   json.RawMessage `json:"usage"`
	Choices json.RawMessage `json:"choices"`
}

type anthropicUsage struct {
	InputTokens  lenientFloat `json:"input_tokens"`
	OutputTokens lenientFloat `json:"output_tokens"`
}

type anthropicDelta struct {
	Type       lenientString `json:"type"`
	Text       lenientString `json:"text"`
	Thinking   lenientString `json:"thinking"`
	StopReason lenientString `json:"stop_reason"`
}

type anthropicChunk struct {
	Type         lenientString   `json:"type"`
	Delta        *anthropicDelta `json:"delta"`
	Usage        json.RawMessage `json:"usage"`
	Message      json.RawMessage `json:"message"`
	ContentBlock json.RawMessage `json:"content_block"`
}

func isJSONObject(raw json.RawMessage) bool {
	trimmed := bytes.TrimLeft(raw, " \t\r\n")
	return len(trimmed) > 0 && trimmed[0] == '{'
}

func isJSONArray(raw json.RawMessage) bool {
	trimmed := bytes.TrimLeft(raw, " \t\r\n")
	return len(trimmed) > 0 && trimmed[0] == '['
}

// Lazily decodes top-level keys only on cold branches (finish/other/unknown/frame-1).
func rawJSONKeys(data []byte) []string {
	var raw map[string]any
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil
	}
	return sortedMapKeys(raw)
}

func sortedMapKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func extractNestedKeys(data []byte, field string) []string {
	var raw map[string]any
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil
	}
	nested, ok := raw[field].(map[string]any)
	if !ok || len(nested) == 0 {
		return nil
	}
	return sortedMapKeys(nested)
}

type StreamNormalizer struct {
	mu                  sync.Mutex
	callID              string
	frameCounter        int
	seenPayload         bool
	loggedFrame1Anomaly bool
	seenFinishReason    string
	partsHistogram      PartsHistogram
	eventsHistogram     EventsHistogram
}

func NewStreamNormalizer(callID string) *StreamNormalizer {
	return &StreamNormalizer{callID: callID}
}

// RecordEventWritten increments downstream write counters only after encoder.Write* succeeds.
func (n *StreamNormalizer) RecordEventWritten(kind string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	switch kind {
	case "content":
		n.eventsHistogram.ChunkContent++
	case "reasoning":
		n.eventsHistogram.ChunkReasoning++
	case "tool_call":
		n.eventsHistogram.ToolCall++
	case "ping":
		n.eventsHistogram.Ping++
	}
}

func (n *StreamNormalizer) ParseOpenAIChunk(data []byte) ([]NormalizedPart, error) {
	n.mu.Lock()
	defer n.mu.Unlock()

	n.frameCounter++
	var chunk openAIChunk
	if err := json.Unmarshal(data, &chunk); err != nil {
		n.partsHistogram.Unknown++
		return nil, fmt.Errorf("invalid json in sse data: %w", err)
	}

	var promptTok, compTok int
	if isJSONObject(chunk.Usage) {
		var usage openAIUsage
		if err := json.Unmarshal(chunk.Usage, &usage); err == nil {
			promptTok = int(usage.PromptTokens.v)
			compTok = int(usage.CompletionTokens.v)
		}
	}
	hasUsage := promptTok > 0 || compTok > 0

	parseChoices := func() ([]*openAIChoice, bool) {
		if !isJSONArray(chunk.Choices) {
			return nil, false
		}
		var choices []*openAIChoice
		if err := json.Unmarshal(chunk.Choices, &choices); err != nil {
			return nil, true
		}
		return choices, true
	}

	choices, isArray := parseChoices()
	if !isArray || len(choices) == 0 {
		if hasUsage {
			// Preserve an earlier explicit finish_reason (e.g. "length") across trailing include_usage frames.
			fin := n.seenFinishReason
			if fin == "" {
				fin = "stop"
			}
			return []NormalizedPart{{
				Kind:      "finish",
				Finish:    fin,
				PromptTok: promptTok,
				CompTok:   compTok,
				RawKeys:   rawJSONKeys(data),
			}}, nil
		}
		keys := rawJSONKeys(data)
		n.maybeLogFrame1Anomaly("openai", "", keys, nil)
		n.partsHistogram.Other++
		return []NormalizedPart{{Kind: "other", RawKeys: keys}}, nil
	}

	choice := choices[0]
	if choice == nil {
		keys := rawJSONKeys(data)
		n.maybeLogFrame1Anomaly("openai", "", keys, nil)
		n.partsHistogram.Unknown++
		return []NormalizedPart{{Kind: "unknown", RawKeys: keys}}, nil
	}

	finishReason := choice.FinishReason
	if finishReason.ok && finishReason.v != "" {
		n.seenFinishReason = finishReason.v
	}

	var parts []NormalizedPart
	if delta := choice.Delta; delta != nil {
		if delta.ReasoningContent.ok && delta.ReasoningContent.v != "" {
			n.partsHistogram.Reasoning++
			n.seenPayload = true
			parts = append(parts, NormalizedPart{
				Kind: "reasoning",
				Text: delta.ReasoningContent.v,
			})
		} else if delta.Reasoning.ok && delta.Reasoning.v != "" {
			n.partsHistogram.Reasoning++
			n.seenPayload = true
			parts = append(parts, NormalizedPart{
				Kind: "reasoning",
				Text: delta.Reasoning.v,
			})
		}

		if delta.Content.ok && delta.Content.v != "" {
			n.partsHistogram.Content++
			n.seenPayload = true
			parts = append(parts, NormalizedPart{
				Kind: "content",
				Text: delta.Content.v,
			})
		}

		for _, tc := range delta.ToolCalls {
			if tc == nil {
				continue
			}
			var name lenientString
			var args any
			if tc.Function != nil {
				name, args = tc.Function.Name, tc.Function.Arguments
			}
			n.partsHistogram.ToolCall++
			n.seenPayload = true
			parts = append(parts, NormalizedPart{
				Kind:     "tool_call",
				ToolID:   tc.ID.v,
				ToolName: name.v,
				ToolArgs: args,
			})
		}
	}

	if (finishReason.ok && finishReason.v != "") || hasUsage {
		fin := ""
		if finishReason.ok && finishReason.v != "" {
			fin = finishReason.v
		} else if len(parts) == 0 {
			fin = n.seenFinishReason
			if fin == "" {
				fin = "stop"
			}
		}
		parts = append(parts, NormalizedPart{
			Kind:      "finish",
			Finish:    fin,
			PromptTok: promptTok,
			CompTok:   compTok,
			RawKeys:   rawJSONKeys(data),
		})
	}

	if len(parts) > 0 {
		return parts, nil
	}

	// Frame-1 fail-fast: alert immediately if the first frame yields no valid text or finish.
	keys := rawJSONKeys(data)
	n.maybeLogFrame1Anomaly("openai", "", keys, nil)

	n.partsHistogram.Other++
	return []NormalizedPart{{Kind: "other", RawKeys: keys}}, nil
}

func (n *StreamNormalizer) ParseAnthropicChunk(eventType string, data []byte) ([]NormalizedPart, error) {
	n.mu.Lock()
	defer n.mu.Unlock()

	n.frameCounter++
	var chunk anthropicChunk
	if err := json.Unmarshal(data, &chunk); err != nil {
		n.partsHistogram.Unknown++
		return nil, fmt.Errorf("invalid json in anthropic sse: %w", err)
	}

	switch eventType {
	case "content_block_delta":
		if chunk.Delta != nil {
			if chunk.Delta.Type.v == "text_delta" {
				if chunk.Delta.Text.ok && chunk.Delta.Text.v != "" {
					n.partsHistogram.Content++
					n.seenPayload = true
					return []NormalizedPart{{Kind: "content", Text: chunk.Delta.Text.v}}, nil
				}
			} else if chunk.Delta.Type.v == "thinking_delta" {
				if chunk.Delta.Thinking.ok && chunk.Delta.Thinking.v != "" {
					n.partsHistogram.Reasoning++
					n.seenPayload = true
					return []NormalizedPart{{Kind: "reasoning", Text: chunk.Delta.Thinking.v}}, nil
				}
			}
		}
	case "message_delta":
		if chunk.Delta != nil {
			var promptTok, compTok int
			if isJSONObject(chunk.Usage) {
				var usage anthropicUsage
				if err := json.Unmarshal(chunk.Usage, &usage); err == nil {
					promptTok = int(usage.InputTokens.v)
					compTok = int(usage.OutputTokens.v)
				}
			}
			if chunk.Delta.StopReason.v != "" || compTok > 0 || promptTok > 0 {
				return []NormalizedPart{{
					Kind:      "finish",
					Finish:    chunk.Delta.StopReason.v,
					PromptTok: promptTok,
					CompTok:   compTok,
					RawKeys:   rawJSONKeys(data),
				}}, nil
			}
		}
	case "message_start":
		if chunk.Type.v == "message_start" || isJSONObject(chunk.Message) {
			n.partsHistogram.Other++
			return []NormalizedPart{{Kind: "other", RawKeys: rawJSONKeys(data)}}, nil
		}
	case "content_block_start":
		if chunk.Type.v == "content_block_start" || isJSONObject(chunk.ContentBlock) {
			n.partsHistogram.Other++
			return []NormalizedPart{{Kind: "other", RawKeys: rawJSONKeys(data)}}, nil
		}
	case "content_block_stop", "message_stop", "ping":
		n.partsHistogram.Other++
		return []NormalizedPart{{Kind: "other", RawKeys: rawJSONKeys(data)}}, nil
	}

	keys := rawJSONKeys(data)
	deltaKeys := extractNestedKeys(data, "delta")
	n.maybeLogFrame1Anomaly("anthropic", eventType, keys, deltaKeys)

	n.partsHistogram.Other++
	return []NormalizedPart{{Kind: "other", RawKeys: keys}}, nil
}

func (n *StreamNormalizer) maybeLogFrame1Anomaly(provider, eventType string, actualKeys, deltaKeys []string) {
	if n.loggedFrame1Anomaly {
		return
	}
	if provider == "openai" && n.frameCounter != 1 {
		return
	}
	if provider == "anthropic" && n.frameCounter != 1 && n.seenPayload {
		return
	}
	n.loggedFrame1Anomaly = true
	if provider == "anthropic" {
		if len(deltaKeys) > 0 {
			log.Printf("[llm-stream] FRAME_1_ANOMALY: call=%s provider=anthropic event=%s unexpected payload shape actual_keys=%v delta_keys=%v",
				n.callID, eventType, actualKeys, deltaKeys)
		} else {
			log.Printf("[llm-stream] FRAME_1_ANOMALY: call=%s provider=anthropic event=%s unexpected payload shape actual_keys=%v",
				n.callID, eventType, actualKeys)
		}
		return
	}
	log.Printf("[llm-stream] FRAME_1_ANOMALY: call=%s unexpected delta shape actual_keys=%v", n.callID, actualKeys)
}

func (n *StreamNormalizer) PartsHistogram() PartsHistogram {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.partsHistogram
}

func (n *StreamNormalizer) EventsHistogram() EventsHistogram {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.eventsHistogram
}
