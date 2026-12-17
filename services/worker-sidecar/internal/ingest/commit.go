package ingest

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"strings"

	"golang.org/x/sync/errgroup"

	"github.com/opengits/worker-sidecar/internal/concept"
	"github.com/opengits/worker-sidecar/internal/webdoc"
)

const directGraphSyncWorkers = 4

type ChapterPlan struct {
	Chapters      []ChapterInput
	NavTree       []*NavNode
	Draft         OutlineDraft
	InlineContent map[string]string
	Profile       map[string]any
	ProfilePatch  map[string]any
	AppendixDocs  []GitNode
	ScopePrefix   string
	BestUsedFor   []string
	RawNodes      []GitNode
}

// Single-writer persistence tail: repo upsert, docs, snapshot, outline, settle; CAS-restores gitSha on failure.
func commitIngest(
	ctx context.Context,
	deps IngestBodyDeps,
	job JobRow,
	envelope ImportJobEnvelope,
	sha string,
	plan ChapterPlan,
) (ingestOutcome, string, int) {
	o := envelope.Options
	userId := envelope.UserId
	if userId == "" {
		userId = derefStrPtr(job.UserId)
	}
	branch := envelope.Branch
	if branch == "" {
		branch = job.Branch
	}
	edition := envelope.Edition

	extras := extractEnvelopeNarrativeExtras(o)
	draftContent := extras.Draft
	category := o.Category
	if category == "" && draftContent.Category != "" {
		category = draftContent.Category
	}
	if category == "" {
		category = "Others"
	}
	tags := o.Tags
	if len(tags) == 0 && len(draftContent.Tags) > 0 {
		tags = draftContent.Tags
	}
	if tags == nil {
		tags = []string{}
	}

	profileMap := plan.Profile
	if profileMap == nil {
		profileMap = make(map[string]any)
	}
	for k, v := range plan.ProfilePatch {
		profileMap[k] = v
	}
	if plan.ScopePrefix != "" {
		profileMap["ingestPrefix"] = plan.ScopePrefix
	}
	if rawStringField(profileMap, "transcriptionPrompt") == "" && extras.CustomPrompt != "" {
		profileMap["transcriptionPrompt"] = extras.CustomPrompt
	}
	if rawStringField(profileMap, "focusSummary") == "" && extras.FocusSummary != "" {
		profileMap["focusSummary"] = extras.FocusSummary
	}
	intentMode := validIntentMode(rawStringField(profileMap, "intentMode"))
	if intentMode == "" {
		intentMode = extras.IntentMode
	}
	if intentMode == "" {
		effectiveScope := firstTrimmedString(plan.ScopePrefix, resolveScopePrefix(o.PrefixFilter, o.Prefix))
		effectivePrompt := firstTrimmedString(extras.CustomPrompt, rawStringField(profileMap, "transcriptionPrompt"))
		if effectiveScope != "" || effectivePrompt != "" {
			intentMode = "thematic_slice"
		} else {
			intentMode = "full_repo"
		}
	}
	profileMap["intentMode"] = intentMode
	if _, exists := profileMap["macroTopology"]; !exists {
		if mt := unmarshalRawObject(o.MacroTopology); len(mt) > 0 {
			profileMap["macroTopology"] = mt
		} else if mt := unmarshalRawObject(envelope.MacroTopology); len(mt) > 0 {
			profileMap["macroTopology"] = mt
		}
	}
	profileJSON, err := json.Marshal(profileMap)
	if err != nil {
		profileJSON = []byte("{}")
	}
	navJSON, _ := json.Marshal(plan.NavTree)
	shaPtr := &sha

	skeleton := ""
	skeletonHash := ""
	if len(plan.RawNodes) > 0 {
		var checker concept.DirPatternChecker
		if deps.Patterns != nil {
			checker = deps.Patterns
		}
		paths := concept.ExtractSkeletonPaths(plan.RawNodes, checker)
		skeleton = concept.BuildSkeleton(paths)
		skeletonHash = concept.SkeletonHashOf(skeleton)
	}

	peek, err := deps.Store.PeekRepositoryForCommit(ctx, strings.ToLower(job.Owner), strings.ToLower(job.Repo), branch, edition)
	if err != nil {
		log.Printf("[ingest-body] peek repository failed for %s/%s: %v", job.Owner, job.Repo, err)
		return ingestFallback, "", 0
	}
	wasExisting := peek != nil
	var oldSha *string
	if wasExisting {
		oldSha = peek.GitSha
	}

	repoId, err := deps.Store.UpsertRepositoryRow(ctx, UpsertRepositoryRowParams{
		Owner: strings.ToLower(job.Owner), Repo: strings.ToLower(job.Repo),
		Branch: branch, Edition: edition,
		Skeleton: skeleton, SkeletonHash: skeletonHash,
		NavTreeJSON: navJSON, ProfileJSON: profileJSON,
		IsPublic: o.IsPublic, Category: category, Tags: tags, GitSha: shaPtr,
		BestUsedFor: plan.BestUsedFor, StarCount: o.StarCount,
	})
	if err != nil {
		log.Printf("[ingest-body] upsert repository failed for %s/%s: %v", job.Owner, job.Repo, err)
		return ingestFallback, "", 0
	}

	docOwnerId := DocOwnerIdFor(o.IsPublic, userId)

	appendixPrefetch := prefetchAppendixDocs(deps.ArchiveRoot, job.Owner, job.Repo, sha, plan.AppendixDocs)

	created, codeAssets, err := deps.Store.CreateDocsForChapters(ctx, repoId, docOwnerId,
		strings.ToLower(job.Owner), strings.ToLower(job.Repo), branch, shaPtr, plan.Chapters,
		deps.ArchiveRoot, deps.Patterns)
	if err != nil {
		log.Printf("[ingest-body] create docs for chapters failed for %s/%s: %v", job.Owner, job.Repo, err)
		webdoc.RollbackIngest(ctx, deps.Store, deps.Emit, webdoc.RollbackParams{
			Owner:        job.Owner,
			Repo:         job.Repo,
			Branch:       branch,
			Edition:      edition,
			RepoID:       repoId,
			WasExisting:  wasExisting,
			OldSha:       oldSha,
			NewSha:       shaPtr,
			UpdateErrMsg: "更新导入创建章节文档失败；gitSha 已回滚，请重试",
		})
		return ingestFallback, repoId, 0
	}
	if len(codeAssets) > 0 {
		g, gctx := errgroup.WithContext(ctx)
		g.SetLimit(directGraphSyncWorkers)
		for _, asset := range codeAssets {
			asset := asset
			g.Go(func() error {
				syncDirectDocKnowledgeGraph(gctx, deps.Store, repoId, asset.Id, asset.Path, asset.Content)
				return nil
			})
		}
		_ = g.Wait()
	}

	targetLang, _ := plan.ProfilePatch["targetLanguage"].(string)
	if targetLang == "" {
		targetLang = o.TargetLanguage
	}

	shortTitleByPath := make(map[string]string)
	for _, ch := range plan.Chapters {
		for _, f := range ch.Files {
			if t := strings.TrimSpace(f.ShortTitle); t != "" {
				shortTitleByPath[f.Path] = t
			}
		}
	}
	for path, content := range plan.InlineContent {
		title := docFallbackTitle(path)
		if t, ok := shortTitleByPath[path]; ok {
			title = t
		}
		docId, err := deps.Store.UpsertOwnedDocument(ctx, UpsertOwnedDocumentArgs{
			RepositoryId: repoId, Path: path, OwnerUserId: docOwnerId,
			Title: title, Content: content, Lang: targetLang, Status: "PROCESSED",
			HasUpdate: true, UpdateTitle: title,
		})
		if err != nil {
			log.Printf("[ingest-body] inline content upsert failed for %s: %v", path, err)
			continue
		}
		syncDirectDocKnowledgeGraph(ctx, deps.Store, repoId, docId, path, content)
	}

	appendixRaw := appendixPrefetch.wait()
	appendixSkipped := appendixPrefetch.skipped
	type appendixGraphSync struct {
		docId, path, raw string
	}
	var appendixSyncs []appendixGraphSync
	for i, doc := range plan.AppendixDocs {
		raw := appendixRaw[i]
		if raw == "" {
			continue
		}
		docId, err := deps.Store.UpsertOwnedDocument(ctx, UpsertOwnedDocumentArgs{
			RepositoryId: repoId, Path: doc.Path, OwnerUserId: docOwnerId,
			Title: docFallbackTitle(doc.Path), Content: raw, Lang: targetLang, Status: "PROCESSED",
		})
		if err != nil {
			log.Printf("[ingest-body] appendix doc upsert failed, skipped %s: %v", doc.Path, err)
			continue
		}
		appendixSyncs = append(appendixSyncs, appendixGraphSync{docId: docId, path: doc.Path, raw: raw})
	}
	if len(appendixSyncs) > 0 {
		g, gctx := errgroup.WithContext(ctx)
		g.SetLimit(directGraphSyncWorkers)
		for _, item := range appendixSyncs {
			item := item
			g.Go(func() error {
				syncDirectDocKnowledgeGraph(gctx, deps.Store, repoId, item.docId, item.path, item.raw)
				return nil
			})
		}
		_ = g.Wait()
	}
	if appendixSkipped > 0 {
		deps.emit("log", map[string]any{"message": fmt.Sprintf("警告：%d 个文档附页因归档读取失败或为空被跳过（未入库，不影响章节正文）", appendixSkipped)})
	}

	deps.emit("log", map[string]any{"message": "[5/5] 同步知识大纲快照与终态结算 (Sync Outline & Settle Job)..."})
	rbParams := webdoc.RollbackParams{
		Owner:             job.Owner,
		Repo:              job.Repo,
		Branch:            branch,
		Edition:           edition,
		RepoID:            repoId,
		WasExisting:       wasExisting,
		OldSha:            oldSha,
		NewSha:            shaPtr,
		UpdateErrMsg:      "更新导入在结算阶段失败，内容可能处于新旧混合状态；gitSha 已回滚，重试导入即可自愈",
		FirstImportErrMsg: "导入持久化结算失败，已回滚首次导入仓库记录，请重试",
	}
	if outcome := webdoc.CommitPersistenceTail(ctx, webdoc.PersistenceTailParams{
		Store: deps.Store,
		Emit:  deps.Emit,
		Settle: func(ctx context.Context, jobID string, res webdoc.SettleResult) error {
			return deps.settle(ctx, jobID, ImportSettleResult{
				RepositoryId:         res.RepositoryID,
				Owner:                job.Owner,
				Repo:                 job.Repo,
				QueuedDocumentsCount: res.QueuedDocumentsCount,
				GitSha:               res.GitSha,
			})
		},
		JobID:  job.Id,
		RepoID: repoId,
		Snapshot: RegisterSnapshotParams{
			UserId: userId, RepositoryId: repoId,
			Owner: strings.ToLower(job.Owner), Repo: strings.ToLower(job.Repo),
			Branch: branch, Sha: sha, DocOwnerId: docOwnerId, Prefix: scopePrefixPtr(plan.ScopePrefix),
		},
		Draft:          plan.Draft,
		RequireOutline: true,
		QueuedDocs:     created,
		Sha:            sha,
		Rollback:       rbParams,
		LogTag:         "[ingest-body]",
	}); outcome != webdoc.IngestDone {
		return ingestFallback, repoId, created
	}

	if deps.Web != nil {
		if revalidator, ok := deps.Web.(interface {
			RevalidateRepository(ctx context.Context, repoId string) error
		}); ok {
			if err := revalidator.RevalidateRepository(ctx, repoId); err != nil {
				log.Printf("[ingest-body] web l1 projection revalidate warning for %s: %v", repoId, err)
			}
		}
	}

	transcriptionOptions := map[string]any{
		"targetLanguage":      targetLang,
		"teachingDepth":       o.TeachingDepth,
		"transcriptionPreset": o.TranscriptionPreset,
		"customPrompt":        o.CustomPrompt,
		"aiCondensation":      o.AiCondensation,
	}
	if spID := strings.TrimSpace(o.StylePackId); spID != "" &&
		!strings.EqualFold(strings.TrimSpace(o.TranscriptionPreset), "cheatsheet") &&
		!strings.EqualFold(strings.TrimSpace(o.TranscriptionPreset), "faithful") {
		transcriptionOptions["stylePackId"] = spID
	}
	overrideModel := strings.TrimSpace(o.TranscriptionModel)
	if overrideModel == "" {
		overrideModel = strings.TrimSpace(o.Model)
	}
	if overrideModel != "" {
		transcriptionOptions["model"] = overrideModel
	}
	if pp := strings.TrimSpace(o.PreferredProvider); pp != "" {
		transcriptionOptions["preferredProvider"] = pp
	}
	if o.StrictPreferredModel {
		transcriptionOptions["strictPreferredModel"] = true
	}
	if n, err := deps.Store.BatchEnqueueTranscription(ctx, repoId, userId, transcriptionOptions); err != nil {
		log.Printf("[ingest-body] batch enqueue transcription warning for %s: %v", repoId, err)
	} else if n > 0 {
		log.Printf("[ingest-body] batch enqueued %d transcription job(s) for %s", n, repoId)
	}
	if deps.TriggerTranscription != nil {
		deps.TriggerTranscription()
	}

	return ingestDone, repoId, created
}

