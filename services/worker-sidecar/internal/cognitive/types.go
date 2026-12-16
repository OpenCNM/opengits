package cognitive

import (
	"encoding/json"
	"strings"

	"github.com/opengits/worker-sidecar/internal/cluster"
)

type GitNode = cluster.GitNode

type GraphNodeRole string

const (
	RoleEntryPoint   GraphNodeRole = "entry_point"
	RoleCoreContract GraphNodeRole = "core_contract"
	RolePipelineFlow GraphNodeRole = "pipeline_flow"
	RoleLeafUtility  GraphNodeRole = "leaf_utility"
)

type SymbolEntry struct {
	Name      string `json:"name"`
	Kind      string `json:"kind"`
	StartLine int    `json:"startLine"`
	EndLine   int    `json:"endLine"`
	Exported  bool   `json:"exported"`
	Golden    bool   `json:"golden,omitempty"`
	Importers int    `json:"importers,omitempty"`
}

type SemanticGraphArtifactNode struct {
	Path         string        `json:"path"`
	Language     string        `json:"language"`
	InDegree     int           `json:"inDegree"`
	OutDegree    int           `json:"outDegree"`
	PageRank     float64       `json:"pageRank"`
	Role         GraphNodeRole `json:"role"`
	IsBackbone   bool          `json:"isBackbone"`
	IsEntryPoint bool          `json:"isEntryPoint"`
}

type SemanticGraphEdge struct {
	Source string `json:"source"`
	Target string `json:"target"`
}

type SoftGraphEdge struct {
	Source string `json:"source"`
	Target string `json:"target"`
	Kind   string `json:"kind"`
}

type GoldenSymbol struct {
	File      string  `json:"file"`
	Name      string  `json:"name"`
	Kind      string  `json:"kind"`
	Score     float64 `json:"score"`
	Importers int     `json:"importers"`
}

type CallEdge struct {
	CallerFile   string `json:"callerFile"`
	CallerSymbol string `json:"callerSymbol"`
	CalleeFile   string `json:"calleeFile"`
	CalleeSymbol string `json:"calleeSymbol"`
	Line         int    `json:"line"`
}

type SemanticGraphMeta struct {
	TotalFiles                  int      `json:"totalFiles"`
	ASTParsedFiles              int      `json:"astParsedFiles"`
	RegistryFallbackFiles       int      `json:"registryFallbackFiles"`
	SkippedFiles                int      `json:"skippedFiles"`
	DroppedTestEdges            int      `json:"droppedTestEdges"`
	UnresolvedImportCount       int      `json:"unresolvedImportCount"`
	SoftEdgeCount               int      `json:"softEdgeCount"`
	AmbiguousSoftReferenceCount int      `json:"ambiguousSoftReferenceCount"`
	UnresolvedCallSiteCount     int      `json:"unresolvedCallSiteCount"`
	GrammarsUsed                []string `json:"grammarsUsed"`
}

type SemanticGraphArtifact struct {
	Version           int                         `json:"version"`
	GeneratedAt       string                      `json:"generatedAt"`
	GitSha            string                      `json:"gitSha"`
	Nodes             []SemanticGraphArtifactNode `json:"nodes"`
	EntryPoints       []string                    `json:"entryPoints"`
	BackboneNodes     []string                    `json:"backboneNodes"`
	CoreContractNodes []string                    `json:"coreContractNodes"`
	PipelineNodes     []string                    `json:"pipelineNodes"`
	SymbolsByFile     map[string][]SymbolEntry    `json:"symbolsByFile"`
	Edges             []SemanticGraphEdge         `json:"edges,omitempty"`
	SoftEdges         []SoftGraphEdge             `json:"softEdges"`
	GoldenSymbols     []GoldenSymbol              `json:"goldenSymbols"`
	CallEdges         []CallEdge                  `json:"callEdges"`
	Meta              SemanticGraphMeta           `json:"meta"`
}

type ChapterFile struct {
	Handle         int      `json:"handle,omitempty"`
	Path           string   `json:"path"`
	Anchor         string   `json:"anchor,omitempty"`
	ShortTitle     string   `json:"shortTitle"`
	CompanionFiles []string `json:"companionFiles,omitempty"`
}

type CognitivePhase string

const (
	PhasePerception CognitivePhase = "phase1_perception"
	PhaseEntity     CognitivePhase = "phase2_entity"
	PhasePipeline   CognitivePhase = "phase3_pipeline"
	PhaseAdapter    CognitivePhase = "phase4_adapter"
)

var PhaseLabels = map[CognitivePhase]string{
	PhasePerception: "[Stage 1: Perception & Entry]",
	PhaseEntity:     "[Stage 2: Core Domain & State]",
	PhasePipeline:   "[Stage 3: Core Business Pipeline]",
	PhaseAdapter:    "[Stage 4: Adapters & Infrastructure]",
}

type PhaseVoteFile struct {
	IsEntryPoint bool          `json:"isEntryPoint"`
	Role         GraphNodeRole `json:"role"`
	PageRank     float64       `json:"pageRank"`
}

