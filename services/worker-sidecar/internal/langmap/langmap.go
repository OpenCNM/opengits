package langmap

import (
	"path/filepath"
	"strings"
)

// Single source of truth for file-extension to Tree-sitter grammar language mapping.
// Kept pure-data (no WASM embeds) so both treesitter and lightweight text packages (armor) share it.
var extToParserLanguage = map[string]string{
	".go":         "go",
	".py":         "python",
	".pyi":        "python",
	".pyw":        "python",
	".ts":         "tsx",
	".mts":        "tsx",
	".cts":        "tsx",
	".tsx":        "tsx",
	".js":         "javascript",
	".mjs":        "javascript",
	".cjs":        "javascript",
	".jsx":        "javascript",
	".java":       "java",
	".c":          "c",
	".h":          "c",
	".cpp":        "cpp",
	".cc":         "cpp",
	".cxx":        "cpp",
	".hpp":        "cpp",
	".hh":         "cpp",
	".hxx":        "cpp",
	".cs":         "csharp",
	".rs":         "rust",
	".php":        "php",
	".rb":         "ruby",
	".rake":       "ruby",
	".gemspec":    "ruby",
	".kt":         "kotlin",
	".kts":        "kotlin",
	".swift":      "swift",
	".dart":       "dart",
	".scala":      "scala",
	".sc":         "scala",
	".sh":         "bash",
	".bash":       "bash",
	".zsh":        "bash",
	".lua":        "lua",
	".ex":         "elixir",
	".exs":        "elixir",
	".zig":        "zig",
	".sql":        "sql",
	".html":       "html",
	".htm":        "html",
	".css":        "css",
	".json":       "json",
	".yml":        "yaml",
	".yaml":       "yaml",
	".vue":        "vue",
	".m":          "objc",
	".sol":        "solidity",
	".ps1":        "powershell",
	".psm1":       "powershell",
	".psd1":       "powershell",
	".ml":         "ocaml",
	".svelte":     "svelte",
	".hs":         "haskell",
	".r":          "r",
	".jl":         "julia",
	".clj":        "clojure",
	".cljs":       "clojure",
	".cljc":       "clojure",
	".edn":        "clojure",
	".pl":         "perl",
	".pm":         "perl",
	".pod":        "perl",
	".toml":       "toml",
	".cmake":      "cmake",
	".mk":         "make",
	".mak":        "make",
	".make":       "make",
	".dockerfile": "dockerfile",
	".gleam":      "gleam",
	".mbt":        "moonbit",
	".typ":        "typst",
	".mojo":       "mojo",
	".🔥":          "mojo",
	".lean":       "lean",
	".nix":        "nix",
	".tf":         "hcl",
	".tfvars":     "hcl",
	".hcl":        "hcl",
	".proto":      "proto",
}

// Checked only after extension lookup misses so mapped file extensions are never shadowed.
var basenameToParserLanguage = map[string]string{
	"dockerfile":     "dockerfile",
	"containerfile":  "dockerfile",
	"cmakelists.txt": "cmake",
	"makefile":       "make",
	"gnumakefile":    "make",
}

var basenamePrefixToParserLanguage = [][2]string{
	{"dockerfile.", "dockerfile"},
	{"containerfile.", "dockerfile"},
	{"makefile.", "make"},
}

// Only extensions whose Markdown fence display tag differs from the Tree-sitter parser grammar
// (or that are non-Tree-sitter text formats like markdown/scss).
var extFenceDisplayOverride = map[string]string{
	".ts":       "typescript",
	".mts":      "typescript",
	".cts":      "typescript",
	".jsx":      "jsx",
	".md":       "markdown",
	".markdown": "markdown",
	".mdx":      "markdown",
	".scss":     "css",
	".less":     "css",
}

// DetectParserLanguage resolves a file path to its Tree-sitter grammar name, or "" if unmapped.
func DetectParserLanguage(filePath string) string {
	ext := strings.ToLower(filepath.Ext(filePath))
	if lang, ok := extToParserLanguage[ext]; ok {
		return lang
	}
	base := strings.ToLower(filepath.Base(strings.ReplaceAll(filePath, "\\", "/")))
	if lang, ok := basenameToParserLanguage[base]; ok {
		return lang
	}
	for _, m := range basenamePrefixToParserLanguage {
		if strings.HasPrefix(base, m[0]) {
			return m[1]
		}
	}
	return ""
}

// DetectFenceLanguage resolves a file extension to a Markdown code-fence language tag,
// falling back to "text" for extensionless or unmapped files so callers can keep LLM-provided tags.
func DetectFenceLanguage(filePath string) string {
	ext := strings.ToLower(filepath.Ext(filePath))
	if ext == "" {
		return "text"
	}
	if lang, ok := extFenceDisplayOverride[ext]; ok {
		return lang
	}
	if lang, ok := extToParserLanguage[ext]; ok {
		return lang
	}
	return "text"
}
