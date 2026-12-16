package transcription

import (
	"context"
	"log"
	"path"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/opengits/worker-sidecar/internal/atlas"
	"github.com/opengits/worker-sidecar/internal/chapter"
	"github.com/opengits/worker-sidecar/internal/cluster"
	"github.com/opengits/worker-sidecar/internal/cognitive"
	"github.com/opengits/worker-sidecar/internal/cognitive/pipelineb"
	"github.com/opengits/worker-sidecar/internal/ingest"
	"github.com/opengits/worker-sidecar/internal/mdpat"
	"github.com/opengits/worker-sidecar/internal/platform/contracts"
)

const atlasConvergeTimeout = 15 * time.Second

type chapterDirSlice struct {
	label        string
	summary      string
	files        []string
	capabilities []string
}

// BuildAtlasNodesFromEdition projects an edition's settled chapters and LLM-authored ModuleSnapshots
// into objective L2_VERIFIED RepoAtlasNode updates with zero extra LLM calls and zero template fabrication.
//
// Invariants:
//   - Responsibility text comes strictly from LLM-authored ModuleSnapshot.Summary (fallback ThesisRole).
//   - Multi-chapter flat directories (e.g. redis/src) emit only SubGroups and leave directory-level
//     Responsibility empty so existing L1/L3 directory overviews are never overwritten by fabricated templates.
//   - Capabilities contain only backticked real code identifiers (never raw filename stems).
func BuildAtlasNodesFromEdition(
	owner, repo, gitSha, edition string,
	docs []BookAuditDoc,
	snapshotsByPath map[string]*cluster.ModuleSnapshot,
	dirHashes map[string]string,
) []atlas.Node {
	normOwner, normRepo := atlas.NormalizeOwnerRepo(owner, repo)
	if normOwner == "" || normRepo == "" || atlas.IsWebDocOwner(normOwner) || len(docs) == 0 {
		return nil
	}
	pat := ingest.DefaultPatterns()
	edTag := strings.TrimSpace(edition)
	if edTag == "" {
		edTag = "default"
	}

	byDir := make(map[string][]chapterDirSlice)
	for _, doc := range docs {
		snap := snapshotsByPath[doc.Path]
		if snap == nil || len(snap.Files) == 0 {
			continue
		}
		summary := strings.TrimSpace(snap.Summary)
		if summary == "" {
			summary = strings.TrimSpace(snap.ThesisRole)
		}
		label := cleanChapterLabelForAtlas(doc.Title)
		if label == "" && summary == "" {
			continue
		}
		caps := extractBacktickCapabilities(doc.Title, summary, doc.Content)

		dirFiles := make(map[string][]string)
		for _, raw := range snap.Files {
			f := atlas.NormalizeFilePath(raw)
			if f == "" || cognitive.IsTestFilePath(f) {
				continue
			}
			if pat != nil && (pat.IsNonContentFile(f) || pat.IsDocFile(f) || pat.IsConfigFile(f)) {
				continue
			}
			dp := atlas.ParentDirPath(f)
			dirFiles[dp] = append(dirFiles[dp], f)
		}

		for dp, files := range dirFiles {
			sort.Strings(files)
			byDir[dp] = append(byDir[dp], chapterDirSlice{
				label:        label,
				summary:      atlas.TruncateRunes(collapseWhitespace(summary), contracts.AtlasMaxResponsibilityRunes),
				files:        files,
				capabilities: caps,
			})
		}
	}

	if len(byDir) == 0 {
		return nil
	}

	dirPaths := make([]string, 0, len(byDir))
	for dp := range byDir {
		dirPaths = append(dirPaths, dp)
	}
	sort.Strings(dirPaths)

	nodes := make([]atlas.Node, 0, len(dirPaths))
	for _, dp := range dirPaths {
		slices := byDir[dp]
		var entryFiles []string
		var caps []string
		subGroups := make([]atlas.SubGroup, 0, len(slices))

		for _, sl := range slices {
			entryFiles = append(entryFiles, sl.files...)
			caps = append(caps, sl.capabilities...)
			sgLabel := sl.label
			if sgLabel == "" {
				sgLabel = path.Base(sl.files[0])
			}
			// Record subgroup for flat multi-chapter directories or any multi-file cluster.
			if len(slices) > 1 || len(sl.files) >= 2 {
				subGroups = append(subGroups, atlas.SubGroup{
					Label:          sgLabel,
					Responsibility: sl.summary,
					Files:          sl.files,
					Confidence:     atlas.ConfidenceVerified,
				})
			}
		}

		// Single-chapter directory takes the LLM-authored ModuleSnapshot.Summary directly;
		// multi-chapter flat directories leave Responsibility empty so L1/L3 directory overviews stay intact.
		responsibility := ""
		if len(slices) == 1 {
			responsibility = slices[0].summary
		}

		nodes = append(nodes, atlas.Node{
			Owner:          normOwner,
			Repo:           normRepo,
			DirPath:        dp,
			ParentPath:     atlas.ParentDirPath(dp),
			Responsibility: responsibility,
			Capabilities:   caps,
			EntryFiles:     entryFiles,
			SubGroups:      atlas.MergeSubGroups(nil, subGroups),
			DirStructHash:  dirHashes[dp],
			VerifiedSha:    gitSha,
			Confidence:     atlas.ConfidenceVerified,
			SourceEditions: []string{edTag},
		})
	}
	return nodes
}

