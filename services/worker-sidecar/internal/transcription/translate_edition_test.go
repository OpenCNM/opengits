package transcription

import (
	"context"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/opengits/worker-sidecar/internal/doc"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type fakeTranslateBodyStore struct {
	*fakeBodyStore
	sources map[string]struct {
		content string
		status  string
		err     error
	}
	recordedHashes map[string]string
}

func (f *fakeTranslateBodyStore) GetTranslatedSourceDocument(_ context.Context, sourceRepoID, docPath string) (string, string, error) {
	if entry, ok := f.sources[sourceRepoID+":"+docPath]; ok {
		return entry.content, entry.status, entry.err
	}
	return "", "", nil
}

func (f *fakeTranslateBodyStore) RecordTranslatedSourceHash(_ context.Context, targetRepoID, docPath, sourceHash string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.recordedHashes == nil {
		f.recordedHashes = make(map[string]string)
	}
	f.recordedHashes[targetRepoID+":"+docPath] = sourceHash
	return nil
}

type fakeTranslationFastQueue struct {
	*fakeTranscriptionQueue
	fastClaims [][]TranscriptionClaim
}

func (f *fakeTranslationFastQueue) ClaimNextTranslationJobs(_ context.Context, limit int) ([]TranscriptionClaim, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.fastClaims) == 0 {
		return nil, nil
	}
	c := f.fastClaims[0]
	f.fastClaims = f.fastClaims[1:]
	if limit > 0 && len(c) > limit {
		f.fastClaims = append([][]TranscriptionClaim{c[limit:]}, f.fastClaims...)
		c = c[:limit]
	}
	return c, nil
}

func makeTranslatedEditionPrep(t *testing.T, virtual bool, repoProfile map[string]any, targetLang string) *PrepareResult {
	t.Helper()
	lang := targetLang
	p := &PrepareResult{
		Outcome:     "ready",
		Fingerprint: "fp-translate-1",
	}
	p.Doc.ID = "doc-target-1"
	p.Doc.RepositoryID = "repo-target-1"
	p.Doc.Path = "chapters/01-architecture.mdx"
	p.Doc.Title = "01 Architecture"
	p.Doc.VirtualChapter = virtual
	p.Doc.RepoProfile = repoProfile
	p.Effective.TargetLanguage = &lang
	return p
}

