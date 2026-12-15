package transcription

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/opengits/worker-sidecar/internal/cognitive"
	"github.com/opengits/worker-sidecar/internal/concept"
	"github.com/opengits/worker-sidecar/internal/platform/cache"
	"github.com/opengits/worker-sidecar/internal/platform/db"
)

var codeDepGraphCache = cache.New[CodeDepArtifactInput](32, 2*time.Minute, nil)

func resolveCodeDepGraphDir() string {
	if d := strings.TrimSpace(os.Getenv("SEMANTIC_GRAPH_DIR")); d != "" {
		return d
	}
	if root := strings.TrimSpace(os.Getenv("STORAGE_ROOT")); root != "" {
		return filepath.Join(root, "graphs")
	}
	return "storage/graphs"
}

func loadCodeDepGraphInput(ctx context.Context, queries *db.Queries, owner, repo, gitSha string) CodeDepArtifactInput {
	if owner == "" || repo == "" || gitSha == "" {
		return CodeDepArtifactInput{}
	}
	// Only the DB lookup is normalized; the disk store keeps the raw casing its files were written with.
	dbOwner, dbRepo, dbSha := cognitive.NormalizeGraphKey(owner, repo, gitSha)
	key := dbOwner + "/" + dbRepo + "@" + dbSha
	if cached, ok := codeDepGraphCache.Lookup(key); ok {
		return cached
	}
	if lz, err := cognitive.OpenSemanticGraphArtifactLazy(resolveCodeDepGraphDir(), owner, repo, gitSha); err == nil {
		edges, eerr := lz.Edges()
		callEdges, cerr := lz.CallEdges()
		_ = lz.Close()
		if eerr == nil && cerr == nil {
			input := CodeDepArtifactInput{Edges: edges, CallEdges: callEdges}
			codeDepGraphCache.Put(key, input)
			return input
		}
	}
	if queries != nil {
		if graphRow, gErr := queries.GetRepoSemanticGraph(ctx, db.GetRepoSemanticGraphParams{
			Owner:  dbOwner,
			Repo:   dbRepo,
			GitSha: dbSha,
		}); gErr == nil && len(graphRow.Payload) > 0 {
			if art, dErr := cognitive.DecodeArtifactPayload(graphRow.Payload); dErr == nil && art != nil {
				input := CodeDepArtifactInput{Edges: art.Edges, CallEdges: art.CallEdges}
				codeDepGraphCache.Put(key, input)
				return input
			}
		}
	}
	return CodeDepArtifactInput{}
}

func (s *PgxStore) SyncDocumentCooccurrenceEdges(ctx context.Context, repositoryId, docId string) error {
	if s == nil || s.pool == nil {
		return nil
	}
	return s.syncDocumentCooccurrenceEdgesWithRunner(ctx, s.pool, repositoryId, docId)
}

func (s *PgxStore) syncDocumentCooccurrenceEdgesWithRunner(ctx context.Context, runner PgRunner, repositoryId, docId string) error {
	queries := db.New(runner)

	nodes, err := queries.GetConceptNodesForCooccurrence(ctx, pgtype.Text{String: docId, Valid: docId != ""})
	if err != nil {
		return fmt.Errorf("query concepts for cooccurrence: %w", err)
	}

	var seeds []ConceptSeed
	var conceptIDs []string
	for _, n := range nodes {
		conceptIDs = append(conceptIDs, n.ID)
		var chunkID *string
		if n.ChunkId.Valid {
			chunkID = &n.ChunkId.String
		}
		seeds = append(seeds, ConceptSeed{
			ID:         n.ID,
			DocumentID: &docId,
			ChunkID:    chunkID,
		})
	}

	if len(seeds) == 0 {
		return nil
	}

	derived := DeriveCooccurrenceEdges(seeds)

	return pgx.BeginFunc(ctx, runner, func(tx pgx.Tx) error {
		txQueries := db.New(tx)
		if err := txQueries.DeleteCooccurrenceEdges(ctx, conceptIDs); err != nil {
			return fmt.Errorf("delete old cooccurrence edges: %w", err)
		}

		if len(derived) == 0 {
			return nil
		}

		var sourceIDs, targetIDs, types, sources []string
		var weights []float64
		var metas [][]byte
		for _, e := range derived {
			sourceIDs = append(sourceIDs, e.SourceID)
			targetIDs = append(targetIDs, e.TargetID)
			types = append(types, e.Type)
			weights = append(weights, e.Weight)
			sources = append(sources, e.Source)
			metaBytes, err := json.Marshal(e.Meta)
			if err != nil || len(metaBytes) == 0 {
				metaBytes = []byte("{}")
			}
			metas = append(metas, metaBytes)
		}

		if err := txQueries.BatchInsertConceptEdges(ctx, db.BatchInsertConceptEdgesParams{
			RepositoryID: repositoryId,
			SourceIds:    sourceIDs,
			TargetIds:    targetIDs,
			Types:        types,
			Weights:      weights,
			Sources:      sources,
			Metas:        metas,
		}); err != nil {
			return fmt.Errorf("insert cooccurrence edge: %w", err)
		}
		return nil
	})
}

