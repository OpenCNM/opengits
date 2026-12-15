package ingest

import (
	"context"
	"encoding/json"
	"log"

	"github.com/opengits/worker-sidecar/internal/webdoc"
)

func sanitizeWebDocMarkdown(docPath, raw string) string {
	return webdoc.SanitizeMarkdown(docPath, raw)
}

func runWebDocIngest(
	ctx context.Context,
	_ Config,
	deps IngestBodyDeps,
	job JobRow,
	envelope ImportJobEnvelope,
) ingestOutcome {
	userId := envelope.UserId
	if userId == "" {
		userId = derefStrPtr(job.UserId)
	}
	o := envelope.Options

	var settledRepoID string
	outcome := webdoc.RunIngestWithHooks(ctx, webdoc.IngestDeps{
		Store:     deps.Store,
		Firecrawl: deps.Firecrawl,
		BuildNavTree: func(nodes []webdoc.GitNode, owner, repo string, maxPages int) []byte {
			if deps.Patterns == nil {
				return []byte("[]")
			}
			gitNodes := make([]GitNode, len(nodes))
			for i, n := range nodes {
				gitNodes[i] = GitNode{Path: n.Path, Type: n.Type}
			}
			tree := deps.Patterns.BuildNavTree(gitNodes, owner, repo, "")
			if len(tree) > maxPages {
				tree = tree[:maxPages]
			}
			if b, err := json.Marshal(tree); err == nil && len(tree) > 0 {
				return b
			}
			return []byte("[]")
		},
		Emit: deps.Emit,
		Settle: func(ctx context.Context, jobID string, res webdoc.SettleResult) error {
			settledRepoID = res.RepositoryID
			return deps.settle(ctx, jobID, ImportSettleResult{
				RepositoryId:         res.RepositoryID,
				Owner:                job.Owner,
				Repo:                 job.Repo,
				QueuedDocumentsCount: res.QueuedDocumentsCount,
				GitSha:               res.GitSha,
			})
		},
		LLM: deps.LLM,
	}, webdoc.IngestJob{
		ID:     job.Id,
		Owner:  job.Owner,
		Repo:   job.Repo,
		Branch: job.Branch,
		UserID: userId,
	}, webdoc.IngestOptions{
		URL:              o.Url,
		MaxPages:         o.MaxPages,
		Category:         o.Category,
		Tags:             o.Tags,
		IsPublic:         o.IsPublic,
		TargetLanguage:   o.TargetLanguage,
		Branch:           envelope.Branch,
		Edition:          envelope.Edition,
		Name:             o.Name,
		ScopeMode:        o.ScopeMode,
		PrimaryDocPrefix: o.PrimaryDocPrefix,
		AllowedPrefixes:  o.AllowedPrefixes,
		ModuleTabs:       o.ModuleTabs,
	}, webdoc.PersistHooks{
		PeekRepo: func(ctx context.Context, owner, repo, branch, edition string) (bool, *string, error) {
			if deps.Store == nil {
				return false, nil, nil
			}
			peek, err := deps.Store.PeekRepositoryForCommit(ctx, owner, repo, branch, edition)
			if err != nil {
				return false, nil, err
			}
			if peek == nil {
				return false, nil, nil
			}
			return true, peek.GitSha, nil
		},
	})

	if outcome == webdoc.IngestDone {
		notifyWebRevalidate(ctx, deps.Web, settledRepoID)
		return ingestDone
	}
	return ingestFallback
}

func notifyWebRevalidate(ctx context.Context, webAny any, repoID string) {
	if webAny == nil || repoID == "" {
		return
	}
	if revalidator, ok := webAny.(interface {
		RevalidateRepository(ctx context.Context, repoId string) error
	}); ok {
		if err := revalidator.RevalidateRepository(ctx, repoID); err != nil {
			log.Printf("[webdoc] web revalidate warning for %s: %v", repoID, err)
		}
	}
}

func runWebDocSync(
	ctx context.Context,
	_ Config,
	deps IngestBodyDeps,
	job JobRow,
	envelope ImportJobEnvelope,
) ingestOutcome {
	userId := envelope.UserId
	if userId == "" {
		userId = derefStrPtr(job.UserId)
	}
	var syncedRepoID string
	var syncedDocs int
	outcome := webdoc.RunSync(ctx, webdoc.SyncDeps{
		Store:     deps.Store,
		Firecrawl: deps.Firecrawl,
		Emit:      deps.Emit,
		Settle: func(ctx context.Context, jobID string, res webdoc.SettleResult) error {
			syncedRepoID = res.RepositoryID
			syncedDocs = res.QueuedDocumentsCount
			return deps.settle(ctx, jobID, ImportSettleResult{
				RepositoryId:         res.RepositoryID,
				Owner:                job.Owner,
				Repo:                 job.Repo,
				QueuedDocumentsCount: res.QueuedDocumentsCount,
				GitSha:               res.GitSha,
			})
		},
	}, webdoc.SyncJob{
		ID:     job.Id,
		Owner:  job.Owner,
		Repo:   job.Repo,
		Branch: job.Branch,
		UserID: userId,
	})
	if outcome == webdoc.SyncDone {
		if syncedDocs > 0 {
			notifyWebRevalidate(ctx, deps.Web, syncedRepoID)
		}
		return ingestDone
	}
	log.Printf("[webdoc-sync] job %s sync failed (fail-closed)", job.Id)
	return ingestFallback
}
