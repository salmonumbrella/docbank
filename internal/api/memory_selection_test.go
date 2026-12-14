package api

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	"go.kenn.io/docbank/internal/config"
	"go.kenn.io/docbank/internal/ingest"
	"go.kenn.io/docbank/internal/processing"
	"go.kenn.io/docbank/internal/store"
)

func TestMemorySelectionValidation(t *testing.T) {
	t.Parallel()
	const id = "93a12748-f249-4c36-8ce6-4c6631abf242"
	const at = "2026-01-02T03:04:05.000000123Z"
	for _, q := range []MemorySelection{
		{CollectionID: id, Path: "a.md", LineageID: id},
		{CollectionID: id, Path: "a.md"},
		{CollectionID: id, LineageID: id},
		{CollectionID: id, ContentVersionID: id},
		{CollectionID: id, ContentVersionID: id, LineageID: id, ObservedAt: at},
	} {
		require.NoError(t, q.Validate(0))
		require.ErrorIs(t, q.Validate(-1), processing.ErrMemoryInvalid)
		if q.ContentVersionID == "" || q.LineageID == "" {
			require.ErrorIs(t, q.Validate(1), processing.ErrMemoryInvalid)
		} else {
			require.NoError(t, q.Validate(1))
		}
	}
	for _, q := range []MemorySelection{
		{Path: "a.md"}, {CollectionID: id}, {CollectionID: "bad", Path: "a.md"},
		{CollectionID: id, Path: "../a.md"}, {CollectionID: id, Path: "/a.md"},
		{CollectionID: id, Path: "a.md", ContentVersionID: id},
		{CollectionID: id, Path: "a.md", ObservedAt: at},
		{CollectionID: id, LineageID: id, ObservedAt: at},
		{CollectionID: id, ContentVersionID: "bad"},
		{CollectionID: id, ContentVersionID: id, LineageID: "bad"},
		{CollectionID: id, ContentVersionID: id, ObservedAt: "2026-01-02"},
		{CollectionID: id, ContentVersionID: id, ObservedAt: "2026-01-02T03:04:05.1234567891Z"},
	} {
		require.ErrorIs(t, q.Validate(0), processing.ErrMemoryInvalid)
	}
}

func TestMemorySelection(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		deps := vaultServiceDeps(t)
		d := Deps{Store: deps.Store, Blobs: deps.Blobs, VaultRoot: t.TempDir()}
		parent, err := filepath.EvalSymlinks(t.TempDir())
		require.NoError(t, err)
		src := filepath.Join(parent, "notes")
		require.NoError(t, os.Mkdir(src, 0700))
		cfg := config.WatchConfig{Name: "notes", Source: src, Destination: "/notes", Memory: "preview", ScanInterval: config.Duration(15 * time.Minute), MinimumAge: config.Duration(5 * time.Second), Exclude: []string{"excluded.md"}}
		newWatcher := func() *ingest.Watcher {
			w, err := ingest.NewWatcher(&ingest.Ingester{Store: d.Store, Blobs: d.Blobs}, d.VaultRoot, cfg, deps.Mutate, nil)
			require.NoError(t, err)
			return w
		}
		preview, err := newWatcher().PreviewMemory(ctx)
		require.NoError(t, err)
		cfg.Memory = preview.Activation
		w := newWatcher()
		require.NoError(t, w.ActivateMemory(ctx))
		d.Cfg.Watches = []config.WatchConfig{cfg}
		d.MemoryWatches = map[string]*ingest.Watcher{cfg.Name: w}
		done := make(chan error, 1)
		go func() { done <- w.Run(ctx) }()
		defer func() { cancel(); require.ErrorIs(t, <-done, context.Canceled) }()
		synctest.Wait()
		file := filepath.Join(src, "a.md")
		require.NoError(t, os.WriteFile(file, []byte("A"), 0600))
		a, err := w.Checkpoint(ctx, "a.md", fmt.Sprintf("%x", sha256.Sum256([]byte("A"))))
		require.NoError(t, err)
		c, _, err := d.Store.MemoryCollectionByWatch(ctx, cfg.Name)
		require.NoError(t, err)
		d.Store.SetMemoryHealth(c, true)
		byPath := MemorySelection{CollectionID: a.CollectionID, Path: a.Path}
		byLineage := MemorySelection{CollectionID: a.CollectionID, LineageID: a.LineageID}
		version := MemorySelection{CollectionID: a.CollectionID, LineageID: a.LineageID, ContentVersionID: a.ContentVersionID, ObservedAt: a.ObservedAt.Format(time.RFC3339Nano)}
		guarded := byPath
		guarded.LineageID = c.CollectionID
		_, guardErr := resolveMemorySelection(ctx, d, guarded)
		require.ErrorIs(t, guardErr, store.ErrMemoryStale)
		guarded.LineageID = a.LineageID
		for _, q := range []MemorySelection{byPath, byLineage, guarded, version} {
			got, err := resolveMemorySelection(ctx, d, q)
			require.NoError(t, err)
			require.Equal(t, a, got)
		}
		for _, path := range []string{"excluded.md", ".hidden.md", "absent.md"} {
			got, err := resolveMemorySelection(ctx, d, MemorySelection{CollectionID: a.CollectionID, Path: path})
			require.ErrorIs(t, err, store.ErrNotFound)
			require.Zero(t, got)
		}

		// The live cursor still says A. Reading must neither return A nor ingest B.
		require.NoError(t, os.WriteFile(file, []byte("B"), 0600))
		got, err := resolveMemorySelection(ctx, d, byLineage)
		require.ErrorIs(t, err, store.ErrMemoryStale)
		require.Zero(t, got)
		got, err = d.Store.MemoryObservation(ctx, a.CollectionID, a.Path)
		require.NoError(t, err)
		require.Equal(t, a, got)
		require.NoError(t, os.Remove(file))
		d.Store.SetMemoryHealth(c, true)
		got, err = resolveMemorySelection(ctx, d, byPath)
		require.ErrorIs(t, err, store.ErrMemoryMissing)
		require.Zero(t, got)

		// A new inode with matching bytes is not proof of continuity.
		require.NoError(t, os.WriteFile(file, []byte("A"), 0600))
		d.Store.SetMemoryHealth(c, true)
		got, err = resolveMemorySelection(ctx, d, byLineage)
		require.True(t, errors.Is(err, store.ErrMemoryStale) || errors.Is(err, store.ErrNotFound), "%v", err)
		require.Zero(t, got)

		// Losing the root must not be misreported as an authorized point miss.
		require.NoError(t, os.Rename(src, filepath.Join(parent, "offline")))
		d.Store.SetMemoryHealth(c, true)
		got, err = resolveMemorySelection(ctx, d, byPath)
		require.True(t, errors.Is(err, store.ErrNotFound) || errors.Is(err, store.ErrMemoryUnknown), "%v", err)
		require.Zero(t, got)
		d.Store.SetMemoryHealth(c, false)
		got, err = resolveMemorySelection(ctx, d, version)
		require.NoError(t, err)
		require.Equal(t, a, got)
		wrong := version
		wrong.ObservedAt = a.ObservedAt.Add(time.Nanosecond).Format(time.RFC3339Nano)
		got, err = resolveMemorySelection(ctx, d, wrong)
		require.ErrorIs(t, err, store.ErrMemoryUnavailable)
		require.Zero(t, got)
		d.MemoryWatches = nil
		for _, q := range []MemorySelection{byPath, byLineage, version} {
			got, err = resolveMemorySelection(ctx, d, q)
			require.ErrorIs(t, err, store.ErrNotFound)
			require.Zero(t, got)
		}
	})
}
