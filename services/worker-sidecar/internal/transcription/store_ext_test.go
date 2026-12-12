package transcription

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/opengits/worker-sidecar/internal/chunker"
	"github.com/opengits/worker-sidecar/internal/cognitive"
)

func TestFormatQuizzesAndTakeaways(t *testing.T) {
	tests := []struct {
		name      string
		quizzes   []CompanionQuiz
		takeaways []string
		expectedQ string
		expectedT string
	}{
		{
			name:      "empty",
			quizzes:   nil,
			takeaways: nil,
			expectedQ: "",
			expectedT: "",
		},
		{
			name: "single quiz with explanation and takeaways",
			quizzes: []CompanionQuiz{
				{
					Question:     "What is Go?",
					Options:      []string{"Language", "Database"},
					CorrectIndex: 0,
					Explanation:  "Go is an open-source programming language.",
				},
			},
			takeaways: []string{"Fast compilation", "Concurrency built-in"},
			expectedQ: "【测验 1】What is Go?\n选项: Language | Database\n解析: Go is an open-source programming language.",
			expectedT: "【核心要点】\n- Fast compilation\n- Concurrency built-in",
		},
		{
			name: "quiz without explanation falls back to correctIndex",
			quizzes: []CompanionQuiz{
				{
					Question:     "Select 2",
					Options:      []string{"A", "B", "C"},
					CorrectIndex: 1,
				},
			},
			expectedQ: "【测验 1】Select 2\n选项: A | B | C\n解析: 答案序号: 1",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.quizzes != nil || tt.expectedQ != "" {
				gotQ := FormatQuizzes(tt.quizzes)
				assert.Equal(t, tt.expectedQ, gotQ)
			}
			if tt.takeaways != nil || tt.expectedT != "" {
				gotT := FormatTakeaways(tt.takeaways)
				assert.Equal(t, tt.expectedT, gotT)
			}
		})
	}
}

