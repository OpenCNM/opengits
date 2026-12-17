package transcription

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/opengits/worker-sidecar/internal/cognitive"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type fakePolishLlm struct {
	res      LlmTextResult
	err      error
	gotVars  map[string]any
	gotPurp  string
	callCnt  int
}

func (f *fakePolishLlm) Complete(_ context.Context, purpose string, variables map[string]any, _ *string) (LlmTextResult, error) {
	f.callCnt++
	f.gotPurp = purpose
	f.gotVars = variables
	if f.err != nil {
		return LlmTextResult{}, f.err
	}
	return f.res, nil
}

func TestFreezeAllFencedBlocks_LocksCodeMermaidAndWidgets(t *testing.T) {
	src := strings.Join([]string{
		"## 概述",
		"",
		"欢迎来到本章，让我们一起探索事件循环。",
		"",
		"```mermaid",
		"flowchart LR",
		"  A[Step] --> B[Ready]",
		"```",
		"",
		"### 核心函数",
		"",
		"```go // node.go#Propose (L1-L3)",
		"func (n *node) Propose() error {",
		"\treturn nil",
		"}",
		"```",
		"",
		"```state-stepper",
		`{"title":"状态流转","frames":[{"label":"step1","summary":"init","states":[{"name":"s","value":"1"}]}]}`,
		"```",
	}, "\n")

	masked, slots := FreezeAllFencedBlocks(src)
	require.Len(t, slots, 3)
	assert.Contains(t, masked, "[[__OG_CODE_SLOT_0__]]")
	assert.Contains(t, masked, "[[__OG_CODE_SLOT_1__]]")
	assert.Contains(t, masked, "[[__OG_CODE_SLOT_2__]]")
	assert.NotContains(t, masked, "flowchart LR")
	assert.NotContains(t, masked, "func (n *node) Propose")
	assert.NotContains(t, masked, `"state-stepper"`)

	rehydrated, missing := RehydrateFencedCodeSlots(masked, slots)
	assert.Empty(t, missing)
	assert.Equal(t, src, rehydrated)
}

func TestVerifyPolishStructure(t *testing.T) {
	base := strings.Join([]string{
		"## 第一节",
		"",
		"### 子标题 A",
		"",
		"这里有一段足够长的正文说明，解释核心机制与关键边界条件。",
		"",
		"### 子标题 B",
		"",
		"[[__OG_CODE_SLOT_0__]]",
		"",
		"> [!WARNING]",
		"> 不要跳过 Advance。",
		"",
		`<details data-layer="deep"><summary>细节</summary>内部实现。</details>`,
		"",
		"## 第二节",
		"",
		"参考 <CodeAnchor file=\"node.go\" symbol=\"Propose\" /> 实现。",
	}, "\n")

	tests := []struct {
		name      string
		polished  string
		wantDrift string
	}{
		{
			name:     "valid polish preserving structure passes",
			polished: strings.Replace(base, "这里有一段足够长的正文说明，解释核心机制与关键边界条件。", "直接说明核心机制与边界。", 1),
		},
		{
			name:      "dropped H2 heading rejected",
			polished:  strings.Replace(base, "## 第二节\n\n", "", 1),
			wantDrift: "h2_count_changed",
		},
		{
			name:      "wiped H3 subheadings rejected",
			polished:  strings.ReplaceAll(strings.ReplaceAll(base, "### 子标题 A\n\n", ""), "### 子标题 B\n\n", ""),
			wantDrift: "h3_dropped",
		},
		{
			name:      "dropped deep-dive block rejected",
			polished:  strings.Replace(base, `<details data-layer="deep"><summary>细节</summary>内部实现。</details>`, "", 1),
			wantDrift: "deep_dive_count_changed",
		},
		{
			name:      "dropped CodeAnchor rejected",
			polished:  strings.Replace(base, `<CodeAnchor file="node.go" symbol="Propose" />`, "Propose", 1),
			wantDrift: "code_anchor_dropped",
		},
		{
			name:      "dropped callout alert rejected",
			polished:  strings.Replace(base, "> [!WARNING]\n> 不要跳过 Advance。", "不要跳过 Advance。", 1),
			wantDrift: "callout_dropped",
		},
		{
			name:      "injected stray style tag rejected",
			polished:  base + "\n<style>/* no-op */</style>",
			wantDrift: "stray_style_tag_injected",
		},
		{
			name:      "injected stray code fence rejected",
			polished:  base + "\n```go\nfunc fake() {}\n```",
			wantDrift: "stray_fence_injected",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			drift := VerifyPolishStructure(base, tt.polished)
			if tt.wantDrift == "" {
				assert.Empty(t, drift)
			} else {
				assert.Contains(t, drift, tt.wantDrift)
			}
		})
	}
}

