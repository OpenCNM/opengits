package pipelineb

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/opengits/worker-sidecar/internal/cognitive"
	"github.com/opengits/worker-sidecar/internal/mdpat"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const testBookBriefJSON = `{"architectPersona":"安全审计讲述者","macroThesis":"以信任边界为线索通读","evaluationAxes":["攻击面","校验点"],"evidencePreference":"trust_boundaries","chapterLensProtocol":["入口","校验","落点"],"openingDirective":"先画信任边界","closingDirective":"收束为风险清单"}`

func testBookBrief() *cognitive.BookNarrativeBrief {
	return &cognitive.BookNarrativeBrief{
		ArchitectPersona:    "安全审计讲述者",
		MacroThesis:         "以信任边界为线索通读",
		EvaluationAxes:      []string{"攻击面", "校验点"},
		EvidencePreference:  "trust_boundaries",
		ChapterLensProtocol: []string{"入口", "校验", "落点"},
		OpeningDirective:    "先画信任边界",
		ClosingDirective:    "收束为风险清单",
	}
}

func TestParseOutlineWithMeta(t *testing.T) {
	longThesis := strings.Repeat("论", cognitive.MaxThesisRoleRunes+5)
	tests := []struct {
		name       string
		raw        string
		wantBrief  *cognitive.BookNarrativeBrief
		wantRole   string
		wantThesis string
	}{
		{
			name:      "top-level object carries brief and chapter roles",
			raw:       `{"bookBrief":` + testBookBriefJSON + `,"chapters":[{"name":"第 1 章: 入口","summary":"s","files":["src/a.c"],"phase":"入门","chapterRole":"opening_thesis","thesisRole":"立论"}]}`,
			wantBrief: testBookBrief(), wantRole: cognitive.ChapterRoleOpeningThesis, wantThesis: "立论",
		},
		{
			name:     "bare array carries no brief",
			raw:      `[{"name":"第 2 章: 校验","summary":"s","files":["src/b.c"],"phase":"进阶","chapterRole":"core_dissection"}]`,
			wantRole: cognitive.ChapterRoleCoreDissection,
		},
		{
			name:      "brief is read from the same nesting level as chapters",
			raw:       `{"data":{"bookBrief":` + testBookBriefJSON + `,"chapters":[{"name":"第 3 章: 落点","summary":"s","files":["src/c.c"],"phase":"实战","chapterRole":"closing_synthesis"}]}}`,
			wantBrief: testBookBrief(), wantRole: cognitive.ChapterRoleClosingSynthesis,
		},
		{
			name:       "free-form role is dropped and over-long thesis is clipped",
			raw:        `{"chapters":[{"name":"第 1 章: 入口","summary":"s","files":["src/a.c"],"phase":"入门","chapterRole":"made_up_role","thesisRole":"` + longThesis + `"}]}`,
			wantThesis: strings.Repeat("论", cognitive.MaxThesisRoleRunes),
		},
		{
			name: "brief without thesis or persona counts as absent",
			raw:  `{"bookBrief":{"evaluationAxes":["a","b"]},"chapters":[{"name":"第 1 章: 入口","summary":"s","files":["src/a.c"],"phase":"入门"}]}`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			chapters, brief, err := ParseOutlineWithMeta(tt.raw)
			require.NoError(t, err)
			require.Len(t, chapters, 1)
			assert.Equal(t, tt.wantRole, chapters[0].ChapterRole)
			assert.Equal(t, tt.wantThesis, chapters[0].ThesisRole)
			if tt.wantBrief == nil {
				assert.Nil(t, brief)
			} else {
				assert.Equal(t, tt.wantBrief, brief)
			}

			legacy, err := ParseOutlineJSON(tt.raw)
			require.NoError(t, err)
			assert.Equal(t, chapters, legacy)
		})
	}
}

func TestFormatPromptSpotlightMapLine(t *testing.T) {
	longDoc := strings.Repeat("说明", 40)
	f := FileMap{
		Path: "src/object.c", LOC: 1200, Hotness: 40,
		Types:   []string{"robj", "redisObject"},
		Exports: []string{"createObject"},
		Imports: []string{"server.h"},
		FileDoc: longDoc,
	}
	tests := []struct {
		name    string
		withDoc bool
	}{
		{name: "full line carries clipped header doc", withDoc: true},
		{name: "compact line keeps types and exports without doc", withDoc: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			line := formatPromptSpotlightMapLine(f, tt.withDoc)
			assert.True(t, strings.HasPrefix(line, "src/object.c | 1200 loc | hot 40 | "), line)
			assert.Contains(t, line, " | types:robj,redisObject")
			assert.Contains(t, line, " | exports:createObject")
			if !tt.withDoc {
				assert.NotContains(t, line, " | doc:")
				return
			}
			require.Contains(t, line, " | doc:")
			doc := strings.TrimSpace(strings.SplitN(line, " | doc:", 2)[1])
			assert.Equal(t, strings.Repeat("说明", 23)+"说…", doc)
			assert.LessOrEqual(t, len([]rune(doc)), spotlightDocMaxRunes)
		})
	}
}