type PhaseVoteOptions struct {
	PrimaryEntryMassRatio float64 `json:"primaryEntryMassRatio"`
}

type ModuleGoldenSymbol struct {
	Name string `json:"name"`
	File string `json:"file"`
	Kind string `json:"kind"`
}

type ModuleCallStep struct {
	Caller     string `json:"caller"`
	Callee     string `json:"callee"`
	CalleeFile string `json:"calleeFile,omitempty"`
}

type ModuleCognition struct {
	Phase             CognitivePhase       `json:"phase"`
	PhaseOrder        int                  `json:"phaseOrder"`
	Rationale         string               `json:"rationale"`
	UpstreamModules   []string             `json:"upstreamModules"`
	DownstreamModules []string             `json:"downstreamModules"`
	GoldenSymbols     []ModuleGoldenSymbol `json:"goldenSymbols,omitempty"`
	CallFlow          []ModuleCallStep     `json:"callFlow,omitempty"`
}

type ModuleDraftInput struct {
	Name        string   `json:"name"`
	Summary     string   `json:"summary"`
	Directories []string `json:"directories"`
	Files       []string `json:"files,omitempty"`
	DraftIndex  *int     `json:"draftIndex,omitempty"`
}

type ProjectedModule struct {
	Name               string               `json:"name"`
	Summary            string               `json:"summary"`
	Phase              CognitivePhase       `json:"phase"`
	PhaseOrder         int                  `json:"phaseOrder"`
	TeachingOrder      int                  `json:"teachingOrder"`
	Directories        []string             `json:"directories"`
	PrimaryFiles       []string             `json:"primaryFiles"`
	BackboneCount      int                  `json:"backboneCount"`
	EntryPointCount    int                  `json:"entryPointCount"`
	AveragePageRank    float64              `json:"averagePageRank"`
	CognitiveRationale string               `json:"cognitiveRationale"`
	UpstreamModules    []string             `json:"upstreamModules"`
	DownstreamModules  []string             `json:"downstreamModules"`
	DraftIndex         *int                 `json:"draftIndex,omitempty"`
	GoldenSymbols      []ModuleGoldenSymbol `json:"goldenSymbols"`
	CallFlow           []ModuleCallStep     `json:"callFlow"`
}

type SymbolClaim struct {
	File    string `json:"file"`
	Symbol  string `json:"symbol"`
	Line    *int   `json:"line,omitempty"`
	EndLine *int   `json:"endLine,omitempty"`
}

type AlignedSymbol struct {
	File         string `json:"file"`
	Symbol       string `json:"symbol"`
	Line         *int   `json:"line,omitempty"`
	EndLine      *int   `json:"endLine,omitempty"`
	ResolvedFile string `json:"resolvedFile"`
}

type AmbiguousAlignment struct {
	Claimed    string `json:"claimed"`
	ResolvedTo string `json:"resolvedTo"`
}

type GroundingVerdict struct {
	Valid               bool     `json:"valid"`
	GroundedFiles       []string `json:"groundedFiles"`
	HallucinatedFiles   []string `json:"hallucinatedFiles"`
	AdjustedSourceFiles []string `json:"adjustedSourceFiles"`
	Warnings            []string `json:"warnings"`
}

type SnippetGroundingError struct {
	File    string `json:"file"`
	Reason  string `json:"reason"`
	Line    *int   `json:"line,omitempty"`
	EndLine *int   `json:"endLine,omitempty"`
}

type GroundingReport struct {
	GroundingVerdict
	AmbiguousAlignments []AmbiguousAlignment    `json:"ambiguousAlignments"`
	GroundedSymbols     []AlignedSymbol         `json:"groundedSymbols"`
	HallucinatedSymbols []SymbolClaim           `json:"hallucinatedSymbols"`
	UnverifiedSnippets  []SnippetGroundingError `json:"unverifiedSnippets,omitempty"`
}

type GroundingIndex struct {
	Paths             []string                    `json:"paths"`
	SymbolsByFile     map[string][]SymbolEntry    `json:"symbolsByFile"`
	FileContents      map[string]string           `json:"-"`
	ReadFile          func(string) (string, bool) `json:"-"`
	LookupFileSymbols func(string) []SymbolEntry  `json:"-"`
}

// FileSymbols returns the symbols of file, falling back to the lazy segment lookup on demand. It
// never writes SymbolsByFile: readers of that map take no lock, so memoizing a lazy load belongs to
// the LookupFileSymbols provider.
func (idx GroundingIndex) FileSymbols(file string) ([]SymbolEntry, bool) {
	if idx.SymbolsByFile != nil {
		if syms, ok := idx.SymbolsByFile[file]; ok {
			return syms, true
		}
	}
	if idx.LookupFileSymbols != nil {
		if syms := idx.LookupFileSymbols(file); syms != nil {
			return syms, true
		}
	}
	return nil, false
}