func TestApplyQuizzesAndTakeaways(t *testing.T) {
	tests := []struct {
		name      string
		concepts  []ExtractedConcept
		quizzes   []CompanionQuiz
		takeaways []string
		docPath   string
		verify    func(t *testing.T, res []ExtractedConcept)
	}{
		{
			name: "injects quiz into reflection concept when present",
			concepts: []ExtractedConcept{
				{ConceptName: "Arch", Category: "architecture"},
				{ConceptName: "Reflect", Category: "reflection", AuthorReflections: "Existing reflection"},
			},
			quizzes: []CompanionQuiz{
				{Question: "Q1", Options: []string{"A", "B"}, CorrectIndex: 0, Explanation: "Exp1"},
			},
			docPath: "guide/intro.md",
			verify: func(t *testing.T, res []ExtractedConcept) {
				t.Helper()
				require.Len(t, res, 2)
				assert.Equal(t, "Existing reflection\n\n【测验 1】Q1\n选项: A | B\n解析: Exp1", res[1].AuthorReflections)
			},
		},
		{
			name: "injects quiz into first concept when no reflection concept",
			concepts: []ExtractedConcept{
				{ConceptName: "Arch", Category: "architecture"},
			},
			quizzes: []CompanionQuiz{
				{Question: "Q1", Options: []string{"A", "B"}, CorrectIndex: 0, Explanation: "Exp1"},
			},
			docPath: "guide/intro.md",
			verify: func(t *testing.T, res []ExtractedConcept) {
				t.Helper()
				require.Len(t, res, 1)
				assert.Equal(t, "【测验 1】Q1\n选项: A | B\n解析: Exp1", res[0].AuthorReflections)
			},
		},
		{
			name:     "synthesizes reflection concept when concepts slice is empty",
			concepts: nil,
			quizzes: []CompanionQuiz{
				{Question: "Q1", Options: []string{"A", "B"}, CorrectIndex: 0, Explanation: "Exp1"},
			},
			docPath: "docs/intro.md",
			verify: func(t *testing.T, res []ExtractedConcept) {
				t.Helper()
				require.Len(t, res, 1)
				assert.Equal(t, "随堂自测", res[0].ConceptName)
				assert.Equal(t, "reflection", res[0].Category)
				assert.Equal(t, "docs-intro-md-随堂自测", res[0].Slug)
				assert.Contains(t, res[0].AuthorReflections, "【测验 1】Q1")
				assert.Equal(t, res[0].AuthorReflections, res[0].PrinciplesText)
			},
		},
		{
			name: "prepends takeaways to primary concept",
			concepts: []ExtractedConcept{
				{ConceptName: "Main", Category: "principle", AuthorReflections: "Existing note"},
			},
			takeaways: []string{"Point 1", "Point 2"},
			docPath:   "docs/intro.md",
			verify: func(t *testing.T, res []ExtractedConcept) {
				t.Helper()
				require.Len(t, res, 1)
				assert.Equal(t, "【核心要点】\n- Point 1\n- Point 2\n\nExisting note", res[0].AuthorReflections)
			},
		},
		{
			name:      "synthesizes primary concept for takeaways when concepts slice is empty",
			concepts:  nil,
			takeaways: []string{"Point A", "Point B"},
			docPath:   "chapter1/part2.md",
			verify: func(t *testing.T, res []ExtractedConcept) {
				t.Helper()
				require.Len(t, res, 1)
				assert.Equal(t, "核心要点", res[0].ConceptName)
				assert.Equal(t, "principle", res[0].Category)
				assert.Equal(t, "chapter1-part2-md-核心要点", res[0].Slug)
				assert.Equal(t, "Point A Point B", res[0].Summary)
				assert.Contains(t, res[0].AuthorReflections, "【核心要点】\n- Point A\n- Point B")
			},
		},
		{
			name:     "both quizzes and takeaways with empty concepts slice",
			concepts: nil,
			quizzes: []CompanionQuiz{
				{Question: "Q1", Options: []string{"A", "B"}, CorrectIndex: 0, Explanation: "Exp1"},
			},
			takeaways: []string{"Takeaway 1"},
			docPath:   "docs/guide.md",
			verify: func(t *testing.T, res []ExtractedConcept) {
				t.Helper()
				require.Len(t, res, 1)
				assert.Equal(t, "随堂自测", res[0].ConceptName)
				assert.Contains(t, res[0].AuthorReflections, "【核心要点】\n- Takeaway 1")
				assert.Contains(t, res[0].AuthorReflections, "【测验 1】Q1")
				assert.True(t, strings.HasPrefix(res[0].AuthorReflections, "【核心要点】\n- Takeaway 1\n\n【测验 1】Q1"))
			},
		},
		{
			name: "caps concepts at MAX_CONCEPTS_PER_DOC = 5",
			concepts: []ExtractedConcept{
				{ConceptName: "C1"}, {ConceptName: "C2"}, {ConceptName: "C3"},
				{ConceptName: "C4"}, {ConceptName: "C5"}, {ConceptName: "C6"},
			},
			docPath: "docs/huge.md",
			verify: func(t *testing.T, res []ExtractedConcept) {
				t.Helper()
				assert.Len(t, res, 5)
				assert.Equal(t, "C5", res[4].ConceptName)
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ApplyQuizzesAndTakeaways(tt.concepts, tt.quizzes, tt.takeaways, tt.docPath)
			tt.verify(t, got)
		})
	}
}

