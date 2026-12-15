package rsg

import (
	"context"
	"fmt"
	"log"
	"maps"
	"sort"
	"strings"
	"sync"
	"unicode"

	"github.com/opengits/worker-sidecar/internal/treesitter"
)

// Warn once per process when tsEngine is absent to avoid per-file log flooding.
var tsEngineWarnOnce sync.Once

// Languages whose .scm queries extract imports directly via Tree-sitter AST.
// When AST parsing succeeds for these languages and yields 0 imports, we must NOT
// fall back to ExtractImportPaths (which would incur a redundant 2nd WASM parse + regex scan).
var tsLanguagesWithAstImports = map[string]bool{
	"c": true, "clojure": true, "cpp": true, "csharp": true, "dart": true,
	"elixir": true, "gleam": true, "go": true, "haskell": true, "java": true,
	"javascript": true, "julia": true, "kotlin": true, "lean": true, "lua": true,
	"mojo": true, "moonbit": true, "objc": true, "perl": true, "php": true,
	"proto": true, "python": true, "ruby": true, "rust": true, "scala": true,
	"solidity": true, "svelte": true, "swift": true, "tsx": true, "typescript": true,
	"vue": true, "zig": true,
}

func warnTsEngineUnavailable() {
	tsEngineWarnOnce.Do(func() {
		log.Printf("[RsgAst] tree-sitter engine unavailable (init failed); AST symbols skipped for all files — check wasm runtime")
	})
}

var ignoredCallKeywords = map[string]bool{
	"if": true, "else": true, "for": true, "while": true, "switch": true,
	"catch": true, "return": true, "sizeof": true, "typeof": true, "new": true,
	"super": true, "this": true, "import": true, "export": true, "function": true,
	"func": true, "fn": true, "def": true, "class": true, "struct": true,
	"interface": true, "type": true, "case": true, "select": true, "defer": true,
	"go": true, "panic": true, "throw": true, "try": true, "finally": true,
	"with": true, "yield": true, "from": true, "as": true, "let": true, "const": true,
	"var": true, "match": true, "loop": true, "trait": true, "impl": true,
	"package": true,
}

func ExtractSymbols(defs *LanguageDefinitions, content, filePath string) *FileAstExtraction {
	if defs == nil {
		return &FileAstExtraction{}
	}
	return defs.ExtractFileAst(content, filePath)
}

func (d *LanguageDefinitions) ExtractSymbols(content, filePath string) []SymbolEntry {
	if d == nil {
		return nil
	}
	res := d.ExtractFileAst(content, filePath)
	if res == nil {
		return nil
	}
	return res.Symbols
}

type ImportRecord struct {
	Module   string            `json:"module"`
	Bindings []string          `json:"bindings"`
	Aliases  map[string]string `json:"aliases,omitempty"`
	Blank    bool              `json:"blank,omitempty"`
	Dot      bool              `json:"dot,omitempty"`
}

type CallSite struct {
	Name       string `json:"name"`
	Line       int    `json:"line"`
	Qualifier  string `json:"qualifier,omitempty"`
	IsSelector bool   `json:"isSelector,omitempty"`
}

type FileAstExtraction struct {
	PackageName         string         `json:"packageName,omitempty"`
	MethodLines         []int          `json:"methodLines,omitempty"`
	TraitMethodLines    []int          `json:"traitMethodLines,omitempty"`
	Symbols             []SymbolEntry  `json:"symbols"`
	TestSymbols         []SymbolEntry  `json:"testSymbols,omitempty"`
	Imports             []ImportRecord `json:"imports"`
	ModDecls            []string       `json:"modDecls,omitempty"`
	CallSites           []CallSite     `json:"callSites"`
	ReferencedConstants []string       `json:"referencedConstants"`
	RawImports          []string       `json:"rawImports,omitempty"`
}

