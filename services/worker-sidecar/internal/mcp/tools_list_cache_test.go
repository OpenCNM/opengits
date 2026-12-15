package mcp

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPrecomputedListsByteCompatible(t *testing.T) {
	cases := []struct {
		name       string
		pre        precomputedList
		serverName string
	}{
		{"native", nativeToolsListCache, "opengits-mcp-sidecar"},
		{"hub", hubToolsListCache, "opengits-user-hub"},
		{"bundle", bundleToolsListCache, "opengits-mcp-bundle"},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			for _, modern := range []bool{false, true} {
				era := eraInfo{Modern: modern, ServerName: tt.serverName}
				id := json.RawMessage(`42`)

				want := httptest.NewRecorder()
				res := ToolsListResult{Tools: NativeToolsList}
				if tt.name == "hub" {
					res = ToolsListResult{Tools: NativeHubToolsList}
				} else if tt.name == "bundle" {
					res = ToolsListResult{Tools: NativeBundleToolsList}
				}
				res.setModernEnvelope(era, true)
				writeJSONRPCResponse(want, id, res)

				got := httptest.NewRecorder()
				writePrecomputedList(got, id, era, tt.pre)

				assert.Equal(t, want.Body.String(), got.Body.String(), "modern=%v endpoint=%s 必须字节级一致", modern, tt.name)
				assert.True(t, bytes.HasSuffix(got.Body.Bytes(), []byte("}\n")), "必须保留 Encoder 的尾换行")
			}
		})
	}
}

func TestBuildToolsListScopeContracts(t *testing.T) {
	type parsedSchema struct {
		Schema     string                 `json:"$schema"`
		Type       string                 `json:"type"`
		Properties map[string]interface{} `json:"properties"`
		Required   []string               `json:"required"`
	}

	cases := []struct {
		name              string
		tools             []ToolDefinition
		expectRepoOnAll   bool
		expectEditionAll  bool
		requireRepoOnRead bool
	}{
		{"single_repo", NativeToolsList, false, false, false},
		{"hub", NativeHubToolsList, true, true, true},
		{"bundle", NativeBundleToolsList, true, true, true},
	}

	wantOrder := []string{"browse", "search", "read", "read_code"}

	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			require.Len(t, tt.tools, len(wantOrder))
			for i, tool := range tt.tools {
				assert.Equal(t, wantOrder[i], tool.Name)
				assert.NotEmpty(t, tool.Description)
				assert.Equal(t, readOnlyAnnotations, tool.Annotations)

				var schema parsedSchema
				require.NoError(t, json.Unmarshal(tool.InputSchema, &schema), "tool=%s", tool.Name)
				assert.Equal(t, "https://json-schema.org/draft/2020-12/schema", schema.Schema)
				assert.Equal(t, "object", schema.Type)
				assert.Contains(t, schema.Properties, "token_budget")

				if tt.expectRepoOnAll {
					assert.Contains(t, schema.Properties, "repository", "tool=%s", tool.Name)
				}
				if tt.expectEditionAll {
					assert.Contains(t, schema.Properties, "edition", "tool=%s", tool.Name)
				}
				if tool.Name == "read" || tool.Name == "read_code" {
					assert.Contains(t, schema.Properties, "repository", "tool=%s", tool.Name)
					if tt.requireRepoOnRead {
						assert.Contains(t, schema.Required, "repository", "tool=%s", tool.Name)
					} else {
						assert.NotContains(t, schema.Required, "repository", "tool=%s", tool.Name)
					}
				}
			}
		})
	}
}