func TestResolveConceptChunkAnchorAndEnrich(t *testing.T) {
	h1 := "01_Overview"
	p1 := "docs#01_Overview"
	h2 := "General"
	p2 := "docs#General"
	h3 := "Architecture > Memory Pool"
	p3 := "docs#Architecture > Memory Pool"

	chunks := []docChunkRow{
		{ID: "c1", Heading: &h1, HeadingPath: &p1, Content: "Overview of the memory subsystem."},
		{ID: "c2", Heading: &h2, HeadingPath: &p2, Content: "This is general introduction anchor line."},
		{ID: "c3", Heading: &h3, HeadingPath: &p3, Content: strings.Repeat("Long content chunk. ", 200)},
	}

	tests := []struct {
		name         string
		concept      ExtractedConcept
		expectedCID  string
		expectedPath string
		expectedPrin string
	}{
		{
			name: "exact sourceHeading match",
			concept: ExtractedConcept{
				ConceptName:   "Overview",
				SourceHeading: "01_Overview",
				Summary:       "Subsystem overview",
			},
			expectedCID:  "c1",
			expectedPath: "docs#01_Overview",
			expectedPrin: "Overview of the memory subsystem.",
		},
		{
			name: "conceptName hierarchical suffix match",
			concept: ExtractedConcept{
				ConceptName: "Memory Pool",
				Summary:     "Pool summary",
			},
			expectedCID:  "c3",
			expectedPath: "docs#Architecture > Memory Pool",
			expectedPrin: string([]rune(chunks[2].Content)[:2000]),
		},
		{
			name: "anchorText match in General chunk",
			concept: ExtractedConcept{
				ConceptName: "Intro",
				AnchorText:  "general introduction anchor line",
				Summary:     "Intro summary",
			},
			expectedCID:  "c2",
			expectedPath: "docs#General",
			expectedPrin: "This is general introduction anchor line.",
		},
		{
			name: "conceptName substring in chunk content",
			concept: ExtractedConcept{
				ConceptName: "subsystem",
				Summary:     "Summary",
			},
			expectedCID:  "c1",
			expectedPath: "docs#01_Overview",
			expectedPrin: "Overview of the memory subsystem.",
		},
		{
			name: "unmatched concept retains summary",
			concept: ExtractedConcept{
				ConceptName: "Quantum Computing",
				Summary:     "Unmatched summary",
			},
			expectedCID:  "",
			expectedPath: "",
			expectedPrin: "Unmatched summary",
		},
		{
			name: "existing principlesText distinct from summary is preserved",
			concept: ExtractedConcept{
				ConceptName:    "Overview",
				SourceHeading:  "01_Overview",
				Summary:        "Summary",
				PrinciplesText: "Custom Principles",
			},
			expectedCID:  "c1",
			expectedPath: "docs#01_Overview",
			expectedPrin: "Custom Principles",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cid, path, matched := ResolveConceptChunkAnchor(tt.concept, chunks)
			if tt.expectedCID == "" {
				assert.Nil(t, cid)
			} else {
				require.NotNil(t, cid)
				assert.Equal(t, tt.expectedCID, *cid)
				if tt.expectedPath != "" {
					require.NotNil(t, path)
					assert.Equal(t, tt.expectedPath, *path)
				}
			}
			enriched := EnrichPrinciplesText(tt.concept, cid, matched)
			assert.Equal(t, tt.expectedPrin, enriched)
		})
	}
}

type mockFinalizeStore struct {
	contentLayers map[string]string
	attached      []string
	stamped       bool
	models        []string

	replaceChunksCalled bool
	replaceChunksErr    error

	metadataCalled bool
	metadataErr    error
	savedDocID     string
	savedSummary   string
}

func (m *mockFinalizeStore) UpsertContentLayer(_ context.Context, hash, _, _, _, _ string) (string, error) {
	if m.contentLayers == nil {
		m.contentLayers = make(map[string]string)
	}
	id := "cid-" + hash[:8]
	m.contentLayers[hash] = id
	return id, nil
}

func (m *mockFinalizeStore) AttachContentChunks(_ context.Context, contentId, _ string) error {
	m.attached = append(m.attached, contentId)
	return nil
}

func (m *mockFinalizeStore) DeleteLegacyChunks(_ context.Context, _ string) error {
	return nil
}

func (m *mockFinalizeStore) StampProcessed(_ context.Context, _, _ string, _ *string, _ *string, _, _ string, _ bool) (bool, error) {
	m.stamped = true
	return true, nil
}

func (m *mockFinalizeStore) RecordTranscriptionModel(_ context.Context, _, model string) error {
	m.models = append(m.models, model)
	return nil
}

func (m *mockFinalizeStore) RecordTranscriptionTokens(_ context.Context, _ string, _ int) error {
	return nil
}

