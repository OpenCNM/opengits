package search

import (
	"testing"

	"github.com/opengits/worker-sidecar/internal/ogis"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestExtractHybridTokensAndRelaxedTsQuery(t *testing.T) {
	tests := []struct {
		name            string
		query           string
		wantTokens      []string
		wantRelaxedHas  []string
		wantRelaxedNone bool
	}{
		{
			name:           "splits snake_case Rust identifier into searchable sub-words",
			query:          "handle_task_abort",
			wantTokens:     []string{"handle_task_abort", "handle", "task", "abort"},
			wantRelaxedHas: []string{"handle:*", "task:*", "abort:*", " | "},
		},
		{
			name:           "splits camelCase Go/TS identifier",
			query:          "TurnAbortReason",
			wantTokens:     []string{"TurnAbortReason", "Turn", "Abort", "Reason"},
			wantRelaxedHas: []string{"Turn:*", "Abort:*", "Reason:*", " | "},
		},
		{
			name:           "extracts 2-char CJK bigrams from unsegmented Chinese sentence",
			query:          "会话中止如何优雅退出",
			wantTokens:     []string{"会话", "中止", "优雅", "退出"},
			wantRelaxedHas: []string{"会话:*", "中止:*", " | "},
		},
		{
			name:           "handles mixed Chinese and English technical terms",
			query:          "Session 优雅中止",
			wantTokens:     []string{"Session", "优雅中止", "优雅", "中止"},
			wantRelaxedHas: []string{"Session:*", "优雅:*", "中止:*"},
		},
		{
			name:            "single short token produces no relaxed OR query",
			query:           "abort",
			wantTokens:      []string{"abort"},
			wantRelaxedNone: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ExtractHybridTokens(tt.query)
			for _, want := range tt.wantTokens {
				assert.Contains(t, got, want)
			}
			relaxed := BuildRelaxedTsQuery(tt.query)
			if tt.wantRelaxedNone {
				assert.Empty(t, relaxed)
			} else {
				require.NotEmpty(t, relaxed)
				for _, sub := range tt.wantRelaxedHas {
					assert.Contains(t, relaxed, sub)
				}
			}
		})
	}
}

func TestIsContentSearchableToken(t *testing.T) {
	tests := []struct {
		name string
		tok  string
		want bool
	}{
		{name: "2-char CJK term is searchable", tok: "鉴权", want: true},
		{name: "2-char CJK abort term is searchable", tok: "中止", want: true},
		{name: "1-char CJK term skipped", tok: "锁", want: false},
		{name: "2-char ASCII stop-like token skipped", tok: "in", want: false},
		{name: "3-char ASCII token searchable", tok: "jwt", want: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, isContentSearchableToken(tt.tok))
		})
	}
}

func TestRerankRepoChunkRows_StageWeightedRRF(t *testing.T) {
	highRank := 0.8
	lowRank := 0.5
	rows := []rawRepoChunkRow{
		{ChunkID: "stage3-lex", Path: "chapters/02.mdx", FtsRank: &lowRank, Stage: 3},
		{ChunkID: "stage1-strict", Path: "chapters/02.mdx", FtsRank: &highRank, Stage: 1},
		{ChunkID: "stage0-concept", Path: "chapters/01.mdx", FtsRank: &highRank, Stage: 0},
	}

	ranked := rerankRepoChunkRows(rows, ogis.DefaultTopologicalScorer)
	require.Len(t, ranked, 3)
	assert.Equal(t, "stage0-concept", ranked[0].ChunkID)
	assert.Equal(t, "stage1-strict", ranked[1].ChunkID)
	assert.Equal(t, "stage3-lex", ranked[2].ChunkID)
}

func TestCollectExpandedTermsAndBuildExpandedTsQuery(t *testing.T) {
	terms := collectExpandedTerms("graceful abort", []string{
		"会话中止与优雅退出",
		"TurnAbortReason",
		"graceful abort",
	}, 6)
	require.NotEmpty(t, terms)
	assert.Contains(t, terms, "TurnAbortReason")
	assert.NotContains(t, terms, "abort")

	tsq := BuildExpandedTsQuery(terms)
	assert.Contains(t, tsq, "TurnAbortReason:*")
	assert.Contains(t, tsq, " | ")
}
