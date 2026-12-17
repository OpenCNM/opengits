package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/opengits/worker-sidecar/internal/atlas"
	"github.com/opengits/worker-sidecar/internal/chapter"
	"github.com/opengits/worker-sidecar/internal/cognitive"
	"github.com/opengits/worker-sidecar/internal/cognitive/pipelineb"
	"github.com/opengits/worker-sidecar/internal/rsg"
)

func (s *readService) runConceptArchitecture(ctx context.Context, repo RepoRow, userID, clientName, concept string) readResult {
	startTime := time.Now()
	cleanConcept := strings.TrimSpace(concept)
	conceptLower := strings.ToLower(cleanConcept)

	if strings.TrimSpace(repo.GitSha) == "" {
		if sha := s.resolveRepoSha(ctx, repo); sha != "" {
			repo.GitSha = sha
		}
	}
	artifact := s.loadRepoSemanticGraph(ctx, repo)
	atlasNodes := s.loadRepoAtlasNodes(ctx, repo)

	var text string
	if conceptLower == "" || conceptLower == "all" || conceptLower == "root" || conceptLower == "system" {
		text = renderMacroArchitectureWithAtlas(repo, artifact, atlasNodes)
	} else {
		text = renderSubsystemArchitectureWithAtlas(repo, cleanConcept, artifact, atlasNodes)
	}

	s.recordTelemetry(ctx, CallLogEntry{
		ToolName:       "explore_concept",
		UserID:         userID,
		ClientName:     clientName,
		RepositoryID:   repo.ID,
		Dimension:      "architecture",
		Status:         "SUCCESS",
		ResultCount:    1,
		ResponseTimeMs: time.Since(startTime).Milliseconds(),
		ResponseTokens: EstimateTokens(text),
		QuerySnippet:   NormalizeTelemetryQuery(cleanConcept),
	})
	return readResult{
		Text:          text,
		ResourceLinks: buildArchitectureResourceLinks(repo),
	}
}

func buildArchitectureResourceLinks(repo RepoRow) []ResourceLink {
	if repo.Owner == "" || repo.Repo == "" {
		return nil
	}
	base := openGitsRepoSegment(repo)
	return []ResourceLink{
		{
			URI:         base + "/gotchas",
			Name:        fmt.Sprintf("%s/%s gotchas & invariants", repo.Owner, repo.Repo),
			Description: "Curated architectural invariants, breaking changes, and failure-mode warnings",
			MimeType:    "text/markdown",
		},
		{
			URI:         base + "/toc",
			Name:        fmt.Sprintf("%s/%s table of contents", repo.Owner, repo.Repo),
			Description: "Complete curriculum outline and section addresses",
			MimeType:    "text/markdown",
		},
	}
}

func renderMacroArchitecture(repo RepoRow) string {
	return renderMacroArchitectureWithRSG(repo, nil)
}

func (s *readService) loadRepoAtlasNodes(ctx context.Context, repo RepoRow) []atlas.Node {
	if s == nil || s.store == nil || repo.Owner == "" || repo.Repo == "" {
		return nil
	}
	loader, ok := s.store.(RepoAtlasLoader)
	if !ok {
		return nil
	}
	nodes, err := loader.ListRepoAtlasNodes(ctx, repo.Owner, repo.Repo)
	if err != nil {
		return nil
	}
	return nodes
}

func renderMacroArchitectureWithRSG(repo RepoRow, artifact *rsg.SemanticGraphArtifact) string {
	return renderMacroArchitectureWithAtlas(repo, artifact, nil)
}