type navNodeJSON struct {
	Type     string        `json:"type"`
	Path     string        `json:"path"`
	Children []navNodeJSON `json:"children,omitempty"`
}

func flattenNavNodePaths(nodes []navNodeJSON, out *[]string, seen map[string]struct{}) {
	for _, n := range nodes {
		if n.Type == "file" && n.Path != "" {
			if _, exists := seen[n.Path]; !exists {
				seen[n.Path] = struct{}{}
				*out = append(*out, n.Path)
			}
		} else if len(n.Children) > 0 {
			flattenNavNodePaths(n.Children, out, seen)
		}
	}
}

func (s *PgxStore) resolveTeachingOrderPaths(ctx context.Context, repositoryId string) ([]string, error) {
	s.teachingOrderMu.Lock()
	if e, ok := s.teachingOrderCache[repositoryId]; ok && time.Since(e.loadedAt) < teachingOrderCacheTTL {
		paths := e.paths
		s.teachingOrderMu.Unlock()
		return paths, nil
	}
	s.teachingOrderMu.Unlock()

	paths, err := s.resolveTeachingOrderPathsWithRunner(ctx, s.pool, repositoryId)
	if err != nil {
		return nil, err
	}
	s.teachingOrderMu.Lock()
	s.teachingOrderCache[repositoryId] = teachingOrderEntry{paths: paths, loadedAt: time.Now()}
	s.teachingOrderMu.Unlock()
	return paths, nil
}

func (s *PgxStore) resolveTeachingOrderPathsWithRunner(ctx context.Context, runner PgRunner, repositoryId string) ([]string, error) {
	queries := db.New(runner)
	paths, err := queries.GetActiveTutorialOutlinePaths(ctx, repositoryId)
	if err == nil && len(paths) > 0 {
		var uniquePaths []string
		seen := make(map[string]struct{})
		for _, p := range paths {
			if p != "" {
				if _, ok := seen[p]; !ok {
					seen[p] = struct{}{}
					uniquePaths = append(uniquePaths, p)
				}
			}
		}
		if len(uniquePaths) > 0 {
			return uniquePaths, nil
		}
	}

	rawNavTree, err := queries.GetRepositoryNavTree(ctx, repositoryId)
	if err != nil || len(rawNavTree) == 0 {
		return nil, nil
	}

	var nodes []navNodeJSON
	if jsonErr := json.Unmarshal(rawNavTree, &nodes); jsonErr != nil {
		return nil, nil
	}

	var parsedPaths []string
	seen := make(map[string]struct{})
	flattenNavNodePaths(nodes, &parsedPaths, seen)
	return parsedPaths, nil
}

func (s *PgxStore) SyncDocumentCurriculumEdge(ctx context.Context, repositoryId, docId string) error {
	if s == nil || s.pool == nil {
		return nil
	}
	return s.syncDocumentCurriculumEdgeWithRunner(ctx, s.pool, repositoryId, docId, false)
}

