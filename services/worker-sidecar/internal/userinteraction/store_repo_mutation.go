package userinteraction

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/opengits/worker-sidecar/internal/platform/db"
)

type RepoPatchInput struct {
	ID                       string  `json:"id"`
	GitSha                   *string `json:"gitSha,omitempty"`
	HasUpstreamUpdate        *bool   `json:"hasUpstreamUpdate,omitempty"`
	UpstreamEtag             *string `json:"upstreamEtag,omitempty"`
	ClearUpstreamEtag        bool    `json:"clearUpstreamEtag,omitempty"`
	TouchUpstreamCheckedAt   bool    `json:"touchUpstreamCheckedAt,omitempty"`
	SourceClusterKey         *string `json:"sourceClusterKey,omitempty"`
	Skeleton                 *string `json:"skeleton,omitempty"`
	SkeletonHash             *string `json:"skeletonHash,omitempty"`
	IsPublic                 *bool   `json:"isPublic,omitempty"`
	TouchPublishedAt         bool    `json:"touchPublishedAt,omitempty"`
	ClearPublishedAt         bool    `json:"clearPublishedAt,omitempty"`
	TouchRelayNotifiedAt     bool    `json:"touchRelayNotifiedAt,omitempty"`
	ClearRelayNotifiedAt     bool    `json:"clearRelayNotifiedAt,omitempty"`
	RequireRelayNotifiedNull bool    `json:"requireRelayNotifiedNull,omitempty"`
	ReviewStatus             *string `json:"reviewStatus,omitempty"`
	ReviewAutoApproved       *bool   `json:"reviewAutoApproved,omitempty"`
	RejectionReason          *string `json:"rejectionReason,omitempty"`
	ClearRejectionReason     bool    `json:"clearRejectionReason,omitempty"`
	TouchReviewedAt          bool    `json:"touchReviewedAt,omitempty"`
	RelayEnabled             *bool   `json:"relayEnabled,omitempty"`
	McpStatus                *string `json:"mcpStatus,omitempty"`
	AutoSyncEnabled          *bool   `json:"autoSyncEnabled,omitempty"`
	QualityHold              *bool   `json:"qualityHold,omitempty"`
	RepoProfile              any     `json:"repoProfile,omitempty"`
	SetRepoLicense           bool    `json:"setRepoLicense,omitempty"`
	RepoLicense              *string `json:"repoLicense,omitempty"`
	ReviewPipeline           any     `json:"reviewPipeline,omitempty"`
	ReviewLlm                any     `json:"reviewLlm,omitempty"`
	ClearReviewLlm           bool    `json:"clearReviewLlm,omitempty"`
	ClearUnpublishCooldown   bool    `json:"clearUnpublishCooldown,omitempty"`
}

// touchesCachedReadViews reports whether a patch changes a column that cached views of the repository
// render or gate on. Bookkeeping-only patches (upstream etag and check timestamps) do not.
func (p RepoPatchInput) touchesCachedReadViews() bool {
	return p.IsPublic != nil || p.ReviewStatus != nil || p.RepoProfile != nil || p.SetRepoLicense ||
		p.McpStatus != nil || p.GitSha != nil
}

type RepoPublishInput struct {
	ID                      string   `json:"id"`
	PublisherUserID         string   `json:"publisherUserId"`
	ExpectedReviewStatuses  []string `json:"expectedReviewStatuses,omitempty"`
	AllowAlreadyApproved    bool     `json:"allowAlreadyApproved,omitempty"`
	ExpectedCanonicalDigest *string  `json:"expectedCanonicalDigest,omitempty"`
	RequireReadyDocs        bool     `json:"requireReadyDocs,omitempty"`
	IsPublic                *bool    `json:"isPublic,omitempty"`
	ReviewStatus            *string  `json:"reviewStatus,omitempty"`
	ReviewAutoApproved      *bool    `json:"reviewAutoApproved,omitempty"`
	ClearRejectionReason    bool     `json:"clearRejectionReason,omitempty"`
	TouchReviewedAt         bool     `json:"touchReviewedAt,omitempty"`
	TouchPublishedAt        bool     `json:"touchPublishedAt,omitempty"`
	RelayEnabled            *bool    `json:"relayEnabled,omitempty"`
	ReviewPipeline          any      `json:"reviewPipeline,omitempty"`
	ReviewLlm               any      `json:"reviewLlm,omitempty"`
	ClearReviewLlm          bool     `json:"clearReviewLlm,omitempty"`
	SourceClusterKey        *string  `json:"sourceClusterKey,omitempty"`
	RepoProfile             any      `json:"repoProfile,omitempty"`
	SetRepoLicense          bool     `json:"setRepoLicense,omitempty"`
	RepoLicense             *string  `json:"repoLicense,omitempty"`
}

