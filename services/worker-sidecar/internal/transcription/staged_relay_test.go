package transcription

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/opengits/worker-sidecar/internal/archive"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type fakeGenLlm struct {
	fakeLlm
	object any
	genFn  func(out any) error
}

func (f *fakeGenLlm) Generate(ctx context.Context, purpose string, variables map[string]any, userId *string, out any) error {
	if f.genFn != nil {
		return f.genFn(out)
	}
	fence := "```"
	b := []byte(`{"title":"本章标题","sections":[` +
		`{"type":"intro","heading":"导语","content":"这是导语内容。"},` +
		`{"type":"prose","heading":"概念","content":"讲解内容。"},` +
		`{"type":"code","heading":"示例","content":"` + fence + `ts\nconst a = 1;\n` + fence + `"},` +
		`{"type":"summary","heading":"小结","content":"本章要点。"}],` +
		`"conceptAnchors":[{"term":"agent loop","translation":"智能体循环"}],` +
		`"coverage":{"sourceSections":4,"coveredSections":4}}`)
	return json.Unmarshal(b, out)
}

func relaySourceRaw() string {
	return relaySampleSource(3, 4)
}

func TestRunStagedRelayBodyHappyPath(t *testing.T) {
	web := &fakeWeb{prepare: readyPrep("", nil, false), valid: true}
	st := &fakeBodyStore{cas: true}
	deps := TranscriptionBodyDeps{
		Web:         web,
		PrepareFunc: web.Prepare,
		Llm:         &fakeGenLlm{},
		Store:       st,
	}
	_, err := RunStagedRelayBody(context.Background(), loadConfigFromEnv(), deps, "d1", "u1", "sha-x", "")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "source file empty or archive missing")
	assert.Empty(t, st.cleared, "relay must not touch document status")
	assert.Empty(t, st.saved, "relay must not checkpoint")
}