func (s *PgxStore) syncDocumentCurriculumEdgeWithRunner(ctx context.Context, runner PgRunner, repositoryId, docId string, uncached bool) error {
	queries := db.New(runner)
	var (
		navOrder []string
		err      error
	)
	if uncached {
		navOrder, err = s.resolveTeachingOrderPathsWithRunner(ctx, runner, repositoryId)
	} else {
		navOrder, err = s.resolveTeachingOrderPaths(ctx, repositoryId)
	}
	if err != nil || len(navOrder) == 0 {
		return nil
	}

	docPath, err := queries.GetDocumentPathById(ctx, docId)
	if err != nil || docPath == "" {
		return nil
	}

	docIdx := -1
	for i, p := range navOrder {
		if p == docPath {
			docIdx = i
			break
		}
	}
	if docIdx <= 0 {
		return nil
	}

	thisIds, err := queries.GetConceptIdsByDocId(ctx, pgtype.Text{String: docId, Valid: docId != ""})
	if err != nil || len(thisIds) == 0 {
		return nil
	}

	prevPaths := navOrder[:docIdx]
	docRows, err := queries.GetProcessedDocsByPaths(ctx, db.GetProcessedDocsByPathsParams{
		RepositoryId: repositoryId,
		Paths:        prevPaths,
	})
	if err != nil || len(docRows) == 0 {
		return nil
	}

	prevDocIdByPath := make(map[string]string)
	var prevDocIds []string
	for _, r := range docRows {
		prevDocIdByPath[r.Path] = r.ID
		prevDocIds = append(prevDocIds, r.ID)
	}

	docsHavingConceptsRows, err := queries.GetDocsHavingConcepts(ctx, db.GetDocsHavingConceptsParams{
		RepositoryId: repositoryId,
		DocumentIds:  prevDocIds,
	})
	if err != nil {
		return nil
	}

	docsHavingConcepts := make(map[string]struct{})
	for _, did := range docsHavingConceptsRows {
		if did.Valid {
			docsHavingConcepts[did.String] = struct{}{}
		}
	}

	var prevDocId string
	for i := docIdx - 1; i >= 0; i-- {
		p := navOrder[i]
		if id, ok := prevDocIdByPath[p]; ok {
			if _, has := docsHavingConcepts[id]; has {
				prevDocId = id
				break
			}
		}
	}
	if prevDocId == "" {
		return nil
	}

	prevConceptIds, err := queries.GetConceptIdsByDocId(ctx, pgtype.Text{String: prevDocId, Valid: prevDocId != ""})
	if err != nil || len(prevConceptIds) == 0 {
		return nil
	}

	derived := DeriveRichCurriculumOrderEdges(prevConceptIds, thisIds)

	return pgx.BeginFunc(ctx, runner, func(tx pgx.Tx) error {
		txQueries := db.New(tx)
		if err := txQueries.DeleteCurriculumOrderEdges(ctx, thisIds); err != nil {
			return err
		}

		if len(derived) == 0 {
			return nil
		}

		var sourceIDs, targetIDs, types, sources []string
		var weights []float64
		var metas [][]byte
		for _, e := range derived {
			sourceIDs = append(sourceIDs, e.SourceID)
			targetIDs = append(targetIDs, e.TargetID)
			types = append(types, e.Type)
			weights = append(weights, e.Weight)
			sources = append(sources, e.Source)
			metaBytes, err := json.Marshal(e.Meta)
			if err != nil || len(metaBytes) == 0 {
				metaBytes = []byte("{}")
			}
			metas = append(metas, metaBytes)
		}

		if err := txQueries.BatchInsertConceptEdges(ctx, db.BatchInsertConceptEdgesParams{
			RepositoryID: repositoryId,
			SourceIds:    sourceIDs,
			TargetIds:    targetIDs,
			Types:        types,
			Weights:      weights,
			Sources:      sources,
			Metas:        metas,
		}); err != nil {
			return err
		}
		return nil
	})
}

func (s *PgxStore) ReplaceLlmConceptEdges(ctx context.Context, repositoryId, docId string, edges []LlmConceptEdgeInput) (int, error) {
	if s == nil || s.pool == nil {
		return 0, nil
	}
	return s.replaceLlmConceptEdgesWithRunner(ctx, s.pool, repositoryId, docId, edges)
}

func (s *PgxStore) replaceLlmConceptEdgesWithRunner(ctx context.Context, runner PgRunner, repositoryId, docId string, edges []LlmConceptEdgeInput) (int, error) {
	if len(edges) == 0 || runner == nil {
		return 0, nil
	}
	queries := db.New(runner)

	establishedRows, err := queries.GetEstablishedConceptEdges(ctx, repositoryId)
	if err != nil {
		return 0, err
	}
	var established []concept.EdgeRef
	for _, e := range establishedRows {
		established = append(established, concept.EdgeRef{
			SourceID: e.SourceId,
			TargetID: e.TargetId,
			Type:     e.Type,
		})
	}

	var candidates []concept.DerivedEdge
	for _, e := range edges {
		candidates = append(candidates, concept.DerivedEdge{
			SourceID: e.FromID, TargetID: e.ToID, Type: e.Type,
		})
	}
	filtered := concept.FilterPrerequisiteCandidates(candidates, established)
	allowed := make(map[string]bool, len(filtered.Kept))
	for _, k := range filtered.Kept {
		allowed[k.SourceID+"|"+k.TargetID] = true
	}

	kept := make([]LlmConceptEdgeInput, 0, len(edges))
	for _, e := range edges {
		if !allowed[e.FromID+"|"+e.ToID] {
			continue
		}
		kept = append(kept, e)
	}
	if len(kept) == 0 {
		return 0, nil
	}

	inserted := 0
	err = pgx.BeginFunc(ctx, runner, func(tx pgx.Tx) error {
		txQueries := db.New(tx)
		if err := txQueries.DeleteLlmExtractedEdges(ctx, db.DeleteLlmExtractedEdgesParams{
			RepositoryId: repositoryId,
			ConceptIds:   conceptIDsOf(kept),
		}); err != nil {
			return err
		}

		var sourceIDs, targetIDs, types, sources []string
		var weights []float64
		var metas [][]byte
		for _, e := range kept {
			sourceIDs = append(sourceIDs, e.FromID)
			targetIDs = append(targetIDs, e.ToID)
			types = append(types, e.Type)
			weights = append(weights, e.Weight)
			sources = append(sources, "llm_extracted")
			metaBytes, _ := json.Marshal(map[string]any{"documentId": docId, "evidence": e.Evidence})
			metas = append(metas, metaBytes)
			inserted++
		}

		if len(sourceIDs) > 0 {
			if err := txQueries.BatchInsertLlmConceptEdges(ctx, db.BatchInsertLlmConceptEdgesParams{
				RepositoryID: repositoryId,
				SourceIds:    sourceIDs,
				TargetIds:    targetIDs,
				Types:        types,
				Weights:      weights,
				Sources:      sources,
				Metas:        metas,
			}); err != nil {
				return err
			}
		}

		return nil
	})
	if err != nil {
		return 0, err
	}
	return inserted, nil
}

