package ingest

import (
	"encoding/json"
	"github.com/opengits/worker-sidecar/internal/mdpat"
	"os"
	"path/filepath"
	"regexp"
	"testing"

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

func TestIngestProfileGoldenParity(t *testing.T) {
	patterns := DefaultPatterns()
	raw, err := readTestDataFile("testdata/ingest-profile.golden.json")
	if err != nil {
		t.Skip("golden fixture missing (regen via 冻结手工维护契约（原 TS 生成脚本已退役）)")
	}
	var cases []struct {
		Name       string           `json:"name"`
		Nodes      []gitNodeJSON    `json:"nodes"`
		Truncated  bool             `json:"truncated"`
		IngestMode IngestModeResult `json:"ingestMode"`
		Scale      ScaleDecision    `json:"scale"`
		Profile    SniffProfile     `json:"profile"`
	}
	require.NoError(t, json.Unmarshal(raw, &cases))

	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			nodes := make([]GitNode, len(c.Nodes))
			for i, n := range c.Nodes {
				nodes[i] = GitNode{Path: n.Path, Type: n.Type, Size: n.Size}
			}

			gotMode := patterns.ComputeIngestMode(nodes, "")
			assert.Equal(t, c.IngestMode.Mode, gotMode.Mode)
			assert.Equal(t, c.IngestMode.DocCodeRatio.DocFiles, gotMode.DocCodeRatio.DocFiles)
			assert.Equal(t, c.IngestMode.DocCodeRatio.CodeFiles, gotMode.DocCodeRatio.CodeFiles)
			assert.Equal(t, c.IngestMode.DocCodeRatio.OtherFiles, gotMode.DocCodeRatio.OtherFiles)
			assert.Equal(t, c.IngestMode.DocCodeRatio.Ratio, gotMode.DocCodeRatio.Ratio)

			gotScale := patterns.ComputeRepoScale(nodes)
			assert.Equal(t, c.Scale.Scale, gotScale.Scale)
			assert.Equal(t, c.Scale.TotalFiles, gotScale.TotalFiles)
			assert.Equal(t, c.Scale.MaxDepth, gotScale.MaxDepth)

			gotProf := patterns.SniffRepo(nodes, c.Truncated)
			assert.Equal(t, c.Profile.Tier, gotProf.Tier)
			assert.Equal(t, c.Profile.RepoType, gotProf.RepoType)
			assert.Equal(t, derefStrPtr(c.Profile.TextRoot), derefStrPtr(gotProf.TextRoot))
			assert.Equal(t, derefStrPtr(c.Profile.AnswerFile), derefStrPtr(gotProf.AnswerFile))
			assert.Equal(t, len(c.Profile.TranslationRoots), len(gotProf.TranslationRoots))
			assert.Equal(t, len(c.Profile.ExcludeFromNav), len(gotProf.ExcludeFromNav))
			assert.Equal(t, len(c.Profile.GlobalAssets.Pdfs), len(gotProf.GlobalAssets.Pdfs))
			assert.Equal(t, len(c.Profile.GlobalAssets.BuildScripts), len(gotProf.GlobalAssets.BuildScripts))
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
