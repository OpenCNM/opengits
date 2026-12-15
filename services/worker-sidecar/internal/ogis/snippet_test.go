package ogis

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestExtractContextSnippetNoQuery(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  string
	}{
		{
			name:  "剥离文档起始 frontmatter",
			input: "---\ntitle: T\n---\n\n正文内容开始",
			want:  "正文内容开始",
		},
		{
			name:  "整段 fenced 代码块清除",
			input: "前文\n```bash\nnpm install next\n```\n后文",
			want:  "前文 后文",
		},
		{
			name:  "行内代码与 HTML 注释清除",
			input: "使用 `next` 启动 <!-- note --> 服务",
			want:  "使用 启动 服务",
		},
		{
			name:  "图片清除、链接保留锚文本",
			input: "见 ![logo](https://x/l.png) 与 [文档](https://x/d)",
			want:  "见 与 文档",
		},
		{
			name:  "标题标记与粗斜体剥除（对齐 Node：前缀类吃掉开栏 ** 后剩单个 *）",
			input: "## **重要** 章节\n\n*强调* 与 __下划线__",
			want:  "重要* 章节 强调 与 下划线",
		},
		{
			name:  "超过 160 字符截断加省略号",
			input: "x" + strings.Repeat("a", 200),
			want:  "x" + strings.Repeat("a", 159) + "...",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, extractContextSnippetNoQuery(tt.input, 160))
		})
	}
}

func TestStripFencedBlocks(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  string
	}{
		{
			name:  "成对 ``` 围栏整块清除",
			input: "a\n```go\nfmt.Println(1)\n```\nb",
			want:  "a\n \nb",
		},
		{
			name:  "成对 ~~~ 围栏清除（缩进 ≤3 空格）",
			input: "a\n   ~~~\ncode\n   ~~~\nb",
			want:  "a\n \nb",
		},
		{
			name:  "未闭合围栏：整块保留原样（JS 非贪婪语义，残留反引号由标点剥除清理）",
			input: "a\n```\nunclosed",
			want:  "a\n```\nunclosed",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, StripFencedBlocks(tt.input))
		})
	}
}

func TestCleanMarkdownForSnippetFenceAwareCommentStripping(t *testing.T) {

	doc := "前文。\n\n```html\n<!-- 未闭合注释示例\n```\n\n中间正文必须保留。\n\n```html\n结束 -->\n```\n\n后文。"
	out := CleanMarkdownForSnippet(doc)
	assert.Contains(t, out, "前文")
	assert.Contains(t, out, "中间正文必须保留")
	assert.Contains(t, out, "后文")
}

func TestCleanMarkdownForSnippetUnclosedFencesNotMispaired(t *testing.T) {

	doc := "```js\nconst a = 1;\n\n中间正文必须保留。\n\n```python\nx = 2\n"
	out := CleanMarkdownForSnippet(doc)
	assert.Contains(t, out, "中间正文必须保留")
}