func convergeRepoAtlasFromEdition(
	ctx context.Context,
	cfg Config,
	deps BodyDeps,
	store BookAuditStore,
	prep *PrepareResult,
) {
	if deps.AtlasStore == nil || prep == nil {
		return
	}
	owner := strings.TrimSpace(prep.Doc.Repository.Owner)
	repo := strings.TrimSpace(prep.Doc.Repository.Repo)
	if owner == "" || repo == "" || atlas.IsWebDocOwner(owner) {
		return
	}

	// Run on an independent deadline detached from the book-audit context so an expiring audit
	// never silently drops final L2 atlas convergence.
	convCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), atlasConvergeTimeout)
	defer cancel()

	docs, err := store.ListProcessedChapters(convCtx, bookAuditScopeOf(prep))
	if err != nil || len(docs) == 0 {
		return
	}

	var snapshots []cluster.ModuleSnapshot
	if prep.Doc.RepoProfile != nil {
		snapshots = chapter.ParseModuleSnapshots(prep.Doc.RepoProfile["codeClusters"])
	}
	snapshotsByPath := make(map[string]*cluster.ModuleSnapshot, len(docs))
	for _, doc := range docs {
		if resolved := chapter.ResolveModuleSnapshotFromList(snapshots, doc.Path, doc.Title); resolved != nil {
			snapshotsByPath[doc.Path] = resolved
		}
	}

	sha := ""
	if prep.Doc.Repository.GitSha != nil {
		sha = strings.TrimSpace(*prep.Doc.Repository.GitSha)
	}
	dirHashes := loadCachedDirStructHashes(cfg, owner, repo, sha)

	edition := ""
	if prep.Doc.RepoProfile != nil {
		if ed, ok := prep.Doc.RepoProfile["edition"].(string); ok {
			edition = ed
		}
	}

	updates := BuildAtlasNodesFromEdition(owner, repo, sha, edition, docs, snapshotsByPath, dirHashes)
	if len(updates) == 0 {
		return
	}
	if err := deps.AtlasStore.MergeAndUpsertNodes(convCtx, owner, repo, updates); err != nil {
		log.Printf("[atlas-feedback] converge failed for %s/%s: %v", owner, repo, err)
		return
	}
	if deps.OnAtlasUpdated != nil {
		deps.OnAtlasUpdated(owner, repo)
	}
	log.Printf("[atlas-feedback] converged %d L2 directory nodes for %s/%s", len(updates), owner, repo)
}