func TestFreezeAndRehydrateFencedCodeSlots(t *testing.T) {
	tests := []struct {
		name             string
		sourceMDX        string
		translatedMasked string
		wantSlots        []string
		wantContains     []string
		wantNotContains  []string
		wantMissing      []int
	}{
		{
			name: "multi-language code fences freeze and rehydrate identically",
			sourceMDX: strings.Join([]string{
				"# Architecture Overview",
				"",
				"Intro prose.",
				"",
				"```ts",
				"const x = 1;",
				"export default x;",
				"```",
				"",
				"Middle prose.",
				"",
				"```go",
				"func main() {}",
				"```",
			}, "\n"),
			translatedMasked: strings.Join([]string{
				"# 架构概览",
				"",
				"简介正文。",
				"",
				"[[__OG_CODE_SLOT_0__]]",
				"",
				"中间段落。",
				"",
				"[[__OG_CODE_SLOT_1__]]",
			}, "\n"),
			wantSlots: []string{
				"```ts\nconst x = 1;\nexport default x;\n```",
				"```go\nfunc main() {}\n```",
			},
			wantContains: []string{
				"# 架构概览",
				"```ts\nconst x = 1;\nexport default x;\n```",
				"```go\nfunc main() {}\n```",
			},
			wantNotContains: []string{"[[__OG_CODE_SLOT_0__]]", "[[__OG_CODE_SLOT_1__]]"},
			wantMissing:     nil,
		},
		{
			name: "mermaid fence remains unfrozen for label localization",
			sourceMDX: strings.Join([]string{
				"# Flow",
				"",
				"```mermaid",
				"flowchart LR",
				"  A[Client] --> B[Server]",
				"```",
				"",
				"```py",
				"print('ok')",
				"```",
			}, "\n"),
			translatedMasked: strings.Join([]string{
				"# 流程",
				"",
				"```mermaid",
				"flowchart LR",
				"  A[客户端] --> B[服务端]",
				"```",
				"",
				"[[__OG_CODE_SLOT_0__]]",
			}, "\n"),
			wantSlots: []string{
				"```py\nprint('ok')\n```",
			},
			wantContains: []string{
				"A[客户端] --> B[服务端]",
				"```py\nprint('ok')\n```",
			},
			wantNotContains: []string{"[[__OG_CODE_SLOT_0__]]"},
			wantMissing:     nil,
		},
		{
			name: "stray inline backticks around slot sentinel are unwrapped cleanly",
			sourceMDX: strings.Join([]string{
				"Lead.",
				"",
				"```rust",
				"fn ok() {}",
				"```",
			}, "\n"),
			translatedMasked: "译文开始。`[[__OG_CODE_SLOT_0__]]`译文结束。",
			wantSlots:        []string{"```rust\nfn ok() {}\n```"},
			wantContains: []string{
				"译文开始。",
				"```rust\nfn ok() {}\n```",
				"译文结束。",
			},
			wantNotContains: []string{"`[[", "]]`", "`\n\n```rust"},
			wantMissing:     nil,
		},
		{
			name: "omitted slot is reported for retry or fail-closed",
			sourceMDX: strings.Join([]string{
				"One.",
				"",
				"```ts",
				"const a = 1;",
				"```",
				"",
				"```go",
				"var b = 2",
				"```",
			}, "\n"),
			translatedMasked: "译文只保留了 [[__OG_CODE_SLOT_0__]] 漏了第二个。",
			wantSlots: []string{
				"```ts\nconst a = 1;\n```",
				"```go\nvar b = 2\n```",
			},
			wantContains: []string{"```ts\nconst a = 1;\n```"},
			wantMissing:  []int{1},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			frozen, slots := FreezeFencedCodeSlots(tc.sourceMDX)
			assert.Equal(t, tc.wantSlots, slots)
			if len(slots) > 0 {
				assert.Contains(t, frozen, "[[__OG_CODE_SLOT_0__]]")
			}

			rehydrated, missing := RehydrateFencedCodeSlots(tc.translatedMasked, slots)
			assert.Equal(t, tc.wantMissing, missing)
			for _, substr := range tc.wantContains {
				assert.Contains(t, rehydrated, substr)
			}
			for _, bad := range tc.wantNotContains {
				assert.NotContains(t, rehydrated, bad)
			}
		})
	}
}

