package ingest

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"go.kenn.io/docbank/internal/store"
)

func accepted(t *testing.T, w *Watcher, ref string) store.MemoryObservation {
	t.Helper()
	root, err := w.openRoot(t.Context())
	require.NoError(t, err)
	defer func() { require.NoError(t, root.Close()) }()
	at := w.now()
	w.now = func() time.Time { return at }
	require.NoError(t, w.scan(t.Context(), root))
	at = at.Add(6 * time.Second)
	require.NoError(t, w.scan(t.Context(), root))
	o, err := w.ing.Store.MemoryObservation(t.Context(), w.MemoryCollectionID(), ref)
	require.NoError(t, err)
	return o
}

func replaceMemoryFile(t *testing.T, name, body string) {
	t.Helper()
	st, err := os.Stat(name)
	require.NoError(t, err)
	tmp := name + ".tmp"
	require.NoError(t, os.WriteFile(tmp, []byte(body), 0600))
	require.NoError(t, os.Chtimes(tmp, st.ModTime(), st.ModTime()))
	require.NoError(t, os.Rename(tmp, name))
}

func TestMemoryReplaceDeleteReuse(t *testing.T) {
	ctx := t.Context()
	w, root := newMemoryWatcher(t, map[string]string{"a.md": "A"})
	a := accepted(t, w, "a.md")
	checkpoint, err := w.checkpointOne(ctx, root, a.Path, a.SHA256)
	require.NoError(t, err)
	scope := store.MemoryHoldScope{VaultID: a.VaultID, CollectionID: a.CollectionID, Owner: "operator", Eligible: func(ref string) bool { return w.MemoryEligible(ref, false) }}
	hold, err := w.ing.Store.CreateMemoryHold(ctx, scope, store.MemoryHoldRequest{Observation: checkpoint, Key: "keep-a", Reason: "verify reuse"})
	require.NoError(t, err)
	name := filepath.Join(root.path, a.Path)
	replaceMemoryFile(t, name, "B")
	b := accepted(t, w, a.Path)
	require.Equal(t, a.NodeID, b.NodeID)
	require.NotEqual(t, a.ContentVersionID, b.ContentVersionID)
	require.NotEqual(t, a.LineageID, b.LineageID)
	require.NoError(t, os.Remove(name))
	for range 2 {
		require.NoError(t, w.scan(ctx, root))
	}
	require.NoError(t, os.WriteFile(name, []byte("B"), 0600))
	c := accepted(t, w, a.Path)
	require.NotEqual(t, b.NodeID, c.NodeID)
	require.NotEqual(t, b.LineageID, c.LineageID)
	require.Equal(t, a.Path, c.Path)
	require.Equal(t, b.SHA256, c.SHA256)
	holds, err := w.ing.Store.ListMemoryHolds(ctx, scope, a.CollectionID, "", 10)
	require.NoError(t, err)
	require.Equal(t, []store.MemoryHold{hold}, holds)
	require.True(t, checkpoint.Equal(holds[0].Observation))
	reader, err := w.ing.Blobs.OpenContext(ctx, checkpoint.SHA256)
	require.NoError(t, err)
	body, err := io.ReadAll(reader)
	require.NoError(t, reader.Close())
	require.NoError(t, err)
	require.Equal(t, "A", string(body))
}

func TestMemoryMove(t *testing.T) {
	w, root := newMemoryWatcher(t, map[string]string{"a.md": "A"})
	src := filepath.Join(root.path, "a.md")
	requireRenameEvidence(t, src)
	a := accepted(t, w, "a.md")
	require.NoError(t, os.Rename(src, filepath.Join(root.path, "b.md")))
	b := accepted(t, w, "b.md")
	require.Equal(t, a.LineageID, b.LineageID)
	require.Equal(t, a.NodeID, b.NodeID)
	require.Equal(t, a.ContentVersionID, b.ContentVersionID)
	require.NoError(t, os.WriteFile(src, []byte("A"), 0600))
	c := accepted(t, w, "a.md")
	require.NotEqual(t, b.NodeID, c.NodeID)
	require.NotEqual(t, b.LineageID, c.LineageID)
	p, err := w.ing.Store.Path(t.Context(), c.NodeID)
	require.NoError(t, err)
	require.Regexp(t, "^/notes/[.]memory-reuse/[a-f0-9-]{36}/a[.]md$", p)
	p, err = w.ing.Store.Path(t.Context(), b.NodeID)
	require.NoError(t, err)
	require.Equal(t, "/notes/a.md", p)
}

