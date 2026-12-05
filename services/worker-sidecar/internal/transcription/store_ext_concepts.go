package transcription

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"strings"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/opengits/worker-sidecar/internal/concept"
	"github.com/opengits/worker-sidecar/internal/platform/db"
)

func (s *PgxStore) SaveDocumentConcepts(ctx context.Context, repositoryId, docId, docPath, content string, manifest ExtractedManifestResult) ([]SavedConceptNode, error) {
	explicitConcepts := manifest.Concepts
	if len(explicitConcepts) == 0 && strings.TrimSpace(content) != "" {
		explicitConcepts = concept.ExtractConceptsFromHeadings(content, docPath, "")
	}
	manifestConcepts := PrepareManifestConcepts(explicitConcepts)
	if len(manifestConcepts) == 0 {
		return []SavedConceptNode{}, nil
	}

	queries := db.New(s.pool)

	chunks, err := s.loadConceptDocChunks(ctx, queries, docId)
	if err != nil {
		return nil, fmt.Errorf("query chunks: %w", err)
	}

	var (
		chunkIds          []string
		headingPaths      []string
		conceptNames      []string
		slugs             []string
		canonicalKeys     []string
		canonicalNames    []string
		categories        []string
		principlesTexts   []string
		authorReflections []string
		sopSteps          [][]byte
		summaries         []string
		subTopics         [][]byte
		tags              [][]byte
	)

	affectedKeys := make(map[string]bool, len(manifestConcepts))
	seenSlugs := make(map[string]bool, len(manifestConcepts))
	bindingsBySlug := make(map[string]globalConceptBinding, len(manifestConcepts))

	for _, item := range manifestConcepts {
		chunkID, headingPath, matchedChunk := ResolveConceptChunkAnchorWithFallback(item, chunks)
		principlesText := EnrichPrinciplesText(item, chunkID, matchedChunk)

		canonicalName := strings.TrimSpace(item.CanonicalTerm)
		if canonicalName == "" {
			canonicalName = strings.TrimSpace(item.ConceptName)
		}
		canonicalKey := NormalizeHeadingKey(canonicalName)
		if canonicalKey != "" {
			affectedKeys[canonicalKey] = true
		}

		slug := item.Slug
		if slug == "" {
			slug = SlugifyConcept(item.ConceptName)
		}
		if slug == "" {
			slug = fmt.Sprintf("concept-%s", canonicalKey)
		}
		// Deduplicates batch by slug first-seen because duplicate slugs in one INSERT cause SQLSTATE 21000.
		if seenSlugs[slug] {
			continue
		}
		seenSlugs[slug] = true

		bindingsBySlug[slug] = buildGlobalConceptBinding(canonicalName, item)

		category := item.Category
		if category == "" {
			category = "architecture"
		}

		ss := item.SopSteps
		if ss == nil {
			ss = []string{}
		}
		ssBytes, _ := json.Marshal(ss)

		st := item.SubTopics
		if st == nil {
			st = []string{}
		}
		stBytes, _ := json.Marshal(st)

		ts := item.Tags
		if ts == nil {
			ts = []string{}
		}
		tsBytes, _ := json.Marshal(ts)

		var cid string
		if chunkID != nil {
			cid = *chunkID
		}
		var hp string
		if headingPath != nil {
			hp = *headingPath
		}
		pt := principlesText

		chunkIds = append(chunkIds, cid)
		headingPaths = append(headingPaths, hp)
		conceptNames = append(conceptNames, item.ConceptName)
		slugs = append(slugs, slug)
		canonicalKeys = append(canonicalKeys, canonicalKey)
		canonicalNames = append(canonicalNames, canonicalName)
		categories = append(categories, category)
		principlesTexts = append(principlesTexts, pt)
		authorReflections = append(authorReflections, item.AuthorReflections)
		sopSteps = append(sopSteps, ssBytes)
		summaries = append(summaries, item.Summary)
		subTopics = append(subTopics, stBytes)
		tags = append(tags, tsBytes)
	}

	batchResp, err := queries.BatchUpsertConcepts(ctx, db.BatchUpsertConceptsParams{
		RepositoryID:      repositoryId,
		DocumentID:        docId,
		ChunkIds:          chunkIds,
		HeadingPaths:      headingPaths,
		ConceptNames:      conceptNames,
		Slugs:             slugs,
		CanonicalKeys:     canonicalKeys,
		CanonicalNames:    canonicalNames,
		Categories:        categories,
		PrinciplesTexts:   principlesTexts,
		AuthorReflections: authorReflections,
		SopSteps:          sopSteps,
		Summaries:         summaries,
		SubTopics:         subTopics,
		Tags:              tags,
	})
	if err != nil {
		return nil, fmt.Errorf("batch upsert concepts: %w", err)
	}

	saved := make([]SavedConceptNode, 0, len(batchResp))
	keepSlugs := make([]string, 0, len(batchResp))
	for _, r := range batchResp {
		var cid *string
		if r.ChunkId.Valid {
			v := r.ChunkId.String
			cid = &v
		}
		saved = append(saved, SavedConceptNode{
			ID:          r.ID,
			Slug:        r.Slug,
			ChunkID:     cid,
			ConceptName: r.ConceptName,
		})
		keepSlugs = append(keepSlugs, r.Slug)
	}

	if len(keepSlugs) > 0 {
		if err := queries.DeleteObsoleteConcepts(ctx, db.DeleteObsoleteConceptsParams{
			DocumentId: pgtype.Text{String: docId, Valid: true},
			KeepSlugs:  keepSlugs,
		}); err != nil {
			log.Printf("[store-ext] delete obsolete concepts failed for doc %s: %v", docId, err)
		}
	}

	s.bindGlobalConcepts(ctx, queries, saved, bindingsBySlug)
	s.refreshCanonicalNames(ctx, repositoryId, affectedKeys)
	if err := s.syncManifestConceptRelations(ctx, repositoryId, docId, saved, manifestConcepts, manifest.Relations); err != nil {
		log.Printf("[store-ext] manifest concept relations warning for doc %s: %v", docId, err)
	}

	return saved, nil
}

