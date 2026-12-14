package ingest

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	"go.kenn.io/docbank/internal/store"
)

// Neither a stable path nor unchanged bytes prove the same file is present.
func TestMemoryCurrentBeforeScan(t *testing.T) {
	w, root := newMemoryWatcher(t, map[string]string{"a.md": "A"})
	ctx := t.Context()
	a, err := w.checkpointOne(ctx, root, "a.md", memoryTestHash("A"))
	require.NoError(t, err)
	require.NoError(t, w.VerifyMemorySource(ctx, a))
	bad := a
	bad.Path = ".private.md"
	require.ErrorIs(t, w.VerifyMemorySource(ctx, bad), ErrMemoryInaccessible)
	file := filepath.Join(root.path, "a.md")
	info, err := os.Stat(file)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(file, []byte("B"), 0600))
	require.NoError(t, os.Chtimes(file, info.ModTime(), info.ModTime()))
	require.ErrorIs(t, w.VerifyMemorySource(ctx, a), ErrMemoryDifferent)
	require.NoError(t, os.WriteFile(file+".new", []byte("A"), 0600))
	require.NoError(t, os.Chtimes(file+".new", info.ModTime(), info.ModTime()))
	require.NoError(t, os.Rename(file+".new", file))
	require.ErrorIs(t, w.VerifyMemorySource(ctx, a), store.ErrMemoryStale)
	require.NoError(t, os.Remove(file))
	require.ErrorIs(t, w.VerifyMemorySource(ctx, a), ErrMemoryMissing)
	require.NoError(t, os.Rename(root.path, root.path+".away"))
	t.Cleanup(func() { require.NoError(t, os.Rename(root.path+".away", root.path)) })
	require.ErrorIs(t, w.VerifyMemorySource(ctx, a), ErrMemoryInaccessible)
	after, err := w.ing.Store.MemoryObservation(ctx, a.CollectionID, a.Path)
	require.NoError(t, err)
	require.True(t, a.Equal(after))
}
