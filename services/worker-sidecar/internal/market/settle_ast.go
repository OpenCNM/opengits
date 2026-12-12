package market

import (
	"context"
	"log"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/opengits/worker-sidecar/internal/armor"
	"github.com/opengits/worker-sidecar/internal/treesitter"
)

var (
	astScoreEngineOnce sync.Once
	astScoreEngine     *treesitter.Engine
)

func SetTsEngine(engine *treesitter.Engine) {
	if engine == nil {
		return
	}
	astScoreEngine = engine
}

func getAstScoreEngine() *treesitter.Engine {
	if astScoreEngine != nil {
		return astScoreEngine
	}
	astScoreEngineOnce.Do(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if eng, err := treesitter.NewEngineWithPoolSize(ctx, 2); err == nil {
			astScoreEngine = eng
		} else {
			log.Printf("[market-settle] WARN ast score engine init failed (%v) — re-audit counts zero code features (fail-closed)", err)
		}
	})
	return astScoreEngine
}

var validMermaidKeywords = []string{
	"flowchart", "graph", "sequencediagram", "classdiagram", "statediagram",
	"erdiagram", "xychart", "mindmap", "timeline", "gantt", "pie",
	"gitgraph", "journey", "quadrantchart", "requirementdiagram",
	"c4", "architecture", "block", "packet", "kanban", "sankey",
}

var leakedPromptSentinels = []string{
	"===CONTENT_BEGIN===",
	"<source_document>",
	"</source_document>",
	"<concept_manifest>",
	"<ALREADY_IN_TARGET_LANGUAGE>",
}

func hasUnclosedCodeFence(content string) bool {
	inFence := false
	var fenceChar byte
	fenceLen := 0
	for _, line := range strings.Split(content, "\n") {
		t := strings.TrimSpace(line)
		if !inFence {
			if len(t) >= 3 && (t[0] == '`' || t[0] == '~') {
				n := 0
				for n < len(t) && t[n] == t[0] {
					n++
				}
				if n >= 3 {
					inFence = true
					fenceChar = t[0]
					fenceLen = n
				}
			}
			continue
		}
		if len(t) >= fenceLen && t[0] == fenceChar {
			onlyFence := true
			for i := 0; i < len(t); i++ {
				if t[i] != fenceChar {
					onlyFence = false
					break
				}
			}
			if onlyFence {
				inFence = false
				fenceChar = 0
				fenceLen = 0
			}
		}
	}
	return inFence
}

func hasClosingFenceLine(body string) bool {
	return stripClosingFenceForAudit(body) != body
}

func stripClosingFenceForAudit(body string) string {
	lines := strings.Split(strings.TrimRight(body, "\n"), "\n")
	if len(lines) == 0 {
		return body
	}
	last := strings.TrimSpace(lines[len(lines)-1])
	if len(last) >= 3 && (last[0] == '`' || last[0] == '~') {
		onlyFence := true
		for i := 0; i < len(last); i++ {
			if last[i] != last[0] {
				onlyFence = false
				break
			}
		}
		if onlyFence {
			return strings.Join(lines[:len(lines)-1], "\n")
		}
	}
	return body
}

func isValidMermaidBlock(bodyWithClose string) bool {
	body := strings.TrimSpace(stripClosingFenceForAudit(bodyWithClose))
	if body == "" {
		return false
	}
	lines := strings.Split(body, "\n")
	idx := 0
	if strings.TrimSpace(lines[0]) == "---" {
		closedFM := false
		for idx = 1; idx < len(lines); idx++ {
			if strings.TrimSpace(lines[idx]) == "---" {
				closedFM = true
				idx++
				break
			}
		}
		if !closedFM {
			return false
		}
	}
	for idx < len(lines) {
		t := strings.TrimSpace(lines[idx])
		if t == "" || strings.HasPrefix(t, "%%") {
			idx++
			continue
		}
		lower := strings.ToLower(t)
		for _, kw := range validMermaidKeywords {
			if strings.HasPrefix(lower, kw) {
				if len(lower) == len(kw) {
					return true
				}
				next := lower[len(kw)]
				if next == ' ' || next == '\t' || next == '-' || next == ':' || next == '(' || kw == "c4" {
					return true
				}
			}
		}
		return false
	}
	return false
}

func countLeakedSentinels(content string) int {
	leaks := 0
	for _, reg := range armor.SplitFencedRegions(content) {
		if reg.IsFence {
			continue
		}
		for _, s := range leakedPromptSentinels {
			if strings.Contains(reg.Text, s) {
				leaks++
			}
		}
	}
	return leaks
}

