package mcp

import "encoding/json"

type ToolAnnotations struct {
	ReadOnlyHint    bool `json:"readOnlyHint"`
	DestructiveHint bool `json:"destructiveHint"`
	IdempotentHint  bool `json:"idempotentHint"`
	OpenWorldHint   bool `json:"openWorldHint"`
}

var readOnlyAnnotations = &ToolAnnotations{
	ReadOnlyHint:    true,
	DestructiveHint: false,
	IdempotentHint:  true,
	OpenWorldHint:   false,
}

type ToolDefinition struct {
	Name        string           `json:"name"`
	Description string           `json:"description"`
	InputSchema json.RawMessage  `json:"inputSchema"`
	Annotations *ToolAnnotations `json:"annotations,omitempty"`
}

type ServerCapabilities struct {
	Tools       ToolsCapability        `json:"tools"`
	Resources   ResourcesCapability    `json:"resources"`
	Prompts     PromptsCapability      `json:"prompts"`
	Completions *CompletionsCapability `json:"completions,omitempty"`
}

type CompletionsCapability struct{}

type ToolsCapability struct {
	ListChanged bool `json:"listChanged"`
}

type ResourcesCapability struct {
	Subscribe   bool `json:"subscribe"`
	ListChanged bool `json:"listChanged"`
}

type PromptsCapability struct {
	ListChanged bool `json:"listChanged"`
}

type ServerInfo struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

type InitializeResult struct {
	ProtocolVersion string             `json:"protocolVersion"`
	Capabilities    ServerCapabilities `json:"capabilities"`
	ServerInfo      ServerInfo         `json:"serverInfo"`
}

type DiscoverResult struct {
	SupportedVersions []string           `json:"supportedVersions"`
	Capabilities      ServerCapabilities `json:"capabilities"`
	modernResultFields
}

type ToolsListResult struct {
	Tools []ToolDefinition `json:"tools"`
	modernResultFields
}

type ResourceDefinition struct {
	URI      string `json:"uri"`
	Name     string `json:"name"`
	Title    string `json:"title,omitempty"`
	MimeType string `json:"mimeType,omitempty"`
}

type ResourcesListResult struct {
	Resources []ResourceDefinition `json:"resources"`
	modernResultFields
}

var NativeHubResourcesList = []ResourceDefinition{
	{
		URI:      "hub://overview",
		Name:     "hub_overview",
		Title:    "OpenGits Hub Overview",
		MimeType: "text/markdown",
	},
}

var (
	NativeToolsList       = buildToolsList(scopeSingleRepo)
	NativeHubToolsList    = buildToolsList(scopeHub)
	NativeBundleToolsList = buildToolsList(scopeBundle)
)

var NativeAllToolNames = []string{
	"browse",
	"search",
	"read",
	"read_code",
}

var toolCanonicalNameGen = map[string]string{
	"breaking_change":        "search",
	"breaking_changes":       "search",
	"browse":                 "browse",
	"cat_document":           "read",
	"cat_file":               "read_code",
	"check_breaking_change":  "search",
	"check_breaking_changes": "search",
	"concept_details":        "read",
	"concept_neighbors":      "read",
	"concept_search":         "search",
	"course_map":             "browse",
	"explore_concept":        "read",
	"find_symbol":            "search",
	"find_symbols":           "search",
	"get_code_context":       "read_code",
	"get_concept_details":    "read",
	"get_doc":                "read",
	"get_document":           "read",
	"get_file":               "read_code",
	"get_outline":            "browse",
	"get_source":             "read_code",
	"get_symbol":             "read_code",
	"get_tutorial_detail":    "read",
	"inspect_symbol":         "read_code",
	"learning_path":          "read",
	"list_doc":               "browse",
	"list_docs":              "browse",
	"list_documents":         "browse",
	"list_resources":         "browse",
	"list_tool":              "browse",
	"list_tutorial":          "browse",
	"list_tutorials":         "browse",
	"lookup_symbol":          "read_code",
	"outline":                "browse",
	"read":                   "read",
	"read_code":              "read_code",
	"read_doc":               "read",
	"read_file":              "read_code",
	"read_section":           "read",
	"read_source_file":       "read_code",
	"read_symbol":            "read_code",
	"recommend_tutorial":     "browse",
	"search":                 "search",
	"search_across_hub":      "search",
	"search_architecture":    "search",
	"search_code_examples":   "search",
	"search_doc":             "search",
	"search_docs":            "search",
	"search_symbol":          "search",
	"search_symbols":         "search",
	"show_outline":           "browse",
	"skill_coverage":         "browse",
	"symbol":                 "read_code",
	"symbol_search":          "search",
	"table_of_contents":      "browse",
	"toc":                    "browse",
	"view_document":          "read",
	"view_source":            "read_code",
}

