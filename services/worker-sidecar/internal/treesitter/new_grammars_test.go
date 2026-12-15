package treesitter

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNewGrammarsEmbedded(t *testing.T) {
	tests := []struct {
		name         string
		lang         string
		source       string
		wantSymbols  int
		wantContains []string
	}{
		{
			name: "html parse-only", lang: "html",
			source:      "<html><body><h1>Hello</h1><p class=\"x\">World</p></body></html>",
			wantSymbols: 0,
		},
		{
			name: "css parse-only", lang: "css",
			source:      ".btn { color: red; }",
			wantSymbols: 0,
		},
		{
			name: "json parse-only", lang: "json",
			source:      `{"a": 1, "b": [true, null]}`,
			wantSymbols: 0,
		},
		{
			name: "yaml parse-only", lang: "yaml",
			source:      "name: demo\njobs:\n  build:\n    steps:\n      - run: echo hi\n",
			wantSymbols: 0,
		},
		{
			name: "vue symbols", lang: "vue",
			source:       "<template><div>{{ msg }}</div></template>\n<script>export default { data() { return { msg: 'hi' } } }</script>",
			wantSymbols:  1,
			wantContains: []string{"data"},
		},
		{
			name: "objc symbols", lang: "objc",
			source:       "#import <Foundation/Foundation.h>\n@interface Demo : NSObject\n@end\n@implementation Demo\n- (void)run {\n}\n@end\n",
			wantSymbols:  3,
			wantContains: []string{"Demo", "run"},
		},
		{
			name: "powershell symbols", lang: "powershell",
			source:       "function Get-Demo {\n  param([string]$Name)\n  Write-Output \"Hello $Name\"\n}\n",
			wantSymbols:  1,
			wantContains: []string{"Get-Demo"},
		},
		{
			name: "ocaml symbols", lang: "ocaml",
			source:       "module Demo = struct\n  let run x = x + 1\nend\n",
			wantSymbols:  2,
			wantContains: []string{"Demo", "run"},
		},
		{
			name: "haskell symbols", lang: "haskell",
			source:       "module Demo where\nimport Data.List (sort)\nrun :: Int -> Int\nrun x = x + 1\ndata Point = Point Int Int\n",
			wantSymbols:  2,
			wantContains: []string{"run", "Point"},
		},
		{
			name: "r symbols", lang: "r",
			source:       "run <- function(x) {\n  x + 1\n}\nprint(run(41))\n",
			wantSymbols:  1,
			wantContains: []string{"run"},
		},
		{
			name: "julia symbols", lang: "julia",
			source:       "module Demo\nrun(x) = x + 1\nstruct Point\n  x\n  y\nend\nend\n",
			wantSymbols:  3,
			wantContains: []string{"Demo", "run", "Point"},
		},
		{
			name: "svelte symbols", lang: "svelte",
			source:       "<script>\n  export let name;\n  function greet() { return `hello ${name}`; }\n</script>\n<h1>{greet()}</h1>",
			wantSymbols:  2,
			wantContains: []string{"name", "greet"},
		},
		{
			name: "clojure symbols", lang: "clojure",
			source:       "(ns demo.core)\n(defn run [x] (+ x 1))\n",
			wantSymbols:  1,
			wantContains: []string{"run"},
		},
		{
			name: "perl symbols", lang: "perl",
			source:       "package Demo;\nuse strict;\nuse File::Spec;\nsub run {\n  my ($x) = @_;\n  return $x + 1;\n}\n1;\n",
			wantSymbols:  2,
			wantContains: []string{"Demo", "run"},
		},
		{
			name: "solidity symbols", lang: "solidity",
			source:       "pragma solidity ^0.8.0;\ncontract Demo {\n    function run(uint x) public pure returns (uint) { return x + 1; }\n}\n",
			wantSymbols:  2,
			wantContains: []string{"Demo", "run"},
		},
		{
			name: "toml parse-only", lang: "toml",
			source:      "[package]\nname = \"demo\"\nversion = \"0.1.0\"\n",
			wantSymbols: 0,
		},
		{
			name: "dockerfile stage symbols", lang: "dockerfile",
			source:       "FROM golang:1.22 AS builder\nWORKDIR /src\nRUN go build ./...\n\nFROM scratch\nCOPY --from=builder /out/app /app\n",
			wantSymbols:  1,
			wantContains: []string{"builder"},
		},
		{
			name: "cmake function symbols", lang: "cmake",
			source:       "cmake_minimum_required(VERSION 3.16)\nproject(demo)\nfunction(add_target name)\n  add_executable(${name} main.c)\nendfunction()\nmacro(setup_dirs)\nendmacro()\n",
			wantSymbols:  2,
			wantContains: []string{"add_target", "setup_dirs"},
		},
		{
			name: "make parse-only", lang: "make",
			source:      "build: main.o\n\tgcc -o app main.o\nmain.o: main.c\n\tgcc -c main.c\n",
			wantSymbols: 0,
		},
		{
			name: "gleam symbols", lang: "gleam",
			source:       "import gleam/io\n\npub fn run(name: String) -> String {\n  \"Hello, \" <> name\n}\n\npub type Shape {\n  Circle(Float)\n}\n\npub fn main() {\n  io.println(run(\"world\"))\n}\n",
			wantSymbols:  3,
			wantContains: []string{"run", "Shape", "main"},
		},
		{
			name: "moonbit symbols", lang: "moonbit",
			source:       "pub fn fibonacci(n: Int) -> Int {\n  if n < 2 { n } else { fibonacci(n - 1) + fibonacci(n - 2) }\n}\n\npub struct Point {\n  x: Double\n}\n\npub enum Shape {\n  Circle(Double)\n}\n\nfn init {\n  println(1)\n}\n",
			wantSymbols:  4,
			wantContains: []string{"fibonacci", "Point", "Shape", "init"},
		},
		{
			name: "typst symbols", lang: "typst",
			source:       "#let greet(name) = \"Hello, \" + name\n#let version = \"1.0\"\n\n= Demo\n#greet(\"world\")\n",
			wantSymbols:  2,
			wantContains: []string{"greet", "version"},
		},
		{
			name: "mojo symbols", lang: "mojo",
			source:       "from math import sqrt\n\ntrait Measurable:\n    def length(self) -> Int:\n        ...\n\nstruct Vector:\n    var x: Float64\n\ndef compute(v: Vector) -> Float64:\n    return sqrt(v.x)\n",
			wantSymbols:  4,
			wantContains: []string{"Measurable", "length", "Vector", "compute"},
		},
		{
			name: "lean symbols", lang: "lean",
			source:       "import Mathlib.Data.Nat.Basic\n\nnamespace Demo\n\nstructure Point where\n  x : Nat\n  y : Nat\n\ndef addOne (n : Nat) : Nat := n + 1\n\ntheorem addZero (n : Nat) : n + 0 = n := rfl\n\nend Demo\n",
			wantSymbols:  4,
			wantContains: []string{"Demo", "Point", "addOne", "addZero"},
		},
		{
			name: "nix symbols", lang: "nix",
			source:       "{\n  mkPackage = { pkgs }: pkgs.hello;\n  outputs = { default = 1; };\n}\n",
			wantSymbols:  2,
			wantContains: []string{"mkPackage", "outputs"},
		},
		{
			name: "hcl symbols", lang: "hcl",
			source:       "resource \"aws_s3_bucket\" \"logs\" {\n  bucket = \"opengits-logs\"\n}\n\nvariable \"region\" {\n  default = \"us-east-1\"\n}\n",
			wantSymbols:  2,
			wantContains: []string{"resource", "variable"},
		},
		{
			name: "proto symbols", lang: "proto",
			source:       "syntax = \"proto3\";\nimport \"google/protobuf/timestamp.proto\";\n\nmessage User {\n  string id = 1;\n}\n\nenum Role {\n  ROLE_UNSPECIFIED = 0;\n}\n\nservice UserService {\n  rpc GetUser (User) returns (User);\n}\n",
			wantSymbols:  4,
			wantContains: []string{"User", "Role", "UserService", "GetUser"},
		},
	}

	engine, err := NewEngine(context.Background())
	if err != nil {
		t.Fatalf("engine init failed: %v", err)
	}
	t.Cleanup(func() { _ = engine.Close() })

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			res, err := engine.ParseAndExtract(context.Background(), tt.lang, []byte(tt.source))
			if err != nil {
				t.Fatalf("parse/extract failed: %v", err)
			}
			if len(res.Symbols) != tt.wantSymbols {
				t.Fatalf("symbols = %d, want %d (got: %+v)", len(res.Symbols), tt.wantSymbols, res.Symbols)
			}
			for _, want := range tt.wantContains {
				found := false
				for _, s := range res.Symbols {
					if s.Name == want {
						found = true
						break
					}
				}
				if !found {
					t.Errorf("expected symbol %q not found", want)
				}
			}
		})
	}
}

