package transcription

import (
	"context"
	"fmt"
	"log"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/opengits/worker-sidecar/internal/chunker"
	"github.com/opengits/worker-sidecar/internal/concept"
	"github.com/opengits/worker-sidecar/internal/doc"
	"github.com/opengits/worker-sidecar/internal/mdpat"
	"github.com/opengits/worker-sidecar/internal/pipeline"
)

const DefaultAiModel = "qwen3.6-flash"

type FinalizeStore interface {
	UpsertContentLayer(ctx context.Context, contentHash, requestFingerprint, content, lang, model string) (string, error)
	AttachContentChunks(ctx context.Context, contentId, documentId string) error
	DeleteLegacyChunks(ctx context.Context, documentId string) error
	StampProcessed(ctx context.Context, documentId, content string, contentId *string, gitSha *string, model, generationLevel string, dualWrite bool) (bool, error)
	RecordTranscriptionModel(ctx context.Context, repositoryId, model string) error
	RecordTranscriptionTokens(ctx context.Context, repositoryId string, tokens int) error
}

type TitleSyncStore interface {
	SyncChapterTitleFromContent(ctx context.Context, documentId, title string) error
}

type TranscriptionFinalizeStore = FinalizeStore

func normalizeContentLang(raw string) string {
	return mdpat.NormalizeContentLang(raw)
}

func normalizeContentHash(content, lang string) string {
	return mdpat.ComputeContentHash(content, lang)
}

func Finalize(ctx context.Context, cfg Config, store FinalizeStore, prep *doc.PrepareResult, finalContent, userId, model string) error {
	manifest := concept.ExtractConceptManifest(finalContent, prep.Doc.Path)
	finalContent = manifest.CleanContent

	// Rejects empty or raw-JSON final outputs fail-closed so broken outputs are never marked PROCESSED.
	if strings.TrimSpace(finalContent) == "" {
		return fmt.Errorf("generated content is empty; refusing to mark PROCESSED: %s", prep.Doc.Path)
	}

	if pipeline.HasUnpeeledJSONShell(finalContent) {
		return fmt.Errorf("generated content contains unpeeled JSON container; refusing to mark PROCESSED: %s", prep.Doc.Path)
	}

	chunks := chunkInProcess(cfg, prep, finalContent)

	metaStore, hasMS := store.(TranscriptionMetadataStore)
	chunkStore, hasCS := store.(ChunkWriteStore)
	hasContent := strings.TrimSpace(finalContent) != ""
	if !hasMS || (hasContent && !hasCS) {
		return fmt.Errorf("finalize store lacks direct-write capability (metadata=%v, chunks=%v)", hasMS, hasCS)
	}
	if len(chunks) == 0 && hasContent {
		return fmt.Errorf("in-process chunking produced no chunks for non-empty content: %s", prep.Doc.Path)
	}
	if len(chunks) > 0 {
		if _, err := chunkStore.ReplaceDocumentChunks(ctx, prep.Doc.ID, chunks, ReplaceChunksOpts{
			DocPath:           prep.Doc.Path,
			DefaultBranch:     cfg.DefaultBranch,
			BlueprintRole:     chunker.DeriveDocumentRole(finalContent),
			StageForCASCommit: true,
		}); err != nil {
			return fmt.Errorf("direct ReplaceDocumentChunks failed for %s: %w", prep.Doc.Path, err)
		}
	}
	summary := strings.TrimSpace(manifest.Summary)
	if summary == "" && len(manifest.Takeaways) > 0 {
		summary = strings.TrimSpace(strings.Join(manifest.Takeaways, " "))
	}
	if err := metaStore.StoreDocumentMetadata(ctx, repoIdOf(prep), prep.Doc.ID, prep.Doc.Path, finalContent, manifest, summary); err != nil {
		return fmt.Errorf("direct StoreDocumentMetadata failed for %s: %w", prep.Doc.Path, err)
	}

	if model == "" && !isZeroLlmOriginalPassThrough(prep) {
		model = DefaultAiModel
	}

	lang := normalizeContentLang(derefStrPtr(prep.Effective.TargetLanguage))
	contentHash := normalizeContentHash(finalContent, lang)

	var contentId string
	var stamped bool
	var committedAtomic bool
	// Degraded outputs skip the shared content layer so fallback content is never pinned and reused by fingerprint.
	if !prep.ContentDegraded {
		if poolProvider, ok := store.(interface{ Pool() *pgxpool.Pool }); ok && poolProvider.Pool() != nil {
			for attempt := 0; attempt < 2; attempt++ {
				id, err := store.UpsertContentLayer(ctx, contentHash, prep.Fingerprint, finalContent, lang, model)
				if err != nil {
					log.Printf("[transcription-finalize] content layer skipped for %s: %v", prep.Doc.Path, err)
					contentId = ""
					break
				}
				var casErr error
				stamped, casErr = doc.CommitCASProcessedTx(ctx, poolProvider.Pool(), doc.CommitCASProcessedParams{
					DocumentID:      prep.Doc.ID,
					DonorDocumentID: prep.Doc.ID,
					ContentID:       id,
					Content:         finalContent,
					GitSha:          prep.Doc.Repository.GitSha,
					Model:           model,
					GenerationLevel: prep.GenerationLevel,
					DualWrite:       cfg.ContentDualWrite,
				})
				if casErr != nil {
					if attempt == 0 && isForeignKeyViolation(casErr) {
						continue
					}
					return fmt.Errorf("cas commit: %w", casErr)
				}
				contentId = id
				committedAtomic = true
				break
			}
		} else {
			for attempt := 0; attempt < 2; attempt++ {
				id, err := store.UpsertContentLayer(ctx, contentHash, prep.Fingerprint, finalContent, lang, model)
				if err != nil {
					log.Printf("[transcription-finalize] content layer skipped for %s: %v", prep.Doc.Path, err)
					contentId = ""
					break
				}
				if err := store.AttachContentChunks(ctx, id, prep.Doc.ID); err != nil {
					if attempt == 0 && isForeignKeyViolation(err) {
						continue
					}
					log.Printf("[transcription-finalize] attach skipped for %s: %v", prep.Doc.Path, err)
					contentId = ""
					break
				}
				contentId = id
				break
			}
		}
	} else {
		log.Printf("[transcription-finalize] degraded content skips content layer for %s (fingerprint pinning suppressed)", prep.Doc.Path)
	}

	if !committedAtomic {
		var cidPtr *string
		if contentId != "" {
			cidPtr = &contentId
		}
		// Stamp before deleting legacy chunks so CAS misses never orphan active chapters.
		var err error
		stamped, err = store.StampProcessed(ctx, prep.Doc.ID, finalContent, cidPtr, prep.Doc.Repository.GitSha, model, prep.GenerationLevel, cfg.ContentDualWrite)
		if err != nil {
			return fmt.Errorf("stamp: %w", err)
		}
	}
	if !stamped {
		log.Printf("[transcription-finalize] stamp CAS miss, concurrent swap won for %s", prep.Doc.Path)
	}

	if stamped {
		if !committedAtomic && !cfg.ContentDualWrite && contentId != "" {
			if err := store.DeleteLegacyChunks(ctx, prep.Doc.ID); err != nil {
				return fmt.Errorf("delete legacy chunks: %w", err)
			}
		}
		if reanchorStore, ok := store.(ConceptReanchorStore); ok {
			if err := reanchorStore.ReanchorConceptChunks(ctx, prep.Doc.ID); err != nil {
				log.Printf("[transcription-finalize] concept reanchor skipped for %s: %v", prep.Doc.Path, err)
			}
		}
		if syncStore, ok := store.(TitleSyncStore); ok {
			lang := normalizeContentLang(derefStrPtr(prep.Effective.TargetLanguage))
			if h1 := mdpat.FirstAtxHeading(finalContent); mdpat.UsableChapterH1(h1, mdpat.RequireCJKTitle(lang)) {
				if err := syncStore.SyncChapterTitleFromContent(ctx, prep.Doc.ID, h1); err != nil {
					log.Printf("[transcription-finalize] title sync skipped for %s: %v", prep.Doc.Path, err)
				}
			}
		}
	}

	_ = store.RecordTranscriptionModel(ctx, repoIdOf(prep), model)
	tokens := prep.TokensUsed
	if tokens <= 0 && prep.Usage.TotalTokens > 0 {
		tokens = prep.Usage.TotalTokens
	}
	if tokens > 0 {
		_ = store.RecordTranscriptionTokens(ctx, repoIdOf(prep), tokens)
	}
	return nil
}

