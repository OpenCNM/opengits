package pipelineb

import (
	"path"
	"strings"

	"github.com/opengits/worker-sidecar/internal/rsg"
)

type pipelineExportIndex struct {
	owners   map[string][]string
	overflow map[string]map[string]bool
}

func newPipelineExportIndex(capacity int) *pipelineExportIndex {
	if capacity < 16 {
		capacity = 16
	}
	return &pipelineExportIndex{
		owners: make(map[string][]string, capacity),
	}
}

func (idx *pipelineExportIndex) record(symbol, filePath string) {
	if symbol == "" || filePath == "" {
		return
	}
	list := idx.owners[symbol]
	if set := idx.overflow[symbol]; set != nil {
		if set[filePath] {
			return
		}
		set[filePath] = true
		idx.owners[symbol] = append(list, filePath)
		return
	}
	for _, existing := range list {
		if existing == filePath {
			return
		}
	}
	list = append(list, filePath)
	idx.owners[symbol] = list
	if len(list) >= 8 {
		if idx.overflow == nil {
			idx.overflow = make(map[string]map[string]bool)
		}
		set := make(map[string]bool, len(list))
		for _, p := range list {
			set[p] = true
		}
		idx.overflow[symbol] = set
	}
}

func (idx *pipelineExportIndex) recordFiles(files []FileMap) {
	for i := range files {
		for _, e := range files[i].Exports {
			idx.record(e, files[i].Path)
		}
	}
}

// resolveFileCallEdges links AST call sites to exported symbols (including ubiquitous names like
// New/Init/Run/Handle/Parse/Render) whenever imports or package-local qualifiers disambiguate the target file.
func (idx *pipelineExportIndex) resolveFileCallEdges(callerPath string, ext *rsg.FileAstExtraction) []ASTCallEdge {
	if idx == nil || ext == nil || len(ext.CallSites) == 0 {
		return nil
	}
	localNames := make(map[string]bool, len(ext.Symbols))
	for _, sym := range ext.Symbols {
		localNames[sym.Name] = true
	}

	importAliases := make(map[string]string)
	for _, imp := range ext.Imports {
		for alias, orig := range imp.Aliases {
			if alias != "" && orig != "" && orig != "*" && alias != orig {
				importAliases[alias] = orig
			}
		}
	}

	var out []ASTCallEdge
	emitted := make(map[string]bool)
	for _, cs := range ext.CallSites {
		if cs.IsSelector {
			qual := strings.TrimSpace(cs.Qualifier)
			if qual == "" || qual == "self" || qual == "Self" || qual == "this" {
				continue
			}
		} else if localNames[cs.Name] && importAliases[cs.Name] == "" {
			continue
		}

		targetSym := cs.Name
		candidates := idx.owners[targetSym]
		if len(candidates) == 0 && !cs.IsSelector {
			if orig := importAliases[cs.Name]; orig != "" {
				targetSym = orig
				candidates = idx.owners[targetSym]
			}
		}
		if len(candidates) == 0 {
			continue
		}

		owner := idx.pickGroundedCallee(callerPath, candidates, cs, ext.Imports, localNames)
		if owner == "" || owner == callerPath {
			continue
		}
		edgeKey := owner + "\x00" + targetSym
		if emitted[edgeKey] {
			continue
		}
		emitted[edgeKey] = true
		out = append(out, ASTCallEdge{
			Caller: callerPath,
			Callee: owner,
			Symbol: targetSym,
		})
	}
	return out
}

func (idx *pipelineExportIndex) pickGroundedCallee(
	callerPath string,
	candidates []string,
	cs rsg.CallSite,
	imports []rsg.ImportRecord,
	localNames map[string]bool,
) string {
	type scoredOwner struct {
		path  string
		score int
	}
	var importMatches []scoredOwner
	bestImpScore := 0

	for _, owner := range candidates {
		if owner == callerPath {
			continue
		}
		sc := bestImportGroundScore(callerPath, owner, imports, cs.Qualifier, cs.Name)
		if sc <= 0 {
			continue
		}
		if cs.IsSelector && qualifierMatchesOwner(cs.Qualifier, owner) {
			sc += 10
		}
		importMatches = append(importMatches, scoredOwner{path: owner, score: sc})
		if sc > bestImpScore {
			bestImpScore = sc
		}
	}

	if len(importMatches) > 0 {
		var best []string
		for _, m := range importMatches {
			if m.score == bestImpScore {
				best = append(best, m.path)
			}
		}
		if len(best) == 1 {
			return best[0]
		}
		if allSameDir(best) {
			return rsg.PickDeterministicCandidate(best, callerPath)
		}
		return ""
	}

	// Same-directory fallback only runs when not shadowed by a local symbol on a selector call.
	if cs.IsSelector && localNames[cs.Name] {
		return ""
	}
	callerDir := path.Dir(strings.TrimPrefix(path.Clean(callerPath), "/"))
	var sameDir []string
	for _, owner := range candidates {
		if owner == callerPath {
			continue
		}
		if path.Dir(strings.TrimPrefix(path.Clean(owner), "/")) != callerDir {
			continue
		}
		if cs.IsSelector && !qualifierMatchesOwner(cs.Qualifier, owner) {
			continue
		}
		sameDir = append(sameDir, owner)
	}
	if len(sameDir) == 1 {
		return sameDir[0]
	}
	return ""
}

