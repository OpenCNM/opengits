package ingest

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"testing"

	"github.com/opengits/worker-sidecar/internal/cognitive"
	"github.com/opengits/worker-sidecar/internal/mdpat"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type gitNodeJSON struct {
	Path string `json:"path"`
	Type string `json:"type"`
	Size int64  `json:"size"`
}

func readTestDataFile(rel string) ([]byte, error) {
	candidates := []string{
		rel,
		filepath.Join("..", "..", rel),
		filepath.Join("services", "worker-sidecar", rel),
		filepath.Join("/app", rel),
		filepath.Join("/src", "services", "worker-sidecar", rel),
	}
	for _, c := range candidates {
		if b, err := os.ReadFile(c); err == nil {
			return b, nil
		}
	}
	return nil, os.ErrNotExist
}

func TestIngestProfileDecisions_TableDriven(t *testing.T) {
	patterns := DefaultPatterns()

	cases := []struct {
		name         string
		nodes        []GitNode
		truncated    bool
		wantMode     string
		wantScale    string
		wantRepoType string
	}{
		{
			name: "pure docs repository",
			nodes: []GitNode{
				{Path: "README.md", Type: "blob", Size: 1200},
				{Path: "docs/01-intro.md", Type: "blob", Size: 2400},
				{Path: "docs/02-guide.md", Type: "blob", Size: 3100},
			},
			wantMode:     "text_only",
			wantScale:    "normal",
			wantRepoType: "notebook",
		},
		{
			name: "pure code repository",
			nodes: []GitNode{
				{Path: "README.md", Type: "blob", Size: 800},
				{Path: "src/main.go", Type: "blob", Size: 1500},
				{Path: "src/router.go", Type: "blob", Size: 2200},
				{Path: "src/store.go", Type: "blob", Size: 3000},
				{Path: "src/handler.go", Type: "blob", Size: 1800},
			},
			wantMode:  "code_only",
			wantScale: "normal",
		},
		{
			name: "hybrid docs and code repository",
			nodes: []GitNode{
				{Path: "README.md", Type: "blob", Size: 1000},
				{Path: "docs/architecture.md", Type: "blob", Size: 2500},
				{Path: "docs/api.md", Type: "blob", Size: 2200},
				{Path: "docs/deploy.md", Type: "blob", Size: 1800},
				{Path: "src/index.ts", Type: "blob", Size: 1400},
				{Path: "src/server.ts", Type: "blob", Size: 2000},
				{Path: "src/client.ts", Type: "blob", Size: 1900},
			},
			wantMode:  "hybrid",
			wantScale: "normal",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotMode := patterns.ComputeIngestMode(tc.nodes, "")
			assert.Equal(t, tc.wantMode, gotMode.Mode)

			gotScale := patterns.ComputeRepoScale(tc.nodes)
			assert.Equal(t, tc.wantScale, gotScale.Scale)
			assert.Equal(t, len(tc.nodes), gotScale.TotalFiles)

			gotProf := patterns.SniffRepo(tc.nodes, tc.truncated)
			assert.NotEmpty(t, gotProf.Tier)
			if tc.wantRepoType != "" {
				assert.Equal(t, tc.wantRepoType, gotProf.RepoType)
			}
		})
	}
}

func TestExtractExtensionParity(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{name: "standard markdown path", in: "a/b.md", want: ".md"},
		{name: "file with no extension", in: "README", want: ""},
		{name: "dotfile without extension", in: ".gitignore", want: ""},
		{name: "hidden file with typescript extension", in: "dir/.hidden.ts", want: ".ts"},
		{name: "double extension returns last", in: "x.tar.gz", want: ".gz"},
		{name: "empty string", in: "", want: ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := mdpat.ExtractExtension(tt.in)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestRE2CompatibilityOfExportedPatterns(t *testing.T) {
	patterns := DefaultPatterns()
	tests := []struct {
		name     string
		patterns []*regexp.Regexp
	}{
		{name: "1.16.2.1 translationDir group", patterns: patterns.Sniffer.translationDir},
		{name: "1.16.2.1 docRootDir group", patterns: patterns.Sniffer.docRootDir},
		{name: "1.16.2.1 nonContentDir group", patterns: patterns.nonContentDir},
		{name: "1.16.2.1 nonContentFile group", patterns: patterns.nonContentFile},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.NotEmpty(t, tt.patterns, "critical pattern group empty — RE2 compile failure")
		})
	}
}