func TestMemoryAmbiguousMove(t *testing.T) {
	for _, tc := range []string{"restart", "hard links", "hidden link", "copy/delete"} {
		t.Run(tc, func(t *testing.T) {
			w, root := newMemoryWatcher(t, map[string]string{"a.md": "A"})
			src, dst := filepath.Join(root.path, "a.md"), filepath.Join(root.path, "b.md")
			a := accepted(t, w, "a.md")
			switch tc {
			case "restart":
				require.NoError(t, os.Rename(src, dst))
				w = memoryWithConfig(t, w, w.config)
				require.NoError(t, w.ActivateMemory(t.Context()))
			case "hard links", "hidden link":
				alias := "c.md"
				if tc == "hidden link" {
					alias = ".c.md"
				}
				if err := os.Link(src, filepath.Join(root.path, alias)); err != nil {
					t.Skip(err)
				}
				require.NoError(t, os.Rename(src, dst))
			case "copy/delete":
				require.NoError(t, os.WriteFile(dst, []byte("A"), 0600))
				require.NoError(t, os.Remove(src))
			}
			b := accepted(t, w, "b.md")
			require.NotEqual(t, a.LineageID, b.LineageID)
			require.NotEqual(t, a.NodeID, b.NodeID)
		})
	}
}

func TestMemoryReappearanceBreaksContinuity(t *testing.T) {
	w, root := newMemoryWatcher(t, map[string]string{"a.md": "A"})
	a := accepted(t, w, "a.md")
	name := filepath.Join(root.path, "a.md")
	require.NoError(t, os.Rename(name, name+".tmp"))
	require.NoError(t, w.scan(t.Context(), root))
	require.NoError(t, os.Rename(name+".tmp", name))
	b := accepted(t, w, "a.md")
	require.NotEqual(t, a.LineageID, b.LineageID)
	_, err := w.ing.Store.MemoryContinuation(t.Context(), boundScope(t, w), a.LineageID)
	require.ErrorIs(t, err, store.ErrNotFound)
}

func boundScope(t *testing.T, w *Watcher) store.MemoryScope {
	t.Helper()
	c, _, err := w.ing.Store.MemoryCollectionByWatch(t.Context(), w.config.Name)
	require.NoError(t, err)
	return store.MemoryScope{MemoryCollection: c, Eligible: func(ref string) bool { return w.MemoryEligible(ref, false) }}
}

func TestMemorySameBytesReplacementChain(t *testing.T) {
	w, root := newMemoryWatcher(t, map[string]string{"a.md": "A"})
	ctx, scope := t.Context(), boundScope(t, w)
	first := accepted(t, w, "a.md")
	name := filepath.Join(root.path, first.Path)
	last := first
	for range 3 {
		replaceMemoryFile(t, name, "A")
		next := accepted(t, w, first.Path)
		require.NotEqual(t, last.LineageID, next.LineageID)
		require.Equal(t, first.ContentVersionID, next.ContentVersionID)
		require.Equal(t, first.NodeID, next.NodeID)
		last = next
	}
	require.Equal(t, last.LineageID, accepted(t, w, first.Path).LineageID)
	_, err := w.ing.Store.ResolveMemoryCurrent(ctx, scope, first.LineageID)
	require.ErrorIs(t, err, store.ErrMemoryStale)
	candidate, err := w.ing.Store.MemoryContinuation(ctx, scope, first.LineageID)
	require.NoError(t, err)
	require.Equal(t, last.LineageID, candidate.LineageID)
	require.NoError(t, os.Remove(name))
	for range 2 {
		require.NoError(t, w.scan(ctx, root))
	}
	require.NoError(t, os.WriteFile(name, []byte("A"), 0600))
	reused := accepted(t, w, first.Path)
	require.NotEqual(t, last.NodeID, reused.NodeID)
	candidate, err = w.ing.Store.MemoryContinuation(ctx, scope, first.LineageID)
	require.Error(t, err)
	require.Zero(t, candidate)
}

