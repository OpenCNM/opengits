package storeutil

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type mockDBTX struct {
	lastSQL  string
	lastArgs []any
	execErr  error
}

func (m *mockDBTX) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	m.lastSQL = sql
	m.lastArgs = args
	return pgconn.NewCommandTag("UPDATE 1"), m.execErr
}

func (m *mockDBTX) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	return nil, errors.New("not implemented")
}

func (m *mockDBTX) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return nil
}

func TestFormatProgressPayload(t *testing.T) {
	payload, err := FormatProgressPayload("sniffing_ast", 45)
	require.NoError(t, err)

	var p ProgressInfo
	err = json.Unmarshal(payload, &p)
	require.NoError(t, err)

	assert.Equal(t, "sniffing_ast", p.Step)
	assert.Equal(t, 45, p.Progress)

	parsedTime, err := time.Parse(time.RFC3339, p.UpdatedAt)
	require.NoError(t, err)
	assert.WithinDuration(t, time.Now().UTC(), parsedTime, 2*time.Second)
}

func TestWithTxTimeoutNilPool(t *testing.T) {
	ctx := context.Background()
	err := WithTxTimeout(ctx, nil, 5*time.Second, func(tx pgx.Tx) error {
		return nil
	})
	assert.Error(t, err)
	assert.Equal(t, "database connection pool is nil", err.Error())
}

func TestWithTxNilPool(t *testing.T) {
	ctx := context.Background()
	err := WithTx(ctx, nil, func(tx pgx.Tx) error {
		return nil
	})
	assert.Error(t, err)
	assert.Equal(t, "database connection pool is nil", err.Error())
}

func TestLogSlowOp(t *testing.T) {
	LogSlowOp(100*time.Millisecond, "fast_query", time.Now())
	LogSlowOp(1*time.Nanosecond, "slow_query", time.Now().Add(-10*time.Millisecond))
}

func TestIsTranslatedRepoProfile(t *testing.T) {
	tests := []struct {
		name string
		raw  []byte
		want bool
	}{
		{name: "nil profile", raw: nil, want: false},
		{name: "empty object", raw: []byte(`{}`), want: false},
		{name: "blank translation root", raw: []byte(`{"translationOfRepositoryId":"  "}`), want: false},
		{name: "mother link present", raw: []byte(`{"translationOfRepositoryId":"repo-mother-1"}`), want: true},
		{name: "invalid json", raw: []byte(`{not-json`), want: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, IsTranslatedRepoProfile(tt.raw))
		})
	}
}

func TestDeriveEditionLabelFromProfile(t *testing.T) {
	tests := []struct {
		name string
		raw  []byte
		want string
	}{
		{name: "nil profile returns empty", raw: nil, want: ""},
		{name: "base label normalized to empty", raw: []byte(`{"editionLabel":"标准教程"}`), want: ""},
		{name: "custom editionLabel preserved", raw: []byte(`{"editionLabel":"深度源码"}`), want: "深度源码"},
		{name: "deep preset fallback", raw: []byte(`{"editionPreset":"deep"}`), want: "深度剖析版"},
		{name: "standard preset normalized to empty", raw: []byte(`{"editionPreset":"standard"}`), want: ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, DeriveEditionLabelFromProfile(tt.raw))
		})
	}
}

func TestDeriveEditionLabelWithReview(t *testing.T) {
	tests := []struct {
		name      string
		profile   []byte
		reviewLlm []byte
		want      string
	}{
		{
			name:      "same deep label differentiated by CODE_DIVER archetype",
			profile:   []byte(`{"editionLabel":"深度剖析讲法"}`),
			reviewLlm: []byte(`{"archetype":"CODE_DIVER"}`),
			want:      "深度剖析讲法 · 深度源码",
		},
		{
			name:      "same deep label differentiated by SYSTEM_ARCHITECT archetype",
			profile:   []byte(`{"editionLabel":"深度剖析讲法"}`),
			reviewLlm: []byte(`{"archetype":"SYSTEM_ARCHITECT"}`),
			want:      "深度剖析讲法 · 宏观架构",
		},
		{
			name:      "same deep label differentiated by BALANCED archetype",
			profile:   []byte(`{"editionLabel":"深度剖析讲法"}`),
			reviewLlm: []byte(`{"archetype":"BALANCED"}`),
			want:      "深度剖析讲法 · 全能综合",
		},
		{
			name:      "base standard edition uses archetype label alone",
			profile:   []byte(`{"editionLabel":"标准教程"}`),
			reviewLlm: []byte(`{"archetype":"CODE_DIVER"}`),
			want:      "深度源码",
		},
		{
			name:      "unavailable review falls back to edition label only",
			profile:   []byte(`{"editionLabel":"深度剖析讲法"}`),
			reviewLlm: []byte(`{"unavailable":true,"archetype":"CODE_DIVER"}`),
			want:      "深度剖析讲法",
		},
		{
			name:      "does not duplicate archetype already inside base label",
			profile:   []byte(`{"editionLabel":"深度源码专版"}`),
			reviewLlm: []byte(`{"archetype":"CODE_DIVER"}`),
			want:      "深度源码专版",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, DeriveEditionLabelWithReview(tt.profile, tt.reviewLlm))
		})
	}
}

