package rsg

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/opengits/worker-sidecar/internal/archive"
	"github.com/opengits/worker-sidecar/internal/cognitive"
)

func ToArtifact(graph *RepositorySemanticGraph, gitSha string) *SemanticGraphArtifact {
	artifactNodes := make([]SemanticGraphArtifactNode, len(graph.NodeList))
	for i, n := range graph.NodeList {
		artifactNodes[i] = SemanticGraphArtifactNode{
			Path:         n.Path,
			Language:     n.Language,
			InDegree:     n.InDegree,
			OutDegree:    n.OutDegree,
			PageRank:     n.PageRank,
			Role:         n.Role,
			IsBackbone:   n.IsBackbone,
			IsEntryPoint: n.IsEntryPoint,
		}
	}

	return &SemanticGraphArtifact{
		Version:           2,
		GeneratedAt:       time.Now().UTC().Format(time.RFC3339),
		GitSha:            gitSha,
		Nodes:             artifactNodes,
		EntryPoints:       graph.EntryPoints,
		BackboneNodes:     graph.BackboneNodes,
		CoreContractNodes: graph.CoreContractNodes,
		PipelineNodes:     graph.PipelineNodes,
		SymbolsByFile:     graph.SymbolsByFile,
		Edges:             graph.Edges,
		SoftEdges:         graph.SoftEdges,
		GoldenSymbols:     graph.GoldenSymbols,
		CallEdges:         graph.CallEdges,
		Meta:              graph.Meta,
	}
}

func BuildRepoSemanticGraph(
	ctx context.Context,
	archiveRoot string,
	graphDir string,
	owner string,
	repo string,
	sha string,
	defs *LanguageDefinitions,
	patterns Patterns,
	nodes []GitNode,
) (*SemanticGraphArtifact, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if defs == nil {
		return nil, fmt.Errorf("language definitions not loaded")
	}

	maxBytes := defs.Config.MaxParseFileBytes
	if maxBytes <= 0 {
		maxBytes = 1024 * 1024
	}
	maxLargeSourceBytes := maxBytes * 4

	var eligibleNodes []GitNode
	for _, node := range nodes {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if node.Type != "blob" {
			continue
		}
		if patterns != nil && (patterns.IsNonContentDir(node.Path) || patterns.IsNonContentFile(node.Path)) {
			continue
		}
		cleanPath := strings.TrimPrefix(strings.ReplaceAll(node.Path, "\\", "/"), "./")
		if cognitive.IsGeneratedCodeArtifact(cleanPath) {
			continue
		}
		isConfig := isBoundedConfigNode(cleanPath)
		if defs.DetectLanguage(node.Path) == nil && !isConfig {
			continue
		}
		sizeCap := int64(maxLargeSourceBytes)
		if isConfig {
			sizeCap = int64(maxBytes)
		}
		if node.Size > sizeCap {
			continue
		}
		eligibleNodes = append(eligibleNodes, node)
	}

	sort.Slice(eligibleNodes, func(i, j int) bool {
		return eligibleNodes[i].Path < eligibleNodes[j].Path
	})
	maxParse := defs.Config.MaxParseFiles
	if maxParse <= 0 {
		maxParse = 3000
	}
	eligiblePathList := make([]string, len(eligibleNodes))
	for i, n := range eligibleNodes {
		eligiblePathList[i] = n.Path
	}
	parseBudget := selectParseBudgetPaths(eligiblePathList, defs, maxParse)

	sourceFiles, err := readEligibleSourceFiles(ctx, archiveRoot, owner, repo, sha, eligibleNodes, parseBudget, maxBytes)
	if err != nil {
		return nil, err
	}

	if err := ctx.Err(); err != nil {
		return nil, err
	}

	if len(sourceFiles) == 0 {
		return nil, fmt.Errorf("no parseable source files in archive %s/%s@%s", owner, repo, sha)
	}

	WarmAstCacheFromBundle(graphDir, owner, repo, sha)

	graph, snapshots, err := defs.buildSemanticGraphCollecting(ctx, sourceFiles)
	if err != nil {
		return nil, fmt.Errorf("build semantic graph: %w", err)
	}

	artifact := ToArtifact(graph, sha)
	_, err = SaveSemanticGraphArtifact(graphDir, owner, repo, sha, artifact)
	if err != nil {
		return nil, fmt.Errorf("save semantic graph artifact: %w", err)
	}

	SaveAstBundle(graphDir, owner, repo, sha, snapshots)

	return artifact, nil
}