func TestDetectLanguageNewExtensions(t *testing.T) {
	cases := map[string]string{
		"a.html": "html", "a.htm": "html", "a.css": "css", "a.json": "json",
		"a.yml": "yaml", "a.yaml": "yaml", "a.vue": "vue", "a.m": "objc",
		"a.sol": "solidity", "a.ps1": "powershell", "a.psm1": "powershell",
		"a.psd1": "powershell", "a.ml": "ocaml",
		"a.svelte": "svelte", "a.hs": "haskell", "a.r": "r", "a.jl": "julia",
		"a.clj": "clojure", "a.cljs": "clojure", "a.edn": "clojure",
		"a.pl": "perl", "a.pm": "perl",
		"a.toml": "toml", "Dockerfile": "dockerfile", "Containerfile.dev": "dockerfile",
		"CMakeLists.txt": "cmake", "a.cmake": "cmake", "Makefile": "make", "a.mk": "make",
		"a.gleam": "gleam", "a.mbt": "moonbit", "a.typ": "typst",
		"a.mojo": "mojo", "a.🔥": "mojo", "a.lean": "lean", "flake.nix": "nix",
		"main.tf": "hcl", "vars.tfvars": "hcl", "app.hcl": "hcl", "service.proto": "proto",
	}
	for path, want := range cases {
		if got := DetectLanguage(path); got != want {
			t.Errorf("DetectLanguage(%q) = %q, want %q", path, got, want)
		}
	}
}

