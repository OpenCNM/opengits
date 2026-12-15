package transcription

import (
	"context"
	"fmt"
	"log"
	"slices"
	"strings"
	"unicode"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/opengits/worker-sidecar/internal/concept"
	"github.com/opengits/worker-sidecar/internal/mdpat"
	"github.com/opengits/worker-sidecar/internal/platform/db"
)

type CompanionQuiz = concept.CompanionQuiz
type ExtractedConcept = concept.ExtractedConcept
type ConceptRelation = concept.ConceptRelation
type ExtractedManifestResult = concept.ExtractedManifestResult
type ConceptSeed = concept.ConceptSeed
type DerivedEdge = concept.DerivedEdge
type ChunkAnchorCandidate = concept.ChunkAnchorCandidate
type ChunkAnchorMatch = concept.ChunkAnchorMatch

type ConceptReanchorStore interface {
	ReanchorConceptChunks(ctx context.Context, documentID string) error
}

func SlugifyConcept(name string) string      { return concept.SlugifyConcept(name) }
func NormalizeHeadingKey(text string) string { return concept.NormalizeHeadingKey(text) }
func MatchChunkAnchor(chunks []concept.ChunkAnchorCandidate, sourceHeading string) *concept.ChunkAnchorMatch {
	return concept.MatchChunkAnchor(chunks, sourceHeading)
}
func DeriveCooccurrenceEdges(concepts []concept.ConceptSeed) []concept.DerivedEdge {
	return concept.DeriveCooccurrenceEdges(concepts)
}
func DeriveCurriculumOrderEdges(orderedConceptIds [][]string) []concept.DerivedEdge {
	return concept.DeriveCurriculumOrderEdges(orderedConceptIds)
}

type SavedConceptNode struct {
	ID          string  `json:"id"`
	Slug        string  `json:"slug"`
	ChunkID     *string `json:"chunkId,omitempty"`
	ConceptName string  `json:"conceptName"`
}

type TranscriptionMetadataStore interface {
	UpdateDocumentSummary(ctx context.Context, docId, summary string) error
	SaveDocumentConcepts(ctx context.Context, repositoryId, docId, docPath, content string, manifest ExtractedManifestResult) ([]SavedConceptNode, error)
	SyncDocumentCooccurrenceEdges(ctx context.Context, repositoryId, docId string) error
	SyncDocumentCurriculumEdge(ctx context.Context, repositoryId, docId string) error
	SaveDocumentQuizzes(ctx context.Context, repositoryId, docId string, quizzes []CompanionQuiz) error
	StoreDocumentMetadata(ctx context.Context, repositoryId, docId, docPath, content string, manifest ExtractedManifestResult, summary string) error
}

type DocStore interface {
	ChunkWriteStore
	TranscriptionMetadataStore
	TranscriptionFinalizeStore
	GetDocumentRepositoryInfo(ctx context.Context, docId string) (repoId, docPath, branch string, err error)
}

const (
	legacyTakeawayPrefix = "【核心要点】"
	legacyQuizPrefix     = "【测验 "
)

func FormatQuizzes(quizzes []CompanionQuiz) string {
	if len(quizzes) == 0 {
		return ""
	}
	parts := make([]string, len(quizzes))
	for idx, q := range quizzes {
		explanation := q.Explanation
		if explanation == "" {
			explanation = fmt.Sprintf("答案序号: %d", q.CorrectIndex)
		}
		parts[idx] = fmt.Sprintf(legacyQuizPrefix+"%d】%s\n选项: %s\n解析: %s",
			idx+1, q.Question, strings.Join(q.Options, " | "), explanation)
	}
	return strings.Join(parts, "\n\n")
}

func FormatTakeaways(takeaways []string) string {
	if len(takeaways) == 0 {
		return ""
	}
	return fmt.Sprintf(legacyTakeawayPrefix+"\n- %s", strings.Join(takeaways, "\n- "))
}