func renderMacroArchitectureWithAtlas(repo RepoRow, artifact *rsg.SemanticGraphArtifact, atlasNodes []atlas.Node) string {
	topoSection := extractMacroTopologySection(repo)
	atlasSection := formatRepoAtlasSection(atlasNodes, "", repo.GitSha)
	spineSection := buildArchitectureSpineSection(artifact, nil)
	if topoSection == "" && atlasSection == "" && spineSection == "" {
		return fmt.Sprintf("No code architecture topology available for %s/%s (non-code documentation repository).", repo.Owner, repo.Repo)
	}
	var b strings.Builder
	if wm := formatRepoFreshnessWatermark(repo, ""); wm != "" {
		b.WriteString(wm)
	}
	fmt.Fprintf(&b, "# 🏛️ System Architecture Topology (C4 L1 System Context)\nRepository: %s/%s\n\n", repo.Owner, repo.Repo)
	if atlasSection != "" {
		b.WriteString(atlasSection)
		b.WriteString("\n")
	}
	if topoSection != "" {
		b.WriteString(topoSection)
	}
	if spineSection != "" {
		if topoSection != "" {
			b.WriteString("\n")
		}
		b.WriteString(spineSection)
		b.WriteString("\n")
	}
	b.WriteString("\n(Next steps: use browse with view=\"architecture\", path=\"<subsystem_name>\" to drill down into subsystem component collaboration maps and AST call flows, or call read_code(symbol=\"...\") to inspect exact contracts.)")
	return b.String()
}

func renderSubsystemArchitectureWithAtlas(repo RepoRow, concept string, artifact *rsg.SemanticGraphArtifact, atlasNodes []atlas.Node) string {
	base := renderSubsystemArchitectureCore(repo, concept, artifact)
	atlasSection := formatRepoAtlasSection(atlasNodes, concept, repo.GitSha)
	if atlasSection == "" {
		return base
	}
	return base + "\n\n" + atlasSection
}

func formatRepoAtlasSection(nodes []atlas.Node, filter string, currentSha string) string {
	if len(nodes) == 0 {
		return ""
	}
	filterLower := strings.ToLower(strings.TrimSpace(filter))
	var matched []atlas.Node
	for _, n := range nodes {
		if n.Confidence < atlas.ConfidenceScout || (n.Responsibility == "" && len(n.SubGroups) == 0) {
			continue
		}
		if filterLower != "" {
			hay := strings.ToLower(n.DirPath + " " + n.Responsibility + " " + strings.Join(n.Capabilities, " "))
			if !strings.Contains(hay, filterLower) {
				subMatch := false
				for _, sg := range n.SubGroups {
					if strings.Contains(strings.ToLower(sg.Key+" "+sg.Label+" "+sg.Responsibility), filterLower) {
						subMatch = true
						break
					}
				}
				if !subMatch {
					continue
				}
			}
		}
		matched = append(matched, n)
	}
	if len(matched) == 0 {
		return ""
	}

	// Rank by centrality & confidence rather than truncating alphabetically.
	sort.Slice(matched, func(i, j int) bool {
		if matched[i].Confidence != matched[j].Confidence {
			return matched[i].Confidence > matched[j].Confidence
		}
		if len(matched[i].SubGroups) != len(matched[j].SubGroups) {
			return len(matched[i].SubGroups) > len(matched[j].SubGroups)
		}
		if len(matched[i].EntryFiles) != len(matched[j].EntryFiles) {
			return len(matched[i].EntryFiles) > len(matched[j].EntryFiles)
		}
		return matched[i].DirPath < matched[j].DirPath
	})

	limit := len(matched)
	if limit > 16 {
		limit = 16
	}
	selected := matched[:limit]

	hasVerified := false
	for _, n := range selected {
		if n.Confidence >= atlas.ConfidenceVerified {
			hasVerified = true
			break
		}
	}

	var b strings.Builder
	if hasVerified {
		b.WriteString("### Directory Responsibility Atlas (Includes Cross-Edition Verified L2/L3)\n")
	} else {
		b.WriteString("### Directory Responsibility Atlas (Scout L1)\n")
	}
	for _, n := range selected {
		dirLabel := n.DirPath
		if dirLabel == "" {
			dirLabel = "."
		}
		// Freshness is governed by canonical dirStructHash (cross-commit invariant), never by raw commit SHA inequality.
		staleTag := ""
		if strings.TrimSpace(n.DirStructHash) == "" {
			staleTag = " [stale]"
		}
		editionTag := ""
		if len(n.SourceEditions) >= 2 {
			editionTag = fmt.Sprintf(", %d editions", len(n.SourceEditions))
		}
		if n.Responsibility != "" {
			fmt.Fprintf(&b, "- `%s` (L%d%s%s): %s\n", dirLabel, n.Confidence, editionTag, staleTag, n.Responsibility)
		} else {
			fmt.Fprintf(&b, "- `%s` (L%d%s%s)\n", dirLabel, n.Confidence, editionTag, staleTag)
		}
		if len(n.EntryFiles) > 0 {
			ef := n.EntryFiles
			if len(ef) > 4 {
				ef = ef[:4]
			}
			fmt.Fprintf(&b, "  - Entry files: `%s`\n", strings.Join(ef, "`, `"))
		}
		if len(n.SubGroups) > 0 {
			sgLimit := len(n.SubGroups)
			if sgLimit > 8 {
				sgLimit = 8
			}
			for _, sg := range n.SubGroups[:sgLimit] {
				files := sg.Files
				if len(files) > 4 {
					files = files[:4]
				}
				sgEdTag := ""
				if len(sg.Editions) >= 2 {
					sgEdTag = fmt.Sprintf(" [%d editions]", len(sg.Editions))
				}
				fmt.Fprintf(&b, "  - Group [%s]%s: %s (`%s`)\n", sg.Label, sgEdTag, sg.Responsibility, strings.Join(files, "`, `"))
			}
		}
	}
	return b.String()
}

