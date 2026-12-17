package atlas

import (
	"encoding/hex"
	"encoding/json"
	"hash/fnv"
	"path"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/opengits/worker-sidecar/internal/platform/contracts"
)

const (
	ConfidenceStatic   int32 = contracts.AtlasConfidenceStatic
	ConfidenceScout    int32 = contracts.AtlasConfidenceScout
	ConfidenceVerified int32 = contracts.AtlasConfidenceVerified
	ConfidenceCurated  int32 = contracts.AtlasConfidenceCurated

	// Physical file-set identity thresholds for merging flat-directory subgroups across editions.
	// Overlap coefficient >= 0.5 catches subset expansion (e.g. [dict.c, dict.h] -> [+kvstore.c]);
	// Jaccard >= 0.35 catches partial lateral overlap while rejecting disjoint subsystems.
	subGroupOverlapCoeffFloor = 0.5
	subGroupJaccardFloor      = 0.35
)

// SubGroup represents an objective functional cluster inside a flat or large directory (e.g. redis/src).
// Cross-edition identity is anchored on exact physical file-set overlap rather than wording.
type SubGroup struct {
	Key            string   `json:"key"`
	Label          string   `json:"label"`
	Responsibility string   `json:"responsibility"`
	Files          []string `json:"files"`
	Confidence     int32    `json:"confidence"`
	Editions       []string `json:"editions,omitempty"`
	// Transient in-memory signal: true when Label/Responsibility were freshly synthesized
	// with existing atlas context in a single-pass audit convergence (never persisted to JSON).
	Synthesized bool `json:"-"`
}

// Node represents a single persisted repository directory responsibility card.
// Structural freshness is derived on demand by comparing DirStructHash against the canonical tree hash
// (Zero-Materialization: no persisted stale flag or derivable fileCount/LOC counters).
type Node struct {
	ID             string     `json:"id,omitempty"`
	Owner          string     `json:"owner"`
	Repo           string     `json:"repo"`
	DirPath        string     `json:"dirPath"`
	ParentPath     string     `json:"parentPath"`
	Responsibility string     `json:"responsibility"`
	Capabilities   []string   `json:"capabilities"`
	EntryFiles     []string   `json:"entryFiles"`
	SubGroups      []SubGroup `json:"subGroups"`
	DirStructHash  string     `json:"dirStructHash"`
	VerifiedSha    string     `json:"verifiedSha"`
	Confidence     int32      `json:"confidence"`
	PrevConfidence int32      `json:"prevConfidence"`
	SourceEditions []string   `json:"sourceEditions"`
	UpdatedAt      time.Time  `json:"updatedAt,omitempty"`
}

// ObservedFileCount derives the unique number of physical files verified or observed across
// EntryFiles and SubGroups in microseconds (Zero-Materialization: never persisted as a column).
func (n Node) ObservedFileCount() int {
	seen := make(map[string]struct{}, len(n.EntryFiles)+len(n.SubGroups)*4)
	for _, raw := range n.EntryFiles {
		if f := NormalizeFilePath(raw); f != "" {
			seen[f] = struct{}{}
		}
	}
	for _, sg := range n.SubGroups {
		for _, raw := range sg.Files {
			if f := NormalizeFilePath(raw); f != "" {
				seen[f] = struct{}{}
			}
		}
	}
	return len(seen)
}

// CuratePatch represents an Admin-initiated L3 curation edit or lock/unlock toggle.
type CuratePatch struct {
	ID             string      `json:"id"`
	Responsibility *string     `json:"responsibility,omitempty"`
	Capabilities   *[]string   `json:"capabilities,omitempty"`
	EntryFiles     *[]string   `json:"entryFiles,omitempty"`
	SubGroups      *[]SubGroup `json:"subGroups,omitempty"`
	LockCurated    *bool       `json:"lockCurated,omitempty"`
}

func NormalizeOwnerRepo(owner, repo string) (string, string) {
	return strings.ToLower(strings.TrimSpace(owner)), strings.ToLower(strings.TrimSpace(repo))
}

func IsWebDocOwner(owner string) bool {
	return strings.EqualFold(strings.TrimSpace(owner), contracts.WebDocOwner)
}

func NormalizeDirPath(raw string) string {
	s := strings.TrimSpace(strings.ReplaceAll(raw, "\\", "/"))
	s = strings.Trim(s, "/")
	if s == "" || s == "." {
		return ""
	}
	cleaned := path.Clean(s)
	if cleaned == "." || cleaned == "/" {
		return ""
	}
	return cleaned
}