func ApplyQuizzesAndTakeaways(concepts []ExtractedConcept, quizzes []CompanionQuiz, takeaways []string, docPath string) []ExtractedConcept {
	manifestConcepts := make([]ExtractedConcept, len(concepts))
	copy(manifestConcepts, concepts)

	if len(quizzes) > 0 {
		quizFormatted := FormatQuizzes(quizzes)
		foundReflection := false
		for i := range manifestConcepts {
			if manifestConcepts[i].Category == "reflection" {
				manifestConcepts[i].AuthorReflections = appendAuthorReflections(manifestConcepts[i].AuthorReflections, quizFormatted)
				foundReflection = true
				break
			}
		}
		if !foundReflection {
			if len(manifestConcepts) > 0 {
				manifestConcepts[0].AuthorReflections = appendAuthorReflections(manifestConcepts[0].AuthorReflections, quizFormatted)
			} else {
				syntheticName := "随堂自测"
				pathSlug := mdpat.Slugify(docPath)
				manifestConcepts = append(manifestConcepts, ExtractedConcept{
					ConceptName:       syntheticName,
					Slug:              fmt.Sprintf("%s-%s", pathSlug, syntheticName),
					Category:          "reflection",
					PrinciplesText:    quizFormatted,
					AuthorReflections: quizFormatted,
					SopSteps:          []string{},
					Summary:           "伴生随堂自测与概念辨析",
					SubTopics:         []string{"reflection"},
					Tags:              []string{"quiz", "reflection"},
					SourceHeading:     syntheticName,
					AnchorText:        syntheticName,
				})
			}
		}
	}

	if len(takeaways) > 0 {
		takeawayText := FormatTakeaways(takeaways)
		if len(manifestConcepts) > 0 {
			if manifestConcepts[0].AuthorReflections != "" {
				manifestConcepts[0].AuthorReflections = takeawayText + "\n\n" + manifestConcepts[0].AuthorReflections
			} else {
				manifestConcepts[0].AuthorReflections = takeawayText
			}
		} else {
			syntheticName := "核心要点"
			pathSlug := mdpat.Slugify(docPath)
			manifestConcepts = append(manifestConcepts, ExtractedConcept{
				ConceptName:       syntheticName,
				Slug:              fmt.Sprintf("%s-%s", pathSlug, syntheticName),
				Category:          "principle",
				PrinciplesText:    takeawayText,
				AuthorReflections: takeawayText,
				SopSteps:          []string{},
				Summary:           strings.Join(takeaways, " "),
				SubTopics:         []string{"takeaways"},
				Tags:              []string{"takeaways", "principle"},
				SourceHeading:     syntheticName,
				AnchorText:        syntheticName,
			})
		}
	}

	if len(manifestConcepts) > 5 {
		manifestConcepts = manifestConcepts[:5]
	}

	return manifestConcepts
}

func stripLegacyReflectionBlocks(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	parts := strings.Split(trimmed, "\n\n")
	kept := make([]string, 0, len(parts))
	for _, p := range parts {
		s := strings.TrimSpace(p)
		if s == "" || strings.HasPrefix(s, legacyTakeawayPrefix) || strings.HasPrefix(s, legacyQuizPrefix) {
			continue
		}
		kept = append(kept, s)
	}
	return strings.Join(kept, "\n\n")
}

// PrepareManifestConcepts normalizes concept copies for DB persistence without injecting
// quiz/takeaway blocks into authorReflections or truncating beyond 5 items.
func PrepareManifestConcepts(concepts []ExtractedConcept) []ExtractedConcept {
	out := make([]ExtractedConcept, 0, len(concepts))
	for _, c := range concepts {
		cp := c
		cp.AuthorReflections = stripLegacyReflectionBlocks(c.AuthorReflections)
		cp.SopSteps = slices.Clone(c.SopSteps)
		cp.SubTopics = slices.Clone(c.SubTopics)
		cp.Tags = slices.Clone(c.Tags)
		cp.Aliases = slices.Clone(c.Aliases)
		cp.Prerequisites = slices.Clone(c.Prerequisites)
		out = append(out, cp)
	}
	return out
}

type DocChunkRow struct {
	ID          string
	Heading     *string
	HeadingPath *string
	Content     string
}

type docChunkRow = DocChunkRow