func extractNonWhitespaceProseStats(content string) (proseRunes, hanRunes int) {
	for _, reg := range armor.SplitFencedRegions(content) {
		if reg.IsFence {
			continue
		}
		for _, r := range reg.Text {
			if unicode.IsSpace(r) {
				continue
			}
			proseRunes++
			if unicode.Is(unicode.Han, r) {
				hanRunes++
			}
		}
	}
	return proseRunes, hanRunes
}

func hasMarkdownSubheading(content string) bool {
	for _, reg := range armor.SplitFencedRegions(content) {
		if reg.IsFence {
			continue
		}
		for _, line := range strings.Split(reg.Text, "\n") {
			t := strings.TrimSpace(line)
			if strings.HasPrefix(t, "## ") || strings.HasPrefix(t, "### ") {
				return true
			}
		}
	}
	return false
}

type CodeBlockAstReport struct {
	TotalBlocks     int `json:"totalBlocks"`
	ValidAstBlocks  int `json:"validAstBlocks"`
	AstErrors       int `json:"astErrors"`
	ProductionNodes int `json:"productionNodes"`
	ModernNodes     int `json:"modernNodes"`
}

func normalizeCodeBlockLang(l string) string {
	l = strings.TrimPrefix(strings.ToLower(strings.TrimSpace(l)), ".")
	switch l {
	case "ts", "typescript", "mts", "cts", "tsx":
		return "tsx"
	case "js", "javascript", "mjs", "cjs", "jsx":
		return "javascript"
	case "go", "golang":
		return "go"
	case "py", "python", "py3", "python3":
		return "python"
	case "rs", "rust":
		return "rust"
	case "java":
		return "java"
	case "c":
		return "c"
	case "cpp", "c++", "cc", "cxx", "hpp", "h++":
		return "cpp"
	case "cs", "csharp", "c#":
		return "csharp"
	case "rb", "ruby":
		return "ruby"
	case "kt", "kotlin":
		return "kotlin"
	case "swift":
		return "swift"
	case "dart":
		return "dart"
	case "scala":
		return "scala"
	case "sh", "bash", "shell", "zsh":
		return "bash"
	case "ps1", "powershell", "pwsh":
		return "powershell"
	case "lua":
		return "lua"
	case "php":
		return "php"
	case "zig":
		return "zig"
	case "elixir", "ex", "exs":
		return "elixir"
	case "clj", "clojure":
		return "clojure"
	case "hs", "haskell":
		return "haskell"
	case "ml", "ocaml":
		return "ocaml"
	case "sol", "solidity":
		return "solidity"
	case "sql":
		return "sql"
	default:
		if detected := treesitter.DetectLanguage("file." + l); detected != "" {
			return detected
		}
		return l
	}
}