type globalConceptBinding struct {
	CanonicalName string
	Aliases       []string
	Description   string
}

func buildGlobalConceptBinding(canonicalName string, item ExtractedConcept) globalConceptBinding {
	aliases := make([]string, 0, len(item.Aliases)+1)
	seen := map[string]struct{}{strings.ToLower(canonicalName): {}}
	addAlias := func(raw string) {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			return
		}
		key := strings.ToLower(trimmed)
		if _, ok := seen[key]; ok {
			return
		}
		seen[key] = struct{}{}
		aliases = append(aliases, trimmed)
	}
	if !strings.EqualFold(item.ConceptName, canonicalName) {
		addAlias(item.ConceptName)
	}
	for _, a := range item.Aliases {
		addAlias(a)
	}
	return globalConceptBinding{
		CanonicalName: canonicalName,
		Aliases:       aliases,
		Description:   strings.TrimSpace(item.Summary),
	}
}

func (s *PgxStore) bindGlobalConcepts(ctx context.Context, queries *db.Queries, saved []SavedConceptNode, bindings map[string]globalConceptBinding) {
	for _, node := range saved {
		b, ok := bindings[node.Slug]
		if !ok || strings.TrimSpace(b.CanonicalName) == "" {
			continue
		}
		aliases := b.Aliases
		if aliases == nil {
			aliases = []string{}
		}
		row, err := queries.UpsertGlobalConcept(ctx, db.UpsertGlobalConceptParams{
			CanonicalName: b.CanonicalName,
			Aliases:       aliases,
			Description:   pgtype.Text{String: b.Description, Valid: b.Description != ""},
		})
		if err != nil {
			log.Printf("[store-ext] upsert global concept warning (%s): %v", b.CanonicalName, err)
			continue
		}
		if err := queries.BindConceptGlobalId(ctx, db.BindConceptGlobalIdParams{
			ID:              node.ID,
			GlobalConceptId: pgtype.Text{String: row.ID, Valid: true},
		}); err != nil {
			log.Printf("[store-ext] bind global concept warning (%s -> %s): %v", node.ID, row.ID, err)
		}
	}
}