func TestRenderSpotlightLines_DropsDocBeforeEvictingFiles(t *testing.T) {
	const fileCount = 12
	spotlight := make([]FileMap, 0, fileCount)
	for i := 0; i < fileCount; i++ {
		spotlight = append(spotlight, FileMap{
			Path: fmt.Sprintf("src/mod%02d.c", i), LOC: 300, FileDoc: strings.Repeat("文档", 24),
		})
	}

	t.Run("generous budget keeps every doc", func(t *testing.T) {
		got, added := renderSpotlightLines(spotlight, 1<<30)
		assert.Equal(t, fileCount, added)
		assert.Equal(t, fileCount, strings.Count(got, " | doc:"))
	})

	t.Run("tight budget keeps every file and upgrades docs with the leftover", func(t *testing.T) {
		headerTokens := mdpat.EstimateTokens(spotlightSectionHeader)
		compactTokens := mdpat.EstimateTokens(formatPromptSpotlightMapLine(spotlight[0], false))
		fullTokens := mdpat.EstimateTokens(formatPromptSpotlightMapLine(spotlight[0], true))
		require.Greater(t, fullTokens, compactTokens)
		// Room for the header, every compact line, and exactly one doc upgrade.
		budget := headerTokens + fileCount*compactTokens + (fullTokens - compactTokens)

		got, added := renderSpotlightLines(spotlight, budget)
		assert.Equal(t, fileCount, added)
		for _, f := range spotlight {
			assert.Contains(t, got, f.Path)
		}
		assert.Equal(t, 1, strings.Count(got, " | doc:"))
		assert.LessOrEqual(t, mdpat.EstimateTokens(got), budget)
	})

	t.Run("budget below every compact line evicts only the tail", func(t *testing.T) {
		headerTokens := mdpat.EstimateTokens(spotlightSectionHeader)
		compactTokens := mdpat.EstimateTokens(formatPromptSpotlightMapLine(spotlight[0], false))
		got, added := renderSpotlightLines(spotlight, headerTokens+4*compactTokens)
		assert.Equal(t, 4, added)
		assert.Contains(t, got, "src/mod03.c")
		assert.NotContains(t, got, "src/mod04.c")
	})
}

func TestRunDrill_SingleModeKeepsBriefOfReturnedChapters(t *testing.T) {
	patterns := loadPatterns(t)
	m := buildDrillRepo()
	planner := &fakePlanner{first: `{"curriculumMode":"single","bookBrief":{"architectPersona":"计划侧讲述者","macroThesis":"计划侧总论点"},"chapters":[
		{"moduleTitle":"模块 1: 起步","name":"第 1 章: 核心","summary":"s","targetPaths":["core"],"phase":"入门"},
		{"moduleTitle":"模块 1: 起步","name":"第 2 章: 网络","summary":"s","targetPaths":["net"],"phase":"进阶"},
		{"moduleTitle":"模块 1: 起步","name":"第 3 章: 工具","summary":"s","targetPaths":["util"],"phase":"实战"}
	]}`}
	model := fakeModel{resp: `{"bookBrief":` + testBookBriefJSON + `,"chapters":[
		{"name":"第 1 章: 核心","summary":"s","files":["core/a.go"],"phase":"入门","chapterRole":"opening_thesis","thesisRole":"立论"},
		{"name":"第 2 章: 网络","summary":"s","files":["net/x.go"],"phase":"进阶","chapterRole":"core_dissection"},
		{"name":"第 3 章: 工具","summary":"s","files":["util/u.go"],"phase":"实战","chapterRole":"closing_synthesis"}
	]}`}

	res, err := RunDrill(context.Background(), m, planner, model, patterns, "zh-CN", "", 0)
	require.NoError(t, err)
	require.Equal(t, "single", res.CurriculumMode)
	require.NotEmpty(t, res.Chapters)
	// The returned chapters come from outline_map_v1, so the brief must be the one that call produced.
	assert.Equal(t, testBookBrief(), res.BookBrief)
	assert.Equal(t, cognitive.ChapterRoleOpeningThesis, res.Chapters[0].ChapterRole)
	assert.Equal(t, "立论", res.Chapters[0].ThesisRole)
}