type PromptArgument struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Required    bool   `json:"required,omitempty"`
}

type PromptDefinition struct {
	Name        string           `json:"name"`
	Description string           `json:"description"`
	Arguments   []PromptArgument `json:"arguments,omitempty"`
	Aliases     []string         `json:"aliases,omitempty"`
}

type PromptsListResult struct {
	Prompts []PromptDefinition `json:"prompts"`
	modernResultFields
}

type PromptMessage struct {
	Role    string        `json:"role"`
	Content PromptContent `json:"content"`
}

type PromptContent struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type GetPromptResult struct {
	Description string          `json:"description,omitempty"`
	Messages    []PromptMessage `json:"messages"`
	modernResultFields
}

var NativePromptsList = []PromptDefinition{
	{
		Name:        "deep_dive",
		Aliases:     []string{"explain-architecture"},
		Description: "Deep dive into architecture and core implementation: browse C4 topology, search architecture sections, read key concepts/chapters, and inspect AST contracts via read_code.",
		Arguments: []PromptArgument{
			{
				Name:        "topic",
				Description: "The module, concept, or system to explain (defaults to the whole project)",
				Required:    false,
			},
			{
				Name:        "detail",
				Description: "\"brief\" = short 3-5 bullet summary; \"deep\" = layered diagram + responsibilities + design decisions",
				Required:    false,
			},
			{
				Name:        "repository",
				Description: "Optional repository in owner/repo format",
				Required:    false,
			},
		},
	},
	{
		Name:        "code_review",
		Aliases:     []string{"scaffold-project"},
		Description: "Plan project architecture, browse tutorial course_map, search breaking gotchas, and scaffold/review implementation against best practices.",
		Arguments: []PromptArgument{
			{
				Name:        "goal",
				Description: "The project you want to scaffold or review (e.g. Next.js 15 + Drizzle full-stack app)",
				Required:    true,
			},
			{
				Name:        "repository",
				Description: "Optional repository in owner/repo format",
				Required:    false,
			},
		},
	},
	{
		Name:        "breaking_changes",
		Aliases:     []string{"audit-breaking-changes"},
		Description: "Audit breaking changes and migration risks before upgrading: scan gotchas via search(filter=\"gotchas\") and read affected sections.",
		Arguments: []PromptArgument{
			{
				Name:        "target",
				Description: "The code snippet, API call, or migration scenario to audit (e.g. Next.js 15 async headers)",
				Required:    true,
			},
			{
				Name:        "repository",
				Description: "Optional repository in owner/repo format",
				Required:    false,
			},
		},
	},
	{
		Name:        "explore_concept",
		Aliases:     []string{"learn-path"},
		Description: "Progressively master a target concept: resolve prerequisite chain via read(concept=..., action=\"path\"), read each step in order, and confirm understanding.",
		Arguments: []PromptArgument{
			{
				Name:        "concept",
				Description: "The target concept to master (e.g. context-window-design)",
				Required:    true,
			},
			{
				Name:        "repository",
				Description: "Optional repository in owner/repo format",
				Required:    false,
			},
		},
	},
	{
		Name:        "replicate_architecture",
		Aliases:     []string{"design-blueprint"},
		Description: "Extract an implementation-ready blueprint (module boundaries, core state types, state transitions, invariants/gotchas, and execution spine) from one or more reference repositories to build or redesign a new system.",
		Arguments: []PromptArgument{
			{
				Name:        "goal",
				Description: "The system or subsystem you want to build or replicate (e.g. lightweight agent harness with approval loop)",
				Required:    true,
			},
			{
				Name:        "repository",
				Description: "Reference repository in owner/repo format (or comma-separated owner/repo1,owner/repo2 for cross-repo comparison)",
				Required:    false,
			},
		},
	},
}