func TestMemoryMassLossRestart(t *testing.T) {
	w, root := newMemoryWatcher(t, map[string]string{"a.md": "A"})
	ctx, scope := t.Context(), boundScope(t, w)
	a := accepted(t, w, "a.md")
	require.NoError(t, os.Remove(filepath.Join(root.path, a.Path)))
	for range 2 {
		_, err := w.checkpointOne(ctx, root, a.Path, a.SHA256)
		require.ErrorIs(t, err, ErrMemoryMissing)
		_, err = w.scanWithHints(ctx, root, watchScanHints{Dirty: map[string]struct{}{a.Path: {}}})
		require.NoError(t, err)
	}
	require.NoError(t, w.scan(ctx, root))
	_, err := w.ing.Store.ResolveMemoryCurrent(ctx, scope, a.LineageID)
	require.ErrorIs(t, err, store.ErrMemoryUnknown)
	raw, err := w.ing.Store.MemoryBindings(ctx, scope)
	require.NoError(t, err)
	require.Equal(t, []store.MemoryObservation{a}, raw)

	w = memoryWithConfig(t, w, w.config)
	require.NoError(t, w.ActivateMemory(ctx))
	root = openWatcherRoot(t, w)
	require.NoError(t, w.scan(ctx, root))
	_, err = w.ing.Store.ResolveMemoryCurrent(ctx, scope, a.LineageID)
	require.ErrorIs(t, err, store.ErrMemoryUnknown)
	require.NoError(t, w.scan(ctx, root))
	_, err = w.ing.Store.ResolveMemoryCurrent(ctx, scope, a.LineageID)
	require.ErrorIs(t, err, store.ErrMemoryMissing)
}

