package pipeline

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestEnsureQuotedMermaidLabels(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		contains string
	}{
		{
			name:     "函数调用带括号标签自动加引号",
			input:    "flowchart TD\n  A[Init(cfg, ctx)] --> B[Run()]",
			contains: `A["Init(cfg, ctx)"] --> B["Run()"]`,
		},
		{
			name:     "泛型尖括号自动加引号",
			input:    "flowchart TD\n  A[Map<string, int>] --> B[List<T>]",
			contains: `A["Map<string, int>"] --> B["List<T>"]`,
		},
		{
			name:     "冒号说明标签自动加引号",
			input:    "flowchart TD\n  A[Step 1: Parse AST] --> B[Step 2: Emit]",
			contains: `A["Step 1: Parse AST"] --> B["Step 2: Emit"]`,
		},
		{
			name:     "已有双引号包裹的保持不变（幂等性）",
			input:    `flowchart TD\n  A["Already (Quoted)"] --> B["Clean"]`,
			contains: `A["Already (Quoted)"] --> B["Clean"]`,
		},
		{
			name:     "subgraph 标题特殊字符加固",
			input:    "subgraph Core [Core Engine: Execution Loop]\n  A --> B\nend",
			contains: `subgraph Core ["Core Engine: Execution Loop"]`,
		},
		{
			name:     "连线标签特殊字符加固",
			input:    "A -->|calls: start()| B",
			contains: `A -->|" calls: start() "| B`,
		},
		{
			name:     "中文全角括号与符号规整",
			input:    "flowchart TD\n  A[解析（语法树）] --> B",
			contains: `A["解析(语法树)"] --> B`,
		},
		{
			name:     "带引号标签内含方括号 buf[] 不得提前截断或破坏转义",
			input:    "flowchart LR\n    M[\"一次 malloc 的整块内存<br/>(头部 + buf[])\"] --> B[\"裸字符缓冲 buf[]<br/>sds 指针永远指向这里\"]",
			contains: `M["一次 malloc 的整块内存<br/>(头部 + buf[])"] --> B["裸字符缓冲 buf[]<br/>sds 指针永远指向这里"]`,
		},
		{
			name:     "无引号标签内含嵌套方括号 buf[] 按深度配平后正确加引号",
			input:    "flowchart LR\n    M[头部 + buf[]] --> B[arr[0]]",
			contains: `M["头部 + buf[]"] --> B["arr[0]"]`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := EnsureQuotedMermaidLabels(tt.input)
			assert.Contains(t, got, tt.contains)
		})
	}
}