func ResolveConceptChunkAnchor(item ExtractedConcept, chunks []DocChunkRow) (chunkID *string, headingPath *string, matchedChunk *DocChunkRow) {
	candidates := make([]ChunkAnchorCandidate, len(chunks))
	for i, c := range chunks {
		candidates[i] = ChunkAnchorCandidate{
			ID:          c.ID,
			Heading:     c.Heading,
			HeadingPath: c.HeadingPath,
		}
	}

	if item.SourceHeading != "" {
		if hit := MatchChunkAnchor(candidates, item.SourceHeading); hit != nil {
			for i := range chunks {
				if chunks[i].ID == hit.ID {
					return &hit.ID, hit.HeadingPath, &chunks[i]
				}
			}
			return &hit.ID, hit.HeadingPath, nil
		}
	}

	if item.ConceptName != "" {
		if hit := MatchChunkAnchor(candidates, item.ConceptName); hit != nil {
			for i := range chunks {
				if chunks[i].ID == hit.ID {
					return &hit.ID, hit.HeadingPath, &chunks[i]
				}
			}
			return &hit.ID, hit.HeadingPath, nil
		}
	}

	if item.AnchorText != "" {
		anchorRunes := []rune(item.AnchorText)
		if len(anchorRunes) > 60 {
			anchorRunes = anchorRunes[:60]
		}
		anchor := string(anchorRunes)
		for i := range chunks {
			h := ""
			if chunks[i].Heading != nil {
				h = *chunks[i].Heading
			}
			if NormalizeHeadingKey(h) == "general" && strings.Contains(chunks[i].Content, anchor) {
				return &chunks[i].ID, chunks[i].HeadingPath, &chunks[i]
			}
		}
		for i := range chunks {
			if strings.Contains(chunks[i].Content, anchor) {
				return &chunks[i].ID, chunks[i].HeadingPath, &chunks[i]
			}
		}
	}

	if len([]rune(item.ConceptName)) >= 2 {
		for i := range chunks {
			if strings.Contains(chunks[i].Content, item.ConceptName) {
				return &chunks[i].ID, chunks[i].HeadingPath, &chunks[i]
			}
		}
	}

	return nil, nil, nil
}

func effectiveChunkHeadingPath(c *DocChunkRow) *string {
	if c == nil {
		return nil
	}
	if c.HeadingPath != nil && strings.TrimSpace(*c.HeadingPath) != "" {
		return c.HeadingPath
	}
	if c.Heading != nil && strings.TrimSpace(*c.Heading) != "" {
		h := strings.TrimSpace(*c.Heading)
		return &h
	}
	return nil
}

func isCJKScriptRune(r rune) bool {
	return unicode.Is(unicode.Han, r) || unicode.Is(unicode.Hiragana, r) || unicode.Is(unicode.Katakana, r) || unicode.Is(unicode.Hangul, r)
}

func flushWordTokens(word []rune, dst map[string]struct{}) {
	if len(word) < 2 {
		return
	}
	full := strings.ToLower(string(word))
	dst[full] = struct{}{}
	// Split camelCase/PascalCase runs into sub-tokens so symbol concepts match prose headings.
	start := 0
	for i := 1; i < len(word); i++ {
		prevLower := unicode.IsLower(word[i-1]) || unicode.IsDigit(word[i-1])
		curUpper := unicode.IsUpper(word[i])
		nextLower := i+1 < len(word) && unicode.IsLower(word[i+1])
		acronymsBreak := unicode.IsUpper(word[i-1]) && curUpper && nextLower
		if (prevLower && curUpper) || acronymsBreak {
			if i-start >= 2 {
				dst[strings.ToLower(string(word[start:i]))] = struct{}{}
			}
			start = i
		}
	}
	if start > 0 && len(word)-start >= 2 {
		dst[strings.ToLower(string(word[start:]))] = struct{}{}
	}
}

func flushCJKTokens(run []rune, dst map[string]struct{}) {
	if len(run) == 0 {
		return
	}
	if len(run) == 1 {
		dst[string(run)] = struct{}{}
		return
	}
	for i := 0; i+1 < len(run); i++ {
		dst[string(run[i:i+2])] = struct{}{}
	}
}

func extractConceptMatchTokens(text string) map[string]struct{} {
	tokens := make(map[string]struct{})
	var wordRun []rune
	var cjkRun []rune
	for _, r := range text {
		switch {
		case isCJKScriptRune(r):
			flushWordTokens(wordRun, tokens)
			wordRun = wordRun[:0]
			cjkRun = append(cjkRun, r)
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			flushCJKTokens(cjkRun, tokens)
			cjkRun = cjkRun[:0]
			wordRun = append(wordRun, r)
		default:
			flushWordTokens(wordRun, tokens)
			wordRun = wordRun[:0]
			flushCJKTokens(cjkRun, tokens)
			cjkRun = cjkRun[:0]
		}
	}
	flushWordTokens(wordRun, tokens)
	flushCJKTokens(cjkRun, tokens)
	return tokens
}

func countTokenOverlap(query, target map[string]struct{}) int {
	if len(query) == 0 || len(target) == 0 {
		return 0
	}
	hits := 0
	for tok := range query {
		if _, ok := target[tok]; ok {
			hits++
		}
	}
	return hits
}