func conceptIDsOf(edges []LlmConceptEdgeInput) []string {
	seen := map[string]bool{}
	var out []string
	for _, e := range edges {
		for _, id := range []string{e.FromID, e.ToID} {
			if !seen[id] {
				seen[id] = true
				out = append(out, id)
			}
		}
	}
	return out
}

const (
	curriculumSecondaryWeight     = 0.55
	maxCurriculumSecondaryAnchors = 4
	codeDepCallWeight             = 0.85
	codeDepImportWeight           = 0.75
	codeDepSharedClusterWeight    = 0.60
	maxCodeDepEdgesPerDoc         = 12
)

// DeriveRichCurriculumOrderEdges links every earlier chapter concept (up to a bounded fanout)
// rather than collapsing all outgoing edges onto sortedEarlier[0] alone.
func DeriveRichCurriculumOrderEdges(earlier, later []string) []concept.DerivedEdge {
	if len(earlier) == 0 || len(later) == 0 {
		return []concept.DerivedEdge{}
	}
	sortedEarlier := append([]string(nil), earlier...)
	sortedLater := append([]string(nil), later...)
	sort.Strings(sortedEarlier)
	sort.Strings(sortedLater)

	edges := make([]concept.DerivedEdge, 0, len(sortedLater)+maxCurriculumSecondaryAnchors)
	seen := make(map[string]struct{}, len(sortedLater)+maxCurriculumSecondaryAnchors)
	addEdge := func(src, tgt string, weight float64, meta map[string]any) {
		if src == "" || tgt == "" || src == tgt {
			return
		}
		key := src + "|" + tgt
		if _, ok := seen[key]; ok {
			return
		}
		seen[key] = struct{}{}
		edges = append(edges, concept.DerivedEdge{
			SourceID: src,
			TargetID: tgt,
			Type:     "successor",
			Weight:   weight,
			Source:   "curriculum_order",
			Meta:     meta,
		})
	}

	primary := sortedEarlier[0]
	for _, tgt := range sortedLater {
		addEdge(primary, tgt, concept.CurriculumEdgeWeight, map[string]any{"docGap": float64(1)})
	}
	limit := len(sortedEarlier)
	if limit > maxCurriculumSecondaryAnchors {
		limit = maxCurriculumSecondaryAnchors
	}
	for i := 1; i < limit; i++ {
		tgt := sortedLater[i%len(sortedLater)]
		addEdge(sortedEarlier[i], tgt, curriculumSecondaryWeight, map[string]any{"docGap": float64(1), "secondary": true})
	}
	return edges
}

type CodeDepConcept struct {
	ID          string
	DocumentID  string
	DocPath     string
	ConceptName string
	HeadingPath string
}

type CodeDepDocFiles struct {
	DocumentID string
	DocPath    string
	ClusterKey string
	Files      []string
}

type CodeDepArtifactInput struct {
	Edges     []cognitive.SemanticGraphEdge
	CallEdges []cognitive.CallEdge
}

func normalizeRepoFilePath(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	if idx := strings.IndexByte(trimmed, '#'); idx > 0 {
		trimmed = strings.TrimSpace(trimmed[:idx])
	}
	return strings.TrimPrefix(trimmed, "./")
}