func syncDirectDocKnowledgeGraph(ctx context.Context, store Store, repoId, docId, docPath, content string) {
	if err := webdoc.SyncDirectDocKnowledgeGraph(ctx, store, repoId, docId, docPath, content); err != nil {
		log.Printf("[ingest-body] direct doc knowledge graph sync failed for %s: %v", docPath, err)
	}
}

type appendixPrefetchHandle struct {
	done    chan struct{}
	results []string
	skipped int
}

func prefetchAppendixDocs(archiveRoot, owner, repo, sha string, docs []GitNode) appendixPrefetchHandle {
	h := appendixPrefetchHandle{done: make(chan struct{}), results: make([]string, len(docs))}
	if len(docs) == 0 {
		close(h.done)
		return h
	}
	go func() {
		defer close(h.done)
		for i, doc := range docs {
			raw, readErr := readLocalArchiveFile(archiveRoot, owner, repo, sha, doc.Path)
			if readErr != nil {
				h.skipped++
				log.Printf("[ingest-body] appendix doc archive read failed, skipped %s: %v", doc.Path, readErr)
				continue
			}
			if strings.TrimSpace(raw) == "" {
				h.skipped++
				log.Printf("[ingest-body] appendix doc empty in archive, skipped %s", doc.Path)
				continue
			}
			h.results[i] = raw
		}
	}()
	return h
}

func (h appendixPrefetchHandle) wait() []string {
	if h.done != nil {
		<-h.done
	}
	return h.results
}
