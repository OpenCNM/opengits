package search

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestTrimRowsKeepingEveryRepo(t *testing.T) {
	row := func(repo, id string) rawGlobalChunkRow {
		return rawGlobalChunkRow{RepositoryID: repo, ChunkID: id}
	}
	ids := func(rows []rawGlobalChunkRow) []string {
		out := make([]string, len(rows))
		for i, r := range rows {
			out[i] = r.ChunkID
		}
		return out
	}

	tests := []struct {
		name  string
		rows  []rawGlobalChunkRow
		limit int
		want  []string
	}{
		{
			name:  "under the limit every row survives in rank order",
			rows:  []rawGlobalChunkRow{row("a", "a1"), row("b", "b1"), row("a", "a2")},
			limit: 5,
			want:  []string{"a1", "b1", "a2"},
		},
		{
			name:  "a strong repository cannot crowd a weak one out",
			rows:  []rawGlobalChunkRow{row("a", "a1"), row("a", "a2"), row("a", "a3"), row("a", "a4"), row("b", "b1"), row("c", "c1")},
			limit: 4,
			want:  []string{"a1", "a2", "b1", "c1"},
		},
		{
			name:  "fewer slots than repositories keeps the highest-ranked ones",
			rows:  []rawGlobalChunkRow{row("a", "a1"), row("b", "b1"), row("c", "c1"), row("d", "d1")},
			limit: 2,
			want:  []string{"a1", "b1"},
		},
		{
			name:  "a limit of zero yields nothing",
			rows:  []rawGlobalChunkRow{row("a", "a1"), row("b", "b1")},
			limit: 0,
			want:  []string{},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, ids(trimRowsKeepingEveryRepo(tt.rows, tt.limit)))
		})
	}
}
