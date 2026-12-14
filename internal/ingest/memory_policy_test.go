package ingest

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"go.kenn.io/docbank/internal/config"
	"go.kenn.io/docbank/internal/store"
)

func memoryPreviewWatcher(t *testing.T, src string) *Watcher {
	t.Helper()
	src, err := filepath.EvalSymlinks(src)
	require.NoError(t, err)
	cfg := config.WatchConfig{Name: "notes", Source: src, Destination: "/notes", Memory: "preview", Exclude: []string{"private"}, ExcludePatterns: []string{"sec*"}}
	w, err := NewWatcher(newTestIngester(t), t.TempDir(), cfg, func(context.Context, func() error) error { t.Fatal("preview mutated"); return nil }, nil)
	require.NoError(t, err)
	return w
}

func TestMemoryEligibility(t *testing.T) {
	w := memoryPreviewWatcher(t, t.TempDir())
	for _, p := range []string{".env.md", "private/x.md", "../x.md", "a//b.md", "x.tmp.md", "~$draft.md", "a.txt", "a.sync-conflict-1.md", "C:/x.md", "a\\b.md", "secret/x.md", "ops/.cache/a.md", "ops/#tmp/a.md", "a.BAK.md", "a~/x.md", "\xff.md", "/x.md", "a\x00.md"} {
		require.False(t, w.MemoryEligible(p, false), p)
	}
	require.True(t, w.MemoryEligible("ops/café.MD", false))
	require.True(t, w.MemoryEligible("ops", true))
}

func TestMemoryPreview(t *testing.T) {
	root := writeTree(t, map[string]string{"b.md": "b", "ops/a.MD": "a", "private/hidden.md": "h", "secret/x.md": "s", ".tmp/x.md": "t", "a.txt": "x"})
	w := memoryPreviewWatcher(t, root)
	w.config.Profile = "notes-text"
	if err := os.Symlink(filepath.Join(root, "b.md"), filepath.Join(root, "link.md")); err != nil {
		t.Skip(err)
	}
	w.beforeObserve = func(string) { t.Fatal("preview observed leaf") }
	w.beforeDescend = func(rel string) { require.Equal(t, "ops", rel) }
	p, err := w.PreviewMemory(t.Context())
	require.NoError(t, err)
	require.Equal(t, []string{"b.md", "ops/a.MD"}, p.Included)
	require.Equal(t, []string{".tmp", "a.txt", "link.md", "private", "secret"}, p.Excluded)
	require.Equal(t, 10, p.EntryUnits)
	require.Equal(t, 32768, p.EntryLimit)
	require.False(t, p.PollingExpected)
	require.NotEmpty(t, p.Retention)
	require.Len(t, p.Activation, 101)
	require.Equal(t, "enroll", p.Action)
	require.Equal(t, p.Activation[:36], p.CollectionID)
	require.Equal(t, "/notes", p.Destination)
	require.Equal(t, "notes-text", p.Profile)
	w.config.Profile = ""
	w.config.Profiles = config.WatchProfiles{"document": "docs"}
	routed, err := w.PreviewMemory(t.Context())
	require.NoError(t, err)
	require.Equal(t, "docs", routed.Profiles["document"])
	require.Error(t, w.Run(t.Context()))
}

func memoryWithConfig(t *testing.T, w *Watcher, cfg config.WatchConfig) *Watcher {
	t.Helper()
	next, err := NewWatcher(w.ing, w.vaultRoot, cfg, runTestMutation, nil)
	require.NoError(t, err)
	return next
}

func TestMemoryPreviewRejectsUnsafeLocations(t *testing.T) {
	ctx := t.Context()
	w := memoryPreviewWatcher(t, writeTree(t, map[string]string{"ops/notes.md": "A"}))
	w.ProtectMemoryPaths(filepath.Join(w.config.Source, "ops"))
	p, err := w.PreviewMemory(ctx)
	require.Error(t, err)
	require.Empty(t, p.Activation)

	cfg := w.config
	cfg.Source = w.vaultRoot
	_, err = memoryWithConfig(t, w, cfg).PreviewMemory(ctx)
	require.Error(t, err)

	cfg.Source = filepath.Join(t.TempDir(), "linked")
	if err := os.Symlink(w.config.Source, cfg.Source); err == nil {
		_, err = memoryWithConfig(t, w, cfg).PreviewMemory(ctx)
		require.ErrorIs(t, err, ErrSourceChanged)
	}

	// A directory replaced between listing and descent invalidates the preview.
	w = memoryWithConfig(t, w, w.config)
	w.beforeDescend = func(rel string) {
		require.NoError(t, os.Rename(filepath.Join(w.config.Source, rel), filepath.Join(w.config.Source, "other")))
		require.NoError(t, os.Mkdir(filepath.Join(w.config.Source, rel), 0700))
	}
	p, err = w.PreviewMemory(ctx)
	require.ErrorIs(t, err, ErrSourceChanged)
	require.Empty(t, p.Activation)
	_, _, err = w.ing.Store.MemoryCollectionByWatch(ctx, w.config.Name)
	require.ErrorIs(t, err, store.ErrNotFound)
}