func (m *mockFinalizeStore) ReplaceDocumentChunks(_ context.Context, _ string, chunks []chunker.MarkdownChunk, _ ReplaceChunksOpts) (int, error) {
	m.replaceChunksCalled = true
	if m.replaceChunksErr != nil {
		return 0, m.replaceChunksErr
	}
	return len(chunks), nil
}

func (m *mockFinalizeStore) UpdateDocumentSummary(_ context.Context, _, _ string) error {
	return nil
}

func (m *mockFinalizeStore) SaveDocumentConcepts(_ context.Context, _, _, _, _ string, _ ExtractedManifestResult) ([]SavedConceptNode, error) {
	return []SavedConceptNode{}, nil
}

func (m *mockFinalizeStore) SyncDocumentCooccurrenceEdges(_ context.Context, _, _ string) error {
	return nil
}

func (m *mockFinalizeStore) SyncDocumentCurriculumEdge(_ context.Context, _, _ string) error {
	return nil
}

func (m *mockFinalizeStore) SaveDocumentQuizzes(_ context.Context, _, _ string, _ []CompanionQuiz) error {
	return nil
}

func (m *mockFinalizeStore) StoreDocumentMetadata(_ context.Context, _, docId, _, _ string, _ ExtractedManifestResult, summary string) error {
	m.metadataCalled = true
	m.savedDocID = docId
	m.savedSummary = summary
	return m.metadataErr
}

type mockWebAPI struct {
	err error
}

func (w *mockWebAPI) Prepare(_ context.Context, _ string, _ string) (*PrepareResult, error) {
	return nil, nil
}
func (w *mockWebAPI) ValidateMdx(_ context.Context, _ string) (bool, string, error) {
	return true, "", nil
}
func (w *mockWebAPI) ExtractManifest(_ context.Context, _, _ string) (string, error) {
	return "", nil
}
func (w *mockWebAPI) Transform(_ context.Context, _, _, _ string, _ *string, _, _ string) (string, error) {
	return "", nil
}

type mockMetadataOnlyStore struct {
	contentLayers  map[string]string
	stamped        bool
	metadataCalled bool
}

func (m *mockMetadataOnlyStore) UpsertContentLayer(_ context.Context, hash, _, _, _, _ string) (string, error) {
	if m.contentLayers == nil {
		m.contentLayers = make(map[string]string)
	}
	id := "cid-" + hash[:8]
	m.contentLayers[hash] = id
	return id, nil
}
func (m *mockMetadataOnlyStore) AttachContentChunks(_ context.Context, _, _ string) error {
	return nil
}
func (m *mockMetadataOnlyStore) DeleteLegacyChunks(_ context.Context, _ string) error {
	return nil
}
func (m *mockMetadataOnlyStore) StampProcessed(_ context.Context, _, _ string, _ *string, _ *string, _, _ string, _ bool) (bool, error) {
	m.stamped = true
	return true, nil
}
func (m *mockMetadataOnlyStore) RecordTranscriptionModel(_ context.Context, _, _ string) error {
	return nil
}
func (m *mockMetadataOnlyStore) RecordTranscriptionTokens(_ context.Context, _ string, _ int) error {
	return nil
}
func (m *mockMetadataOnlyStore) UpdateDocumentSummary(_ context.Context, _, _ string) error {
	return nil
}
func (m *mockMetadataOnlyStore) SaveDocumentConcepts(_ context.Context, _, _, _, _ string, _ ExtractedManifestResult) ([]SavedConceptNode, error) {
	return []SavedConceptNode{}, nil
}
func (m *mockMetadataOnlyStore) SyncDocumentCooccurrenceEdges(_ context.Context, _, _ string) error {
	return nil
}
func (m *mockMetadataOnlyStore) SyncDocumentCurriculumEdge(_ context.Context, _, _ string) error {
	return nil
}
func (m *mockMetadataOnlyStore) SaveDocumentQuizzes(_ context.Context, _, _ string, _ []CompanionQuiz) error {
	return nil
}