func scoreChunkOverlap(item ExtractedConcept, chunk DocChunkRow) int {
	anchorParts := []string{item.SourceHeading, item.ConceptName, item.CanonicalTerm}
	anchorParts = append(anchorParts, item.Aliases...)
	anchorTokens := extractConceptMatchTokens(strings.Join(anchorParts, " "))

	contextParts := []string{item.Summary}
	contextParts = append(contextParts, item.SubTopics...)
	contextParts = append(contextParts, item.Tags...)
	contextTokens := extractConceptMatchTokens(strings.Join(contextParts, " "))

	var headingParts []string
	rawHeading := ""
	if chunk.Heading != nil {
		rawHeading = *chunk.Heading
		headingParts = append(headingParts, rawHeading)
	}
	if chunk.HeadingPath != nil {
		headingParts = append(headingParts, *chunk.HeadingPath)
	}
	headingText := strings.Join(headingParts, " ")
	headingTokens := extractConceptMatchTokens(headingText)
	contentTokens := extractConceptMatchTokens(chunk.Content)

	score := countTokenOverlap(anchorTokens, headingTokens)*5 +
		countTokenOverlap(contextTokens, headingTokens)*2 +
		countTokenOverlap(anchorTokens, contentTokens)*2 +
		countTokenOverlap(contextTokens, contentTokens)

	// Guard normalized key checks against empty strings so empty NormalizeHeadingKey never matches everything.
	headingNorm := NormalizeHeadingKey(headingText)
	contentNorm := NormalizeHeadingKey(chunk.Content)
	for _, needle := range []string{item.SourceHeading, item.ConceptName, item.CanonicalTerm} {
		nk := NormalizeHeadingKey(needle)
		if len([]rune(nk)) < 2 {
			continue
		}
		if headingNorm != "" && (strings.Contains(headingNorm, nk) || strings.Contains(nk, headingNorm)) {
			score += 8
		} else if contentNorm != "" && strings.Contains(contentNorm, nk) {
			score += 4
		}
	}

	if score > 0 && NormalizeHeadingKey(rawHeading) != "general" {
		score++
	}
	return score
}

// ResolveConceptChunkAnchorWithFallback keeps exact MatchChunkAnchor precedence and falls back
// deterministically via token overlap (and first real chunk) when chunks exist so chunkId is not orphaned.
func ResolveConceptChunkAnchorWithFallback(item ExtractedConcept, chunks []DocChunkRow) (chunkID *string, headingPath *string, matchedChunk *DocChunkRow) {
	if cid, hp, mc := ResolveConceptChunkAnchor(item, chunks); cid != nil {
		if hp == nil {
			hp = effectiveChunkHeadingPath(mc)
		}
		return cid, hp, mc
	}
	if len(chunks) == 0 {
		return nil, nil, nil
	}

	bestIdx := -1
	bestScore := 0
	for i := range chunks {
		if score := scoreChunkOverlap(item, chunks[i]); score > bestScore {
			bestScore = score
			bestIdx = i
		}
	}
	if bestIdx >= 0 {
		chosen := &chunks[bestIdx]
		return &chosen.ID, effectiveChunkHeadingPath(chosen), chosen
	}

	if strings.TrimSpace(item.ConceptName) == "" && strings.TrimSpace(item.SourceHeading) == "" {
		return nil, nil, nil
	}
	for i := range chunks {
		if strings.TrimSpace(chunks[i].Content) != "" {
			chosen := &chunks[i]
			return &chosen.ID, effectiveChunkHeadingPath(chosen), chosen
		}
	}
	chosen := &chunks[0]
	return &chosen.ID, effectiveChunkHeadingPath(chosen), chosen
}

func EnrichPrinciplesText(item ExtractedConcept, chunkID *string, matchedChunk *DocChunkRow) string {
	principlesText := item.PrinciplesText
	if chunkID != nil && (principlesText == "" || principlesText == item.Summary) {
		if matchedChunk != nil && matchedChunk.Content != "" {
			runes := []rune(matchedChunk.Content)
			if len(runes) > 2000 {
				runes = runes[:2000]
			}
			principlesText = string(runes)
		}
	}
	if principlesText == "" {
		if item.Summary != "" {
			principlesText = item.Summary
		} else {
			principlesText = item.ConceptName
		}
	}
	return principlesText
}

func updateDocumentSummaryWithRunner(ctx context.Context, queries *db.Queries, docId, summary string) error {
	trimmed := strings.TrimSpace(summary)
	if trimmed == "" || queries == nil {
		return nil
	}
	return queries.TranscriptionUpdateDocumentSummary(ctx, db.TranscriptionUpdateDocumentSummaryParams{
		Summary: pgtype.Text{String: trimmed, Valid: true},
		ID:      docId,
	})
}

func (s *PgxStore) UpdateDocumentSummary(ctx context.Context, docId, summary string) error {
	return updateDocumentSummaryWithRunner(ctx, s.queries, docId, summary)
}

// Falls back to markdown heading extraction when explicit manifest concepts are absent.

