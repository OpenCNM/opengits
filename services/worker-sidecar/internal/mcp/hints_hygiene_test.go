package mcp

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAgentFacingHintsZeroDeprecatedToolNames(t *testing.T) {
	// Exempt legacy dispatchers, tool registry schemas, budget switch cases, and prompt routers.
	excludedFiles := map[string]bool{
		"server_dispatch.go":  true,
		"tools_list.go":       true,
		"cognitive_budget.go": true,
		"server_handlers.go":  true,
	}

	forbiddenHints := []string{
		"explore_concept(",
		"use explore_concept",
		"explore_concept ",
		"list_resources",
		"read_symbol(",
		"use read_symbol",
		"search_symbols",
		"Call outline",
		"Use outline",
		"use outline",
		"from outline",
		"via outline",
		"可用 outline",
		"见 outline",
		"可尝试 outline",
	}

	entries, err := os.ReadDir(".")
	require.NoError(t, err)

	var nonTestGoFiles []string
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		if excludedFiles[name] {
			continue
		}
		nonTestGoFiles = append(nonTestGoFiles, name)
	}
	require.NotEmpty(t, nonTestGoFiles)

	for _, fileName := range nonTestGoFiles {
		t.Run(fileName, func(t *testing.T) {
			src, readErr := os.ReadFile(filepath.Clean(fileName))
			require.NoError(t, readErr)

			fset := token.NewFileSet()
			fileAST, parseErr := parser.ParseFile(fset, fileName, src, 0)
			require.NoError(t, parseErr)

			lines := strings.Split(string(src), "\n")
			ast.Inspect(fileAST, func(n ast.Node) bool {
				lit, ok := n.(*ast.BasicLit)
				if !ok || lit.Kind != token.STRING {
					return true
				}
				pos := fset.Position(lit.Pos())
				if pos.Line >= 1 && pos.Line <= len(lines) && strings.Contains(lines[pos.Line-1], "ToolName:") {
					return true
				}
				for _, bad := range forbiddenHints {
					assert.NotContainsf(t, lit.Value, bad, "%s:%d contains deprecated agent-facing tool hint %q", fileName, pos.Line, bad)
				}
				return true
			})
		})
	}
}