func (m *mockMetadataOnlyStore) StoreDocumentMetadata(_ context.Context, _, _, _, _ string, _ ExtractedManifestResult, _ string) error {
	m.metadataCalled = true
	return nil
}

func TestFinalizeTranscriptionFailClosed(t *testing.T) {
	newPrep := func() *PrepareResult {
		p := &PrepareResult{}
		p.Doc.ID = "doc-123"
		p.Doc.Path = "docs/intro.md"
		p.Doc.RepositoryID = "repo-456"
		p.Chunker.MaxTokens = 1000
		p.Chunker.Overlap = 100
		p.Chunker.ParentTitle = "Parent"
		return p
	}

	tests := []struct {
		name           string
		prep           *PrepareResult
		content        string
		store          TranscriptionFinalizeStore
		storeSetup     func(s *mockFinalizeStore)
		expectStamped  bool
		expectMetadata bool
		expectErr      bool
	}{
		{
			name:           "直写成功：盖章与元数据全走 Go，零 web 兜底",
			prep:           newPrep(),
			content:        "# Introduction\n\nThis is content for testing.\n\n---\nsummary: Intro doc\n---\n",
			expectStamped:  true,
			expectMetadata: true,
		},
		{
			name:    "StoreDocumentMetadata 失败：显式报错（Fail-Closed，不退 Node）",
			prep:    newPrep(),
			content: "# Introduction\n\nThis is content for testing.",
			storeSetup: func(s *mockFinalizeStore) {
				s.metadataErr = errors.New("db error in metadata")
			},
			expectErr: true,
		},
		{
			name:    "ReplaceDocumentChunks 失败：显式报错（Fail-Closed）",
			prep:    newPrep(),
			content: "# Introduction\n\nThis is content for testing.",
			storeSetup: func(s *mockFinalizeStore) {
				s.replaceChunksErr = errors.New("db error in chunks")
			},
			expectErr: true,
		},
		{
			name:      "store 缺直写能力：显式报错（配置错误）",
			prep:      newPrep(),
			content:   "# Title\n\nContent for test",
			store:     &mockMetadataOnlyStore{},
			expectErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store := tt.store
			var finalizeMock *mockFinalizeStore
			if store == nil {
				finalizeMock = &mockFinalizeStore{}
				if tt.storeSetup != nil {
					tt.storeSetup(finalizeMock)
				}
				store = finalizeMock
			}

			err := finalizeTranscription(context.Background(), Config{DefaultBranch: "main"}, store, tt.prep, tt.content, "user-1", "test-model")
			if tt.expectErr {
				assert.Error(t, err)
				return
			}
			assert.NoError(t, err)
			if finalizeMock != nil {
				assert.True(t, finalizeMock.stamped)
				assert.True(t, finalizeMock.metadataCalled, "StoreDocumentMetadata should have been called")
				assert.Equal(t, tt.prep.Doc.ID, finalizeMock.savedDocID)
			}
		})
	}
}

func TestPrepareManifestConcepts_CleanAndUntruncated(t *testing.T) {
	tests := []struct {
		name     string
		concepts []ExtractedConcept
		verify   func(t *testing.T, got []ExtractedConcept)
	}{
		{
			name: "strips legacy quiz and takeaway blocks without truncating beyond 5",
			concepts: []ExtractedConcept{
				{ConceptName: "C1", AuthorReflections: "【核心要点】\n- x\n\nReal design insight\n\n【测验 1】Q?\n选项: A | B"},
				{ConceptName: "C2"},
				{ConceptName: "C3"},
				{ConceptName: "C4"},
				{ConceptName: "C5"},
				{ConceptName: "C6"},
				{ConceptName: "C7"},
			},
			verify: func(t *testing.T, got []ExtractedConcept) {
				require.Len(t, got, 7)
				assert.Equal(t, "Real design insight", got[0].AuthorReflections)
				assert.Equal(t, "C7", got[6].ConceptName)
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := PrepareManifestConcepts(tt.concepts)
			tt.verify(t, got)
		})
	}
}