func TestIsGotchaChunk_FenceAware(t *testing.T) {
	tests := []struct {
		name        string
		title       string
		path        string
		heading     string
		headingPath string
		content     string
		want        bool
	}{
		{
			name:    "non-fenced [!WARNING] returns true",
			title:   "Guide",
			path:    "docs/session.md",
			heading: "Lifecycle",
			content: "Intro text.\n\n> [!WARNING]\n> Must close session before exit.",
			want:    true,
		},
		{
			name:    "non-fenced [!CAUTION] and :::warning return true",
			title:   "Guide",
			path:    "docs/run.md",
			heading: "Runner",
			content: ":::warning\nDeprecated option.\n:::",
			want:    true,
		},
		{
			name:    "[!WARNING] inside fenced code block returns false when metadata is non-gotcha",
			title:   "Markdown Guide",
			path:    "docs/markdown-alerts.md",
			heading: "Alert Syntax",
			content: "Write alerts using blockquote syntax:\n\n```markdown\n> [!WARNING]\n> Example inside code block.\n```\n\nEnd of section.",
			want:    false,
		},
		{
			name:    "[!WARNING] inside inline backticks returns false",
			title:   "Markdown Guide",
			path:    "docs/syntax.md",
			heading: "Inline Syntax",
			content: "Use `[!WARNING]` or `[!CAUTION]` markers in callouts.",
			want:    false,
		},
		{
			name:    "fenced example followed by real non-fenced [!CAUTION] returns true",
			title:   "Markdown Guide",
			path:    "docs/alerts.md",
			heading: "Notes",
			content: "```md\n> [!WARNING]\n> Demo\n```\n\n> [!CAUTION]\n> Never pass untrusted HTML.",
			want:    true,
		},
		{
			name:        "metadata headingPath gotcha signal returns true",
			title:       "Upgrade Guide",
			path:        "docs/upgrade.md",
			heading:     "Session",
			headingPath: "Upgrade Guide > Breaking Changes > Session",
			content:     "Session handles are now async.",
			want:        true,
		},
		{
			name:    "chinese gotcha heading inside body returns true",
			title:   "并发指南",
			path:    "docs/concurrency.md",
			heading: "总览",
			content: "概览说明。\n\n### 常见踩坑与反模式\n不要跨协程共享可变切片。",
			want:    true,
		},
		{
			name:    "word rapid does not match api or gotcha tokens",
			title:   "Rapid Start",
			path:    "docs/intro.md",
			heading: "Quick Start",
			content: "Start developing rapidly with zero config.",
			want:    false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, IsGotchaChunk(tt.title, tt.path, tt.heading, tt.headingPath, tt.content))
		})
	}
}

func TestExtractGotchaSnippet(t *testing.T) {
	tests := []struct {
		name          string
		content       string
		fallbackQuery string
		maxRunes      int
		wantContain   []string
		wantOmit      []string
		maxWantRunes  int
	}{
		{
			name: "centers on real [!WARNING] past long intro and ignores fenced [!WARNING]",
			content: "Intro about session pooling. " + strings.Repeat("session overview text ", 22) +
				"\n\n```markdown\n> [!WARNING]\n> Fake fenced example.\n```\n\n" +
				"> [!WARNING]\n> Never share SessionHandle across threads without a mutex lock; race corruption occurs.\n\n" +
				strings.Repeat("Trailing reference text ", 15),
			fallbackQuery: "session",
			maxRunes:      320,
			wantContain:   []string{"[!WARNING]", "Never share SessionHandle across threads without a mutex lock"},
			wantOmit:      []string{"Fake fenced example"},
			maxWantRunes:  330,
		},
		{
			name:          "centers on :::warning admonition",
			content:       strings.Repeat("General configuration details. ", 18) + "\n\n:::warning\nDeprecated flag v1 removed in v2.\n:::\n\n" + strings.Repeat("More context. ", 10),
			fallbackQuery: "configuration",
			maxRunes:      320,
			wantContain:   []string{":::warning", "Deprecated flag v1 removed in v2"},
			maxWantRunes:  330,
		},
		{
			name:          "falls back to fallbackQuery when gotcha signal is only in heading/path",
			content:       strings.Repeat("Preface text. ", 25) + "The router params API now returns a Promise instead of a plain object. " + strings.Repeat("Appendix text. ", 15),
			fallbackQuery: "router params",
			maxRunes:      320,
			wantContain:   []string{"router params API now returns a Promise"},
			maxWantRunes:  330,
		},
		{
			name:          "defaults maxRunes to ~320 when <= 0",
			content:       strings.Repeat("Intro ", 40) + "\n> [!CAUTION]\n> Watch out for deadlocks here.\n" + strings.Repeat("Tail ", 40),
			fallbackQuery: "intro",
			maxRunes:      0,
			wantContain:   []string{"[!CAUTION]", "Watch out for deadlocks here"},
			maxWantRunes:  330,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ExtractGotchaSnippet(tt.content, tt.fallbackQuery, tt.maxRunes)
			for _, w := range tt.wantContain {
				assert.Contains(t, got, w)
			}
			for _, nw := range tt.wantOmit {
				assert.NotContains(t, got, nw)
			}
			assert.LessOrEqual(t, len([]rune(got)), tt.maxWantRunes)
		})
	}
}
