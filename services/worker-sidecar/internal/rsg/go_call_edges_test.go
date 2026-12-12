package rsg

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/opengits/worker-sidecar/internal/archive"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGoImportBindingsAndCrossFileCallEdges(t *testing.T) {
	defs := DefaultLanguageDefinitions()

	t.Run("go.scm preserves empty Bindings for unaliased imports and captures explicit aliases", func(t *testing.T) {
		src := `package main

import (
	"fmt"
	_ "example.com/repo/sideeffect"
	ctxalias "example.com/repo/common/ctx"
)

func main() {
	fmt.Println("ok")
	ctxalias.WithValue()
}
`
		ast := defs.ExtractFileAst(src, "cmd/main.go")
		require.NotNil(t, ast)

		byMod := make(map[string][]string, len(ast.Imports))
		for _, imp := range ast.Imports {
			byMod[imp.Module] = imp.Bindings
		}
		assert.Empty(t, byMod["fmt"], "unaliased stdlib import must keep empty Bindings")
		assert.Empty(t, byMod["example.com/repo/sideeffect"], "blank import must keep empty Bindings")
		assert.Equal(t, []string{"ctxalias"}, byMod["example.com/repo/common/ctx"])
	})

	t.Run("cross-package, multi-file package, same-package, and alias resolution", func(t *testing.T) {
		files := []SourceFileInput{
			{
				Path:    "go.mod",
				Content: "module example.com/xray\n\ngo 1.24\n",
			},
			{
				Path: "app/commander/commander.go",
				Content: `package commander

import (
	"fmt"

	"example.com/xray/common/errors"
	c "example.com/xray/common/ctx"
	"example.com/xray/transport/internet"
)

type Server struct{}

func NewCommander() {
	fmt.Println("boot")
	_ = errors.New("boom")
	c.WithInbound()
	internet.ListenSystem()
	helperInSamePkg()
}
`,
			},
			{
				Path: "app/commander/outbound.go",
				Content: `package commander

import "example.com/xray/common/errors"

type Conn interface{ Close() }

func helperInSamePkg() {}

func HandleConn(conn Conn) {
	conn.Close()
	_ = errors.New("closed")
}
`,
			},
			{
				Path: "common/errors/errors.go",
				Content: `package errors

type Error struct{}

func (e *Error) Base() *Error { return e }

func New(msg string) *Error {
	doLog(msg)
	return &Error{}
}
`,
			},
			{
				Path: "common/errors/log.go",
				Content: `package errors

func doLog(msg string) {}
`,
			},
			{
				Path: "common/ctx/context.go",
				Content: `package ctx

func WithInbound() {}
`,
			},
			{
				Path: "transport/internet/internet.go",
				Content: `package internet

type Dialer interface{}
`,
			},
			{
				Path: "transport/internet/tcp_hub.go",
				Content: `package internet

func ListenSystem() {}
`,
			},
			{
				Path: "transport/internet/extra.go",
				Content: `package internet

type Dummy struct{}

func (d *Dummy) Close() {}
`,
			},
		}

		graph, err := defs.BuildSemanticGraph(files)
		require.NoError(t, err)
		require.NotNil(t, graph)

		hasEdge := func(callerFile, callerSym, calleeFile, calleeSym string) bool {
			for _, e := range graph.CallEdges {
				if e.CallerFile == callerFile && e.CallerSymbol == callerSym &&
					e.CalleeFile == calleeFile && e.CalleeSymbol == calleeSym {
					return true
				}
			}
			return false
		}

		assert.True(t, hasEdge("app/commander/commander.go", "NewCommander", "common/errors/errors.go", "New"))
		assert.True(t, hasEdge("app/commander/outbound.go", "HandleConn", "common/errors/errors.go", "New"))
		assert.True(t, hasEdge("app/commander/commander.go", "NewCommander", "common/ctx/context.go", "WithInbound"), "aliased import across pkg without ctx.go")
		assert.True(t, hasEdge("app/commander/commander.go", "NewCommander", "transport/internet/tcp_hub.go", "ListenSystem"), "non-primary file in imported package")
		assert.True(t, hasEdge("app/commander/commander.go", "NewCommander", "app/commander/outbound.go", "helperInSamePkg"), "same-package cross-file unqualified call")
		assert.True(t, hasEdge("common/errors/errors.go", "New", "common/errors/log.go", "doLog"), "same-package unexported helper call")
		assert.False(t, hasEdge("app/commander/outbound.go", "HandleConn", "transport/internet/extra.go", "Close"), "receiver Close() must not falsely link to unrelated pkg")

		var newSym *SymbolEntry
		for i := range graph.SymbolsByFile["common/errors/errors.go"] {
			s := &graph.SymbolsByFile["common/errors/errors.go"][i]
			if s.Name == "New" {
				newSym = s
				break
			}
		}
		require.NotNil(t, newSym)
		assert.GreaterOrEqual(t, newSym.Importers, 2, "errors.New should aggregate cross-file Go importers")
		assert.NotEmpty(t, graph.GoldenSymbols, "Go repo should populate GoldenSymbols")
	})

	t.Run("inferred module prefix works without go.mod (BuildRepoSemanticGraph path)", func(t *testing.T) {
		files := []SourceFileInput{
			{
				Path: "app/cmd/main.go",
				Content: `package main

import (
	"github.com/acme/proj/common/errors"
	"github.com/acme/proj/common/ctx"
)

func main() {
	errors.New()
	ctx.From()
}
`,
			},
			{
				Path:    "common/errors/errors.go",
				Content: "package errors\nfunc New() {}\n",
			},
			{
				Path:    "common/ctx/context.go",
				Content: "package ctx\nfunc From() {}\n",
			},
		}

		graph, err := defs.BuildSemanticGraph(files)
		require.NoError(t, err)

		var resolved []string
		for _, e := range graph.CallEdges {
			resolved = append(resolved, e.CalleeFile+"#"+e.CalleeSymbol)
		}
		assert.Contains(t, resolved, "common/errors/errors.go#New")
		assert.Contains(t, resolved, "common/ctx/context.go#From")
	})

	t.Run("AST qualifier resolves same-line multi-package calls, multiline selector, raw & dot imports without false edges", func(t *testing.T) {
		files := []SourceFileInput{
			{
				Path:    "go.mod",
				Content: "module example.com/app\n\ngo 1.24\n",
			},
			{
				Path: "cmd/main.go",
				Content: `package main

import (
	a "example.com/app/pkga"
	b ` + "`example.com/app/pkgb`" + `
	c "example.com/app/pkgc"
	. "example.com/app/dotpkg"
)

func wrap(x, y any) { _ = c.Unused }

func Run() {
	wrap(a.New(), b.New())
	a.
		From()
	DotHelper()
}
`,
			},
			{Path: "pkga/a.go", Content: "package pkga\nfunc New() int { return 1 }\nfunc From() {}\n"},
			{Path: "pkgb/b.go", Content: "package pkgb\nfunc New() int { return 2 }\n"},
			{Path: "pkgc/c.go", Content: "package pkgc\nvar Unused = 0\nfunc New() int { return 3 }\n"},
			{Path: "dotpkg/d.go", Content: "package dotpkg\nfunc DotHelper() {}\n"},
		}

		graph, err := defs.BuildSemanticGraph(files)
		require.NoError(t, err)

		var resolved []string
		for _, e := range graph.CallEdges {
			resolved = append(resolved, e.CallerSymbol+"->"+e.CalleeFile+"#"+e.CalleeSymbol)
		}
		assert.Contains(t, resolved, "Run->pkga/a.go#New")
		assert.Contains(t, resolved, "Run->pkgb/b.go#New")
		assert.Contains(t, resolved, "Run->pkga/a.go#From")
		assert.Contains(t, resolved, "Run->dotpkg/d.go#DotHelper")
		assert.NotContains(t, resolved, "Run->pkgc/c.go#New", "unused c.New must not be mislinked from same-line a.New()/b.New()")
	})
}