func allSameDir(paths []string) bool {
	if len(paths) <= 1 {
		return true
	}
	first := path.Dir(paths[0])
	for _, p := range paths[1:] {
		if path.Dir(p) != first {
			return false
		}
	}
	return true
}

func isPipelineCallGrounded(callerPath, ownerPath string, cs rsg.CallSite, imports []rsg.ImportRecord) bool {
	if cs.IsSelector {
		qual := strings.TrimSpace(cs.Qualifier)
		if qual == "" || qual == "self" || qual == "Self" || qual == "this" {
			return false
		}
		if bestImportGroundScore(callerPath, ownerPath, imports, qual, cs.Name) > 0 {
			return true
		}
		return path.Dir(callerPath) == path.Dir(ownerPath) && qualifierMatchesOwner(qual, ownerPath)
	}
	if path.Dir(callerPath) == path.Dir(ownerPath) {
		return true
	}
	return bestImportGroundScore(callerPath, ownerPath, imports, "", cs.Name) > 0
}

var genericPathSegments = map[string]bool{
	"src": true, "lib": true, "mod": true, "index": true, "main": true,
	"internal": true, "pkg": true, "packages": true, "crates": true, "apps": true,
	"cmd": true, "core": true, "utils": true, "common": true, "shared": true,
}

func normalizeIdentToken(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	s = strings.ReplaceAll(s, "-", "_")
	return s
}

func ownerPathTokens(ownerPath string) (stem string, dirSegs []string) {
	clean := strings.TrimPrefix(path.Clean(ownerPath), "/")
	base := path.Base(clean)
	ext := path.Ext(base)
	stem = normalizeIdentToken(strings.TrimSuffix(base, ext))
	dir := path.Dir(clean)
	if dir == "." || dir == "/" {
		return stem, nil
	}
	for _, seg := range strings.Split(dir, "/") {
		norm := normalizeIdentToken(seg)
		if norm != "" {
			dirSegs = append(dirSegs, norm)
		}
	}
	return stem, dirSegs
}

func qualifierMatchesOwner(qualifier, ownerPath string) bool {
	q := normalizeIdentToken(qualifier)
	if len(q) < 2 {
		return false
	}
	stem, dirSegs := ownerPathTokens(ownerPath)
	if stem != "" && !genericPathSegments[stem] && q == stem {
		return true
	}
	if len(dirSegs) > 0 {
		parent := dirSegs[len(dirSegs)-1]
		if !genericPathSegments[parent] && q == parent {
			return true
		}
	}
	return false
}

func importGroundsOwner(callerPath, ownerPath string, imports []rsg.ImportRecord, qualifier, symbolName string) bool {
	return bestImportGroundScore(callerPath, ownerPath, imports, qualifier, symbolName) > 0
}

