package ingest

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	"go.kenn.io/docbank/internal/store"
)

func TestMemoryOKFAbsence(t *testing.T) {
	w, root := newMemoryWatcher(t, map[string]string{"ops/a.md": "body"})
	ctx := t.Context()
	require.NoError(t, w.VerifyMemoryAbsence(ctx, "SKILL.md"))
	require.NoError(t, w.VerifyMemoryAbsence(ctx, "ops/index.md"))
	require.NoError(t, w.VerifyMemoryEntry(ctx, "ops/a.md", 4))
	require.Error(t, w.VerifyMemoryEntry(ctx, "ops/a.md", 5))
	require.Error(t, w.VerifyMemoryEntry(ctx, "ops/index.md", 0))
	for _, ref := range []string{"ops/a.md", "missing/index.md", "ops/a.md/index.md", ".hidden.md", "../escape.md"} {
		require.Error(t, w.VerifyMemoryAbsence(ctx, ref), ref)
	}
	require.NoError(t, os.WriteFile(filepath.Join(root.path, "SKILL.md"), nil, 0600))
	require.Error(t, w.VerifyMemoryAbsence(ctx, "SKILL.md"))
	if err := os.Symlink("nowhere", filepath.Join(root.path, "ops", "index.md")); err == nil {
		require.Error(t, w.VerifyMemoryAbsence(ctx, "ops/index.md"))
	}
	if err := os.Symlink("ops", filepath.Join(root.path, "alias")); err == nil {
		require.Error(t, w.VerifyMemoryAbsence(ctx, "alias/SKILL.md"))
	}
	require.NoError(t, os.Rename(root.path, root.path+".away"))
	t.Cleanup(func() { require.NoError(t, os.Rename(root.path+".away", root.path)) })
	require.Error(t, w.VerifyMemoryAbsence(ctx, "log.md"))
}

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