func containsProductionAstNodes(astStr string, code string) bool {
	if strings.Contains(astStr, "try_statement") ||
		strings.Contains(astStr, "catch_clause") ||
		strings.Contains(astStr, "except_clause") ||
		strings.Contains(astStr, "finally_clause") ||
		strings.Contains(astStr, "rescue") ||
		strings.Contains(astStr, "rescue_block") ||
		strings.Contains(astStr, "catch_block") ||
		strings.Contains(astStr, "catch_expression") ||
		strings.Contains(astStr, "guard_statement") ||
		strings.Contains(astStr, "do_statement") ||
		strings.Contains(astStr, "on_part") ||
		strings.Contains(astStr, "else_block") ||
		strings.Contains(astStr, "after_block") {
		return true
	}

	if strings.Contains(astStr, "raise_statement") ||
		strings.Contains(astStr, "throw_statement") ||
		strings.Contains(astStr, "throw_expression") ||
		strings.Contains(astStr, "rethrow_expression") ||
		strings.Contains(astStr, "assert_statement") ||
		strings.Contains(astStr, "assert_expression") ||
		strings.Contains(astStr, "revert_statement") ||
		strings.Contains(astStr, "try_expression") ||
		strings.Contains(astStr, "error_union_type") {
		return true
	}

	if strings.Contains(astStr, "defer_statement") ||
		strings.Contains(astStr, "errdefer_statement") ||
		strings.Contains(astStr, "with_statement") ||
		strings.Contains(astStr, "using_statement") ||
		strings.Contains(astStr, "using_declaration") ||
		strings.Contains(astStr, "try_with_resources_statement") {
		return true
	}

	if strings.Contains(astStr, "(nil)") ||
		strings.Contains(astStr, "(null)") ||
		strings.Contains(astStr, "nullptr") {
		if strings.Contains(astStr, "if_statement") ||
			strings.Contains(astStr, "binary_expression") ||
			strings.Contains(astStr, "unary_expression") {
			return true
		}
	}

	if strings.Contains(astStr, "call_expression") ||
		strings.Contains(astStr, "call function:") ||
		strings.Contains(astStr, "call target:") ||
		strings.Contains(astStr, "macro_invocation") ||
		strings.Contains(astStr, "command") {
		if strings.Contains(code, "panic") ||
			strings.Contains(code, "recover") ||
			strings.Contains(code, "require") ||
			strings.Contains(code, "assert") ||
			strings.Contains(code, "checkNotNull") ||
			strings.Contains(code, "check(") ||
			strings.Contains(code, "pcall") ||
			strings.Contains(code, "xpcall") ||
			strings.Contains(code, "unwrap_or") ||
			strings.Contains(code, "expect(") ||
			strings.Contains(code, "map_err") ||
			strings.Contains(code, "ok_or") ||
			strings.Contains(code, "trap") ||
			strings.Contains(code, "set -e") ||
			strings.Contains(code, "set -euo") ||
			strings.Contains(code, "exit 1") ||
			strings.Contains(code, "exit $?") ||
			strings.Contains(code, "die(") ||
			strings.Contains(code, "stop(") {
			return true
		}
	}

	if (strings.Contains(astStr, "match_arm") || strings.Contains(astStr, "case_clause") || strings.Contains(astStr, "stab_clause")) &&
		(strings.Contains(code, "Err") || strings.Contains(code, "None") || strings.Contains(code, ":error") || strings.Contains(code, "Failure")) {
		return true
	}

	if strings.Contains(astStr, "list_lit") && (strings.Contains(code, "catch") || strings.Contains(code, "throw")) {
		return true
	}

	return false
}

func containsModernAstNodes(astStr string) bool {
	return strings.Contains(astStr, "import_") ||
		strings.Contains(astStr, "import_spec") ||
		strings.Contains(astStr, "use_declaration") ||
		strings.Contains(astStr, "package_clause") ||
		strings.Contains(astStr, "export_statement") ||
		strings.Contains(astStr, "export_clause") ||
		strings.Contains(astStr, "namespace_use_declaration") ||
		strings.Contains(astStr, "await_expression") ||
		strings.Contains(astStr, "arrow_function") ||
		strings.Contains(astStr, "go_statement") ||
		strings.Contains(astStr, "channel_type") ||
		strings.Contains(astStr, "match_expression") ||
		strings.Contains(astStr, "lambda") ||
		strings.Contains(astStr, "closure_expression") ||
		strings.Contains(astStr, "type_parameter_list") ||
		strings.Contains(astStr, "actor_declaration") ||
		strings.Contains(astStr, "data_class") ||
		strings.Contains(astStr, "record_declaration") ||
		strings.Contains(astStr, "async_function_definition")
}

func AssessCodeBlockAstQuality(ctx context.Context, engine *treesitter.Engine, mdxContent string) CodeBlockAstReport {
	report := CodeBlockAstReport{}
	if engine == nil || strings.TrimSpace(mdxContent) == "" {
		return report
	}

	lines := strings.Split(mdxContent, "\n")
	inCode := false
	var curLang string
	var codeLines []string

	checkBlock := func() {
		if len(codeLines) == 0 {
			return
		}
		report.TotalBlocks++
		code := strings.Join(codeLines, "\n")

		canonicalLang := normalizeCodeBlockLang(curLang)
		parseCode := code
		if canonicalLang == "php" && !strings.Contains(code, "<?php") {
			parseCode = "<?php\n" + code
		}

		astStr, err := engine.DebugAST(canonicalLang, []byte(parseCode))
		if err != nil {
			report.AstErrors++
			return
		}

		report.ValidAstBlocks++
		if containsProductionAstNodes(astStr, code) {
			report.ProductionNodes++
		}
		if containsModernAstNodes(astStr) {
			report.ModernNodes++
		}
	}

	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "```") {
			if !inCode {
				inCode = true
				curLang = strings.TrimPrefix(trimmed, "```")
				// Guard against empty language tokens on unfenced code blocks before indexing [0].
				if fl := strings.Fields(curLang); len(fl) > 0 {
					curLang = strings.ToLower(fl[0])
				} else {
					curLang = ""
				}
				codeLines = nil
			} else {
				inCode = false
				checkBlock()
				codeLines = nil
			}
		} else if inCode {
			codeLines = append(codeLines, line)
		}
	}

	return report
}