func TestMemoryPreviewAudit(t *testing.T) {
	w := memoryPreviewWatcher(t, t.TempDir())
	ctx := t.Context()
	s := w.ing.Store
	before, err := w.PreviewMemory(ctx)
	require.NoError(t, err)
	cfg := w.config
	cfg.Memory = before.Activation
	require.NoError(t, memoryWithConfig(t, w, cfg).ActivateMemory(ctx))
	n, err := s.Mkdir(ctx, s.RootID(), "notes")
	require.NoError(t, err)
	plan, err := s.PreviewInitialAudit(ctx, n.ID, "api", nil)
	require.NoError(t, err)
	_, err = s.EnableInitialAudit(ctx, plan)
	require.NoError(t, err)
	restarted := memoryWithConfig(t, w, cfg)
	require.ErrorIs(t, restarted.ActivateMemory(ctx), store.ErrAuditMutationUnsupported)
	require.True(t, restarted.MemorySuspended())
	blocked, err := restarted.PreviewMemory(ctx)
	require.ErrorIs(t, err, store.ErrAuditMutationUnsupported)
	require.Empty(t, blocked.Activation)
}

func TestMemoryReattach(t *testing.T) {
	ctx := t.Context()
	w := memoryPreviewWatcher(t, writeTree(t, map[string]string{"a.md": "A"}))
	p, err := w.PreviewMemory(ctx)
	require.NoError(t, err)
	cfg := w.config
	cfg.Memory = p.Activation
	active := memoryWithConfig(t, w, cfg)
	require.NoError(t, active.ActivateMemory(ctx))
	require.NoError(t, memoryWithConfig(t, w, cfg).ActivateMemory(ctx))
	resume, err := w.PreviewMemory(ctx)
	require.NoError(t, err)
	require.Equal(t, "resume", resume.Action)
	require.Equal(t, p.Activation, resume.Activation)
	firstRoot, err := active.openRoot(ctx)
	require.NoError(t, err)
	require.NoError(t, active.scan(ctx, firstRoot))
	first, err := active.checkpointOne(ctx, firstRoot, "a.md", memoryTestHash("A"))
	require.NoError(t, firstRoot.Close())
	require.NoError(t, err)
	// Close the original handle before replacing the root (also works on Windows).
	oldRoot := filepath.Join(t.TempDir(), "old")
	require.NoError(t, os.Rename(cfg.Source, oldRoot))
	require.NoError(t, os.Mkdir(cfg.Source, 0700))
	suspended := memoryWithConfig(t, w, cfg)
	require.ErrorIs(t, suspended.ActivateMemory(ctx), store.ErrMemoryBinding)
	require.True(t, suspended.MemorySuspended())
	require.ErrorIs(t, suspended.Run(ctx), ErrMemoryInaccessible)
	require.NoError(t, os.WriteFile(filepath.Join(cfg.Source, "a.md"), []byte("A"), 0600))
	p2, err := suspended.PreviewMemory(ctx)
	require.NoError(t, err)
	require.True(t, suspended.MemorySuspended())
	require.Equal(t, "reattach", p2.Action)
	require.Equal(t, p.CollectionID, p2.CollectionID)
	require.NotEqual(t, p.Activation, p2.Activation)
	cfg.Memory = p2.Activation
	attached := memoryWithConfig(t, w, cfg)
	require.Equal(t, active.MemoryCollectionID(), attached.MemoryCollectionID())
	require.NoError(t, attached.ActivateMemory(ctx))
	attachedRoot := openWatcherRoot(t, attached)
	require.NoError(t, attached.scan(ctx, attachedRoot))
	again, err := attached.checkpointOne(ctx, attachedRoot, "a.md", first.SHA256)
	require.NoError(t, err)
	require.Equal(t, first.SHA256, again.SHA256)
	require.NotEqual(t, first.LineageID, again.LineageID)
	require.Equal(t, first.NodeID, again.NodeID)
	require.Equal(t, first.ContentVersionID, again.ContentVersionID)
	current, _, err := attached.ing.Store.MemoryReadiness(ctx, first)
	require.NoError(t, err)
	require.True(t, current, "the original receipt still resolves to the unchanged version")
	require.NoError(t, memoryWithConfig(t, w, cfg).ActivateMemory(ctx))
	require.ErrorIs(t, active.ActivateMemory(ctx), store.ErrMemoryBinding)
}