func TestGoCrossFileCallEdges_CachedXrayCore(t *testing.T) {
	storageDir := os.Getenv("OPENGITS_STORAGE_DIR")
	if storageDir == "" {
		t.Skip("OPENGITS_STORAGE_DIR not set; skipping cached xtls/xray-core verification")
	}
	xrayDir := filepath.Join(storageDir, "repos", "xtls", "xray-core")
	entries, err := os.ReadDir(xrayDir)
	if err != nil || len(entries) == 0 {
		t.Skip("cached xtls/xray-core archive not available")
	}
	repoRoot := filepath.Join(xrayDir, entries[0].Name())

	var files []SourceFileInput
	err = filepath.WalkDir(repoRoot, func(p string, d os.DirEntry, walkErr error) error {
		if walkErr != nil || d.IsDir() || !strings.HasSuffix(d.Name(), ".go") {
			return walkErr
		}
		rel, relErr := filepath.Rel(repoRoot, p)
		if relErr != nil {
			return relErr
		}
		raw, readErr := os.ReadFile(p)
		if readErr != nil {
			return readErr
		}
		files = append(files, SourceFileInput{
			Path:    filepath.ToSlash(rel),
			Content: string(raw),
		})
		return nil
	})
	require.NoError(t, err)
	require.NotEmpty(t, files)

	defs := DefaultLanguageDefinitions()
	graph, err := defs.BuildSemanticGraph(files)
	require.NoError(t, err)

	crossFile := 0
	for _, e := range graph.CallEdges {
		if e.CallerFile != e.CalleeFile {
			crossFile++
		}
	}
	assert.Greater(t, crossFile, 100, "xtls/xray-core should resolve substantial cross-file Go call edges")
	assert.NotEmpty(t, graph.GoldenSymbols, "xtls/xray-core should produce GoldenSymbols")
}