func TestEditionTranslateStrategyDispatchAndExecution(t *testing.T) {
	t.Run("dispatcher selects edition_translate ahead of virtual_code_chapter", func(t *testing.T) {
		dispatcher := DefaultTranscriptionStrategyDispatcher()
		require.NotNil(t, dispatcher)

		tests := []struct {
			name             string
			prep             *PrepareResult
			expectedStrategy string
		}{
			{
				name: "translated virtual code chapter intercepts before virtualCodeChapterStrategy",
				prep: makeTranslatedEditionPrep(t, true, map[string]any{
					"translationOfRepositoryId": "repo-mother-1",
					"targetLanguage":            "en",
				}, "en"),
				expectedStrategy: "edition_translate",
			},
			{
				name:             "non-translated virtual code chapter still routes to virtualCodeChapterStrategy",
				prep:             makeTranslatedEditionPrep(t, true, map[string]any{}, "en"),
				expectedStrategy: "virtual_code_chapter",
			},
		}

		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				var matched string
				for _, s := range dispatcher.strategies {
					if s.Match(TranscriptionExecutionContext{Prep: tc.prep}) {
						matched = s.Name()
						break
					}
				}
				assert.Equal(t, tc.expectedStrategy, matched)
			})
		}
	})

	t.Run("Execute handles deferred mother, retry recovery, and clean stamp", func(t *testing.T) {
		sourceMDX := strings.Join([]string{
			"# Request Lifecycle",
			"",
			"Incoming HTTP requests hit the router.",
			"",
			"```ts",
			"export function handle(req: Request) {",
			"  return new Response('ok');",
			"}",
			"```",
		}, "\n")

		tests := []struct {
			name            string
			sourceStatus    string
			sourceContent   string
			llmFn           func(attempt int, vars map[string]any) (LlmTextResult, error)
			wantOutcome     BodyOutcome
			wantLevel       string
			wantErr         bool
			wantContains    string
			wantErrContains string
		}{
			{
				name:          "defers when mother chapter is still processing",
				sourceStatus:  DocStatusProcessing,
				sourceContent: "",
				wantOutcome:   BodyDeferred,
				wantErr:       true,
			},
			{
				name:          "succeeds and freezes/rehydrates code block setting translated generation level",
				sourceStatus:  DocStatusProcessed,
				sourceContent: sourceMDX,
				llmFn: func(_ int, vars map[string]any) (LlmTextResult, error) {
					assert.NotContains(t, vars["content"], "new Response('ok')")
					return LlmTextResult{
						Text:         "===CONTENT_BEGIN===\n# 请求生命周期\n\n进入系统的 HTTP 请求先到达路由器。\n\n[[__OG_CODE_SLOT_0__]]\n===CONTENT_END===",
						FinishReason: "stop",
					}, nil
				},
				wantOutcome:  BodyDone,
				wantLevel:    doc.GenerationLevelTranslated,
				wantContains: "return new Response('ok');",
			},
			{
				name:          "fails closed when retry also omits frozen code slot",
				sourceStatus:  DocStatusProcessed,
				sourceContent: sourceMDX,
				llmFn: func(_ int, _ map[string]any) (LlmTextResult, error) {
					return LlmTextResult{
						Text:         "===CONTENT_BEGIN===\n# 请求生命周期\n\n代码槽位被丢弃了。\n===CONTENT_END===",
						FinishReason: "stop",
					}, nil
				},
				wantOutcome:     BodyFailed,
				wantErr:         true,
				wantErrContains: "dropped frozen code slots",
			},
		}

		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				prep := makeTranslatedEditionPrep(t, true, map[string]any{
					"translationOfRepositoryId": "repo-mother-1",
					"targetLanguage":            "zh-CN",
				}, "zh-CN")

				store := &fakeTranslateBodyStore{
					fakeBodyStore: &fakeBodyStore{cas: true},
					sources: map[string]struct {
						content string
						status  string
						err     error
					}{
						"repo-mother-1:chapters/01-architecture.mdx": {
							content: tc.sourceContent,
							status:  tc.sourceStatus,
						},
					},
				}

				attempt := 0
				llm := &fakeLlm{
					fn: func(purpose string, vars map[string]any) (LlmTextResult, error) {
						attempt++
						if tc.llmFn != nil {
							return tc.llmFn(attempt, vars)
						}
						return LlmTextResult{}, nil
					},
				}

				env := TranscriptionExecutionContext{
					Prep:        prep,
					RequestedBy: "user-1",
					Reporter:    newProgressReporter(store, prep.Doc.ID, 0),
					Deps: BodyDeps{
						Store: store,
						Llm:   llm,
					},
				}

				outcome, content, err := (editionTranslateStrategy{}).Execute(context.Background(), env)
				assert.Equal(t, tc.wantOutcome, outcome)
				if tc.wantErr {
					require.Error(t, err)
					if tc.wantErrContains != "" {
						assert.Contains(t, err.Error(), tc.wantErrContains)
					}
					return
				}

				require.NoError(t, err)
				assert.Equal(t, tc.wantLevel, prep.GenerationLevel)
				assert.Contains(t, content, tc.wantContains)
				assert.NotContains(t, content, "[[__OG_CODE_SLOT_0__]]")
			})
		}
	})

	t.Run("chapter between 18KB and 28KB runs in single whole-chapter 1:1 LLM pass and injects glossary + hash", func(t *testing.T) {
		longProse := strings.Repeat("深入解析网关协议与会话调度流程的核心实现逻辑。", 320) // ~21.1KB UTF-8 (> 18KB, <= 28KB)
		sourceMDX := "# Core Architecture\n\n## Section One\n\nIntro\n\n## Section Two\n\nDetails\n\n## Section Three\n\n" + longProse + "\n\n```ts\nexport const x = 42;\n```\n"
		prep := makeTranslatedEditionPrep(t, true, map[string]any{
			"translationOfRepositoryId":        "repo-mother-1",
			"sourceRepositoryIdForTranslation": "repo-en-intermediate",
			"targetLanguage":                   "ja",
			"translationGlossary":              "- 会話パネル => セッションパネル",
		}, "ja")

		assert.Equal(t, []string{"repo-mother-1", "repo-en-intermediate"}, sourceTranslationRepoIDs(prep))

		store := &fakeTranslateBodyStore{
			fakeBodyStore: &fakeBodyStore{cas: true},
			sources: map[string]struct {
				content string
				status  string
				err     error
			}{
				"repo-mother-1:chapters/01-architecture.mdx": {
					content: sourceMDX,
					status:  DocStatusProcessed,
				},
			},
		}

		var seenGlossary any
		llm := &fakeLlm{
			fn: func(_ string, vars map[string]any) (LlmTextResult, error) {
				seenGlossary = vars["glossary"]
				return LlmTextResult{
					Text: strings.Join([]string{
						"===CONTENT_BEGIN===",
						"# コアアーキテクチャ",
						"",
						"## セクション1",
						"",
						"導入",
						"",
						"## セクション2",
						"",
						"詳細",
						"",
						"## セクション3",
						"",
						strings.Repeat("詳細な解説テキストと用語。", 220),
						"",
						"[[__OG_CODE_SLOT_0__]]",
						"===CONTENT_END===",
					}, "\n"),
					FinishReason: "stop",
				}, nil
			},
		}

		env := TranscriptionExecutionContext{
			Prep:        prep,
			RequestedBy: "user-1",
			Reporter:    newProgressReporter(store, prep.Doc.ID, 0),
			Deps: BodyDeps{
				Store: store,
				Llm:   llm,
			},
		}

		outcome, content, err := (editionTranslateStrategy{}).Execute(context.Background(), env)
		require.NoError(t, err)
		assert.Equal(t, BodyDone, outcome)
		assert.Equal(t, 1, llm.n, "expected single whole-chapter LLM pass for ~21KB masked chapter")
		assert.Equal(t, "- 会話パネル => セッションパネル", seenGlossary)
		assert.Contains(t, content, "export const x = 42;")
		assert.NotEmpty(t, store.recordedHashes["repo-target-1:chapters/01-architecture.mdx"])
	})
}

