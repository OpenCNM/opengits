package rsg

import (
	"path"
	"sort"
	"strings"
)

type CargoCrate struct {
	RootDir        string
	SourceDir      string
	Name           string
	NormalizedName string
}

type CargoWorkspaceIndex struct {
	CratesByNormName map[string][]CargoCrate
	CratesSortedDesc []CargoCrate
}

type cargoTomlManifest struct {
	PackageName      string
	LibPath          string
	WorkspaceMembers []string
}

func stripTomlComment(line string) string {
	var inSingle, inDouble, escaped bool
	for i := 0; i < len(line); i++ {
		ch := line[i]
		if escaped {
			escaped = false
			continue
		}
		if inDouble && ch == '\\' {
			escaped = true
			continue
		}
		if ch == '\'' && !inDouble {
			inSingle = !inSingle
			continue
		}
		if ch == '"' && !inSingle {
			inDouble = !inDouble
			continue
		}
		if ch == '#' && !inSingle && !inDouble {
			return line[:i]
		}
	}
	return line
}

func unquoteTomlScalar(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if len(trimmed) < 2 {
		return ""
	}
	quote := trimmed[0]
	if (quote == '"' || quote == '\'') && trimmed[len(trimmed)-1] == quote {
		return trimmed[1 : len(trimmed)-1]
	}
	return ""
}

func appendTomlArrayItems(chunk string, dst *[]string) {
	var inSingle, inDouble, escaped bool
	start := -1
	for i := 0; i < len(chunk); i++ {
		ch := chunk[i]
		if escaped {
			escaped = false
			continue
		}
		if inDouble && ch == '\\' {
			escaped = true
			continue
		}
		if ch == '"' && !inSingle {
			if !inDouble {
				inDouble = true
				start = i + 1
			} else {
				inDouble = false
				if val := strings.TrimSpace(chunk[start:i]); val != "" {
					*dst = append(*dst, val)
				}
				start = -1
			}
			continue
		}
		if ch == '\'' && !inDouble {
			if !inSingle {
				inSingle = true
				start = i + 1
			} else {
				inSingle = false
				if val := strings.TrimSpace(chunk[start:i]); val != "" {
					*dst = append(*dst, val)
				}
				start = -1
			}
		}
	}
}

// Deterministic TOML scanner for [package], [lib], and [workspace] metadata.
func parseCargoTomlManifest(content string) cargoTomlManifest {
	var out cargoTomlManifest
	section := ""
	collectingMembers := false
	var membersBuf strings.Builder

	for _, rawLine := range strings.Split(content, "\n") {
		clean := strings.TrimSpace(stripTomlComment(rawLine))
		if clean == "" {
			continue
		}
		if collectingMembers {
			membersBuf.WriteByte(' ')
			membersBuf.WriteString(clean)
			if strings.Contains(clean, "]") {
				appendTomlArrayItems(membersBuf.String(), &out.WorkspaceMembers)
				membersBuf.Reset()
				collectingMembers = false
			}
			continue
		}
		if strings.HasPrefix(clean, "[") {
			if strings.HasPrefix(clean, "[[") {
				end := strings.Index(clean, "]]")
				if end > 2 {
					section = strings.TrimSpace(clean[2:end])
				}
			} else if end := strings.IndexByte(clean, ']'); end > 1 {
				section = strings.TrimSpace(clean[1:end])
			}
			continue
		}
		eq := strings.IndexByte(clean, '=')
		if eq <= 0 {
			continue
		}
		key := strings.TrimSpace(clean[:eq])
		val := strings.TrimSpace(clean[eq+1:])
		switch section {
		case "package":
			if key == "name" && out.PackageName == "" {
				out.PackageName = unquoteTomlScalar(val)
			}
		case "lib":
			if key == "path" && out.LibPath == "" {
				out.LibPath = unquoteTomlScalar(val)
			}
		case "workspace":
			if key == "members" {
				if strings.HasPrefix(val, "[") {
					if strings.Contains(val, "]") {
						appendTomlArrayItems(val, &out.WorkspaceMembers)
					} else {
						collectingMembers = true
						membersBuf.Reset()
						membersBuf.WriteString(val)
					}
				}
			}
		}
	}
	return out
}

