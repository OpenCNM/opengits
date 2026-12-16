package transcription

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/opengits/worker-sidecar/internal/armor"
	"github.com/opengits/worker-sidecar/internal/chapter"
	"github.com/opengits/worker-sidecar/internal/cluster"
	"github.com/opengits/worker-sidecar/internal/cognitive"
	"github.com/opengits/worker-sidecar/internal/mdpat"
	"github.com/opengits/worker-sidecar/internal/pipeline"
)

func lookupSymbolRange(index cognitive.GroundingIndex, repoRelPath, symbol string) (int, int, bool) {
	if symbol == "" {
		return 0, 0, false
	}
	base, _ := mdpat.SplitPathAnchor(repoRelPath)
	if base == "" {
		base = repoRelPath
	}
	syms, _ := index.FileSymbols(base)
	for _, entry := range syms {
		if entry.Name == symbol && entry.StartLine > 0 && entry.EndLine >= entry.StartLine {
			return entry.StartLine, entry.EndLine, true
		}
	}
	return 0, 0, false
}

func findDocCodeSnippet(lines []string, symbol string) (int, int, bool) {
	if len(lines) == 0 || symbol == "" {
		return 0, 0, false
	}

	type codeBlock struct {
		startLine int
		endLine   int
		score     int
		declLine  int
	}

	var bestBlock *codeBlock
	inFence := false
	var fenceChar byte
	fenceLen := 0
	blockStart := 0

	declPatterns := []string{
		"def " + symbol,
		"func " + symbol,
		"function " + symbol,
		"class " + symbol,
		"const " + symbol,
		"let " + symbol,
		"var " + symbol,
		"type " + symbol,
	}

	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if !inFence {
			if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
				inFence = true
				fenceChar = trimmed[0]
				fenceLen = len(trimmed) - len(strings.TrimLeft(trimmed, string(fenceChar)))
				blockStart = i + 2
			}
		} else {
			if len(trimmed) >= fenceLen && trimmed[0] == fenceChar && strings.Trim(trimmed, string(fenceChar)) == "" {
				inFence = false
				blockEnd := i
				if blockEnd >= blockStart {
					score := 0
					declLine := 0
					for l := blockStart - 1; l < blockEnd; l++ {
						cLine := lines[l]
						for _, dp := range declPatterns {
							if strings.Contains(cLine, dp) {
								score = 3
								declLine = l + 1
								break
							}
						}
						if score < 3 {
							if strings.Contains(cLine, symbol+"(") || strings.Contains(cLine, symbol+" =") || strings.Contains(cLine, symbol+":") {
								if score < 2 {
									score = 2
									declLine = l + 1
								}
							} else if strings.Contains(cLine, symbol) {
								if score < 1 {
									score = 1
									declLine = l + 1
								}
							}
						}
					}

					if score > 0 {
						if bestBlock == nil || score > bestBlock.score {
							bestBlock = &codeBlock{
								startLine: blockStart,
								endLine:   blockEnd,
								score:     score,
								declLine:  declLine,
							}
						}
					}
				}
			}
		}
	}

	if bestBlock != nil {
		totalLines := bestBlock.endLine - bestBlock.startLine + 1
		if totalLines <= 50 {
			return bestBlock.startLine, bestBlock.endLine, true
		}
		s := bestBlock.declLine - 2
		if s < bestBlock.startLine {
			s = bestBlock.startLine
		}
		e := s + 40
		if e > bestBlock.endLine {
			e = bestBlock.endLine
		}
		return s, e, true
	}

	for i, line := range lines {
		if strings.Contains(line, symbol) {
			s := i - 1
			if s < 0 {
				s = 0
			}
			e := i + 25
			if e > len(lines) {
				e = len(lines)
			}
			return s + 1, e, true
		}
	}

	return 0, 0, false
}

var docPathDigitsRe = regexp.MustCompile(`\d+`)

type chapterGroundingMaterials struct {
	snapshot             *cluster.ModuleSnapshot
	allSnapshots         []cluster.ModuleSnapshot
	chapterOrder         int
	totalChapters        int
	isFinalChapter       bool
	chapterTitle         string
	chapterDesc          string
	directories          []string
	filePaths            []string
	groundingSha         string
	ref                  string
	snippets             []armor.ArmorAllocatedSnippet
	refs                 []armor.ArmorFileRef
	groundingIndex       cognitive.GroundingIndex
	callEdges            []cognitive.CallEdge
	ranks                map[string]chapter.FileRank
	readArchiveFile      func(string) (string, bool)
	executionSpine       chapter.ExecutionSpine
	focusSymbols         map[string]bool
	focusList            []string
	verifiedSymbols      []string
	cog                  ModuleCognition
	architectureSkeleton string
}

