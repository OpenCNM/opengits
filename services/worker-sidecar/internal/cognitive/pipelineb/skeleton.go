package pipelineb

import (
	"strings"
)

// PruneTree returns a deep-cloned tree with excludedPaths removed so shared cached trees remain immutable.
func PruneTree(root *RepoTreeNode, excludedPaths []string) *RepoTreeNode {
	if root == nil {
		return nil
	}
	cloned := root.Clone()
	if len(excludedPaths) == 0 {
		return cloned
	}

	var pruneNode func(n *RepoTreeNode)
	pruneNode = func(n *RepoTreeNode) {
		var keptFiles []FileMap
		for _, f := range n.Files {
			if !isPathExcluded(f.Path, excludedPaths) {
				keptFiles = append(keptFiles, f)
			}
		}
		n.Files = keptFiles

		var keptChildren []*RepoTreeNode
		for _, c := range n.Children {
			if !isPathExcluded(c.Path, excludedPaths) {
				pruneNode(c)
				keptChildren = append(keptChildren, c)
			}
		}
		n.Children = keptChildren
	}

	pruneNode(cloned)
	RollupTree(cloned)
	return cloned
}

func isPathExcluded(p string, excludedPaths []string) bool {
	p = strings.Trim(p, "/ ")
	if p == "" {
		return false
	}
	for _, ex := range excludedPaths {
		ex = strings.Trim(ex, "/ ")
		if ex == "" {
			continue
		}
		if p == ex || strings.HasPrefix(p, ex+"/") {
			return true
		}
	}
	return false
}