func (f *FileAstExtraction) Clone() *FileAstExtraction {
	if f == nil {
		return nil
	}
	var methodLines []int
	if len(f.MethodLines) > 0 {
		methodLines = make([]int, len(f.MethodLines))
		copy(methodLines, f.MethodLines)
	}
	var traitMethodLines []int
	if len(f.TraitMethodLines) > 0 {
		traitMethodLines = make([]int, len(f.TraitMethodLines))
		copy(traitMethodLines, f.TraitMethodLines)
	}
	c := &FileAstExtraction{
		PackageName:         f.PackageName,
		MethodLines:         methodLines,
		TraitMethodLines:    traitMethodLines,
		Symbols:             make([]SymbolEntry, len(f.Symbols)),
		TestSymbols:         append([]SymbolEntry(nil), f.TestSymbols...),
		Imports:             make([]ImportRecord, len(f.Imports)),
		ModDecls:            append([]string(nil), f.ModDecls...),
		CallSites:           make([]CallSite, len(f.CallSites)),
		ReferencedConstants: make([]string, len(f.ReferencedConstants)),
		RawImports:          make([]string, len(f.RawImports)),
	}
	copy(c.Symbols, f.Symbols)
	for i, imp := range f.Imports {
		bindings := make([]string, len(imp.Bindings))
		copy(bindings, imp.Bindings)
		c.Imports[i] = ImportRecord{
			Module:   imp.Module,
			Bindings: bindings,
			Aliases:  maps.Clone(imp.Aliases),
			Blank:    imp.Blank,
			Dot:      imp.Dot,
		}
	}
	copy(c.CallSites, f.CallSites)
	copy(c.ReferencedConstants, f.ReferencedConstants)
	copy(c.RawImports, f.RawImports)
	return c
}

func (d *LanguageDefinitions) ExtractFileAstWithSha(content string, filePath string, blobSha string) *FileAstExtraction {
	if content == "" || filePath == "" {
		return &FileAstExtraction{
			Symbols:             []SymbolEntry{},
			Imports:             []ImportRecord{},
			CallSites:           []CallSite{},
			ReferencedConstants: []string{},
			RawImports:          []string{},
		}
	}

	lang := d.DetectLanguage(filePath)
	if lang == nil {
		return &FileAstExtraction{
			Symbols:             []SymbolEntry{},
			Imports:             []ImportRecord{},
			CallSites:           []CallSite{},
			ReferencedConstants: []string{},
			RawImports:          []string{},
		}
	}

	langName := lang.Name
	cache := GetDefaultAstCache()

	if blobSha == "" && len(content) > 0 {
		blobSha = ComputeContentSha(content)
	}

	cacheKey := MakeAstCacheKey(blobSha, langName)
	if cache != nil && cacheKey != "" {
		if cached, ok := cache.Get(cacheKey); ok {
			return cached
		}
	}

	res := d.extractFileAstInternal(content, filePath, lang, langName)

	if cache != nil && cacheKey != "" && res != nil {
		cache.Put(cacheKey, res)
	}

	return res
}

func (d *LanguageDefinitions) ExtractFileAst(content string, filePath string) *FileAstExtraction {
	return d.ExtractFileAstWithSha(content, filePath, "")
}