func TestApplyEnvelopeProfileExtrasPreservesLocalizedDescriptions(t *testing.T) {
	tests := []struct {
		name        string
		rawProfile  string
		wantDesc    string
		wantDescZh  string
		wantDescEn  string
		wantQueueId string
	}{
		{
			name:        "preserves bilingual descriptions and queue id",
			rawProfile:  `{"description":"Rune: Native UI framework","descriptionZh":"Rune：原生 UI 框架","descriptionEn":"Rune: Native UI framework","officialFreeQueueId":"req_123"}`,
			wantDesc:    "Rune: Native UI framework",
			wantDescZh:  "Rune：原生 UI 框架",
			wantDescEn:  "Rune: Native UI framework",
			wantQueueId: "req_123",
		},
		{
			name:       "ignores blank description fields",
			rawProfile: `{"description":"   ","descriptionZh":"","descriptionEn":"Fast UI engine"}`,
			wantDescEn: "Fast UI engine",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := map[string]any{}
			applyEnvelopeProfileExtras(m, EnvelopeOptions{
				RepoProfile: json.RawMessage(tt.rawProfile),
			}, "", "ed_fq_12345678")
			if tt.wantDesc != "" {
				assert.Equal(t, tt.wantDesc, m["description"])
			} else {
				_, exists := m["description"]
				assert.False(t, exists)
			}
			if tt.wantDescZh != "" {
				assert.Equal(t, tt.wantDescZh, m["descriptionZh"])
			} else {
				_, exists := m["descriptionZh"]
				assert.False(t, exists)
			}
			if tt.wantDescEn != "" {
				assert.Equal(t, tt.wantDescEn, m["descriptionEn"])
			}
			if tt.wantQueueId != "" {
				assert.Equal(t, tt.wantQueueId, m["officialFreeQueueId"])
			}
		})
	}
}

func TestMergeProvidedProfilePreservesDocCodeRatioAndRepoType(t *testing.T) {
	ruleRatio := DocCodeRatio{
		DocFiles:       4,
		CodeFiles:      120,
		OtherFiles:     10,
		TotalFiles:     134,
		Ratio:          0.03,
		CodeBytes:      48000,
		DocBytes:       2400,
		CodeExtensions: map[string]int{".rs": 120},
		DocExtensions:  map[string]int{".md": 4},
	}
	rule := SniffProfile{
		Tier:         "D",
		RepoType:     "codebase",
		IngestMode:   "code_only",
		DocCodeRatio: ruleRatio,
	}

	tests := []struct {
		name     string
		provided *envelopeRepoProfile
		want     DocCodeRatio
		wantType string
	}{
		{
			name: "partial envelope omitting DocCodeRatio and RepoType preserves rule metrics",
			provided: &envelopeRepoProfile{
				SniffProfile: SniffProfile{
					Tier:       "D",
					IngestMode: "code_only",
				},
			},
			want:     ruleRatio,
			wantType: "codebase",
		},
		{
			name: "envelope with existing DocCodeRatio preserves counts and backfills missing bytes and ext maps",
			provided: &envelopeRepoProfile{
				SniffProfile: SniffProfile{
					Tier:       "D",
					RepoType:   "codebase",
					IngestMode: "code_only",
					DocCodeRatio: DocCodeRatio{
						DocFiles:   4,
						CodeFiles:  120,
						TotalFiles: 124,
						Ratio:      0.032,
					},
				},
			},
			want: DocCodeRatio{
				DocFiles:       4,
				CodeFiles:      120,
				TotalFiles:     124,
				Ratio:          0.032,
				CodeBytes:      48000,
				DocBytes:       2400,
				CodeExtensions: map[string]int{".rs": 120},
				DocExtensions:  map[string]int{".md": 4},
			},
			wantType: "codebase",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := mergeProvidedProfile(tt.provided, rule)
			assert.Equal(t, tt.want, got.DocCodeRatio)
			assert.Equal(t, tt.wantType, got.RepoType)
		})
	}
}

