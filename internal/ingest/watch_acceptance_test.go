package ingest

import (
	"crypto/sha256"
	"encoding/hex"
	"log/slog"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.kenn.io/docbank/internal/config"
)

func TestWatchedSourceAcceptanceAfterWatchScan(t *testing.T) {
	ing := newTestIngester(t)
	body := "synthetic note\n"
	source := writeTree(t, map[string]string{"notes/today.md": body})
	watcher, err := NewWatcher(ing, t.TempDir(), config.WatchConfig{Name: "notes", Source: source, Destination: "/archive", CaptureOnChange: true, ScanInterval: config.Duration(time.Second)}, runTestMutation, slog.New(slog.DiscardHandler))
	require.NoError(t, err)
	root := openWatcherRoot(t, watcher)
	require.NoError(t, watcher.scan(t.Context(), root))
	hash := sha256.Sum256([]byte(body))
	got, err := ing.Store.WatchedSourceAcceptance(t.Context(), "notes", "notes/today.md", hex.EncodeToString(hash[:]))
	require.NoError(t, err)
	require.True(t, got.Recorded)
	require.NotEmpty(t, got.VersionID)
	require.Equal(t, int64(len(body)), got.VersionSize)
	node, err := ing.Store.NodeByPath(t.Context(), "/archive/notes/today.md")
	require.NoError(t, err)
	require.Equal(t, node.ID, got.NodeID)
	require.Equal(t, node.CurrentVersionID, got.VersionID)
}
