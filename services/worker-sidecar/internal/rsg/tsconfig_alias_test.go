package rsg

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseTsConfigAliases(t *testing.T) {
	config := SourceFileInput{
		Path: "tsconfig.json",
		Content: `{
			// 编译选项（JSONC 注释应被剥离）
			"compilerOptions": {
				"baseUrl": "app", /* 块注释 */
				"paths": {
					"@/*": ["src/*"],
					"@app/*": ["modules/app/*"],
					"#root/*": ["src/*"],
					"@shared": ["src/shared/index.ts"]
				}
			}
		}`,
	}

	aliases := ParseTsConfigAliases([]SourceFileInput{config})
	byPrefix := map[string]TsAlias{}
	for _, a := range aliases {
		byPrefix[a.Prefix] = a
	}
	require.Contains(t, byPrefix, "@/")
	assert.Equal(t, "app/src", byPrefix["@/"].Target, "baseUrl 相对化")
	require.Contains(t, byPrefix, "@app/")
	assert.Equal(t, "app/modules/app", byPrefix["@app/"].Target)
	require.Contains(t, byPrefix, "@shared")
	assert.True(t, byPrefix["@shared"].IsExact)
	assert.Equal(t, "app/src/shared/index.ts", byPrefix["@shared"].Target)

	assert.Equal(t, "@shared", aliases[0].Prefix)
	assert.Equal(t, "#root/", aliases[1].Prefix)
}

func TestResolveImportTargetWithTsAliases(t *testing.T) {
	defs := &LanguageDefinitions{ResolvableExtensions: []string{".ts", ".tsx"}}
	fileSet := map[string]bool{
		"app/modules/app/util.ts": true,
		"custom/lib/helper.ts":    true,
		"src/legacy/util.ts":      true,
	}
	tsAliases := []TsAlias{
		{Prefix: "@app/", Target: "app/modules/app"},
		{Prefix: "@/", Target: "custom"},
	}

	tests := []struct {
		name string
		emp  string
		from string
		want string
	}{
		{name: "wildcard alias resolves", emp: "@app/util", from: "app/main.ts", want: "app/modules/app/util.ts"},
		{name: "longest prefix wins", emp: "@app/util", from: "app/main.ts", want: "app/modules/app/util.ts"},
		{name: "custom baseUrl @/ no longer misroutes", emp: "@/lib/helper", from: "app/main.ts", want: "custom/lib/helper.ts"},
		{name: "unresolved stays empty", emp: "@/nope", from: "app/main.ts", want: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := defs.ResolveImportTarget(tt.emp, tt.from, fileSet, nil, tsAliases)
			assert.Equal(t, tt.want, got)
		})
	}

	t.Run("no tsconfig: @/ falls back to src/ convention", func(t *testing.T) {
		got := defs.ResolveImportTarget("@/legacy/util", "app/main.ts", fileSet, nil)
		assert.Equal(t, "src/legacy/util.ts", got)
	})
}

func TestIsTsConfigPath_MonorepoPaths(t *testing.T) {
	tests := []struct {
		path string
		want bool
	}{
		{path: "tsconfig.json", want: true},
		{path: "./tsconfig.base.json", want: true},
		{path: "apps/client/tsconfig.json", want: true},
		{path: "apps/client/tsconfig.app.json", want: true},
		{path: "packages/core/tsconfig.json", want: true},
		{path: "apps/web/jsconfig.json", want: true},
		{path: "apps/web/jsconfig.app.json", want: true},
		{path: "apps/client/src/tsconfig.ts", want: false},
		{path: "package.json", want: false},
		{path: "tsconfig.json.bak", want: false},
	}

	for _, tt := range tests {
		t.Run(tt.path, func(t *testing.T) {
			assert.Equal(t, tt.want, isTsConfigPath(tt.path))
			assert.Equal(t, tt.want, isBoundedConfigNode(tt.path))
		})
	}
}

