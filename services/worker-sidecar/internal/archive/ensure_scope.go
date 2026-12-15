package archive

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

func archiveKey(owner, repo, sha string) string {
	return strings.ToLower(owner) + "/" + strings.ToLower(repo) + "@" + sha
}

func safeTarSegments(rel []string) bool {
	for _, seg := range rel {
		if !IsSafeSegment(seg) {
			return false
		}
	}
	return true
}

func pathEscape(s string) string {
	return strings.ReplaceAll(strings.ReplaceAll(s, "/", "%2F"), "\\", "%5C")
}

func randomArchiveSuffix() string {
	h := sha256.Sum256([]byte(fmt.Sprintf("%d-%d", time.Now().UnixNano(), os.Getpid())))
	return hex.EncodeToString(h[:])[:6]
}

func archiveKeyWithScope(owner, repo, sha, scope string) string {
	if scope == "" {
		return archiveKey(owner, repo, sha)
	}
	return strings.ToLower(owner) + "/" + strings.ToLower(repo) + "@" + sha + "#" + strings.ToLower(scope)
}

func hashAllowedFiles(allowedFiles map[string]bool) string {
	if len(allowedFiles) == 0 {
		return ""
	}
	paths := make([]string, 0, len(allowedFiles))
	for p := range allowedFiles {
		clean := strings.Trim(filepath.ToSlash(p), "/ ")
		if clean != "" {
			paths = append(paths, clean)
		}
	}
	sort.Strings(paths)
	h := sha256.New()
	for _, p := range paths {
		h.Write([]byte(p))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))[:12]
}

func archiveKeyWithAllowed(owner, repo, sha, scope string, allowedFiles map[string]bool) string {
	if len(allowedFiles) == 0 {
		return archiveKeyWithScope(owner, repo, sha, scope)
	}
	hashStr := hashAllowedFiles(allowedFiles)
	if scope != "" {
		return strings.ToLower(owner) + "/" + strings.ToLower(repo) + "@" + sha + "#" + strings.ToLower(scope) + ":outline-" + hashStr
	}
	return strings.ToLower(owner) + "/" + strings.ToLower(repo) + "@" + sha + "#outline-" + hashStr
}

func isAllowedDir(dirRel string, allowedFiles map[string]bool) bool {
	cleanDir := strings.Trim(filepath.ToSlash(dirRel), "/ ")
	if cleanDir == "" {
		return true
	}
	prefix := cleanDir + "/"
	for f := range allowedFiles {
		cleanF := strings.Trim(filepath.ToSlash(f), "/ ")
		if strings.HasPrefix(cleanF, prefix) {
			return true
		}
	}
	return false
}

func isPathInAllowedFiles(relPath string, allowedFiles map[string]bool) bool {
	if allowedFiles[relPath] {
		return true
	}
	clean := strings.Trim(filepath.ToSlash(relPath), "/ ")
	if allowedFiles[clean] {
		return true
	}
	for f := range allowedFiles {
		if strings.Trim(filepath.ToSlash(f), "/ ") == clean {
			return true
		}
	}
	return false
}

func isMainConfigFile(lowerBase string) bool {
	return lowerBase == "package.json" ||
		lowerBase == "package-lock.json" ||
		lowerBase == "pnpm-workspace.yaml" ||
		lowerBase == "pnpm-lock.yaml" ||
		lowerBase == "yarn.lock" ||
		lowerBase == "bun.lockb" ||
		lowerBase == "turbo.json" ||
		lowerBase == "lerna.json" ||
		lowerBase == "tsconfig.json" ||
		lowerBase == "go.mod" ||
		lowerBase == "go.sum" ||
		lowerBase == "go.work" ||
		lowerBase == "cargo.toml" ||
		lowerBase == "cargo.lock" ||
		lowerBase == "cmakelists.txt" ||
		lowerBase == "makefile" ||
		lowerBase == "gnumakefile" ||
		lowerBase == "pyproject.toml" ||
		lowerBase == "requirements.txt" ||
		lowerBase == "setup.py" ||
		lowerBase == "setup.cfg" ||
		lowerBase == "pipfile" ||
		lowerBase == "pipfile.lock" ||
		lowerBase == "pom.xml" ||
		lowerBase == "build.gradle" ||
		lowerBase == "build.gradle.kts" ||
		lowerBase == "settings.gradle" ||
		lowerBase == "settings.gradle.kts" ||
		lowerBase == "pubspec.yaml" ||
		lowerBase == "pubspec.lock" ||
		lowerBase == "gemfile" ||
		lowerBase == "gemfile.lock" ||
		lowerBase == "composer.json" ||
		lowerBase == "composer.lock" ||
		lowerBase == "mix.exs" ||
		lowerBase == "package.swift" ||
		lowerBase == "build.zig" ||
		lowerBase == "dune-project" ||
		lowerBase == "gleam.toml"
}

