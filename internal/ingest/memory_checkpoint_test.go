package ingest

import (
	"context"
	"crypto/sha256"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
	"go.kenn.io/docbank/internal/config"
	"go.kenn.io/docbank/internal/store"
)

func memoryTestHash(s string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(s))) }

func newMemoryWatcher(t *testing.T, files map[string]string) (*Watcher, *watchRoot) {
	t.Helper()
	ing := newTestIngester(t)
	vault, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	source, err := filepath.EvalSymlinks(writeTree(t, files))
	require.NoError(t, err)
	cfg := config.WatchConfig{Name: "notes", Source: source, Destination: "/notes", Memory: "preview", CaptureOnChange: true, MinimumAge: config.Duration(5 * time.Second), ScanInterval: config.Duration(15 * time.Minute)}
	preview, err := NewWatcher(ing, vault, cfg, runTestMutation, slog.New(slog.DiscardHandler))
	require.NoError(t, err)
	p, err := preview.PreviewMemory(t.Context())
	require.NoError(t, err)
	cfg.Memory = p.Activation
	w, err := NewWatcher(ing, vault, cfg, runTestMutation, slog.New(slog.DiscardHandler))
	require.NoError(t, err)
	require.NoError(t, w.ActivateMemory(t.Context()))
	root := openWatcherRoot(t, w)
	require.NoError(t, w.scan(t.Context(), root))
	return w, root
}

func TestMemoryAtomicSave(t *testing.T) {
	w, root := newMemoryWatcher(t, map[string]string{"a.md": "A", "other.md": "C"})
	first, err := w.checkpointOne(t.Context(), root, "a.md", memoryTestHash("A"))
	require.NoError(t, err)
	file := filepath.Join(root.path, "a.md")
	st, err := os.Stat(file)
	require.NoError(t, err)
	tmp := file + ".tmp"
	require.NoError(t, os.WriteFile(tmp, []byte("B"), 0600))
	require.NoError(t, os.Chtimes(tmp, st.ModTime(), st.ModTime()))
	require.NoError(t, os.Rename(tmp, file))
	bad, err := w.checkpointOne(t.Context(), root, "a.md", memoryTestHash("A"))
	require.ErrorIs(t, err, ErrMemoryDifferent)
	require.Zero(t, bad)
	var mismatch *MemoryMismatchError
	require.ErrorAs(t, err, &mismatch)
	require.Equal(t, memoryTestHash("B"), mismatch.SHA256)
	require.Equal(t, int64(1), mismatch.Size)
	got, err := w.checkpointOne(t.Context(), root, "a.md", memoryTestHash("B"))
	require.NoError(t, err)
	require.Equal(t, memoryTestHash("B"), got.SHA256)
	require.NotEqual(t, first.ContentVersionID, got.ContentVersionID)
	require.NotEqual(t, first.LineageID, got.LineageID)
}

