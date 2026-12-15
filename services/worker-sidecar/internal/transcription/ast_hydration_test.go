package transcription

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/opengits/worker-sidecar/internal/armor"
	"github.com/opengits/worker-sidecar/internal/treesitter"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBuildTreeSitterHydrationHooks_CanonicalRegistryLookup(t *testing.T) {
	outlineFn, syntaxValidFn := buildTreeSitterHydrationHooks(context.Background())
	require.NotNil(t, outlineFn)
	require.NotNil(t, syntaxValidFn)

	tests := []struct {
		name     string
		lang     string
		source   string
		wantOK   bool
		wantType bool
	}{
		{
			name:     "csharp canonical name differs from .cs extension",
			lang:     "csharp",
			source:   "public class Store {\n  public int Count;\n  public void Reset() {}\n}\n",
			wantOK:   true,
			wantType: true,
		},
		{
			name:     "dart class outline supported",
			lang:     "dart",
			source:   "class Box {\n  final int id;\n  Box(this.id);\n}\n",
			wantOK:   true,
			wantType: true,
		},
		{
			name:   "markdown skipped cleanly without error",
			lang:   "markdown",
			source: "# Title\n\nBody\n",
			wantOK: false,
		},
		{
			name:   "text skipped cleanly without error",
			lang:   "text",
			source: "plain text\n",
			wantOK: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out, ok := outlineFn(tt.lang, tt.source)
			assert.Equal(t, tt.wantOK, ok)
			if tt.wantOK {
				require.NotNil(t, out)
				assert.Equal(t, tt.wantType, out.IsTypeContainer)
				assert.False(t, out.HasSyntaxError)
				assert.True(t, syntaxValidFn(tt.lang, tt.source))
			}
		})
	}
}

func repeatMemberLines(t *testing.T, header, tpl string, count int, extra, footer string) string {
	t.Helper()
	var sb strings.Builder
	sb.WriteString(header + "\n")
	if extra != "" {
		sb.WriteString(extra + "\n")
	}
	for i := 0; i < count; i++ {
		line := strings.ReplaceAll(tpl, "{I}", fmt.Sprintf("%02d", i))
		line = strings.ReplaceAll(line, "{N}", fmt.Sprintf("%d", i+1))
		sb.WriteString(line + "\n")
	}
	sb.WriteString(footer + "\n")
	return sb.String()
}