func containsIdentifierToken(haystack, token string) bool {
	if len(token) < 3 {
		return false
	}
	lowerH := strings.ToLower(haystack)
	lowerT := strings.ToLower(token)
	offset := 0
	for {
		idx := strings.Index(lowerH[offset:], lowerT)
		if idx < 0 {
			return false
		}
		pos := offset + idx
		end := pos + len(lowerT)
		isIdentByte := func(b byte) bool {
			return (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9') || b == '_'
		}
		leftOK := pos == 0 || !isIdentByte(lowerH[pos-1])
		rightOK := end == len(lowerH) || !isIdentByte(lowerH[end])
		if leftOK && rightOK {
			return true
		}
		offset = pos + len(lowerT)
	}
}

// pickDocConceptForFileSymbol binds an RSG (file, symbol) anchor to the most specific KG concept
// in a chapter: exact AST symbol match first, then filename stem match, and finally chapter lead concept.
// The second return value reports whether an explicit symbol/file match succeeded (vs fallback).
func pickDocConceptForFileSymbol(docConcepts []CodeDepConcept, filePath, symbol string) (string, bool) {
	if len(docConcepts) == 0 {
		return "", false
	}
	if sym := strings.TrimSpace(symbol); len(sym) >= 3 {
		for _, c := range docConcepts {
			if containsIdentifierToken(c.ConceptName, sym) {
				return c.ID, true
			}
		}
		for _, c := range docConcepts {
			if containsIdentifierToken(c.HeadingPath, sym) {
				return c.ID, true
			}
		}
	}
	base := strings.ToLower(path.Base(filePath))
	stem := strings.TrimSuffix(base, path.Ext(base))
	if len(stem) >= 3 {
		for _, c := range docConcepts {
			haystack := strings.ToLower(c.ConceptName + " " + c.HeadingPath)
			if strings.Contains(haystack, base) || containsIdentifierToken(haystack, stem) {
				return c.ID, true
			}
		}
	}
	return docConcepts[0].ID, false
}

func pickDocConceptForFile(docConcepts []CodeDepConcept, filePath string) string {
	id, _ := pickDocConceptForFileSymbol(docConcepts, filePath, "")
	return id
}

// DeriveCodeDepConceptEdges projects RSG import/call edges and shared code clusters into grounded concept edges.
func DeriveCodeDepConceptEdges(targetDocID string, docFiles map[string]CodeDepDocFiles, concepts []CodeDepConcept, graph CodeDepArtifactInput) []concept.DerivedEdge {
	if targetDocID == "" || len(concepts) == 0 || len(docFiles) == 0 {
		return nil
	}
	conceptsByDoc := make(map[string][]CodeDepConcept)
	for _, c := range concepts {
		if c.DocumentID == "" || c.ID == "" {
			continue
		}
		conceptsByDoc[c.DocumentID] = append(conceptsByDoc[c.DocumentID], c)
	}
	if len(conceptsByDoc[targetDocID]) == 0 {
		return nil
	}

	knownRSGFiles := make(map[string]struct{}, len(graph.CallEdges)*2+len(graph.Edges)*2)
	for _, ce := range graph.CallEdges {
		if nf := normalizeRepoFilePath(ce.CallerFile); nf != "" {
			knownRSGFiles[nf] = struct{}{}
		}
		if nf := normalizeRepoFilePath(ce.CalleeFile); nf != "" {
			knownRSGFiles[nf] = struct{}{}
		}
	}
	for _, ie := range graph.Edges {
		if nf := normalizeRepoFilePath(ie.Source); nf != "" {
			knownRSGFiles[nf] = struct{}{}
		}
		if nf := normalizeRepoFilePath(ie.Target); nf != "" {
			knownRSGFiles[nf] = struct{}{}
		}
	}

	fileOwners := make(map[string][]string)
	docOrder := make([]string, 0, len(docFiles))
	for docID := range docFiles {
		docOrder = append(docOrder, docID)
	}
	sort.Strings(docOrder)
	for _, docID := range docOrder {
		if len(conceptsByDoc[docID]) == 0 {
			continue
		}
		df := docFiles[docID]
		seenFiles := make(map[string]struct{}, len(df.Files)+len(conceptsByDoc[docID]))
		addOwnerFile := func(rawPath string) {
			nf := normalizeRepoFilePath(rawPath)
			if nf == "" {
				return
			}
			if _, ok := seenFiles[nf]; ok {
				return
			}
			seenFiles[nf] = struct{}{}
			fileOwners[nf] = append(fileOwners[nf], docID)
		}
		for _, f := range df.Files {
			addOwnerFile(f)
		}
		// Chapter-based tutorials (e.g. chapters/01.mdx) carry physical source paths in heading breadcrumbs.
		if len(knownRSGFiles) > 0 {
			for _, c := range conceptsByDoc[docID] {
				for _, seg := range strings.Split(c.HeadingPath, ">") {
					cand := normalizeRepoFilePath(strings.Trim(strings.TrimSpace(seg), "`"))
					if _, ok := knownRSGFiles[cand]; ok {
						addOwnerFile(cand)
					}
				}
			}
		}
	}

	bestByKey := make(map[string]concept.DerivedEdge)
	addCandidate := func(edge concept.DerivedEdge) {
		if edge.SourceID == "" || edge.TargetID == "" || edge.SourceID == edge.TargetID {
			return
		}
		key := edge.SourceID + "|" + edge.TargetID + "|" + edge.Type
		if prev, ok := bestByKey[key]; !ok || edge.Weight > prev.Weight {
			bestByKey[key] = edge
		}
	}

	emitFileEdge := func(srcFile, srcSymbol, dstFile, dstSymbol, edgeType string, weight float64, buildMeta func() map[string]any) {
		normSrc := normalizeRepoFilePath(srcFile)
		normDst := normalizeRepoFilePath(dstFile)
		if cognitive.IsAuxiliaryPath(normSrc) || cognitive.IsAuxiliaryPath(normDst) {
			return
		}
		srcDocs := fileOwners[normSrc]
		dstDocs := fileOwners[normDst]
		var meta map[string]any
		for _, srcDoc := range srcDocs {
			for _, dstDoc := range dstDocs {
				if srcDoc != targetDocID && dstDoc != targetDocID {
					continue
				}
				srcConcept, srcExact := pickDocConceptForFileSymbol(conceptsByDoc[srcDoc], srcFile, srcSymbol)
				dstConcept, dstExact := pickDocConceptForFileSymbol(conceptsByDoc[dstDoc], dstFile, dstSymbol)
				if srcDoc == dstDoc {
					// Intra-chapter directed causal edges require explicit symbol/file grounding on both ends
					// so unrelated concepts never inherit fallback docConcepts[0] self/spurious edges.
					if !srcExact || !dstExact || srcConcept == dstConcept {
						continue
					}
				}
				if meta == nil {
					meta = buildMeta()
				}
				addCandidate(concept.DerivedEdge{
					SourceID: srcConcept,
					TargetID: dstConcept,
					Type:     edgeType,
					Weight:   weight,
					Source:   "code_dep",
					Meta:     meta,
				})
			}
		}
	}

	for _, ce := range graph.CallEdges {
		ce := ce
		emitFileEdge(ce.CallerFile, ce.CallerSymbol, ce.CalleeFile, ce.CalleeSymbol, "depends_on", codeDepCallWeight, func() map[string]any {
			return map[string]any{
				"kind":         "call",
				"callerFile":   ce.CallerFile,
				"calleeFile":   ce.CalleeFile,
				"callerSymbol": ce.CallerSymbol,
				"calleeSymbol": ce.CalleeSymbol,
			}
		})
	}
	for _, ie := range graph.Edges {
		ie := ie
		emitFileEdge(ie.Source, "", ie.Target, "", "depends_on", codeDepImportWeight, func() map[string]any {
			return map[string]any{
				"kind":       "import",
				"sourceFile": ie.Source,
				"targetFile": ie.Target,
			}
		})
	}

	targetInfo := docFiles[targetDocID]
	if targetInfo.ClusterKey != "" {
		for _, otherID := range docOrder {
			if otherID == targetDocID || len(conceptsByDoc[otherID]) == 0 {
				continue
			}
			otherInfo := docFiles[otherID]
			if !strings.EqualFold(targetInfo.ClusterKey, otherInfo.ClusterKey) {
				continue
			}
			srcID, dstID := conceptsByDoc[targetDocID][0].ID, conceptsByDoc[otherID][0].ID
			if targetIDOrder := srcID > dstID; targetIDOrder {
				srcID, dstID = dstID, srcID
			}
			addCandidate(concept.DerivedEdge{
				SourceID: srcID,
				TargetID: dstID,
				Type:     "related",
				Weight:   codeDepSharedClusterWeight,
				Source:   "code_dep",
				Meta: map[string]any{
					"kind":    "shared_cluster",
					"cluster": targetInfo.ClusterKey,
				},
			})
		}
	}

	out := make([]concept.DerivedEdge, 0, len(bestByKey))
	for _, e := range bestByKey {
		out = append(out, e)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Weight != out[j].Weight {
			return out[i].Weight > out[j].Weight
		}
		if out[i].SourceID != out[j].SourceID {
			return out[i].SourceID < out[j].SourceID
		}
		return out[i].TargetID < out[j].TargetID
	})
	if len(out) > maxCodeDepEdgesPerDoc {
		out = out[:maxCodeDepEdgesPerDoc]
	}
	return out
}

