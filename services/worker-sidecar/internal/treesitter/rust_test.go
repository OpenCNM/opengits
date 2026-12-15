package treesitter

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRustExtraction_ImportsModDeclsMethodsAndCallOperands(t *testing.T) {
	ctx := context.Background()
	engine, err := NewEngine(ctx)
	require.NoError(t, err)
	defer engine.Close()

	tests := []struct {
		name   string
		source string
		verify func(t *testing.T, res *ExtractionResult)
	}{
		{
			name: "nested use trees aliases self wildcard and external mod declarations",
			source: `
mod routes;
mod config;
mod inline_helpers {
    pub fn helper() {}
}

use crate::models::{User, Post as Article, self, nested::{Item, Leaf as LeafAlias}, sub::Token, *};
use other_crate::rpc::Client as RpcClient;
`,
			verify: func(t *testing.T, res *ExtractionResult) {
				assert.Equal(t, []string{"routes", "config"}, res.ModDecls)

				byMod := make(map[string]ImportMatch, len(res.Imports))
				for _, imp := range res.Imports {
					byMod[imp.Module] = imp
				}

				require.Contains(t, byMod, "crate::models::User")
				assert.Equal(t, []string{"User"}, byMod["crate::models::User"].Bindings)

				require.Contains(t, byMod, "crate::models::Post")
				assert.Equal(t, []string{"Post"}, byMod["crate::models::Post"].Bindings)
				assert.Equal(t, map[string]string{"Article": "Post"}, byMod["crate::models::Post"].Aliases)

				require.Contains(t, byMod, "crate::models")
				assert.Contains(t, byMod["crate::models"].Bindings, "models")
				assert.True(t, byMod["crate::models"].Dot)

				require.Contains(t, byMod, "crate::models::nested::Item")
				assert.Equal(t, []string{"Item"}, byMod["crate::models::nested::Item"].Bindings)

				require.Contains(t, byMod, "crate::models::nested::Leaf")
				assert.Equal(t, []string{"Leaf"}, byMod["crate::models::nested::Leaf"].Bindings)
				assert.Equal(t, map[string]string{"LeafAlias": "Leaf"}, byMod["crate::models::nested::Leaf"].Aliases)

				require.Contains(t, byMod, "crate::models::sub::Token")
				assert.Equal(t, []string{"Token"}, byMod["crate::models::sub::Token"].Bindings)

				require.Contains(t, byMod, "other_crate::rpc::Client")
				assert.Equal(t, []string{"Client"}, byMod["other_crate::rpc::Client"].Bindings)
				assert.Equal(t, map[string]string{"RpcClient": "Client"}, byMod["other_crate::rpc::Client"].Aliases)
			},
		},
		{
			name: "impl methods, trait impl methods, macro exclusion, and qualified vs free call operands",
			source: `
pub struct Runner;
pub trait Runnable {
    fn default_run(&self);
}

impl Runner {
    pub fn run(&self) {
        println!("starting");
        vec![1, 2, 3];
        local_helper();
        Runner::from_str("abc");
        crate::util::parse();
        self.client.as_str();
        Vec::<u8>::new();
        self.execute::<String>();
    }
}

impl Runnable for Runner {
    fn default_run(&self) {}
}
`,
			verify: func(t *testing.T, res *ExtractionResult) {
				symByName := make(map[string]SymbolMatch)
				for _, s := range res.Symbols {
					symByName[s.Name] = s
				}
				require.Contains(t, symByName, "run")
				assert.Equal(t, "function", symByName["run"].Kind)
				assert.True(t, symByName["run"].IsMethod)
				assert.False(t, symByName["run"].IsTraitImpl)

				require.Contains(t, symByName, "default_run")
				assert.Equal(t, "function", symByName["default_run"].Kind)
				assert.True(t, symByName["default_run"].IsMethod)
				assert.True(t, symByName["default_run"].IsTraitImpl)

				callByName := make(map[string]CallMatch)
				for _, c := range res.CallSites {
					callByName[c.Name] = c
				}

				assert.NotContains(t, callByName, "println", "macro_invocation must be excluded from CallSites structurally")
				assert.NotContains(t, callByName, "vec", "macro_invocation must be excluded from CallSites structurally")

				require.Contains(t, callByName, "local_helper")
				assert.False(t, callByName["local_helper"].IsSelector)
				assert.Empty(t, callByName["local_helper"].Qualifier)

				require.Contains(t, callByName, "from_str")
				assert.True(t, callByName["from_str"].IsSelector)
				assert.Equal(t, "Runner", callByName["from_str"].Qualifier)

				require.Contains(t, callByName, "parse")
				assert.True(t, callByName["parse"].IsSelector)
				assert.Equal(t, "crate::util", callByName["parse"].Qualifier)

				require.Contains(t, callByName, "as_str")
				assert.True(t, callByName["as_str"].IsSelector)

				require.Contains(t, callByName, "new")
				assert.True(t, callByName["new"].IsSelector)

				require.Contains(t, callByName, "execute")
				assert.True(t, callByName["execute"].IsSelector)
				assert.Equal(t, "self", callByName["execute"].Qualifier)
			},
		},
		{
			name: "inline cfg(test) module and #[test] attributes tagged IsTest while production stays false",
			source: `
pub struct StreamState {
    queued: usize,
}

impl StreamState {
    pub fn drain_n(&mut self, max_lines: usize) -> usize {
        self.queued.min(max_lines)
    }
}

#[tokio::test(flavor = "multi_thread")]
async fn standalone_async_test() {
    let mut s = StreamState { queued: 1 };
    assert_eq!(s.drain_n(8), 1);
}

#[cfg(test)]
#[allow(clippy::unwrap_used)]
mod tests {
    use super::*;

    struct TestFixture;

    fn test_helper() -> TestFixture { TestFixture }

    #[test]
    fn drain_n_clamps_to_available_lines() {
        let _f = test_helper();
        let mut s = StreamState { queued: 1 };
        assert_eq!(s.drain_n(8), 1);
    }
}
`,
			verify: func(t *testing.T, res *ExtractionResult) {
				symByName := make(map[string]SymbolMatch)
				for _, s := range res.Symbols {
					symByName[s.Name] = s
				}
				require.Contains(t, symByName, "StreamState")
				assert.False(t, symByName["StreamState"].IsTest)
				require.Contains(t, symByName, "drain_n")
				assert.False(t, symByName["drain_n"].IsTest)

				require.Contains(t, symByName, "standalone_async_test")
				assert.True(t, symByName["standalone_async_test"].IsTest)
				require.Contains(t, symByName, "TestFixture")
				assert.True(t, symByName["TestFixture"].IsTest)
				require.Contains(t, symByName, "test_helper")
				assert.True(t, symByName["test_helper"].IsTest)
				require.Contains(t, symByName, "drain_n_clamps_to_available_lines")
				assert.True(t, symByName["drain_n_clamps_to_available_lines"].IsTest)
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			res, err := engine.ParseAndExtract(ctx, "rust", []byte(tt.source))
			require.NoError(t, err)
			require.NotNil(t, res)
			tt.verify(t, res)
		})
	}
}