func (s *PgxStore) loadConceptDocChunks(ctx context.Context, queries *db.Queries, docId string) ([]DocChunkRow, error) {
	chunksResp, err := queries.GetDocumentChunksForConcepts(ctx, pgtype.Text{String: docId, Valid: true})
	if err != nil {
		return nil, err
	}
	chunks := make([]DocChunkRow, 0, len(chunksResp))
	for _, r := range chunksResp {
		var heading, headingPath *string
		if r.Heading.Valid {
			h := r.Heading.String
			heading = &h
		}
		if r.HeadingPath.Valid {
			hp := r.HeadingPath.String
			headingPath = &hp
		}
		chunks = append(chunks, DocChunkRow{
			ID:          r.ID,
			Heading:     heading,
			HeadingPath: headingPath,
			Content:     r.Content,
		})
	}
	return chunks, nil
}

const listDocumentConceptAnchorStateSQL = `
SELECT id, "chunkId", "headingPath", "conceptName", "principlesText", summary, "subTopics", tags
FROM "TutorialConceptNode"
WHERE "documentId" = $1
ORDER BY "createdAt" ASC, id ASC
`

const batchReanchorConceptNodesSQL = `
UPDATE "TutorialConceptNode" AS t
SET "chunkId" = NULLIF(u.chunk_id, ''),
    "headingPath" = COALESCE(NULLIF(u.heading_path, ''), t."headingPath"),
    "updatedAt" = now()
FROM (
    SELECT
        unnest($1::text[]) AS id,
        unnest($2::text[]) AS chunk_id,
        unnest($3::text[]) AS heading_path
) AS u
WHERE t.id = u.id
`

// ReanchorConceptChunks re-links concept nodes for a document to live CAS or legacy chunks after chunk swaps/rebuilds.
func (s *PgxStore) ReanchorConceptChunks(ctx context.Context, documentID string) error {
	docID := strings.TrimSpace(documentID)
	if s == nil || s.pool == nil || docID == "" {
		return nil
	}

	queries := db.New(s.pool)
	chunks, err := s.loadConceptDocChunks(ctx, queries, docID)
	if err != nil {
		return fmt.Errorf("load chunks for concept reanchor %s: %w", docID, err)
	}
	if len(chunks) == 0 {
		return nil
	}
	validChunks := make(map[string]DocChunkRow, len(chunks))
	for _, c := range chunks {
		validChunks[c.ID] = c
	}

	rows, err := s.pool.Query(ctx, listDocumentConceptAnchorStateSQL, docID)
	if err != nil {
		return fmt.Errorf("query document concepts for reanchor %s: %w", docID, err)
	}
	defer rows.Close()

	var (
		updateIDs          []string
		updateChunkIDs     []string
		updateHeadingPaths []string
	)
	for rows.Next() {
		var (
			id, conceptName                   string
			chunkID, headingPath, principles, summary pgtype.Text
			subTopics, tags                   []string
		)
		if err := rows.Scan(&id, &chunkID, &headingPath, &conceptName, &principles, &summary, &subTopics, &tags); err != nil {
			return fmt.Errorf("scan concept node for reanchor %s: %w", docID, err)
		}

		// Preserve valid anchors when chunkId still exists in active document/CAS chunks and headingPath is populated.
		if chunkID.Valid {
			if existing, ok := validChunks[chunkID.String]; ok && headingPath.Valid && strings.TrimSpace(headingPath.String) != "" {
				continue
			} else if ok && existing.HeadingPath != nil && strings.TrimSpace(*existing.HeadingPath) != "" {
				updateIDs = append(updateIDs, id)
				updateChunkIDs = append(updateChunkIDs, existing.ID)
				updateHeadingPaths = append(updateHeadingPaths, *existing.HeadingPath)
				continue
			}
		}

		anchorSource := summary.String
		if strings.TrimSpace(anchorSource) == "" {
			anchorSource = principles.String
		}
		anchorRunes := []rune(strings.TrimSpace(anchorSource))
		if len(anchorRunes) > 60 {
			anchorRunes = anchorRunes[:60]
		}
		item := ExtractedConcept{
			ConceptName:    conceptName,
			SourceHeading:  headingPath.String,
			Summary:        summary.String,
			PrinciplesText: principles.String,
			AnchorText:     string(anchorRunes),
			SubTopics:      subTopics,
			Tags:           tags,
		}
		newChunkID, newHeadingPath, _ := ResolveConceptChunkAnchorWithFallback(item, chunks)
		if newChunkID == nil || *newChunkID == "" {
			continue
		}
		var hp string
		if newHeadingPath != nil {
			hp = *newHeadingPath
		}
		updateIDs = append(updateIDs, id)
		updateChunkIDs = append(updateChunkIDs, *newChunkID)
		updateHeadingPaths = append(updateHeadingPaths, hp)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate concept nodes for reanchor %s: %w", docID, err)
	}
	if len(updateIDs) == 0 {
		return nil
	}
	if _, err := s.pool.Exec(ctx, batchReanchorConceptNodesSQL, updateIDs, updateChunkIDs, updateHeadingPaths); err != nil {
		return fmt.Errorf("batch reanchor concept nodes %s: %w", docID, err)
	}
	return nil
}