func bestImportGroundScore(callerPath, ownerPath string, imports []rsg.ImportRecord, qualifier, symbolName string) int {
	if len(imports) == 0 {
		return 0
	}
	ownerClean := strings.TrimPrefix(path.Clean(ownerPath), "/")
	ownerNoExt := strings.TrimSuffix(ownerClean, path.Ext(ownerClean))
	ownerDir := path.Dir(ownerClean)
	if ownerDir == "." {
		ownerDir = ""
	}
	ownerStem, ownerDirs := ownerPathTokens(ownerClean)
	ownerSpecificTokens := make(map[string]bool, len(ownerDirs)+1)
	if ownerStem != "" && !genericPathSegments[ownerStem] {
		ownerSpecificTokens[ownerStem] = true
	}
	for _, d := range ownerDirs {
		if !genericPathSegments[d] {
			ownerSpecificTokens[d] = true
		}
	}
	// Preserve immediate parent dir (e.g. "pkg/calc.go" -> "pkg") when it is the only directory.
	if len(ownerDirs) > 0 {
		ownerSpecificTokens[ownerDirs[len(ownerDirs)-1]] = true
	}

	callerDir := path.Dir(strings.TrimPrefix(path.Clean(callerPath), "/"))
	normQual := normalizeIdentToken(qualifier)
	normSym := normalizeIdentToken(symbolName)

	bestScore := 0
	for _, imp := range imports {
		mod := strings.TrimSpace(imp.Module)
		if mod == "" {
			continue
		}
		if strings.HasPrefix(mod, "std::") || strings.HasPrefix(mod, "core::") || strings.HasPrefix(mod, "alloc::") {
			continue
		}

		modMatchesScore := 0
		if strings.HasPrefix(mod, "./") || strings.HasPrefix(mod, "../") {
			resolved := strings.TrimPrefix(path.Clean(path.Join(callerDir, mod)), "/")
			switch {
			case ownerClean == resolved || ownerNoExt == resolved:
				modMatchesScore = 1000
			case strings.HasPrefix(ownerClean, resolved+"/index.") ||
				ownerClean == resolved+"/__init__.py" ||
				ownerClean == resolved+"/mod.rs":
				modMatchesScore = 950
			case strings.HasPrefix(ownerClean, resolved+"/"):
				modMatchesScore = 500
			}
		}

		// Split module path across '/', '::', and '.' to cover Go, Rust, Python, JS/TS, Java.
		modParts := strings.FieldsFunc(mod, func(r rune) bool {
			return r == '/' || r == ':' || r == '.'
		})

		if modMatchesScore == 0 {
			matchedTokens := 0
			for _, part := range modParts {
				np := normalizeIdentToken(part)
				if np == "" || np == "crate" || np == "super" || np == "self" {
					continue
				}
				if ownerSpecificTokens[np] {
					matchedTokens++
				}
			}
			if matchedTokens > 0 {
				modMatchesScore = matchedTokens * 100
				modSlash := strings.TrimPrefix(strings.ReplaceAll(strings.TrimSuffix(mod, "*"), "::", "/"), "@/")
				modSlash = strings.Trim(strings.TrimPrefix(modSlash, "~/"), "/")
				hasNestedMod := strings.Contains(modSlash, "/")
				if ownerNoExt != "" && modSlash != "" && (modSlash == ownerNoExt || strings.HasSuffix(modSlash, "/"+ownerNoExt) || (hasNestedMod && strings.HasSuffix(ownerNoExt, "/"+modSlash))) {
					modMatchesScore += 450
				} else if ownerDir != "" && modSlash != "" && (modSlash == ownerDir || strings.HasSuffix(modSlash, "/"+ownerDir) || (hasNestedMod && strings.HasSuffix(ownerDir, "/"+modSlash))) {
					modMatchesScore += 400
				}
			}
		}
		if modMatchesScore == 0 {
			continue
		}

		bindingMatched := false
		// For selector calls, verify the qualifier aligns with the imported module/alias/binding.
		if normQual != "" {
			if len(modParts) > 0 && normalizeIdentToken(modParts[len(modParts)-1]) == normQual {
				bindingMatched = true
			}
			if !bindingMatched {
				for _, b := range imp.Bindings {
					if normalizeIdentToken(b) == normQual {
						bindingMatched = true
						break
					}
				}
			}
			if !bindingMatched {
				for alias := range imp.Aliases {
					if normalizeIdentToken(alias) == normQual {
						bindingMatched = true
						break
					}
				}
			}
			if !bindingMatched && qualifierMatchesOwner(qualifier, ownerClean) {
				bindingMatched = true
			}
		} else {
			// For bare calls, match explicit binding/alias or wildcard/dot import from the matched module.
			if imp.Dot || len(imp.Bindings) == 0 {
				bindingMatched = true
			}
			if !bindingMatched {
				for _, b := range imp.Bindings {
					if b == "*" || normalizeIdentToken(b) == normSym {
						bindingMatched = true
						break
					}
				}
			}
			if !bindingMatched {
				for alias, orig := range imp.Aliases {
					if normalizeIdentToken(alias) == normSym || normalizeIdentToken(orig) == normSym {
						bindingMatched = true
						break
					}
				}
			}
		}

		if bindingMatched && modMatchesScore > bestScore {
			bestScore = modMatchesScore
		}
	}
	return bestScore
}