func TestResolveConceptChunkAnchorWithFallback(t *testing.T) {
	strPtr := func(s string) *string { return &s }
	chunks := []DocChunkRow{
		{ID: "c-intro", Heading: strPtr("General"), HeadingPath: strPtr("doc.md#General"), Content: "Overview of this chapter."},
		{ID: "c-cas", Heading: strPtr("Content-Addressed Chunk Storage"), HeadingPath: strPtr("doc.md#cas"), Content: "Immutable contentId chunks prevent duplicate storage."},
		{ID: "c-zh", Heading: strPtr("异步事件循环与任务调度"), HeadingPath: strPtr("doc.md#loop"), Content: "后台事件循环协调器分配调度并发任务。"},
	}

	tests := []struct {
		name     string
		item     ExtractedConcept
		chunks   []DocChunkRow
		wantID   string
		wantPath string
	}{
		{
			name:     "exact MatchChunkAnchor wins when sourceHeading matches",
			item:     ExtractedConcept{ConceptName: "Chunk CAS", SourceHeading: "Content-Addressed Chunk Storage"},
			chunks:   chunks,
			wantID:   "c-cas",
			wantPath: "doc.md#cas",
		},
		{
			name:     "token overlap matches shifted English heading via camelCase/keywords",
			item:     ExtractedConcept{ConceptName: "ChunkStorageDeduplication", SourceHeading: "Duplicate Storage Architecture"},
			chunks:   chunks,
			wantID:   "c-cas",
			wantPath: "doc.md#cas",
		},
		{
			name:     "CJK bigram overlap matches shifted Chinese heading",
			item:     ExtractedConcept{ConceptName: "事件循环调度器", SourceHeading: "并发任务调度机制"},
			chunks:   chunks,
			wantID:   "c-zh",
			wantPath: "doc.md#loop",
		},
		{
			name:     "disjoint conceptual heading still anchors non-nil to real chunk when chunks exist",
			item:     ExtractedConcept{ConceptName: "Philosophy", SourceHeading: "Architectural Ethos"},
			chunks:   chunks,
			wantID:   "c-intro",
			wantPath: "doc.md#General",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cid, hp, mc := ResolveConceptChunkAnchorWithFallback(tt.item, tt.chunks)
			require.NotNil(t, cid)
			require.NotNil(t, hp)
			require.NotNil(t, mc)
			assert.Equal(t, tt.wantID, *cid)
			assert.Equal(t, tt.wantPath, *hp)
		})
	}
}

