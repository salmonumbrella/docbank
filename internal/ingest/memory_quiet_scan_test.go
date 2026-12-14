package ingest

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestMemoryCheckpointFinishesPendingInventory(t *testing.T) {
	ctx := t.Context()
	w, root := newMemoryWatcher(t, map[string]string{"a.md": "A", "b.md": "B"})
	// The startup scan observed both files but cannot publish until they settle.
	require.Len(t, w.memory.quiet, 2)
	_, err := w.checkpointOne(ctx, root, "a.md", memoryTestHash("A"))
	require.NoError(t, err)
	require.Empty(t, w.memory.reconcile)
	b, err := w.checkpointOne(ctx, root, "b.md", memoryTestHash("B"))
	require.NoError(t, err)
	require.Empty(t, w.memory.quiet)
	require.True(t, w.memory.next.IsZero())
	// No timer remains to finish the inventory. Request a pass on the runner.
	require.Len(t, w.memory.reconcile, 1)
	<-w.memory.reconcile
	require.NoError(t, w.scan(ctx, root))
	_, err = w.ing.Store.ResolveMemoryCurrent(ctx, boundScope(t, w), b.LineageID)
	require.NoError(t, err)
	_, err = w.checkpointOne(ctx, root, "b.md", memoryTestHash("B"))
	require.NoError(t, err)
	require.Empty(t, w.memory.reconcile, "a point read alone must not trigger a scan")
}

func TestMemoryLateHintAfterCheckpoint(t *testing.T) {
	w, root := newMemoryWatcher(t, map[string]string{"a.md": "A"})
	ctx := t.Context()
	_, err := w.checkpointOne(ctx, root, "a.md", memoryTestHash("A"))
	require.NoError(t, err)
	// An OS notification can arrive after the writer already acknowledged
	// these exact bytes. Rehash the file without making it pending again.
	requireScanComplete(t, checkedScan(w.scanWithHints(ctx, root, watchScanHints{Dirty: map[string]struct{}{"a.md": {}}})))
	require.Empty(t, w.memory.quiet)
}

func TestMemoryFailedCheckpointReconciles(t *testing.T) {
	w, root := newMemoryWatcher(t, map[string]string{"a.md": "A"})
	ctx := t.Context()
	a := accepted(t, w, "a.md")
	_, err := w.checkpointOne(ctx, root, a.Path, memoryTestHash("B"))
	require.ErrorIs(t, err, ErrMemoryDifferent)
	require.Len(t, w.memory.reconcile, 1)
	<-w.memory.reconcile
	require.NoError(t, w.scan(ctx, root))
	_, err = w.ing.Store.ResolveMemoryCurrent(ctx, boundScope(t, w), a.LineageID)
	require.NoError(t, err)

	request := func(expected string) memoryReply {
		reply := make(chan memoryReply, 1)
		w.serveMemory(ctx, root, memoryRequest{ctx: ctx, ref: "future.md", expected: expected, reply: reply})
		return <-reply
	}
	require.ErrorIs(t, request(a.SHA256).err, ErrMemoryMissing)
	require.Len(t, w.memory.reconcile, 1)
	<-w.memory.reconcile
	require.NoError(t, w.scan(ctx, root))
	require.False(t, request("").changed)
	require.Empty(t, w.memory.reconcile, "an unchanged absence must not churn the inventory")
	_, err = w.ing.Store.ResolveMemoryCurrent(ctx, boundScope(t, w), a.LineageID)
	require.NoError(t, err)
}
