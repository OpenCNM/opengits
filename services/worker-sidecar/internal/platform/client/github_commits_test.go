package client

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestFetchMultiLineFileCommits(t *testing.T) {
	t.Run("skips network when token is empty", func(t *testing.T) {
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
		}))
		defer srv.Close()

		got := FetchMultiLineFileCommits(context.Background(), srv.URL, "", "org", "repo", "main", []string{"raft.go"})
		assert.Empty(t, got)
		assert.Equal(t, int32(0), calls.Load())
	})

	t.Run("keeps only substantive multi-line bodies, strips trailers, and caches per file", func(t *testing.T) {
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			assert.Equal(t, "/graphql", r.URL.Path)
			assert.Equal(t, "Bearer tok-test", r.Header.Get("Authorization"))
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": map[string]any{
					"repository": map[string]any{
						"object": map[string]any{
							"f0": map[string]any{
								"nodes": []map[string]any{
									{
										"oid":             "1111111aaaa",
										"messageHeadline": "Merge pull request #99 from org/fix",
										"messageBody":     "Long merge body that should still be skipped because headline is a merge commit.",
									},
									{
										"oid":             "2222222bbbb",
										"messageHeadline": "fix typo in comment",
										"messageBody":     "Signed-off-by: Dev <dev@example.com>\nCo-authored-by: Bot <bot@example.com>",
									},
									{
										"oid":             "3333333cccc",
										"messageHeadline": "Split commitLock from stateLock",
										"messageBody":     "Holding stateLock while applying logs to FSM deadlocked when Apply raced with snapshot restore.\n\nSigned-off-by: Author <a@b.com>",
									},
								},
							},
						},
					},
				},
			})
		}))
		defer srv.Close()

		got := FetchMultiLineFileCommits(context.Background(), srv.URL, "tok-test", "hashicorp", "raft-cache-test", "sha123", []string{"raft.go"})
		require.Len(t, got, 1)
		assert.Equal(t, "3333333", got[0].Sha)
		assert.Equal(t, "raft.go", got[0].File)
		assert.Equal(t, "Split commitLock from stateLock", got[0].Subject)
		assert.Contains(t, got[0].Body, "deadlocked when Apply raced with snapshot restore")
		assert.NotContains(t, got[0].Body, "Signed-off-by")
		assert.Equal(t, int32(1), calls.Load())

		// Second call hits in-process cache without another network round-trip.
		gotCached := FetchMultiLineFileCommits(context.Background(), srv.URL, "tok-test", "hashicorp", "raft-cache-test", "sha123", []string{"raft.go"})
		require.Len(t, gotCached, 1)
		assert.Equal(t, int32(1), calls.Load())
	})
}
