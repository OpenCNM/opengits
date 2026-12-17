package transcription

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/opengits/worker-sidecar/internal/armor"
	"github.com/opengits/worker-sidecar/internal/chapter"
	"github.com/opengits/worker-sidecar/internal/cognitive"
	"github.com/opengits/worker-sidecar/internal/pipeline"
	"github.com/opengits/worker-sidecar/internal/platform/metrics"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGroundingHasHallucination(t *testing.T) {
	tests := []struct {
		name   string
		report cognitive.GroundingReport
		want   bool
	}{
		{
			name:   "empty report is clean",
			report: cognitive.GroundingReport{},
			want:   false,
		},
		{
			name: "fuzzy and ambiguous warnings only are auto-corrected level 1",
			report: cognitive.GroundingReport{
				GroundingVerdict: cognitive.GroundingVerdict{
					Valid: true,
					Warnings: []string{
						"Fuzzy-aligned 'db.ts' to grounded path 'src/lib/db.ts'.",
						"Ambiguous 'a.ts' deterministically aligned to 'src/a.ts'.",
					},
				},
			},
			want: false,
		},
		{
			name: "hallucinated file triggers rewrite",
			report: cognitive.GroundingReport{
				GroundingVerdict: cognitive.GroundingVerdict{
					HallucinatedFiles: []string{"src/ghost.ts"},
				},
			},
			want: true,
		},
		{
			name: "hallucinated symbol triggers rewrite",
			report: cognitive.GroundingReport{
				HallucinatedSymbols: []cognitive.SymbolClaim{{File: "src/real.ts", Symbol: "phantom"}},
			},
			want: true,
		},
		{
			name: "both hallucinations trigger rewrite",
			report: cognitive.GroundingReport{
				GroundingVerdict: cognitive.GroundingVerdict{
					HallucinatedFiles: []string{"src/ghost.ts"},
				},
				HallucinatedSymbols: []cognitive.SymbolClaim{{File: "src/real.ts", Symbol: "phantom"}},
			},
			want: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, groundingHasHallucination(tt.report))
		})
	}
}

func TestExtractSymbolClaims(t *testing.T) {
	mdx := "# Title\n\n" +
		"```ts // src/lib/scheduler.ts#InitScheduler\n" +
		"func init() {}\n" +
		"```\n\n" +
		"```go // cmd/app/main.go#Run\n" +
		"func main() {}\n" +
		"```\n\n" +
		"```py # services/auth.py#login\n" +
		"def login(): pass\n" +
		"```\n\n" +
		"```ts // src/lib/scheduler.ts#InitScheduler\n" +
		"duplicate must dedupe\n" +
		"```\n\n" +
		"```ts // src/lib/cache.ts (L10-L45)\n" +
		"line range header carries no symbol\n" +
		"```\n\n" +
		"```ts // src/plain.ts\n" +
		"plain header has no symbol\n" +
		"```\n"

	claims := extractSymbolClaims(mdx)

	assert.Equal(t, []cognitive.SymbolClaim{
		{File: "src/lib/scheduler.ts", Symbol: "InitScheduler"},
		{File: "cmd/app/main.go", Symbol: "Run"},
		{File: "services/auth.py", Symbol: "login"},
	}, claims)
}

func TestBuildGroundingIndex(t *testing.T) {
	chapterFiles := []string{"src/a.ts", "src/c.ts"}

	tests := []struct {
		name        string
		setup       func(t *testing.T) string
		graphDirArg string
		shaArg      string
		wantPaths   []string
		wantSymbols bool
	}{
		{
			name: "artifact enriches index to full repository scope",
			setup: func(t *testing.T) string {
				t.Helper()
				dir := t.TempDir()
				artifact := &cognitive.SemanticGraphArtifact{
					Version: 2,
					Nodes: []cognitive.SemanticGraphArtifactNode{
						{Path: "src/a.ts", Language: "ts"},
						{Path: "src/b.go", Language: "go"},
					},
					SymbolsByFile: map[string][]cognitive.SymbolEntry{
						"src/a.ts": {{Name: "start", Kind: "function", StartLine: 1, EndLine: 3}},
					},
				}
				_, err := cognitive.SaveSemanticGraphArtifact(dir, "o", "r", "sha1", artifact)
				require.NoError(t, err)
				return dir
			},
			shaArg:      "sha1",
			wantPaths:   []string{"src/a.ts", "src/b.go", "src/c.ts"},
			wantSymbols: true,
		},
		{
			name:        "missing artifact fails open to chapter file scope",
			setup:       func(t *testing.T) string { t.Helper(); return t.TempDir() },
			shaArg:      "sha-absent",
			wantPaths:   []string{"src/a.ts", "src/c.ts"},
			wantSymbols: false,
		},
		{
			name:        "empty sha fails open",
			setup:       func(t *testing.T) string { t.Helper(); return t.TempDir() },
			shaArg:      "",
			wantPaths:   []string{"src/a.ts", "src/c.ts"},
			wantSymbols: false,
		},
		{
			name:        "empty graph dir fails open",
			setup:       func(t *testing.T) string { t.Helper(); return "" },
			shaArg:      "sha1",
			wantPaths:   []string{"src/a.ts", "src/c.ts"},
			wantSymbols: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := tt.setup(t)
			index := buildGroundingIndex(dir, "o", "r", tt.shaArg, chapterFiles)
			assert.ElementsMatch(t, tt.wantPaths, index.Paths)
			if tt.wantSymbols {
				assert.NotNil(t, index.SymbolsByFile)
			} else {
				assert.Nil(t, index.SymbolsByFile)
			}
		})
	}
}

func gateTestIndex() cognitive.GroundingIndex {
	return cognitive.GroundingIndex{
		Paths: []string{"src/real.ts", "src/other.ts"},
		SymbolsByFile: map[string][]cognitive.SymbolEntry{
			"src/real.ts": {{Name: "start", Kind: "function", StartLine: 1, EndLine: 5}},
		},
	}
}