func isRootReadme(relPath string) bool {
	clean := filepath.ToSlash(relPath)
	if strings.Contains(clean, "/") {
		return false
	}
	lower := strings.ToLower(clean)
	return strings.HasPrefix(lower, "readme")
}

func isRootLicense(relPath string) bool {
	clean := filepath.ToSlash(relPath)
	if strings.Contains(clean, "/") {
		return false
	}
	lower := strings.ToLower(clean)
	return strings.HasPrefix(lower, "license") || strings.HasPrefix(lower, "licence")
}

func isGlobalManifest(relPath string) bool {
	clean := filepath.ToSlash(relPath)
	if strings.Contains(clean, "/") {
		return false
	}
	lower := strings.ToLower(clean)
	return isMainConfigFile(lower) || isRootReadme(clean) || isRootLicense(clean)
}

func isScopeCovered(finalDir, scope string) bool {
	markerPath := filepath.Join(finalDir, scopedMarkerFile)
	data, err := os.ReadFile(markerPath)
	if os.IsNotExist(err) {
		return true
	}
	if err != nil {
		return false
	}
	if scope == "" {
		return false
	}
	cleanScope := strings.Trim(filepath.ToSlash(scope), "/ ")
	if cleanScope == "" {
		return false
	}
	lines := strings.Split(string(data), "\n")
	for _, line := range lines {
		recorded := strings.Trim(filepath.ToSlash(line), "/ ")
		if recorded == "" {
			continue
		}
		if recorded == cleanScope || strings.HasPrefix(cleanScope+"/", recorded+"/") {
			return true
		}
	}
	return false
}

func isArchiveCovered(finalDir, scope string, allowedFiles map[string]bool) bool {
	markerPath := filepath.Join(finalDir, scopedMarkerFile)
	_, err := os.Stat(markerPath)
	if os.IsNotExist(err) {
		return true
	}
	if err != nil {
		return false
	}
	if len(allowedFiles) > 0 {
		for p := range allowedFiles {
			cleanP := strings.Trim(filepath.ToSlash(p), "/ ")
			if cleanP == "" {
				continue
			}
			target := filepath.Join(finalDir, filepath.FromSlash(cleanP))
			if _, statErr := os.Stat(target); statErr != nil {
				return false
			}
		}
		return true
	}
	return isScopeCovered(finalDir, scope)
}

func isSubvolumeOrParent(dirRel, prefixScope string) bool {
	dirRel = strings.Trim(dirRel, "/")
	prefixScope = strings.Trim(prefixScope, "/")
	if dirRel == "" || prefixScope == "" {
		return true
	}
	if strings.HasPrefix(dirRel+"/", prefixScope+"/") {
		return true
	}
	if strings.HasPrefix(prefixScope+"/", dirRel+"/") {
		return true
	}
	return false
}

// mergeOrRenameInto moves tmpDir to finalDir by rename, or by merging files into it when a
// pre-existing directory survives; the returned bool reports that merge case because afterwards
// the extract's byte count alone does not describe the whole directory (callers re-measure for LRU
// size accounting).
func mergeOrRenameInto(tmpDir, finalDir string, isScoped bool) (bool, error) {
	if _, err := os.Stat(finalDir); os.IsNotExist(err) {
		return false, os.Rename(tmpDir, finalDir)
	}
	if !isScoped {
		backup := fmt.Sprintf("%s.old-%d", finalDir, time.Now().UnixMilli())
		if err := os.Rename(finalDir, backup); err == nil {
			if rErr := os.Rename(tmpDir, finalDir); rErr == nil {
				_ = os.RemoveAll(backup)
				return false, nil
			}
			_ = os.Rename(backup, finalDir)
		}
		if err := os.RemoveAll(finalDir); err == nil {
			return false, os.Rename(tmpDir, finalDir)
		}
	}
	// Never add .scoped_unpack marker when merging into an existing full archive directory.
	finalHasMarker := false
	if _, err := os.Stat(filepath.Join(finalDir, scopedMarkerFile)); err == nil {
		finalHasMarker = true
	}
	err := filepath.WalkDir(tmpDir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(tmpDir, path)
		if err != nil || rel == "." {
			return nil
		}
		target := filepath.Join(finalDir, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		if rel == scopedMarkerFile {
			if finalHasMarker {
				if data, rErr := os.ReadFile(path); rErr == nil {
					newScope := strings.TrimSpace(string(data))
					if newScope != "" && !isScopeCovered(finalDir, newScope) {
						f, aErr := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
						if aErr == nil {
							_, _ = f.Write([]byte(newScope + "\n"))
							_ = f.Close()
						}
					}
				}
			}
			return nil
		}
		_ = os.Remove(target)
		return os.Rename(path, target)
	})
	_ = os.RemoveAll(tmpDir)
	return true, err
}
