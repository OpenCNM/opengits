package transcription

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"strings"
	"unicode"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/opengits/worker-sidecar/internal/concept"
	"github.com/opengits/worker-sidecar/internal/mdpat"
	"github.com/opengits/worker-sidecar/internal/platform/db"
)

const resolveDocumentLocaleSQL = `
SELECT
    COALESCE((SELECT tj.options->>'targetLanguage' FROM "TranscriptionJob" tj WHERE tj."documentId" = $1), '')::text AS job_target_lang,
    COALESCE((SELECT r."repoProfile"->>'targetLanguage' FROM "Repository" r WHERE r.id = COALESCE(NULLIF($2, ''), (SELECT d."repositoryId" FROM "Document" d WHERE d.id = $1))), '')::text AS repo_target_lang,
    COALESCE((SELECT r."repoProfile"->>'outputLanguage' FROM "Repository" r WHERE r.id = COALESCE(NULLIF($2, ''), (SELECT d."repositoryId" FROM "Document" d WHERE d.id = $1))), '')::text AS repo_output_lang,
    COALESCE((SELECT dc.lang FROM "Document" d JOIN "DocumentContent" dc ON dc.id = d."contentId" WHERE d.id = $1), '')::text AS content_lang
`

func resolveConceptLocaleFromCandidates(candidates []string, content string) string {
	for _, raw := range candidates {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" || strings.EqualFold(trimmed, "none") {
			continue
		}
		return trimmed
	}
	return inferConceptLocaleFromContent(content)
}

func inferConceptLocaleFromContent(content string) string {
	lines := strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n")
	inFence := false
	var fenceChar byte
	fenceLen := 0
	var proseCJK, proseLatin int
	var allCJK, allLatin int

	countRunes := func(s string, cjk, latin *int) {
		for _, r := range s {
			if unicode.Is(unicode.Han, r) || unicode.Is(unicode.Hiragana, r) || unicode.Is(unicode.Katakana, r) || unicode.Is(unicode.Hangul, r) {
				*cjk++
			} else if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') {
				*latin++
			}
		}
	}

	for _, line := range lines {
		fenceMatch := mdpat.FenceOpenRe.FindStringSubmatch(line)
		if !inFence {
			if fenceMatch != nil {
				inFence = true
				fenceChar = fenceMatch[1][0]
				fenceLen = len(fenceMatch[1])
				continue
			}
			countRunes(line, &proseCJK, &proseLatin)
			countRunes(line, &allCJK, &allLatin)
		} else {
			countRunes(line, &allCJK, &allLatin)
			if fenceMatch != nil && fenceMatch[1][0] == fenceChar && len(fenceMatch[1]) >= fenceLen && strings.TrimSpace(fenceMatch[2]) == "" {
				inFence = false
			}
		}
	}

	if proseCJK > 0 && proseCJK*4 >= proseLatin {
		return "zh-CN"
	}
	if proseLatin > 0 {
		return "en"
	}
	if allCJK > 0 && allCJK*4 >= allLatin {
		return "zh-CN"
	}
	if allLatin > 0 {
		return "en"
	}
	return ""
}

func (s *PgxStore) resolveDocumentConceptLocale(ctx context.Context, repositoryId, docId, content string) string {
	var runner PgRunner
	if s != nil && s.pool != nil {
		runner = s.pool
	}
	return s.resolveDocumentConceptLocaleWithRunner(ctx, runner, repositoryId, docId, content)
}

func (s *PgxStore) resolveDocumentConceptLocaleWithRunner(ctx context.Context, runner PgRunner, repositoryId, docId, content string) string {
	if runner != nil {
		var jobLang, repoTargetLang, repoOutputLang, contentLang string
		err := runner.QueryRow(ctx, resolveDocumentLocaleSQL, docId, repositoryId).Scan(
			&jobLang, &repoTargetLang, &repoOutputLang, &contentLang,
		)
		if err != nil {
			log.Printf("[store-ext] resolveDocumentConceptLocale warning for doc=%s repo=%s: %v", docId, repositoryId, err)
		} else {
			return resolveConceptLocaleFromCandidates([]string{jobLang, repoTargetLang, repoOutputLang, contentLang}, content)
		}
	}
	return inferConceptLocaleFromContent(content)
}

func (s *PgxStore) SaveDocumentConcepts(ctx context.Context, repositoryId, docId, docPath, content string, manifest ExtractedManifestResult) ([]SavedConceptNode, error) {
	if s == nil || s.pool == nil {
		return []SavedConceptNode{}, nil
	}
	return s.saveDocumentConceptsWithRunner(ctx, s.pool, repositoryId, docId, docPath, content, manifest)
}