func renderSubsystemArchitecture(repo RepoRow, concept string) string {
	return renderSubsystemArchitectureWithRSG(repo, concept, nil)
}

func renderSubsystemArchitectureWithRSG(repo RepoRow, concept string, artifact *rsg.SemanticGraphArtifact) string {
	base := renderSubsystemArchitectureCore(repo, concept, artifact)
	return base
}

func buildArchitectureSpineSection(artifact *rsg.SemanticGraphArtifact, scopeFiles []string) string {
	if artifact == nil || (len(artifact.CallEdges) == 0 && len(artifact.SymbolsByFile) == 0) {
		return ""
	}
	files := scopeFiles
	if len(files) == 0 {
		// Macro scope: prioritize backbone/entry/core files so the top execution chains surface cleanly.
		backbone := selectBackboneFiles(artifact, 24)
		for _, bf := range backbone {
			files = append(files, bf.Path)
		}
		if len(files) == 0 {
			for f := range artifact.SymbolsByFile {
				files = append(files, f)
			}
			sort.Strings(files)
			if len(files) > 24 {
				files = files[:24]
			}
		}
	}
	if len(files) == 0 {
		return ""
	}
	spine := chapter.BuildExecutionSpine(files, artifact.SymbolsByFile, artifact.CallEdges)
	return chapter.FormatExecutionSpineSection(spine)
}