// Promotes real AST symbols explicitly named in the chapter title into focusSymbols and the top of
// per-file rank order so promised symbols (e.g. NewRaft in a large file) always receive [SPINE] slots.
func promoteTitleFocusSymbols(
	chapterTitle string,
	filePaths []string,
	symbolsByFile map[string][]cognitive.SymbolEntry,
	ranks map[string]chapter.FileRank,
	focusSymbols map[string]bool,
) {
	if strings.TrimSpace(chapterTitle) == "" || len(filePaths) == 0 || len(symbolsByFile) == 0 {
		return
	}
	for _, fp := range filePaths {
		clean, _ := mdpat.SplitPathAnchor(fp)
		if clean == "" {
			continue
		}
		matched := make(map[string]bool)
		for _, sym := range symbolsByFile[clean] {
			if len(sym.Name) < 3 {
				continue
			}
			if containsIdentifierToken(chapterTitle, sym.Name) {
				matched[sym.Name] = true
				focusSymbols[sym.Name] = true
			}
		}
		if len(matched) == 0 || ranks == nil {
			continue
		}
		rank := ranks[clean]
		if len(rank.Symbols) == 0 {
			continue
		}
		promoted := make([]cognitive.SymbolEntry, 0, len(rank.Symbols))
		rest := make([]cognitive.SymbolEntry, 0, len(rank.Symbols))
		for _, sym := range rank.Symbols {
			if matched[sym.Name] {
				promoted = append(promoted, sym)
			} else {
				rest = append(rest, sym)
			}
		}
		rank.Symbols = append(promoted, rest...)
		rank.HasSignal = true
		ranks[clean] = rank
	}
}

func collectVerifiedSymbols(focusSymbols map[string]bool, index cognitive.GroundingIndex) []string {
	seen := make(map[string]bool, len(focusSymbols))
	var out []string
	add := func(sym string) {
		clean := strings.TrimSpace(sym)
		if clean == "" || seen[clean] {
			return
		}
		seen[clean] = true
		out = append(out, clean)
	}
	for sym := range focusSymbols {
		add(sym)
	}
	for _, entries := range index.SymbolsByFile {
		for _, entry := range entries {
			add(entry.Name)
		}
	}
	sort.Strings(out)
	return out
}