func TestRunGroundingGate(t *testing.T) {
	cleanMdx := "# Chapter\n\nRefer to `src/real.ts`.\n\n<!-- path: src/real.ts -->\n"
	dirtyMdx := "# Chapter\n\n<!-- path: src/ghost.ts -->\n"

	tests := []struct {
		name            string
		firstContent    string
		rewriteText     string
		rewriteErr      error
		wantOutcome     GroundingGateOutcome
		wantComplete    int
		wantErr         bool
		wantReject      bool
		wantFinalSubstr string
	}{
		{
			name:            "clean first pass emits no rewrite call",
			firstContent:    cleanMdx,
			wantOutcome:     GroundingPassed,
			wantComplete:    0,
			wantFinalSubstr: "src/real.ts",
		},
		{
			name:            "hallucinated file triggers single rewrite that passes",
			firstContent:    dirtyMdx,
			rewriteText:     cleanMdx,
			wantOutcome:     GroundingRewritten,
			wantComplete:    1,
			wantFinalSubstr: "src/real.ts",
		},
		{
			name:         "persistent hallucination rejects fail-closed",
			firstContent: dirtyMdx,
			rewriteText:  dirtyMdx,
			wantOutcome:  GroundingRejected,
			wantComplete: 1,
			wantErr:      true,
			wantReject:   true,
		},
		{
			name:         "rewrite transport error propagates without ledger",
			firstContent: dirtyMdx,
			rewriteErr:   errors.New("gateway down"),
			wantComplete: 1,
			wantErr:      true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mock := &codeChapterMockLlm{
				fn: func(purpose string, vars map[string]any) (LlmTextResult, error) {
					assert.Equal(t, "code_chapter_lesson", purpose)
					if tt.rewriteErr != nil {
						return LlmTextResult{}, tt.rewriteErr
					}
					return LlmTextResult{Text: tt.rewriteText, FinishReason: "stop", CallID: "call-rewrite"}, nil
				},
			}

			vars := map[string]any{"groundingFeedback": ""}
			pipeline := &MdxConvergencePipeline{DocPath: "chapters/01.mdx"}
			firstPass := pipeline.Execute(context.Background(), tt.firstContent, nil, false)
			require.NotEmpty(t, firstPass.FinalContent)

			res, ledger, err := runGroundingGate(groundingGateParams{
				Ctx:         context.Background(),
				Llm:         mock,
				RewriteCtx:  context.Background(),
				Vars:        vars,
				Pipeline:    pipeline,
				Index:       gateTestIndex(),
				DocPath:     "chapters/01.mdx",
				FirstPass:   firstPass,
				FirstCallID: "call-first",
			})

			assert.Len(t, mock.calls, tt.wantComplete)
			if tt.wantComplete > 0 {
				require.Len(t, mock.vars, 1)
				feedback, _ := mock.vars[0]["groundingFeedback"].(string)
				assert.Contains(t, feedback, "REJECTED file path: 'src/ghost.ts'")
				assert.Equal(t, true, mock.vars[0]["skipMetaCompiler"], "L2 rewrite must skip meta-compiler")
				assert.NotContains(t, vars, "skipMetaCompiler", "original vars must not be mutated")
			} else {
				assert.Empty(t, mock.calls, "clean pass must not invoke the LLM")
			}

			if tt.wantErr {
				require.Error(t, err)
				var reject *GroundingRejectError
				if tt.wantReject {
					require.ErrorAs(t, err, &reject)
					assert.Contains(t, err.Error(), "src/ghost.ts")
					assert.Equal(t, tt.wantOutcome, ledger.Outcome)
					assert.Equal(t, 1, ledger.Retries)
					assert.Equal(t, "call-rewrite", ledger.RewriteCallID)
				}
				return
			}

			require.NoError(t, err)
			assert.Equal(t, tt.wantOutcome, ledger.Outcome)
			assert.Equal(t, "call-first", ledger.CallID)
			assert.Contains(t, res.FinalContent, tt.wantFinalSubstr)
			assert.NotContains(t, res.FinalContent, "src/ghost.ts")
			assert.Equal(t, 0, ledger.Invalid)
			assert.Contains(t, ledger.LogLine(), fmt.Sprintf("outcome=%s", tt.wantOutcome))
		})
	}
}

func TestRunGroundingGate_SymbolHallucination(t *testing.T) {
	mdx := "# Chapter\n\n```ts // src/real.ts#phantom\nexport function phantom() {}\n```\n"

	vars := map[string]any{"groundingFeedback": ""}
	pipeline := &MdxConvergencePipeline{DocPath: "chapters/01.mdx"}
	firstPass := pipeline.Execute(context.Background(), mdx, nil, false)

	mock := &codeChapterMockLlm{
		fn: func(purpose string, vars map[string]any) (LlmTextResult, error) {
			return LlmTextResult{Text: "# Chapter\n\n```ts // src/real.ts#start\nexport function start() {}\n```\n", FinishReason: "stop"}, nil
		},
	}

	res, ledger, err := runGroundingGate(groundingGateParams{
		Ctx:         context.Background(),
		Llm:         mock,
		RewriteCtx:  context.Background(),
		Vars:        vars,
		Pipeline:    pipeline,
		Index:       gateTestIndex(),
		DocPath:     "chapters/01.mdx",
		FirstPass:   firstPass,
		FirstCallID: "call-first",
	})

	require.NoError(t, err)
	assert.Equal(t, GroundingRewritten, ledger.Outcome)
	require.Len(t, mock.vars, 1)
	feedback, _ := mock.vars[0]["groundingFeedback"].(string)
	assert.Contains(t, feedback, "REJECTED symbol: 'phantom' is not declared in 'src/real.ts'")
	assert.Contains(t, feedback, "Declared AST symbols in 'src/real.ts' (or use #Lx-Ly): start")
	assert.Contains(t, res.FinalContent, "src/real.ts#start")
}

func TestRunGroundingGate_DocFileSymbol_PassesWithoutRewrite(t *testing.T) {
	mdx := "# Chapter\n\n```python // README.md#get_current_time\ndef get_current_time():\n    pass\n```\n"

	vars := map[string]any{"groundingFeedback": ""}
	pipeline := &MdxConvergencePipeline{DocPath: "chapters/01.mdx"}
	firstPass := pipeline.Execute(context.Background(), mdx, nil, false)

	rewriteCalled := false
	mock := &codeChapterMockLlm{
		fn: func(purpose string, vars map[string]any) (LlmTextResult, error) {
			rewriteCalled = true
			return LlmTextResult{}, errors.New("rewrite should not be called")
		},
	}

	index := cognitive.GroundingIndex{
		Paths: []string{"README.md", "src/real.ts"},
		SymbolsByFile: map[string][]cognitive.SymbolEntry{
			"src/real.ts": {{Name: "start", Kind: "function", StartLine: 1, EndLine: 5}},
		},
	}

	res, ledger, err := runGroundingGate(groundingGateParams{
		Ctx:         context.Background(),
		Llm:         mock,
		RewriteCtx:  context.Background(),
		Vars:        vars,
		Pipeline:    pipeline,
		Index:       index,
		DocPath:     "chapters/01.mdx",
		FirstPass:   firstPass,
		FirstCallID: "call-first",
	})

	require.NoError(t, err)
	assert.False(t, rewriteCalled)
	assert.Equal(t, GroundingPassed, ledger.Outcome)
	assert.Equal(t, 0, ledger.Invalid)
	assert.Contains(t, res.FinalContent, "README.md#get_current_time")
}

