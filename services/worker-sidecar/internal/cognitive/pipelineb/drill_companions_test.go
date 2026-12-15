package pipelineb

import (
	"testing"

	"github.com/opengits/worker-sidecar/internal/cognitive"
	"github.com/stretchr/testify/assert"
)

func TestImportMatchesFile(t *testing.T) {
	tests := []struct {
		name     string
		imp      string
		importer string
		target   string
		count    map[string]int
		want     bool
	}{
		{
			name: "path-qualified specifier resolves by path suffix",
			imp:  "../include/foo.h", importer: "src/foo.c", target: "include/foo.h", want: true,
		},
		{
			name: "bare include co-located with its importer",
			imp:  `"sds.h"`, importer: "src/sds.c", target: "src/sds.h", want: true,
		},
		{
			name: "bare include unique in the tree resolves across directories",
			imp:  "config.h", importer: "src/main.c", target: "include/config.h",
			count: map[string]int{"config.h": 1}, want: true,
		},
		{
			name: "ambiguous bare include outside the importer's directory is rejected",
			imp:  "config.h", importer: "src/main.c", target: "deps/lib/config.h",
			count: map[string]int{"config.h": 2}, want: false,
		},
		{
			name: "ambiguous bare include still resolves when co-located",
			imp:  "config.h", importer: "deps/lib/async.c", target: "deps/lib/config.h",
			count: map[string]int{"config.h": 2}, want: true,
		},
		{
			name: "without a tree count only co-location is trusted",
			imp:  "config.h", importer: "src/main.c", target: "include/config.h", want: false,
		},
		{
			name: "extension-less bare specifier matches a package directory segment",
			imp:  "./utils", importer: "src/a.ts", target: "src/utils/index.ts", want: true,
		},
		{
			name: "extension-less bare specifier matches an extension-less file",
			imp:  "build", importer: "scripts/x.sh", target: "scripts/build", want: true,
		},
		{
			name: "generic package segment is not evidence",
			imp:  "./src", importer: "src/a.ts", target: "src/x/src/index.ts", want: false,
		},
		{
			name: "different stem never matches",
			imp:  "sds.h", importer: "src/sds.c", target: "src/other.h", want: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, importMatchesFile(tt.imp, tt.importer, tt.target, tt.count))
		})
	}
}

func TestConjugateHeaderImplPair(t *testing.T) {
	tests := []struct {
		name string
		p1   string
		p2   string
		want bool
	}{
		{name: "same-directory C pair", p1: "src/sds.c", p2: "src/sds.h", want: true},
		{name: "order does not matter", p1: "src/sds.h", p2: "src/sds.c", want: true},
		{name: "same stem in another tree is not a pair by itself", p1: "include/foo.h", p2: "src/foo.c", want: false},
		{name: "same-stem TypeScript declaration and module", p1: "src/types.d.ts", p2: "src/types.ts", want: true},
		{name: "a C header is never paired with a same-stem TypeScript module", p1: "src/types.h", p2: "src/types.ts", want: false},
		{name: "two headers are not a pair", p1: "src/a.h", p2: "src/a.hpp", want: false},
		{name: "different stems are not a pair", p1: "src/sds.c", p2: "src/zmalloc.h", want: false},
		{name: "empty path", p1: "", p2: "src/sds.c", want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, conjugateHeaderImplPair(tt.p1, tt.p2))
		})
	}
}

func TestExplicitPairPriority(t *testing.T) {
	tests := []struct {
		name     string
		uPath    string
		uImports []string
		pPath    string
		pImports []string
		wantPrio int
	}{
		{
			name:  "same-stem header in another tree proven by the implementation's include",
			uPath: "include/foo.h", pPath: "src/foo.c", pImports: []string{`"foo.h"`},
			wantPrio: conjugatePairCompanionPriority,
		},
		{
			name:  "same-stem pair proven by the header's include",
			uPath: "src/foo.c", uImports: []string{`"foo.h"`}, pPath: "include/foo.h",
			wantPrio: conjugatePairCompanionPriority,
		},
		{
			name:  "same stem in another tree without an edge stays a namesake",
			uPath: "include/foo.h", pPath: "src/foo.c",
			wantPrio: 0,
		},
		{
			name:  "outbound import with a different stem is an import edge",
			uPath: "include/util.h", pPath: "src/main.c", pImports: []string{`"util.h"`},
			wantPrio: importEdgeCompanionPriority,
		},
		{
			name:  "an inbound import alone is no declared relation of the primary",
			uPath: "src/caller.c", uImports: []string{`"server.h"`}, pPath: "include/server.h",
			wantPrio: 0,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := explicitPairPriority(tt.uPath, tt.uImports, tt.pImports, tt.pPath, map[string]int{"foo.h": 1, "util.h": 1})
			assert.Equal(t, tt.wantPrio, got)
		})
	}
}