type RepoPublishResult struct {
	OK              bool   `json:"ok"`
	AlreadyApproved bool   `json:"alreadyApproved,omitempty"`
	DeletedDocs     int64  `json:"deletedDocs"`
	TransferredDocs int64  `json:"transferredDocs"`
	IsPublic        bool   `json:"isPublic"`
	ReviewStatus    string `json:"reviewStatus"`
}

type ContentReportCreateInput struct {
	RepositoryID string  `json:"repositoryId"`
	ReporterID   string  `json:"reporterId"`
	Reason       string  `json:"reason"`
	Detail       *string `json:"detail,omitempty"`
}

type ContentReportCreateResult struct {
	OK              bool   `json:"ok"`
	AlreadyReported bool   `json:"alreadyReported,omitempty"`
	ReportID        string `json:"reportId,omitempty"`
}

type RepoBatchPatchInput struct {
	IDs                    []string `json:"ids"`
	HasUpstreamUpdate      *bool    `json:"hasUpstreamUpdate,omitempty"`
	TouchUpstreamCheckedAt bool     `json:"touchUpstreamCheckedAt,omitempty"`
	ClearUpstreamEtag      bool     `json:"clearUpstreamEtag,omitempty"`
	McpStatus              *string  `json:"mcpStatus,omitempty"`
}

type RepoIncrementInput struct {
	ID                  *string  `json:"id,omitempty"`
	IDs                 []string `json:"ids,omitempty"`
	TranscriptionTokens *int     `json:"transcriptionTokens,omitempty"`
	McpCallCount        *int     `json:"mcpCallCount,omitempty"`
	AutoSwapCount       *int     `json:"autoSwapCount,omitempty"`
}

type RepoIncrementResult struct {
	OK            bool `json:"ok"`
	AutoSwapCount *int `json:"autoSwapCount,omitempty"`
}

type RepoDeleteInput struct {
	ID      *string `json:"id,omitempty"`
	Owner   *string `json:"owner,omitempty"`
	Repo    *string `json:"repo,omitempty"`
	Branch  *string `json:"branch,omitempty"`
	Edition *string `json:"edition,omitempty"`
}

type RepoUnpublishInput struct {
	ID     string `json:"id"`
	UserID string `json:"userId"`
}

type RepoUnpublishResult struct {
	OK                          bool  `json:"ok"`
	IsPublic                    bool  `json:"isPublic"`
	CancelledPendingGrantsCount int64 `json:"cancelledPendingGrantsCount"`
	DetachedSavedReposCount     int64 `json:"detachedSavedReposCount"`
}

type RepoPromoteEditionInput struct {
	ID     string `json:"id"`
	UserID string `json:"userId"`
}

type RepoPromoteEditionResult struct {
	OK               bool   `json:"ok"`
	PromotedRepoID   string `json:"promotedRepoId"`
	OldDefaultRepoID string `json:"oldDefaultRepoId,omitempty"`
	MigratedSaves    int64  `json:"migratedSaves"`
}

// patchSQLBuilder eliminates manual $N placeholder index bookkeeping when building dynamic UPDATE statements.
type patchSQLBuilder struct {
	setClauses   []string
	whereClauses []string
	args         []any
}

func newPatchSQLBuilder(initialArg any, initialWhere string) *patchSQLBuilder {
	return &patchSQLBuilder{
		setClauses:   []string{`"updatedAt" = now()`},
		whereClauses: []string{initialWhere},
		args:         []any{initialArg},
	}
}

func (b *patchSQLBuilder) set(column string, val any) {
	b.args = append(b.args, val)
	b.setClauses = append(b.setClauses, fmt.Sprintf(`"%s" = $%d`, column, len(b.args)))
}

func (b *patchSQLBuilder) setRaw(expr ...string) {
	b.setClauses = append(b.setClauses, expr...)
}

