package transcription

import (
	"context"
	"fmt"
	"time"
	"unicode/utf8"

	"github.com/opengits/worker-sidecar/internal/atlas"
	"github.com/opengits/worker-sidecar/internal/chapter"
	"github.com/opengits/worker-sidecar/internal/cognitive"
	"github.com/opengits/worker-sidecar/internal/doc"
)

type PrepareResult = doc.PrepareResult
type ModuleCognition = cognitive.ModuleCognition
type ModuleGoldenSymbol = cognitive.ModuleGoldenSymbol

func BuildCognitiveScaffoldSection(cog ModuleCognition, teachingOrder int) string {
	return cognitive.BuildCognitiveScaffoldSection(cog, teachingOrder)
}

var presetTeachingDepth = doc.PresetTeachingDepth

type BodyDeps struct {
	Web                InternalWebAPI
	Llm                LlmGatewayAPI
	Store              BodyStore
	FinalizeStore      FinalizeStore
	PrepareFunc        func(ctx context.Context, docId string, userId string, opts doc.PrepareOptions) (*PrepareResult, error)
	OnIndexRefresh     func(repoId string)
	GoTransform        func(ctx context.Context, owner, repo, branch string, gitSha *string, path string) (string, error)
	GraphRepo          cognitive.GraphArtifactRepo
	AtlasStore         atlas.Store
	OnAtlasUpdated     func(owner, repo string)
	ExtractFileSymbols func(content, filePath string) []cognitive.SymbolEntry
	FetchCommitIntents func(ctx context.Context, owner, repo, ref string, files []string) []chapter.CommitIntent
}

type TranscriptionBodyDeps = BodyDeps

type InternalWebAPI interface {
	ValidateMdx(ctx context.Context, source string) (bool, string, error)
	ExtractManifest(ctx context.Context, content, path string) (string, error)
}

type LlmGatewayAPI interface {
	Complete(ctx context.Context, purpose string, variables map[string]any, userId *string) (LlmTextResult, error)
}

type BodyStore interface {
	CasProcessing(ctx context.Context, documentId string, allowProcessed bool) (bool, error)
	HeartbeatDocument(ctx context.Context, documentId string) error
	ClearProcessingStatus(ctx context.Context, documentId, status, message string) error
	CheckpointLoad(ctx context.Context, documentId, fingerprint string) (map[int]string, error)
	CheckpointSave(ctx context.Context, documentId, requestedBy, fingerprint string, index, total int, content string) error
	ClearCheckpoint(ctx context.Context, documentId string) error
	NotifyDone(ctx context.Context, documentId, userId string) error
	UpdateProgress(ctx context.Context, documentId string, step string, progress int) error
	GetUpstreamChapterPrecedents(ctx context.Context, repositoryId string, upstreamModules []string, maxTeachingOrder int) ([]UpstreamPrecedentItem, error)
}

// Optional extension interface implemented by PgxStore to read source-edition MDX without modifying BodyStore mocks.
type TranslatedSourceStore interface {
	GetTranslatedSourceDocument(ctx context.Context, sourceRepoID, docPath string) (content string, status string, err error)
}

// Optional extension interface recording the mother chapter's normalized SHA-256 on the translated repoProfile.
type TranslatedSourceHashRecorder interface {
	RecordTranslatedSourceHash(ctx context.Context, targetRepoID, docPath, sourceHash string) error
}

// SiblingChapterSnapshot carries a finalized preceding chapter's verified MDX for zero-materialization receipt derivation.
type SiblingChapterSnapshot struct {
	Path    string
	Title   string
	Content string
	Status  string
}

type SiblingBarrierState struct {
	QueuedSiblings    int
	RunningSiblings   int
	CompletedSiblings []SiblingChapterSnapshot
}

// Optional extension interface implemented by PgxStore so closing_synthesis waits for in-flight siblings and reads verified receipts.
type ChapterReceiptStore interface {
	InspectSiblingBarrier(ctx context.Context, repositoryId string, ownerUserId *string, currentDocId string) (SiblingBarrierState, error)
}

type BodyOutcome int

const (
	BodyDone BodyOutcome = iota
	BodyDeferred
	BodyFailed
)

const (
	bodyDone     = BodyDone
	bodyDeferred = BodyDeferred
	bodyFailed   = BodyFailed
)

type bodyOutcome = BodyOutcome

func RunBody(ctx context.Context, cfg Config, deps BodyDeps, jobId, documentId, requestedBy, optionsJSON string) (BodyOutcome, string) {
	coordinator := NewTranscriptionCoordinator(cfg, deps)
	return coordinator.Coordinate(ctx, jobId, documentId, requestedBy, optionsJSON)
}

func runTranscriptionBody(ctx context.Context, cfg Config, deps BodyDeps, jobId, documentId, requestedBy string) (BodyOutcome, string) {
	return RunBody(ctx, cfg, deps, jobId, documentId, requestedBy, "")
}

func FetchDocContent(ctx context.Context, cfg Config, deps BodyDeps, prep *PrepareResult) (string, error) {
	return fetchDocContent(ctx, cfg, deps, prep)
}

func fetchDocContent(ctx context.Context, cfg Config, deps BodyDeps, prep *PrepareResult) (string, error) {
	if deps.GoTransform == nil {
		return "", fmt.Errorf("go transform executor not configured")
	}
	return deps.GoTransform(ctx, prep.Doc.Repository.Owner, prep.Doc.Repository.Repo,
		prep.Doc.Repository.Branch, prep.Doc.Repository.GitSha, prep.Doc.Path)
}

func finalizeOptions(prep *PrepareResult, userId string) map[string]any {
	opts := map[string]any{"userId": userId}
	if v := prep.Effective.TargetLanguage; v != nil {
		opts["targetLanguage"] = *v
	}
	if v := prep.Effective.CustomPrompt; v != nil {
		opts["customPrompt"] = *v
	}
	if v := prep.Effective.TranscriptionPreset; v != nil {
		opts["transcriptionPreset"] = *v
	}
	if v := prep.Effective.StylePackId; v != nil {
		opts["stylePackId"] = *v
	}
	if v := prep.Effective.AICondensation; v != nil {
		opts["aiCondensation"] = *v
	}
	return opts
}

// JIT short-circuit applies only when content existed beforehand; freshly fetched source runs full enhancement.
func transcribeGoBody(ctx context.Context, deps BodyDeps, prep *PrepareResult, userId, content string, hadOriginal bool) (BodyOutcome, string, error) {
	reporter := newProgressReporter(deps.Store, prep.Doc.ID, 3*time.Second)
	reporter.Report(ctx, "正在准备转录材料...", 15, true)

	env := TranscriptionExecutionContext{
		Deps:        deps,
		Prep:        prep,
		RequestedBy: userId,
		Content:     content,
		HadOriginal: hadOriginal,
		Reporter:    reporter,
		GatewayVars: buildGatewayVars(prep),
	}

	dispatcher := DefaultTranscriptionStrategyDispatcher()
	return dispatcher.Dispatch(ctx, env)
}

func derefStrPtr(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func truncate(s string, n int) string {
	if n <= 0 {
		return ""
	}
	if len(s) <= n {
		return s
	}
	cut := n
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}
