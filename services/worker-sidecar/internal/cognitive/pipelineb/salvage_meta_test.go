package pipelineb

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/opengits/worker-sidecar/internal/cognitive"
	"github.com/opengits/worker-sidecar/internal/platform/client"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSalvageOutlineWithMeta(t *testing.T) {
	tests := []struct {
		name         string
		raw          string
		wantChapters int
		wantBrief    *cognitive.BookNarrativeBrief
	}{
		{
			name:         "cut inside a later chapter keeps the brief and every complete chapter",
			raw:          `{"bookBrief":` + testBookBriefJSON + `,"chapters":[{"name":"第 1 章: 入口","summary":"s","files":["src/a.c"],"phase":"入门"},{"name":"第 2 章: 校验","summary":"cut here`,
			wantChapters: 1,
			wantBrief:    testBookBrief(),
		},
		{
			name:         "cut inside the brief itself yields chapters without a brief",
			raw:          `{"chapters":[{"name":"第 1 章: 入口","summary":"s","files":["src/a.c"],"phase":"入门"}],"bookBrief":{"architectPersona":"安全审计讲述者","macroThesis":"cut here`,
			wantChapters: 1,
		},
		{
			name:         "braces inside the brief's prose never open or close a level",
			raw:          `{"bookBrief":{"architectPersona":"讲 { 构造 } 的讲述者","macroThesis":"以信任边界为线索通读"},"chapters":[{"name":"第 1 章: 入口","summary":"s","files":["src/a.c"],"phase":"入门"},{"name":"第 2 章: 校验","summary":"cut`,
			wantChapters: 1,
			wantBrief: &cognitive.BookNarrativeBrief{
				ArchitectPersona: "讲 { 构造 } 的讲述者",
				MacroThesis:      "以信任边界为线索通读",
			},
		},
		{
			name:         "bare array carries no brief",
			raw:          `[{"name":"第 1 章: 入口","summary":"s","files":["src/a.c"],"phase":"入门"},{"name":"第 2 章: 校验","summary":"cut`,
			wantChapters: 1,
		},
		{
			name:         "think block mentioning bookBrief does not hide the real brief",
			raw:          `<think>I should emit "bookBrief" first</think>{"bookBrief":` + testBookBriefJSON + `,"chapters":[{"name":"第 1 章: 入口","summary":"s","files":["src/a.c"],"phase":"入门"},{"name":"第 2 章: 校验","summary":"cut`,
			wantChapters: 1,
			wantBrief:    testBookBrief(),
		},
		{
			name:         "string value equal to bookBrief inside chapters does not mask trailing top-level bookBrief",
			raw:          `{"chapters":[{"name":"第 1 章: 入口","summary":"bookBrief","files":["bookBrief","src/a.c"],"phase":"入门"}],"bookBrief":` + testBookBriefJSON + `,"extra":"cut`,
			wantChapters: 1,
			wantBrief:    testBookBrief(),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			chapters, brief := SalvageOutlineWithMeta(tt.raw)
			require.Len(t, chapters, tt.wantChapters)
			assert.Equal(t, tt.wantBrief, brief)
		})
	}
}

func TestOutlineRepairPrompt(t *testing.T) {
	tests := []struct {
		name       string
		thematic   bool
		want       []string
		wantAbsent []string
	}{
		{
			name:     "thematic repair asks for the whole contract",
			thematic: true,
			want:     []string{"bookBrief", "chapterRole", "thesisRole", "chapters"},
		},
		{
			name:       "non-thematic repair uses the chapters object wrapper without brief",
			want:       []string{`"chapters"`, `"name"`, `"summary"`, `"files"`, `"phase"`},
			wantAbsent: []string{"bookBrief"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := outlineRepairPrompt(tt.thematic)
			for _, s := range tt.want {
				assert.Contains(t, got, s)
			}
			for _, s := range tt.wantAbsent {
				assert.NotContains(t, got, s)
			}
		})
	}
}

// cutThenResumeModel answers the first call with a token-limit cut and every later call in order.
type cutThenResumeModel struct {
	responses []string
	prompts   []string
}

func (c *cutThenResumeModel) Complete(_ context.Context, req ModelRequest) (string, error) {
	c.prompts = append(c.prompts, req.ContinuationPrompt)
	if len(c.prompts) > len(c.responses) {
		return "", errors.New("unexpected extra model call")
	}
	if len(c.prompts) == 1 {
		return c.responses[0], client.ErrStreamPartial
	}
	return c.responses[len(c.prompts)-1], nil
}

