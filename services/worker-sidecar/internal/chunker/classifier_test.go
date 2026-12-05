package chunker

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestClassifyChunkWarningHeadings(t *testing.T) {
	tests := []struct {
		name          string
		content       string
		headingPath   string
		blueprintRole string
		want          string
	}{
		{
			name:        "breaking heading classifies as warning",
			content:     "In v2, the legacy session API was removed.",
			headingPath: "Upgrade Guide > Breaking Changes",
			want:        "warning",
		},
		{
			name:        "gotcha heading classifies as warning",
			content:     "Always await headers() in route handlers.",
			headingPath: "App Router > Common Gotchas",
			want:        "warning",
		},
		{
			name:        "pitfall heading classifies as warning",
			content:     "Avoid calling hooks conditionally.",
			headingPath: "Hooks > Pitfalls",
			want:        "warning",
		},
		{
			name:        "anti-pattern heading classifies as warning",
			content:     "Do not mutate state inside render.",
			headingPath: "State > Anti-Pattern",
			want:        "warning",
		},
		{
			name:        "chinese gotcha headings classify as warning",
			content:     "不要在循环中创建 goroutine 而不控制并发。",
			headingPath: "并发实践 > 常见踩坑与避坑",
			want:        "warning",
		},
		{
			name:        "chinese trap and anti-pattern headings classify as warning",
			content:     "全局单例会导致测试污染。",
			headingPath: "状态管理 > 陷阱与反模式",
			want:        "warning",
		},
		{
			name:        "chinese breaking change heading classifies as warning",
			content:     "默认端口从 3000 变更为 8080。",
			headingPath: "升级指南 > 破坏性变更",
			want:        "warning",
		},
		{
			name:          "warning heading overrides module blueprint role and api keyword",
			content:       "| Old | New |\n| --- | --- |\n| v1 | v2 |",
			headingPath:   "API > Breaking Changes",
			blueprintRole: "module_overview",
			want:          "warning",
		},
		{
			name:        "generic intro heading remains prose",
			content:     "Welcome to the project! Start by installing dependencies.",
			headingPath: "Docs > Getting Started",
			want:        "prose",
		},
		{
			name:        "architecture heading remains architecture_diagram",
			content:     "Component topology overview.",
			headingPath: "Docs > System Architecture",
			want:        "architecture_diagram",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ClassifyChunk(tt.content, tt.headingPath, tt.blueprintRole)
			assert.Equal(t, tt.want, got)
		})
	}
}