func finalizeTranscription(ctx context.Context, cfg Config, store FinalizeStore, prep *doc.PrepareResult, finalContent, userId, model string) error {
	return Finalize(ctx, cfg, store, prep, finalContent, userId, model)
}

func isForeignKeyViolation(err error) bool {
	return err != nil && strings.Contains(err.Error(), "23503")
}

func chunkInProcess(cfg Config, prep *doc.PrepareResult, finalContent string) (chunks []chunker.MarkdownChunk) {
	if strings.TrimSpace(finalContent) == "" {
		return nil
	}
	defer func() {
		if r := recover(); r != nil {
			log.Printf("[transcription-finalize] in-process chunking panicked for %s: %v", prep.Doc.Path, r)
			chunks = nil
		}
	}()
	if prep.Doc.VirtualChapter {
		codeChunks := chunker.ChunkCodeModule(chunker.CodeModuleChunkRequest{
			ModuleName:  prep.Doc.Title,
			MdxContent:  finalContent,
			SourceFiles: prep.Doc.SourceFiles,
			MaxChars:    chunker.DefaultMaxChunkChars,
		})
		res := make([]chunker.MarkdownChunk, len(codeChunks))
		for i, cc := range codeChunks {
			var hp *string
			if cc.HeadingPath != "" {
				hpVal := cc.HeadingPath
				hp = &hpVal
			}
			res[i] = chunker.MarkdownChunk{
				Heading:     cc.Heading,
				HeadingPath: hp,
				Content:     cc.Content,
				ContentType: cc.ContentType,
			}
		}
		return res
	}
	req := chunker.MarkdownChunkRequest{
		Content:     finalContent,
		DocPath:     prep.Doc.Path,
		ParentTitle: prep.Chunker.ParentTitle,
	}
	if prep.Chunker.MaxTokens > 0 {
		req.MaxTokens = prep.Chunker.MaxTokens
	}
	if prep.Chunker.Overlap > 0 {
		req.Overlap = prep.Chunker.Overlap
	}
	result := chunker.ChunkMarkdown(req)
	if len(result) == 0 {
		return nil
	}
	return result
}

func repoIdOf(prep *doc.PrepareResult) string { return prep.Doc.RepositoryID }