func (b *patchSQLBuilder) setExprWithArg(formatWithPlaceholder string, val any) {
	b.args = append(b.args, val)
	b.setClauses = append(b.setClauses, fmt.Sprintf(formatWithPlaceholder, len(b.args)))
}

func (b *patchSQLBuilder) setJSON(column string, raw any) {
	if encoded, err := json.Marshal(raw); err == nil {
		b.setExprWithArg(fmt.Sprintf(`"%s" = $%%d::jsonb`, column), string(encoded))
	}
}

func (b *patchSQLBuilder) where(expr string) {
	b.whereClauses = append(b.whereClauses, expr)
}

func (b *patchSQLBuilder) build(table string) (string, []any) {
	return fmt.Sprintf(`UPDATE "%s" SET %s WHERE %s`, table, strings.Join(b.setClauses, ", "), strings.Join(b.whereClauses, " AND ")), b.args
}

func buildRepoPatchQuery(id string, input RepoPatchInput) (string, []any) {
	b := newPatchSQLBuilder(id, `"id" = $1`)

	if input.GitSha != nil {
		b.set("gitSha", *input.GitSha)
	}
	if input.HasUpstreamUpdate != nil {
		b.set("hasUpstreamUpdate", *input.HasUpstreamUpdate)
	}
	if input.TouchUpstreamCheckedAt {
		b.setRaw(`"upstreamCheckedAt" = now()`)
	}
	if input.ClearUpstreamEtag {
		b.setRaw(`"upstreamEtag" = NULL`)
	} else if input.UpstreamEtag != nil {
		b.set("upstreamEtag", *input.UpstreamEtag)
	}
	if input.SourceClusterKey != nil {
		b.set("sourceClusterKey", *input.SourceClusterKey)
	}
	if input.Skeleton != nil {
		b.set("skeleton", *input.Skeleton)
	}
	if input.SkeletonHash != nil {
		b.set("skeletonHash", *input.SkeletonHash)
	}
	if input.IsPublic != nil {
		b.set("isPublic", *input.IsPublic)
		if *input.IsPublic {
			b.setRaw(`"unpublishCooldownUntil" = NULL`, `"unpublishRequestedAt" = NULL`)
		}
	} else if input.ClearUnpublishCooldown {
		b.setRaw(`"unpublishCooldownUntil" = NULL`, `"unpublishRequestedAt" = NULL`)
	}
	if input.TouchPublishedAt {
		b.setRaw(`"publishedAt" = now()`)
	} else if input.ClearPublishedAt {
		b.setRaw(`"publishedAt" = NULL`)
	}

	// Enforce RepoEventSafetyDemote invariant: demoting a repo to non-public with ClearPublishedAt also clears relayNotifiedAt.
	safetyDemote := input.IsPublic != nil && !*input.IsPublic && input.ClearPublishedAt
	if input.TouchRelayNotifiedAt {
		b.setRaw(`"relayNotifiedAt" = now()`)
	} else if input.ClearRelayNotifiedAt || safetyDemote {
		b.setRaw(`"relayNotifiedAt" = NULL`)
	}

	if input.ReviewStatus != nil {
		b.set("reviewStatus", *input.ReviewStatus)
	}
	if input.ReviewAutoApproved != nil {
		b.set("reviewAutoApproved", *input.ReviewAutoApproved)
	}
	if input.ClearRejectionReason {
		b.setRaw(`"rejectionReason" = NULL`)
	} else if input.RejectionReason != nil {
		b.set("rejectionReason", *input.RejectionReason)
	}
	if input.TouchReviewedAt {
		b.setRaw(`"reviewedAt" = now()`)
	}
	if input.RelayEnabled != nil {
		b.set("relayEnabled", *input.RelayEnabled)
	}
	if input.McpStatus != nil {
		b.set("mcpStatus", *input.McpStatus)
	}
	if input.AutoSyncEnabled != nil {
		b.set("autoSyncEnabled", *input.AutoSyncEnabled)
	}
	if input.QualityHold != nil {
		b.set("qualityHold", *input.QualityHold)
	}
	if input.RepoProfile != nil {
		if encoded, err := json.Marshal(input.RepoProfile); err == nil {
			// Preserve existing bookAudit JSON key when replacing repoProfile.
			b.setExprWithArg(`"repoProfile" = $%d::jsonb || jsonb_strip_nulls(jsonb_build_object('bookAudit', "repoProfile" -> 'bookAudit'))`, string(encoded))
		}
	} else if input.SetRepoLicense {
		if input.RepoLicense != nil {
			b.setExprWithArg(`"repoProfile" = jsonb_set(COALESCE("repoProfile", '{}'::jsonb), '{license}', to_jsonb($%d::text), true)`, *input.RepoLicense)
		} else {
			b.setRaw(`"repoProfile" = jsonb_set(COALESCE("repoProfile", '{}'::jsonb), '{license}', 'null'::jsonb, true)`)
		}
	}
	if input.ReviewPipeline != nil {
		b.setJSON("reviewPipeline", input.ReviewPipeline)
	}
	if input.ClearReviewLlm {
		b.setRaw(`"reviewLlm" = NULL`)
	} else if input.ReviewLlm != nil {
		b.setJSON("reviewLlm", input.ReviewLlm)
	}
	if input.RequireRelayNotifiedNull {
		b.where(`"relayNotifiedAt" IS NULL`)
	}

	return b.build("Repository")
}