func (s *PgxStore) syncManifestConceptRelations(ctx context.Context, repositoryId, docId string, saved []SavedConceptNode, concepts []ExtractedConcept, explicitRelations []ConceptRelation) error {
	inputs := BuildManifestConceptEdges(saved, concepts, explicitRelations)
	if len(inputs) == 0 {
		return nil
	}
	_, err := s.ReplaceLlmConceptEdges(ctx, repositoryId, docId, inputs)
	return err
}

// BuildManifestConceptEdges resolves explicit prerequisites and manifest relations between saved concepts.
func BuildManifestConceptEdges(saved []SavedConceptNode, concepts []ExtractedConcept, relations []ConceptRelation) []LlmConceptEdgeInput {
	if len(saved) == 0 {
		return nil
	}
	idByKey := make(map[string]string, len(saved)*3)
	register := func(label, id string) {
		trimmed := strings.TrimSpace(label)
		if trimmed == "" || id == "" {
			return
		}
		idByKey[strings.ToLower(trimmed)] = id
		if nk := NormalizeHeadingKey(trimmed); nk != "" {
			idByKey[nk] = id
		}
		if sk := SlugifyConcept(trimmed); sk != "" {
			idByKey[sk] = id
		}
	}
	conceptBySlug := make(map[string]ExtractedConcept, len(concepts))
	for _, c := range concepts {
		conceptBySlug[c.Slug] = c
	}
	for _, node := range saved {
		register(node.Slug, node.ID)
		register(node.ConceptName, node.ID)
		if c, ok := conceptBySlug[node.Slug]; ok {
			register(c.CanonicalTerm, node.ID)
			for _, a := range c.Aliases {
				register(a, node.ID)
			}
		}
	}

	resolveID := func(ref string) string {
		trimmed := strings.TrimSpace(ref)
		if trimmed == "" {
			return ""
		}
		if id, ok := idByKey[strings.ToLower(trimmed)]; ok {
			return id
		}
		if nk := NormalizeHeadingKey(trimmed); nk != "" {
			if id, ok := idByKey[nk]; ok {
				return id
			}
		}
		if sk := SlugifyConcept(trimmed); sk != "" {
			if id, ok := idByKey[sk]; ok {
				return id
			}
		}
		return ""
	}

	var out []LlmConceptEdgeInput
	seen := make(map[string]struct{})
	appendEdge := func(fromID, toID, edgeType, evidence string, weight float64) {
		if fromID == "" || toID == "" || fromID == toID {
			return
		}
		if edgeType == "" {
			edgeType = "related"
		}
		key := fromID + "|" + toID + "|" + edgeType
		if _, dup := seen[key]; dup {
			return
		}
		seen[key] = struct{}{}
		if weight <= 0 || weight > 1 {
			weight = 0.85
		}
		out = append(out, LlmConceptEdgeInput{
			FromID:   fromID,
			ToID:     toID,
			Type:     edgeType,
			Weight:   weight,
			Evidence: evidence,
		})
	}

	for _, node := range saved {
		c, ok := conceptBySlug[node.Slug]
		if !ok {
			continue
		}
		for _, prereq := range c.Prerequisites {
			prereqID := resolveID(prereq)
			appendEdge(prereqID, node.ID, "prerequisite", "manifest prerequisites", 0.9)
		}
	}
	for _, rel := range relations {
		fromID := resolveID(rel.From)
		toID := resolveID(rel.To)
		appendEdge(fromID, toID, rel.Type, rel.Evidence, rel.Weight)
	}
	return out
}

