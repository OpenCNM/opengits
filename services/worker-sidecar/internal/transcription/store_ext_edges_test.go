package transcription

import (
	"context"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/opengits/worker-sidecar/internal/platform/db"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// queryRowCall records one QueryRow invocation so tests can pin exactly what reaches the SQL layer.
type queryRowCall struct {
	sql  string
	args []any
}

// recordingDBTX satisfies db.DBTX, capturing QueryRow args and reporting a missing row for scans.
type recordingDBTX struct {
	mu       sync.Mutex
	queryRow []queryRowCall
}

func (r *recordingDBTX) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, nil
}

func (r *recordingDBTX) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return nil, pgx.ErrNoRows
}

func (r *recordingDBTX) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	r.mu.Lock()
	r.queryRow = append(r.queryRow, queryRowCall{sql: sql, args: args})
	r.mu.Unlock()
	return missingRow{}
}

func (r *recordingDBTX) SendBatch(context.Context, *pgx.Batch) pgx.BatchResults {
	return emptyBatchResults{}
}

func (r *recordingDBTX) calls() []queryRowCall {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]queryRowCall(nil), r.queryRow...)
}

// missingRow mimics a row-less result so the DB fallback returns without caching a payload.
type missingRow struct{}

func (missingRow) Scan(...any) error { return pgx.ErrNoRows }

type emptyBatchResults struct{}

func (emptyBatchResults) Exec() (pgconn.CommandTag, error) { return pgconn.CommandTag{}, pgx.ErrNoRows }
func (emptyBatchResults) Query() (pgx.Rows, error)         { return nil, pgx.ErrNoRows }
func (emptyBatchResults) QueryRow() pgx.Row                { return missingRow{} }
func (emptyBatchResults) Close() error                     { return nil }

// TestLoadCodeDepGraphInput_NormalizesDBFallbackKeys pins the DB fallback to query with
// cognitive.normalizeGraphKey-normalized keys: RepoSemanticGraph rows are lowercased on write, so raw
// mixed-case owner/repo/sha would silently miss the exact-match lookup.
func TestLoadCodeDepGraphInput_NormalizesDBFallbackKeys(t *testing.T) {
	tests := []struct {
		name      string
		owner     string
		repo      string
		sha       string
		wantOwner string
		wantRepo  string
		wantSha   string
	}{
		{
			name:      "mixed case key is lowercased before the exact-match query",
			owner:     "AcmeCorp",
			repo:      "Kernel-Panic",
			sha:       "ABCDEF0123456789ABCDEF0123456789ABCDEF01",
			wantOwner: "acmecorp",
			wantRepo:  "kernel-panic",
			wantSha:   "abcdef0123456789abcdef0123456789abcdef01",
		},
		{
			name:      "surrounding whitespace is trimmed like normalizeGraphKey",
			owner:     " acme ",
			repo:      "\tkernel\t",
			sha:       " abcdef01 ",
			wantOwner: "acme",
			wantRepo:  "kernel",
			wantSha:   "abcdef01",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Helper()
			tx := &recordingDBTX{}

			loadCodeDepGraphInput(context.Background(), db.New(tx), tt.owner, tt.repo, tt.sha)

			calls := tx.calls()
			require.Len(t, calls, 1, "DB fallback must probe GetRepoSemanticGraph exactly once")
			require.Len(t, calls[0].args, 3)
			// GetRepoSemanticGraph binds owner, repo, gitSha positionally as strings.
			require.IsType(t, "", calls[0].args[0], "owner arg must be a string")
			require.IsType(t, "", calls[0].args[1], "repo arg must be a string")
			require.IsType(t, "", calls[0].args[2], "gitSha arg must be a string")
			assert.Equal(t, tt.wantOwner, calls[0].args[0].(string))
			assert.Equal(t, tt.wantRepo, calls[0].args[1].(string))
			assert.Equal(t, tt.wantSha, calls[0].args[2].(string))
		})
	}
}