func TestMemoryPointIsolation(t *testing.T) {
	w, root := newMemoryWatcher(t, map[string]string{"sub/a.md": "A\r\n", "empty.md": "", "sibling.md": "private"})
	var opened []string
	w.memory.beforeOpen = func(ref string) { opened = append(opened, ref) }
	for ref, want := range map[string]string{"sub/a.md": "A\r\n", "empty.md": ""} {
		opened = nil
		got, err := w.checkpointOne(t.Context(), root, ref, memoryTestHash(want))
		require.NoError(t, err)
		require.Equal(t, int64(len(want)), got.Size)
		require.Equal(t, memoryTestHash(want), got.SHA256)
		require.Equal(t, []string{ref, ref, ref, ref}, opened)
	}
	_, err := w.ing.Store.NodeByPath(t.Context(), "/notes/sibling.md")
	require.ErrorIs(t, err, store.ErrNotFound)
	for _, ref := range []string{"sub/A.md", "Sub/a.md", "missing.md"} {
		_, err = w.checkpointOne(t.Context(), root, ref, memoryTestHash(""))
		if _, lookup := os.Lstat(filepath.Join(root.path, ref)); lookup == nil {
			require.ErrorIs(t, err, ErrMemoryInaccessible)
		} else {
			require.ErrorIs(t, err, ErrMemoryMissing)
		}
	}
	for _, ref := range []string{"../x.md", "/a.md", ".hidden.md", "sub/a.tmp.md", "a.txt"} {
		_, err = w.checkpointOne(t.Context(), root, ref, memoryTestHash(""))
		require.ErrorIs(t, err, ErrMemoryInaccessible)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err = w.checkpointOne(ctx, root, "empty.md", memoryTestHash(""))
	require.ErrorIs(t, err, context.Canceled)
}

func TestMemoryQuietBurst(t *testing.T) {
	w, root := newMemoryWatcher(t, map[string]string{"a.md": "initial"})
	file := filepath.Join(root.path, "a.md")
	start := time.Now()
	at := start
	w.now = func() time.Time { return at }
	for i := range 4 {
		at = start.Add(time.Duration(i) * 2 * time.Second)
		tmp := file + ".tmp"
		text := fmt.Sprintf("fragment-%03d", i)
		if i == 3 {
			text = "final-end"
		}
		require.NoError(t, os.WriteFile(tmp, []byte(text), 0600))
		require.NoError(t, os.Chtimes(tmp, start, start))
		require.NoError(t, os.Rename(tmp, file))
		require.NoError(t, w.scan(t.Context(), root))
	}
	at = at.Add(5*time.Second - time.Nanosecond)
	require.NoError(t, w.scan(t.Context(), root))
	_, err := w.ing.Store.NodeByPath(t.Context(), "/notes/a.md")
	require.ErrorIs(t, err, store.ErrNotFound)
	got, err := w.checkpointOne(t.Context(), root, "a.md", memoryTestHash("final-end"))
	require.NoError(t, err)
	at = at.Add(time.Second)
	require.NoError(t, w.scan(t.Context(), root))
	versions, count, err := w.ing.Store.ContentVersions(t.Context(), got.NodeID, 10, 0)
	require.NoError(t, err)
	require.Equal(t, 1, count)
	require.Equal(t, memoryTestHash("final-end"), versions[0].BlobHash)
	require.NoError(t, os.WriteFile(file, []byte("long pause"), 0600))
	require.NoError(t, w.scan(t.Context(), root))
	at = at.Add(5 * time.Second)
	require.NoError(t, w.scan(t.Context(), root))
	_, count, err = w.ing.Store.ContentVersions(t.Context(), got.NodeID, 10, 0)
	require.NoError(t, err)
	require.Equal(t, 2, count)
}

func TestMemoryCheckpointFairness(t *testing.T) {
	files := map[string]string{"a.md": "first"}
	for i := range 7 {
		files[fmt.Sprintf("s%03d.md", i)] = "sibling"
	}
	w, root := newMemoryWatcher(t, files)
	w.memory.yieldEvery = 4
	source := newFakeWatchNotificationSource(root.path)
	w.notifications = source
	w.memory.start()
	ctx := t.Context()
	replies := make(chan memoryReply, 32)
	// Keep requests queued while inventory advances. The first request races
	// the already inventoried a.md, all subsequent requests are cheap probes.
	w.beforeObserve = func(ref string) {
		switch ref {
		case "s001.md":
			require.NoError(t, os.WriteFile(filepath.Join(root.path, "a.md"), []byte("second"), 0600))
			w.memory.requests <- memoryRequest{ctx: ctx, done: w.memory.done, ref: "a.md", expected: memoryTestHash("second"), reply: replies}
		case "s002.md":
			require.Len(t, replies, 1)
			first := <-replies
			require.NoError(t, first.err)
			require.Equal(t, memoryTestHash("second"), first.observation.SHA256)
		case "s006.md":
			require.Len(t, replies, 1, "one more request after the next four entries")
		}
		if ref >= "s001.md" && len(w.memory.requests) < cap(w.memory.requests) {
			w.memory.requests <- memoryRequest{ctx: ctx, done: w.memory.done, ref: "a.md", reply: replies}
		}
	}
	requireScanComplete(t, checkedScan(w.scanWithHints(ctx, root, watchScanHints{Reconcile: true})))
	require.Equal(t, 1, source.endScans)
	require.Empty(t, w.memory.requests)
	require.True(t, w.observations["a.md"].processed)
	require.Equal(t, memoryTestHash("second"), w.observations["a.md"].digest)
	w.memory.stop()
	_, err := w.Checkpoint(ctx, "a.md", memoryTestHash("first"))
	require.ErrorIs(t, err, ErrMemoryStopped)
}

func TestMemoryCheckpointDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w, root := newMemoryWatcher(t, map[string]string{"a.md": "A"})
		w.newNotifications = func(name string, _ exclusions) (watchNotificationSource, error) {
			return newFakeWatchNotificationSource(name), nil
		}
		entered, release := make(chan struct{}), make(chan struct{})
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		blockStartup := sync.OnceFunc(func() { close(entered); <-release })
		go func() { done <- w.run(ctx, root, blockStartup) }()
		<-entered
		busy, stop := context.WithTimeout(ctx, time.Second)
		defer stop()
		_, err := w.Checkpoint(busy, "a.md", memoryTestHash("A"))
		close(release)
		defer func() { cancel(); require.ErrorIs(t, <-done, context.Canceled) }()
		require.ErrorIs(t, err, context.DeadlineExceeded)
		synctest.Wait()
		_, err = w.ing.Store.MemoryObservation(ctx, w.MemoryCollectionID(), "a.md")
		require.ErrorIs(t, err, store.ErrNotFound)
		got, err := w.Checkpoint(ctx, "a.md", memoryTestHash("A"))
		require.NoError(t, err)
		require.Equal(t, memoryTestHash("A"), got.SHA256)
	})
}

