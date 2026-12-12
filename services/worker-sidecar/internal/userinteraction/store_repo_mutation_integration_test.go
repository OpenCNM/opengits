package userinteraction

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/opengits/worker-sidecar/internal/platform/pgtest"
)

func boolPtr(b bool) *bool { return &b }

func canonicalTestDigest(t *testing.T, items [][3]string) string {
	t.Helper()
	outer := sha256.New()
	for _, it := range items {
		entry := sha256.New()
		entry.Write([]byte(it[0]))
		entry.Write([]byte{0})
		entry.Write([]byte(it[1]))
		entry.Write([]byte{0})
		entry.Write([]byte(it[2]))
		outer.Write(entry.Sum(nil))
	}
	return hex.EncodeToString(outer.Sum(nil))
}

func seedTestUser(t *testing.T, ctx context.Context, pool *pgxpool.Pool, id, email string) {
	t.Helper()
	_, err := pool.Exec(ctx, `
		INSERT INTO "User" (id, email, "createdAt", "updatedAt")
		VALUES ($1, $2, now(), now())
		ON CONFLICT (id) DO NOTHING`, id, email)
	require.NoError(t, err)
}

func TestPatchRepoPreservesBookAuditIntegration(t *testing.T) {
	pool := pgtest.Pool(t)
	store := NewPgxStore(pool)
	ctx := context.Background()

	seedRepo := func(repoID string, profile string) {
		_, err := pool.Exec(ctx, `
			INSERT INTO "Repository" (id, owner, repo, branch, edition, "isPublic", "repoProfile", "createdAt", "updatedAt")
			VALUES ($1, 'patch-owner', $1, 'main', '', false, $2::jsonb, now(), now())`, repoID, profile)
		require.NoError(t, err)
	}
	readProfile := func(repoID string) string {
		var profile []byte
		require.NoError(t, pool.QueryRow(ctx,
			`SELECT "repoProfile"::text FROM "Repository" WHERE id = $1`, repoID).Scan(&profile))
		return string(profile)
	}
	newProfile := map[string]any{"ingestMode": "code", "codeClusters": []any{}}

	t.Run("已有 bookAudit：整行刷新画像后原样保留", func(t *testing.T) {
		repoID := "repo-patch-audit-keep"
		seedRepo(repoID, `{"ingestMode":"doc","bookAudit":{"status":"done","attempts":1,"scopeHash":"scope-x"}}`)

		_, err := store.PatchRepo(ctx, RepoPatchInput{ID: repoID, RepoProfile: newProfile})
		require.NoError(t, err)

		assert.JSONEq(t, `{"ingestMode":"code","codeClusters":[],"bookAudit":{"status":"done","attempts":1,"scopeHash":"scope-x"}}`, readProfile(repoID))
	})

	t.Run("无 bookAudit：不凭空造键", func(t *testing.T) {
		repoID := "repo-patch-audit-fresh"
		seedRepo(repoID, `{"ingestMode":"doc"}`)

		_, err := store.PatchRepo(ctx, RepoPatchInput{ID: repoID, RepoProfile: newProfile})
		require.NoError(t, err)

		assert.JSONEq(t, `{"ingestMode":"code","codeClusters":[]}`, readProfile(repoID))
	})
}