func renderSubsystemArchitectureCore(repo RepoRow, concept string, artifact *rsg.SemanticGraphArtifact) string {
	conceptTrimmed := strings.TrimSpace(concept)
	conceptLower := strings.ToLower(conceptTrimmed)

	var profile map[string]json.RawMessage
	if len(repo.RepoProfile) > 0 {
		_ = json.Unmarshal(repo.RepoProfile, &profile)
	}

	var clusters []codeClusterRow
	if raw, ok := profile["codeClusters"]; ok && len(raw) > 0 {
		_ = json.Unmarshal(raw, &clusters)
	}

	var matchedCluster *codeClusterRow
	for i := range clusters {
		c := &clusters[i]
		if strings.EqualFold(c.Title, conceptTrimmed) || strings.Contains(strings.ToLower(c.Title), conceptLower) {
			matchedCluster = c
			break
		}
		for _, dir := range c.Directories {
			cleanDir := strings.ToLower(strings.Trim(dir, "/"))
			if cleanDir == conceptLower || strings.ToLower(filepath.Base(cleanDir)) == conceptLower || strings.Contains(cleanDir, conceptLower) {
				matchedCluster = c
				break
			}
		}
		if matchedCluster != nil {
			break
		}
		for _, file := range c.Files {
			cleanFile := strings.ToLower(strings.Trim(file, "/"))
			if cleanFile == conceptLower || strings.ToLower(filepath.Base(cleanFile)) == conceptLower {
				matchedCluster = c
				break
			}
		}
		if matchedCluster != nil {
			break
		}
		if n, err := strconv.Atoi(conceptTrimmed); err == nil && (c.TeachingOrder == n || c.ChapterNo == n) {
			matchedCluster = c
			break
		}
		if strings.EqualFold(fmt.Sprintf("chapter %d", c.TeachingOrder), conceptTrimmed) ||
			strings.EqualFold(fmt.Sprintf("ch%d", c.TeachingOrder), conceptTrimmed) ||
			strings.EqualFold(fmt.Sprintf("ch%02d", c.TeachingOrder), conceptTrimmed) {
			matchedCluster = c
			break
		}
	}

	if matchedCluster != nil {
		var cog *cognitive.ModuleCognition
		var goldenSymbols []cognitive.ModuleGoldenSymbol
		if matchedCluster.Cognitive != nil {
			cog = &cognitive.ModuleCognition{
				Phase:             cognitive.CognitivePhase(matchedCluster.Cognitive.Phase),
				Rationale:         matchedCluster.Cognitive.Rationale,
				UpstreamModules:   matchedCluster.Cognitive.UpstreamModules,
				DownstreamModules: matchedCluster.Cognitive.DownstreamModules,
				GoldenSymbols:     matchedCluster.Cognitive.GoldenSymbols,
				CallFlow:          matchedCluster.Cognitive.CallFlow,
			}
			goldenSymbols = matchedCluster.Cognitive.GoldenSymbols
		}

		mermaid := chapter.BuildModuleArchitectureMermaidSkeleton(
			matchedCluster.Title,
			cog,
			goldenSymbols,
			chapter.SkeletonOptions{MaxCallSteps: 8, IncludeExternal: true},
		)

		var b strings.Builder
		fmt.Fprintf(&b, "# 🏛️ Subsystem Architecture (C4 L2 Component Map)\n")
		fmt.Fprintf(&b, "Subsystem: %s (Chapter %d)\n", matchedCluster.Title, matchedCluster.TeachingOrder)
		fmt.Fprintf(&b, "Repository: %s/%s\n", repo.Owner, repo.Repo)
		if matchedCluster.Summary != "" {
			fmt.Fprintf(&b, "Summary: %s\n", matchedCluster.Summary)
		}
		if len(matchedCluster.Directories) > 0 {
			fmt.Fprintf(&b, "Directories: %s\n", strings.Join(matchedCluster.Directories, ", "))
		}
		if len(matchedCluster.Files) > 0 {
			shownFiles := matchedCluster.Files
			more := ""
			if len(shownFiles) > 8 {
				shownFiles = shownFiles[:8]
				more = fmt.Sprintf(" ... [%d more files]", len(matchedCluster.Files)-8)
			}
			fmt.Fprintf(&b, "Files (%d): %s%s\n", len(matchedCluster.Files), strings.Join(shownFiles, ", "), more)
		}
		if cog != nil && cog.Phase != "" {
			fmt.Fprintf(&b, "Role / Phase: %s\n", cog.Phase)
		}
		b.WriteString("\n## Component Collaboration & AST Call Flow\n\n")
		b.WriteString(mermaid)
		b.WriteString("\n")

		if cog != nil && len(cog.GoldenSymbols) > 0 {
			b.WriteString("\n### Verified AST Golden Symbols:\n")
			limit := 6
			if len(cog.GoldenSymbols) < limit {
				limit = len(cog.GoldenSymbols)
			}
			for _, sym := range cog.GoldenSymbols[:limit] {
				filePart := ""
				if sym.File != "" {
					filePart = " in `" + sym.File + "`"
				}
				kindPart := ""
				if sym.Kind != "" {
					kindPart = " (" + sym.Kind + ")"
				}
				fmt.Fprintf(&b, "- `%s`%s%s\n", sym.Name, kindPart, filePart)
			}
		}

		if cog != nil && cog.Rationale != "" {
			fmt.Fprintf(&b, "\n### Architectural Rationale:\n%s\n", cog.Rationale)
		}

		if cog != nil && (len(cog.UpstreamModules) > 0 || len(cog.DownstreamModules) > 0) {
			b.WriteString("\n### Module Dependencies:\n")
			if len(cog.UpstreamModules) > 0 {
				fmt.Fprintf(&b, "- Upstream (Prerequisites): %s\n", strings.Join(cog.UpstreamModules, ", "))
			}
			if len(cog.DownstreamModules) > 0 {
				fmt.Fprintf(&b, "- Downstream (Dependents): %s\n", strings.Join(cog.DownstreamModules, ", "))
			}
		}

		if spineSection := buildArchitectureSpineSection(artifact, matchedCluster.Files); spineSection != "" {
			b.WriteString("\n")
			b.WriteString(spineSection)
			b.WriteString("\n")
		}

		return b.String()
	}

	if raw, ok := profile["macroTopology"]; ok && len(raw) > 0 {
		var topo pipelineb.MacroTopology
		if err := json.Unmarshal(raw, &topo); err == nil {
			for _, n := range topo.Nodes {
				if strings.EqualFold(n.Name, conceptTrimmed) ||
					strings.EqualFold(n.ID, conceptTrimmed) ||
					strings.Contains(strings.ToLower(n.Name), conceptLower) ||
					strings.Contains(strings.ToLower(n.Path), conceptLower) {
					var b strings.Builder
					fmt.Fprintf(&b, "# 🏛️ Subsystem Component (C4 L2 Component View)\n")
					fmt.Fprintf(&b, "Component: %s [%s]\n", n.Name, formatRoleLabel(n.Role))
					fmt.Fprintf(&b, "Path: %s\n", n.Path)
					fmt.Fprintf(&b, "Repository: %s/%s\n", repo.Owner, repo.Repo)
					if n.FileCount > 0 {
						fmt.Fprintf(&b, "File Count: %d\n", n.FileCount)
					}
					if n.LOC > 0 {
						fmt.Fprintf(&b, "LOC: %d\n", n.LOC)
					}
					if len(n.TopExports) > 0 {
						fmt.Fprintf(&b, "Top Exports: %s\n", strings.Join(n.TopExports, ", "))
					}
					var incoming []string
					var outgoing []string
					for _, e := range topo.Edges {
						if e.To == n.ID {
							incoming = append(incoming, fmt.Sprintf("%s (%s)", e.From, e.Label))
						}
						if e.From == n.ID {
							outgoing = append(outgoing, fmt.Sprintf("%s (%s)", e.To, e.Label))
						}
					}
					if len(incoming) > 0 || len(outgoing) > 0 {
						b.WriteString("\n### Component Dependencies:\n")
						if len(incoming) > 0 {
							fmt.Fprintf(&b, "- Inbound Calls / Dependencies: %s\n", strings.Join(incoming, ", "))
						}
						if len(outgoing) > 0 {
							fmt.Fprintf(&b, "- Outbound Calls / Dependencies: %s\n", strings.Join(outgoing, ", "))
						}
					}
					if artifact != nil && n.Path != "" {
						cleanPrefix := strings.Trim(strings.ToLower(n.Path), "/")
						var nodeFiles []string
						for f := range artifact.SymbolsByFile {
							cf := strings.Trim(strings.ToLower(f), "/")
							if cf == cleanPrefix || strings.HasPrefix(cf, cleanPrefix+"/") {
								nodeFiles = append(nodeFiles, f)
							}
						}
						if spineSection := buildArchitectureSpineSection(artifact, nodeFiles); spineSection != "" {
							b.WriteString("\n")
							b.WriteString(spineSection)
							b.WriteString("\n")
						}
					}
					return b.String()
				}
			}
		}
	}

	var available []string
	for _, c := range clusters {
		if c.Title != "" {
			available = append(available, c.Title)
		}
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Subsystem %q not found in architecture topology for %s/%s.\n\n", conceptTrimmed, repo.Owner, repo.Repo)
	if len(available) > 0 {
		b.WriteString("Available subsystems:\n")
		for _, name := range available {
			fmt.Fprintf(&b, "- %s\n", name)
		}
		b.WriteString("\n(Use browse with view=\"architecture\", path=\"<name>\" to inspect a subsystem, or omit \"path\" for the full C4 L1 system architecture.)")
	} else {
		b.WriteString("This repository does not have subsystem breakdowns. Use browse with view=\"architecture\" without \"path\" for the full C4 L1 architecture.")
	}
	return b.String()
}
