package transcription

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func awaitSignal(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
	}
}

// A chapter that reports done without its concept edges keeps stale edges until it is finalized
// again, so a saturated queue holds work back instead of dropping it.
func TestBoundedBackground_HoldsWorkWhenSaturated(t *testing.T) {
	b := newBoundedBackground(1)
	release := make(chan struct{})
	started := make(chan struct{}, 3)
	for i := 0; i < 3; i++ {
		b.submit(func() {
			started <- struct{}{}
			<-release
		})
	}

	awaitSignal(t, started, "the first unit")
	select {
	case <-started:
		t.Fatal("a second unit ran on a single slot")
	case <-time.After(50 * time.Millisecond):
	}

	close(release)
	awaitSignal(t, started, "the second unit")
	awaitSignal(t, started, "the third unit")

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	require.NoError(t, b.drain(ctx), "every unit must have run")
}

func TestBoundedBackground_DrainStopsQueuedWorkAndWaitsForRunningWork(t *testing.T) {
	b := newBoundedBackground(1)
	finish, running := make(chan struct{}), make(chan struct{})
	// Read only after drain returns, which happens after every submitted goroutine has exited.
	var ran int
	b.submit(func() {
		close(running)
		<-finish
		ran++
	})
	awaitSignal(t, running, "the running unit")
	b.submit(func() { ran++ })

	drained := make(chan error, 1)
	go func() { drained <- b.drain(context.Background()) }()
	select {
	case err := <-drained:
		t.Fatalf("drain returned before the running unit finished: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	close(finish)
	select {
	case err := <-drained:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("drain did not return after the running unit finished")
	}
	assert.Equal(t, 1, ran, "queued work must not start once a drain began")

	b.submit(func() { ran++ })
	require.NoError(t, b.drain(context.Background()), "a second drain is harmless")
	assert.Equal(t, 1, ran, "work submitted after a drain is not started")
}

type edgeSyncFinalizeStore struct {
	*mockFinalizeStore
	*fakeLlmEdgeStore
}

// The reuse path runs its edge extraction in the background. With every slot taken it waits for one
// rather than skipping the chapter.
func TestSyncLlmEdgesAsyncWaitsForASlotInsteadOfDropping(t *testing.T) {
	t.Setenv("MCP_LLM_EDGES", "true")
	for i := 0; i < cap(backgroundEdgeSyncs.slots); i++ {
		backgroundEdgeSyncs.slots <- struct{}{}
	}
	t.Cleanup(func() {
		for i := 0; i < cap(backgroundEdgeSyncs.slots); i++ {
			select {
			case <-backgroundEdgeSyncs.slots:
			default:
			}
		}
	})

	called := make(chan struct{}, 1)
	llm := &codeChapterMockLlm{fn: func(string, map[string]any) (LlmTextResult, error) {
		called <- struct{}{}
		return LlmTextResult{Text: `{"edges":[]}`}, nil
	}}
	_, prep := auditTestPrep(t)
	prep.ReuseContent = "reused chapter content"
	c := &TranscriptionCoordinator{deps: BodyDeps{
		Llm:           llm,
		FinalizeStore: &edgeSyncFinalizeStore{&mockFinalizeStore{}, &fakeLlmEdgeStore{concepts: llmEdgesFixture()}},
	}}

	c.syncLlmEdgesAsync(prep, "user-1")
	select {
	case <-called:
		t.Fatal("the extraction ran although every slot was taken")
	case <-time.After(50 * time.Millisecond):
	}

	<-backgroundEdgeSyncs.slots
	awaitSignal(t, called, "the queued extraction")
}
