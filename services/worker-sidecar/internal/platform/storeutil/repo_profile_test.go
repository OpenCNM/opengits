package storeutil

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestExtractRepositorySummaryWithOptions_ThematicAndLangParity(t *testing.T) {
	tests := []struct {
		name      string
		profile   []byte
		reviewLlm []byte
		opts      SummaryProjectionOptions
		want      string
	}{
		{
			name:      "thematic ed_fq_ prioritizes reviewLlm focusSummary over generic repo bio",
			profile:   []byte(`{"descriptionZh":"通用仓库介绍","descriptionEn":"Generic repo bio","transcriptionPrompt":"深入分析沙箱策略"}`),
			reviewLlm: []byte(`{"focusSummary":"围绕沙箱执行边界与审批流拆解"}`),
			opts:      SummaryProjectionOptions{Edition: "ed_fq_sandbox", ChapterTitles: []string{"Ch1", "Ch2"}},
			want:      "围绕沙箱执行边界与审批流拆解",
		},
		{
			name:      "thematic intentMode prioritizes profile focusSummary over descriptionZh and coreHighlight",
			profile:   []byte(`{"intentMode":"thematic_slice","focusSummary":"聚焦 Rollout 金丝雀控制器","descriptionZh":"通用 Argo 描述","transcriptionPrompt":"讲一下 Rollout"}`),
			reviewLlm: []byte(`{"coreHighlight":"Review highlight"}`),
			opts:      SummaryProjectionOptions{Edition: "ed_custom_1"},
			want:      "聚焦 Rollout 金丝雀控制器",
		},
		{
			name:      "thematic non-empty edition with transcriptionPrompt falls back to cleaned prompt before bio",
			profile:   []byte(`{"descriptionZh":"通用仓库简介","transcriptionPrompt":"  聚焦 MCP   协议栈与会话恢复  "}`),
			reviewLlm: nil,
			opts:      SummaryProjectionOptions{Edition: "ed_custom_mcp", ChapterTitles: []string{"握手", "工具路由"}},
			want:      "聚焦 MCP 协议栈与会话恢复",
		},
		{
			name:    "thematic prompt longer than cap truncates cleanly by runes",
			profile: []byte(`{"intentMode":"thematic_slice","transcriptionPrompt":"` + strings.Repeat("精", 170) + `"}`),
			opts:    SummaryProjectionOptions{Edition: "ed_fq_long"},
			want:    strings.Repeat("精", 160) + "...",
		},
		{
			name:    "thematic ed_fq_ without focus or prompt falls back to active outline chapter backbone ahead of bio",
			profile: []byte(`{"descriptionZh":"通用 GitHub 简介","descriptionEn":"Generic GitHub bio"}`),
			opts:    SummaryProjectionOptions{Edition: "ed_fq_exec", ChapterTitles: []string{"Session Loop", "Sandbox Policy", "Tool Dispatch", "Session Loop", "Recovery"}},
			want:    "Session Loop → Sandbox Policy → Tool Dispatch → Recovery",
		},
		{
			name:    "thematic falls back to targetLanguage-matched bio when outline and prompt are empty",
			profile: []byte(`{"intentMode":"thematic_slice","targetLanguage":"en-US","descriptionZh":"中文通用简介","descriptionEn":"English generic bio"}`),
			opts:    SummaryProjectionOptions{Edition: "ed_fq_fallback"},
			want:    "English generic bio",
		},
		{
			name:    "standard edition resolves targetLanguage from repoProfile when preferredLang omitted",
			profile: []byte(`{"targetLanguage":"en","descriptionZh":"中文简介","descriptionEn":"English summary from targetLanguage"}`),
			opts:    SummaryProjectionOptions{},
			want:    "English summary from targetLanguage",
		},
		{
			name:    "standard edition falls back to chapter backbone when descriptions and prompt missing",
			profile: []byte(`{}`),
			opts:    SummaryProjectionOptions{ChapterTitles: []string{"Intro", "Architecture"}},
			want:    "Intro → Architecture",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ExtractRepositorySummaryWithOptions(tt.profile, tt.reviewLlm, tt.opts)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestDeriveEditionLabel_GenericCustomDifferentiation(t *testing.T) {
	tests := []struct {
		name      string
		profile   []byte
		reviewLlm []byte
		wantBase  string
		wantWith  string
	}{
		{
			name:      "placeholder 自定义专题 ignored in base label and differentiated with focus and archetype",
			profile:   []byte(`{"editionLabel":"自定义专题","focusSummary":"聚焦沙箱执行与审批链路，覆盖内核隔离"}`),
			reviewLlm: []byte(`{"archetype":"CODE_DIVER"}`),
			wantBase:  "",
			wantWith:  "聚焦沙箱执行与审批链路 · 深度源码",
		},
		{
			name:      "placeholder 自定义专题 uses archetype when focusSummary missing",
			profile:   []byte(`{"editionLabel":"自定义专题"}`),
			reviewLlm: []byte(`{"archetype":"SYSTEM_ARCHITECT"}`),
			wantBase:  "",
			wantWith:  "自定义专题 · 宏观架构",
		},
		{
			name:      "explicit meaningful custom label preserved alongside archetype",
			profile:   []byte(`{"editionLabel":"沙箱精读版","focusSummary":"忽略的摘要"}`),
			reviewLlm: []byte(`{"archetype":"FOCUSED_CORE"}`),
			wantBase:  "沙箱精读版",
			wantWith:  "沙箱精读版 · 直击核心",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.wantBase, DeriveEditionLabelFromProfile(tt.profile))
			assert.Equal(t, tt.wantWith, DeriveEditionLabelWithReview(tt.profile, tt.reviewLlm))
		})
	}
}
