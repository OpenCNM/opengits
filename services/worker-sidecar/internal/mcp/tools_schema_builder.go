package mcp

import "encoding/json"

type toolScope int

const (
	scopeSingleRepo toolScope = iota
	scopeHub
	scopeBundle
)

type schemaProp map[string]any

const jsonSchemaDraft202012 = "https://json-schema.org/draft/2020-12/schema"

func buildToolSchema(props map[string]schemaProp, required []string) json.RawMessage {
	obj := map[string]any{
		"$schema":    jsonSchemaDraft202012,
		"type":       "object",
		"properties": props,
	}
	if len(required) > 0 {
		obj["required"] = required
	}
	raw, err := json.Marshal(obj)
	if err != nil {
		panic("mcp: failed to marshal tool schema: " + err.Error())
	}
	return json.RawMessage(raw)
}

func withMultiRepoScope(props map[string]schemaProp, repoDesc string) {
	props["repository"] = schemaProp{"type": "string", "description": repoDesc}
	props["edition"] = schemaProp{"type": "string", "description": "Optional edition key."}
}

func buildBrowseTool(scope toolScope) ToolDefinition {
	viewDesc := `"outline" (nav tree), "architecture" (C4 + cross-file ExecutionSpine), "concepts" (KG concepts), "course_map", "resources", "recommend", or "coverage".`
	desc := `Browse tutorials, repo nav tree, doc TOC, or C4 topology + cross-file ExecutionSpine (view="architecture"). Omit "repository" on Hub/Bundle to list tutorials.`
	props := map[string]schemaProp{
		"path": {"type": "string", "description": `Doc path for TOC, or subsystem name when view="architecture".`},
		"view": {
			"type":        "string",
			"default":     "outline",
			"enum":        []string{"outline", "architecture", "concepts", "course_map", "resources", "coverage", "recommend"},
			"description": viewDesc,
		},
		"token_budget": {"type": "number", "default": 1800, "minimum": 1, "description": "Max response tokens"},
	}

	switch scope {
	case scopeHub:
		desc = `Browse tutorials, repo nav tree, doc TOC, or C4 topology + cross-file ExecutionSpine (view="architecture"). Omit "repository" to list Hub tutorials.`
		props["view"]["description"] = `With "repository": "outline"|"architecture"|"concepts"|"course_map"|"resources". Without: list tutorials (or "recommend"|"coverage").`
		props["category"] = schemaProp{"type": "string", "description": "Category filter when listing Hub tutorials."}
		props["query"] = schemaProp{"type": "string", "description": `Keyword filter for tutorial list or "recommend"/"coverage".`}
		withMultiRepoScope(props, `Optional "owner/repo[@edition]"; omit to list all Hub tutorials.`)
	case scopeBundle:
		desc = `List bundle repositories (omit "repository"), or inspect a bundled repo's outline, doc TOC, or C4 + ExecutionSpine architecture.`
		props["view"]["description"] = `With "repository": "outline"|"architecture"|"concepts"|"course_map"|"resources". Without: list repos.`
		props["category"] = schemaProp{"type": "string", "description": "Category filter."}
		props["query"] = schemaProp{"type": "string", "description": "Keyword filter."}
		withMultiRepoScope(props, `Optional "owner/repo[@edition]".`)
	}

	return ToolDefinition{
		Name:        "browse",
		Description: desc,
		InputSchema: buildToolSchema(props, nil),
		Annotations: readOnlyAnnotations,
	}
}

func buildSearchTool(scope toolScope) ToolDefinition {
	desc := `Hybrid search across docs, AST code symbols, architecture, and gotchas. Default filter="all" fuses doc locators + matching AST symbols + gotcha alerts.`
	props := map[string]schemaProp{
		"query": {"type": "string", "description": `Keyword, symbol, concept, or gotcha scenario. Optional when filter="symbols" (lists top PageRank anchors).`},
		"filter": {
			"type":        "string",
			"default":     "all",
			"enum":        []string{"all", "docs", "code", "architecture", "concept", "gotchas", "symbols"},
			"description": `"all" (fuses doc locators + AST symbols + gotchas), "docs", "code", "architecture", "concept", "gotchas", or "symbols".`,
		},
		"file": {"type": "string", "description": `File filter for filter="symbols".`},
		"role": {
			"type":        "string",
			"enum":        []string{"all", "core_contract", "entry_point", "pipeline_flow", "leaf_utility"},
			"description": `AST role filter for filter="symbols".`,
		},
		"token_budget": {"type": "number", "default": 1600, "minimum": 1, "description": "Max response tokens"},
		"detail": {
			"type":        "string",
			"default":     "locator",
			"enum":        []string{"locator", "summary", "full"},
			"description": `"locator" (compact addresses+snippets), "summary", or "full".`,
		},
		"limit": {"type": "integer", "minimum": 1, "maximum": 30, "description": "Max hits (gotchas: 5, symbols: 10)."},
	}

	switch scope {
	case scopeHub:
		desc = `Hybrid search across Hub tutorials: fuses doc locators + matching AST symbols + gotcha alerts. Pass "repository" (supports comma-separated multi-repo scoping like "a/b,c/d") or omit for whole Hub.`
		withMultiRepoScope(props, `Optional "owner/repo[@edition]" (or comma-separated list on Hub); omit for whole Hub.`)
	case scopeBundle:
		desc = `Hybrid search across bundle repos (or scope via "repository"): fuses doc locators + AST symbols + gotcha alerts.`
		withMultiRepoScope(props, `Optional "owner/repo[@edition]".`)
	}

	return ToolDefinition{
		Name:        "search",
		Description: desc,
		InputSchema: buildToolSchema(props, nil),
		Annotations: readOnlyAnnotations,
	}
}