func TestMojoAndLeanExportVisibility(t *testing.T) {
	engine, err := NewEngineWithPoolSize(context.Background(), 1)
	require.NoError(t, err)
	t.Cleanup(func() { _ = engine.Close() })

	tests := []struct {
		name     string
		lang     string
		source   string
		wantExps map[string]bool
	}{
		{
			name: "mojo underscore and nested visibility",
			lang: "mojo",
			source: `struct PublicVec:
    var x: Int
    def nested_method(self) -> Int:
        return self.x

struct _PrivateBuf:
    var n: Int

def public_compute(x: Int) -> Int:
    def inner_helper(y: Int) -> Int:
        return y + 1
    return inner_helper(x)

def _private_helper(x: Int) -> Int:
    return x * 2
`,
			wantExps: map[string]bool{
				"PublicVec":       true,
				"nested_method":   false,
				"_PrivateBuf":     false,
				"public_compute":  true,
				"inner_helper":    false,
				"_private_helper": false,
			},
		},
		{
			name: "lean private vs public and protected declarations",
			lang: "lean",
			source: `namespace Demo

def publicDef (n : Nat) : Nat := n + 1

private def privateDef (n : Nat) : Nat := n + 2

protected def protectedDef (n : Nat) : Nat := n + 3

private theorem privateThm (n : Nat) : n = n := rfl

theorem publicThm (n : Nat) : n + 0 = n := rfl

private structure PrivateBox where
  val : Nat

structure PublicBox where
  val : Nat

end Demo
`,
			wantExps: map[string]bool{
				"Demo":         true,
				"publicDef":    true,
				"privateDef":   false,
				"protectedDef": true,
				"privateThm":   false,
				"publicThm":    true,
				"PrivateBox":   false,
				"PublicBox":    true,
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			res, err := engine.ParseAndExtract(context.Background(), tt.lang, []byte(tt.source))
			require.NoError(t, err)

			got := make(map[string]*bool, len(res.Symbols))
			for _, sym := range res.Symbols {
				got[sym.Name] = sym.Exported
			}
			for symName, want := range tt.wantExps {
				ptr, ok := got[symName]
				require.True(t, ok, "symbol %q missing from extraction", symName)
				require.NotNil(t, ptr, "symbol %q must have deterministic Exported pointer", symName)
				assert.Equal(t, want, *ptr, "Exported mismatch for %s", symName)
			}
		})
	}
}