func loadCachedDirStructHashes(cfg Config, owner, repo, sha string) map[string]string {
	if sha == "" {
		return nil
	}
	cacheDir := strings.TrimSpace(cfg.TreeMapCacheDir)
	if cacheDir == "" {
		return nil
	}
	cached, err := pipelineb.LoadTreeMap(cacheDir, owner, repo, sha)
	if err != nil || cached == nil || cached.Tree == nil {
		return nil
	}
	return pipelineb.CollectDirStructHashes(cached.Tree)
}

func cleanChapterLabelForAtlas(raw string) string {
	s := strings.TrimSpace(raw)
	if m := mdpat.ChapterPrefixRe.FindStringSubmatch(s); len(m) >= 4 && strings.TrimSpace(m[3]) != "" {
		s = strings.TrimSpace(m[3])
	} else {
		// Also strip Chinese numeral chapter prefixes such as "第三章：..." cleanly.
		s = stripChineseNumeralChapterPrefix(s)
	}
	// If the title uses "rhetorical hook：concrete mechanism", keep the right side when substantive.
	for _, sep := range []string{"：", ":"} {
		if idx := strings.Index(s, sep); idx > 0 {
			right := strings.TrimSpace(s[idx+len(sep):])
			if len([]rune(right)) >= 6 {
				s = right
				break
			}
		}
	}
	return atlas.TruncateRunes(strings.TrimSpace(s), contracts.AtlasMaxSubGroupLabelRunes)
}

func stripChineseNumeralChapterPrefix(s string) string {
	if !strings.HasPrefix(s, "第") {
		return s
	}
	rest := strings.TrimSpace(strings.TrimPrefix(s, "第"))
	const zhDigits = "零一二三四五六七八九十百千两0123456789"
	runes := []rune(rest)
	i := 0
	for i < len(runes) && strings.ContainsRune(zhDigits, runes[i]) {
		i++
	}
	if i == 0 || i >= len(runes) || runes[i] != '章' {
		return s
	}
	after := strings.TrimLeft(string(runes[i+1:]), "：: \t-—–、.")
	if after == "" {
		return s
	}
	return after
}

func extractBacktickCapabilities(title, summary, content string) []string {
	seen := make(map[string]struct{})
	out := make([]string, 0, contracts.AtlasMaxCapabilities)
	add := func(tok string) {
		t := strings.TrimSpace(tok)
		if t == "" || len(out) >= contracts.AtlasMaxCapabilities {
			return
		}
		k := strings.ToLower(t)
		if _, dup := seen[k]; dup {
			return
		}
		seen[k] = struct{}{}
		out = append(out, t)
	}

	for _, src := range []string{title, summary} {
		for _, ident := range extractBacktickIdent(src, 4) {
			add(ident)
		}
	}
	headingCount := 0
	for _, line := range strings.Split(content, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "## ") {
			headingCount++
			for _, ident := range extractBacktickIdent(line, 2) {
				add(ident)
			}
			if headingCount >= 4 || len(out) >= contracts.AtlasMaxCapabilities {
				break
			}
		}
	}
	return out
}

func extractBacktickIdent(s string, maxCount int) []string {
	var out []string
	for idx := 0; idx < len(s) && len(out) < maxCount; {
		open := strings.IndexByte(s[idx:], '`')
		if open < 0 {
			break
		}
		start := idx + open + 1
		closeIdx := strings.IndexByte(s[start:], '`')
		if closeIdx < 0 {
			break
		}
		cand := s[start : start+closeIdx]
		idx = start + closeIdx + 1
		if isSimpleCodeIdent(cand) {
			out = append(out, cand)
		}
	}
	return out
}

func isSimpleCodeIdent(s string) bool {
	if len(s) < 3 || len(s) > 32 {
		return false
	}
	for i, r := range s {
		if i == 0 {
			if !(r == '_' || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z')) {
				return false
			}
		} else {
			if !(r == '_' || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || unicode.IsDigit(r)) {
				return false
			}
		}
	}
	return true
}

func collapseWhitespace(s string) string {
	return strings.Join(strings.Fields(s), " ")
}
