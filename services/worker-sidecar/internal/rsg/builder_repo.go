package rsg

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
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

	sourceFiles, err := readEligibleSourceFiles(ctx, archiveRoot, owner, repo, sha, eligibleNodes, maxBytes)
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
	maxBytes int,
) ([]SourceFileInput, error) {
	if len(eligibleNodes) == 0 {
		return nil, nil
	}

	archiveDir := archive.ArchiveDirFor(archiveRoot, owner, repo, sha)
	if hasArchiveFiles(archiveDir) {
		sourceFiles := make([]SourceFileInput, 0, len(eligibleNodes))
		for _, node := range eligibleNodes {
			if err := ctx.Err(); err != nil {
				return nil, err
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

	compactPath := archive.CompactArchivePathFor(archiveRoot, owner, repo, sha)
	cst, err := os.Stat(compactPath)
	if err != nil || !cst.Mode().IsRegular() {
		return nil, nil
	}

	eligiblePaths := make([]string, 0, len(eligibleNodes))
	largePaths := make([]string, 0)
	seen := make(map[string]bool, len(eligibleNodes))
	for _, node := range eligibleNodes {
		if node.Path == "" || strings.Contains(node.Path, "\x00") || strings.Contains(node.Path, "..") {
			continue
		}
		if !seen[node.Path] {
			seen[node.Path] = true
			if node.Size > int64(maxBytes) {
				largePaths = append(largePaths, node.Path)
			} else {
				eligiblePaths = append(eligiblePaths, node.Path)
			}
		}
	}
	if len(eligiblePaths) == 0 && len(largePaths) == 0 {
		return nil, nil
	}

	contents := make(map[string]string, len(eligiblePaths)+len(largePaths))
	if len(eligiblePaths) > 0 {
		batch, err := archive.ReadFilesFromCompactArchive(compactPath, eligiblePaths, maxBytes)
		if err != nil {
			return nil, nil
		}
		for k, v := range batch {
			contents[k] = v
		}
	}
	if len(largePaths) > 0 {
		if largeBatch, err := archive.ReadFilesFromCompactArchive(compactPath, largePaths, maxBytes*4); err == nil {
			for k, v := range largeBatch {
				contents[k] = boundedSourcePrefix(v, maxBytes)
			}
		}
	}

	sourceFiles := make([]SourceFileInput, 0, len(contents))
	for _, node := range eligibleNodes {
		cleanPath := strings.Trim(filepath.ToSlash(filepath.Clean("/"+strings.ReplaceAll(node.Path, "\\", "/"))), "/")
		if content, ok := contents[cleanPath]; ok {
			sourceFiles = append(sourceFiles, SourceFileInput{
				Path:    node.Path,
				Content: content,
			})
		}
	}
	return sourceFiles, nil
}