func (s *PgxStore) StoreDocumentMetadata(ctx context.Context, repositoryId, docId, docPath, content string, manifest ExtractedManifestResult, summary string) error {
	if s == nil || s.pool == nil {
		return nil
	}
	return StoreDocumentMetadataWithRunner(ctx, s, s.pool, repositoryId, docId, docPath, content, manifest, summary, false)
}

// StoreDocumentMetadataWithRunner persists summary, concepts, edges, and quizzes on a caller runner (pool or active pgx.Tx).
// When strictTx is true, edge persistence errors fail closed instead of warning so the surrounding transaction rolls back atomically.
func StoreDocumentMetadataWithRunner(ctx context.Context, s *PgxStore, runner PgRunner, repositoryId, docId, docPath, content string, manifest ExtractedManifestResult, summary string, strictTx bool) error {
	if runner == nil {
		return fmt.Errorf("store document metadata: runner is nil")
	}
	queries := db.New(runner)
	if summary != "" {
		if err := updateDocumentSummaryWithRunner(ctx, queries, docId, summary); err != nil {
			if strictTx {
				return fmt.Errorf("update document summary: %w", err)
			}
			log.Printf("[store-ext] UpdateDocumentSummary warning for %s: %v", docId, err)
		}
	}
	if _, err := s.saveDocumentConceptsWithRunner(ctx, runner, repositoryId, docId, docPath, content, manifest); err != nil {
		return fmt.Errorf("save concepts: %w", err)
	}
	if err := s.syncDocumentCooccurrenceEdgesWithRunner(ctx, runner, repositoryId, docId); err != nil {
		if strictTx {
			return fmt.Errorf("sync cooccurrence edges: %w", err)
		}
		log.Printf("[store-ext] SyncDocumentCooccurrenceEdges warning for %s: %v", docId, err)
	}
	if err := s.syncDocumentCurriculumEdgeWithRunner(ctx, runner, repositoryId, docId, strictTx); err != nil {
		if strictTx {
			return fmt.Errorf("sync curriculum edges: %w", err)
		}
		log.Printf("[store-ext] SyncDocumentCurriculumEdge warning for %s: %v", docId, err)
	}
	if err := s.syncDocumentCodeDepEdgesWithRunner(ctx, runner, repositoryId, docId); err != nil {
		if strictTx {
			return fmt.Errorf("sync code dep edges: %w", err)
		}
		log.Printf("[store-ext] SyncDocumentCodeDepEdges warning for %s: %v", docId, err)
	}
	if err := saveDocumentQuizzesWithRunner(ctx, queries, repositoryId, docId, manifest.Quizzes); err != nil {
		if strictTx {
			return fmt.Errorf("save quizzes: %w", err)
		}
		log.Printf("[store-ext] SaveDocumentQuizzes warning for %s: %v", docId, err)
	}
	return nil
}

func saveDocumentQuizzesWithRunner(ctx context.Context, queries *db.Queries, repositoryId, docId string, quizzes []CompanionQuiz) error {
	if len(quizzes) == 0 || queries == nil {
		return nil
	}
	if err := queries.DeleteDocumentQuizzes(ctx, docId); err != nil {
		return fmt.Errorf("clear chapter quizzes: %w", err)
	}
	params := make([]db.InsertChapterQuizBatchParams, len(quizzes))
	for idx, q := range quizzes {
		params[idx] = db.InsertChapterQuizBatchParams{
			DocumentId:   docId,
			RepositoryId: repositoryId,
			Question:     q.Question,
			Options:      q.Options,
			CorrectIndex: int32(q.CorrectIndex),
			Column6:      q.Explanation,
			Order:        int32(idx),
		}
	}
	var firstErr error
	batchRes := queries.InsertChapterQuizBatch(ctx, params)
	batchRes.Exec(func(idx int, err error) {
		if err != nil && firstErr == nil {
			firstErr = fmt.Errorf("insert chapter quiz %d: %w", idx, err)
		}
	})
	_ = batchRes.Close()
	return firstErr
}

func (s *PgxStore) SaveDocumentQuizzes(ctx context.Context, repositoryId, docId string, quizzes []CompanionQuiz) error {
	return saveDocumentQuizzesWithRunner(ctx, s.queries, repositoryId, docId, quizzes)
}

func (s *PgxStore) GetDocumentRepositoryInfo(ctx context.Context, docId string) (repoId, docPath, branch string, err error) {
	row, err := s.queries.TranscriptionGetDocumentRepositoryInfo(ctx, docId)
	if err != nil {
		return "", "", "", err
	}
	return row.RepositoryId, row.Path, row.Branch, nil
}