func NormalizeFilePath(raw string) string {
	s := strings.TrimSpace(strings.ReplaceAll(raw, "\\", "/"))
	s = strings.TrimPrefix(s, "./")
	s = strings.TrimPrefix(s, "/")
	if s == "" || s == "." {
		return ""
	}
	return path.Clean(s)
}

func ParentDirPath(dirPath string) string {
	norm := NormalizeDirPath(dirPath)
	if norm == "" {
		return ""
	}
	p := path.Dir(norm)
	if p == "." || p == "/" {
		return ""
	}
	return p
}

// IsFresh reports whether a persisted card matches the canonical directory structural hash.
// Fail-closed: empty hashes never count as fresh.
func IsFresh(n Node, currentStructHash string) bool {
	cur := strings.TrimSpace(currentStructHash)
	if cur == "" || strings.TrimSpace(n.DirStructHash) == "" {
		return false
	}
	return n.DirStructHash == cur
}

// ComputeDirStructHash computes a pure, microsecond in-memory structural fingerprint over a directory's
// direct production file paths and direct child directory names.
// Excluding Exports and file bytes guarantees identical hashes across full-AST archives and sampled trees,
// and prevents edits in deep subdirectories or function bodies from cascade-invalidating ancestor cards.
func ComputeDirStructHash(directFilePaths []string, directChildNames []string) string {
	h := fnv.New64a()

	files := make([]string, 0, len(directFilePaths))
	for _, raw := range directFilePaths {
		if p := NormalizeFilePath(raw); p != "" {
			files = append(files, p)
		}
	}
	sort.Strings(files)
	files = dedupExactSorted(files)
	for _, f := range files {
		_, _ = h.Write([]byte("f:"))
		_, _ = h.Write([]byte(f))
		_, _ = h.Write([]byte{'\n'})
	}

	children := make([]string, 0, len(directChildNames))
	for _, raw := range directChildNames {
		if c := strings.TrimSpace(raw); c != "" {
			children = append(children, c)
		}
	}
	sort.Strings(children)
	children = dedupExactSorted(children)
	for _, c := range children {
		_, _ = h.Write([]byte("d:"))
		_, _ = h.Write([]byte(c))
		_, _ = h.Write([]byte{'\n'})
	}

	var sum [8]byte
	return hex.EncodeToString(h.Sum(sum[:0]))
}

// MergeNode merges an incoming automated observation onto an existing persisted node.
// Invariants:
//   - Existing L3_CURATED semantic content is NEVER truncated or overwritten by automated L0/L1/L2 writes.
//   - Confidence is monotonically non-decreasing; VerifiedSha only advances when incoming confidence >= existing.
//   - Same-confidence updates stay stable unless the directory structural hash actually drifted.
//   - SubGroups are merged over full sorted physical file sets before storage capping.
func MergeNode(existing *Node, incoming Node) Node {
	in := sanitizeIncomingNode(incoming)
	if existing == nil {
		return in
	}

	out := *existing
	if out.Owner == "" {
		out.Owner = in.Owner
	}
	if out.Repo == "" {
		out.Repo = in.Repo
	}
	if out.DirPath == "" {
		out.DirPath = in.DirPath
	}
	prevSourceEditions := append([]string(nil), existing.SourceEditions...)
	out.ParentPath = ParentDirPath(out.DirPath)
	out.SourceEditions = mergeTagListPreservingExisting(out.SourceEditions, in.SourceEditions, contracts.AtlasMaxSourceEditions)

	// L3_CURATED locks semantic fields verbatim (zero truncation) while still keeping physical hash current.
	if out.Confidence >= ConfidenceCurated && in.Confidence < ConfidenceCurated {
		if in.DirStructHash != "" {
			out.DirStructHash = in.DirStructHash
		}
		return out
	}

	hashDrifted := out.DirStructHash != "" && in.DirStructHash != "" && out.DirStructHash != in.DirStructHash
	if in.DirStructHash != "" {
		out.DirStructHash = in.DirStructHash
	}
	if in.VerifiedSha != "" && in.Confidence >= out.Confidence {
		out.VerifiedSha = in.VerifiedSha
	}

	prevConf := out.Confidence
	if in.Confidence > out.Confidence {
		out.Confidence = in.Confidence
	}

	// Replace responsibility only on strict confidence upgrade, empty slot, or structural hash drift at >= confidence.
	if in.Responsibility != "" {
		if in.Confidence > prevConf || strings.TrimSpace(out.Responsibility) == "" || (in.Confidence == prevConf && hashDrifted) {
			out.Responsibility = in.Responsibility
		}
	}

	out.Capabilities = mergeTagListPreservingExisting(out.Capabilities, in.Capabilities, contracts.AtlasMaxCapabilities)
	out.EntryFiles = mergeFileListExact(out.EntryFiles, in.EntryFiles, contracts.AtlasMaxEntryFiles)
	// Backfill legacy single-edition subgroups written before SubGroup.Editions existed so corroboration stays accurate.
	existingGroups := out.SubGroups
	if len(prevSourceEditions) == 1 && len(existingGroups) > 0 {
		existingGroups = append([]SubGroup(nil), existingGroups...)
		for i := range existingGroups {
			if len(existingGroups[i].Editions) == 0 && existingGroups[i].Confidence >= ConfidenceVerified {
				existingGroups[i].Editions = []string{prevSourceEditions[0]}
			}
		}
	}
	out.SubGroups = MergeSubGroups(existingGroups, in.SubGroups)
	return out
}