type CandidateOutlineFile struct {
	Handle int    `json:"handle,omitempty"`
	Path   string `json:"path"`
	Anchor string `json:"anchor,omitempty"`
	Kind   string `json:"kind,omitempty"`
	Detail string `json:"detail,omitempty"`
	IsDoc  bool   `json:"isDoc"`
	Role   string `json:"role,omitempty"`
	Weight int    `json:"weight"`
}

type SymbolExtractor interface {
	ExtractSymbols(content string, filePath string) []SymbolEntry
}

type SymbolExtractorFunc func(content string, filePath string) []SymbolEntry

func (f SymbolExtractorFunc) ExtractSymbols(content string, filePath string) []SymbolEntry {
	return f(content, filePath)
}

type FileReader func(path string) ([]byte, error)

type OutlineSignalOptions struct {
	FileReader      FileReader
	SymbolExtractor SymbolExtractor
}

// BookConceptPillar captures one lens-neutral conceptual, design, or capability pillar compiled by the
// outline model so chapters can open with a panoramic map, cover owned pillars, and synthesize longitudinally.
type BookConceptPillar struct {
	Name        string `json:"name"`
	Focus       string `json:"focus,omitempty"`
	Takeaway    string `json:"takeaway,omitempty"`
	Tension     string `json:"tension,omitempty"`    // legacy fallback for persisted repoProfile briefs
	WhyItWorks  string `json:"whyItWorks,omitempty"` // legacy fallback for persisted repoProfile briefs
	ChapterRefs []int  `json:"chapterRefs,omitempty"`
}

func (p BookConceptPillar) EffectiveFocus() string {
	if s := strings.TrimSpace(p.Focus); s != "" {
		return s
	}
	return strings.TrimSpace(p.Tension)
}

func (p BookConceptPillar) EffectiveTakeaway() string {
	if s := strings.TrimSpace(p.Takeaway); s != "" {
		return s
	}
	return strings.TrimSpace(p.WhyItWorks)
}

// BookNarrativeBrief is an angle-agnostic, book-level director's script compiled during outline planning
// and propagated into every chapter's pedagogy compiler and authoring prompt.
type BookNarrativeBrief struct {
	ArchitectPersona    string              `json:"architectPersona,omitempty"`
	MacroThesis         string              `json:"macroThesis,omitempty"`
	EvaluationAxes      []string            `json:"evaluationAxes,omitempty"`
	ConceptPillars      []BookConceptPillar `json:"conceptPillars,omitempty"`
	EvidencePreference  string              `json:"evidencePreference,omitempty"`
	ChapterLensProtocol []string            `json:"chapterLensProtocol,omitempty"`
	OpeningDirective    string              `json:"openingDirective,omitempty"`
	ClosingDirective    string              `json:"closingDirective,omitempty"`
}

// Chapter narrative roles form a closed enum shared with the outline gateway schema.
const (
	ChapterRoleOpeningThesis    = "opening_thesis"
	ChapterRoleCoreDissection   = "core_dissection"
	ChapterRoleClosingSynthesis = "closing_synthesis"

	// MaxThesisRoleRunes mirrors the outline gateway schema cap so both sides clip identically.
	MaxThesisRoleRunes = 100
)

// NormalizeChapterRole drops free-form labels so they can never reach the authoring prompt as a role.
func NormalizeChapterRole(role string) string {
	role = strings.ToLower(strings.TrimSpace(role))
	switch role {
	case ChapterRoleOpeningThesis, ChapterRoleCoreDissection, ChapterRoleClosingSynthesis:
		return role
	}
	return ""
}

func ClipThesisRole(role string) string {
	role = strings.TrimSpace(role)
	if r := []rune(role); len(r) > MaxThesisRoleRunes {
		return string(r[:MaxThesisRoleRunes])
	}
	return role
}

// DecodeBookBrief returns nil for absent or empty briefs; the shape was already enforced by the outline gateway schema.
func DecodeBookBrief(raw json.RawMessage) *BookNarrativeBrief {
	if len(raw) == 0 {
		return nil
	}
	var brief BookNarrativeBrief
	if err := json.Unmarshal(raw, &brief); err != nil {
		return nil
	}
	if strings.TrimSpace(brief.MacroThesis) == "" && strings.TrimSpace(brief.ArchitectPersona) == "" {
		return nil
	}
	return &brief
}

type OutlineChapter struct {
	Name        string        `json:"name"`
	Summary     string        `json:"summary"`
	Files       []ChapterFile `json:"files"`
	PartTitle   string        `json:"partTitle,omitempty"`
	ChapterRole string        `json:"chapterRole,omitempty"`
	ThesisRole  string        `json:"thesisRole,omitempty"`
}

type DraftModule struct {
	Name        string   `json:"name"`
	Summary     string   `json:"summary"`
	Directories []string `json:"directories"`
	Granularity string   `json:"granularity,omitempty"`
}

type SanitizeOutlineResult struct {
	Sanitized    []OutlineChapter `json:"sanitized"`
	DroppedPaths []string         `json:"droppedPaths"`
}
