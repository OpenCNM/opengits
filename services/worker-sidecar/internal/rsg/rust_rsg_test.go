package rsg

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRustCargoWorkspaceAndEdgeHygiene(t *testing.T) {
	defs := DefaultLanguageDefinitions()

	files := []SourceFileInput{
		{
			Path: "Cargo.toml",
			Content: `[workspace]
members = [
  "crates/core",
  "crates/cli",
]
`,
		},
		{
			Path: "crates/core/Cargo.toml",
			Content: `[package]
name = "codex-core"
version = "0.1.0"
`,
		},
		{
			Path: "crates/cli/Cargo.toml",
			Content: `[package]
name = "codex-cli"
version = "0.1.0"
`,
		},
		{
			Path: "crates/core/src/lib.rs",
			Content: `pub mod models;
pub mod engine;

use crate::engine::dispatch_task;

pub fn boot() {
    dispatch_task();
}
`,
		},
		{
			Path: "crates/core/src/models.rs",
			Content: `pub struct SessionConfig {
    pub id: String,
}

impl SessionConfig {
    pub fn from_env() -> Self {
        Self::default()
    }
}

pub struct Cache;
impl Cache {
    pub fn get(&self, key: &str) -> Option<String> {
        let _ = key;
        None
    }
}

pub struct Store;
impl Store {
    pub fn insert(&mut self, key: &str) {
        let _ = key;
    }
}

pub struct Registry;
impl Registry {
    pub fn entry(&mut self, key: &str) {
        let _ = key;
    }
}
`,
		},
		{
			Path: "crates/core/src/engine.rs",
			Content: `use crate::models::{SessionConfig, Cache, Store, Registry};

pub type Err = String;

pub trait Executor {
    fn from_str(raw: &str) -> Self;
    fn as_str(&self) -> &str;
    fn is_empty(&self) -> bool;
    fn default() -> Self;
    fn clone(&self) -> Self;
}

pub fn dispatch_task() {
    let _cfg = SessionConfig::from_env();
    let _v = Cache::get();
    Store::insert();
    Registry::entry();
    // Noise / trait / macro calls that MUST NOT produce false edges purely from AST facts:
    let _d = Default::default();
    let _p = Other::from_str("abc");
    let _s = val.as_str();
    let _e = items.is_empty();
    let _c = item.clone();
    let _r = Result::Err("bad");
    let _r2 = Err("bad");
    println!("dispatching");
    helper_step();
}

fn helper_step() {}
`,
		},
		{
			Path: "crates/cli/src/main.rs",
			Content: `use codex_core::engine::dispatch_task;
use codex_core::models::SessionConfig;

pub fn run_cli() {
    dispatch_task();
    let _c = SessionConfig::from_env();
}
`,
		},
		{
			Path: "crates/core/src/session/tests.rs",
			Content: `use crate::engine::dispatch_task;
#[test]
fn test_dispatch() {
    dispatch_task();
}
`,
		},
		{
			Path: "crates/core/src/connection_manager_tests.rs",
			Content: `#[test]
fn conn_test() {}
`,
		},
	}

	graph, err := defs.BuildSemanticGraph(files)
	require.NoError(t, err)

	t.Run("Cargo.toml files excluded from code nodes", func(t *testing.T) {
		assert.Nil(t, graph.Nodes["Cargo.toml"])
		assert.Nil(t, graph.Nodes["crates/core/Cargo.toml"])
		assert.NotNil(t, graph.Nodes["crates/core/src/lib.rs"])
	})

	t.Run("Rust test naming conventions detected", func(t *testing.T) {
		assert.True(t, defs.IsTestFile("crates/core/src/session/tests.rs"))
		assert.True(t, defs.IsTestFile("crates/core/src/connection_manager_tests.rs"))
		assert.True(t, defs.IsTestFile("crates/core/src/foo-tests.rs"))
		assert.True(t, IsTestFile("e2e/login.ts"))
		assert.False(t, defs.IsTestFile("crates/core/src/engine.rs"))
		assert.False(t, defs.IsTestFile("evals/test.py"))
		assert.False(t, IsTestFile("test_main.py"))
	})

	t.Run("cross-crate, crate::, and mod declarations resolve cleanly", func(t *testing.T) {
		cliNode := graph.Nodes["crates/cli/src/main.rs"]
		require.NotNil(t, cliNode)
		assert.Contains(t, cliNode.Imports, "crates/core/src/engine.rs")
		assert.Contains(t, cliNode.Imports, "crates/core/src/models.rs")

		libNode := graph.Nodes["crates/core/src/lib.rs"]
		require.NotNil(t, libNode)
		assert.Contains(t, libNode.Imports, "crates/core/src/models.rs")
		assert.Contains(t, libNode.Imports, "crates/core/src/engine.rs")
	})

	t.Run("no type Err or trait boilerplate edges while preserving domain methods", func(t *testing.T) {
		for _, ce := range graph.CallEdges {
			assert.NotEqual(t, "Err", ce.CalleeSymbol, "type Err must never become a CallEdge")
			assert.NotEqual(t, "from_str", ce.CalleeSymbol)
			assert.NotEqual(t, "as_str", ce.CalleeSymbol)
			assert.NotEqual(t, "is_empty", ce.CalleeSymbol)
			assert.NotEqual(t, "default", ce.CalleeSymbol)
			assert.NotEqual(t, "clone", ce.CalleeSymbol)
			assert.NotEqual(t, "println", ce.CalleeSymbol)
		}

		edgePairs := make(map[string]bool)
		for _, ce := range graph.CallEdges {
			edgePairs[fmt.Sprintf("%s:%s->%s:%s", ce.CallerFile, ce.CallerSymbol, ce.CalleeFile, ce.CalleeSymbol)] = true
		}
		assert.True(t, edgePairs["crates/cli/src/main.rs:run_cli->crates/core/src/engine.rs:dispatch_task"])
		assert.True(t, edgePairs["crates/core/src/lib.rs:boot->crates/core/src/engine.rs:dispatch_task"])
		assert.True(t, edgePairs["crates/core/src/engine.rs:dispatch_task->crates/core/src/models.rs:from_env"])
		assert.True(t, edgePairs["crates/core/src/engine.rs:dispatch_task->crates/core/src/models.rs:get"])
		assert.True(t, edgePairs["crates/core/src/engine.rs:dispatch_task->crates/core/src/models.rs:insert"])
		assert.True(t, edgePairs["crates/core/src/engine.rs:dispatch_task->crates/core/src/models.rs:entry"])
		assert.True(t, edgePairs["crates/core/src/engine.rs:dispatch_task->crates/core/src/engine.rs:helper_step"])
	})

	t.Run("GoldenSymbols populated for Rust crate hub symbols", func(t *testing.T) {
		require.NotEmpty(t, graph.GoldenSymbols, "Rust cross-crate bindings should produce GoldenSymbols")
		names := make(map[string]bool)
		for _, g := range graph.GoldenSymbols {
			names[g.Name] = true
		}
		assert.True(t, names["dispatch_task"] || names["SessionConfig"])
	})
}