// MergeSubGroups merges functional subgroups using exact physical file-set overlap as identity anchor.
// Full sorted file sets are compared before storage capping so large clusters entering in different
// orders always collapse into one subgroup.
func MergeSubGroups(existing, incoming []SubGroup) []SubGroup {
	type workGroup struct {
		sg        SubGroup
		fullFiles []string
	}

	work := make([]workGroup, 0, len(existing)+len(incoming))
	for _, raw := range existing {
		files := normalizeFileSetExact(raw.Files)
		if len(files) == 0 {
			continue
		}
		sg := raw
		sg.Files = files
		if sg.Key == "" {
			sg.Key = deriveSubGroupKey(files)
		}
		work = append(work, workGroup{sg: sg, fullFiles: files})
	}

	for _, raw := range incoming {
		inc, fullFiles, ok := sanitizeIncomingSubGroup(raw)
		if !ok {
			continue
		}
		bestIdx := -1
		bestScore := 0.0
		for i := range work {
			if score, matched := subGroupFileOverlap(work[i].fullFiles, fullFiles); matched && score > bestScore {
				bestScore = score
				bestIdx = i
			}
		}
		if bestIdx < 0 {
			work = append(work, workGroup{sg: inc, fullFiles: fullFiles})
			continue
		}

		cur := work[bestIdx]
		prevFileCount := len(cur.fullFiles)
		unionFull := mergeFileSetExactFull(cur.fullFiles, fullFiles)
		cur.fullFiles = unionFull
		cur.sg.Files = unionFull
		cur.sg.Editions = mergeTagListPreservingExisting(cur.sg.Editions, inc.Editions, contracts.AtlasMaxSourceEditions)
		if cur.sg.Key == "" {
			cur.sg.Key = deriveSubGroupKey(unionFull)
		}
		// Preserve L3 curated subgroup wording verbatim. For automated subgroups at equal confidence,
		// upgrade wording on empty slot, single-pass synthesized convergence, or strictly broader file coverage.
		if cur.sg.Confidence < ConfidenceCurated {
			shouldUpgrade := inc.Confidence > cur.sg.Confidence ||
				(inc.Confidence == cur.sg.Confidence && inc.Responsibility != "" && (strings.TrimSpace(cur.sg.Responsibility) == "" ||
					inc.Synthesized ||
					(!cur.sg.Synthesized && len(fullFiles) > prevFileCount)))
			if shouldUpgrade {
				if inc.Label != "" {
					cur.sg.Label = inc.Label
				}
				if inc.Responsibility != "" {
					cur.sg.Responsibility = inc.Responsibility
				}
				cur.sg.Confidence = inc.Confidence
				cur.sg.Synthesized = cur.sg.Synthesized || inc.Synthesized
			}
		}
		work[bestIdx] = cur
	}

	sort.Slice(work, func(i, j int) bool {
		if work[i].sg.Confidence != work[j].sg.Confidence {
			return work[i].sg.Confidence > work[j].sg.Confidence
		}
		if len(work[i].fullFiles) != len(work[j].fullFiles) {
			return len(work[i].fullFiles) > len(work[j].fullFiles)
		}
		return work[i].sg.Key < work[j].sg.Key
	})

	limit := contracts.AtlasMaxSubGroups
	if len(work) > limit {
		work = work[:limit]
	}

	out := make([]SubGroup, 0, len(work))
	for _, w := range work {
		files := w.fullFiles
		// Preserve L3 subgroup files verbatim; cap automated subgroups after full-set sorting and merge.
		if w.sg.Confidence < ConfidenceCurated && len(files) > contracts.AtlasMaxSubGroupFiles {
			files = files[:contracts.AtlasMaxSubGroupFiles]
		}
		w.sg.Files = files
		out = append(out, w.sg)
	}
	return out
}

