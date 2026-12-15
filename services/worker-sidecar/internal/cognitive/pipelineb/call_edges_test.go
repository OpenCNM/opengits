package pipelineb

import (
	"testing"

	"github.com/opengits/worker-sidecar/internal/rsg"
	"github.com/stretchr/testify/assert"
)

func TestResolveFileCallEdges_ImportAndQualifierGrounding(t *testing.T) {
	idx := newPipelineExportIndex(16)
	idx.recordFiles([]FileMap{
		{Path: "pkg/calc.go", Exports: []string{"ComputeScore"}},
		{Path: "codex-rs/common/src/iter.rs", Exports: []string{"collect", "map", "retain", "checked_add", "as_ref"}},
		{Path: "codex-rs/protocol/src/protocol.rs", Exports: []string{"parse_op"}},
		{Path: "src/utils/format.ts", Exports: []string{"formatLabel"}},
	})

	tests := []struct {
		name       string
		callerPath string
		ext        *rsg.FileAstExtraction
		wantSyms   []string
	}{
		{
			name:       "Go package selector grounded by import",
			callerPath: "cmd/main.go",
			ext: &rsg.FileAstExtraction{
				Imports: []rsg.ImportRecord{{Module: "demo/pkg"}},
				CallSites: []rsg.CallSite{
					{Name: "ComputeScore", Qualifier: "pkg", IsSelector: true},
				},
			},
			wantSyms: []string{"ComputeScore"},
		},
		{
			name:       "Rust stdlib-like method calls on receiver variables do not link to unrelated crate",
			callerPath: "codex-rs/tui/src/chat.rs",
			ext: &rsg.FileAstExtraction{
				Imports: []rsg.ImportRecord{
					{Module: "std::collections::HashMap"},
					{Module: "codex_protocol::protocol", Bindings: []string{"parse_op"}},
				},
				CallSites: []rsg.CallSite{
					{Name: "collect", Qualifier: "", IsSelector: true},
					{Name: "map", Qualifier: "items", IsSelector: true},
					{Name: "retain", Qualifier: "vec", IsSelector: true},
					{Name: "checked_add", Qualifier: "count", IsSelector: true},
					{Name: "as_ref", Qualifier: "opt", IsSelector: true},
					{Name: "parse_op", Qualifier: "protocol", IsSelector: true},
				},
			},
			wantSyms: []string{"parse_op"},
		},
		{
			name:       "TS relative import grounds bare call",
			callerPath: "src/app/page.ts",
			ext: &rsg.FileAstExtraction{
				Imports: []rsg.ImportRecord{{Module: "../utils/format", Bindings: []string{"formatLabel"}}},
				CallSites: []rsg.CallSite{
					{Name: "formatLabel", IsSelector: false},
				},
			},
			wantSyms: []string{"formatLabel"},
		},
		{
			name:       "Bare call without import or same directory is rejected",
			callerPath: "other/unrelated.ts",
			ext: &rsg.FileAstExtraction{
				CallSites: []rsg.CallSite{
					{Name: "formatLabel", IsSelector: false},
				},
			},
			wantSyms: nil,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			edges := idx.resolveFileCallEdges(tt.callerPath, tt.ext)
			var got []string
			for _, e := range edges {
				got = append(got, e.Symbol)
			}
			assert.Equal(t, tt.wantSyms, got)
		})
	}
}