func TestVerifyTranslationStructure(t *testing.T) {
	baseSource := strings.Join([]string{
		"# Title",
		"## One",
		`<CodeAnchor path="a.ts" lines="1-10" />`,
		"## Two",
		`<CodeAnchor path="b.ts" lines="1-10" />`,
		"## Three",
		`<div data-layer="deep">deep</div>`,
		"## Four",
		strings.Repeat("Detailed source paragraph content. ", 30),
	}, "\n\n")

	tests := []struct {
		name       string
		source     string
		translated string
		wantDrift  bool
	}{
		{
			name:   "isomorphic 1:1 translation passes",
			source: baseSource,
			translated: strings.Join([]string{
				"# 标题",
				"## 第一节",
				`<CodeAnchor path="a.ts" lines="1-10" />`,
				"## 第二节",
				`<CodeAnchor path="b.ts" lines="1-10" />`,
				"## 第三节",
				`<div data-layer="deep">深入</div>`,
				"## 第四节",
				strings.Repeat("详尽的译文段落内容。", 30),
			}, "\n\n"),
			wantDrift: false,
		},
		{
			name:   "dropped CodeAnchor triggers retry hint",
			source: baseSource,
			translated: strings.Join([]string{
				"# 标题",
				"## 第一节",
				"## 第二节",
				`<CodeAnchor path="b.ts" lines="1-10" />`,
				"## 第三节",
				`<div data-layer="deep">深入</div>`,
				"## 第四节",
				strings.Repeat("详尽的译文段落内容。", 30),
			}, "\n\n"),
			wantDrift: true,
		},
		{
			name:   "collapsed subheadings trigger retry hint",
			source: baseSource,
			translated: strings.Join([]string{
				"# 标题",
				"## 唯一章节",
				`<CodeAnchor path="a.ts" lines="1-10" />`,
				`<CodeAnchor path="b.ts" lines="1-10" />`,
				`<div data-layer="deep">深入</div>`,
				strings.Repeat("详尽的译文段落内容。", 30),
			}, "\n\n"),
			wantDrift: true,
		},
		{
			name:       "severe length collapse triggers retry hint",
			source:     baseSource,
			translated: "# 标题\n\n## 1\n## 2\n## 3\n## 4\n<CodeAnchor path=\"a.ts\" />\n<CodeAnchor path=\"b.ts\" />\n<div data-layer=\"deep\">d</div>\n太短",
			wantDrift:  true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			hint := VerifyTranslationStructure(tc.source, tc.translated)
			if tc.wantDrift {
				assert.NotEmpty(t, hint)
			} else {
				assert.Empty(t, hint)
			}
		})
	}
}