func TestRunDrill_ReplanWithoutBriefInheritsFirstPlanBrief(t *testing.T) {
	patterns := loadPatterns(t)
	m := buildDrillRepo()
	firstBrief := `{"architectPersona":"首位讲述者","macroThesis":"首轮总论点"}`
	planner := &fakePlanner{
		first: `{"bookBrief":` + firstBrief + `,"chapters":[{"name":"首发","summary":"s","targetPaths":["core"],"phase":"实战"}],"needRollup":["net"]}`,
		second: `{"curriculumMode":"matrix","chapters":[
			{"name":"修订后·核心","summary":"s","targetPaths":["core"],"phase":"实战"},
			{"name":"修订后·网络","summary":"s","targetPaths":["net"],"phase":"实战"},
			{"name":"修订后·工具","summary":"s","targetPaths":["util"],"phase":"实战"}
		]}`,
	}

	res, err := RunDrill(context.Background(), m, planner, subModel{}, patterns, "zh-CN", "", 0)
	require.NoError(t, err)
	require.True(t, res.Replanned)
	assert.Equal(t, &cognitive.BookNarrativeBrief{ArchitectPersona: "首位讲述者", MacroThesis: "首轮总论点"}, res.BookBrief)
}

func TestParseOutlineWithMeta_RootBriefWithNestedChaptersAndCaseInsensitiveRole(t *testing.T) {
	raw := `{"bookBrief":` + testBookBriefJSON + `,"curriculum":{"chapters":[{"name":"第 1 章","summary":"s","files":["a.go"],"phase":"入门","chapterRole":"OPENING_THESIS","thesisRole":"立论"}]}}`
	chapters, brief, err := ParseOutlineWithMeta(raw)
	require.NoError(t, err)
	require.Len(t, chapters, 1)
	assert.Equal(t, testBookBrief(), brief)
	assert.Equal(t, cognitive.ChapterRoleOpeningThesis, chapters[0].ChapterRole)

	// Empty bookBrief object in a replan must normalize to nil so it never overwrites a valid initial brief.
	p, err := parsePlan(`{"bookBrief":{},"chapters":[{"name":"c1","summary":"s","targetPaths":["core"],"phase":"入门","chapterRole":"CLOSING_SYNTHESIS"}]}`)
	require.NoError(t, err)
	assert.Nil(t, p.BookBrief)
	assert.Equal(t, cognitive.ChapterRoleClosingSynthesis, p.Chapters[0].ChapterRole)
}

func TestOpeningThesisCapAndCTestFiltering(t *testing.T) {
	t.Run("IsAuxiliaryPath recognizes C and C++ test files", func(t *testing.T) {
		assert.True(t, cognitive.IsAuxiliaryPath("modules/vector-sets/fastjson_test.c"))
		assert.True(t, cognitive.IsAuxiliaryPath("src/dict_test.cpp"))
		assert.False(t, cognitive.IsAuxiliaryPath("modules/vector-sets/fastjson.c"))
	})

	t.Run("resolveFocusTargets drops unit test files when production files are present", func(t *testing.T) {
		root := &RepoTreeNode{
			Name: "repo",
			Files: []FileMap{
				{Path: "modules/vector-sets/expr.c", LOC: 900},
				{Path: "modules/vector-sets/fastjson.c", LOC: 400},
				{Path: "modules/vector-sets/fastjson_test.c", LOC: 300},
			},
		}
		valid, _ := resolveFocusTargets(root, []string{
			"modules/vector-sets/expr.c",
			"modules/vector-sets/fastjson.c",
			"modules/vector-sets/fastjson_test.c",
		})
		assert.Equal(t, []string{"modules/vector-sets/expr.c", "modules/vector-sets/fastjson.c"}, valid)

		testOnly, _ := resolveFocusTargets(root, []string{"modules/vector-sets/fastjson_test.c"})
		assert.Equal(t, []string{"modules/vector-sets/fastjson_test.c"}, testOnly)
	})

	t.Run("partitionSubtreeForChapters keeps opening_thesis light (<= 3 files) in 3+ chapter books", func(t *testing.T) {
		var leaves []FileMap
		for i := 1; i <= 18; i++ {
			leaves = append(leaves, FileMap{Path: "src/f" + string(rune('a'+i-1)) + ".c", LOC: 300, Hotness: 20 - i})
		}
		claims := []PlanChapter{
			{Name: "第 1 章：全局开篇", Summary: "总览", ChapterRole: cognitive.ChapterRoleOpeningThesis},
			{Name: "第 2 章：核心拆解一", Summary: "拆解一", ChapterRole: cognitive.ChapterRoleCoreDissection},
			{Name: "第 3 章：核心拆解二", Summary: "拆解二", ChapterRole: cognitive.ChapterRoleClosingSynthesis},
		}
		parts := partitionSubtreeForChapters(leaves, claims, 12)
		require.Len(t, parts, 3)
		assert.LessOrEqual(t, len(parts[0].Files), 3, "opening_thesis must stay light-evidence")
		assert.Greater(t, len(parts[1].Files), 3, "core_dissection retains implementation budget")
	})
}
