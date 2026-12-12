package pipelineb

import (
	"path"
	"path/filepath"
	"strings"

	"github.com/opengits/worker-sidecar/internal/cognitive"
)

func fileStemLower(p string) string {
	base := strings.ToLower(path.Base(filepath.ToSlash(p)))
	ext := path.Ext(base)
	return strings.TrimSuffix(base, ext)
}

// Checks whether the file's stem matches an enclosing package/crate directory token (e.g. pkg/tui/src/tui.rs or codex-rs/core/src/codex.rs).
func isPackageEponymousFile(relPath string) bool {
	clean := strings.Trim(filepath.ToSlash(relPath), "/")
	segs := strings.Split(clean, "/")
	if len(segs) < 2 {
		return false
	}
	stem := fileStemLower(clean)
	if len(stem) < 3 {
		return false
	}
	// Skip generic stems so boilerplate names do not mimic eponymous package hubs.
	switch stem {
	case "src", "lib", "pkg", "cmd", "app", "internal", "common", "util", "utils", "helper", "helpers", "types", "error", "errors", "config", "test", "tests":
		return false
	}
	for i := len(segs) - 2; i >= 0 && i >= len(segs)-4; i-- {
		dir := strings.ToLower(segs[i])
		if dir == "src" || dir == "lib" || dir == "internal" || dir == "pkg" || dir == "crates" || dir == "packages" {
			continue
		}
		if dir == stem || strings.ReplaceAll(dir, "-", "_") == stem {
			return true
		}
		for _, tok := range strings.FieldsFunc(dir, func(r rune) bool { return r == '-' || r == '_' }) {
			if len(tok) >= 3 && tok == stem {
				return true
			}
		}
	}
	return false
}

// Monotonic tiered bonus for substantive implementation files so large state-machine hubs outrank small leaf helpers without favoring huge generated blobs.
func substantiveLOCBonus(loc int) int {
	switch {
	case loc >= 8000:
		return 45
	case loc >= 1200:
		return 75
	case loc >= 500:
		return 65
	case loc >= 200:
		return 50
	case loc >= 80:
		return 35
	case loc >= 30:
		return 18
	default:
		return 0
	}
}

func isGeneratedLikeFilename(lowerBase string) bool {
	return cognitive.IsGeneratedCodeArtifact(lowerBase) ||
		strings.HasSuffix(lowerBase, ".d.ts") ||
		strings.HasSuffix(lowerBase, ".lock")
}

// Scores a file purely from physical tree metadata (path, size/LOC, role) to break alphabetical truncation bias inside spread buckets and sampling skeletons.
func scoreArchitecturalTreeFile(rel, scope string, sizeBytes int64, patterns cognitive.Patterns) int {
	clean := strings.TrimPrefix(filepath.ToSlash(rel), "/")
	if clean == "" {
		return 0
	}
	scoped := clean
	if scope != "" {
		scoped = strings.TrimPrefix(clean, strings.Trim(filepath.ToSlash(scope), "/")+"/")
	}
	lowerBase := strings.ToLower(path.Base(scoped))
	if isGeneratedLikeFilename(lowerBase) {
		return 5
	}

	isDoc := patterns != nil && patterns.IsDocFile(clean)
	isTest := patterns != nil && patterns.IsTestFile(clean)
	isManifest := isMonorepoManifestBasename(lowerBase)
	isConfig := isManifest || isMainConfigFile(lowerBase) || (patterns != nil && patterns.IsConfigFile(clean))

	if isTest {
		return 10
	}
	score := 0
	if isManifest {
		score += 110
	} else if isConfig {
		score += 45
	} else if isDoc {
		if strings.Count(scoped, "/") == 0 {
			score += 95
		} else {
			score += 25
		}
	} else {
		// Production source file
		score += 70
		if isExplicitEntryPointLocal(scoped) || isEntrypointPath(scoped) {
			score += 115
		} else if isPublicFacadeEntry(scoped) {
			score += 55
		}
		if isPackageEponymousFile(scoped) {
			score += 90
		}
		estLOC := int(sizeBytes)/32 + 1
		score += substantiveLOCBonus(estLOC)
	}

	// Prefer shallower files inside a package (e.g. crate/src/codex.rs over crate/src/a/b/c/helper.rs).
	relDepth := strings.Count(scoped, "/")
	if relDepth <= 4 {
		score += (4 - relDepth) * 6
	}
	return score
}