func TestSelectorCallIsolation_NonGoLanguages(t *testing.T) {
	defs := DefaultLanguageDefinitions()
	files := []SourceFileInput{
		{
			Path: "src/worker.ts",
			Content: `export function localHelper() {}
export function run(other: any) {
  other.localHelper();
  localHelper();
}
`,
		},
	}
	graph, err := defs.BuildSemanticGraph(files)
	require.NoError(t, err)
	require.Len(t, graph.CallEdges, 1, "only bare free localHelper() should create a CallEdge, not other.localHelper()")
	assert.Equal(t, 4, graph.CallEdges[0].Line)
}

func TestGoldenSymbols_SparseCallEdgeFallback(t *testing.T) {
	defs := DefaultLanguageDefinitions()
	files := []SourceFileInput{
		{
			Path: "Cargo.toml",
			Content: `[package]
name = "app"
`,
		},
		{
			Path: "src/main.rs",
			Content: `use crate::hub::*;
fn main() {
    crate::hub::execute();
}
`,
		},
		{
			Path: "src/hub.rs",
			Content: `pub fn execute() {}
`,
		},
		{
			Path:    "src/extra.rs",
			Content: `pub fn unused() {}`,
		},
	}
	graph, err := defs.BuildSemanticGraph(files)
	require.NoError(t, err)
	require.NotEmpty(t, graph.GoldenSymbols, "sparse importedBindings should fall back to PageRank-weighted CallEdges")
	assert.Equal(t, "execute", graph.GoldenSymbols[0].Name)
}