func TestDeriveEdges_CurriculumManifestAndCodeDep(t *testing.T) {
	t.Run("rich curriculum linking connects multiple earlier concepts without cycles", func(t *testing.T) {
		edges := DeriveRichCurriculumOrderEdges([]string{"c2", "c1", "c3"}, []string{"d2", "d1"})
		sources := make(map[string]int)
		for _, e := range edges {
			assert.Equal(t, "curriculum_order", e.Source)
			assert.Equal(t, "successor", e.Type)
			sources[e.SourceID]++
		}
		assert.Equal(t, 2, sources["c1"], "primary earlier concept links to all later concepts")
		assert.Equal(t, 1, sources["c2"], "secondary earlier concepts participate")
		assert.Equal(t, 1, sources["c3"])
	})

	t.Run("manifest explicit prerequisites and relations resolve across aliases and slugs", func(t *testing.T) {
		saved := []SavedConceptNode{
			{ID: "n1", Slug: "queue", ConceptName: "Work Queue"},
			{ID: "n2", Slug: "worker", ConceptName: "Worker Pool"},
		}
		concepts := []ExtractedConcept{
			{Slug: "queue", ConceptName: "Work Queue", CanonicalTerm: "Job Queue", Aliases: []string{"TaskQueue"}},
			{Slug: "worker", ConceptName: "Worker Pool", Prerequisites: []string{"TaskQueue"}},
		}
		rels := []ConceptRelation{
			{From: "Worker Pool", To: "Job Queue", Type: "depends_on", Evidence: "pulls from queue", Weight: 0.88},
		}
		out := BuildManifestConceptEdges(saved, concepts, rels)
		require.Len(t, out, 2)
		assert.Equal(t, "n1", out[0].FromID)
		assert.Equal(t, "n2", out[0].ToID)
		assert.Equal(t, "prerequisite", out[0].Type)
		assert.Equal(t, "n2", out[1].FromID)
		assert.Equal(t, "n1", out[1].ToID)
		assert.Equal(t, "depends_on", out[1].Type)
	})

	t.Run("code_dep edges connect chapters via RSG CallEdges ImportEdges and shared cluster", func(t *testing.T) {
		docFiles := map[string]CodeDepDocFiles{
			"doc-a": {DocumentID: "doc-a", DocPath: "01-api.md", ClusterKey: "runtime", Files: []string{"src/api.rs"}},
			"doc-b": {DocumentID: "doc-b", DocPath: "02-engine.md", ClusterKey: "runtime", Files: []string{"src/engine.rs"}},
			"doc-c": {DocumentID: "doc-c", DocPath: "03-store.md", ClusterKey: "storage", Files: []string{"src/store.rs"}},
		}
		concepts := []CodeDepConcept{
			{ID: "ca-1", DocumentID: "doc-a", ConceptName: "API Handler", HeadingPath: "01-api.md#api"},
			{ID: "cb-1", DocumentID: "doc-b", ConceptName: "Execution Engine", HeadingPath: "src/engine.rs#run"},
			{ID: "cc-1", DocumentID: "doc-c", ConceptName: "Storage Layer", HeadingPath: "03-store.md#store"},
		}
		graph := CodeDepArtifactInput{
			CallEdges: []cognitive.CallEdge{
				{CallerFile: "src/api.rs", CallerSymbol: "serve", CalleeFile: "src/engine.rs", CalleeSymbol: "run"},
			},
			Edges: []cognitive.SemanticGraphEdge{
				{Source: "src/engine.rs", Target: "src/store.rs"},
			},
		}
		out := DeriveCodeDepConceptEdges("doc-b", docFiles, concepts, graph)
		require.Len(t, out, 3)
		assert.Equal(t, "code_dep", out[0].Source)
		assert.Equal(t, "ca-1", out[0].SourceID)
		assert.Equal(t, "cb-1", out[0].TargetID)
		assert.Equal(t, "depends_on", out[0].Type)
		assert.Equal(t, "cb-1", out[1].SourceID)
		assert.Equal(t, "cc-1", out[1].TargetID)
		assert.Equal(t, "related", out[2].Type)
	})

	t.Run("code_dep edges ground chapter docs via headingPath source segments when docPath is chapters/*.mdx", func(t *testing.T) {
		docFiles := map[string]CodeDepDocFiles{
			"doc-ch1": {DocumentID: "doc-ch1", DocPath: "chapters/01.mdx", Files: []string{"chapters/01.mdx"}},
			"doc-ch3": {DocumentID: "doc-ch3", DocPath: "chapters/03.mdx", Files: []string{"chapters/03.mdx"}},
		}
		concepts := []CodeDepConcept{
			{ID: "c1", DocumentID: "doc-ch1", ConceptName: "Op/Event Protocol", HeadingPath: "第 1 章 > codex-rs/protocol/src/protocol.rs > 双队列协议"},
			{ID: "c3", DocumentID: "doc-ch3", ConceptName: "AgentControl", HeadingPath: "第 3 章 > codex-rs/core/src/agent/api.rs > 统一控制契约"},
		}
		graph := CodeDepArtifactInput{
			CallEdges: []cognitive.CallEdge{
				{CallerFile: "codex-rs/core/src/agent/api.rs", CallerSymbol: "spawn", CalleeFile: "codex-rs/protocol/src/protocol.rs", CalleeSymbol: "Op"},
			},
		}
		out := DeriveCodeDepConceptEdges("doc-ch3", docFiles, concepts, graph)
		require.Len(t, out, 1)
		assert.Equal(t, "code_dep", out[0].Source)
		assert.Equal(t, "c3", out[0].SourceID)
		assert.Equal(t, "c1", out[0].TargetID)
		assert.Equal(t, "depends_on", out[0].Type)
	})
}