func TestIntersectChapterSourceFiles(t *testing.T) {
	chapter := []string{"src/a.ts", "src/b.ts"}

	tests := []struct {
		name     string
		grounded []string
		want     []string
	}{
		{
			name:     "anchored grounded paths resolve back to chapter scope",
			grounded: []string{"src/a.ts", "src/b.ts#run", "src/out-of-scope.ts"},
			want:     []string{"src/a.ts", "src/b.ts"},
		},
		{
			name:     "fully out-of-scope grounded falls back to real chapter list",
			grounded: []string{"src/x.ts", "src/y.ts"},
			want:     []string{"src/a.ts", "src/b.ts"},
		},
		{
			name:     "empty grounded falls back",
			grounded: nil,
			want:     []string{"src/a.ts", "src/b.ts"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			report := cognitive.GroundingReport{
				GroundingVerdict: cognitive.GroundingVerdict{GroundedFiles: tt.grounded},
			}
			assert.Equal(t, tt.want, intersectChapterSourceFiles(report, chapter))
		})
	}
}

func groundingBodyFixture(t *testing.T, dirtyFirstPass bool) (Config, *PrepareResult) {
	t.Helper()

	tmpDir := t.TempDir()
	owner, repo, sha := "gowner", "grepo", "gsha123"
	baseDir := filepath.Join(tmpDir, owner, repo, sha)
	require.NoError(t, os.MkdirAll(filepath.Join(baseDir, "src"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(baseDir, "src", "main.ts"), []byte("export function start() {}\n"), 0o644))

	graphDir := t.TempDir()
	artifact := &cognitive.SemanticGraphArtifact{
		Version: 2,
		GitSha:  sha,
		Nodes: []cognitive.SemanticGraphArtifactNode{
			{Path: "src/main.ts", Language: "ts"},
			{Path: "src/sibling.ts", Language: "ts"},
		},
		SymbolsByFile: map[string][]cognitive.SymbolEntry{
			"src/main.ts": {{Name: "start", Kind: "function", StartLine: 1, EndLine: 1}},
		},
	}
	_, err := cognitive.SaveSemanticGraphArtifact(graphDir, owner, repo, sha, artifact)
	require.NoError(t, err)

	prep := readyPrep("", nil, false)
	prep.Doc.Path = "chapters/01.mdx"
	prep.Doc.Title = "Grounding Gate Chapter"
	prep.Doc.Repository.Owner = owner
	prep.Doc.Repository.Repo = repo
	prep.Doc.Repository.GitSha = &sha
	prep.Doc.RepoProfile = map[string]any{
		"codeClusters": []map[string]any{
			{
				"teachingOrder": 1,
				"chapterNo":     1,
				"title":         "Grounding Gate Chapter",
				"summary":       "Gate integration",
				"directories":   []string{"src"},
				"files":         []string{"src/main.ts"},
			},
		},
	}

	cfg := loadConfigFromEnv()
	cfg.ArchiveRoot = tmpDir
	cfg.SemanticGraphDir = graphDir
	_ = dirtyFirstPass
	return cfg, prep
}

func groundingLessonMdx(t *testing.T, ghost bool) string {
	t.Helper()
	ghostMarker := ""
	if ghost {
		ghostMarker = "\n<!-- path: src/ghost.ts -->\n"
	}
	return "---\nsummary: Gate overview\nconcepts:\n  - name: Core Mechanism\n    category: principle\n---\n# Grounding Gate Chapter\n\nWe explore the entrypoint." + ghostMarker + "\n" +
		"```ts // [File 1]\n" + "export function start() {}\n" + "```\n"
}

func TestRunCodeChapterTranscription_GroundingGateRewrite(t *testing.T) {
	cfg, prep := groundingBodyFixture(t, true)

	callCount := 0
	mockLlm := &codeChapterMockLlm{
		fn: func(purpose string, vars map[string]any) (LlmTextResult, error) {
			assert.Equal(t, "code_chapter_lesson", purpose)
			callCount++
			return LlmTextResult{Text: groundingLessonMdx(t, callCount == 1), FinishReason: "stop"}, nil
		},
	}

	outcome, finalContent, err := runCodeChapterTranscription(context.Background(), cfg, TranscriptionBodyDeps{Llm: mockLlm}, prep, "user-1")

	require.NoError(t, err)
	assert.Equal(t, bodyDone, outcome)
	assert.Equal(t, 2, callCount, "hallucinated first pass must trigger exactly one rewrite")
	require.Len(t, mockLlm.vars, 2)
	feedback, _ := mockLlm.vars[1]["groundingFeedback"].(string)
	assert.Contains(t, feedback, "REJECTED file path: 'src/ghost.ts'")
	assert.Empty(t, mockLlm.vars[0]["groundingFeedback"])
	assert.Nil(t, mockLlm.vars[0]["skipMetaCompiler"], "first pass must allow meta-compiler")
	assert.Equal(t, true, mockLlm.vars[1]["skipMetaCompiler"], "L2 rewrite must set skipMetaCompiler=true")
	assert.Contains(t, finalContent, "src/main.ts")
	assert.NotContains(t, finalContent, "src/ghost.ts")
	assert.Equal(t, []string{"src/main.ts"}, prep.Doc.SourceFiles)
}

func TestRunCodeChapterTranscription_GroundingGateReject(t *testing.T) {
	cfg, prep := groundingBodyFixture(t, true)

	mockLlm := &codeChapterMockLlm{
		fn: func(purpose string, vars map[string]any) (LlmTextResult, error) {
			return LlmTextResult{Text: groundingLessonMdx(t, true), FinishReason: "stop"}, nil
		},
	}

	outcome, _, err := runCodeChapterTranscription(context.Background(), cfg, TranscriptionBodyDeps{Llm: mockLlm}, prep, "user-1")

	require.Error(t, err)
	assert.Equal(t, bodyFailed, outcome)
	assert.Contains(t, err.Error(), "hallucinations persist")
}

type fakeIncrementalGraphRepo struct {
	artifacts  map[string]*cognitive.SemanticGraphArtifact
	mergeCalls int
}

func (f *fakeIncrementalGraphRepo) LoadArtifact(_ context.Context, owner, repo, sha string) (*cognitive.SemanticGraphArtifact, error) {
	return f.artifacts[owner+"/"+repo+"@"+sha], nil
}

func (f *fakeIncrementalGraphRepo) SaveArtifact(_ context.Context, owner, repo, sha string, artifact *cognitive.SemanticGraphArtifact) error {
	f.artifacts[owner+"/"+repo+"@"+sha] = artifact
	return nil
}

func (f *fakeIncrementalGraphRepo) MergeFileSymbols(_ context.Context, owner, repo, sha string, fileSymbols map[string][]cognitive.SymbolEntry) (*cognitive.SemanticGraphArtifact, error) {
	f.mergeCalls++
	key := owner + "/" + repo + "@" + sha
	merged, changed := cognitive.MergeSymbolsIntoArtifact(f.artifacts[key], sha, fileSymbols)
	if changed {
		f.artifacts[key] = merged
	}
	return merged, nil
}

func TestBuildGroundingIndexWithDeps_DBFallbackAndIncrementalMerge(t *testing.T) {
	sha := "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"

	tests := []struct {
		name           string
		setupRepo      func(f *fakeIncrementalGraphRepo)
		chapterFiles   []string
		snippets       []armor.ArmorAllocatedSnippet
		extractFn      func(content, filePath string) []cognitive.SymbolEntry
		wantMergeCalls int
		check          func(t *testing.T, idx cognitive.GroundingIndex, graphDir string, repo *fakeIncrementalGraphRepo)
	}{
		{
			name: "warms missing local disk graphDir from persisted DB artifact",
			setupRepo: func(f *fakeIncrementalGraphRepo) {
				f.artifacts["o/r@"+sha] = &cognitive.SemanticGraphArtifact{
					Version: 2,
					GitSha:  sha,
					Nodes: []cognitive.SemanticGraphArtifactNode{
						{Path: "src/core.ts", Language: "ts"},
					},
					SymbolsByFile: map[string][]cognitive.SymbolEntry{
						"src/core.ts": {{Name: "InitCore", Kind: "function", StartLine: 1, EndLine: 5}},
					},
				}
			},
			chapterFiles:   []string{"src/core.ts"},
			wantMergeCalls: 0,
			check: func(t *testing.T, idx cognitive.GroundingIndex, graphDir string, _ *fakeIncrementalGraphRepo) {
				assert.Contains(t, idx.Paths, "src/core.ts")
				require.Len(t, idx.SymbolsByFile["src/core.ts"], 1)
				assert.Equal(t, "InitCore", idx.SymbolsByFile["src/core.ts"][0].Name)

				diskArt, err := cognitive.LoadSemanticGraphArtifact(graphDir, "o", "r", sha)
				require.NoError(t, err)
				require.NotNil(t, diskArt)
			},
		},
		{
			name: "extracts symbols for un-graphed chapter snippet and merges into DB",
			setupRepo: func(f *fakeIncrementalGraphRepo) {
				f.artifacts["o/r@"+sha] = &cognitive.SemanticGraphArtifact{
					Version: 2,
					GitSha:  sha,
					Nodes:   []cognitive.SemanticGraphArtifactNode{{Path: "src/core.ts"}},
					SymbolsByFile: map[string][]cognitive.SymbolEntry{
						"src/core.ts": {{Name: "InitCore", Kind: "function", StartLine: 1, EndLine: 5}},
					},
				}
			},
			chapterFiles: []string{"extensions/tail/plugin.ts"},
			snippets: []armor.ArmorAllocatedSnippet{
				{Path: "extensions/tail/plugin.ts", Snippet: "export function RegisterTail() { return true; }\n"},
			},
			extractFn: func(content, filePath string) []cognitive.SymbolEntry {
				return []cognitive.SymbolEntry{{Name: "RegisterTail", Kind: "function", StartLine: 1, EndLine: 1, Exported: true}}
			},
			wantMergeCalls: 1,
			check: func(t *testing.T, idx cognitive.GroundingIndex, _ string, repo *fakeIncrementalGraphRepo) {
				require.Len(t, idx.SymbolsByFile["extensions/tail/plugin.ts"], 1)
				assert.Equal(t, "RegisterTail", idx.SymbolsByFile["extensions/tail/plugin.ts"][0].Name)
				persisted := repo.artifacts["o/r@"+sha]
				require.NotNil(t, persisted)
				require.Len(t, persisted.SymbolsByFile["extensions/tail/plugin.ts"], 1)
				assert.Equal(t, "RegisterTail", persisted.SymbolsByFile["extensions/tail/plugin.ts"][0].Name)
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			graphDir := t.TempDir()
			repo := &fakeIncrementalGraphRepo{artifacts: make(map[string]*cognitive.SemanticGraphArtifact)}
			tt.setupRepo(repo)

			idx := buildGroundingIndexWithDeps(
				context.Background(),
				"",
				graphDir,
				"o",
				"r",
				sha,
				"main",
				tt.chapterFiles,
				tt.snippets,
				repo,
				tt.extractFn,
			)
			assert.Equal(t, tt.wantMergeCalls, repo.mergeCalls)
			tt.check(t, idx, graphDir, repo)
		})
	}
}

func TestBriefStateLedgerAndNormalization(t *testing.T) {
	t.Helper()
	tests := []struct {
		name      string
		rawState  string
		wantState string
		wantLog   string
	}{
		{name: "plan state", rawState: "plan", wantState: "plan", wantLog: "brief_state=plan"},
		{name: "arc state", rawState: "arc", wantState: "arc", wantLog: "brief_state=arc"},
		{name: "empty state", rawState: "", wantState: "", wantLog: "brief_state="},
		{name: "unknown state normalized to empty", rawState: "unexpected", wantState: "", wantLog: "brief_state="},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ledger := buildGroundingLedger(groundingGateParams{
				DocPath:         "chapters/01.mdx",
				FirstCallID:     "c1",
				FirstBriefState: tt.rawState,
			}, cognitive.GroundingReport{}, GroundingPassed, "", 0, 0, "# Ch\n\nBody.\n")
			assert.Equal(t, tt.wantState, ledger.BriefState)
			assert.Contains(t, ledger.LogLine(), tt.wantLog)
		})
	}

	t.Run("L2 rewrite preserves first-pass BriefState in ledger", func(t *testing.T) {
		cleanMdx := "# Chapter\n\nRefer to `src/real.ts`.\n\n<!-- path: src/real.ts -->\n"
		dirtyMdx := "# Chapter\n\n<!-- path: src/ghost.ts -->\n"
		mock := &codeChapterMockLlm{
			fn: func(_ string, vars map[string]any) (LlmTextResult, error) {
				assert.Equal(t, true, vars["skipMetaCompiler"])
				return LlmTextResult{Text: cleanMdx, FinishReason: "stop", CallID: "call-rw", BriefState: ""}, nil
			},
		}
		pipeline := &MdxConvergencePipeline{DocPath: "chapters/01.mdx"}
		firstPass := pipeline.Execute(context.Background(), dirtyMdx, nil, false)
		_, ledger, err := runGroundingGate(groundingGateParams{
			Ctx:             context.Background(),
			Llm:             mock,
			RewriteCtx:      context.Background(),
			Vars:            map[string]any{"groundingFeedback": ""},
			Pipeline:        pipeline,
			Index:           gateTestIndex(),
			DocPath:         "chapters/01.mdx",
			FirstPass:       firstPass,
			FirstCallID:     "call-1",
			FirstBriefState: "plan",
		})
		require.NoError(t, err)
		assert.Equal(t, GroundingRewritten, ledger.Outcome)
		assert.Equal(t, "plan", ledger.BriefState)
		assert.Contains(t, ledger.LogLine(), "brief_state=plan")
	})

	t.Run("L2 feedback uses centrality-ranked valid AST symbols when Ranks provided", func(t *testing.T) {
		report := cognitive.GroundingReport{
			HallucinatedSymbols: []cognitive.SymbolClaim{{File: "src/engine.ts", Symbol: "NonExistent"}},
		}
		index := cognitive.GroundingIndex{
			SymbolsByFile: map[string][]cognitive.SymbolEntry{
				"src/engine.ts": {
					{Name: "HeaderConst", Kind: "type", StartLine: 1, EndLine: 2},
					{Name: "RunEngine", Kind: "function", StartLine: 10, EndLine: 40},
				},
			},
		}
		ranks := map[string]chapter.FileRank{
			"src/engine.ts": {
				HasSignal: true,
				Symbols: []cognitive.SymbolEntry{
					{Name: "BadZeroLine", Kind: "function", StartLine: 0, EndLine: 0},
					{Name: "RunEngine", Kind: "function", StartLine: 10, EndLine: 40},
					{Name: "HeaderConst", Kind: "type", StartLine: 1, EndLine: 2},
				},
			},
		}
		fb := formatGroundingFeedbackWithIndex(report, index, ranks)
		require.NotNil(t, fb)
		assert.Contains(t, *fb, "RunEngine, HeaderConst")
		assert.NotContains(t, *fb, "BadZeroLine")
	})
}