const (
	repoForCodeDepSQL = `
SELECT owner, repo, COALESCE("gitSha", ''), "repoProfile"
FROM "Repository"
WHERE id = $1
`
	docClustersForRepoSQL = `
SELECT d.id, d.path, COALESCE(MAX(oc."moduleName"), '')
FROM "Document" d
LEFT JOIN "OutlineNode" onode ON onode."documentId" = d.id
LEFT JOIN "OutlineChapter" oc ON oc.id = onode."chapterId"
WHERE d."repositoryId" = $1
GROUP BY d.id, d.path
`
	repoChunkHeadingsForCodeDepSQL = `
SELECT d.id, COALESCE(dc."headingPath", '')
FROM "Document" d
JOIN "DocumentChunk" dc ON dc."contentId" = d."contentId"
WHERE d."repositoryId" = $1
  AND d."contentId" IS NOT NULL
  AND dc."headingPath" IS NOT NULL
  AND dc."headingPath" <> ''
UNION
SELECT d.id, COALESCE(dc."headingPath", '')
FROM "Document" d
JOIN "DocumentChunk" dc ON dc."documentId" = d.id
WHERE d."repositoryId" = $1
  AND d."contentId" IS NULL
  AND dc."headingPath" IS NOT NULL
  AND dc."headingPath" <> ''
`
	repoConceptsForCodeDepSQL = `
SELECT id, "documentId", "conceptName", COALESCE("headingPath", '')
FROM "TutorialConceptNode"
WHERE "repositoryId" = $1 AND "documentId" IS NOT NULL
ORDER BY "createdAt" ASC, id ASC
`
	deleteCodeDepEdgesSQL = `
DELETE FROM "TutorialConceptEdge"
WHERE "repositoryId" = $1
  AND source = 'code_dep'
  AND ("sourceId" = ANY($2::text[]) OR "targetId" = ANY($2::text[]))
`
)