// Resolves snapshot metadata, archive snippets, semantic grounding, AST symbols, focus set, and Mermaid skeleton once so all chapter write paths share identical convergence inputs.
func collectChapterGroundingMaterials(
	ctx context.Context,
	cfg Config,
	deps BodyDeps,
	prep *PrepareResult,
	docPath string,
	docTitle string,
	gitShaOverride *string,
) chapterGroundingMaterials {
	var allSnapshots []cluster.ModuleSnapshot
	if prep.Doc.RepoProfile != nil {
		allSnapshots = chapter.ParseModuleSnapshots(prep.Doc.RepoProfile["codeClusters"])
	}
	snapshot := chapter.ResolveModuleSnapshotFromList(allSnapshots, docPath, docTitle)

	chapterOrder := 1
	if numMatch := docPathDigitsRe.FindString(filepath.Base(docPath)); numMatch != "" {
		if n, err := strconv.Atoi(numMatch); err == nil && n > 0 {
			chapterOrder = n
		}
	}
	if snapshot != nil {
		if snapshot.TeachingOrder > 0 {
			chapterOrder = snapshot.TeachingOrder
		} else if snapshot.ChapterNo > 0 {
			chapterOrder = snapshot.ChapterNo
		}
	}

	totalChapters := len(allSnapshots)
	if totalChapters == 0 {
		totalChapters = chapterOrder
	}
	isFinalChapter := totalChapters > 0 && chapterOrder >= totalChapters

	chapterTitle := docTitle
	if chapterTitle == "" && snapshot != nil {
		chapterTitle = snapshot.Title
	}
	if chapterTitle == "" {
		chapterTitle = filepath.Base(docPath)
	}
	if chapterTitle == "" {
		chapterTitle = "Untitled Chapter"
	}

	chapterDesc := ""
	if snapshot != nil {
		chapterDesc = snapshot.Summary
	}
	if chapterDesc == "" {
		chapterDesc = fmt.Sprintf("Architectural analysis for %s", chapterTitle)
	}

	var directories []string
	var filePaths []string
	if snapshot != nil {
		directories = snapshot.Directories
		filePaths = snapshot.Files
	}
	if len(filePaths) == 0 && docPath != "" {
		filePaths = []string{docPath}
	}

	groundingSha := ""
	if gitShaOverride != nil && strings.TrimSpace(*gitShaOverride) != "" {
		groundingSha = strings.TrimSpace(*gitShaOverride)
	} else if prep.Doc.Repository.GitSha != nil {
		groundingSha = strings.TrimSpace(*prep.Doc.Repository.GitSha)
	}
	ref := prep.Doc.Repository.Branch
	if groundingSha != "" {
		ref = groundingSha
	}

	snippets := chapter.PackModuleFilesFromArchive(cfg.ArchiveRoot, prep.Doc.Repository.Owner, prep.Doc.Repository.Repo, ref, filePaths)
	if len(snippets) == 0 && prep.Doc.Repository.Branch != "" && prep.Doc.Repository.Branch != ref {
		snippets = chapter.PackModuleFilesFromArchive(cfg.ArchiveRoot, prep.Doc.Repository.Owner, prep.Doc.Repository.Repo, prep.Doc.Repository.Branch, filePaths)
	}

	refs := make([]armor.ArmorFileRef, len(snippets))
	for i, s := range snippets {
		refs[i] = armor.ArmorFileRef{Path: s.Path}
	}
	if len(refs) == 0 {
		refs = make([]armor.ArmorFileRef, len(filePaths))
		for i, p := range filePaths {
			refs[i] = armor.ArmorFileRef{Path: p}
		}
	}

	groundingIndex := buildGroundingIndexWithDeps(
		ctx,
		cfg.ArchiveRoot,
		cfg.SemanticGraphDir,
		prep.Doc.Repository.Owner,
		prep.Doc.Repository.Repo,
		groundingSha,
		prep.Doc.Repository.Branch,
		filePaths,
		snippets,
		deps.GraphRepo,
		deps.ExtractFileSymbols,
	)
	callEdges := loadChapterCallEdges(cfg.SemanticGraphDir, prep.Doc.Repository.Owner, prep.Doc.Repository.Repo, groundingSha)
	ranks := chapter.RankChapterSymbols(groundingIndex.SymbolsByFile, callEdges, filePaths)
	readArchiveFile := groundingIndex.ReadFile
	if readArchiveFile == nil {
		var localCache sync.Map
		readArchiveFile = func(cleanPath string) (string, bool) {
			if v, ok := localCache.Load(cleanPath); ok {
				raw := v.(string)
				return raw, raw != ""
			}
			raw := chapter.ReadLocalArchiveFile(cfg.ArchiveRoot, prep.Doc.Repository.Owner, prep.Doc.Repository.Repo, ref, cleanPath)
			if raw == "" && prep.Doc.Repository.Branch != "" && prep.Doc.Repository.Branch != ref {
				raw = chapter.ReadLocalArchiveFile(cfg.ArchiveRoot, prep.Doc.Repository.Owner, prep.Doc.Repository.Repo, prep.Doc.Repository.Branch, cleanPath)
			}
			localCache.Store(cleanPath, raw)
			return raw, raw != ""
		}
	}

	executionSpine := chapter.BuildExecutionSpine(filePaths, groundingIndex.SymbolsByFile, callEdges)
	focusSymbols := chapter.SpineFocusSymbols(executionSpine)
	promoteTitleFocusSymbols(chapterTitle, filePaths, groundingIndex.SymbolsByFile, ranks, focusSymbols)
	for _, fp := range filePaths {
		clean, _ := mdpat.SplitPathAnchor(fp)
		if clean == "" {
			continue
		}
		for i, sym := range ranks[clean].Symbols {
			if i >= 4 {
				break
			}
			if len(sym.Name) >= 3 {
				focusSymbols[sym.Name] = true
			}
		}
	}
	focusList := make([]string, 0, len(focusSymbols))
	for sym := range focusSymbols {
		focusList = append(focusList, sym)
	}
	sort.Strings(focusList)

	var cog ModuleCognition
	if snapshot != nil && len(snapshot.Cognitive) > 0 {
		_ = json.Unmarshal(snapshot.Cognitive, &cog)
	}
	if len(cog.CallFlow) == 0 {
		if spineSteps := chapter.ExtractSpineCallFlowSteps(executionSpine, 6); len(spineSteps) > 0 {
			cog.CallFlow = spineSteps
		}
	}
	if len(cog.GoldenSymbols) == 0 && len(executionSpine.Contracts) > 0 {
		for _, c := range executionSpine.Contracts {
			cog.GoldenSymbols = append(cog.GoldenSymbols, cognitive.ModuleGoldenSymbol{
				Name: c.Name,
				Kind: c.Kind,
				File: executionSpine.ContractFiles[c.Name],
			})
			if len(cog.GoldenSymbols) >= 4 {
				break
			}
		}
	}

	architectureSkeleton := chapter.BuildIsomorphicMermaidSkeleton(
		chapterTitle,
		executionSpine,
		&cog,
		chapter.SkeletonOptions{MaxCallSteps: 6, IncludeExternal: true, AllowedFiles: filePaths},
	)
	// Only inject the unfiltered repo-wide macroTopology diagram in full-repo mode; thematic slices explicitly
	// prune unrelated subsystems (e.g. modules/tools/cli) so Chapter 1 keeps its file-scoped AST call skeleton.
	intentMode, _ := prep.Doc.RepoProfile["intentMode"].(string)
	isThematicSlice := strings.EqualFold(strings.TrimSpace(intentMode), "thematic_slice")
	if chapterOrder == 1 && prep.Doc.RepoProfile != nil && !isThematicSlice {
		if macroDiag, ok := prep.Doc.RepoProfile["macroTopologyMermaid"].(string); ok && strings.TrimSpace(macroDiag) != "" {
			architectureSkeleton = strings.TrimSpace(macroDiag)
		} else if rawTopo, ok := prep.Doc.RepoProfile["macroTopology"].(map[string]any); ok {
			if m, ok := rawTopo["mermaid"].(string); ok && strings.TrimSpace(m) != "" {
				architectureSkeleton = strings.TrimSpace(m)
			} else if rm, ok := rawTopo["rawMermaid"].(string); ok && strings.TrimSpace(rm) != "" {
				architectureSkeleton = strings.TrimSpace(rm)
			}
		}
	}

	return chapterGroundingMaterials{
		snapshot:             snapshot,
		allSnapshots:         allSnapshots,
		chapterOrder:         chapterOrder,
		totalChapters:        totalChapters,
		isFinalChapter:       isFinalChapter,
		chapterTitle:         chapterTitle,
		chapterDesc:          chapterDesc,
		directories:          directories,
		filePaths:            filePaths,
		groundingSha:         groundingSha,
		ref:                  ref,
		snippets:             snippets,
		refs:                 refs,
		groundingIndex:       groundingIndex,
		callEdges:            callEdges,
		ranks:                ranks,
		readArchiveFile:      readArchiveFile,
		executionSpine:       executionSpine,
		focusSymbols:         focusSymbols,
		focusList:            focusList,
		verifiedSymbols:      collectVerifiedSymbols(focusSymbols, groundingIndex),
		cog:                  cog,
		architectureSkeleton: architectureSkeleton,
	}
}

