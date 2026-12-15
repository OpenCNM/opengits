package mcp

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/opengits/worker-sidecar/internal/rsg"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// blockingBackfiller counts invocations and blocks until its context is done, mimicking the in-process
// RSG backfill whose internal build outlives the caller's deadline.
func blockingBackfiller(calls *int32) func(context.Context, string, string, string) *rsg.SemanticGraphArtifact {
	return func(ctx context.Context, _ string, _, _ string) *rsg.SemanticGraphArtifact {
		atomic.AddInt32(calls, 1)
		<-ctx.Done()
		return nil
	}
}

func TestAwaitGraphBackfill(t *testing.T) {
	t.Run("deadline miss returns an error so callers can skip negative caching", func(t *testing.T) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
		defer cancel()
		var calls int32

		art, err := awaitGraphBackfill(ctx, blockingBackfiller(&calls), "acme", "lib", "deadbeef")

		assert.Nil(t, art)
		require.Error(t, err)
		assert.ErrorIs(t, err, context.DeadlineExceeded)
	})

	t.Run("prompt backfill result passes through without error", func(t *testing.T) {
		t.Helper()
		want := &rsg.SemanticGraphArtifact{Version: 2, GitSha: "alivebeef"}

		art, err := awaitGraphBackfill(context.Background(), func(context.Context, string, string, string) *rsg.SemanticGraphArtifact {
			return want
		}, "acme", "lib", "alivebeef")

		require.NoError(t, err)
		assert.Same(t, want, art)
	})
}

func TestLoadSemanticGraphForMCP_BackfillWaitBound(t *testing.T) {
	origWait := graphLoadWaitTimeout
	origCache := graphBackfillCache
	t.Cleanup(func() {
		graphLoadWaitTimeout = origWait
		graphBackfillCache = origCache
	})
	graphLoadWaitTimeout = 50 * time.Millisecond

	tests := []struct {
		name           string
		backfiller     func(context.Context, string, string, string) *rsg.SemanticGraphArtifact
		wantArtifact   bool
		wantCallsAfter int
	}{
		{
			name: "timeout is not negatively cached so the next caller retries the backfill",
			backfiller: func(ctx context.Context, _ string, _, _ string) *rsg.SemanticGraphArtifact {
				<-ctx.Done()
				return nil
			},
			wantArtifact:   false,
			wantCallsAfter: 2,
		},
		{
			name: "prompt backfill result is cached so the next caller skips the backfiller",
			backfiller: func(_ context.Context, _ string, _, _ string) *rsg.SemanticGraphArtifact {
				return &rsg.SemanticGraphArtifact{Version: 2, GitSha: "alivebeef"}
			},
			wantArtifact:   true,
			wantCallsAfter: 1,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Helper()
			graphBackfillCache = newTTLCache(5*time.Minute, 256)
			var calls int32
			rs := &readService{graphBackfiller: func(ctx context.Context, owner, repo, sha string) *rsg.SemanticGraphArtifact {
				atomic.AddInt32(&calls, 1)
				return tt.backfiller(ctx, owner, repo, sha)
			}}
			graphDir := t.TempDir()

			// Generous ceiling: must stay far below the 65s bound this test guards against while
			// tolerating -race scheduling jitter around the 50ms injected deadline.
			deadline := graphLoadWaitTimeout + 5*time.Second

			start := time.Now()
			got := rs.loadSemanticGraphForMCP(context.Background(), graphDir, "acme", "lib", "waitsha", "")
			assert.Less(t, time.Since(start), deadline, "caller must not wait past its own load deadline")
			if tt.wantArtifact {
				require.NotNil(t, got)
				assert.Equal(t, "alivebeef", got.GitSha)
			} else {
				assert.Nil(t, got)
			}
			require.Equal(t, int32(1), atomic.LoadInt32(&calls))

			got2 := rs.loadSemanticGraphForMCP(context.Background(), graphDir, "acme", "lib", "waitsha", "")
			if tt.wantArtifact {
				assert.Same(t, got, got2, "second load must be served from the backfill cache")
			} else {
				assert.Nil(t, got2, "a timed-out wait must never be served from cache")
			}
			assert.Equal(t, int32(tt.wantCallsAfter), atomic.LoadInt32(&calls),
				"backfiller invocation count after a repeated load must reflect the cache decision")
		})
	}
}