func gateLinePtr(v int) *int {
	return &v
}

func TestExtractSymbolClaims_LineBoundsAndCitations(t *testing.T) {
	tests := []struct {
		name string
		mdx  string
		want []cognitive.SymbolClaim
	}{
		{
			name: "captures fence start end lines and dedupes distinct line ranges separately",
			mdx: "" +
				"```go // src/real.go#RealSym (L10-L25)\n" +
				"func RealSym() {}\n" +
				"```\n\n" +
				"```go // src/real.go#RealSym (L10)\n" +
				"func RealSym() {}\n" +
				"```\n\n" +
				"```go // src/real.go#RealSym (L10-L25)\n" +
				"duplicate\n" +
				"```\n",
			want: []cognitive.SymbolClaim{
				{File: "src/real.go", Symbol: "RealSym", Line: gateLinePtr(10), EndLine: gateLinePtr(25)},
				{File: "src/real.go", Symbol: "RealSym", Line: gateLinePtr(10)},
			},
		},
		{
			name: "extracts inline prose and CodeAnchor symbol claims",
			mdx: "See `src/real.go#Helper` and [sym](code:src/real.go#Run) plus <CodeAnchor path=\"src/real.go\" symbol=\"Start\" lines=\"5-12\" />.",
			want: []cognitive.SymbolClaim{
				{File: "src/real.go", Symbol: "Helper"},
				{File: "src/real.go", Symbol: "Run"},
				{File: "src/real.go", Symbol: "Start", Line: gateLinePtr(5), EndLine: gateLinePtr(12)},
			},
		},
		{
			name: "captures spaced line ranges trailing commentary and skips diagram fences",
			mdx: "" +
				"```go // src/real.go#RealSym (L4 - L6) — entrypoint\n" +
				"func RealSym() {}\n" +
				"```\n\n" +
				"```go // src/real.go#Helper — aux\n" +
				"func Helper() {}\n" +
				"```\n\n" +
				"```mermaid // src/real.go#FakeDiagramSym\n" +
				"graph TD\n" +
				"```\n",
			want: []cognitive.SymbolClaim{
				{File: "src/real.go", Symbol: "RealSym", Line: gateLinePtr(4), EndLine: gateLinePtr(6)},
				{File: "src/real.go", Symbol: "Helper"},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := extractSymbolClaims(tt.mdx)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestVerifyGrounding_Phase1SecurityMatrix(t *testing.T) {
	archiveRoot := t.TempDir()
	owner, repo, sha := "acme", "demo", "1111111111111111111111111111111111111111"
	realSrc := "" +
		"package core\n\n" +
		"// RealSym handles execution.\n" +
		"func RealSym(v int) int {\n" +
		"\treturn v + 1\n" +
		"}\n\n" +
		"func Helper() string {\n" +
		"\treturn \"ok\"\n" +
		"}\n"
	readmeSrc := "# Title\nLine 2\nLine 3\n"

	writeArchive := func(relPath, content string) {
		t.Helper()
		full := filepath.Join(archiveRoot, owner, repo, sha, relPath)
		require.NoError(t, os.MkdirAll(filepath.Dir(full), 0o755))
		require.NoError(t, os.WriteFile(full, []byte(content), 0o600))
	}
	writeArchive("src/real.go", realSrc)
	writeArchive("README.md", readmeSrc)

	graphDir := t.TempDir()
	_, err := cognitive.SaveSemanticGraphArtifact(graphDir, owner, repo, sha, &cognitive.SemanticGraphArtifact{
		Version: 2,
		GitSha:  sha,
		Nodes: []cognitive.SemanticGraphArtifactNode{
			{Path: "src/real.go", Language: "go"},
			{Path: "README.md", Language: "markdown"},
		},
		SymbolsByFile: map[string][]cognitive.SymbolEntry{
			"src/real.go": {
				{Name: "RealSym", Kind: "function", StartLine: 4, EndLine: 6, Exported: true},
				{Name: "Helper", Kind: "function", StartLine: 8, EndLine: 10, Exported: true},
			},
		},
	})
	require.NoError(t, err)

	idx := buildGroundingIndexWithDeps(
		context.Background(),
		archiveRoot,
		graphDir,
		owner,
		repo,
		sha,
		"main",
		[]string{"src/real.go", "README.md"},
		nil,
		nil,
		nil,
	)

	tests := []struct {
		name               string
		mdx                string
		wantClean          bool
		wantHallucinated   int
		wantHallucinatedSyms int
		wantUnverified     int
	}{
		{
			name: "valid path-headed code fence matching archive passes",
			mdx: "" +
				"```go // src/real.go#RealSym (L4-L6)\n" +
				"func RealSym(v int) int {\n\treturn v + 1\n}\n" +
				"```\n\n" +
				"```mermaid\ngraph TD\n  A --> B\n```\n\n" +
				"```go\n// conceptual pseudo snippet\nfoo := bar()\n```\n",
			wantClean: true,
		},
		{
			name: "Bug1: real file and real symbol with AST out-of-bounds L999-L1050 rejected",
			mdx: "```go // src/real.go#RealSym (L999-L1050)\n" +
				"func RealSym(v int) int {\n\treturn v + 1\n}\n```\n",
			wantClean:            false,
			wantHallucinatedSyms: 1,
		},
		{
			name: "Bug2: direct path with out-of-bounds lines and fake body rejected",
			mdx: "```go // src/real.go (L999-L1050)\n" +
				"func fake() {}\n```\n",
			wantClean:      false,
			wantUnverified: 1,
		},
		{
			name: "Bug2: direct path#RealSym with fabricated body rejected",
			mdx: "```go // src/real.go#RealSym\n" +
				"func fake() {}\n```\n",
			wantClean:      false,
			wantUnverified: 1,
		},
		{
			name: "Bug2: direct path header with fabricated body rejected",
			mdx: "```go // src/real.go\n" +
				"func totallyInvented() {}\n```\n",
			wantClean:      false,
			wantUnverified: 1,
		},
		{
			name: "Bug3: fenced shorthand // [99] rejected as unhydrated handle",
			mdx: "```go // [99]\n" +
				"func fake() {}\n```\n",
			wantClean:      false,
			wantUnverified: 1,
		},
		{
			name:           "Bug3: prose out-of-range [File 99] rejected",
			mdx:            "See [File 99#Ghost] for more details.\n",
			wantClean:      false,
			wantUnverified: 1,
		},
		{
			name:           "Bug3: inline code link out-of-bounds rejected",
			mdx:            "See [real](code:src/real.go:L999-L1050) for setup.\n",
			wantClean:      false,
			wantUnverified: 1,
		},
		{
			name:                 "Bug3: inline backtick nonexistent symbol rejected",
			mdx:                  "Call `real.go#NonExistent` during init.\n",
			wantClean:            false,
			wantHallucinatedSyms: 1,
		},
		{
			name:           "Bug3: JSX CodeAnchor out-of-range line bounds rejected",
			mdx:            "<CodeAnchor file=\"src/real.go\" lines=\"999-1050\" />\n",
			wantClean:      false,
			wantUnverified: 1,
		},
		{
			name:                 "Bug3: JSX CodeAnchor symbol with line bounds exceeding AST range rejected",
			mdx:                  "<CodeAnchor path=\"src/real.go\" symbol=\"RealSym\" lines=\"4-50\" />\n",
			wantClean:            false,
			wantHallucinatedSyms: 1,
		},
		{
			name:             "Bug3: JSX CodeAnchor referencing ghost file rejected",
			mdx:              "<CodeAnchor file=\"src/ghost.go\" lines=\"1-5\" />\n",
			wantClean:        false,
			wantHallucinated: 1,
		},
		{
			name:      "Bug3: valid prose code link backtick and CodeAnchor within bounds pass",
			mdx:       "See [real](code:src/real.go:L4-L6), `real.go#Helper`, <CodeAnchor path=\"src/real.go\" symbol=\"RealSym\" lines=\"4-6\" />, and [readme](code:README.md:L1-L3).\n",
			wantClean: true,
		},
		{
			name: "Bug2 regression: path with L999-L1050 and trailing annotation rejected",
			mdx: "```go // src/real.go (L999-L1050) — helper\n" +
				"func fake() {}\n```\n",
			wantClean:      false,
			wantUnverified: 1,
		},
		{
			name: "Bug2 regression: path with trailing annotation and fake body rejected",
			mdx: "```go // src/real.go — helper\n" +
				"func fake() {}\n```\n",
			wantClean:      false,
			wantUnverified: 1,
		},
		{
			name: "Bug2 regression: path with spaced (L999 - L1050) and fake body rejected",
			mdx: "```go // src/real.go (L999 - L1050)\n" +
				"func fake() {}\n```\n",
			wantClean:      false,
			wantUnverified: 1,
		},
		{
			name: "Bug2 regression: path with trailing annotation and matching archive body passes",
			mdx: "```go // src/real.go — helper\n" +
				"func RealSym(v int) int {\n\treturn v + 1\n}\n```\n",
			wantClean: true,
		},
		{
			name:                 "Bug3 regression: JSX CodeAnchor symbol without file or path rejected",
			mdx:                  "<CodeAnchor symbol=\"GhostSym\" />\n",
			wantClean:            false,
			wantHallucinatedSyms: 1,
			wantUnverified:       1,
		},
		{
			name:                 "Bug3 regression: JSX CodeAnchor symbol and lines without file or path rejected",
			mdx:                  "<CodeAnchor symbol=\"GhostSym\" lines=\"L1-L10\" />\n",
			wantClean:            false,
			wantHallucinatedSyms: 1,
			wantUnverified:       1,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			report := verifyGrounding(tt.mdx, idx)
			assert.Equal(t, tt.wantClean, !groundingHasHallucination(report))
			assert.Len(t, report.HallucinatedFiles, tt.wantHallucinated)
			assert.Len(t, report.HallucinatedSymbols, tt.wantHallucinatedSyms)
			assert.Len(t, report.UnverifiedSnippets, tt.wantUnverified)
		})
	}
}

func TestRunGroundingGate_BlocksDirectFenceBypass(t *testing.T) {
	archiveRoot := t.TempDir()
	owner, repo, sha := "acme", "demo", "2222222222222222222222222222222222222222"
	full := filepath.Join(archiveRoot, owner, repo, sha, "src/real.ts")
	require.NoError(t, os.MkdirAll(filepath.Dir(full), 0o755))
	require.NoError(t, os.WriteFile(full, []byte("export function start() {\n  return 1;\n}\n"), 0o600))

	idx := cognitive.GroundingIndex{
		Paths: []string{"src/real.ts"},
		SymbolsByFile: map[string][]cognitive.SymbolEntry{
			"src/real.ts": {{Name: "start", Kind: "function", StartLine: 1, EndLine: 3}},
		},
		ReadFile: func(cleanPath string) (string, bool) {
			if cleanPath == "src/real.ts" {
				return "export function start() {\n  return 1;\n}\n", true
			}
			return "", false
		},
	}

	bypassMdx := "# Title\n\n```ts // src/real.ts#start\nexport function fabricated() {\n  return 999;\n}\n```\n"
	validMdx := "# Title\n\n```ts // src/real.ts#start (L1-L3)\nexport function start() {\n  return 1;\n}\n```\n"

	mock := &codeChapterMockLlm{
		fn: func(purpose string, vars map[string]any) (LlmTextResult, error) {
			assert.Equal(t, "code_chapter_lesson", purpose)
			return LlmTextResult{Text: validMdx, FinishReason: "stop", CallID: "call-rewrite"}, nil
		},
	}

	pipeline := &MdxConvergencePipeline{DocPath: "chapters/01.mdx"}
	firstPass := pipeline.Execute(context.Background(), bypassMdx, nil, false)
	res, ledger, err := runGroundingGate(groundingGateParams{
		Ctx:         context.Background(),
		Llm:         mock,
		RewriteCtx:  context.Background(),
		Vars:        map[string]any{},
		Pipeline:    pipeline,
		Index:       idx,
		DocPath:     "chapters/01.mdx",
		FirstPass:   firstPass,
		FirstCallID: "call-first",
	})

	require.NoError(t, err)
	assert.Equal(t, GroundingRewritten, ledger.Outcome)
	require.Len(t, mock.vars, 1)
	fb, _ := mock.vars[0]["groundingFeedback"].(string)
	assert.Contains(t, fb, "src/real.ts#start")
	assert.Contains(t, res.FinalContent, "export function start()")
}

func TestVerifyGrounding_AmbiguousBasenameSymbolDisambiguation(t *testing.T) {
	idx := cognitive.GroundingIndex{
		Paths: []string{"src/a/handler.go", "src/b/handler.go"},
		SymbolsByFile: map[string][]cognitive.SymbolEntry{
			"src/a/handler.go": {{Name: "Other", Kind: "function", StartLine: 1, EndLine: 5}},
			"src/b/handler.go": {{Name: "Run", Kind: "function", StartLine: 3, EndLine: 5}},
		},
		FileContents: map[string]string{
			"src/a/handler.go": "package a\n\nfunc Other() {}\n",
			"src/b/handler.go": "package b\n\nfunc Run() string {\n\treturn \"b\"\n}\n",
		},
	}

	tests := []struct {
		name               string
		mdx                string
		wantClean          bool
		wantHallucinatedSyms int
		wantUnverifiedFile string
		wantResolvedFile   string
	}{
		{
			name:             "valid body under ambiguous basename#Run resolves to src/b/handler.go and passes",
			mdx:              "```go // handler.go#Run\nfunc Run() string {\n\treturn \"b\"\n}\n```\n",
			wantClean:        true,
			wantResolvedFile: "src/b/handler.go",
		},
		{
			name:               "fabricated body under ambiguous basename#Run fails against src/b/handler.go",
			mdx:                "```go // handler.go#Run\nfunc Run() string {\n\treturn \"fabricated\"\n}\n```\n",
			wantClean:          false,
			wantUnverifiedFile: "src/b/handler.go",
		},
		{
			name:                 "ambiguous basename#Run with out-of-bounds lines rejected as hallucinated symbol",
			mdx:                  "```go // handler.go#Run (L99 - L120)\nfunc Run() string {\n\treturn \"b\"\n}\n```\n",
			wantClean:            false,
			wantHallucinatedSyms: 1,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			report := verifyGrounding(tt.mdx, idx)
			assert.Equal(t, tt.wantClean, !groundingHasHallucination(report))
			assert.Len(t, report.HallucinatedSymbols, tt.wantHallucinatedSyms)
			if tt.wantResolvedFile != "" {
				require.Len(t, report.GroundedSymbols, 1)
				assert.Equal(t, tt.wantResolvedFile, report.GroundedSymbols[0].ResolvedFile)
			}
			if tt.wantUnverifiedFile != "" {
				require.Len(t, report.UnverifiedSnippets, 1)
				assert.Equal(t, tt.wantUnverifiedFile, report.UnverifiedSnippets[0].File)
			}
		})
	}

	t.Run("missing archive file fails closed when archive backend is active", func(t *testing.T) {
		idxWithMissing := cognitive.GroundingIndex{
			Paths: []string{"src/a.go", "src/missing.go"},
			FileContents: map[string]string{
				"src/a.go": "package a\n",
			},
		}
		report := verifyGrounding("See [m](code:src/missing.go:L1-L2)\n\n```go // src/missing.go\npackage m\n```\n", idxWithMissing)
		assert.True(t, groundingHasHallucination(report))
		assert.Len(t, report.UnverifiedSnippets, 2)
	})

	t.Run("oversized Dart class with inline comments and annotations hydrates without duplicating lines", func(t *testing.T) {
		var sb strings.Builder
		sb.WriteString("part of 'strings.g.dart';\n\n")
		sb.WriteString("class TranslationsAr extends Translations {\n")
		sb.WriteString("  /// Metadata for translations.\n")
		sb.WriteString("  @override\n")
		sb.WriteString("  final String meta = 'ar';\n")
		sb.WriteString("  late final TranslationsAr _root = this; // ignore: unused_field\n")
		sb.WriteString("  @override\n")
		sb.WriteString("  TranslationsAr copyWith() => TranslationsAr();\n")
		sb.WriteString("  @override\n")
		sb.WriteString("  String get appName => 'LocalSend';\n")
		for i := 0; i < 45; i++ {
			sb.WriteString("  @override\n")
			sb.WriteString(fmt.Sprintf("  late final Section sec%02d = Section._(_root);\n", i))
		}
		sb.WriteString("}\n")
		dartSrc := sb.String()
		totalLines := len(strings.Split(strings.TrimRight(dartSrc, "\n"), "\n"))

		const filePath = "app/lib/gen/strings_ar.g.dart"
		dartIdx := cognitive.GroundingIndex{
			Paths: []string{filePath},
			SymbolsByFile: map[string][]cognitive.SymbolEntry{
				filePath: {{Name: "TranslationsAr", Kind: "type", StartLine: 3, EndLine: totalLines, Exported: true}},
			},
			FileContents: map[string]string{filePath: dartSrc},
		}
		astOutlineFn, syntaxValidFn := buildTreeSitterHydrationHooks(context.Background())
		resolver := func(_ int, relPath, symbol string, _, _ int) (string, int, int, bool) {
			lines := strings.Split(strings.TrimRight(dartSrc, "\n"), "\n")
			return strings.Join(lines[2:totalLines], "\n"), 3, totalLines, true
		}
		conv := pipeline.NewStandardConvergencePipeline(pipeline.StandardConvergenceConfig{
			DocPath:      "chapters/10.mdx",
			Refs:         []armor.ArmorFileRef{{Path: filePath}},
			CodeResolver: resolver,
			ASTOutline:   astOutlineFn,
			SyntaxValid:  syntaxValidFn,
			FenceAnchorStamper: func(mdx string) string {
				return stampFenceLineAnchors(mdx, dartIdx, func(p string) (string, bool) {
					v, ok := dartIdx.FileContents[p]
					return v, ok
				})
			},
		})

		draft := "# i18n\n\n```dart // [File 1#TranslationsAr:contract]\n```\n"
		res := conv.Execute(context.Background(), draft, nil, false)
		require.Empty(t, res.ValidationError)
		assert.Equal(t, 1, strings.Count(res.FinalContent, "late final TranslationsAr _root = this;"))
		assert.Equal(t, 1, strings.Count(res.FinalContent, "String get appName => 'LocalSend';"))
		assert.Equal(t, 1, strings.Count(res.FinalContent, "TranslationsAr copyWith() => TranslationsAr();"))

		rep := verifyGrounding(res.FinalContent, dartIdx)
		assert.False(t, groundingHasHallucination(rep), "unverified=%+v", rep.UnverifiedSnippets)
	})
}

func TestBuildGatewayVars_StylePack(t *testing.T) {
	strPtr := func(s string) *string { return &s }
	tests := []struct {
		name        string
		preset      string
		effectiveID string
		profile     map[string]any
		wantPackID  string
		wantHasSnap bool
	}{
		{
			name:        "forwards frozen snapshot from repoProfile on standard preset",
			preset:      "standard",
			profile:     map[string]any{"stylePackId": "official:engineer-notes@v1", "stylePackSnapshot": map[string]any{"id": "official:engineer-notes@v1"}},
			wantHasSnap: true,
		},
		{
			name:        "effective stylePackId overrides mismatched snapshot",
			preset:      "deep",
			effectiveID: "official:veteran-brief@v1",
			profile:     map[string]any{"stylePackId": "official:engineer-notes@v1", "stylePackSnapshot": map[string]any{"id": "official:engineer-notes@v1"}},
			wantPackID:  "official:veteran-brief@v1",
			wantHasSnap: false,
		},
		{
			name:    "cheatsheet preset suppresses StylePack forwarding",
			preset:  "cheatsheet",
			profile: map[string]any{"stylePackId": "official:engineer-notes@v1", "stylePackSnapshot": map[string]any{"id": "official:engineer-notes@v1"}},
		},
		{
			name:        "faithful preset suppresses StylePack forwarding",
			preset:      "faithful",
			effectiveID: "official:engineer-notes@v1",
			profile:     map[string]any{"stylePackId": "official:engineer-notes@v1"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			prep := &PrepareResult{}
			prep.Effective.TranscriptionPreset = strPtr(tt.preset)
			if tt.effectiveID != "" {
				prep.Effective.StylePackId = strPtr(tt.effectiveID)
			}
			prep.Doc.RepoProfile = tt.profile

			vars := buildGatewayVars(prep)(map[string]any{"content": "# Hello"})
			if tt.wantHasSnap {
				assert.Contains(t, vars, "stylePack")
				assert.NotContains(t, vars, "stylePackId")
			} else if tt.wantPackID != "" {
				assert.Equal(t, tt.wantPackID, vars["stylePackId"])
				assert.NotContains(t, vars, "stylePack")
			} else {
				assert.NotContains(t, vars, "stylePack")
				assert.NotContains(t, vars, "stylePackId")
			}
		})
	}
}

func TestRecordStyleSlopMetrics(t *testing.T) {
	label := "official:test-metrics-pack@v1"
	beforeCh := metrics.Get("transcription.style_slop.chapters{" + label + "}")
	beforeUnits := metrics.Get("transcription.style_slop.prose_units{" + label + "}")
	beforeNeg := metrics.Get("transcription.style_slop.neg_parallelism{" + label + "}")
	beforeBold := metrics.Get("transcription.style_slop.bold_run_gt3{" + label + "}")

	recordStyleSlopMetrics("Official:Test-Metrics-Pack@v1", armor.StyleSlopMetrics{
		ProseUnits:           420,
		NegParallelismCount:  2,
		PreachyTailCount:     1,
		FillerPhraseCount:    1,
		MaxBoldLeadBulletRun: 4,
	})

	assert.Equal(t, beforeCh+1, metrics.Get("transcription.style_slop.chapters{"+label+"}"))
	assert.Equal(t, beforeUnits+420, metrics.Get("transcription.style_slop.prose_units{"+label+"}"))
	assert.Equal(t, beforeNeg+2, metrics.Get("transcription.style_slop.neg_parallelism{"+label+"}"))
	assert.Equal(t, beforeBold+1, metrics.Get("transcription.style_slop.bold_run_gt3{"+label+"}"))
}