// The gateway refuses to bracket-close a cut response, so the cut prefix is the only carrier of the book-level
// contract: the salvage must keep it and the resumed chapters must arrive with their roles.
func TestRunWithIntent_CutResponseKeepsBriefAndResumesWithRoles(t *testing.T) {
	patterns := loadPatterns(t)
	m := &RepoMap{
		RepoName: "demo",
		Files: []FileMap{
			{Path: "main.go", LOC: 100, Exports: []string{"main"}},
			{Path: "runner.go", LOC: 200, Exports: []string{"Run"}},
		},
	}
	model := &cutThenResumeModel{responses: []string{
		`{"bookBrief":` + testBookBriefJSON + `,"chapters":[
			{"name":"第 1 章：入口","summary":"主入口","files":["main.go"],"phase":"入门","chapterRole":"opening_thesis","thesisRole":"立论"},
			{"name":"第 2 章：截断未完章","summary":"这里被切断`,
		`[{"name":"第 2 章：引擎执行","summary":"运行循环","files":["runner.go"],"phase":"实战","chapterRole":"closing_synthesis","thesisRole":"收束"}]`,
	}}

	res, err := RunWithIntent(context.Background(), m, model, patterns, "zh-CN", ResolveOutlineIntent("聚焦 main 入口与 runner 执行", ""))

	require.NoError(t, err)
	require.NotNil(t, res)
	assert.Equal(t, testBookBrief(), res.BookBrief)
	require.Len(t, res.Chapters, 2)
	assert.Equal(t, cognitive.ChapterRoleOpeningThesis, res.Chapters[0].ChapterRole)
	assert.Equal(t, "立论", res.Chapters[0].ThesisRole)
	assert.Equal(t, cognitive.ChapterRoleClosingSynthesis, res.Chapters[1].ChapterRole)
	assert.Equal(t, "收束", res.Chapters[1].ThesisRole)

	require.Len(t, model.prompts, 2, "salvage + one continuation; the repair prompt must never be reached")
	assert.Contains(t, model.prompts[1], "第 1 章：入口")
	assert.Contains(t, model.prompts[1], "chapterRole")
	assert.Contains(t, model.prompts[1], `{"chapters": [...]}`)
	assert.True(t, res.Diagnostics.TruncatedSalvaged)
	assert.False(t, res.Diagnostics.ContinuationFailed)
}

func TestRunWithIntent_ContinuationAndRepairRecoverBrief(t *testing.T) {
	patterns := loadPatterns(t)
	m := &RepoMap{
		RepoName: "demo",
		Files: []FileMap{
			{Path: "main.go", LOC: 100, Exports: []string{"main"}},
			{Path: "runner.go", LOC: 200, Exports: []string{"Run"}},
		},
	}

	t.Run("continuation recovers brief when cut prefix omitted it", func(t *testing.T) {
		model := &cutThenResumeModel{responses: []string{
			`{"chapters":[{"name":"第 1 章：入口","summary":"主入口","files":["main.go"],"phase":"入门"},{"name":"第 2 章：被截断","summary":"cut`,
			`{"bookBrief":` + testBookBriefJSON + `,"chapters":[{"name":"第 2 章：执行","summary":"运行","files":["runner.go"],"phase":"实战","chapterRole":"closing_synthesis","thesisRole":"收束"}]}`,
		}}
		res, err := RunWithIntent(context.Background(), m, model, patterns, "zh-CN", ResolveOutlineIntent("聚焦 main 入口", ""))
		require.NoError(t, err)
		assert.Equal(t, testBookBrief(), res.BookBrief)
		require.Len(t, res.Chapters, 2)
	})

	t.Run("truncated repair salvage keeps repBrief", func(t *testing.T) {
		model := &cutThenResumeModel{responses: []string{
			`{"chapters":[{"name":"无效章","summary":"无文件","files":[]}]}`,
			`{"bookBrief":` + testBookBriefJSON + `,"chapters":[{"name":"第 1 章：入口","summary":"主入口","files":["main.go"],"phase":"入门"},{"name":"第 2 章：截断","summary":"cut`,
		}}
		res, err := RunWithIntent(context.Background(), m, model, patterns, "zh-CN", ResolveOutlineIntent("聚焦 main 入口", ""))
		require.NoError(t, err)
		assert.Equal(t, testBookBrief(), res.BookBrief)
		require.Len(t, res.Chapters, 1)
	})
}

// A token-limit cut is a generation failure that a fresh sample can recover, so the planner must retry it like any
// other failed generation instead of failing the whole drill.
func TestIsRetryablePlanError(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{name: "token-limit cut", err: &client.LlmGatewayError{Code: client.ErrCodeOutputTruncated, Status: 502}, want: true},
		{
			name: "token-limit cut wrapped as a partial stream",
			err:  fmt.Errorf("%w: %w", client.ErrStreamPartial, &client.LlmGatewayError{Code: client.ErrCodeOutputTruncated, Status: 502}),
			want: true,
		},
		{name: "generation failed", err: &client.LlmGatewayError{Code: client.ErrCodeGenerationFailed, Status: 502}, want: true},
		{name: "auth errors are never retried", err: &client.LlmGatewayError{Code: client.ErrCodeUpstreamAuthError, Status: 401}, want: false},
		{name: "nil error", err: nil, want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, isRetryablePlanError(tt.err))
		})
	}
}
