package ingest

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestChapterPlanLadder_TableDriven(t *testing.T) {
	patterns := DefaultPatterns()
	require.NotNil(t, patterns)

	tests := []struct {
		name     string
		env      *IngestContext
		wantPlan bool
		wantErr  bool
	}{
		{
			name: "custom_outline_text_priority",
			env: &IngestContext{
				CodeRepo: false,
				CustomCats: []CustomOutlineCategory{
					{
						Title: "Introduction",
						Files: []CustomOutlineFile{{Path: "intro.md", ShortTitle: "Intro"}},
					},
				},
				ScopePrefix: "",
				DraftContent: DraftOutlineContent{
					Outline: []DraftOutlineChapter{
						{Title: "Draft Ch1", Files: []DraftOutlineFile{{Path: "draft.md"}}},
					},
				},
				Patterns:  patterns,
				TextNodes: []GitNode{{Path: "intro.md", Type: "blob"}},
			},
			wantPlan: true,
			wantErr:  false,
		},
		{
			name: "draft_outline_when_no_custom_outline",
			env: &IngestContext{
				CodeRepo:   false,
				CustomCats: nil,
				DraftContent: DraftOutlineContent{
					Outline: []DraftOutlineChapter{
						{Title: "Draft Ch1", Files: []DraftOutlineFile{{Path: "draft.md"}}},
					},
				},
				Patterns:  patterns,
				TextNodes: []GitNode{{Path: "draft.md", Type: "blob"}},
			},
			wantPlan: true,
			wantErr:  false,
		},
		{
			name: "ruletree_fallback_when_no_outlines_or_signals",
			env: &IngestContext{
				CodeRepo:     false,
				CustomCats:   nil,
				DraftContent: DraftOutlineContent{},
				Patterns:     patterns,
				TextNodes: []GitNode{
					{Path: "README.md", Type: "blob"},
					{Path: "guide.md", Type: "blob"},
				},
				Job: JobRow{Owner: "testowner", Repo: "testrepo"},
			},
			wantPlan: true,
			wantErr:  false,
		},
		{
			name: "empty_ruletree_fails_closed",
			env: &IngestContext{
				CodeRepo:     false,
				CustomCats:   nil,
				DraftContent: DraftOutlineContent{},
				Patterns:     patterns,
				TextNodes:    []GitNode{},
				Job:          JobRow{Owner: "testowner", Repo: "testrepo"},
			},
			wantPlan: false,
			wantErr:  true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ladder := DefaultChapterPlanLadder()
			plan, err := ladder.Evaluate(context.Background(), tt.env)
			if tt.wantErr {
				require.Error(t, err)
				assert.Nil(t, plan)
			} else {
				require.NoError(t, err)
				require.NotNil(t, plan)
				if tt.name == "custom_outline_text_priority" {
					assert.Equal(t, "Introduction", plan.Chapters[0].Title)
				} else if tt.name == "draft_outline_when_no_custom_outline" {
					assert.Equal(t, "Draft Ch1", plan.Chapters[0].Title)
				}
			}
		})
	}
}

func TestProjectSnapshotsInPhaseOrder_RenumberChapterTitles(t *testing.T) {
	snapshots := []ModuleSnapshot{
		{
			Title:         "第 4 章：网络通信与分发",
			Summary:       "网络分发核心",
			TeachingOrder: 4,
			ChapterNo:     4,
		},
		{
			Title:         "第 10 章：核心架构实现",
			Summary:       "核心架构",
			TeachingOrder: 10,
			ChapterNo:     10,
		},
	}

	sorted := projectSnapshotsInPhaseOrder(nil, snapshots)
	require.Len(t, sorted, 2)

	assert.Equal(t, 1, sorted[0].ChapterNo)
	assert.Equal(t, 1, sorted[0].TeachingOrder)
	assert.Equal(t, "第 1 章：网络通信与分发", sorted[0].Title)

	assert.Equal(t, 2, sorted[1].ChapterNo)
	assert.Equal(t, 2, sorted[1].TeachingOrder)
	assert.Equal(t, "第 2 章：核心架构实现", sorted[1].Title)
}

