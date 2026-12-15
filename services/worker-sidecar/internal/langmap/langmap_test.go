package langmap

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestLangmapSSOT(t *testing.T) {
	tests := []struct {
		name       string
		path       string
		wantParser string
		wantFence  string
	}{
		{name: "dart file", path: "app/lib/gen/strings_en.g.dart", wantParser: "dart", wantFence: "dart"},
		{name: "typescript file maps to tsx parser and typescript fence", path: "src/index.ts", wantParser: "tsx", wantFence: "typescript"},
		{name: "jsx file maps to javascript parser and jsx fence", path: "src/App.jsx", wantParser: "javascript", wantFence: "jsx"},
		{name: "markdown file", path: "docs/guide.mdx", wantParser: "", wantFence: "markdown"},
		{name: "csharp file", path: "src/Program.cs", wantParser: "csharp", wantFence: "csharp"},
		{name: "solidity file", path: "contracts/Vault.sol", wantParser: "solidity", wantFence: "solidity"},
		{name: "mojo file", path: "kernels/matmul.mojo", wantParser: "mojo", wantFence: "mojo"},
		{name: "lean4 file", path: "Mathlib/Algebra/Group.lean", wantParser: "lean", wantFence: "lean"},
		{name: "nix flake", path: "flake.nix", wantParser: "nix", wantFence: "nix"},
		{name: "terraform hcl", path: "infra/main.tf", wantParser: "hcl", wantFence: "hcl"},
		{name: "protobuf file", path: "api/v1/service.proto", wantParser: "proto", wantFence: "proto"},
		{name: "extensionless Makefile maps to make parser and text fence fallback", path: "Makefile", wantParser: "make", wantFence: "text"},
		{name: "unknown extension", path: "assets/data.bin", wantParser: "", wantFence: "text"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.wantParser, DetectParserLanguage(tt.path))
			assert.Equal(t, tt.wantFence, DetectFenceLanguage(tt.path))
		})
	}
}