func cleanRelDir(dir string) string {
	d := strings.Trim(strings.ReplaceAll(dir, "\\", "/"), "/")
	if d == "." {
		return ""
	}
	return d
}

func joinRel(base, sub string) string {
	b := cleanRelDir(base)
	s := cleanRelDir(sub)
	if b == "" {
		return s
	}
	if s == "" {
		return b
	}
	return b + "/" + s
}

func ParseCargoWorkspaces(files []SourceFileInput) *CargoWorkspaceIndex {
	idx := &CargoWorkspaceIndex{
		CratesByNormName: make(map[string][]CargoCrate),
	}
	for _, f := range files {
		normPath := cleanRelDir(f.Path)
		if path.Base(normPath) != "Cargo.toml" || strings.TrimSpace(f.Content) == "" {
			continue
		}
		manifest := parseCargoTomlManifest(f.Content)
		if manifest.PackageName == "" {
			continue
		}
		rootDir := cleanRelDir(path.Dir(normPath))
		srcDir := joinRel(rootDir, "src")
		if manifest.LibPath != "" {
			libDir := cleanRelDir(path.Dir(manifest.LibPath))
			srcDir = joinRel(rootDir, libDir)
		}
		normName := strings.ReplaceAll(manifest.PackageName, "-", "_")
		crate := CargoCrate{
			RootDir:        rootDir,
			SourceDir:      srcDir,
			Name:           manifest.PackageName,
			NormalizedName: normName,
		}
		idx.CratesByNormName[normName] = append(idx.CratesByNormName[normName], crate)
		idx.CratesSortedDesc = append(idx.CratesSortedDesc, crate)
	}
	sort.Slice(idx.CratesSortedDesc, func(i, j int) bool {
		if len(idx.CratesSortedDesc[i].RootDir) != len(idx.CratesSortedDesc[j].RootDir) {
			return len(idx.CratesSortedDesc[i].RootDir) > len(idx.CratesSortedDesc[j].RootDir)
		}
		return idx.CratesSortedDesc[i].RootDir < idx.CratesSortedDesc[j].RootDir
	})
	return idx
}

func (idx *CargoWorkspaceIndex) NearestCrate(filePath string) *CargoCrate {
	if idx == nil || len(idx.CratesSortedDesc) == 0 {
		return nil
	}
	norm := cleanRelDir(filePath)
	for i := range idx.CratesSortedDesc {
		c := &idx.CratesSortedDesc[i]
		if c.RootDir == "" || norm == c.RootDir || strings.HasPrefix(norm, c.RootDir+"/") {
			return c
		}
	}
	return nil
}

func inferRustCrateSourceDir(idx *CargoWorkspaceIndex, currentFilePath string) string {
	if crate := idx.NearestCrate(currentFilePath); crate != nil {
		return crate.SourceDir
	}
	// Fallback without Cargo.toml: locate the nearest enclosing "src" directory on the path.
	norm := cleanRelDir(currentFilePath)
	parts := strings.Split(norm, "/")
	for i := len(parts) - 2; i >= 0; i-- {
		if parts[i] == "src" {
			return strings.Join(parts[:i+1], "/")
		}
	}
	return "src"
}

func resolveRustUnderDir(baseDir, relMod string, allowCrateRoot bool, filePathSet map[string]bool) string {
	tryModule := func(candidate string) string {
		if candidate == "" {
			return ""
		}
		for _, p := range []string{
			candidate + ".rs",
			candidate + "/mod.rs",
			strings.ToLower(candidate) + ".rs",
			strings.ToLower(candidate) + "/mod.rs",
		} {
			if filePathSet[p] {
				return p
			}
		}
		return ""
	}

	cleanRel := cleanRelDir(relMod)
	if cleanRel == "" {
		if allowCrateRoot {
			for _, root := range []string{"lib.rs", "main.rs", "mod.rs"} {
				cand := joinRel(baseDir, root)
				if filePathSet[cand] {
					return cand
				}
			}
		}
		return ""
	}

	if hit := tryModule(joinRel(baseDir, cleanRel)); hit != "" {
		return hit
	}

	// Trailing path segments in `use crate::mod::Symbol` often name symbols declared in parent modules.
	parts := strings.Split(cleanRel, "/")
	for k := len(parts) - 1; k >= 1; k-- {
		prefix := strings.Join(parts[:k], "/")
		if hit := tryModule(joinRel(baseDir, prefix)); hit != "" {
			return hit
		}
	}
	if allowCrateRoot {
		for _, root := range []string{"lib.rs", "main.rs", "mod.rs"} {
			cand := joinRel(baseDir, root)
			if filePathSet[cand] {
				return cand
			}
		}
	}
	return ""
}