// Constructs the unified chapter convergence pipeline via NewStandardConvergencePipeline so code chapters, book audit regate, and staged relay enforce identical AST, anchor, Mermaid, and MDX guarantees.
func buildChapterConvergencePipeline(
	ctx context.Context,
	cfg Config,
	deps BodyDeps,
	prep *PrepareResult,
	docPath string,
	mat chapterGroundingMaterials,
	includeSkeleton bool,
	snappedSlots *int,
) MdxConvergencePipeline {
	astOutlineFn, syntaxValidFn := buildTreeSitterHydrationHooks(ctx)
	codeResolver := buildCodeResolver(codeResolverDeps{
		archiveRoot:    cfg.ArchiveRoot,
		owner:          prep.Doc.Repository.Owner,
		repo:           prep.Doc.Repository.Repo,
		ref:            mat.ref,
		branch:         prep.Doc.Repository.Branch,
		snippets:       mat.snippets,
		groundingIndex: mat.groundingIndex,
	}, snappedSlots)

	skeleton := ""
	if includeSkeleton {
		skeleton = mat.architectureSkeleton
	}
	return pipeline.NewStandardConvergencePipeline(pipeline.StandardConvergenceConfig{
		LlmClient:            deps.Llm,
		RepairPurpose:        "mdx_repair",
		DocPath:              docPath,
		Refs:                 mat.refs,
		ArchitectureSkeleton: skeleton,
		CodeResolver:         codeResolver,
		FocusSymbols:         mat.focusSymbols,
		ASTOutline:           astOutlineFn,
		SyntaxValid:          syntaxValidFn,
		FenceAnchorStamper: func(mdx string) string {
			return stampFenceLineAnchors(mdx, mat.groundingIndex, mat.readArchiveFile)
		},
		IsFinalChapter:  mat.isFinalChapter,
		VerifiedSymbols: mat.verifiedSymbols,
	})
}