func TestMemoryNarrowPolicy(t *testing.T) {
	ctx := t.Context()
	w := memoryPreviewWatcher(t, writeTree(t, map[string]string{"one/a.md": "A", "two/b.md": "B"}))
	p, err := w.PreviewMemory(ctx)
	require.NoError(t, err)
	cfg := w.config
	cfg.Memory = p.Activation
	active := memoryWithConfig(t, w, cfg)
	require.NoError(t, active.ActivateMemory(ctx))
	root := openWatcherRoot(t, active)
	changed := cfg
	changed.Exclude = []string{"private", "one"}
	require.ErrorIs(t, memoryWithConfig(t, w, changed).ActivateMemory(ctx), store.ErrMemoryBinding)
	changed.Memory = "preview"
	preview := memoryWithConfig(t, w, changed)
	preview.beforeDescend = func(dir string) { require.Equal(t, "two", dir) }
	p2, err := preview.PreviewMemory(ctx)
	require.NoError(t, err)
	require.Equal(t, "narrow", p2.Action)
	require.Equal(t, p.CollectionID, p2.CollectionID)
	require.Equal(t, []string{"two/b.md"}, p2.Included)
	changed.Memory = p2.Activation
	narrower := memoryWithConfig(t, w, changed)
	require.Equal(t, active.MemoryCollectionID(), narrower.MemoryCollectionID())
	require.NoError(t, narrower.ActivateMemory(ctx))
	require.ErrorIs(t, active.verifyMemoryRoot(ctx, root), store.ErrMemoryBinding)
	require.ErrorIs(t, active.ActivateMemory(ctx), store.ErrMemoryBinding)
	_, err = w.PreviewMemory(ctx)
	require.ErrorIs(t, err, store.ErrMemoryBinding)
	changed.Memory = "preview"
	changed.ExcludePatterns = []string{"*.md"}
	_, err = memoryWithConfig(t, w, changed).PreviewMemory(ctx)
	require.ErrorIs(t, err, store.ErrMemoryBinding)
}

func TestMemoryRootWitnessIgnoresMountID(t *testing.T) {
	id := watchFileIdentity{object: watchObjectKey{mount: 4, file: 99}, birth: validWatchBirth(123, 45)}
	first, err := memoryRootDigest(17, id)
	require.NoError(t, err)
	id.object.mount = 55
	remounted, err := memoryRootDigest(17, id)
	require.NoError(t, err)
	require.Equal(t, first, remounted)
	changed, err := memoryRootDigest(18, id)
	require.NoError(t, err)
	require.NotEqual(t, first, changed)
	id.birth.nanoseconds++
	replaced, err := memoryRootDigest(17, id)
	require.NoError(t, err)
	require.NotEqual(t, first, replaced)
}

func TestMemoryRestoredReservation(t *testing.T) {
	ctx := t.Context()
	w := memoryPreviewWatcher(t, writeTree(t, map[string]string{"one.md": "A"}))
	cfg := w.config
	cfg.Memory = ""
	require.NoError(t, CheckWatchReservation(ctx, w.ing.Store, cfg))
	p, err := w.PreviewMemory(ctx)
	require.NoError(t, err)
	cfg.Memory = p.Activation
	require.NoError(t, memoryWithConfig(t, w, cfg).ActivateMemory(ctx))
	// Removing the watch from configuration never releases the name.
	require.NoError(t, w.ing.Store.DeleteWatchSourceAbsencesExcept(ctx, nil))
	ordinary := cfg
	ordinary.Memory = ""
	require.ErrorIs(t, CheckWatchReservation(ctx, w.ing.Store, ordinary), store.ErrMemoryBinding)
	require.NoError(t, CheckWatchReservation(ctx, w.ing.Store, w.config))
	var backup bytes.Buffer
	require.NoError(t, w.ing.Store.ExportMetadata(ctx, &backup))
	restored := newTestIngester(t)
	require.NoError(t, restored.Store.ImportMetadata(ctx, &backup))
	require.ErrorIs(t, CheckWatchReservation(ctx, restored.Store, ordinary), store.ErrMemoryBinding)
	handle, err := NewWatcher(restored, t.TempDir(), cfg, runTestMutation, nil)
	require.NoError(t, err)
	require.ErrorIs(t, handle.ActivateMemory(ctx), store.ErrMemoryBinding)
	require.True(t, handle.MemorySuspended())
	next, err := handle.PreviewMemory(ctx)
	require.NoError(t, err)
	require.Equal(t, "reattach", next.Action)
	require.Equal(t, p.CollectionID, next.CollectionID)
	require.NotEqual(t, p.Activation, next.Activation)
	cfg.Memory = next.Activation
	require.NoError(t, memoryWithConfig(t, handle, cfg).ActivateMemory(ctx))
}
