package pipelineb

import (
	"fmt"
	"testing"

	"github.com/opengits/worker-sidecar/internal/platform/client"
	"github.com/stretchr/testify/assert"
)

func walked(rel string) walkedFile {
	return walkedFile{rel: rel, size: 2048}
}

func walkedPaths(files []walkedFile) []string {
	out := make([]string, 0, len(files))
	for _, f := range files {
		out = append(out, f.rel)
	}
	return out
}

func entryPaths(entries []client.GitTreeEntry) []string {
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		out = append(out, e.Path)
	}
	return out
}

func TestSpreadSelect(t *testing.T) {
	patterns := loadPatterns(t)
	firstParty := []walkedFile{walked("src/a.c"), walked("src/b.c"), walked("lib/a.c"), walked("lib/b.c")}
	vendored := make([]walkedFile, 0, 40)
	for i := 0; i < 20; i++ {
		vendored = append(vendored, walked(fmt.Sprintf("deps/libx/f%02d.c", i)), walked(fmt.Sprintf("deps/liby/g%02d.c", i)))
	}
	tests := []struct {
		name  string
		files []walkedFile
		cap   int
		want  []string
	}{
		{
			name:  "first-party buckets fill the cap before vendored ones",
			files: append(append([]walkedFile{}, vendored...), firstParty...),
			cap:   4,
			want:  []string{"src/a.c", "lib/a.c", "src/b.c", "lib/b.c"},
		},
		{
			name:  "vendored trees receive only the quota first-party leaves",
			files: append(append([]walkedFile{}, vendored...), firstParty...),
			cap:   6,
			want:  []string{"src/a.c", "lib/a.c", "src/b.c", "lib/b.c", "deps/libx/f00.c", "deps/liby/g00.c"},
		},
		{
			name:  "root-level docs keep their priority",
			files: []walkedFile{walked("src/a.c"), walked("deps/libx/f00.c"), walked("README.md")},
			cap:   2,
			want:  []string{"README.md", "src/a.c"},
		},
		{
			name:  "without vendored files the round-robin is unchanged",
			files: firstParty,
			cap:   4,
			want:  []string{"src/a.c", "lib/a.c", "src/b.c", "lib/b.c"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, walkedPaths(spreadSelect(tt.files, tt.cap, patterns)))
		})
	}
}

// Sampler-picked core files are intent-driven: a vendored path the user explicitly asked about must not be pushed
// behind unrelated first-party files.
func TestSpreadSelectTreeEntries_SamplerPickedCoreFileStaysFirstTier(t *testing.T) {
	patterns := loadPatterns(t)
	entry := func(p string) client.GitTreeEntry {
		return client.GitTreeEntry{Path: p, Type: "blob", Size: 2048}
	}
	entries := []client.GitTreeEntry{
		entry("deps/hiredis/async.c"), entry("deps/hiredis/sockcompat.c"),
		entry("src/a.c"), entry("src/b.c"), entry("src/c.c"),
	}

	got := spreadSelectTreeEntries(entries, map[string]string{"deps/hiredis/async.c": "content"}, 3, patterns)

	assert.Equal(t, []string{"deps/hiredis/async.c", "src/a.c", "src/b.c"}, entryPaths(got))
}

func TestSpreadSelect_ThreeTierAndFirstPartyExternalNames(t *testing.T) {
	patterns := loadPatterns(t)
	files := []walkedFile{
		walked("src/a.go"),
		walked("internal/deps/graph.go"),
		walked("src/external/client.go"),
		walked("third_party/engine/core.c"),
		walked("tests/a_test.go"),
		walked("tests/b_test.go"),
	}

	got := walkedPaths(spreadSelect(files, 4, patterns))
	assert.Contains(t, got, "src/a.go")
	assert.Contains(t, got, "internal/deps/graph.go", "nested first-party internal/deps/ must stay in Tier 0")
	assert.Contains(t, got, "src/external/client.go", "nested first-party src/external/ must stay in Tier 0")
	assert.Contains(t, got, "third_party/engine/core.c", "vendored production code (Tier 1) must outrank tests (Tier 2)")
	assert.NotContains(t, got, "tests/a_test.go")
}
