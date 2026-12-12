package cognitive

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestArtifactPayloadRoundTrip(t *testing.T) {
	sample := &SemanticGraphArtifact{
		Version:     2,
		GeneratedAt: "2026-11-18T00:00:00Z",
		GitSha:      "abc1234",
		Nodes: []SemanticGraphArtifactNode{
			{Path: "src/main.go", Role: RoleEntryPoint, PageRank: 0.42},
		},
		EntryPoints: []string{"src/main.go"},
		SymbolsByFile: map[string][]SymbolEntry{
			"src/main.go": {
				{Name: "RunServer", Kind: "function", StartLine: 10, EndLine: 25, Exported: true, Importers: 3},
				{Name: "Config", Kind: "type", StartLine: 1, EndLine: 8, Exported: true},
			},
		},
		GoldenSymbols: []GoldenSymbol{
			{Name: "RunServer", Kind: "function", File: "src/main.go", Importers: 3},
		},
	}

	tests := []struct {
		name      string
		payloadFn func() ([]byte, int, error)
		wantErr   bool
	}{
		{
			name: "encode and decode gzipped v3 payload preserves symbols and nodes",
			payloadFn: func() ([]byte, int, error) {
				return EncodeArtifactPayload(sample)
			},
		},
		{
			name: "empty payload returns error",
			payloadFn: func() ([]byte, int, error) {
				return []byte{}, 0, nil
			},
			wantErr: true,
		},
		{
			name: "invalid format returns error",
			payloadFn: func() ([]byte, int, error) {
				return []byte("not-a-valid-graph"), 0, nil
			},
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			raw, symCount, err := tt.payloadFn()
			require.NoError(t, err)

			decoded, derr := DecodeArtifactPayload(raw)
			if tt.wantErr {
				require.Error(t, derr)
				return
			}

			require.NoError(t, derr)
			require.NotNil(t, decoded)
			assert.Equal(t, 2, symCount)
			assert.Equal(t, sample.GitSha, decoded.GitSha)
			assert.Equal(t, sample.EntryPoints, decoded.EntryPoints)
			assert.Len(t, decoded.SymbolsByFile["src/main.go"], 2)
			assert.Equal(t, "RunServer", decoded.SymbolsByFile["src/main.go"][0].Name)
			assert.Equal(t, 10, decoded.SymbolsByFile["src/main.go"][0].StartLine)
		})
	}
}

func TestMergeSymbolsIntoArtifact(t *testing.T) {
	existingBase := func() *SemanticGraphArtifact {
		return &SemanticGraphArtifact{
			Version: 2,
			GitSha:  "sha123",
			Nodes:   []SemanticGraphArtifactNode{{Path: "src/app.ts", Role: RoleEntryPoint, PageRank: 0.5}},
			SymbolsByFile: map[string][]SymbolEntry{
				"src/app.ts": {{Name: "startApp", Kind: "function", StartLine: 1, EndLine: 10, Exported: true}},
			},
		}
	}

	tests := []struct {
		name        string
		base        *SemanticGraphArtifact
		additions   map[string][]SymbolEntry
		wantChanged bool
		wantFiles   []string
	}{
		{
			name: "creates new artifact when base is nil",
			base: nil,
			additions: map[string][]SymbolEntry{
				"extensions/extra.ts": {{Name: "runHook", Kind: "function", StartLine: 3, EndLine: 9}},
			},
			wantChanged: true,
			wantFiles:   []string{"extensions/extra.ts"},
		},
		{
			name: "merges new file into existing artifact while preserving prior symbols",
			base: existingBase(),
			additions: map[string][]SymbolEntry{
				"extensions/deep/worker.ts": {{Name: "handleTask", Kind: "function", StartLine: 5, EndLine: 20}},
			},
			wantChanged: true,
			wantFiles:   []string{"src/app.ts", "extensions/deep/worker.ts"},
		},
		{
			name: "re-merging already populated file is idempotent no-op",
			base: existingBase(),
			additions: map[string][]SymbolEntry{
				"src/app.ts": {{Name: "other", Kind: "function", StartLine: 1, EndLine: 2}},
			},
			wantChanged: false,
			wantFiles:   []string{"src/app.ts"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			merged, changed := MergeSymbolsIntoArtifact(tt.base, "sha123", tt.additions)
			assert.Equal(t, tt.wantChanged, changed)
			require.NotNil(t, merged)
			for _, f := range tt.wantFiles {
				assert.NotEmpty(t, merged.SymbolsByFile[f], "expected symbols preserved/added for %s", f)
			}
			for _, node := range merged.Nodes {
				if node.Path == "src/app.ts" {
					assert.Equal(t, RoleEntryPoint, node.Role)
					assert.Equal(t, 0.5, node.PageRank)
				} else {
					assert.Empty(t, node.Role, "merged fallback node must not fabricate a graph role")
					assert.Zero(t, node.PageRank, "merged fallback node must not fabricate PageRank")
				}
			}
		})
	}
}

type fakeRow struct {
	payload []byte
	err     error
}

func (r fakeRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	if len(dest) == 1 {
		if ptr, ok := dest[0].(*[]byte); ok {
			*ptr = append([]byte(nil), r.payload...)
		}
	}
	return nil
}

type fakeRowQuerier struct {
	row      pgx.Row
	lastSQL  string
	lastArgs []any
}

