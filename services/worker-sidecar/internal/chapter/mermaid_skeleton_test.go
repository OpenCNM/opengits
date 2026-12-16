package chapter

import (
	"strings"
	"testing"

	"github.com/opengits/worker-sidecar/internal/cognitive"
	"github.com/stretchr/testify/assert"
)

func TestBuildModuleArchitectureMermaidSkeleton_CallFlow(t *testing.T) {
	cog := &cognitive.ModuleCognition{
		Phase:      cognitive.PhasePipeline,
		PhaseOrder: 2,
		Rationale:  "Core scheduling engine",
		CallFlow: []cognitive.ModuleCallStep{
			{Caller: "InitScheduler", Callee: "LoadConfig"},
			{Caller: "LoadConfig", Callee: "ValidateSchema"},
		},
		UpstreamModules:   []string{"ConfigStore"},
		DownstreamModules: []string{"WorkerPool"},
	}

	skeleton := BuildModuleArchitectureMermaidSkeleton(
		"Scheduler Core",
		cog,
		nil,
		SkeletonOptions{MaxCallSteps: 5, IncludeExternal: true},
	)

	assert.Contains(t, skeleton, "```mermaid\nflowchart TD\n")
	assert.Contains(t, skeleton, `subgraph ChapterMod["Scheduler Core"]`)
	assert.Contains(t, skeleton, `fn1["InitScheduler()"]`)
	assert.Contains(t, skeleton, `fn2["LoadConfig()"]`)
	assert.Contains(t, skeleton, `fn1 --> fn2`)
	assert.Contains(t, skeleton, `fn3["ValidateSchema()"]`)
	assert.Contains(t, skeleton, `fn2 --> fn3`)
	assert.Contains(t, skeleton, `up1(["Prerequisite: ConfigStore"]) --> fn1`)
	assert.Contains(t, skeleton, `fn3 --> down1(["Dependent: WorkerPool"])`)
	assert.True(t, skeleton[len(skeleton)-3:] == "```")
}

func TestBuildModuleArchitectureMermaidSkeleton_GoldenSymbolsFallback(t *testing.T) {
	golden := []cognitive.ModuleGoldenSymbol{
		{Name: "Store", Kind: "type", File: "store.go"},
		{Name: "NewStore", Kind: "function", File: "store.go"},
	}

	skeleton := BuildModuleArchitectureMermaidSkeleton(
		"Storage Layer",
		nil,
		golden,
		SkeletonOptions{MaxCallSteps: 5, IncludeExternal: false},
	)

	assert.Contains(t, skeleton, "```mermaid\nflowchart TD\n")
	assert.Contains(t, skeleton, `subgraph ChapterMod["Storage Layer"]`)
	assert.Contains(t, skeleton, `fn1["Store (type)"]`)
	assert.Contains(t, skeleton, `fn2["NewStore (function)"]`)
	assert.Contains(t, skeleton, `fn1 -.-> fn2`)
	assert.NotContains(t, skeleton, "Prerequisite:")
}

func TestBuildModuleArchitectureMermaidSkeleton_EmptyFallback(t *testing.T) {
	skeletonEmpty := BuildModuleArchitectureMermaidSkeleton(
		`Weird "Quotes" Title`,
		nil,
		nil,
		SkeletonOptions{MaxCallSteps: 5, IncludeExternal: false},
	)
	assert.Empty(t, skeletonEmpty)

	cogWithBoundary := &cognitive.ModuleCognition{
		UpstreamModules: []string{"AuthService"},
	}
	skeletonBoundary := BuildModuleArchitectureMermaidSkeleton(
		`Weird "Quotes" Title`,
		cogWithBoundary,
		nil,
		SkeletonOptions{MaxCallSteps: 5, IncludeExternal: true},
	)
	assert.Contains(t, skeletonBoundary, "```mermaid\nflowchart TD\n")
	assert.Contains(t, skeletonBoundary, `subgraph ChapterMod["Weird ''Quotes'' Title"]`)
	assert.Contains(t, skeletonBoundary, `fn1["Weird ''Quotes'' Title Core"]`)
	assert.Contains(t, skeletonBoundary, `Prerequisite: AuthService`)
}