func (s *PgxStore) saveDocumentConceptsWithRunner(ctx context.Context, runner PgRunner, repositoryId, docId, docPath, content string, manifest ExtractedManifestResult) ([]SavedConceptNode, error) {
	explicitConcepts := manifest.Concepts
	if len(explicitConcepts) == 0 && strings.TrimSpace(content) != "" {
		docLocale := s.resolveDocumentConceptLocaleWithRunner(ctx, runner, repositoryId, docId, content)
		explicitConcepts = concept.ExtractConceptsFromHeadings(content, docPath, docLocale)
	}
	manifestConcepts := PrepareManifestConcepts(explicitConcepts)
	if len(manifestConcepts) == 0 {
		if _, err := runner.Exec(ctx, `DELETE FROM "TutorialConceptNode" WHERE "documentId" = $1`, docId); err != nil {
			return nil, fmt.Errorf("clear empty concepts for doc %s: %w", docId, err)
		}
		return []SavedConceptNode{}, nil
	}

	queries := db.New(runner)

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
	s.refreshCanonicalNamesWithRunner(ctx, queries, repositoryId, affectedKeys)
	if err := s.syncManifestConceptRelationsWithRunner(ctx, runner, repositoryId, docId, saved, manifestConcepts, manifest.Relations); err != nil {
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
	if len(saved) == 0 || len(bindings) == 0 {
		return
	}
	type pendingBind struct {
		nodeID        string
		canonicalName string
	}
	upsertParams := make([]db.UpsertGlobalConceptBatchParams, 0, len(saved))
	pending := make([]pendingBind, 0, len(saved))
	for _, node := range saved {
		b, ok := bindings[node.Slug]
		if !ok || strings.TrimSpace(b.CanonicalName) == "" {
			continue
		}
		aliases := b.Aliases
		if aliases == nil {
			aliases = []string{}
		}
		upsertParams = append(upsertParams, db.UpsertGlobalConceptBatchParams{
			CanonicalName: b.CanonicalName,
			Aliases:       aliases,
			Description:   pgtype.Text{String: b.Description, Valid: b.Description != ""},
		})
		pending = append(pending, pendingBind{nodeID: node.ID, canonicalName: b.CanonicalName})
	}
	if len(upsertParams) == 0 {
		return
	}

	bindParams := make([]db.BindConceptGlobalIdBatchParams, 0, len(upsertParams))
	upsertRes := queries.UpsertGlobalConceptBatch(ctx, upsertParams)
	upsertRes.QueryRow(func(idx int, row db.UpsertGlobalConceptBatchRow, err error) {
		if err != nil {
			log.Printf("[store-ext] upsert global concept warning (%s): %v", pending[idx].canonicalName, err)
			return
		}
		bindParams = append(bindParams, db.BindConceptGlobalIdBatchParams{
			ID:              pending[idx].nodeID,
			GlobalConceptId: pgtype.Text{String: row.ID, Valid: true},
		})
	})
	_ = upsertRes.Close()

	if len(bindParams) == 0 {
		return
	}
	bindRes := queries.BindConceptGlobalIdBatch(ctx, bindParams)
	bindRes.Exec(func(idx int, err error) {
		if err != nil {
			log.Printf("[store-ext] bind global concept warning (%s -> %s): %v", bindParams[idx].ID, bindParams[idx].GlobalConceptId.String, err)
		}
	})
	_ = bindRes.Close()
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
			id, conceptName                           string
			chunkID, headingPath, principles, summary pgtype.Text
			subTopics, tags                           []string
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

func (s *PgxStore) syncManifestConceptRelationsWithRunner(ctx context.Context, runner PgRunner, repositoryId, docId string, saved []SavedConceptNode, concepts []ExtractedConcept, explicitRelations []ConceptRelation) error {
	inputs := BuildManifestConceptEdges(saved, concepts, explicitRelations)
	if len(inputs) == 0 {
		return nil
	}
	_, err := s.replaceLlmConceptEdgesWithRunner(ctx, runner, repositoryId, docId, inputs)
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

func (s *PgxStore) refreshCanonicalNamesWithRunner(ctx context.Context, queries *db.Queries, repositoryId string, keys map[string]bool) {
	if len(keys) == 0 || queries == nil {
		return
	}
	keyList := make([]string, 0, len(keys))
	for k := range keys {
		keyList = append(keyList, k)
	}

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