func TestRunStagedRelayBodyConvergenceAndFailClosed(t *testing.T) {
	setupArchive := func(t *testing.T, path string, raw string, lang *string) (Config, *PrepareResult) {
		t.Helper()
		tmpDir := t.TempDir()
		owner, repo, sha := "relayowner", "relayrepo", "sha123456"
		dir := archive.ArchiveDirFor(tmpDir, owner, repo, sha)
		fullPath := filepath.Join(dir, filepath.FromSlash(path))
		require.NoError(t, os.MkdirAll(filepath.Dir(fullPath), 0o755))
		require.NoError(t, os.WriteFile(fullPath, []byte(raw), 0o644))

		prep := readyPrep("", lang, false)
		prep.Model = "relay-model"
		prep.Doc.Path = path
		prep.Doc.Repository.Owner = owner
		prep.Doc.Repository.Repo = repo
		prep.Doc.Repository.Branch = "main"
		prep.Doc.Repository.GitSha = &sha

		cfg := loadConfigFromEnv()
		cfg.ArchiveRoot = tmpDir
		return cfg, prep
	}

	rawDoc := "# Intro\n\n## Concepts\n\nExplain config.\n\n## Example\n\n```ts\nconst a = 1;\n```\n\n## Summary\n\nDone.\n"

	t.Run("converges prose braces via HealSource and exposes resolved Lang", func(t *testing.T) {
		cfg, prep := setupArchive(t, "docs/guide.md", rawDoc, strPtr("zh-CN"))
		st := &fakeBodyStore{cas: true}
		llm := &fakeGenLlm{
			genFn: func(out any) error {
				fence := "```"
				b := []byte(`{"title":"入门指南","sections":[` +
					`{"type":"intro","heading":"导语","content":"这里解释配置 {key: val} 参数。"},` +
					`{"type":"prose","heading":"概念","content":"概念详情。"},` +
					`{"type":"code","heading":"示例","content":"` + fence + `ts\nconst a = 1;\n` + fence + `"},` +
					`{"type":"summary","heading":"小结","content":"总结内容。"}],` +
					`"conceptAnchors":[{"term":"config","translation":"配置"}],` +
					`"coverage":{"sourceSections":4,"coveredSections":4}}`)
				return json.Unmarshal(b, out)
			},
		}
		web := &fakeWeb{prepare: prep}
		res, err := RunStagedRelayBody(context.Background(), cfg, BodyDeps{PrepareFunc: web.Prepare, Llm: llm, Store: st}, "d1", "u1", "sha123456", "")
		require.NoError(t, err)
		assert.Equal(t, "zh-CN", res.Lang)
		assert.Equal(t, "relay-model", res.Model)
		assert.Contains(t, res.Mdx, "&#123;key: val&#125;")
		assert.NotContains(t, res.Mdx, "{key: val}")
		assert.Empty(t, llm.calls, "prose braces healed deterministically without mdx_repair")
	})

	t.Run("fails closed when compiled relay output has unrepairable JSX", func(t *testing.T) {
		cfg, prep := setupArchive(t, "docs/guide.md", rawDoc, strPtr("zh-CN"))
		st := &fakeBodyStore{cas: true}
		llm := &fakeGenLlm{
			fakeLlm: fakeLlm{text: "# Broken\n\n<CustomCard title=\"1\">"},
			genFn: func(out any) error {
				fence := "```"
				b := []byte(`{"title":"入门指南","sections":[` +
					`{"type":"intro","heading":"导语","content":"<CustomCard title=\"1\"> 未闭合。"},` +
					`{"type":"prose","heading":"概念","content":"概念说明。"},` +
					`{"type":"code","heading":"示例","content":"` + fence + `ts\nconst a = 1;\n` + fence + `"},` +
					`{"type":"summary","heading":"小结","content":"总结内容。"}],` +
					`"coverage":{"sourceSections":4,"coveredSections":4}}`)
				return json.Unmarshal(b, out)
			},
		}
		web := &fakeWeb{prepare: prep}
		_, err := RunStagedRelayBody(context.Background(), cfg, BodyDeps{PrepareFunc: web.Prepare, Llm: llm, Store: st}, "d1", "u1", "sha123456", "")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "staged-relay mdx convergence failed")
		assert.Contains(t, strings.Join(llm.calls, ","), "mdx_repair")
	})

	t.Run("fails closed on ungrounded fence path", func(t *testing.T) {
		cfg, prep := setupArchive(t, "docs/guide.md", rawDoc, strPtr("en"))
		st := &fakeBodyStore{cas: true}
		llm := &fakeGenLlm{
			genFn: func(out any) error {
				fence := "```"
				b := []byte(`{"title":"Guide","sections":[` +
					`{"type":"intro","heading":"Intro","content":"Overview paragraph."},` +
					`{"type":"prose","heading":"Concepts","content":"Key ideas."},` +
					`{"type":"code","heading":"Example","content":"` + fence + `ts // src/nonexistent_ghost.ts\nconst a = 1;\n` + fence + `"},` +
					`{"type":"summary","heading":"Summary","content":"Closing remarks."}],` +
					`"coverage":{"sourceSections":4,"coveredSections":4}}`)
				return json.Unmarshal(b, out)
			},
		}
		web := &fakeWeb{prepare: prep}
		_, err := RunStagedRelayBody(context.Background(), cfg, BodyDeps{PrepareFunc: web.Prepare, Llm: llm, Store: st}, "d1", "u1", "sha123456", "")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "staged-relay grounding hallucination persists")
	})

	t.Run("fails closed on residual code slot", func(t *testing.T) {
		cfg, prep := setupArchive(t, "docs/guide.md", rawDoc, strPtr("en"))
		st := &fakeBodyStore{cas: true}
		llm := &fakeGenLlm{
			genFn: func(out any) error {
				fence := "```"
				b := []byte(`{"title":"Guide","sections":[` +
					`{"type":"intro","heading":"Intro","content":"Overview paragraph."},` +
					`{"type":"prose","heading":"Concepts","content":"Key ideas."},` +
					`{"type":"code","heading":"Example","content":"` + fence + `ts\n<!-- CODE_SLOT -->\n` + fence + `"},` +
					`{"type":"summary","heading":"Summary","content":"Closing remarks."}],` +
					`"coverage":{"sourceSections":4,"coveredSections":4}}`)
				return json.Unmarshal(b, out)
			},
		}
		web := &fakeWeb{prepare: prep}
		_, err := RunStagedRelayBody(context.Background(), cfg, BodyDeps{PrepareFunc: web.Prepare, Llm: llm, Store: st}, "d1", "u1", "sha123456", "")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "staged-relay residual code slots")
	})
}

func TestRelayGlossarySection(t *testing.T) {
	empty := relayGlossarySection(nil)
	assert.Contains(t, empty, "全书术语表暂空")
	filled := relayGlossarySection([]string{"智能体循环", "工具调用"})
	assert.Contains(t, filled, "全书术语表（译法必须与此一致")
	assert.Contains(t, filled, "- 智能体循环\n- 工具调用")
}