func TestHydrationMultiLanguage_GroundingAndSyntaxInvariants(t *testing.T) {
	ctx := context.Background()
	outlineFn, syntaxValidFn := buildTreeSitterHydrationHooks(ctx)
	require.NotNil(t, outlineFn)
	require.NotNil(t, syntaxValidFn)

	for lang := range treesitter.LanguageToCFunction {
		assert.True(t, treesitter.IsSupportedLanguage(treesitter.CanonicalLanguage(lang)),
			"registered language %q must roundtrip through CanonicalLanguage", lang)
	}

	samples := []struct {
		lang string
		sym  string
		src  string
	}{
		{lang: "go", sym: "Server", src: repeatMemberLines(t, "type Server struct {", "\t// Field {I}\n\tField{I} string // inline {I}", 25, "", "}")},
		{lang: "rust", sym: "Session", src: repeatMemberLines(t, "pub struct Session {", "    /// Doc {I}\n    #[allow(dead_code)]\n    pub field_{I}: String, // inline {I}", 20, "", "}")},
		{lang: "typescript", sym: "Engine", src: repeatMemberLines(t, "export class Engine {", "  /** doc {I} */\n  readonly prop{I}: number = 1; // inline {I}", 25, "  run(): void { return; }", "}")},
		{lang: "javascript", sym: "Engine", src: repeatMemberLines(t, "class Engine {", "  // doc {I}\n  method{I}() { return 1; } // inline {I}", 25, "", "}")},
		{lang: "java", sym: "Service", src: repeatMemberLines(t, "public class Service {", "    /** doc {I} */\n    @Deprecated\n    public int field{I} = 0; // inline {I}", 20, "    @Override\n    public String toString() { return \"s\"; }", "}")},
		{lang: "csharp", sym: "Store", src: repeatMemberLines(t, "public class Store {", "    /// doc {I}\n    [Obsolete]\n    public int Prop{I} { get; set; } // inline {I}", 20, "    public void Run() { }", "}")},
		{lang: "kotlin", sym: "Repo", src: repeatMemberLines(t, "class Repo {", "    /** doc {I} */\n    @JvmField\n    val item{I}: Int = 1 // inline {I}", 20, "    override fun toString(): String = \"r\"", "}")},
		{lang: "swift", sym: "Controller", src: repeatMemberLines(t, "class Controller {", "    /// doc {I}\n    @objc\n    var item{I}: Int = 0 // inline {I}", 20, "    func start() -> Int { return 1 }", "}")},
		{lang: "dart", sym: "Translations", src: repeatMemberLines(t, "class Translations {", "  /// doc {I}\n  @override\n  String get k{I} => 'v'; // inline {I}", 20, "  late final Translations _root = this; // ignore: unused_field\n  @override\n  Translations copyWith() => Translations();", "}")},
		{lang: "php", sym: "Handler", src: repeatMemberLines(t, "<?php\nclass Handler {", "    /** doc {I} */\n    #[Attr]\n    public int $f{I} = 0; // inline {I}", 20, "    public function run(): void {}", "}")},
		{lang: "cpp", sym: "Worker", src: repeatMemberLines(t, "class Worker {", "    // doc {I}\n    int field_{I} = 0; // inline {I}", 25, "    void run() {}", "};")},
		{lang: "c", sym: "Packet", src: repeatMemberLines(t, "struct Packet {", "    /* doc {I} */\n    int f_{I}; // inline {I}", 25, "", "};")},
		{lang: "scala", sym: "Router", src: repeatMemberLines(t, "class Router {", "  /** doc {I} */\n  @deprecated\n  val route{I}: Int = 0 // inline {I}", 20, "  def run(): Int = 1", "}")},
		{lang: "solidity", sym: "Vault", src: repeatMemberLines(t, "contract Vault {", "    /// doc {I}\n    uint256 public slot{I}; // inline {I}", 25, "    function ping() public pure returns (uint256) { return 1; }", "}")},
		{lang: "zig", sym: "State", src: repeatMemberLines(t, "pub const State = struct {", "    /// doc {I}\n    f_{I}: u32 = 0, // inline {I}", 25, "", "};")},
		{lang: "python", sym: "run_pipeline", src: repeatMemberLines(t, "def run_pipeline(x):", "    step_{I} = compute({I})  # inline {I}", 45, "", "    return step_00")},
		{lang: "ruby", sym: "Service", src: repeatMemberLines(t, "class Service", "  def m{I}; {I}; end # inline {I}", 45, "", "end")},
		{lang: "elixir", sym: "Worker", src: repeatMemberLines(t, "defmodule Worker do", "  def f{I}, do: {I} # inline {I}", 45, "", "end")},
		{lang: "lua", sym: "run", src: repeatMemberLines(t, "function run(x)", "  local v{I} = {I} -- inline {I}", 45, "", "  return v00\nend")},
		{lang: "gleam", sym: "Config", src: repeatMemberLines(t, "pub type Config {", "  /// doc {I}\n  Config{I}(Int) // inline {I}", 25, "", "}")},
		{lang: "moonbit", sym: "State", src: repeatMemberLines(t, "pub struct State {", "  /// doc {I}\n  f{I} : Int // inline {I}", 25, "", "}")},
		{lang: "objc", sym: "Manager", src: repeatMemberLines(t, "@implementation Manager", "- (int)m{I} { return {I}; } // inline {I}", 45, "", "@end")},
		{lang: "bash", sym: "run", src: repeatMemberLines(t, "run() {", "  local v{I}={I} # inline {I}", 45, "", "}")},
		{lang: "powershell", sym: "Invoke-Work", src: repeatMemberLines(t, "function Invoke-Work {", "  $v{I} = {I} # inline {I}", 45, "", "}")},
		{lang: "mojo", sym: "run_kernel", src: repeatMemberLines(t, "def run_kernel(x: Int) -> Int:", "    var step_{I} = compute({I})  # inline {I}", 45, "", "    return step_00")},
		{lang: "lean", sym: "bigProof", src: repeatMemberLines(t, "def bigProof (n : Nat) : Nat :=", "  -- step {I}\n  let s{I} := n + {I}", 25, "", "  s00")},
		{lang: "nix", sym: "outputs", src: repeatMemberLines(t, "{", "  # attr {I}\n  pkg{I} = {I}; # inline {I}", 25, "", "}")},
		{lang: "hcl", sym: "resource", src: repeatMemberLines(t, "resource \"aws_s3_bucket\" \"logs\" {", "  # setting {I}\n  tag_{I} = \"v{I}\" # inline {I}", 25, "", "}")},
		{lang: "proto", sym: "User", src: repeatMemberLines(t, "message User {", "  // field {I}\n  string field_{I} = {N}; // inline {I}", 25, "", "}")},
	}

	for _, s := range samples {
		t.Run(s.lang, func(t *testing.T) {
			srcLines := normalizeArchiveLines(s.src)
			for _, asp := range []armor.CodeAspect{armor.AspectContract, armor.AspectCore} {
				proj := armor.SliceCodeSemanticProjectionWithAST(s.src, s.sym, s.lang, asp, 1, len(srcLines), 40, nil, outlineFn, syntaxValidFn)
				matched, reason := verifyFenceBodyMatchesArchive(srcLines, proj, 1, len(srcLines))
				assert.True(t, matched, "lang=%s aspect=%s grounding failed: %s", s.lang, asp, reason)
				assert.True(t, syntaxValidFn(s.lang, proj), "lang=%s aspect=%s syntax invalid:\n%s", s.lang, asp, proj)
			}
		})
	}
}