func TestBuildModuleArchitectureMermaidSkeleton_CalleeFile(t *testing.T) {
	cog := &cognitive.ModuleCognition{
		CallFlow: []cognitive.ModuleCallStep{
			{Caller: "ParseHeader", Callee: "Tokenize", CalleeFile: "lexer/scan.go"},
		},
	}

	skeleton := BuildModuleArchitectureMermaidSkeleton("Lexer", cog, nil, SkeletonOptions{MaxCallSteps: 2, IncludeExternal: false})
	assert.Contains(t, skeleton, `fn1["ParseHeader()"]`)
	assert.Contains(t, skeleton, `fn2["Tokenize()<br/>lexer/scan.go"]`)
	assert.Contains(t, skeleton, `fn1 --> fn2`)
}

func TestBuildModuleArchitectureMermaidSkeleton_DeduplicatesNodesAndScopesAllowedFiles(t *testing.T) {
	cog := &cognitive.ModuleCognition{
		CallFlow: []cognitive.ModuleCallStep{
			{Caller: "run_ch8", Callee: "helper_ch8", CalleeFile: "pkg/ch8.go"},
			{Caller: "run_ch9", Callee: "helper_ch9", CalleeFile: "pkg/ch9.go"},
			{Caller: "run_ch9", Callee: "finish_ch9", CalleeFile: "pkg/ch9.go"},
			{Caller: "run_ch9", Callee: "helper_ch9", CalleeFile: "pkg/ch9.go"}, // duplicate edge
		},
	}

	skeleton := BuildModuleArchitectureMermaidSkeleton("Chapter 9", cog, nil, SkeletonOptions{
		MaxCallSteps: 6,
		AllowedFiles: []string{"pkg/ch9.go"},
	})
	assert.NotContains(t, skeleton, "run_ch8", "chapter-scoped diagram must exclude unrelated chapter files")
	assert.Contains(t, skeleton, `fn1["run_ch9()"]`)
	assert.Equal(t, 1, strings.Count(skeleton, `fn1["run_ch9()"]`), "node fn1 must be declared once")
	assert.Equal(t, 1, strings.Count(skeleton, `fn1 --> fn2`), "duplicate edge must be deduplicated")
}

func TestExtractSymbolsFromSkeleton(t *testing.T) {
	skeleton := "```mermaid\nflowchart TD\n" +
		"  subgraph ChapterMod[\"Scheduler Core\"]\n" +
		"    fn1[\"InitScheduler()\"]\n" +
		"    fn2[\"LoadConfig()<br/>config.go\"]\n" +
		"    fn3[\"Store (type)\"]\n" +
		"    fn1 --> fn2\n" +
		"  end\n" +
		"  up1([\"Prerequisite: ConfigStore\"]) --> fn1\n" +
		"  fn2 --> down1([\"Dependent: WorkerPool\"])\n" +
		"```"

	syms := ExtractSymbolsFromSkeleton(skeleton)
	assert.NotContains(t, syms, "Scheduler")
	assert.Contains(t, syms, "InitScheduler")
	assert.Contains(t, syms, "LoadConfig")
	assert.Contains(t, syms, "Store")
	assert.Contains(t, syms, "ConfigStore")
	assert.Contains(t, syms, "WorkerPool")
	assert.NotContains(t, syms, "Prerequisite")
	assert.NotContains(t, syms, "Dependent")
	assert.NotContains(t, syms, "flowchart")

	matched, total := VerifyMermaidAgainstSymbols(skeleton, map[string]bool{
		"InitScheduler": true,
		"LoadConfig":    true,
		"Store":         true,
	})
	assert.Equal(t, 3, matched)
	assert.Equal(t, 5, total)
}