func TestAssembleTextPlan_PreservesPathAnchor(t *testing.T) {
	tests := []struct {
		name           string
		file           ChapterFile
		wantSourcePath string
	}{
		{
			name:           "joins separate path and anchor",
			file:           ChapterFile{Path: "docs/guide.md", Anchor: "setup", ShortTitle: "Setup"},
			wantSourcePath: "docs/guide.md#setup",
		},
		{
			name:           "preserves embedded path#anchor",
			file:           ChapterFile{Path: "docs/guide.md#advanced", ShortTitle: "Advanced"},
			wantSourcePath: "docs/guide.md#advanced",
		},
		{
			name:           "keeps plain path without anchor",
			file:           ChapterFile{Path: "docs/intro.md", ShortTitle: "Intro"},
			wantSourcePath: "docs/intro.md",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			plan := assembleTextPlan([]ChapterInput{{
				Title: "Ch 1",
				Files: []ChapterFile{tt.file},
			}}, nil, DraftOutlineContent{})
			require.Len(t, plan.Draft.Chapters, 1)
			require.Len(t, plan.Draft.Chapters[0].Nodes, 1)
			assert.Equal(t, tt.wantSourcePath, plan.Draft.Chapters[0].Nodes[0].SourcePath)
		})
	}
}

func TestChapterPlanLadder_FailClosedCustomOutline(t *testing.T) {
	patterns := DefaultPatterns()
	require.NotNil(t, patterns)

	tests := []struct {
		name            string
		env             *IngestContext
		wantErrContains []string
	}{
		{
			name: "code repo with all-invalid customOutline fails closed and never falls back to draftOutlineStep or RSG",
			env: &IngestContext{
				CodeRepo: true,
				CustomCats: []CustomOutlineCategory{{
					Name:  "Broken Code Ch",
					Files: []CustomOutlineFile{{Path: "src/ghost.go"}, {Path: "src/missing.go", Anchor: "Run"}},
				}},
				DraftContent: DraftOutlineContent{
					Outline: []DraftOutlineChapter{{
						Title: "Fallback Draft Ch",
						Files: []DraftOutlineFile{{Path: "src/real.go"}},
					}},
				},
				Nodes: []GitNode{
					{Path: "src/real.go", Type: "blob"},
				},
				Patterns: patterns,
				Job:      JobRow{Owner: "o", Repo: "r"},
			},
			wantErrContains: []string{"customOutline contains no valid paths", "src/ghost.go", "src/missing.go#Run"},
		},
		{
			name: "text repo with all-invalid customOutline fails closed against env.Nodes and never falls back to draftOutlineStep",
			env: &IngestContext{
				CodeRepo: false,
				CustomCats: []CustomOutlineCategory{{
					Name:  "Broken Text Ch",
					Files: []CustomOutlineFile{{Path: "docs/nonexistent.md"}},
				}},
				DraftContent: DraftOutlineContent{
					Outline: []DraftOutlineChapter{{
						Title: "Fallback Draft Ch",
						Files: []DraftOutlineFile{{Path: "docs/real.md"}},
					}},
				},
				Nodes: []GitNode{
					{Path: "docs/real.md", Type: "blob"},
				},
				TextNodes: []GitNode{
					{Path: "docs/real.md", Type: "blob"},
				},
				Patterns: patterns,
				Job:      JobRow{Owner: "o", Repo: "r"},
			},
			wantErrContains: []string{"customOutline contains no valid paths", "docs/nonexistent.md"},
		},
		{
			name: "text repo with out-of-scope customOutline fails closed against multi-prefix ScopePrefix",
			env: &IngestContext{
				CodeRepo:    false,
				ScopePrefix: "docs,guides",
				CustomCats: []CustomOutlineCategory{{
					Name:  "Out of Scope",
					Files: []CustomOutlineFile{{Path: "blog/post.md"}},
				}},
				Nodes: []GitNode{
					{Path: "blog/post.md", Type: "blob"},
					{Path: "docs/real.md", Type: "blob"},
				},
				Patterns: patterns,
				Job:      JobRow{Owner: "o", Repo: "r"},
			},
			wantErrContains: []string{"customOutline contains no valid paths", "blog/post.md"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ladder := DefaultChapterPlanLadder()
			plan, err := ladder.Evaluate(context.Background(), tt.env)
			require.Error(t, err)
			assert.Nil(t, plan)
			for _, substr := range tt.wantErrContains {
				assert.Contains(t, err.Error(), substr)
			}
		})
	}

	t.Run("draftOutlineStep skips CodeRepo=true even when DraftContent.Outline is populated", func(t *testing.T) {
		step := &draftOutlineStep{}
		plan, ok, err := step.Evaluate(context.Background(), &IngestContext{
			CodeRepo: true,
			DraftContent: DraftOutlineContent{
				Outline: []DraftOutlineChapter{{
					Title: "Text Outline",
					Files: []DraftOutlineFile{{Path: "src/main.go"}},
				}},
			},
		})
		require.NoError(t, err)
		assert.False(t, ok)
		assert.Nil(t, plan)
	})
}
