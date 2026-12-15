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

	var text string
	if conceptLower == "" || conceptLower == "all" || conceptLower == "root" || conceptLower == "system" {
		text = renderMacroArchitectureWithRSG(repo, artifact)
	} else {
		text = renderSubsystemArchitectureWithRSG(repo, cleanConcept, artifact)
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

func renderMacroArchitectureWithRSG(repo RepoRow, artifact *rsg.SemanticGraphArtifact) string {
	topoSection := extractMacroTopologySection(repo)
	spineSection := buildArchitectureSpineSection(artifact, nil)
	if topoSection == "" && spineSection == "" {
		return fmt.Sprintf("No code architecture topology available for %s/%s (non-code documentation repository).", repo.Owner, repo.Repo)
	}
	var b strings.Builder
	if wm := formatRepoFreshnessWatermark(repo, ""); wm != "" {
		b.WriteString(wm)
	}
	fmt.Fprintf(&b, "# 🏛️ System Architecture Topology (C4 L1 System Context)\nRepository: %s/%s\n\n", repo.Owner, repo.Repo)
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