func TestRunnerTranslationFastLaneConcurrency(t *testing.T) {
	claims := make([]TranscriptionClaim, 7)
	for i := range claims {
		claims[i] = TranscriptionClaim{
			ID:          strings.ReplaceAll("tr-job-X", "X", string(rune('1'+i))),
			DocumentID:  strings.ReplaceAll("tr-doc-X", "X", string(rune('1'+i))),
			RequestedBy: "user-1",
		}
	}

	q := &fakeTranslationFastQueue{
		fakeTranscriptionQueue: &fakeTranscriptionQueue{},
		fastClaims:             [][]TranscriptionClaim{claims},
	}

	var inFlight int32
	var maxSeen int32
	allStarted := make(chan struct{})
	release := make(chan struct{})
	var closeOnce sync.Once

	cfg := loadConfigFromEnv()
	cfg.TranscriptionConcurrency = 1
	runner := NewTranscriptionRunner(cfg, q)
	runner.SetBodyDeps(BodyDeps{
		PrepareFunc: func(_ context.Context, docId string, _ string, _ doc.PrepareOptions) (*PrepareResult, error) {
			cur := atomic.AddInt32(&inFlight, 1)
			for {
				prev := atomic.LoadInt32(&maxSeen)
				if cur <= prev || atomic.CompareAndSwapInt32(&maxSeen, prev, cur) {
					break
				}
			}
			if cur == 7 {
				closeOnce.Do(func() { close(allStarted) })
			}
			<-release
			atomic.AddInt32(&inFlight, -1)
			p := &PrepareResult{Outcome: "noop"}
			p.Doc.ID = docId
			return p, nil
		},
	})

	go runner.pumpTranslationsConcurrent(context.Background())

	select {
	case <-allStarted:
	case <-time.After(3 * time.Second):
		close(release)
		t.Fatal("timed out waiting for all 7 translation fast-lane workers to run concurrently")
	}
	close(release)
	runner.wg.Wait()
	assert.Equal(t, int32(7), atomic.LoadInt32(&maxSeen))
}