func TestGoModInclusionAndPackageEdgesBeforePageRank(t *testing.T) {
	t.Run("isBoundedConfigNode whitelists go.mod and nested tsconfig alongside Cargo.toml", func(t *testing.T) {
		tests := []struct {
			path string
			want bool
		}{
			{path: "go.mod", want: true},
			{path: "services/worker-sidecar/go.mod", want: true},
			{path: "Cargo.toml", want: true},
			{path: "crates/core/Cargo.toml", want: true},
			{path: "apps/client/tsconfig.json", want: true},
			{path: "composer.json", want: true},
			{path: "package-lock.json", want: false},
			{path: "cmd/main.go", want: false},
		}
		for _, tt := range tests {
			t.Run(tt.path, func(t *testing.T) {
				assert.Equal(t, tt.want, isBoundedConfigNode(tt.path))
			})
		}
	})

	writeGoRepo := func(t *testing.T, dir string) []GitNode {
		t.Helper()
		files := map[string]string{
			"go.mod": "module example.com/service\n\ngo 1.24\n",
			"cmd/server/main.go": `package main

import (
	"encoding/json"
	"net/http"

	"example.com/service/internal/auth"
	"example.com/service/internal/store"
)

func main() {
	_ = json.Marshal
	_ = http.MethodGet
	var _ store.Record
	auth.Authenticate()
}
`,
			"internal/auth/ctx.go": "package auth\n\nfunc Authenticate() {}\n",
			"internal/store/repo.go": "package store\n\ntype Record struct{ ID string }\n",
			"internal/http/http.go": "package http\n\nfunc UnusedHttp() {}\n",
			"internal/json/json.go": "package json\n\nfunc UnusedJson() {}\n",
		}
		var nodes []GitNode
		for rel, body := range files {
			full := filepath.Join(dir, filepath.FromSlash(rel))
			require.NoError(t, os.MkdirAll(filepath.Dir(full), 0o755))
			require.NoError(t, os.WriteFile(full, []byte(body), 0o644))
			nodes = append(nodes, GitNode{Path: rel, Type: "blob", Size: int64(len(body))})
		}
		return nodes
	}

	assertGoArtifact := func(t *testing.T, art *SemanticGraphArtifact) {
		t.Helper()
		require.NotNil(t, art)

		nodeByPath := make(map[string]SemanticGraphArtifactNode, len(art.Nodes))
		for _, n := range art.Nodes {
			nodeByPath[n.Path] = n
		}
		assert.NotContains(t, nodeByPath, "go.mod", "go.mod manifest must be parsed without polluting code nodes")

		edgePairs := make(map[string]bool, len(art.Edges))
		for _, e := range art.Edges {
			edgePairs[e.Source+"->"+e.Target] = true
		}
		assert.True(t, edgePairs["cmd/server/main.go->internal/auth/ctx.go"], "intra-repo package dir import without matching filename must produce file edge")
		assert.True(t, edgePairs["cmd/server/main.go->internal/store/repo.go"], "type-only intra-repo package import must produce representative file edge")
		assert.False(t, edgePairs["cmd/server/main.go->internal/http/http.go"], "stdlib net/http must never collide with internal/http/http.go")
		assert.False(t, edgePairs["cmd/server/main.go->internal/json/json.go"], "stdlib encoding/json must never collide with internal/json/json.go")

		authNode, ok := nodeByPath["internal/auth/ctx.go"]
		require.True(t, ok)
		storeNode, ok := nodeByPath["internal/store/repo.go"]
		require.True(t, ok)
		httpNode, ok := nodeByPath["internal/http/http.go"]
		require.True(t, ok)
		assert.Equal(t, 1, authNode.InDegree)
		assert.Equal(t, 1, storeNode.InDegree)
		assert.Equal(t, 0, httpNode.InDegree)
		assert.Greater(t, authNode.PageRank, httpNode.PageRank, "imported Go package file must outrank unreferenced http.go")
		assert.Greater(t, storeNode.PageRank, httpNode.PageRank, "type-imported Go package file must outrank unreferenced http.go")
	}

	t.Run("BuildRepoSemanticGraph includes go.mod from disk archive before Edges and PageRank", func(t *testing.T) {
		archiveRoot := t.TempDir()
		graphDir := t.TempDir()
		owner, repo, sha := "acme", "gosvc", "1111222233334444555566667777888899990000"
		nodes := writeGoRepo(t, archive.ArchiveDirFor(archiveRoot, owner, repo, sha))

		art, err := BuildRepoSemanticGraph(context.Background(), archiveRoot, graphDir, owner, repo, sha, DefaultLanguageDefinitions(), DefaultIngestPatterns(), nodes)
		require.NoError(t, err)
		assertGoArtifact(t, art)
	})

	t.Run("BuildRepoSemanticGraph includes go.mod from compact archive before Edges and PageRank", func(t *testing.T) {
		archiveRoot := t.TempDir()
		graphDir := t.TempDir()
		owner, repo, sha := "acme", "gosvc-compact", "aaaabbbbccccddddeeeeffff1111222233334444"
		nodes := writeGoRepo(t, archive.ArchiveDirFor(archiveRoot, owner, repo, sha))
		_, err := archive.CompactArchive(context.Background(), archiveRoot, owner, repo, sha)
		require.NoError(t, err)

		art, err := BuildRepoSemanticGraph(context.Background(), archiveRoot, graphDir, owner, repo, sha, DefaultLanguageDefinitions(), DefaultIngestPatterns(), nodes)
		require.NoError(t, err)
		assertGoArtifact(t, art)
	})
}