func TestMemoryScanLoss(t *testing.T) {
	for _, tc := range []string{"root swap", "partial listing", "access denied", "cancel", "reappeared", "read retry"} {
		t.Run(tc, func(t *testing.T) {
			w, root := newMemoryWatcher(t, map[string]string{"a.md": "A", "sub/b.md": "B"})
			ctx, scope := t.Context(), boundScope(t, w)
			a := accepted(t, w, "a.md")
			_, err := w.ing.Store.ResolveMemoryCurrent(ctx, scope, a.LineageID)
			require.NoError(t, err)
			name := filepath.Join(root.path, a.Path)
			require.NoError(t, os.Rename(name, name+".tmp"))
			work, cancel := context.WithCancel(ctx)
			defer cancel()
			switch tc {
			case "root swap":
				renameWatcherRoot(t, root, root.path+"-moved")
				require.NoError(t, os.Mkdir(root.path, 0700))
			case "partial listing":
				w.beforeDescend = func(ref string) {
					require.NoError(t, os.Rename(filepath.Join(root.path, ref), filepath.Join(root.path, "hidden")))
				}
			case "access denied":
				w.observeFile = func(watchSource, bool) (watchFileState, error) { return watchFileState{}, os.ErrPermission }
			case "cancel", "reappeared":
				w.mutate = func(_ context.Context, fn func() error) error {
					if tc == "cancel" {
						cancel()
					} else {
						require.NoError(t, os.Rename(name+".tmp", name))
					}
					return fn()
				}
			case "read retry":
				w.memory.beforeOpen = func(ref string) {
					w.memory.beforeOpen = nil
					file := filepath.Join(root.path, ref)
					require.NoError(t, os.Rename(file, file+".tmp"))
				}
			}
			complete, err := w.scanWithHints(work, root, watchScanHints{Reconcile: true})
			switch tc {
			case "root swap", "access denied":
				require.Error(t, err)
			case "partial listing":
				require.False(t, complete)
			case "cancel":
				require.ErrorIs(t, err, context.Canceled)
			}
			_, err = w.ing.Store.ResolveMemoryCurrent(ctx, scope, a.LineageID)
			require.ErrorIs(t, err, store.ErrMemoryUnknown)
			raw, err := w.ing.Store.MemoryBindings(ctx, scope)
			require.NoError(t, err)
			require.Len(t, raw, 2)
			switch tc {
			case "root swap":
				require.NoError(t, os.Remove(root.path))
				moved := root.path + "-moved"
				original := root.path
				root.path = moved
				renameWatcherRoot(t, root, original)
				root.path = original
			case "partial listing":
				require.NoError(t, os.Rename(filepath.Join(root.path, "hidden"), filepath.Join(root.path, "sub")))
			case "read retry":
				file := filepath.Join(root.path, "sub/b.md")
				require.NoError(t, os.Rename(file+".tmp", file))
			}
			if tc != "reappeared" {
				require.NoError(t, os.Rename(name+".tmp", name))
			}
			w.mutate, w.observeFile, w.beforeDescend = runTestMutation, nil, nil
			_, err = w.ing.Store.ResolveMemoryCurrent(ctx, scope, a.LineageID)
			require.ErrorIs(t, err, store.ErrMemoryUnknown)
			current := accepted(t, w, a.Path)
			require.Equal(t, a.NodeID, current.NodeID)
			_, err = w.ing.Store.ResolveMemoryCurrent(ctx, scope, current.LineageID)
			require.NoError(t, err)
		})
	}
}

func TestMemoryRebindRace(t *testing.T) {
	w, root := newMemoryWatcher(t, map[string]string{"a.md": "A"})
	ctx, scope := t.Context(), boundScope(t, w)
	a := accepted(t, w, "a.md")
	dst := filepath.Join(root.path, "b.md")
	require.NoError(t, os.Rename(filepath.Join(root.path, "a.md"), dst))
	w.beforeRebind = func(ref string) {
		require.Equal(t, "b.md", ref)
		replaceMemoryFile(t, dst, "B")
	}
	require.NoError(t, w.scan(ctx, root))
	_, err := w.ing.Store.ResolveMemoryCurrent(ctx, scope, a.LineageID)
	require.ErrorIs(t, err, store.ErrMemoryUnknown)
	raw, err := w.ing.Store.MemoryBindings(ctx, scope)
	require.NoError(t, err)
	require.Equal(t, []store.MemoryObservation{a}, raw)
}

func TestMemoryPointMismatch(t *testing.T) {
	w, root := newMemoryWatcher(t, map[string]string{"a.md": "A"})
	ctx, scope := t.Context(), boundScope(t, w)
	a := accepted(t, w, "a.md")
	got, err := w.checkpointOne(ctx, root, a.Path, memoryTestHash("B"))
	require.ErrorIs(t, err, ErrMemoryDifferent)
	require.Zero(t, got)
	_, err = w.ing.Store.ResolveMemoryCurrent(ctx, scope, a.LineageID)
	require.ErrorIs(t, err, store.ErrMemoryUnknown)
	raw, err := w.ing.Store.MemoryBindings(ctx, scope)
	require.NoError(t, err)
	require.Equal(t, []store.MemoryObservation{a}, raw)
	require.NoError(t, w.scan(ctx, root))
	got, err = w.ing.Store.ResolveMemoryCurrent(ctx, scope, a.LineageID)
	require.NoError(t, err)
	require.Equal(t, a.SHA256, got.SHA256)
	require.NoError(t, os.WriteFile(filepath.Join(root.path, a.Path), []byte("B"), 0600))
	b, err := w.checkpointOne(ctx, root, a.Path, memoryTestHash("B"))
	require.NoError(t, err)
	require.Equal(t, memoryTestHash("B"), b.SHA256)
	require.NotEqual(t, a.ContentVersionID, b.ContentVersionID)
}