func TestMultiLangCallOperandsAndAliases(t *testing.T) {
	ctx := context.Background()
	engine, err := NewEngine(ctx)
	require.NoError(t, err)
	defer engine.Close()

	tests := []struct {
		name   string
		lang   string
		source string
		verify func(t *testing.T, res *ExtractionResult)
	}{
		{
			name: "typescript member call operand and import alias",
			lang: "typescript",
			source: `import { Foo as LocalFoo } from "./foo";
function run() {
  LocalFoo();
  svc.execute();
}
`,
			verify: func(t *testing.T, res *ExtractionResult) {
				require.Len(t, res.Imports, 1)
				assert.Equal(t, []string{"Foo"}, res.Imports[0].Bindings)
				assert.Equal(t, map[string]string{"LocalFoo": "Foo"}, res.Imports[0].Aliases)

				calls := make(map[string]CallMatch)
				for _, c := range res.CallSites {
					calls[c.Name] = c
				}
				assert.False(t, calls["LocalFoo"].IsSelector)
				assert.True(t, calls["execute"].IsSelector)
				assert.Equal(t, "svc", calls["execute"].Qualifier)
			},
		},
		{
			name: "python attribute call operand and import alias",
			lang: "python",
			source: `from .pkg import Engine as CoreEngine
def start(client):
    local_fn()
    client.dispatch()
`,
			verify: func(t *testing.T, res *ExtractionResult) {
				require.Len(t, res.Imports, 1)
				assert.Equal(t, []string{"Engine"}, res.Imports[0].Bindings)
				assert.Equal(t, map[string]string{"CoreEngine": "Engine"}, res.Imports[0].Aliases)

				calls := make(map[string]CallMatch)
				for _, c := range res.CallSites {
					calls[c.Name] = c
				}
				assert.False(t, calls["local_fn"].IsSelector)
				assert.True(t, calls["dispatch"].IsSelector)
				assert.Equal(t, "client", calls["dispatch"].Qualifier)
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			res, err := engine.ParseAndExtract(ctx, tt.lang, []byte(tt.source))
			require.NoError(t, err)
			tt.verify(t, res)
		})
	}
}
