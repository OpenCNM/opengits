package mdx

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMdxValidateGoldenParity(t *testing.T) {
	raw, err := os.ReadFile("../../testdata/mdx-validate.golden.json")
	require.NoError(t, err, "mdx-validate.golden.json missing")

	var fixture struct {
		GeneratedBy string `json:"generatedBy"`
		Cases       []struct {
			Name   string `json:"name"`
			Source string `json:"source"`
			Valid  bool   `json:"valid"`
		} `json:"cases"`
	}
	require.NoError(t, json.Unmarshal(raw, &fixture))
	require.NotEmpty(t, fixture.Cases)

	for _, tc := range fixture.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			valid, errMsg := ValidateDetailed(tc.Source)
			assert.Equal(t, tc.Valid, valid, "verdict mismatch: %s", tc.Name)
			if !tc.Valid {
				assert.NotEmpty(t, errMsg, "invalid case must carry repair hint error")
			}
		})
	}
}

func TestValidateDetailed(t *testing.T) {
	tests := []struct {
		name          string
		source        string
		wantValid     bool
		wantErrSubstr string
	}{
		{
			name:          "泛型碰撞给出修复提示",
			source:        "# T\n\nContainer<T> is generic.\n",
			wantValid:     false,
			wantErrSubstr: "generic type parameter collision",
		},
		{
			name:          "未闭合 JSX 标签点名标签与精确行号",
			source:        "# T\n\n<Card title=\"A\">\n  content\n",
			wantValid:     false,
			wantErrSubstr: "Expected a closing tag for `<Card>` in MDX (line 3)",
		},
		{
			name: "前一个未闭合 details 与后续闭合 details 共存时报告精确行号",
			source: strings.Join([]string{
				"# T",
				"",
				"<details>",
				"<summary>First</summary>",
				"",
				"Body 1 missing close.",
				"",
				"<details>",
				"<summary>Second</summary>",
				"",
				"Body 2 closed.",
				"</details>",
			}, "\n"),
			wantValid:     false,
			wantErrSubstr: "Expected a closing tag for `<details>` in MDX (line 3)",
		},
		{
			name: "frontmatter 之后未闭合标签行号包含 frontmatter 行偏移",
			source: strings.Join([]string{
				"---",
				"title: T",
				"---",
				"",
				"<Card title=\"B\">",
				"content",
			}, "\n"),
			wantValid:     false,
			wantErrSubstr: "Expected a closing tag for `<Card>` in MDX (line 5)",
		},
		{
			name: "跨行开标签未闭合报告开标签首行",
			source: strings.Join([]string{
				"# T",
				"",
				"<Card",
				"  title=\"Multi\"",
				">",
				"content",
			}, "\n"),
			wantValid:     false,
			wantErrSubstr: "Expected a closing tag for `<Card>` in MDX (line 3)",
		},
		{
			name:          "坏 JSX 属性表达式点名表达式",
			source:        "# T\n\n<Card title={1 + }>x</Card>\n",
			wantValid:     false,
			wantErrSubstr: "JSX attribute expression",
		},
		{
			name:          "超限源码显式拒绝",
			source:        string(make([]byte, MaxSourceBytes+1)),
			wantValid:     false,
			wantErrSubstr: "exceeds",
		},
		{
			name:      "干净文档零错误文案",
			source:    "# T\n\nplain\n",
			wantValid: true,
		},
		{
			name:          "未闭合 frontmatter 显式拒绝",
			source:        "---\ntitle: T\n\n# Doc\n",
			wantValid:     false,
			wantErrSubstr: "frontmatter",
		},
		{
			name:          "未闭合围栏代码块显式拒绝",
			source:        "# T\n\n```go\nfunc main() {}\n",
			wantValid:     false,
			wantErrSubstr: "fenced code block",
		},
		{
			name:          "未闭合花括号显式拒绝",
			source:        "# T\n\nexpr { a: 1\n",
			wantValid:     false,
			wantErrSubstr: "curly brace",
		},
		{
			name:          "孤立右花括号显式拒绝",
			source:        "# T\n\nvalue } here\n",
			wantValid:     false,
			wantErrSubstr: "curly brace",
		},
		{
			name:          "正文裸露对象花括号显式拒绝",
			source:        "# T\n\nConfig {key: val} here.\n",
			wantValid:     false,
			wantErrSubstr: "curly brace",
		},
		{
			name:      "多反引号行内代码包裹花括号通过",
			source:    "# T\n\nUse `` `nested` {brace} `` cleanly.\n",
			wantValid: true,
		},
		{
			name:      "缩进围栏代码块内含花括号通过",
			source:    "# T\n\n   ```ts\n   const o = { a: 1 };\n   ```\n",
			wantValid: true,
		},
		{
			name:      "合法 ESM import 语句通过",
			source:    "import { Chart } from 'charti'\n\n<Chart data={1} />\n",
			wantValid: true,
		},
		{
			name:      "合法 ESM export const 对象字面量通过",
			source:    "export const cfg = { a: 1 }\nexport default { ok: true }\n\n# Doc\n",
			wantValid: true,
		},
		{
			name:          "伪装 export 散文含花括号显式拒绝",
			source:        "# T\n\nexport config {key: val}\n",
			wantValid:     false,
			wantErrSubstr: "curly brace",
		},
		{
			name:          "伪装 import 散文含对象冒号显式拒绝",
			source:        "# T\n\nimport { key: val } from 'x'\n",
			wantValid:     false,
			wantErrSubstr: "curly brace",
		},
		{
			name:      "合法 JSX 复合表达式属性通过",
			source:    "# T\n\n<Card count={1 + 2} style={{ color: 'red' }}>ok</Card>\n",
			wantValid: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			valid, errMsg := ValidateDetailed(tt.source)
			assert.Equal(t, tt.wantValid, valid)
			if tt.wantErrSubstr != "" {
				assert.Contains(t, errMsg, tt.wantErrSubstr)
			} else {
				assert.Empty(t, errMsg)
			}
		})
	}
}

func TestIsValidJsExpression(t *testing.T) {
	tests := []struct {
		name  string
		expr  string
		valid bool
	}{
		{name: "算术表达式", expr: "1 + 2 * 3", valid: true},
		{name: "三元与比较", expr: "x > 5 ? `a` : 'b'", valid: true},
		{name: "对象字面量", expr: "{ a: 1, b: [2, 3] }", valid: true},
		{name: "函数调用链", expr: "items.filter(x => x.ok).length", valid: true},
		{name: "属性访问链", expr: "obj.prop.deep", valid: true},
		{name: "TS 类型断言", expr: "val as string", valid: true},
		{name: "后缀增量", expr: "count++", valid: true},
		{name: "一元负号", expr: "-1", valid: true},
		{name: "空表达式", expr: "   ", valid: false},
		{name: "悬挂二元操作符（LLM 截断）", expr: "1 + ", valid: false},
		{name: "悬挂属性点（LLM 截断）", expr: "obj.", valid: false},
		{name: "未闭合括号", expr: "fn(1, ", valid: false},
		{name: "值邻接两个标识符", expr: "a b", valid: false},
		{name: "未闭合字符串", expr: "'abc", valid: false},
		{name: "闭括号失配", expr: "(a]", valid: false},
		{name: "跨行相邻断言不再被整体吞掉后误判有效", expr: "a as string\nb as number", valid: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.valid, isValidJsExpression(tt.expr))
		})
	}
}