func TestHealMermaidSyntax_Layer1(t *testing.T) {
	t.Run("缺少图表头自动补齐 flowchart LR", func(t *testing.T) {
		input := "A --> B\nB --> C"
		healed, ok := HealMermaidSyntax(input)
		require.True(t, ok)
		assert.True(t, strings.HasPrefix(healed, "flowchart LR"))
		assert.Contains(t, healed, "A --> B")
	})

	t.Run("未闭合 subgraph 自动配平 end", func(t *testing.T) {
		input := "flowchart TD\n  subgraph Engine [Core: Runner]\n    A --> B"
		healed, ok := HealMermaidSyntax(input)
		require.True(t, ok)
		assert.Contains(t, healed, "end")
		assert.Contains(t, healed, `subgraph Engine ["Core: Runner"]`)
	})

	t.Run("剥离外壳代码围栏与思考块", func(t *testing.T) {
		input := "```mermaid\nflowchart LR\n  A[Init(x)] --> B[Run()]\n```"
		healed, ok := HealMermaidSyntax(input)
		require.True(t, ok)
		assert.NotContains(t, healed, "```")
		assert.Contains(t, healed, `A["Init(x)"]`)
	})

	t.Run("纯空文本返回 invalid", func(t *testing.T) {
		input := "   \n\n  "
		_, ok := HealMermaidSyntax(input)
		assert.False(t, ok)
	})

	t.Run("末尾悬空连线自动剔除", func(t *testing.T) {
		input := "flowchart TD\n  A --> B\n  C -->"
		healed, ok := HealMermaidSyntax(input)
		require.True(t, ok)
		assert.Contains(t, healed, "A --> B")
		assert.NotContains(t, healed, "C -->")
	})

	t.Run("乱码语法行正确判定为 invalid", func(t *testing.T) {
		input := "flowchart TD\n  ??? >>>"
		_, ok := HealMermaidSyntax(input)
		assert.False(t, ok)
	})

	t.Run("stateDiagram-v2 混用 flowchart 节点与竖线边标签自动归一为 flowchart TD", func(t *testing.T) {
		input := strings.Join([]string{
			"stateDiagram-v2",
			`    A["注入事件<br/>Step / Tick"] --> B["内核纯转移<br/>raft.Step"]`,
			`    B --> C{"差分检测<br/>HasReady"}`,
			`    C -->|"有输出"| D["组装批次<br/>readyWithoutAccept"]`,
			`    C -->|"无输出"| A`,
		}, "\n")
		healed, ok := HealMermaidSyntax(input)
		require.True(t, ok)
		assert.True(t, strings.HasPrefix(healed, "flowchart TD\n"), "got:\n%s", healed)
		assert.Contains(t, healed, `C -->|"有输出"| D["组装批次<br/>readyWithoutAccept"]`)
	})

	t.Run("stateDiagram-v2 带 direction LR 且纯 flowchart 体归一为 flowchart LR", func(t *testing.T) {
		input := "stateDiagram-v2\n    direction LR\n    A[\"输入\"] --> B[\"输出\"]"
		healed, ok := HealMermaidSyntax(input)
		require.True(t, ok)
		assert.True(t, strings.HasPrefix(healed, "flowchart LR\n"), "got:\n%s", healed)
		assert.NotContains(t, healed, "direction LR")
	})

	t.Run("合法 stateDiagram-v2 含函数冒号标签与 note 块保持原样", func(t *testing.T) {
		input := strings.Join([]string{
			"stateDiagram-v2",
			"    direction LR",
			"    [*] --> 输入注入",
			"    联合多数派分支 --> 决策输出: min(两半) / 合成判定",
			"    决策输出 --> [*]: 回流Ready推进commit",
			"    note right of 输入注入",
			"        零I/O、零协程、可重放",
			"    end note",
		}, "\n")
		healed, ok := HealMermaidSyntax(input)
		require.True(t, ok)
		assert.True(t, strings.HasPrefix(healed, "stateDiagram-v2\n"), "got:\n%s", healed)
	})

	t.Run("合法复合 stateDiagram-v2 含 state 块保持原样", func(t *testing.T) {
		input := "stateDiagram-v2\n    state Active {\n        Idle --> Running: start\n    }"
		healed, ok := HealMermaidSyntax(input)
		require.True(t, ok)
		assert.True(t, strings.HasPrefix(healed, "stateDiagram-v2\n"), "got:\n%s", healed)
	})

	t.Run("真混杂 [*] 与 flowchart 节点的坏 stateDiagram-v2 拒绝静默改头并判 invalid", func(t *testing.T) {
		input := "stateDiagram-v2\n    [*] --> A[\"Start\"]\n    A --> B{\"Check\"}"
		healed, ok := HealMermaidSyntax(input)
		assert.False(t, ok, "mixed stateDiagram + flowchart grammar must fail Layer 1 validation")
		assert.True(t, strings.HasPrefix(healed, "stateDiagram-v2\n"))
	})
}

type mockMermaidDoctorLlm struct {
	repairedCode string
	calledVars   map[string]any
}

func (m *mockMermaidDoctorLlm) Complete(_ context.Context, purpose string, vars map[string]any, _ *string) (LlmTextResult, error) {
	m.calledVars = vars
	if purpose != "mermaid_resilience" {
		return LlmTextResult{}, errors.New("unexpected purpose")
	}
	return LlmTextResult{Text: m.repairedCode}, nil
}

func TestRepairMermaidWithLlm_Layer2(t *testing.T) {
	broken := "flowchart TD\n  A -->>? ??? broken syntax"
	fixed := "```mermaid\nflowchart TD\n  A[\"Start\"] --> B[\"Done\"]\n```"

	mock := &mockMermaidDoctorLlm{repairedCode: fixed}
	healed, err := RepairMermaidWithLlm(context.Background(), mock, broken, nil)
	require.NoError(t, err)
	assert.Contains(t, healed, "flowchart TD")
	assert.Contains(t, healed, `A["Start"] --> B["Done"]`)
	assert.Equal(t, broken, mock.calledVars["rawMermaid"])
	assert.NotContains(t, mock.calledVars, "repoMap")
	assert.NotContains(t, mock.calledVars, "content")
}