func isRustRootModuleFile(filePath string) bool {
	base := path.Base(filePath)
	return base == "mod.rs" || base == "lib.rs" || base == "main.rs"
}

func (idx *CargoWorkspaceIndex) ResolveRustImport(importStr, currentFilePath string, filePathSet map[string]bool) (string, bool) {
	if importStr == "" || currentFilePath == "" {
		return "", false
	}
	norm := strings.ReplaceAll(importStr, "::", "/")
	norm = strings.TrimSuffix(norm, "*")
	norm = cleanRelDir(norm)
	if norm == "" {
		return "", false
	}

	normCurrent := cleanRelDir(currentFilePath)
	currentDir := cleanRelDir(path.Dir(normCurrent))

	if norm == "crate" || strings.HasPrefix(norm, "crate/") {
		rest := strings.TrimPrefix(strings.TrimPrefix(norm, "crate"), "/")
		srcDir := inferRustCrateSourceDir(idx, normCurrent)
		return resolveRustUnderDir(srcDir, rest, true, filePathSet), true
	}

	if norm == "self" || strings.HasPrefix(norm, "self/") {
		rest := strings.TrimPrefix(strings.TrimPrefix(norm, "self"), "/")
		if !isRustRootModuleFile(normCurrent) {
			inlineSubdir := strings.TrimSuffix(normCurrent, ".rs")
			if hit := resolveRustUnderDir(inlineSubdir, rest, false, filePathSet); hit != "" {
				return hit, true
			}
		}
		return resolveRustUnderDir(currentDir, rest, true, filePathSet), true
	}

	if norm == "super" || strings.HasPrefix(norm, "super/") {
		parts := strings.Split(norm, "/")
		hops := 0
		for hops < len(parts) && parts[hops] == "super" {
			hops++
		}
		rest := strings.Join(parts[hops:], "/")
		parentSteps := hops
		if !isRustRootModuleFile(normCurrent) {
			parentSteps--
		}
		targetDir := currentDir
		for step := 0; step < parentSteps; step++ {
			if targetDir == "" {
				break
			}
			targetDir = cleanRelDir(path.Dir(targetDir))
		}
		return resolveRustUnderDir(targetDir, rest, true, filePathSet), true
	}

	parts := strings.SplitN(norm, "/", 2)
	normCrate := strings.ReplaceAll(parts[0], "-", "_")
	rest := ""
	if len(parts) == 2 {
		rest = parts[1]
	}

	if idx != nil {
		if crates := idx.CratesByNormName[normCrate]; len(crates) > 0 {
			var candidates []string
			for _, c := range crates {
				if hit := resolveRustUnderDir(c.SourceDir, rest, true, filePathSet); hit != "" && hit != normCurrent {
					candidates = append(candidates, hit)
				}
			}
			if len(candidates) > 0 {
				return PickDeterministicCandidate(candidates, normCurrent), true
			}
			return "", true
		}
		// Prevent external crates (std, tokio, serde, etc.) from false basename fallback when workspace index is present.
		if len(idx.CratesSortedDesc) > 0 {
			return "", true
		}
	}
	return "", false
}

func ResolveRustModDecl(modName, currentFilePath string, filePathSet map[string]bool) string {
	cleanMod := strings.TrimSpace(modName)
	if cleanMod == "" || currentFilePath == "" {
		return ""
	}
	normCurrent := cleanRelDir(currentFilePath)
	baseDir := cleanRelDir(path.Dir(normCurrent))
	if !isRustRootModuleFile(normCurrent) {
		baseDir = strings.TrimSuffix(normCurrent, ".rs")
	}
	for _, cand := range []string{
		joinRel(baseDir, cleanMod+".rs"),
		joinRel(baseDir, cleanMod+"/mod.rs"),
	} {
		if filePathSet[cand] && cand != normCurrent {
			return cand
		}
	}
	return ""
}