func TestMemoryRemountAndExclusion(t *testing.T) {
	w, root := newMemoryWatcher(t, map[string]string{"sub/a.md": "A", "b.md": "B"})
	ctx, old := t.Context(), boundScope(t, w)
	a := accepted(t, w, "sub/a.md")
	cfg := w.config
	cfg.Memory = "preview"
	cfg.Exclude = []string{"sub"}
	p, err := memoryWithConfig(t, w, cfg).PreviewMemory(ctx)
	require.NoError(t, err)
	cfg.Memory = p.Activation
	next := memoryWithConfig(t, w, cfg)
	require.NoError(t, next.ActivateMemory(ctx))
	require.Error(t, w.scan(ctx, root))
	_, err = w.ing.Store.ResolveMemoryCurrent(ctx, old, a.LineageID)
	require.Error(t, err)
	next.beforeDescend = func(string) { t.Fatal("entered excluded subtree") }
	b := accepted(t, next, "b.md")
	scope := boundScope(t, next)
	_, err = w.ing.Store.ResolveMemoryCurrent(ctx, scope, b.LineageID)
	require.NoError(t, err)
	_, err = w.ing.Store.ResolveMemoryCurrent(ctx, scope, a.LineageID)
	require.ErrorIs(t, err, store.ErrNotFound)
	got, err := w.ing.Store.MemoryObservation(ctx, a.CollectionID, a.Path)
	require.NoError(t, err)
	require.Equal(t, a, got)
}

func TestMemoryDivergedSibling(t *testing.T) {
	w, root := newMemoryWatcher(t, map[string]string{"a.md": "A", "b.md": "B"})
	ctx, scope := t.Context(), boundScope(t, w)
	a := accepted(t, w, "a.md")
	b := accepted(t, w, "b.md")
	hash, size, err := w.ing.Blobs.WriteContext(ctx, strings.NewReader("independent"))
	require.NoError(t, err)
	manual, _, err := w.ing.Store.ReplaceContent(ctx, a.NodeID, store.UnconditionalRev, hash, size, "text/plain")
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(root.path, a.Path), []byte("new"), 0600))
	accepted(t, w, b.Path)
	require.NoError(t, w.scan(ctx, root))
	_, err = w.ing.Store.ResolveMemoryCurrent(ctx, scope, b.LineageID)
	require.NoError(t, err)
	_, err = w.ing.Store.ResolveMemoryCurrent(ctx, scope, a.LineageID)
	require.ErrorIs(t, err, store.ErrMemoryStale)
	head, err := w.ing.Store.NodeByID(ctx, a.NodeID)
	require.NoError(t, err)
	require.Equal(t, manual.CurrentVersionID, head.CurrentVersionID)
}

func TestMemoryMinorityLoss(t *testing.T) {
	w, root := newMemoryWatcher(t, map[string]string{"a.md": "A", "b.md": "B"})
	ctx, scope := t.Context(), boundScope(t, w)
	a := accepted(t, w, "a.md")
	b := accepted(t, w, "b.md")
	require.NoError(t, os.Remove(filepath.Join(root.path, a.Path)))
	require.NoError(t, w.scan(ctx, root))
	_, err := w.ing.Store.ResolveMemoryCurrent(ctx, scope, a.LineageID)
	require.ErrorIs(t, err, store.ErrMemoryMissing)
	got, err := w.ing.Store.ResolveMemoryCurrent(ctx, scope, b.LineageID)
	require.NoError(t, err)
	require.Equal(t, b, got)
}
