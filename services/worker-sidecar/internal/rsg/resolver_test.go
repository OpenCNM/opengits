package rsg

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestResolveImportTarget_ExternalImportGuard(t *testing.T) {
	defs := DefaultLanguageDefinitions()
	allPaths := []string{
		"internal/http.go",
		"pkg/json.go",
		"pkg/gin.go",
		"common/errors/errors.go",
		"pkg/handler/handler.go",
		"main.go",
		"src/server.ts",
		"src/client.ts",
		"src/index.ts",
		"packages/api/src/util.ts",
		"packages/api/src/service.ts",
		"app/client.py",
		"app/responses.py",
		"app/helper.py",
		"app/main.py",
		"shared/utils.py",
		"src/HashMap.rs",
		"src/TcpStream.rs",
		"src/lib.rs",
		"src/Client.php",
		"src/Request.php",
		"app_php/Models/Order.php",
		"index.php",
		"app/http.rb",
		"app/app.rb",
	}
	fileSet := make(map[string]bool, len(allPaths))
	for _, p := range allPaths {
		fileSet[p] = true
	}
	basenameIdx := BuildBasenameIndex(allPaths)
	psr4 := []Psr4Alias{{Prefix: "App/", Dir: "app_php/"}}
	tsAliases := []TsAlias{{Prefix: "@/", Target: "src", ScopeDir: ""}}

	tests := []struct {
		name string
		imp  string
		from string
		want string
	}{
		{name: "Go stdlib net/http blocked from colliding with internal/http.go", imp: "net/http", from: "main.go", want: ""},
		{name: "Go stdlib encoding/json blocked from colliding with pkg/json.go", imp: "encoding/json", from: "main.go", want: ""},
		{name: "Go 3P github.com/gin-gonic/gin blocked from colliding with pkg/gin.go", imp: "github.com/gin-gonic/gin", from: "main.go", want: ""},
		{name: "Go 3P github.com/pkg/errors blocked from colliding with common/errors/errors.go", imp: "github.com/pkg/errors", from: "main.go", want: ""},
		{name: "Go explicit relative ./pkg/handler still resolves", imp: "./pkg/handler", from: "main.go", want: "pkg/handler/handler.go"},
		{name: "JS/TS bare subpath next/server blocked from colliding with src/server.ts", imp: "next/server", from: "src/index.ts", want: ""},
		{name: "JS/TS scoped pkg @acme/sdk/client blocked from colliding with src/client.ts", imp: "@acme/sdk/client", from: "src/index.ts", want: ""},
		{name: "JS/TS react-dom/client blocked from colliding with src/client.ts", imp: "react-dom/client", from: "src/index.ts", want: ""},
		{name: "JS/TS node builtin node:fs/promises blocked", imp: "node:fs/promises", from: "src/index.ts", want: ""},
		{name: "JS/TS unresolved alias @/missing/server blocked from colliding with src/server.ts", imp: "@/missing/server", from: "src/index.ts", want: ""},
		{name: "JS/TS explicit relative ../lib/util resolves via basenameIdx", imp: "../lib/util", from: "packages/api/src/service.ts", want: "packages/api/src/util.ts"},
		{name: "Python stdlib http.client blocked from colliding with app/client.py", imp: "http.client", from: "app/main.py", want: ""},
		{name: "Python 3P fastapi.responses blocked from colliding with app/responses.py", imp: "fastapi.responses", from: "app/main.py", want: ""},
		{name: "Python relative .helper resolves inside current dir", imp: ".helper", from: "app/main.py", want: "app/helper.py"},
		{name: "Python relative ..shared.utils resolves parent dir", imp: "..shared.utils", from: "app/main.py", want: "shared/utils.py"},
		{name: "Rust without Cargo.toml blocks std::collections::HashMap collision", imp: "std::collections::HashMap", from: "src/lib.rs", want: ""},
		{name: "Rust without Cargo.toml blocks tokio::net::TcpStream collision", imp: "tokio::net::TcpStream", from: "src/lib.rs", want: ""},
		{name: "PHP external GuzzleHttp\\Client blocked from colliding with src/Client.php", imp: `GuzzleHttp\Client`, from: "index.php", want: ""},
		{name: "PHP PSR-4 App\\Models\\Order resolves cleanly", imp: `App\Models\Order`, from: "index.php", want: "app_php/Models/Order.php"},
		{name: "Ruby stdlib net/http blocked from colliding with app/http.rb", imp: "net/http", from: "app/app.rb", want: ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := defs.resolveImportTarget(tt.imp, tt.from, fileSet, basenameIdx, psr4, tsAliases)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestBuildSemanticGraph_ExternalCollisionAndBarrelReExports(t *testing.T) {
	defs := DefaultLanguageDefinitions()
	files := []SourceFileInput{
		{
			Path: "src/index.ts",
			Content: `import { NextResponse } from 'next/server';
import { SdkClient } from '@acme/sdk/client';
export * from './auth';
export { Client, type ClientConfig as PublicConfig } from './client';
export * as helpers from './helpers';
export const boot = () => {
	console.log('./not-an-import');
	return import('./lazy');
};
`,
		},
		{Path: "src/auth.ts", Content: "export function verify() { return true; }\n"},
		{Path: "src/client.ts", Content: "export interface ClientConfig {}\nexport class Client {}\n"},
		{Path: "src/helpers.ts", Content: "export const version = '1';\n"},
		{Path: "src/lazy.ts", Content: "export function loadLazy() {}\n"},
		{Path: "src/server.ts", Content: "export function localServer() {}\n"},
		{
			Path:    "src/ui/index.tsx",
			Content: "export { Button } from './Button';\n",
		},
		{Path: "src/ui/Button.tsx", Content: "export function Button() { return null; }\n"},
		{
			Path:    "src/legacy/index.js",
			Content: "export * from './legacyUtil';\n",
		},
		{Path: "src/legacy/legacyUtil.js", Content: "export function legacyRun() {}\n"},
	}

	graph, err := defs.BuildSemanticGraph(files)
	require.NoError(t, err)
	require.NotNil(t, graph)

	idxNode := graph.Nodes["src/index.ts"]
	require.NotNil(t, idxNode)
	assert.Contains(t, idxNode.Imports, "src/auth.ts")
	assert.Contains(t, idxNode.Imports, "src/client.ts")
	assert.Contains(t, idxNode.Imports, "src/helpers.ts")
	assert.Contains(t, idxNode.Imports, "src/lazy.ts")
	assert.NotContains(t, idxNode.Imports, "src/server.ts", "next/server must never fabricate edge to src/server.ts")
	assert.Empty(t, graph.Nodes["src/server.ts"].ImportedBy)

	uiIdx := graph.Nodes["src/ui/index.tsx"]
	require.NotNil(t, uiIdx)
	assert.Equal(t, []string{"src/ui/Button.tsx"}, uiIdx.Imports)

	jsIdx := graph.Nodes["src/legacy/index.js"]
	require.NotNil(t, jsIdx)
	assert.Equal(t, []string{"src/legacy/legacyUtil.js"}, jsIdx.Imports)
}