func (f *fakeRowQuerier) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	f.lastSQL = sql
	f.lastArgs = args
	return f.row
}

func TestLoadLatestArtifact(t *testing.T) {
	sample := &SemanticGraphArtifact{
		Version: 2,
		GitSha:  "deadbeef",
		Nodes:   []SemanticGraphArtifactNode{{Path: "src/lib.rs", Role: RoleCoreContract, PageRank: 0.4}},
		SymbolsByFile: map[string][]SymbolEntry{
			"src/lib.rs": {{Name: "PolicyParser", Kind: "struct", StartLine: 1, EndLine: 5, Exported: true}},
		},
	}
	encodedPayload, _, err := EncodeArtifactPayload(sample)
	require.NoError(t, err)

	dbErr := errors.New("db timeout")

	tests := []struct {
		name      string
		run       func(t *testing.T) (*SemanticGraphArtifact, error, *fakeRowQuerier)
		wantOwner string
		wantRepo  string
		wantSha   string
		wantNil   bool
		wantErrIs error
	}{
		{
			name: "nil PgGraphStore returns nil without error",
			run: func(_ *testing.T) (*SemanticGraphArtifact, error, *fakeRowQuerier) {
				var s *PgGraphStore
				art, err := s.LoadLatestArtifact(context.Background(), "acme", "app")
				return art, err, nil
			},
			wantNil: true,
		},
		{
			name: "empty owner or repo short-circuits without querying",
			run: func(_ *testing.T) (*SemanticGraphArtifact, error, *fakeRowQuerier) {
				q := &fakeRowQuerier{row: fakeRow{payload: encodedPayload}}
				art, err := loadLatestArtifactWithQuerier(context.Background(), q, "  ", "app")
				return art, err, q
			},
			wantNil: true,
		},
		{
			name: "decodes latest artifact payload and normalizes owner/repo",
			run: func(_ *testing.T) (*SemanticGraphArtifact, error, *fakeRowQuerier) {
				q := &fakeRowQuerier{row: fakeRow{payload: encodedPayload}}
				art, err := loadLatestArtifactWithQuerier(context.Background(), q, "  MyOrg ", " MyRepo ")
				return art, err, q
			},
			wantOwner: "myorg",
			wantRepo:  "myrepo",
			wantSha:   "deadbeef",
		},
		{
			name: "pgx.ErrNoRows returns nil without error",
			run: func(_ *testing.T) (*SemanticGraphArtifact, error, *fakeRowQuerier) {
				q := &fakeRowQuerier{row: fakeRow{err: pgx.ErrNoRows}}
				art, err := loadLatestArtifactWithQuerier(context.Background(), q, "acme", "missing")
				return art, err, q
			},
			wantOwner: "acme",
			wantRepo:  "missing",
			wantNil:   true,
		},
		{
			name: "database error fails closed",
			run: func(_ *testing.T) (*SemanticGraphArtifact, error, *fakeRowQuerier) {
				q := &fakeRowQuerier{row: fakeRow{err: dbErr}}
				art, err := loadLatestArtifactWithQuerier(context.Background(), q, "acme", "app")
				return art, err, q
			},
			wantOwner: "acme",
			wantRepo:  "app",
			wantErrIs: dbErr,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			art, err, q := tt.run(t)
			if q != nil && tt.wantOwner != "" {
				assert.Contains(t, q.lastSQL, `FROM "RepoSemanticGraph"`)
				assert.Contains(t, q.lastSQL, `ORDER BY "updatedAt" DESC LIMIT 1`)
				assert.Equal(t, []any{tt.wantOwner, tt.wantRepo}, q.lastArgs)
			} else if q != nil {
				assert.Empty(t, q.lastSQL)
			}
			if tt.wantErrIs != nil {
				require.ErrorIs(t, err, tt.wantErrIs)
				assert.Nil(t, art)
				return
			}
			require.NoError(t, err)
			if tt.wantNil {
				assert.Nil(t, art)
				return
			}
			require.NotNil(t, art)
			assert.Equal(t, tt.wantSha, art.GitSha)
			require.Len(t, art.SymbolsByFile["src/lib.rs"], 1)
			assert.Equal(t, "PolicyParser", art.SymbolsByFile["src/lib.rs"][0].Name)
		})
	}
}

func TestExtractCuratedPathsFromProfiles_MultiEditionUnion(t *testing.T) {
	tests := []struct {
		name     string
		profiles [][]byte
		want     []string
	}{
		{
			name:     "empty profiles",
			profiles: nil,
			want:     nil,
		},
		{
			name: "unions clusters across editions, strips anchors, skips invalid JSON",
			profiles: [][]byte{
				[]byte(`{"codeClusters":[{"files":["./crates/core/src/lib.rs#Boot","crates/core/src/engine.rs"]}]}`),
				[]byte(`not-valid-json`),
				[]byte(`{"codeClusters":[{"files":["crates/core/src/engine.rs","crates/tui/src/app.rs#Render"]}]}`),
			},
			want: []string{
				"crates/core/src/lib.rs",
				"crates/core/src/engine.rs",
				"crates/tui/src/app.rs",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ExtractCuratedPathsFromProfiles(tt.profiles)
			assert.Equal(t, tt.want, got)
		})
	}
}