func isHeaderLikeFile(p string) bool {
	lower := strings.ToLower(p)
	if strings.HasSuffix(lower, ".d.ts") {
		return true
	}
	switch strings.ToLower(path.Ext(lower)) {
	case ".h", ".hh", ".hpp", ".hxx", ".h++", ".inl":
		return true
	default:
		return false
	}
}

func filterImplFiles(files []string) []string {
	out := make([]string, 0, len(files))
	for _, f := range files {
		if !isHeaderLikeFile(f) {
			out = append(out, f)
		}
	}
	return out
}

func subGroupFileOverlap(a, b []string) (float64, bool) {
	if len(a) == 0 || len(b) == 0 {
		return 0, false
	}
	// Shared companion headers (e.g. C *.h files included across unrelated modules) must not hijack
	// subgroup identity: when both clusters carry implementation files, compare implementation files only.
	implA, implB := filterImplFiles(a), filterImplFiles(b)
	cmpA, cmpB := a, b
	if len(implA) > 0 && len(implB) > 0 {
		cmpA, cmpB = implA, implB
	}
	setA := make(map[string]struct{}, len(cmpA))
	for _, f := range cmpA {
		setA[f] = struct{}{}
	}
	inter := 0
	for _, f := range cmpB {
		if _, ok := setA[f]; ok {
			inter++
		}
	}
	if inter == 0 {
		return 0, false
	}
	minLen := len(cmpA)
	if len(cmpB) < minLen {
		minLen = len(cmpB)
	}
	unionLen := len(cmpA) + len(cmpB) - inter
	overlapCoeff := float64(inter) / float64(minLen)
	jaccard := float64(inter) / float64(unionLen)
	if overlapCoeff >= subGroupOverlapCoeffFloor || jaccard >= subGroupJaccardFloor {
		return jaccard, true
	}
	return 0, false
}

func deriveSubGroupKey(sortedFiles []string) string {
	if len(sortedFiles) == 0 {
		return ""
	}
	anchor := sortedFiles[0]
	for _, f := range sortedFiles {
		if !isHeaderLikeFile(f) {
			anchor = f
			break
		}
	}
	base := path.Base(anchor)
	ext := path.Ext(base)
	stem := strings.ToLower(strings.TrimSpace(strings.TrimSuffix(base, ext)))
	if stem == "" {
		h := fnv.New64a()
		_, _ = h.Write([]byte(anchor))
		var b [8]byte
		return "grp_" + hex.EncodeToString(h.Sum(b[:0]))[:8]
	}
	return stem
}

func sanitizeIncomingNode(n Node) Node {
	n.Owner, n.Repo = NormalizeOwnerRepo(n.Owner, n.Repo)
	n.DirPath = NormalizeDirPath(n.DirPath)
	n.ParentPath = ParentDirPath(n.DirPath)
	n.Responsibility = TruncateRunes(strings.TrimSpace(n.Responsibility), contracts.AtlasMaxResponsibilityRunes)
	n.Capabilities = normalizeTagList(n.Capabilities, contracts.AtlasMaxCapabilities)
	n.EntryFiles = mergeFileListExact(nil, n.EntryFiles, contracts.AtlasMaxEntryFiles)
	n.SourceEditions = normalizeTagList(n.SourceEditions, contracts.AtlasMaxSourceEditions)
	n.DirStructHash = strings.TrimSpace(n.DirStructHash)
	n.VerifiedSha = strings.ToLower(strings.TrimSpace(n.VerifiedSha))
	n.Confidence = clampConfidence(n.Confidence)
	n.PrevConfidence = clampConfidence(n.PrevConfidence)
	n.SubGroups = MergeSubGroups(nil, n.SubGroups)
	return n
}