func TestMemoryCheckpointRollback(t *testing.T) {
	w, root := newMemoryWatcher(t, map[string]string{"a.md": "A"})
	ctx := t.Context()
	w.mutate = func(context.Context, func() error) error { return os.ErrPermission }
	_, err := w.checkpointOne(ctx, root, "a.md", memoryTestHash("A"))
	require.ErrorIs(t, err, ErrMemoryInaccessible)
	w.mutate = runTestMutation
	before, err := w.checkpointOne(ctx, root, "a.md", memoryTestHash("A"))
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(root.path, "a.md"), []byte("second"), 0600))
	// The timestamp is taken after durable publication and final reopen,
	// immediately before the metadata transaction.
	work, cancel := context.WithCancel(ctx)
	defer cancel()
	w.now = func() time.Time { cancel(); return time.Now() }
	got, err := w.checkpointOne(work, root, "a.md", memoryTestHash("second"))
	require.ErrorIs(t, err, context.Canceled)
	require.Zero(t, got)
	w.now = time.Now
	reopened := openWatcherRoot(t, w)
	cur, err := w.ing.Store.MemoryObservation(ctx, w.MemoryCollectionID(), "a.md")
	require.NoError(t, err)
	require.Equal(t, before.ContentVersionID, cur.ContentVersionID)
	_, count, err := w.ing.Store.ContentVersions(ctx, before.NodeID, 10, 0)
	require.NoError(t, err)
	require.Equal(t, 1, count)
	got, err = w.checkpointOne(ctx, reopened, "a.md", memoryTestHash("second"))
	require.NoError(t, err)
	require.NotEqual(t, before.ContentVersionID, got.ContentVersionID)
}

func TestMemorySwappedAncestor(t *testing.T) {
	w, root := newMemoryWatcher(t, map[string]string{"sub/a.md": "A"})
	dir := filepath.Join(root.path, "sub")
	other := writeTree(t, map[string]string{"a.md": "A"})
	w.mutate = func(_ context.Context, fn func() error) error {
		require.NoError(t, os.Rename(dir, dir+"-old"))
		if err := os.Symlink(other, dir); err != nil {
			t.Skip(err)
		}
		return fn()
	}
	got, err := w.checkpointOne(t.Context(), root, "sub/a.md", memoryTestHash("A"))
	require.Error(t, err)
	require.Zero(t, got)
	_, err = w.ing.Store.MemoryObservation(t.Context(), w.MemoryCollectionID(), "sub/a.md")
	require.ErrorIs(t, err, store.ErrNotFound)
}

func TestMemoryEarlyMountLoss(t *testing.T) {
	w, root := newMemoryWatcher(t, map[string]string{"a.md": "A"})
	ctx := t.Context()
	_, err := w.checkpointOne(ctx, root, "a.md", memoryTestHash("A"))
	require.NoError(t, err)
	require.NoError(t, os.Remove(filepath.Join(root.path, "a.md")))
	require.NoError(t, w.scan(ctx, root))
	retired, err := w.ing.Store.MemorySourceRetired(ctx, "notes", "a.md")
	require.NoError(t, err)
	require.False(t, retired, "one scan cannot retire a majority")
	moved := root.path + "-old"
	w.mutate = func(_ context.Context, fn func() error) error {
		renameWatcherRoot(t, root, moved)
		require.NoError(t, os.Mkdir(root.path, 0700))
		return fn()
	}
	require.Error(t, w.scan(ctx, root))
	retired, err = w.ing.Store.MemorySourceRetired(ctx, "notes", "a.md")
	require.NoError(t, err)
	require.False(t, retired)
	_, err = w.checkpointOne(ctx, root, "a.md", memoryTestHash("A"))
	require.ErrorIs(t, err, ErrMemoryInaccessible)
}

