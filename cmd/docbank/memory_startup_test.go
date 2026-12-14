package main

import (
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"go.kenn.io/docbank/internal/api"
	"go.kenn.io/docbank/internal/blob"
	"go.kenn.io/docbank/internal/config"
	"go.kenn.io/docbank/internal/ingest"
	"go.kenn.io/docbank/internal/store"
)

func TestMemoryStartupPreviewIsolation(t *testing.T) {
	base := t.TempDir()
	preview := config.WatchConfig{Name: "notes", Source: filepath.Join(base, "notes"), Profile: "inert", Memory: "preview"}
	active := config.WatchConfig{Name: "live", Source: filepath.Join(base, "live"), Profile: "live"}
	cfg := config.Config{Watches: []config.WatchConfig{preview, active}, Backup: config.BackupConfig{Repo: filepath.Join(base, "backup")}, StoreBindings: map[string]config.StoreBindingConfig{
		"local": {Kind: "filesystem", Path: filepath.Join(base, "local")},
	}}
	require.Equal(t, []string{"live"}, watchProfileNames(cfg.Watches))
	require.ElementsMatch(t, []string{active.Source, cfg.Backup.Repo, cfg.StoreBindings["local"].Path}, memoryProtectedPaths(cfg, preview.Name))
	require.Len(t, cfg.Watches, 2)
}

func TestMemoryStartupSuspendsOnlyFailedWatch(t *testing.T) {
	ctx := t.Context()
	vault := t.TempDir()
	s, err := store.Open(ctx, filepath.Join(vault, "test.db"))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, s.Close()) })
	blobs, err := blob.New(store.NewPackCatalog(s), filepath.Join(vault, "blobs"))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, blobs.Close()) })
	parent, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	missing := config.WatchConfig{Name: "notes", Source: filepath.Join(parent, "missing"), Destination: "/notes", Profile: "suspended", Memory: "11111111-1111-4111-8111-111111111111:" + strings.Repeat("a", 64)}
	preview := config.WatchConfig{Name: "draft", Source: filepath.Join(parent, "draft"), Destination: "/draft", Profile: "preview", Memory: "preview"}
	live := config.WatchConfig{Name: "ordinary", Source: filepath.Join(parent, "ordinary"), Destination: "/inbox", Profile: "active"}
	cfg := config.Config{Watches: []config.WatchConfig{missing, preview, live}}
	watches, err := prepareDaemonWatches(ctx, cfg, &ingest.Ingester{Store: s, Blobs: blobs}, vault, api.NewOperationGate(), slog.New(slog.DiscardHandler))
	require.NoError(t, err)
	require.Equal(t, []config.WatchConfig{live}, watches.running)
	require.Equal(t, []string{"active"}, watchProfileNames(watches.running))
	require.Len(t, watches.runners, 1)
	require.Contains(t, watches.runners, live.Name)
	require.Len(t, watches.memory, 2)
	handle := watches.memory["notes"]
	require.True(t, handle.MemorySuspended())
	require.False(t, watches.memory["draft"].MemorySuspended())
	require.Nil(t, handle.AfterImport)
	require.NoError(t, os.Mkdir(missing.Source, 0700))
	result, err := handle.PreviewMemory(ctx)
	require.NoError(t, err)
	require.Equal(t, "enroll", result.Action)
	require.NotEqual(t, handle.MemoryCollectionID(), result.CollectionID)
	require.NotEmpty(t, result.Activation)
	require.True(t, handle.MemorySuspended())
	_, _, err = s.MemoryCollectionByWatch(ctx, missing.Name)
	require.ErrorIs(t, err, store.ErrNotFound)

	// Only a confirmed restart admits the repaired watch and its profile.
	cfg.Watches[0].Memory = result.Activation
	restarted, err := prepareDaemonWatches(ctx, cfg, &ingest.Ingester{Store: s, Blobs: blobs}, vault, api.NewOperationGate(), slog.New(slog.DiscardHandler))
	require.NoError(t, err)
	require.False(t, restarted.memory[missing.Name].MemorySuspended())
	require.Same(t, restarted.memory[missing.Name], restarted.runners[missing.Name])
	require.Equal(t, []string{"active", "suspended"}, watchProfileNames(restarted.running))
}
