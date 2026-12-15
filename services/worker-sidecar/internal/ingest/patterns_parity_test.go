package ingest

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIngestPatternsClassification_TableDriven(t *testing.T) {
	p := DefaultPatterns()
	require.NotNil(t, p)

	cases := []struct {
		name  string
		path  string
		check func(t *testing.T, fp, base string)
	}{
		{
			name: "top-level markdown guide",
			path: "docs/getting-started.md",
			check: func(t *testing.T, fp, base string) {
				assert.True(t, p.IsDocFile(fp))
				assert.False(t, p.IsCodeFile(fp))
				assert.True(t, p.IsTopLevelDocDir(fp))
				assert.True(t, p.IsCoreDocEntryKeyword(base))
				assert.True(t, p.MatchesAllowedFileExtension(fp))
				assert.False(t, p.IsNoisyPath(fp))
			},
		},
		{
			name: "root README",
			path: "README.md",
			check: func(t *testing.T, fp, base string) {
				assert.True(t, p.IsDocFile(fp))
				assert.True(t, p.IsReadme(fp))
			},
		},
		{
			name: "high priority migration doc",
			path: "docs/migration.md",
			check: func(t *testing.T, fp, base string) {
				assert.True(t, p.IsDocFile(fp))
				assert.True(t, p.IsHighPriorityMigrationFile(fp))
			},
		},
		{
			name: "protocol meta doc",
			path: "CONTRIBUTING.md",
			check: func(t *testing.T, fp, base string) {
				assert.True(t, p.IsDocFile(fp))
				assert.True(t, p.IsMetaOrProtocolDoc(base))
			},
		},
		{
			name: "go entrypoint source file",
			path: "cmd/server/main.go",
			check: func(t *testing.T, fp, base string) {
				assert.True(t, p.IsCodeFile(fp))
				assert.True(t, p.IsEntryPoint(fp))
				assert.False(t, p.IsTestFile(fp))
				assert.True(t, p.MatchesAllowedFileExtension(fp))
			},
		},
		{
			name: "unit test source file",
			path: "src/auth/token.test.ts",
			check: func(t *testing.T, fp, base string) {
				assert.True(t, p.IsCodeFile(fp))
				assert.True(t, p.IsTestFile(fp))
			},
		},
		{
			name: "config source file",
			path: "src/config.ts",
			check: func(t *testing.T, fp, base string) {
				assert.True(t, p.IsConfigFile(fp))
			},
		},
		{
			name: "build system file",
			path: "Makefile",
			check: func(t *testing.T, fp, base string) {
				assert.True(t, p.IsBuildSystemFile(base))
			},
		},
		{
			name: "data model and type hub",
			path: "prisma/schema.prisma",
			check: func(t *testing.T, fp, base string) {
				assert.True(t, p.IsDataModelFile(fp))
			},
		},
		{
			name: "type hub file",
			path: "src/types.ts",
			check: func(t *testing.T, fp, base string) {
				assert.True(t, p.IsCodeFile(fp))
				assert.True(t, p.IsTypeHubFile(fp))
			},
		},
		{
			name: "utility helper file",
			path: "src/utils/format.ts",
			check: func(t *testing.T, fp, base string) {
				assert.True(t, p.IsCodeFile(fp))
				assert.True(t, p.IsUtilityFile(fp))
			},
		},
		{
			name: "non-content vendor/node_modules path",
			path: "node_modules/react/index.js",
			check: func(t *testing.T, fp, base string) {
				assert.True(t, p.IsNonContentDir(fp))
				assert.True(t, p.IsNoisyPath(fp))
			},
		},
		{
			name: "non-content license file",
			path: "LICENSE",
			check: func(t *testing.T, fp, base string) {
				assert.True(t, p.IsNonContentFile(fp))
			},
		},
		{
			name: "ignored agent instruction filename",
			path: "AGENTS.md",
			check: func(t *testing.T, fp, base string) {
				assert.True(t, p.IsIgnoredFilename(base))
			},
		},
		{
			name: "binary archive asset",
			path: "assets/demo.tar.gz",
			check: func(t *testing.T, fp, base string) {
				assert.True(t, p.IsBinaryOrArchiveFile(fp))
				assert.False(t, p.IsCodeFile(fp))
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tc.check(t, tc.path, filepath.Base(tc.path))
		})
	}
}