func (d *LanguageDefinitions) extractFileAstInternal(content string, filePath string, lang *LanguageDefinition, langName string) *FileAstExtraction {
	exportConvention := "all_top_level"
	importBindingStyle := "none"
	if lang.ExportConvention != "" {
		exportConvention = lang.ExportConvention
	}
	if lang.ImportBindingStyle != "" {
		importBindingStyle = lang.ImportBindingStyle
	}

	var symbols []SymbolEntry
	var testSymbols []SymbolEntry
	var callSites []CallSite
	var methodLines []int
	var traitMethodLines []int
	var packageName string
	var tsRes *treesitter.ExtractionResult

	// Fail-visible: return zero symbols instead of regex heuristics when grammar or engine is unavailable.
	tsLang := treesitter.DetectLanguage(filePath)
	if tsLang == "" {
		log.Printf("[RsgAst] no tree-sitter grammar mapped for %s; AST symbols skipped", filePath)
	}
	if tsLang != "" {
		if syms, tSyms, cs, ml, tml, pkg, res, ok := d.extractFromTreeSitter(filePath, tsLang, content, exportConvention); ok {
			symbols = syms
			testSymbols = tSyms
			callSites = cs
			methodLines = ml
			traitMethodLines = tml
			packageName = pkg
			tsRes = res
		}
	}

	var imports []ImportRecord
	var modDecls []string
	if tsRes != nil && len(tsRes.ModDecls) > 0 {
		modDecls = append(modDecls, tsRes.ModDecls...)
	}
	if tsRes != nil && len(tsRes.Imports) > 0 {
		for _, imp := range tsRes.Imports {
			imports = append(imports, ImportRecord{
				Module:   imp.Module,
				Bindings: imp.Bindings,
				Aliases:  maps.Clone(imp.Aliases),
				Blank:    imp.Blank,
				Dot:      imp.Dot,
			})
		}
	} else if tsRes == nil {
		// Tree-sitter did not parse (no grammar mapped or engine unavailable): allow regex fallback.
		lines := strings.Split(content, "\n")
		imports = d.extractFallbackImports(content, filePath, lines, importBindingStyle)
	} else if !tsLanguagesWithAstImports[tsLang] {
		// Tree-sitter parsed a grammar whose .scm lacks import queries (e.g. r/ocaml/typst):
		// run only regex import patterns directly without triggering a redundant 2nd WASM parse.
		imports = extractRegexOnlyImports(lang, content)
	}

	var refConstants []string
	if tsRes != nil && len(tsRes.ReferencedConstants) > 0 {
		refConstants = append(refConstants, tsRes.ReferencedConstants...)
	} else {
		refConstants = []string{}
	}

	rawImportsSet := make(map[string]bool)
	for _, imp := range imports {
		if imp.Module != "" {
			rawImportsSet[imp.Module] = true
		}
	}
	rawImports := make([]string, 0, len(rawImportsSet))
	for m := range rawImportsSet {
		rawImports = append(rawImports, m)
	}
	sort.Strings(rawImports)

	return &FileAstExtraction{
		PackageName:         packageName,
		MethodLines:         methodLines,
		TraitMethodLines:    traitMethodLines,
		Symbols:             symbols,
		TestSymbols:         testSymbols,
		Imports:             imports,
		ModDecls:            modDecls,
		CallSites:           callSites,
		ReferencedConstants: refConstants,
		RawImports:          rawImports,
	}
}

func extractRegexOnlyImports(lang *LanguageDefinition, content string) []ImportRecord {
	if lang == nil || len(lang.compiledPatterns) == 0 || content == "" {
		return nil
	}
	rawSet := make(map[string]bool)
	for _, re := range lang.compiledPatterns {
		for _, sm := range re.FindAllStringSubmatch(content, -1) {
			for i := 1; i < len(sm); i++ {
				if sm[i] != "" {
					rawSet[sm[i]] = true
					break
				}
			}
		}
	}
	if len(rawSet) == 0 {
		return nil
	}
	mods := make([]string, 0, len(rawSet))
	for m := range rawSet {
		mods = append(mods, m)
	}
	sort.Strings(mods)
	out := make([]ImportRecord, 0, len(mods))
	for _, m := range mods {
		out = append(out, ImportRecord{
			Module:   m,
			Bindings: []string{},
		})
	}
	return out
}