func TestMonorepoNestedTsConfigWithExtends(t *testing.T) {
	configs := []SourceFileInput{
		{
			Path: "tsconfig.base.json",
			Content: `{
				"compilerOptions": {
					"baseUrl": ".",
					"paths": {
						"@acme/ui/*": ["packages/ui/src/*"],
						"@acme/shared": ["packages/shared/src/index.ts"],
					}
				}
			}`,
		},
		{
			Path: "apps/client/tsconfig.json",
			Content: `{
				// Client app extends root base and overrides @/*
				"extends": "../../tsconfig.base.json",
				"compilerOptions": {
					"paths": {
						"@/*": ["./src/*"],
						"@shared/*": ["../../packages/shared/src/*"],
					}
				}
			}`,
		},
		{
			Path: "apps/admin/tsconfig.json",
			Content: `{
				"extends": ["../../tsconfig.base.json"],
				"compilerOptions": {
					"paths": {
						"@/*": ["./src/*"]
					}
				}
			}`,
		},
	}

	defs := DefaultLanguageDefinitions()
	fileSet := map[string]bool{
		"apps/client/src/app/page.tsx": true,
		"apps/client/src/lib/api.ts":   true,
		"apps/admin/src/dashboard.tsx": true,
		"apps/admin/src/lib/api.ts":    true,
		"apps/admin/src/server.ts":     true,
		"packages/ui/src/button.tsx":   true,
		"packages/shared/src/index.ts": true,
		"packages/shared/src/types.ts": true,
	}
	tsIndex := BuildTsConfigIndex(configs)
	flatAliases := ParseTsConfigAliases(configs)

	tests := []struct {
		name string
		imp  string
		from string
		want string
	}{
		{name: "client @/ resolves to client src", imp: "@/lib/api", from: "apps/client/src/app/page.tsx", want: "apps/client/src/lib/api.ts"},
		{name: "admin @/ resolves to admin src", imp: "@/lib/api", from: "apps/admin/src/dashboard.tsx", want: "apps/admin/src/lib/api.ts"},
		{name: "client inherits @acme/ui/* via extends", imp: "@acme/ui/button", from: "apps/client/src/app/page.tsx", want: "packages/ui/src/button.tsx"},
		{name: "admin inherits exact @acme/shared via array extends", imp: "@acme/shared", from: "apps/admin/src/dashboard.tsx", want: "packages/shared/src/index.ts"},
		{name: "client upward relative path alias resolves", imp: "@shared/types", from: "apps/client/src/app/page.tsx", want: "packages/shared/src/types.ts"},
		{name: "client unresolved @/missing/server does not bleed into admin server.ts", imp: "@/missing/server", from: "apps/client/src/app/page.tsx", want: ""},
	}

	for _, tt := range tests {
		t.Run("TsConfigIndex/"+tt.name, func(t *testing.T) {
			got := defs.resolveImportTargetWithContext(tt.imp, tt.from, fileSet, importResolutionContext{
				tsIndex: tsIndex,
			})
			assert.Equal(t, tt.want, got)
		})
		t.Run("FlatScopeFallback/"+tt.name, func(t *testing.T) {
			got := defs.ResolveImportTarget(tt.imp, tt.from, fileSet, nil, flatAliases)
			assert.Equal(t, tt.want, got)
		})
	}

	t.Run("BuildSemanticGraph isolates monorepo app @/ edges end-to-end", func(t *testing.T) {
		files := append([]SourceFileInput(nil), configs...)
		files = append(files,
			SourceFileInput{
				Path: "apps/client/src/app/page.tsx",
				Content: `import { fetchClient } from '@/lib/api';
import { Button } from '@acme/ui/button';
export function Page() { fetchClient(); return Button(); }
`,
			},
			SourceFileInput{Path: "apps/client/src/lib/api.ts", Content: "export function fetchClient() {}\n"},
			SourceFileInput{
				Path: "apps/admin/src/dashboard.tsx",
				Content: `import { fetchAdmin } from '@/lib/api';
import { sharedVal } from '@acme/shared';
export function Dashboard() { fetchAdmin(); return sharedVal; }
`,
			},
			SourceFileInput{Path: "apps/admin/src/lib/api.ts", Content: "export function fetchAdmin() {}\n"},
			SourceFileInput{Path: "packages/ui/src/button.tsx", Content: "export function Button() { return null; }\n"},
			SourceFileInput{Path: "packages/shared/src/index.ts", Content: "export const sharedVal = 1;\n"},
		)
		graph, err := defs.BuildSemanticGraph(files)
		require.NoError(t, err)

		clientPage := graph.Nodes["apps/client/src/app/page.tsx"]
		require.NotNil(t, clientPage)
		assert.Contains(t, clientPage.Imports, "apps/client/src/lib/api.ts")
		assert.Contains(t, clientPage.Imports, "packages/ui/src/button.tsx")
		assert.NotContains(t, clientPage.Imports, "apps/admin/src/lib/api.ts")

		adminDash := graph.Nodes["apps/admin/src/dashboard.tsx"]
		require.NotNil(t, adminDash)
		assert.Contains(t, adminDash.Imports, "apps/admin/src/lib/api.ts")
		assert.Contains(t, adminDash.Imports, "packages/shared/src/index.ts")
		assert.NotContains(t, adminDash.Imports, "apps/client/src/lib/api.ts")
	})
}