func (s *PgxStore) refreshCanonicalNames(ctx context.Context, repositoryId string, keys map[string]bool) {
	if len(keys) == 0 {
		return
	}
	keyList := make([]string, 0, len(keys))
	for k := range keys {
		keyList = append(keyList, k)
	}

	queries := db.New(s.pool)
	rows, err := queries.GetCanonicalGroupsByKeys(ctx, db.GetCanonicalGroupsByKeysParams{
		RepositoryId: repositoryId,
		Keys:         keyList,
	})
	if err != nil {
		log.Printf("[store-ext] canonical group query failed: %v", err)
		return
	}

	groups := map[string][]concept.CanonicalVariant{}
	counts := map[string]map[string]int{}
	for _, r := range rows {
		if !r.CanonicalKey.Valid {
			continue
		}
		key := r.CanonicalKey.String
		name := r.ConceptName
		if counts[key] == nil {
			counts[key] = map[string]int{}
		}
		counts[key][name]++
	}
	for key, byName := range counts {
		for name, n := range byName {
			groups[key] = append(groups[key], concept.CanonicalVariant{Name: name, Count: n})
		}
	}
	planned := concept.PlanCanonicalGroups(groups)
	if len(planned) == 0 {
		return
	}

	batchKeys := make([]string, 0, len(planned))
	batchReps := make([]string, 0, len(planned))
	for k, r := range planned {
		batchKeys = append(batchKeys, k)
		batchReps = append(batchReps, r)
	}

	if err := queries.BatchUpdateCanonicalNames(ctx, db.BatchUpdateCanonicalNamesParams{
		RepositoryId: repositoryId,
		Keys:         batchKeys,
		Reps:         batchReps,
	}); err != nil {
		log.Printf("[store-ext] canonical name batch refresh failed: %v", err)
	}
}

func (s *PgxStore) GetDocumentConceptNodes(ctx context.Context, docId string) ([]SavedConceptNode, error) {
	queries := db.New(s.pool)
	rows, err := queries.GetDocumentConceptNodes(ctx, pgtype.Text{String: docId, Valid: true})
	if err != nil {
		return nil, err
	}

	var out []SavedConceptNode
	for _, r := range rows {
		var cid *string
		if r.ChunkId.Valid {
			v := r.ChunkId.String
			cid = &v
		}
		out = append(out, SavedConceptNode{
			ID:          r.ID,
			Slug:        r.Slug,
			ChunkID:     cid,
			ConceptName: r.ConceptName,
		})
	}
	return out, nil
}

// Filters LLM prerequisite edges against existing deterministic edges to keep the concept graph acyclic.