func TestPublishRepoAtomicAndCASIntegration(t *testing.T) {
	pool := pgtest.Pool(t)
	store := NewPgxStore(pool)
	ctx := context.Background()

	seedTestUser(t, ctx, pool, "pub-u1", "pub-u1@example.test")
	repoID := "repo-pub-atomic-1"
	_, err := pool.Exec(ctx, `
		INSERT INTO "Repository" (id, owner, repo, branch, edition, "isPublic", "reviewStatus", "createdAt", "updatedAt")
		VALUES ($1, 'pub-own', $1, 'main', '', false, 'PENDING', now(), now())`, repoID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO "Document" (id, "repositoryId", "ownerUserId", path, title, status, content, "createdAt", "updatedAt")
		VALUES
		  ('doc-pub-shared', $1, NULL, 'shared.md', 'Shared', 'PROCESSED', 'old shared body', now(), now()),
		  ('doc-pub-dup', $1, 'pub-u1', 'shared.md', 'Dup', 'PROCESSED', 'stale priv', now(), now()),
		  ('doc-pub-priv', $1, 'pub-u1', 'chapter1.md', 'Ch1', 'PROCESSED', 'fresh body', now(), now())`, repoID)
	require.NoError(t, err)

	wrongDigest := canonicalTestDigest(t, [][3]string{{"chapter1.md", "PROCESSED", "wrong"}, {"shared.md", "PROCESSED", "old shared body"}})
	_, err = store.PublishRepo(ctx, RepoPublishInput{
		ID:                      repoID,
		PublisherUserID:         "pub-u1",
		ExpectedReviewStatuses:  []string{"PENDING"},
		ExpectedCanonicalDigest: &wrongDigest,
		RequireReadyDocs:        true,
	})
	require.ErrorIs(t, err, ErrPublishContentChanged)

	var privRemaining int
	require.NoError(t, pool.QueryRow(ctx, `SELECT COUNT(*) FROM "Document" WHERE "repositoryId" = $1 AND "ownerUserId" = 'pub-u1'`, repoID).Scan(&privRemaining))
	assert.Equal(t, 2, privRemaining, "failed digest check must roll back doc ownership transfer")

	rightDigest := canonicalTestDigest(t, [][3]string{
		{"chapter1.md", "PROCESSED", "fresh body"},
		{"shared.md", "PROCESSED", "old shared body"},
	})
	res, err := store.PublishRepo(ctx, RepoPublishInput{
		ID:                      repoID,
		PublisherUserID:         "pub-u1",
		ExpectedReviewStatuses:  []string{"PENDING"},
		ExpectedCanonicalDigest: &rightDigest,
		RequireReadyDocs:        true,
		IsPublic:                boolPtr(true),
		ReviewStatus:            strPtr("APPROVED"),
		TouchPublishedAt:        true,
		TouchReviewedAt:         true,
	})
	require.NoError(t, err)
	assert.True(t, res.OK)
	assert.Equal(t, int64(1), res.DeletedDocs)
	assert.Equal(t, int64(1), res.TransferredDocs)

	require.NoError(t, pool.QueryRow(ctx, `SELECT COUNT(*) FROM "Document" WHERE "repositoryId" = $1 AND "ownerUserId" = 'pub-u1'`, repoID).Scan(&privRemaining))
	assert.Equal(t, 0, privRemaining)

	var isPublic bool
	var reviewStatus string
	require.NoError(t, pool.QueryRow(ctx, `SELECT "isPublic", "reviewStatus" FROM "Repository" WHERE id = $1`, repoID).Scan(&isPublic, &reviewStatus))
	assert.True(t, isPublic)
	assert.Equal(t, "APPROVED", reviewStatus)
}

func TestPromoteEditionPreservesRelatedDataAndGatesIntegration(t *testing.T) {
	pool := pgtest.Pool(t)
	store := NewPgxStore(pool)
	ctx := context.Background()

	seedTestUser(t, ctx, pool, "prom-u1", "prom-u1@example.test")
	oldID := "repo-prom-old"
	newID := "repo-prom-new"
	unapprovedID := "repo-prom-unapproved"
	safetyID := "repo-prom-safety"

	for _, r := range []struct {
		id, ed, status, llm string
		pub                 bool
	}{
		{oldID, "", "APPROVED", `{}`, true},
		{newID, "ed_new", "APPROVED", `{"safetyFlag":false}`, true},
		{unapprovedID, "ed_unapp", "PENDING", `{}`, false},
		{safetyID, "ed_unsafe", "APPROVED", `{"safetyFlag":true}`, false},
	} {
		_, err := pool.Exec(ctx, `
			INSERT INTO "Repository" (id, owner, repo, branch, edition, "isPublic", "reviewStatus", "reviewLlm", "createdAt", "updatedAt")
			VALUES ($1, 'prom-owner', 'prom-repo', 'main', $2, $3, $4, $5::jsonb, now(), now())`,
			r.id, r.ed, r.pub, r.status, r.llm)
		require.NoError(t, err)
	}

	_, err := store.PromoteEditionRepo(ctx, RepoPromoteEditionInput{ID: unapprovedID, UserID: "prom-u1"})
	require.ErrorIs(t, err, ErrPromoteNotApproved)
	_, err = store.PromoteEditionRepo(ctx, RepoPromoteEditionInput{ID: safetyID, UserID: "prom-u1"})
	require.ErrorIs(t, err, ErrPromoteSafetyFlagged)

	_, err = pool.Exec(ctx, `
		INSERT INTO "DocumentContent" (id, hash, content, "byteSize", "createdAt")
		VALUES ('dc-prom-1', 'hash-prom-1', 'v1', 2, now())`)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO "Document" (id, "repositoryId", "ownerUserId", path, title, status, "contentId", "createdAt", "updatedAt")
		VALUES
		  ('doc-old-ch1', $1, NULL, 'ch1.md', 'Ch1', 'PROCESSED', 'dc-prom-1', now(), now()),
		  ('doc-new-ch1', $2, 'prom-u1', 'ch1.md', 'Ch1', 'PROCESSED', 'dc-prom-1', now(), now())`, oldID, newID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO "PendingCreditGrant" (id, "userId", "repositoryId", amount, status, "unlockAt", "createdAt", "updatedAt")
		VALUES ('pcg-prom-1', 'prom-u1', $1, 10, 'PENDING', now(), now(), now())`, oldID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO "Conversation" (id, "userId", "repositoryId", title, "createdAt", "updatedAt")
		VALUES ('conv-prom-1', 'prom-u1', $1, 'Chat', now(), now())`, oldID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO "ContentReport" (id, "repositoryId", "reporterId", reason, "createdAt")
		VALUES ('cr-prom-1', $1, 'prom-u1', 'OTHER', now())`, oldID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO "ChapterUpdateJob" (id, "repositoryId", "documentId", path, "fromSha", "toSha", status, "createdAt", "updatedAt")
		VALUES ('cuj-prom-1', $1, 'doc-old-ch1', 'ch1.md', 'a', 'b', 'PENDING', now(), now())`, oldID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO "ChapterVersion" (id, "documentId", "repositoryId", "authorId", "contentId", source, "isCanonical", "createdAt", "updatedAt")
		VALUES ('cv-prom-1', 'doc-old-ch1', $1, 'prom-u1', 'dc-prom-1', 'RELAY', true, now(), now())`, oldID)
	require.NoError(t, err)

	res, err := store.PromoteEditionRepo(ctx, RepoPromoteEditionInput{ID: newID, UserID: "prom-u1"})
	require.NoError(t, err)
	assert.True(t, res.OK)
	assert.Equal(t, oldID, res.OldDefaultRepoID)

	var pcgRepo, convRepo, crRepo, cujRepo, cujDoc, cvRepo, cvDoc string
	require.NoError(t, pool.QueryRow(ctx, `SELECT "repositoryId" FROM "PendingCreditGrant" WHERE id = 'pcg-prom-1'`).Scan(&pcgRepo))
	require.NoError(t, pool.QueryRow(ctx, `SELECT "repositoryId" FROM "Conversation" WHERE id = 'conv-prom-1'`).Scan(&convRepo))
	require.NoError(t, pool.QueryRow(ctx, `SELECT "repositoryId" FROM "ContentReport" WHERE id = 'cr-prom-1'`).Scan(&crRepo))
	require.NoError(t, pool.QueryRow(ctx, `SELECT "repositoryId", "documentId" FROM "ChapterUpdateJob" WHERE id = 'cuj-prom-1'`).Scan(&cujRepo, &cujDoc))
	require.NoError(t, pool.QueryRow(ctx, `SELECT "repositoryId", "documentId" FROM "ChapterVersion" WHERE id = 'cv-prom-1'`).Scan(&cvRepo, &cvDoc))

	assert.Equal(t, newID, pcgRepo)
	assert.Equal(t, newID, convRepo)
	assert.Equal(t, newID, crRepo)
	assert.Equal(t, newID, cujRepo)
	assert.Equal(t, "doc-new-ch1", cujDoc)
	assert.Equal(t, newID, cvRepo)
	assert.Equal(t, "doc-new-ch1", cvDoc)
}

func TestPatchRepoLicenseAndRelayCASIntegration(t *testing.T) {
	pool := pgtest.Pool(t)
	store := NewPgxStore(pool)
	ctx := context.Background()

	seedTestUser(t, ctx, pool, "cr-u1", "cr-u1@example.test")
	repoID := "repo-cas-lic-1"
	_, err := pool.Exec(ctx, `
		INSERT INTO "Repository" (id, owner, repo, branch, edition, "isPublic", "repoProfile", "createdAt", "updatedAt")
		VALUES ($1, 'cas-own', $1, 'main', '', true, '{"ingestMode":"code"}'::jsonb, now(), now())`, repoID)
	require.NoError(t, err)

	_, err = store.PatchRepo(ctx, RepoPatchInput{
		ID:             repoID,
		SetRepoLicense: true,
		RepoLicense:    strPtr("MIT"),
	})
	require.NoError(t, err)
	var profile []byte
	require.NoError(t, pool.QueryRow(ctx, `SELECT "repoProfile"::text FROM "Repository" WHERE id = $1`, repoID).Scan(&profile))
	assert.JSONEq(t, `{"ingestMode":"code","license":"MIT"}`, string(profile))

	first, err := store.PatchRepo(ctx, RepoPatchInput{
		ID:                       repoID,
		TouchRelayNotifiedAt:     true,
		RequireRelayNotifiedNull: true,
	})
	require.NoError(t, err)
	assert.True(t, first)

	second, err := store.PatchRepo(ctx, RepoPatchInput{
		ID:                       repoID,
		TouchRelayNotifiedAt:     true,
		RequireRelayNotifiedNull: true,
	})
	require.NoError(t, err)
	assert.False(t, second, "second relay stamp CAS must return patched=false without error")

	r1, err := store.CreateContentReport(ctx, ContentReportCreateInput{
		RepositoryID: repoID,
		ReporterID:   "cr-u1",
		Reason:       "OTHER",
		Detail:       strPtr("broken link"),
	})
	require.NoError(t, err)
	assert.False(t, r1.AlreadyReported)

	r2, err := store.CreateContentReport(ctx, ContentReportCreateInput{
		RepositoryID: repoID,
		ReporterID:   "cr-u1",
		Reason:       "OTHER",
	})
	require.NoError(t, err)
	assert.True(t, r2.AlreadyReported)
	assert.Equal(t, r1.ReportID, r2.ReportID)
}