func buildReadTool(scope toolScope) ToolDefinition {
	desc := `Read doc/section by target ("path#heading") with anchored code symbols, or explore a KG concept (concept + action). Drill into code via read_code.`
	props := map[string]schemaProp{
		"target":  {"type": "string", "description": `Doc path or section address ("path#heading") from search/browse.`},
		"concept": {"type": "string", "description": "KG concept name/slug to inspect."},
		"action": {
			"type":        "string",
			"default":     "details",
			"enum":        []string{"details", "neighbors", "path", "quiz", "editions"},
			"description": `Concept action: "details"|"neighbors"|"path"|"quiz"|"editions".`,
		},
		"aspect": {
			"type":        "string",
			"enum":        []string{"full", "architecture", "contract"},
			"description": `Doc slice: "architecture" (design/diagrams), "contract" (APIs/code/tables), or "full" (complete text; omitted auto-digests huge chapters).`,
		},
		"token_budget": {"type": "number", "default": 2800, "minimum": 1, "description": "Max response tokens"},
		"repository":   {"type": "string", "description": `Optional "owner/repo[@edition]" scope.`},
	}

	var required []string
	switch scope {
	case scopeHub:
		desc = `Read doc/section by target ("path#heading") with anchored code symbols, or explore a KG concept (concept + action). On Hub, "repository" is required.`
		withMultiRepoScope(props, `Repository "owner/repo[@edition]" (see browse).`)
		required = []string{"repository"}
	case scopeBundle:
		desc = `Read doc/section (target="path#heading") or KG concept inside a bundle repo ("repository" required).`
		withMultiRepoScope(props, `Repository "owner/repo[@edition]".`)
		required = []string{"repository"}
	}

	return ToolDefinition{
		Name:        "read",
		Description: desc,
		InputSchema: buildToolSchema(props, required),
		Annotations: readOnlyAnnotations,
	}
}

func buildReadCodeTool(scope toolScope) ToolDefinition {
	desc := `Inspect AST ground truth: pass "symbol" (or "symbol"+"to_symbol" to trace call path) for signature, callers/callees, 2-hop blast radius, test contracts, doc/gotcha links & AST-folded code; or "path"+lines for raw source.`
	props := map[string]schemaProp{
		"symbol":     {"type": "string", "description": `AST symbol name (supports "Type::method", or comma-separated batch "SymA,SymB,SymC" for single-call verification & subgraph closure).`},
		"to_symbol":  {"type": "string", "description": `Target AST symbol to trace shortest cross-file call path from "symbol" -> "to_symbol".`},
		"path":       {"type": "string", "description": `Repo-relative file path. With "symbol": disambiguates; without "symbol": reads raw source lines.`},
		"start_line": {"type": "integer", "minimum": 1, "description": "1-based start line for raw file read."},
		"end_line":   {"type": "integer", "minimum": 1, "description": "1-based end line (inclusive); requires start_line."},
		"aspect": {
			"type":        "string",
			"default":     "contract",
			"enum":        []string{"contract", "architecture", "implementation"},
			"description": `"contract" (signature+callers/callees+tests+docs), "architecture" (2-hop blast radius), or "implementation" (AST-folded body).`,
		},
		"include_code":    {"type": "boolean", "default": true, "description": "Include code block for symbol."},
		"include_callers": {"type": "boolean", "default": true, "description": "Include callers and callees."},
		"token_budget":    {"type": "number", "default": 2000, "minimum": 1, "description": "Max response tokens"},
		"repository":      {"type": "string", "description": `Optional "owner/repo[@edition]" scope.`},
	}

	var required []string
	switch scope {
	case scopeHub:
		desc = `Inspect AST ground truth: pass "symbol" (or "symbol"+"to_symbol" to trace call path) for signature, callers/callees, 2-hop blast radius, test contracts, doc/gotcha links & AST-folded code; or "path"+lines for raw source. On Hub, "repository" is required.`
		withMultiRepoScope(props, `Repository "owner/repo[@edition]" (see browse).`)
		required = []string{"repository"}
	case scopeBundle:
		desc = `Inspect AST symbol contract/blast-radius/call-path (via "symbol" / "to_symbol") or raw file lines (via "path") inside a bundle repo ("repository" required).`
		withMultiRepoScope(props, `Repository "owner/repo[@edition]".`)
		required = []string{"repository"}
	}

	return ToolDefinition{
		Name:        "read_code",
		Description: desc,
		InputSchema: buildToolSchema(props, required),
		Annotations: readOnlyAnnotations,
	}
}

func buildToolsList(scope toolScope) []ToolDefinition {
	return []ToolDefinition{
		buildBrowseTool(scope),
		buildSearchTool(scope),
		buildReadTool(scope),
		buildReadCodeTool(scope),
	}
}
