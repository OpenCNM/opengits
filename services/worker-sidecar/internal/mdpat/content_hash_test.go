package mdpat

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestNormalizeContentLangAndHash(t *testing.T) {
	t.Run("NormalizeContentLang collapses sentinel values", func(t *testing.T) {
		tests := []struct {
			in   string
			want string
		}{
			{in: "", want: ""},
			{in: "   ", want: ""},
			{in: "none", want: ""},
			{in: "NONE", want: ""},
			{in: "other", want: ""},
			{in: " Other ", want: ""},
			{in: "zh-CN", want: "zh-CN"},
			{in: " en ", want: "en"},
		}
		for _, tt := range tests {
			t.Run(tt.in, func(t *testing.T) {
				assert.Equal(t, tt.want, NormalizeContentLang(tt.in))
			})
		}
	})

	t.Run("ComputeContentHash aligns LF/trim/sentinels across Go and TS", func(t *testing.T) {
		base := ComputeContentHash("# Hello\nWorld", "")
		assert.Len(t, base, 64)
		assert.Equal(t, base, ComputeContentHash("  # Hello\r\nWorld  \n", "none"))
		assert.Equal(t, base, ComputeContentHash("# Hello\nWorld", "OTHER"))
		assert.NotEqual(t, base, ComputeContentHash("# Hello\nWorld", "zh-CN"))
	})
}