func (d *LanguageDefinitions) extractFromTreeSitter(
	filePath string,
	tsLang string,
	content string,
	exportConvention string,
) ([]SymbolEntry, []SymbolEntry, []CallSite, []int, []int, string, *treesitter.ExtractionResult, bool) {
	ts := d.GetTsEngine()
	if ts == nil {
		warnTsEngineUnavailable()
		return nil, nil, nil, nil, nil, "", nil, false
	}
	tsRes, err := ts.ParseAndExtract(context.Background(), tsLang, []byte(content))
	if err != nil || tsRes == nil {
		log.Printf("[RsgAst] tree-sitter extract failed for %s (%s): %v; AST symbols skipped", filePath, tsLang, err)
		return nil, nil, nil, nil, nil, "", nil, false
	}

	var symbols []SymbolEntry
	var testSymbols []SymbolEntry
	var methodLines []int
	var traitMethodLines []int
	seenMethodLine := make(map[int]bool)
	seenTraitLine := make(map[int]bool)
	for _, s := range tsRes.Symbols {
		if s.IsTest {
			testSymbols = append(testSymbols, SymbolEntry{
				Name:      s.Name,
				Kind:      s.Kind,
				StartLine: s.StartLine,
				EndLine:   s.EndLine,
				Exported:  false,
			})
			continue
		}

		isExported := resolveSymbolExported(s, exportConvention)

		symbols = append(symbols, SymbolEntry{
			Name:      s.Name,
			Kind:      s.Kind,
			StartLine: s.StartLine,
			EndLine:   s.EndLine,
			Exported:  isExported,
		})
		if s.IsMethod && s.StartLine > 0 && !seenMethodLine[s.StartLine] {
			seenMethodLine[s.StartLine] = true
			methodLines = append(methodLines, s.StartLine)
		}
		if s.IsTraitImpl && s.StartLine > 0 && !seenTraitLine[s.StartLine] {
			seenTraitLine[s.StartLine] = true
			traitMethodLines = append(traitMethodLines, s.StartLine)
		}
	}

	declaredAtLine := make(map[string]map[int]bool)
	for _, sym := range symbols {
		if declaredAtLine[sym.Name] == nil {
			declaredAtLine[sym.Name] = make(map[int]bool)
		}
		declaredAtLine[sym.Name][sym.StartLine] = true
	}

	maxCallSites := d.Config.MaxCallSitesPerFile
	if maxCallSites <= 0 {
		maxCallSites = 500
	}
	inTestSpan := func(line int) bool {
		for _, ts := range testSymbols {
			if ts.StartLine > 0 && line >= ts.StartLine && line <= ts.EndLine {
				return true
			}
		}
		return false
	}

	var callSites []CallSite
	seenCallAtLine := make(map[string]bool)
	for _, cs := range tsRes.CallSites {
		if len(callSites) >= maxCallSites {
			break
		}
		if ignoredCallKeywords[cs.Name] || inTestSpan(cs.Line) {
			continue
		}
		if declaredAtLine[cs.Name] != nil && declaredAtLine[cs.Name][cs.Line] {
			continue
		}
		callKey := fmt.Sprintf("%s:%d:%s:%t", cs.Name, cs.Line, cs.Qualifier, cs.IsSelector)
		if seenCallAtLine[callKey] {
			continue
		}
		seenCallAtLine[callKey] = true
		callSites = append(callSites, CallSite{
			Name:       cs.Name,
			Line:       cs.Line,
			Qualifier:  cs.Qualifier,
			IsSelector: cs.IsSelector,
		})
	}

	return symbols, testSymbols, callSites, methodLines, traitMethodLines, tsRes.PackageName, tsRes, true
}

func resolveSymbolExported(s treesitter.SymbolMatch, exportConvention string) bool {
	if s.Exported != nil {
		return *s.Exported
	}
	switch exportConvention {
	case "capitalized_name":
		r := []rune(s.Name)
		return len(r) > 0 && unicode.IsUpper(r[0])
	case "wrapper_declaration", "visibility_modifier":
		return false
	case "all_top_level":
		fallthrough
	default:
		return !strings.HasPrefix(s.Name, "_")
	}
}
