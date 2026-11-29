//go:build !windows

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

func TestWatchedSourceAcceptanceBackslashFilename(t *testing.T) {
	ing := newTestIngester(t)
	source := writeTree(t, map[string]string{`notes\draft.md`: "synthetic"})
	watcher, err := NewWatcher(ing, t.TempDir(), config.WatchConfig{Name: "notes", Source: source, Destination: "/archive", CaptureOnChange: true, ScanInterval: config.Duration(time.Second)}, runTestMutation, slog.New(slog.DiscardHandler))
	require.NoError(t, err)
	root := openWatcherRoot(t, watcher)
	require.NoError(t, watcher.scan(t.Context(), root))
	hash := sha256.Sum256([]byte("synthetic"))
	result, err := ing.Store.WatchedSourceAcceptance(t.Context(), "notes", `notes\draft.md`, hex.EncodeToString(hash[:]))
	require.NoError(t, err)
	require.NotEmpty(t, result.VersionID)
}