func TestRunChapterProsePolish(t *testing.T) {
	pass1Mdx := strings.Join([]string{
		"---",
		`summary: "拆解 Ready 批次与 Advance 回执循环。"`,
		"---",
		"",
		"## 驱动循环",
		"",
		"欢迎来到本章，让我们一起探索 Ready 驱动循环的架构哲学。",
		"",
		"```mermaid",
		"flowchart LR",
		"  A[Step] --> B[Ready]",
		"```",
		"",
		"### 入口函数",
		"",
		"值得注意的是，Propose 并非普通调用，而是消息封装。",
		"",
		"```go // node.go#Propose (L1-L3)",
		"func (n *node) Propose() error {",
		"\treturn nil",
		"}",
		"```",
	}, "\n")

	groundingIdx := cognitive.GroundingIndex{
		Paths: []string{"node.go"},
		SymbolsByFile: map[string][]cognitive.SymbolEntry{
			"node.go": {{Name: "Propose", Kind: "function", StartLine: 1, EndLine: 3}},
		},
		FileContents: map[string]string{
			"node.go": "func (n *node) Propose() error {\n\treturn nil\n}\n",
		},
	}

	tests := []struct {
		name         string
		llm          *fakePolishLlm
		wantState    string
		wantContains []string
		wantSameAsP1 bool
	}{
		{
			name: "applies polished prose while preserving frontmatter, mermaid, and code verbatim",
			llm: &fakePolishLlm{
				res: LlmTextResult{
					Text: strings.Join([]string{
						"===CONTENT_BEGIN===",
						"## 驱动循环",
						"",
						"宿主通过 Ready 批次消费内核输出，流程如下：",
						"",
						"[[__OG_CODE_SLOT_0__]]",
						"",
						"### 入口函数",
						"",
						"Propose 把提案打包成消息送进通道：",
						"",
						"[[__OG_CODE_SLOT_1__]]",
					}, "\n"),
					FinishReason: "stop",
				},
			},
			wantState: "applied",
			wantContains: []string{
				`summary: "拆解 Ready 批次与 Advance 回执循环。"`,
				"宿主通过 Ready 批次消费内核输出",
				"```mermaid\nflowchart LR\n  A[Step] --> B[Ready]\n```",
				"```go // node.go#Propose (L1-L3)\nfunc (n *node) Propose() error {\n\treturn nil\n}\n```",
			},
		},
		{
			name: "strips accidental json fence wrapper around frozen slot before rehydration",
			llm: &fakePolishLlm{
				res: LlmTextResult{
					Text: strings.Join([]string{
						"===CONTENT_BEGIN===",
						"## 驱动循环",
						"",
						"宿主通过 Ready 批次消费内核输出：",
						"",
						"```mermaid",
						"[[__OG_CODE_SLOT_0__]]",
						"```",
						"",
						"### 入口函数",
						"",
						"Propose 打包消息送进通道：",
						"",
						"```json",
						"[[__OG_CODE_SLOT_1__]]",
					}, "\n"),
					FinishReason: "stop",
				},
			},
			wantState: "applied",
			wantContains: []string{
				"```mermaid\nflowchart LR\n  A[Step] --> B[Ready]\n```",
				"```go // node.go#Propose (L1-L3)\nfunc (n *node) Propose() error {\n\treturn nil\n}\n```",
			},
		},
		{
			name: "falls back cleanly to Pass 1 when Pass 2 drops a locked slot",
			llm: &fakePolishLlm{
				res: LlmTextResult{
					Text:         "===CONTENT_BEGIN===\n## 驱动循环\n\n[[__OG_CODE_SLOT_0__]]\n\n### 入口函数\n\n正文。",
					FinishReason: "stop",
				},
			},
			wantState:    "fallback_slots",
			wantSameAsP1: true,
		},
		{
			name: "falls back cleanly to Pass 1 when Pass 2 drops a section heading",
			llm: &fakePolishLlm{
				res: LlmTextResult{
					Text:         "===CONTENT_BEGIN===\n## 驱动循环\n\n[[__OG_CODE_SLOT_0__]]\n\n[[__OG_CODE_SLOT_1__]]",
					FinishReason: "stop",
				},
			},
			wantState:    "fallback_structure",
			wantSameAsP1: true,
		},
		{
			name: "falls back cleanly to Pass 1 when Pass 2 introduces hallucinated file citation",
			llm: &fakePolishLlm{
				res: LlmTextResult{
					Text: strings.Join([]string{
						"===CONTENT_BEGIN===",
						"## 驱动循环",
						"",
						"参考 `ghost/nonexistent.go#FakeFn` 的实现。",
						"",
						"[[__OG_CODE_SLOT_0__]]",
						"",
						"### 入口函数",
						"",
						"Propose 打包消息。",
						"",
						"[[__OG_CODE_SLOT_1__]]",
					}, "\n"),
					FinishReason: "stop",
				},
			},
			wantState:    "fallback_grounding",
			wantSameAsP1: true,
		},
		{
			name: "falls back cleanly to Pass 1 on LLM transport error",
			llm: &fakePolishLlm{
				err: errors.New("upstream timeout"),
			},
			wantState:    "fallback_llm_err",
			wantSameAsP1: true,
		},
		{
			name: "falls back cleanly to Pass 1 when Pass 2 truncates",
			llm: &fakePolishLlm{
				res: LlmTextResult{
					Text:         "===CONTENT_BEGIN===\n## 驱动循环",
					FinishReason: "length",
				},
			},
			wantState:    "fallback_truncated",
			wantSameAsP1: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out, state := runChapterProsePolish(chapterProsePolishParams{
				Ctx:            context.Background(),
				Llm:            tt.llm,
				DocPath:        "chapters/01.mdx",
				ChapterTitle:   "第 1 章：驱动循环",
				TargetLang:     "zh",
				StylePreset:    "standard",
				StylePackID:    "official:engineer-notes@v1",
				Content:        pass1Mdx,
				GroundingIndex: groundingIdx,
			})
			assert.Equal(t, tt.wantState, state)
			assert.Equal(t, "chapter_prose_polish", tt.llm.gotPurp)
			if tt.wantSameAsP1 {
				assert.Equal(t, pass1Mdx, out)
			} else {
				for _, want := range tt.wantContains {
					assert.Contains(t, out, want)
				}
				assert.NotContains(t, out, "[[__OG_CODE_SLOT_")
				assert.NotContains(t, out, "```json\n```")
			}
		})
	}
}