func TestBuildIsomorphicMermaidSkeleton_AndVerifyMultiSyntax(t *testing.T) {
	t.Run("projects cross-file execution spine into sequenceDiagram", func(t *testing.T) {
		spine := ExecutionSpine{
			Chains: [][]SpineEdge{
				{
					{
						CallerFile:   "core/src/session/handlers.rs",
						CallerSymbol: "submission_loop",
						CalleeFile:   "core/src/session/turn.rs",
						CalleeSymbol: "run_turn",
						CrossFile:    true,
					},
					{
						CallerFile:   "core/src/session/turn.rs",
						CallerSymbol: "run_turn",
						CalleeFile:   "codex-api/src/sse/responses.rs",
						CalleeSymbol: "stream_responses",
						CrossFile:    true,
					},
				},
			},
		}
		diag := BuildIsomorphicMermaidSkeleton("Session Loop", spine, nil, SkeletonOptions{MaxCallSteps: 6})
		assert.Contains(t, diag, "```mermaid\nsequenceDiagram\n")
		assert.Contains(t, diag, "participant m1 as session/handlers.rs")
		assert.Contains(t, diag, "participant m2 as session/turn.rs")
		assert.Contains(t, diag, "m1->>m2: submission_loop() -> run_turn()")
		assert.Contains(t, diag, "m2->>m3: run_turn() -> stream_responses()")

		matched, _ := VerifyMermaidAgainstSymbols(diag, map[string]bool{
			"submission_loop":  true,
			"run_turn":         true,
			"stream_responses": true,
		})
		assert.Equal(t, 3, matched)
	})

	t.Run("verifies bilingual dual-label flowchart and stateDiagram-v2", func(t *testing.T) {
		dualFlow := "```mermaid\nflowchart LR\n  A[\"消息分派 (submission_loop)\"] --> B[\"回合执行 (run_turn)\"]\n```"
		m1, _ := VerifyMermaidAgainstSymbols(dualFlow, map[string]bool{"submission_loop": true, "run_turn": true})
		assert.Equal(t, 2, m1)

		stateDiag := "```mermaid\nstateDiagram-v2\n  Idle --> ActiveTurn: submit\n  ActiveTurn --> Cancelled: interrupt\n```"
		m2, _ := VerifyMermaidAgainstSymbols(stateDiag, map[string]bool{"Idle": true, "ActiveTurn": true, "Cancelled": true})
		assert.Equal(t, 3, m2)
	})
}

func TestBuildModuleArchitectureMermaidSkeleton_RejectsDisconnectedIslands(t *testing.T) {
	disconnected := &cognitive.ModuleCognition{
		CallFlow: []cognitive.ModuleCallStep{
			{Caller: "setTypeExpireIfNeeded", Callee: "setTypeExpireIfNeededSlow", CalleeFile: "src/server.h"},
			{Caller: "connIsTLS", Callee: "connectionTypeTls", CalleeFile: "src/connection.h"},
			{Caller: "mstrGetFlag", Callee: "mstrFlagsRef", CalleeFile: "src/mstr.h"},
			{Caller: "_serverLog", Callee: "serverLogRaw", CalleeFile: "src/server.c"},
			{Caller: "afterSleep", Callee: "updateCachedTime", CalleeFile: "src/server.c"},
			{Caller: "beforeSleep", Callee: "iAmMaster", CalleeFile: "src/server.c"},
		},
	}
	assert.Empty(t, BuildModuleArchitectureMermaidSkeleton("Chapter 1", disconnected, nil, SkeletonOptions{
		MaxCallSteps:    6,
		IncludeExternal: true,
	}), "fragmented 1-hop islands with zero shared nodes must not be emitted as a fake architecture diagram")

	connected := &cognitive.ModuleCognition{
		CallFlow: []cognitive.ModuleCallStep{
			{Caller: "serverCron", Callee: "databasesCron", CalleeFile: "src/server.c"},
			{Caller: "databasesCron", Callee: "updateDictResizePolicy", CalleeFile: "src/server.c"},
		},
	}
	got := BuildModuleArchitectureMermaidSkeleton("Chapter 1", connected, nil, SkeletonOptions{
		MaxCallSteps:    6,
		IncludeExternal: true,
	})
	assert.Contains(t, got, "serverCron()")
	assert.Contains(t, got, "updateDictResizePolicy()")
}