func sanitizeIncomingSubGroup(sg SubGroup) (SubGroup, []string, bool) {
	fullFiles := normalizeFileSetExact(sg.Files)
	if len(fullFiles) == 0 {
		return SubGroup{}, nil, false
	}
	key := strings.ToLower(strings.TrimSpace(sg.Key))
	if key == "" {
		key = deriveSubGroupKey(fullFiles)
	}
	label := TruncateRunes(strings.TrimSpace(sg.Label), contracts.AtlasMaxSubGroupLabelRunes)
	if label == "" {
		label = key
	}
	resp := TruncateRunes(strings.TrimSpace(sg.Responsibility), contracts.AtlasMaxResponsibilityRunes)
	return SubGroup{
		Key:            key,
		Label:          label,
		Responsibility: resp,
		Files:          fullFiles,
		Confidence:     clampConfidence(sg.Confidence),
		Editions:       normalizeTagList(sg.Editions, contracts.AtlasMaxSourceEditions),
		Synthesized:    sg.Synthesized,
	}, fullFiles, true
}

func clampConfidence(c int32) int32 {
	if c < ConfidenceStatic {
		return ConfidenceStatic
	}
	if c > ConfidenceCurated {
		return ConfidenceCurated
	}
	return c
}

// normalizeFileSetExact preserves exact case for case-sensitive filesystems and sorts deterministically.
func normalizeFileSetExact(items []string) []string {
	out := make([]string, 0, len(items))
	for _, raw := range items {
		if norm := NormalizeFilePath(raw); norm != "" {
			out = append(out, norm)
		}
	}
	sort.Strings(out)
	return dedupExactSorted(out)
}

func mergeFileSetExactFull(a, b []string) []string {
	combined := make([]string, 0, len(a)+len(b))
	combined = append(combined, a...)
	combined = append(combined, b...)
	return normalizeFileSetExact(combined)
}

func mergeFileListExact(existing, incoming []string, limit int) []string {
	seen := make(map[string]struct{}, len(existing)+len(incoming))
	out := make([]string, 0, len(existing)+len(incoming))
	add := func(raw string, enforceCap bool) {
		norm := NormalizeFilePath(raw)
		if norm == "" {
			return
		}
		if _, dup := seen[norm]; dup {
			return
		}
		if enforceCap && limit > 0 && len(out) >= limit {
			return
		}
		seen[norm] = struct{}{}
		out = append(out, norm)
	}
	for _, f := range existing {
		add(f, false)
	}
	for _, f := range incoming {
		add(f, true)
	}
	return out
}

func normalizeTagList(items []string, limit int) []string {
	seen := make(map[string]struct{}, len(items))
	out := make([]string, 0, len(items))
	for _, raw := range items {
		t := strings.TrimSpace(raw)
		if t == "" {
			continue
		}
		k := strings.ToLower(t)
		if _, dup := seen[k]; dup {
			continue
		}
		seen[k] = struct{}{}
		out = append(out, t)
		if limit > 0 && len(out) >= limit {
			break
		}
	}
	return out
}

func mergeTagListPreservingExisting(existing, incoming []string, limit int) []string {
	seen := make(map[string]struct{}, len(existing)+len(incoming))
	out := make([]string, 0, len(existing)+len(incoming))
	add := func(raw string, enforceCap bool) {
		t := strings.TrimSpace(raw)
		if t == "" {
			return
		}
		k := strings.ToLower(t)
		if _, dup := seen[k]; dup {
			return
		}
		if enforceCap && limit > 0 && len(out) >= limit {
			return
		}
		seen[k] = struct{}{}
		out = append(out, t)
	}
	for _, t := range existing {
		add(t, false)
	}
	for _, t := range incoming {
		add(t, true)
	}
	return out
}

func dedupExactSorted(sorted []string) []string {
	if len(sorted) <= 1 {
		return sorted
	}
	out := sorted[:1]
	for _, s := range sorted[1:] {
		if s != out[len(out)-1] {
			out = append(out, s)
		}
	}
	return out
}

func TruncateRunes(s string, maxRunes int) string {
	if maxRunes <= 0 || utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	runes := []rune(s)
	return strings.TrimSpace(string(runes[:maxRunes]))
}

func ParseSubGroupsJSON(raw []byte) []SubGroup {
	if len(raw) == 0 {
		return nil
	}
	var out []SubGroup
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil
	}
	return out
}

func MarshalSubGroupsJSON(groups []SubGroup) []byte {
	if len(groups) == 0 {
		return []byte("[]")
	}
	b, err := json.Marshal(groups)
	if err != nil {
		return []byte("[]")
	}
	return b
}