func readBoundedDiskFile(fullPath string, maxBytes int) (string, error) {
	f, err := os.Open(fullPath)
	if err != nil {
		return "", err
	}
	defer f.Close()
	if maxBytes <= 0 {
		maxBytes = 1024 * 1024
	}
	buf, err := io.ReadAll(io.LimitReader(f, int64(maxBytes)+4096))
	if err != nil {
		return "", err
	}
	return boundedSourcePrefix(string(buf), maxBytes), nil
}

func readEligibleSourceFiles(
	ctx context.Context,
	archiveRoot, owner, repo, sha string,
	eligibleNodes []GitNode,
	parseBudget map[string]bool,
	maxBytes int,
) ([]SourceFileInput, error) {
	if len(eligibleNodes) == 0 {
		return nil, nil
	}
	needsContent := func(nodePath string) bool {
		if parseBudget == nil || parseBudget[nodePath] {
			return true
		}
		cleanPath := strings.TrimPrefix(strings.ReplaceAll(nodePath, "\\", "/"), "./")
		return isBoundedConfigNode(cleanPath)
	}

	archiveDir := archive.ArchiveDirFor(archiveRoot, owner, repo, sha)
	if hasArchiveFiles(archiveDir) {
		sourceFiles := make([]SourceFileInput, 0, len(eligibleNodes))
		for _, node := range eligibleNodes {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			if !needsContent(node.Path) {
				sourceFiles = append(sourceFiles, SourceFileInput{Path: node.Path})
				continue
			}
			fullPath := filepath.Join(archiveDir, filepath.FromSlash(node.Path))
			content, err := readBoundedDiskFile(fullPath, maxBytes)
			if err != nil {
				continue
			}
			sourceFiles = append(sourceFiles, SourceFileInput{
				Path:    node.Path,
				Content: content,
			})
		}
		return sourceFiles, nil
	}

	compactPath := archive.ResolveCompactArchivePath(archiveRoot, owner, repo, sha)
	cst, err := os.Stat(compactPath)
	if err != nil || !cst.Mode().IsRegular() {
		return nil, nil
	}

	needReadPaths := make([]string, 0, len(eligibleNodes))
	seen := make(map[string]bool, len(eligibleNodes))
	hasLarge := false
	for _, node := range eligibleNodes {
		if node.Path == "" || strings.Contains(node.Path, "\x00") || strings.Contains(node.Path, "..") {
			continue
		}
		if !needsContent(node.Path) {
			continue
		}
		if !seen[node.Path] {
			seen[node.Path] = true
			if node.Size > int64(maxBytes) {
				hasLarge = true
			}
			needReadPaths = append(needReadPaths, node.Path)
		}
	}

	var contents map[string]string
	if len(needReadPaths) > 0 {
		readCap := maxBytes
		if hasLarge {
			readCap = maxBytes * 4
		}
		batch, err := archive.ReadFilesFromCompactArchive(compactPath, needReadPaths, readCap)
		if err != nil {
			return nil, nil
		}
		contents = batch
	}

	sourceFiles := make([]SourceFileInput, 0, len(eligibleNodes))
	for _, node := range eligibleNodes {
		if !needsContent(node.Path) {
			sourceFiles = append(sourceFiles, SourceFileInput{Path: node.Path})
			continue
		}
		cleanPath := strings.Trim(filepath.ToSlash(filepath.Clean("/"+strings.ReplaceAll(node.Path, "\\", "/"))), "/")
		if content, ok := contents[cleanPath]; ok {
			if len(content) > maxBytes {
				content = boundedSourcePrefix(content, maxBytes)
			}
			sourceFiles = append(sourceFiles, SourceFileInput{
				Path:    node.Path,
				Content: content,
			})
		}
	}
	return sourceFiles, nil
}