func TestScopeMetadataProjectors(t *testing.T) {
	t.Run("DeriveScopeEditionLabel", func(t *testing.T) {
		tests := []struct {
			name      string
			profile   []byte
			reviewLlm []byte
			want      string
		}{
			{
				name:      "custom label plus archetype",
				profile:   []byte(`{"editionLabel":"深度剖析讲法","transcriptionModel":"glm-5.3-flash"}`),
				reviewLlm: []byte(`{"archetype":"CODE_DIVER"}`),
				want:      "深度剖析讲法 · 深度源码",
			},
			{
				name:      "deep preset without custom label skips model duplication",
				profile:   []byte(`{"editionPreset":"deep","transcriptionModel":"glm-5.3-flash"}`),
				reviewLlm: []byte(`{"archetype":"CODE_DIVER"}`),
				want:      "深度剖析 · 深度源码",
			},
			{
				name:      "standard preset emits archetype alone",
				profile:   []byte(`{"editionPreset":"standard","transcriptionModel":"glm-5.3-flash"}`),
				reviewLlm: []byte(`{"archetype":"BALANCED"}`),
				want:      "全能综合",
			},
			{
				name:      "standard preset without archetype returns empty",
				profile:   []byte(`{"editionPreset":"standard","transcriptionModel":"glm-5.3-flash"}`),
				reviewLlm: nil,
				want:      "",
			},
			{
				name:      "raw ed_ label ignored in favor of preset",
				profile:   []byte(`{"editionLabel":"ed_28b94069","transcriptionPreset":"cheatsheet"}`),
				reviewLlm: []byte(`{"archetype":"FOCUSED_CORE"}`),
				want:      "速查手册 · 直击核心",
			},
		}

		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				assert.Equal(t, tt.want, DeriveScopeEditionLabel(tt.profile, tt.reviewLlm))
			})
		}
	})

	t.Run("ExtractRepositoryModels", func(t *testing.T) {
		tests := []struct {
			name     string
			dbModels []string
			profile  []byte
			want     []string
		}{
			{
				name:     "deduplicates DB models preserving order",
				dbModels: []string{" glm-5.3-flash ", "deepseek-v4", "glm-5.3-flash", ""},
				profile:  []byte(`{"transcriptionModel":"ignored"}`),
				want:     []string{"glm-5.3-flash", "deepseek-v4"},
			},
			{
				name:     "falls back to profile transcriptionModel when DB models empty",
				dbModels: nil,
				profile:  []byte(`{"transcriptionModel":"glm-5.3-flash","model":"fallback"}`),
				want:     []string{"glm-5.3-flash"},
			},
			{
				name:     "falls back to profile activeModel",
				dbModels: []string{"  "},
				profile:  []byte(`{"activeModel":"gpt-5"}`),
				want:     []string{"gpt-5"},
			},
		}

		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				assert.Equal(t, tt.want, ExtractRepositoryModels(tt.dbModels, tt.profile))
			})
		}
	})

	t.Run("ExtractRepositorySummary", func(t *testing.T) {
		tests := []struct {
			name          string
			profile       []byte
			reviewLlm     []byte
			preferredLang string
			want          string
		}{
			{
				name:      "prefers review coreHighlight over profile descriptions",
				profile:   []byte(`{"focusSummary":"profile focus","descriptionZh":"中文描述"}`),
				reviewLlm: []byte(`{"coreHighlight":"第一行\n  第二行核心亮点"}`),
				want:      "第一行 第二行核心亮点",
			},
			{
				name:      "ignores unavailable reviewLlm and uses profile focusSummary",
				profile:   []byte(`{"focusSummary":"覆盖文本缓冲与渲染"}`),
				reviewLlm: []byte(`{"unavailable":true,"coreHighlight":"stale"}`),
				want:      "覆盖文本缓冲与渲染",
			},
			{
				name:          "uses descriptionEn when preferredLang is English",
				profile:       []byte(`{"descriptionZh":"中文简介","descriptionEn":"English overview"}`),
				preferredLang: "en-US",
				want:          "English overview",
			},
			{
				name:          "falls back to transcriptionPrompt when no descriptions exist",
				profile:       []byte(`{"transcriptionPrompt":"聚焦 RPC 协议与状态机"}`),
				preferredLang: "zh-CN",
				want:          "聚焦 RPC 协议与状态机",
			},
		}

		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				assert.Equal(t, tt.want, ExtractRepositorySummary(tt.profile, tt.reviewLlm, tt.preferredLang))
			})
		}
	})

	t.Run("NormalizeTranslationLanguages", func(t *testing.T) {
		tests := []struct {
			name string
			in   []string
			want []string
		}{
			{name: "nil input", in: nil, want: nil},
			{name: "filters placeholders and deduplicates case-insensitively", in: []string{"en", "ja", "EN", "other", "none", " zh-TW "}, want: []string{"en", "ja", "zh-TW"}},
		}

		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				assert.Equal(t, tt.want, NormalizeTranslationLanguages(tt.in))
			})
		}
	})
}