func TestMemoryRetiredPath(t *testing.T) {
	w, root := newMemoryWatcher(t, map[string]string{"a.md": "A"})
	ctx := t.Context()
	before, err := w.checkpointOne(ctx, root, "a.md", memoryTestHash("A"))
	require.NoError(t, err)
	file := filepath.Join(root.path, "a.md")
	require.NoError(t, os.Remove(file))
	_, err = w.checkpointOne(ctx, root, "a.md", memoryTestHash("A"))
	require.ErrorIs(t, err, ErrMemoryMissing)
	retired, err := w.ing.Store.MemorySourceRetired(ctx, "notes", "a.md")
	require.NoError(t, err)
	require.False(t, retired)
	for range 2 {
		require.NoError(t, w.scan(ctx, root))
	}
	require.NoError(t, os.WriteFile(file, []byte("A"), 0600))
	require.NoError(t, w.scan(ctx, root))
	after, err := w.checkpointOne(ctx, root, "a.md", memoryTestHash("A"))
	require.NoError(t, err)
	require.NotEqual(t, before.NodeID, after.NodeID)
	require.NotEqual(t, before.LineageID, after.LineageID)
	require.Equal(t, before.SHA256, after.SHA256)
	n, err := w.ing.Store.NodeByID(ctx, before.NodeID)
	require.NoError(t, err)
	require.Equal(t, before.ContentVersionID, n.CurrentVersionID)
}

func TestMemoryMismatchDoesNotDelayCapture(t *testing.T) {
	w, root := newMemoryWatcher(t, map[string]string{"a.md": "visible"})
	ctx := t.Context()
	due := w.memory.quiet["a.md"]
	at := due.Add(-4 * time.Second)
	w.now = func() time.Time { return at }
	w.mutate = func(context.Context, func() error) error { t.Fatal("mismatch took the mutation gate"); return nil }
	for range 2 {
		_, err := w.checkpointOne(ctx, root, "a.md", memoryTestHash("expected"))
		require.ErrorIs(t, err, ErrMemoryDifferent)
		require.Equal(t, due, w.memory.quiet["a.md"])
		at = at.Add(2 * time.Second)
	}
	exists, err := w.ing.Blobs.Exists(ctx, memoryTestHash("visible"))
	require.NoError(t, err)
	require.False(t, exists)
	w.mutate = runTestMutation
	require.NoError(t, w.retryMemory(ctx, root))
	current, err := w.ing.Store.MemoryObservation(ctx, w.MemoryCollectionID(), "a.md")
	require.NoError(t, err)
	require.Equal(t, memoryTestHash("visible"), current.SHA256)
	_, err = w.checkpointOne(ctx, root, "a.md", memoryTestHash("expected"))
	require.ErrorIs(t, err, ErrMemoryDifferent)
	require.True(t, w.observations["a.md"].processed)
	require.Empty(t, w.memory.quiet)
}

func TestMemoryMissingProbe(t *testing.T) {
	w, root := newMemoryWatcher(t, map[string]string{"a.md": "A"})
	ctx := t.Context()
	require.False(t, w.MemoryCheckpointChanged(ctx, "a.md"), "runner hasn't started")
	w.memory.start()
	defer w.memory.stop()
	request := func(expected string) memoryReply {
		reply := make(chan memoryReply, 1)
		w.serveMemory(ctx, root, memoryRequest{ctx: ctx, ref: "a.md", expected: expected, done: w.memory.done, reply: reply})
		return <-reply
	}
	w.mutate = func(_ context.Context, fn func() error) error {
		require.NoError(t, os.Remove(filepath.Join(root.path, "a.md")))
		return fn()
	}
	require.ErrorIs(t, request(memoryTestHash("A")).err, ErrMemoryMissing)
	require.False(t, request("").changed)
	require.NoError(t, os.WriteFile(filepath.Join(root.path, "a.md"), []byte("A"), 0600))
	require.True(t, request("").changed)
	w.mutate = func(context.Context, func() error) error { return os.ErrNotExist }
	require.ErrorIs(t, request(memoryTestHash("A")).err, os.ErrNotExist, "backing-store errors are not source misses")
}