// A primary's own header may live in a sibling top-level tree (include/ <-> src/). The declared pair must cross the
// directory-depth and subsystem gates, while unrelated files from that tree and ambiguous namesakes stay out.
func TestAttachSubtreeCompanions_ExplicitPairsCrossTopLevelTrees(t *testing.T) {
	tests := []struct {
		name        string
		thematic    bool
		wantFoo     []string
		wantMain    []string
		wantHandler []string
	}{
		{
			name:        "thematic slice mounts declared pairs only",
			thematic:    true,
			wantFoo:     []string{"include/foo.h"},
			wantMain:    []string{"include/util.h"},
			wantHandler: nil,
		},
		{
			name:        "full tour keeps its directory pass inside the subsystem besides the declared pairs",
			thematic:    false,
			wantFoo:     []string{"include/foo.h"},
			wantMain:    []string{"include/util.h"},
			wantHandler: []string{"src/bar.c"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			files := []FileMap{
				{Path: "include/foo.h", LOC: 200, Types: []string{"foo"}},
				{Path: "include/handler.h", LOC: 120},
				{Path: "include/util.h", LOC: 80},
				{Path: "deps/lib/config.h", LOC: 90},
				{Path: "include/config.h", LOC: 90},
				{Path: "src/foo.c", LOC: 900, Imports: []string{`"foo.h"`}},
				{Path: "src/bar.c", LOC: 700},
				{Path: "src/handler.c", LOC: 600},
				{Path: "src/main.c", LOC: 800, Imports: []string{`"util.h"`, `"config.h"`}},
			}
			m := &RepoMap{RepoName: "demo", Files: files}
			root := BuildRepoTree(files, "demo")
			subsystems := []SubsystemSpec{{Name: "include", Prefix: "include"}, {Name: "src", Prefix: "src"}}
			chapters := []cognitive.OutlineChapter{
				{Name: "foo", Files: []cognitive.ChapterFile{{Path: "src/foo.c"}}},
				{Name: "main", Files: []cognitive.ChapterFile{{Path: "src/main.c"}}},
				{Name: "handler", Files: []cognitive.ChapterFile{{Path: "src/handler.c"}}},
			}

			AttachSubtreeCompanionsWithMap(chapters, root, m, subsystems, tt.thematic)

			assert.Equal(t, tt.wantFoo, chapters[0].Files[0].CompanionFiles)
			assert.Equal(t, tt.wantMain, chapters[1].Files[0].CompanionFiles,
				"include/util.h is the only util.h in the tree; the two config.h namesakes are both refused")
			assert.Equal(t, tt.wantHandler, chapters[2].Files[0].CompanionFiles,
				"a same-stem header without an include edge is a namesake, and the directory pass stays in src/")
		})
	}
}

// Thematic budgets are consumed in candidate order: the hottest headers win the four slots regardless of size.
func TestAttachSubtreeCompanions_ThematicBudgetFollowsHotness(t *testing.T) {
	headers := []FileMap{
		{Path: "src/a.h", LOC: 5000, Hotness: 10},
		{Path: "src/b.h", LOC: 4000, Hotness: 20},
		{Path: "src/c.h", LOC: 3000, Hotness: 30},
		{Path: "src/d.h", LOC: 2000, Hotness: 40},
		{Path: "src/e.h", LOC: 1000, Hotness: 50},
	}
	files := append([]FileMap{{Path: "src/hub.c", LOC: 100, Imports: []string{`"a.h"`, `"b.h"`, `"c.h"`, `"d.h"`, `"e.h"`}}}, headers...)
	tests := []struct {
		name     string
		thematic bool
		want     []string
	}{
		{name: "thematic slice keeps the hottest four", thematic: true, want: []string{"src/b.h", "src/c.h", "src/d.h", "src/e.h"}},
		{name: "full tour has room for all of them", thematic: false, want: []string{"src/a.h", "src/b.h", "src/c.h", "src/d.h", "src/e.h"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			chapters := []cognitive.OutlineChapter{{Name: "hub", Files: []cognitive.ChapterFile{{Path: "src/hub.c"}}}}
			AttachSubtreeCompanionsWithMap(chapters, BuildRepoTree(files, "demo"), &RepoMap{RepoName: "demo", Files: files}, nil, tt.thematic)
			assert.Equal(t, tt.want, chapters[0].Files[0].CompanionFiles)
		})
	}
}

func TestBuildSubtreeCallNeighbors(t *testing.T) {
	pool := []FileMap{
		{Path: "src/main.c", Imports: []string{`"sds.h"`, `"config.h"`, `"../lib/util.h"`}},
		{Path: "src/sds.h"},
		{Path: "deps/a/config.h"},
		{Path: "deps/b/config.h"},
		{Path: "lib/util.h"},
	}

	adj := buildSubtreeCallNeighbors(pool, nil)

	assert.True(t, adj["src/main.c"]["src/sds.h"], "a co-located header joins its importer")
	assert.True(t, adj["src/main.c"]["lib/util.h"], "a path-qualified include resolves by path suffix")
	assert.False(t, adj["src/main.c"]["deps/a/config.h"], "ambiguous namesakes never join a foreign importer")
	assert.False(t, adj["deps/a/config.h"]["deps/b/config.h"])
}