func TestCallEdges_UbiquitousEntrypointsAndFullExportsImports(t *testing.T) {
	idx := newPipelineExportIndex(32)
	ubiquitous := []string{"New", "Init", "Run", "Handle", "Parse", "Render"}
	fileMaps := []FileMap{
		{Path: "pkg/alpha/alpha.go", Exports: append([]string(nil), ubiquitous...)},
		{Path: "pkg/beta/beta.go", Exports: append([]string(nil), ubiquitous...)},
		{Path: "pkg/gamma/gamma.ts", Exports: append([]string(nil), ubiquitous...)},
	}

	// Register 16 distinct exported target files (> MaxExportsPerFile=12 & > MaxImportsPerFile=8).
	var fullExports []rsg.SymbolEntry
	var fullImports []rsg.ImportRecord
	var fullCalls []rsg.CallSite
	var wantAllSyms []string
	for i := 0; i < 16; i++ {
		pkgDir := "mods/mod" + string(rune('a'+i))
		targetFile := pkgDir + "/api.go"
		symName := "Export" + string(rune('A'+i))
		fileMaps = append(fileMaps, FileMap{Path: targetFile, Exports: []string{symName}})

		fullExports = append(fullExports, rsg.SymbolEntry{Name: symName, Kind: "function", Exported: true})
		fullImports = append(fullImports, rsg.ImportRecord{
			Module:   "example.com/repo/" + pkgDir,
			Bindings: []string{symName},
		})
		fullCalls = append(fullCalls, rsg.CallSite{
			Name:       symName,
			Qualifier:  "mod" + string(rune('a'+i)),
			IsSelector: true,
		})
		wantAllSyms = append(wantAllSyms, symName)
	}
	idx.recordFiles(fileMaps)

	t.Run("populateFileAstMetadata_preserves_all_exports_and_imports_without_truncation", func(t *testing.T) {
		var fm FileMap
		populateFileAstMetadata(&fm, &rsg.FileAstExtraction{
			Symbols: fullExports,
			Imports: fullImports,
		})
		assert.Len(t, fm.Exports, 16)
		assert.Len(t, fm.Imports, 16)
		assert.Equal(t, "ExportA", fm.Exports[0])
		assert.Equal(t, "ExportP", fm.Exports[15])
		assert.Equal(t, "example.com/repo/mods/modp", fm.Imports[15])
	})

	tests := []struct {
		name       string
		callerPath string
		ext        *rsg.FileAstExtraction
		wantEdges  []ASTCallEdge
	}{
		{
			name:       "go_import_disambiguates_all_six_ubiquitous_entrypoints_to_alpha",
			callerPath: "app/main.go",
			ext: &rsg.FileAstExtraction{
				Imports: []rsg.ImportRecord{{Module: "example.com/repo/pkg/alpha"}},
				CallSites: []rsg.CallSite{
					{Name: "New", Qualifier: "alpha", IsSelector: true},
					{Name: "Init", Qualifier: "alpha", IsSelector: true},
					{Name: "Run", Qualifier: "alpha", IsSelector: true},
					{Name: "Handle", Qualifier: "alpha", IsSelector: true},
					{Name: "Parse", Qualifier: "alpha", IsSelector: true},
					{Name: "Render", Qualifier: "alpha", IsSelector: true},
				},
			},
			wantEdges: []ASTCallEdge{
				{Caller: "app/main.go", Callee: "pkg/alpha/alpha.go", Symbol: "New"},
				{Caller: "app/main.go", Callee: "pkg/alpha/alpha.go", Symbol: "Init"},
				{Caller: "app/main.go", Callee: "pkg/alpha/alpha.go", Symbol: "Run"},
				{Caller: "app/main.go", Callee: "pkg/alpha/alpha.go", Symbol: "Handle"},
				{Caller: "app/main.go", Callee: "pkg/alpha/alpha.go", Symbol: "Parse"},
				{Caller: "app/main.go", Callee: "pkg/alpha/alpha.go", Symbol: "Render"},
			},
		},
		{
			name:       "relative_ts_import_disambiguates_binding_and_rejects_unbound_ubiquitous_call",
			callerPath: "pkg/sub/consumer.ts",
			ext: &rsg.FileAstExtraction{
				Imports: []rsg.ImportRecord{
					{Module: "../gamma/gamma", Bindings: []string{"Parse", "Render"}},
				},
				CallSites: []rsg.CallSite{
					{Name: "Parse"},
					{Name: "Render"},
					{Name: "Run"},
				},
			},
			wantEdges: []ASTCallEdge{
				{Caller: "pkg/sub/consumer.ts", Callee: "pkg/gamma/gamma.ts", Symbol: "Parse"},
				{Caller: "pkg/sub/consumer.ts", Callee: "pkg/gamma/gamma.ts", Symbol: "Render"},
			},
		},
		{
			name:       "unimported_ubiquitous_symbols_do_not_create_false_edges",
			callerPath: "app/orphan.go",
			ext: &rsg.FileAstExtraction{
				CallSites: []rsg.CallSite{
					{Name: "New", Qualifier: "alpha", IsSelector: true},
					{Name: "Run"},
					{Name: "Handle"},
				},
			},
			wantEdges: nil,
		},
		{
			name:       "resolves_calls_past_legacy_12_export_and_8_import_limits",
			callerPath: "app/orchestrator.go",
			ext: &rsg.FileAstExtraction{
				Imports:   fullImports,
				CallSites: fullCalls,
			},
			wantEdges: func() []ASTCallEdge {
				var out []ASTCallEdge
				for i, sym := range wantAllSyms {
					out = append(out, ASTCallEdge{
						Caller: "app/orchestrator.go",
						Callee: "mods/mod" + string(rune('a'+i)) + "/api.go",
						Symbol: sym,
					})
				}
				return out
			}(),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			edges := idx.resolveFileCallEdges(tt.callerPath, tt.ext)
			assert.Equal(t, tt.wantEdges, edges)
		})
	}

	t.Run("bestImportGroundScore scores alias subpath without bare single-segment false boost", func(t *testing.T) {
		aliasScore := bestImportGroundScore(
			"apps/client/src/app/page.tsx",
			"apps/client/src/lib/api.ts",
			[]rsg.ImportRecord{{Module: "@/lib/api", Bindings: []string{"FetchUser"}}},
			"",
			"FetchUser",
		)
		assert.GreaterOrEqual(t, aliasScore, 650, "@/lib/api subpath should receive exact subpath boost over apps/client/src/lib/api.ts")

		bareSingleSeg := bestImportGroundScore(
			"apps/client/src/app/page.tsx",
			"apps/client/src/lib/api.ts",
			[]rsg.ImportRecord{{Module: "api", Bindings: []string{"FetchUser"}}},
			"",
			"FetchUser",
		)
		assert.Less(t, bareSingleSeg, 450, "bare single-segment module must not trigger subpath suffix boost")
	})
}