func (s *PgxStore) PatchRepo(ctx context.Context, input RepoPatchInput) (bool, error) {
	if s == nil || s.pool == nil {
		return false, errors.New("database pool is not initialized")
	}
	id := strings.TrimSpace(input.ID)
	if id == "" {
		return false, errors.New("id is required")
	}

	query, args := buildRepoPatchQuery(id, input)
	tag, err := s.pool.Exec(ctx, query, args...)
	if err != nil {
		return false, fmt.Errorf("failed to patch repository: %w", err)
	}
	if tag.RowsAffected() == 0 {
		if input.RequireRelayNotifiedNull {
			var exists bool
			if err := s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM "Repository" WHERE "id" = $1)`, id).Scan(&exists); err == nil && exists {
				return false, nil
			}
		}
		return false, ErrRepositoryNotFound
	}
	return true, nil
}

func (s *PgxStore) BatchPatchRepos(ctx context.Context, input RepoBatchPatchInput) (int64, error) {
	if s == nil || s.pool == nil {
		return 0, errors.New("database pool is not initialized")
	}
	if len(input.IDs) == 0 {
		return 0, nil
	}

	b := newPatchSQLBuilder(input.IDs, `"id" = ANY($1)`)
	if input.HasUpstreamUpdate != nil {
		b.set("hasUpstreamUpdate", *input.HasUpstreamUpdate)
	}
	if input.TouchUpstreamCheckedAt {
		b.setRaw(`"upstreamCheckedAt" = now()`)
	}
	if input.ClearUpstreamEtag {
		b.setRaw(`"upstreamEtag" = NULL`)
	}
	if input.McpStatus != nil {
		b.set("mcpStatus", *input.McpStatus)
	}

	query, args := b.build("Repository")
	tag, err := s.pool.Exec(ctx, query, args...)
	if err != nil {
		return 0, fmt.Errorf("failed to batch patch repositories: %w", err)
	}
	return tag.RowsAffected(), nil
}

func (s *PgxStore) IncrementRepoCounters(ctx context.Context, input RepoIncrementInput) (*RepoIncrementResult, error) {
	if s == nil || s.pool == nil {
		return nil, errors.New("database pool is not initialized")
	}

	res := &RepoIncrementResult{OK: true}
	q := s.getQueries()

	if input.TranscriptionTokens != nil && *input.TranscriptionTokens > 0 && input.ID != nil && strings.TrimSpace(*input.ID) != "" {
		if err := q.IncrementRepoTranscriptionTokens(ctx, db.IncrementRepoTranscriptionTokensParams{
			TranscriptionTokens: int32(*input.TranscriptionTokens),
			ID:                  *input.ID,
		}); err != nil {
			return nil, fmt.Errorf("failed to increment transcriptionTokens: %w", err)
		}
	}

	if input.McpCallCount != nil && *input.McpCallCount > 0 {
		if input.ID != nil && strings.TrimSpace(*input.ID) != "" {
			if err := q.IncrementRepoMcpCallCount(ctx, db.IncrementRepoMcpCallCountParams{
				McpCallCount: int32(*input.McpCallCount),
				ID:           *input.ID,
			}); err != nil {
				return nil, fmt.Errorf("failed to increment mcpCallCount: %w", err)
			}
		} else if len(input.IDs) > 0 {
			if err := q.BatchIncrementRepoMcpCallCount(ctx, db.BatchIncrementRepoMcpCallCountParams{
				McpCallCount: int32(*input.McpCallCount),
				Column2:      input.IDs,
			}); err != nil {
				return nil, fmt.Errorf("failed to batch increment mcpCallCount: %w", err)
			}
		}
	}

	if input.AutoSwapCount != nil && *input.AutoSwapCount > 0 && input.ID != nil && strings.TrimSpace(*input.ID) != "" {
		autoSwapCount, err := q.IncrementRepoAutoSwapCount(ctx, db.IncrementRepoAutoSwapCountParams{
			AutoSwapCount: int32(*input.AutoSwapCount),
			ID:            *input.ID,
		})
		if err != nil {
			return nil, fmt.Errorf("failed to increment autoSwapCount: %w", err)
		}
		n := int(autoSwapCount)
		res.AutoSwapCount = &n
	}

	return res, nil
}

func (s *PgxStore) DeleteRepo(ctx context.Context, input RepoDeleteInput) (int64, error) {
	if s == nil || s.pool == nil {
		return 0, errors.New("database pool is not initialized")
	}
	q := s.getQueries()

	if input.ID != nil && strings.TrimSpace(*input.ID) != "" {
		rowsAffected, err := q.DeleteRepoById(ctx, strings.TrimSpace(*input.ID))
		if err != nil {
			return 0, fmt.Errorf("failed to delete repository by id: %w", err)
		}
		return rowsAffected, nil
	}

	if input.Owner != nil && input.Repo != nil {
		branch := "main"
		if input.Branch != nil && strings.TrimSpace(*input.Branch) != "" {
			branch = strings.TrimSpace(*input.Branch)
		}
		edition := ""
		if input.Edition != nil {
			edition = *input.Edition
		}
		rowsAffected, err := q.DeleteRepoByTuple(ctx, db.DeleteRepoByTupleParams{
			Owner:   strings.TrimSpace(*input.Owner),
			Repo:    strings.TrimSpace(*input.Repo),
			Branch:  branch,
			Edition: edition,
		})
		if err != nil {
			return 0, fmt.Errorf("failed to delete repository by tuple: %w", err)
		}
		return rowsAffected, nil
	}

	return 0, errors.New("either id or (owner, repo) must be provided")
}

func (s *PgxStore) CreateContentReport(ctx context.Context, input ContentReportCreateInput) (*ContentReportCreateResult, error) {
	if s == nil || s.pool == nil {
		return nil, errors.New("database pool is not initialized")
	}
	repoID := strings.TrimSpace(input.RepositoryID)
	reporterID := strings.TrimSpace(input.ReporterID)
	reason := strings.TrimSpace(input.Reason)
	if repoID == "" || reporterID == "" || reason == "" {
		return nil, errors.New("repositoryId, reporterId and reason are required")
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to begin content report transaction: %w", err)
	}
	defer tx.Rollback(ctx)

	txQueries := s.getQueries().WithTx(tx)
	existingID, err := txQueries.CheckUnhandledContentReport(ctx, db.CheckUnhandledContentReportParams{
		RepositoryId: repoID,
		ReporterId:   reporterID,
	})
	if err == nil && existingID != "" {
		return &ContentReportCreateResult{
			OK:              true,
			AlreadyReported: true,
			ReportID:        existingID,
		}, nil
	}
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("failed to check existing content report: %w", err)
	}

	var raw [12]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return nil, fmt.Errorf("failed to generate report id: %w", err)
	}
	reportID := "cr_" + hex.EncodeToString(raw[:])

	var detail pgtype.Text
	if input.Detail != nil && strings.TrimSpace(*input.Detail) != "" {
		detail = pgtype.Text{String: strings.TrimSpace(*input.Detail), Valid: true}
	}

	createdID, err := txQueries.CreateContentReport(ctx, db.CreateContentReportParams{
		ID:           reportID,
		RepositoryId: repoID,
		ReporterId:   reporterID,
		Reason:       reason,
		Detail:       detail,
	})
	if err != nil {
		return nil, fmt.Errorf("failed to create content report: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("failed to commit content report transaction: %w", err)
	}

	return &ContentReportCreateResult{
		OK:       true,
		ReportID: createdID,
	}, nil
}