func TestApplyEnvelopeProfileExtrasConvergence(t *testing.T) {
	tests := []struct {
		name              string
		opts              EnvelopeOptions
		wantFocus         any
		wantIntent        any
		wantCustomPrompt  any
		wantHasCodebase   bool
		wantHasMacro      bool
		wantFingerprintOf string
	}{
		{
			name: "preserves focusSummary, intentMode, customPrompt, codebaseProfile, macroTopology from repoProfile",
			opts: EnvelopeOptions{
				TargetLanguage: "zh-CN",
				RepoProfile: json.RawMessage(`{
					"focusSummary":"聚焦 Rust 工具运行时",
					"intentMode":"thematic_slice",
					"customPrompt":"重点分析沙箱执行",
					"codebaseProfile":{"framework":"Tokio","primaryLanguages":["Rust"]},
					"macroTopology":{"layers":["core","cli"]}
				}`),
			},
			wantFocus:         "聚焦 Rust 工具运行时",
			wantIntent:        "thematic_slice",
			wantCustomPrompt:  "重点分析沙箱执行",
			wantHasCodebase:   true,
			wantHasMacro:      true,
			wantFingerprintOf: "重点分析沙箱执行",
		},
		{
			name: "options override repoProfile while draftOutline backfills missing fields",
			opts: EnvelopeOptions{
				TargetLanguage: "zh-CN",
				FocusSummary:   "顶层焦点摘要",
				RepoProfile:    json.RawMessage(`{"focusSummary":"旧摘要","intentMode":"full_repo"}`),
				DraftOutline:   json.RawMessage(`{"focusSummary":"草稿摘要","intentMode":"thematic_slice","customPrompt":"草稿补充"}`),
			},
			wantFocus:         "顶层焦点摘要",
			wantIntent:        "full_repo",
			wantCustomPrompt:  "草稿补充",
			wantFingerprintOf: "草稿补充",
		},
		{
			name: "reads diagnostics intentMode when top-level intentMode omitted",
			opts: EnvelopeOptions{
				DraftOutline: json.RawMessage(`{"focusSummary":"诊断焦点","stats":{"diagnostics":{"intentMode":"thematic_slice"}}}`),
			},
			wantFocus:  "诊断焦点",
			wantIntent: "thematic_slice",
		},
		{
			name: "persists top-level options.macroTopology even when repoProfile omits it",
			opts: EnvelopeOptions{
				TargetLanguage: "zh-CN",
				MacroTopology:  json.RawMessage(`{"scale":1,"nodes":[{"id":"sub-core","name":"core"}],"edges":[{"from":"sub-cli","to":"sub-core","weight":3}]}`),
				RepoProfile:    json.RawMessage(`{"ingestMode":"hybrid"}`),
			},
			wantHasMacro: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := map[string]any{}
			applyEnvelopeProfileExtras(m, tt.opts, "", "ed_fq_abc")
			assert.Equal(t, tt.wantFocus, m["focusSummary"])
			assert.Equal(t, tt.wantIntent, m["intentMode"])
			assert.Equal(t, tt.wantCustomPrompt, m["transcriptionPrompt"])
			if tt.wantHasCodebase {
				assert.NotNil(t, m["codebaseProfile"])
			}
			if tt.wantHasMacro {
				assert.NotNil(t, m["macroTopology"])
			}
			if tt.wantFingerprintOf != "" {
				assert.NotEmpty(t, m["editionFingerprint"])
			}
		})
	}
}

func TestApplyEnvelopeProfileExtras_BookBrief(t *testing.T) {
	const draftWithBrief = `{"intentMode":"thematic_slice","bookBrief":{"architectPersona":"C 系统架构师","macroThesis":"极简克制设计","evaluationAxes":["内存布局","抽象边界"],"evidencePreference":"data_contracts","chapterLensProtocol":["反例","源码","取舍"],"openingDirective":"立总纲","closingDirective":"收决策矩阵"}}`
	tests := []struct {
		name      string
		draft     string
		brief     string
		wantBrief any
	}{
		{
			name:  "outline brief is stored with every directive",
			draft: draftWithBrief,
			wantBrief: &cognitive.BookNarrativeBrief{
				ArchitectPersona:    "C 系统架构师",
				MacroThesis:         "极简克制设计",
				EvaluationAxes:      []string{"内存布局", "抽象边界"},
				EvidencePreference:  "data_contracts",
				ChapterLensProtocol: []string{"反例", "源码", "取舍"},
				OpeningDirective:    "立总纲",
				ClosingDirective:    "收决策矩阵",
			},
		},
		{
			name:  "an outline without a brief leaves the profile key absent",
			draft: `{"intentMode":"thematic_slice"}`,
		},
		{
			name:      "a brief supplied on the envelope wins over the draft's",
			draft:     draftWithBrief,
			brief:     `{"architectPersona":"安全审计讲述者","macroThesis":"信任边界"}`,
			wantBrief: map[string]any{"architectPersona": "安全审计讲述者", "macroThesis": "信任边界"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := map[string]any{}
			applyEnvelopeProfileExtras(m, EnvelopeOptions{
				TargetLanguage: "zh-CN",
				DraftOutline:   json.RawMessage(tt.draft),
				BookBrief:      json.RawMessage(tt.brief),
			}, "", "ed_test")

			if tt.wantBrief == nil {
				assert.NotContains(t, m, "bookBrief")
				return
			}
			assert.Equal(t, tt.wantBrief, m["bookBrief"])
		})
	}
}