func TestMemoryPollingRename(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w, root := newMemoryWatcher(t, map[string]string{"a.md": "A"})
		w.newNotifications = func(string, exclusions) (watchNotificationSource, error) { return nil, os.ErrPermission }
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() { done <- w.run(ctx, root, nil) }()
		defer func() { cancel(); require.ErrorIs(t, <-done, context.Canceled) }()
		synctest.Wait()
		require.Equal(t, "polling", w.CaptureMode())
		before, err := w.Checkpoint(ctx, "a.md", memoryTestHash("A"))
		require.NoError(t, err)
		synctest.Wait() // Finish startup reconciliation before the unannounced move.
		require.NoError(t, os.Rename(filepath.Join(root.path, "a.md"), filepath.Join(root.path, "b.md")))
		_, err = w.Checkpoint(ctx, "b.md", memoryTestHash("A"))
		require.ErrorIs(t, err, ErrMemoryUnobserved)
		synctest.Wait()
		after, err := w.Checkpoint(ctx, "b.md", memoryTestHash("A"))
		require.NoError(t, err)
		require.Equal(t, before.NodeID, after.NodeID)
		require.Equal(t, before.LineageID, after.LineageID)
		require.Equal(t, before.ContentVersionID, after.ContentVersionID)
	})
}

func TestMemoryQuietRetryAndHint(t *testing.T) {
	w, root := newMemoryWatcher(t, map[string]string{"a.md": "A"})
	ctx := t.Context()
	at := w.memory.quiet["a.md"].Add(-time.Second)
	w.now = func() time.Time { return at }
	requireScanComplete(t, checkedScan(w.scanWithHints(ctx, root, watchScanHints{Dirty: map[string]struct{}{"a.md": {}}})))
	require.Equal(t, at.Add(5*time.Second), w.memory.quiet["a.md"])
	at = at.Add(5 * time.Second)
	file := filepath.Join(root.path, "a.md")
	require.NoError(t, os.Rename(file, file+".old"))
	if err := os.Symlink(file+".old", file); err != nil {
		t.Skip(err)
	}
	require.NoError(t, w.retryMemory(ctx, root))
	require.True(t, w.memory.next.After(at))
	require.NoError(t, os.Remove(file))
	require.NoError(t, os.Rename(file+".old", file))
	at = w.memory.next
	require.NoError(t, w.retryMemory(ctx, root))
	_, err := w.ing.Store.MemoryObservation(ctx, w.MemoryCollectionID(), "a.md")
	require.ErrorIs(t, err, store.ErrNotFound)
	at = at.Add(5 * time.Second)
	require.NoError(t, w.retryMemory(ctx, root))
	_, err = w.ing.Store.MemoryObservation(ctx, w.MemoryCollectionID(), "a.md")
	require.NoError(t, err)
}

func TestMemoryCheckpointFinishesPendingInventory(t *testing.T) {
	ctx := t.Context()
	w, root := newMemoryWatcher(t, map[string]string{"a.md": "A", "b.md": "B"})
	require.Len(t, w.memory.quiet, 2)
	_, err := w.checkpointOne(ctx, root, "a.md", memoryTestHash("A"))
	require.NoError(t, err)
	require.Empty(t, w.memory.reconcile)
	b, err := w.checkpointOne(ctx, root, "b.md", memoryTestHash("B"))
	require.NoError(t, err)
	require.Empty(t, w.memory.quiet)
	require.True(t, w.memory.next.IsZero())
	require.Len(t, w.memory.reconcile, 1)
	<-w.memory.reconcile
	require.NoError(t, w.scan(ctx, root))
	_, err = w.ing.Store.ResolveMemoryCurrent(ctx, boundScope(t, w), b.LineageID)
	require.NoError(t, err)
	_, err = w.checkpointOne(ctx, root, "b.md", memoryTestHash("B"))
	require.NoError(t, err)
	require.Empty(t, w.memory.reconcile, "a point read alone must not trigger a scan")

	// An OS hint arriving after a checkpoint must not restart settling.
	requireScanComplete(t, checkedScan(w.scanWithHints(ctx, root, watchScanHints{Dirty: map[string]struct{}{"a.md": {}}})))
	require.Empty(t, w.memory.quiet)
}

func TestMemoryStartupFailureStopsWait(t *testing.T) {
	w, root := newMemoryWatcher(t, map[string]string{"a.md": "A"})
	w.config.Source = filepath.Join(root.path, "missing")
	require.Error(t, w.Run(t.Context()))
	require.Equal(t, "stopped", w.CaptureMode())
	_, err := w.Checkpoint(t.Context(), "a.md", memoryTestHash("A"))
	require.ErrorIs(t, err, ErrMemoryStopped)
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
