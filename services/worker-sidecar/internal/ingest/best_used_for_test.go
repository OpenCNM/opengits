package ingest

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestResolveBestUsedFor(t *testing.T) {
	t.Helper()

	tests := []struct {
		name      string
		fromDraft []string
		want      []string
	}{
		{
			name:      "伴生产物 >=2 条有效：修剪空串/重复后透传持久化",
			fromDraft: []string{"深入理解调度机制", "查阅模块演进", "", "   ", "深入理解调度机制"},
			want:      []string{"深入理解调度机制", "查阅模块演进"},
		},
		{
			name:      "伴生产物仅 1 条有效：不足阈值不持久化模板",
			fromDraft: []string{"唯一一条"},
			want:      nil,
		},
		{
			name:      "无伴生产物：返回 nil 交由读侧零物化投影",
			fromDraft: nil,
			want:      nil,
		},
		{
			name:      "超 4 条伴生产物：截断至 4 条",
			fromDraft: []string{"a", "b", "c", "d", "e"},
			want:      []string{"a", "b", "c", "d"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ResolveBestUsedFor(tt.fromDraft)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestSanitizeOutlineBestUsedFor(t *testing.T) {
	require.Equal(t, []string{}, SanitizeOutlineBestUsedFor(nil))
	require.Equal(t, []string{}, SanitizeOutlineBestUsedFor([]string{"", "  "}))
	long := strings.Repeat("中", 150)
	got := SanitizeOutlineBestUsedFor([]string{long})
	require.Len(t, got, 1)
	require.Equal(t, strings.Repeat("中", 120), got[0])
}