func TestApplyEnvelopeProfileExtras_StylePack(t *testing.T) {
	const snapJSON = `{"version":1,"id":"official:engineer-notes@v1","name":"工程师手记"}`
	tests := []struct {
		name             string
		preset           string
		edition          string
		stylePackID      string
		styleSnap        string
		seedProfile      map[string]any
		wantID           string
		wantHasSnap      bool
		wantEditionLabel string
	}{
		{
			name:        "standard preset persists canonical stylePackId and frozen snapshot",
			preset:      "standard",
			stylePackID: "official:engineer-notes@v1",
			styleSnap:   snapJSON,
			wantID:      "official:engineer-notes@v1",
			wantHasSnap: true,
		},
		{
			name:             "standard new edition derives default editionLabel from StylePack name",
			preset:           "standard",
			edition:          "ed_abc123",
			stylePackID:      "official:engineer-notes@v1",
			styleSnap:        snapJSON,
			wantID:           "official:engineer-notes@v1",
			wantHasSnap:      true,
			wantEditionLabel: "工程师手记",
		},
		{
			name:             "deep new edition combines preset and StylePack name in default editionLabel",
			preset:           "deep",
			edition:          "ed_def456",
			stylePackID:      "official:engineer-notes@v1",
			styleSnap:        snapJSON,
			wantID:           "official:engineer-notes@v1",
			wantHasSnap:      true,
			wantEditionLabel: "深度剖析 · 工程师手记",
		},
		{
			name:        "cheatsheet preset strips stylePackId and stale snapshot",
			preset:      "cheatsheet",
			stylePackID: "official:engineer-notes@v1",
			styleSnap:   snapJSON,
			seedProfile: map[string]any{"stylePackId": "official:engineer-notes@v1", "stylePackSnapshot": map[string]any{"id": "x"}},
			wantID:      "",
			wantHasSnap: false,
		},
		{
			name:        "faithful preset strips stylePackId and snapshot",
			preset:      "faithful",
			stylePackID: "official:veteran-brief@v1",
			styleSnap:   snapJSON,
			wantID:      "",
			wantHasSnap: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := map[string]any{}
			for k, v := range tt.seedProfile {
				m[k] = v
			}
			applyEnvelopeProfileExtras(m, EnvelopeOptions{
				TranscriptionPreset: tt.preset,
				StylePackId:         tt.stylePackID,
				StylePackSnapshot:   json.RawMessage(tt.styleSnap),
			}, "", tt.edition)
			if tt.wantID == "" {
				assert.NotContains(t, m, "stylePackId")
			} else {
				assert.Equal(t, tt.wantID, m["stylePackId"])
			}
			if tt.wantHasSnap {
				assert.Contains(t, m, "stylePackSnapshot")
			} else {
				assert.NotContains(t, m, "stylePackSnapshot")
			}
			if tt.wantEditionLabel != "" {
				assert.Equal(t, tt.wantEditionLabel, m["editionLabel"])
			}
		})
	}
}

func TestBuildSnapshotsFromCustomOutline_ChapterRoles(t *testing.T) {
	tests := []struct {
		name       string
		outline    string
		wantRoles  []string
		wantTheses []string
		wantParts  []string
		wantFiles  [][]string
	}{
		{
			name:       "role and thesis travel into the snapshot next to the part title",
			outline:    `[{"name":"第 1 章: 设计美学总纲","summary":"确立全书公理","partTitle":"Part 1: 总纲","chapterRole":"opening_thesis","thesisRole":"立三条核心公理","files":[{"path":"src/sds.h","companionFiles":["src/sds.c"]}]},{"name":"第 2 章: 取舍","summary":"收束取舍","chapterRole":"closing_synthesis","thesisRole":"收束为取舍清单","files":[{"path":"src/sds.c"}]}]`,
			wantRoles:  []string{"opening_thesis", "closing_synthesis"},
			wantTheses: []string{"立三条核心公理", "收束为取舍清单"},
			wantParts:  []string{"Part 1: 总纲", ""},
			wantFiles:  [][]string{{"src/sds.h", "src/sds.c"}, {"src/sds.c"}},
		},
		{
			name:       "an outline without roles invents none",
			outline:    `[{"name":"第 1 章: 入门","summary":"起步","files":[{"path":"src/sds.h"}]}]`,
			wantRoles:  []string{""},
			wantTheses: []string{""},
			wantParts:  []string{""},
			wantFiles:  [][]string{{"src/sds.h"}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cats, ok := parseCustomOutline([]byte(tt.outline))
			require.True(t, ok)

			snaps := buildSnapshotsFromCustomOutline(cats, nil, map[string]bool{"src/sds.h": true, "src/sds.c": true})

			require.Len(t, snaps, len(tt.wantRoles))
			for i, snap := range snaps {
				assert.Equal(t, tt.wantRoles[i], snap.ChapterRole, "chapter %d role", i+1)
				assert.Equal(t, tt.wantTheses[i], snap.ThesisRole, "chapter %d thesis", i+1)
				assert.Equal(t, tt.wantParts[i], snap.PartTitle, "chapter %d part title", i+1)
				assert.Equal(t, tt.wantFiles[i], snap.Files, "chapter %d files", i+1)
			}
		})
	}
}