type repoProfileClustersJSON struct {
	CodeClusters []struct {
		ID    string   `json:"id"`
		Name  string   `json:"name"`
		Title string   `json:"title"`
		Files []string `json:"files"`
	} `json:"codeClusters"`
}

func (s *PgxStore) SyncDocumentCodeDepEdges(ctx context.Context, repositoryId, docId string) error {
	if s == nil || s.pool == nil || strings.TrimSpace(repositoryId) == "" || strings.TrimSpace(docId) == "" {
		return nil
	}
	return s.syncDocumentCodeDepEdgesWithRunner(ctx, s.pool, repositoryId, docId)
}

func (s *PgxStore) syncDocumentCodeDepEdgesWithRunner(ctx context.Context, runner PgRunner, repositoryId, docId string) error {
	if runner == nil || strings.TrimSpace(repositoryId) == "" || strings.TrimSpace(docId) == "" {
		return nil
	}
	queries := db.New(runner)
	thisIDs, err := queries.GetConceptIdsByDocId(ctx, pgtype.Text{String: docId, Valid: true})
	if err != nil || len(thisIDs) == 0 {
		return nil
	}

	var owner, repo, gitSha string
	var rawProfile []byte
	if err := runner.QueryRow(ctx, repoForCodeDepSQL, repositoryId).Scan(&owner, &repo, &gitSha, &rawProfile); err != nil {
		return nil
	}

	var profile repoProfileClustersJSON
	if len(rawProfile) > 0 {
		_ = json.Unmarshal(rawProfile, &profile)
	}
	clusterByKey := make(map[string]struct {
		key   string
		files []string
	}, len(profile.CodeClusters)*3)
	for _, cl := range profile.CodeClusters {
		if len(cl.Files) == 0 {
			continue
		}
		canonicalCluster := cl.Name
		if canonicalCluster == "" {
			canonicalCluster = cl.Title
		}
		if canonicalCluster == "" {
			canonicalCluster = cl.ID
		}
		entry := struct {
			key   string
			files []string
		}{key: canonicalCluster, files: cl.Files}
		for _, candidate := range []string{cl.ID, cl.Name, cl.Title} {
			if k := concept.NormalizeHeadingKey(candidate); k != "" {
				clusterByKey[k] = entry
			}
		}
	}

	docRows, err := runner.Query(ctx, docClustersForRepoSQL, repositoryId)
	if err != nil {
		return fmt.Errorf("query doc clusters for code_dep: %w", err)
	}
	defer docRows.Close()

	docFiles := make(map[string]CodeDepDocFiles)
	docPathByID := make(map[string]string)
	for docRows.Next() {
		var did, dpath, moduleName string
		if err := docRows.Scan(&did, &dpath, &moduleName); err != nil {
			return err
		}
		docPathByID[did] = dpath
		df := CodeDepDocFiles{DocumentID: did, DocPath: dpath}
		for _, lookup := range []string{moduleName, strings.TrimSuffix(path.Base(dpath), path.Ext(dpath))} {
			if cl, ok := clusterByKey[concept.NormalizeHeadingKey(lookup)]; ok {
				df.ClusterKey = cl.key
				df.Files = append(df.Files, cl.files...)
				break
			}
		}
		if len(df.Files) == 0 && dpath != "" && !strings.HasPrefix(dpath, "__chapter") {
			df.Files = []string{dpath}
		}
		docFiles[did] = df
	}
	if err := docRows.Err(); err != nil {
		return err
	}

	cRows, err := runner.Query(ctx, repoConceptsForCodeDepSQL, repositoryId)
	if err != nil {
		return fmt.Errorf("query concepts for code_dep: %w", err)
	}
	defer cRows.Close()

	var allConcepts []CodeDepConcept
	for cRows.Next() {
		var cid, cdocID, cname, hp string
		if err := cRows.Scan(&cid, &cdocID, &cname, &hp); err != nil {
			return err
		}
		allConcepts = append(allConcepts, CodeDepConcept{
			ID:          cid,
			DocumentID:  cdocID,
			DocPath:     docPathByID[cdocID],
			ConceptName: cname,
			HeadingPath: hp,
		})
	}
	if err := cRows.Err(); err != nil {
		return err
	}

	graphInput := loadCodeDepGraphInput(ctx, queries, owner, repo, gitSha)

	if len(graphInput.Edges) > 0 || len(graphInput.CallEdges) > 0 {
		knownRSG := make(map[string]struct{}, len(graphInput.Edges)*2+len(graphInput.CallEdges)*2)
		for _, ce := range graphInput.CallEdges {
			if nf := normalizeRepoFilePath(ce.CallerFile); nf != "" {
				knownRSG[nf] = struct{}{}
			}
			if nf := normalizeRepoFilePath(ce.CalleeFile); nf != "" {
				knownRSG[nf] = struct{}{}
			}
		}
		for _, ie := range graphInput.Edges {
			if nf := normalizeRepoFilePath(ie.Source); nf != "" {
				knownRSG[nf] = struct{}{}
			}
			if nf := normalizeRepoFilePath(ie.Target); nf != "" {
				knownRSG[nf] = struct{}{}
			}
		}
		if hRows, hErr := runner.Query(ctx, repoChunkHeadingsForCodeDepSQL, repositoryId); hErr == nil {
			defer hRows.Close()
			for hRows.Next() {
				var did, hp string
				if err := hRows.Scan(&did, &hp); err != nil {
					break
				}
				df, ok := docFiles[did]
				if !ok {
					continue
				}
				for _, seg := range strings.Split(hp, ">") {
					cand := normalizeRepoFilePath(strings.Trim(strings.TrimSpace(seg), "`"))
					if _, match := knownRSG[cand]; match {
						df.Files = append(df.Files, cand)
					}
				}
				docFiles[did] = df
			}
		}
	}

	derived := DeriveCodeDepConceptEdges(docId, docFiles, allConcepts, graphInput)
	return pgx.BeginFunc(ctx, runner, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, deleteCodeDepEdgesSQL, repositoryId, thisIDs); err != nil {
			return fmt.Errorf("delete old code_dep edges: %w", err)
		}
		if len(derived) == 0 {
			return nil
		}
		sourceIDs := make([]string, 0, len(derived))
		targetIDs := make([]string, 0, len(derived))
		types := make([]string, 0, len(derived))
		weights := make([]float64, 0, len(derived))
		sources := make([]string, 0, len(derived))
		metas := make([][]byte, 0, len(derived))
		for _, e := range derived {
			sourceIDs = append(sourceIDs, e.SourceID)
			targetIDs = append(targetIDs, e.TargetID)
			types = append(types, e.Type)
			weights = append(weights, e.Weight)
			sources = append(sources, e.Source)
			metaBytes, err := json.Marshal(e.Meta)
			if err != nil || len(metaBytes) == 0 {
				metaBytes = []byte("{}")
			}
			metas = append(metas, metaBytes)
		}
		return db.New(tx).BatchInsertConceptEdges(ctx, db.BatchInsertConceptEdgesParams{
			RepositoryID: repositoryId,
			SourceIds:    sourceIDs,
			TargetIds:    targetIDs,
			Types:        types,
			Weights:      weights,
			Sources:      sources,
			Metas:        metas,
		})
	})
}

func appendAuthorReflections(existing, addition string) string {
	if existing != "" {
		return existing + "\n\n" + addition
	}
	return addition
}