type mockReanchorFinalizeStore struct {
	mockFinalizeStore
	order []string
}

func (m *mockReanchorFinalizeStore) AttachContentChunks(_ context.Context, contentId, _ string) error {
	m.order = append(m.order, "attach")
	m.attached = append(m.attached, contentId)
	return nil
}

func (m *mockReanchorFinalizeStore) DeleteLegacyChunks(_ context.Context, _ string) error {
	m.order = append(m.order, "deleteLegacy")
	return nil
}

func (m *mockReanchorFinalizeStore) StampProcessed(_ context.Context, _, _ string, _ *string, _ *string, _, _ string, _ bool) (bool, error) {
	m.order = append(m.order, "stamp")
	m.stamped = true
	return true, nil
}

func (m *mockReanchorFinalizeStore) ReanchorConceptChunks(_ context.Context, docID string) error {
	m.order = append(m.order, "reanchor:"+docID)
	return nil
}

func TestFinalizeCallsReanchorAfterStampAndDeleteLegacy(t *testing.T) {
	p := &PrepareResult{}
	p.Doc.ID = "doc-reanchor"
	p.Doc.Path = "docs/reanchor.md"
	p.Doc.RepositoryID = "repo-1"
	p.Chunker.MaxTokens = 1000
	p.Chunker.Overlap = 100

	store := &mockReanchorFinalizeStore{}
	err := finalizeTranscription(context.Background(), Config{DefaultBranch: "main"}, store, p, "# Title\n\nBody content", "u1", "m1")
	require.NoError(t, err)
	assert.Equal(t, []string{"attach", "stamp", "deleteLegacy", "reanchor:doc-reanchor"}, store.order)
}

func TestDeriveCodeDepConceptEdges_SymbolAnchoringAndIntraChapter(t *testing.T) {
	docFiles := map[string]CodeDepDocFiles{
		"doc-1": {Files: []string{"raft.go", "replication.go"}},
		"doc-2": {Files: []string{"fsm.go"}},
	}
	concepts := []CodeDepConcept{
		{ID: "c-lead", DocumentID: "doc-1", ConceptName: "Raft Overview", HeadingPath: "Intro"},
		{ID: "c-leader", DocumentID: "doc-1", ConceptName: "Leader Loop (runLeader)", HeadingPath: "State Machine"},
		{ID: "c-append", DocumentID: "doc-1", ConceptName: "Log Replication (appendEntries)", HeadingPath: "Replication"},
		{ID: "c-fsm", DocumentID: "doc-2", ConceptName: "FSM Apply (applyLog)", HeadingPath: "FSM"},
	}
	graph := CodeDepArtifactInput{
		CallEdges: []cognitive.CallEdge{
			// Intra-chapter explicit symbol call should emit c-leader -> c-append (not c-lead).
			{CallerFile: "raft.go", CallerSymbol: "runLeader", CalleeFile: "replication.go", CalleeSymbol: "appendEntries"},
			// Cross-chapter symbol call should bind c-append -> c-fsm.
			{CallerFile: "replication.go", CallerSymbol: "appendEntries", CalleeFile: "fsm.go", CalleeSymbol: "applyLog"},
			// Auxiliary test file call must be ignored.
			{CallerFile: "raft_test.go", CallerSymbol: "TestAppendEntries", CalleeFile: "fsm.go", CalleeSymbol: "applyLog"},
		},
	}

	edges := DeriveCodeDepConceptEdges("doc-1", docFiles, concepts, graph)
	edgePairs := make(map[string]bool, len(edges))
	for _, e := range edges {
		edgePairs[e.SourceID+"->"+e.TargetID] = true
	}
	assert.True(t, edgePairs["c-leader->c-append"], "intra-chapter explicit symbol call must produce directed edge")
	assert.True(t, edgePairs["c-append->c-fsm"], "cross-chapter explicit symbol call must bind exact concepts")
	assert.False(t, edgePairs["c-lead->c-fsm"], "fallback lead concept must not hijack exact symbol match")
}
