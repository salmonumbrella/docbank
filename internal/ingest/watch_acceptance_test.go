package ingest

import (
	"crypto/sha256"
	"encoding/hex"
	"log/slog"
	"runtime"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.kenn.io/docbank/internal/config"
)

func TestWatchedSourceAcceptanceAfterWatchScan(t *testing.T) {
	for _, tc := range []struct {
		name, ref string
		unixOnly  bool
	}{
		{"nested", "notes/today.md", false}, {"backslash", `notes\draft.md`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.unixOnly && runtime.GOOS == "windows" {
				t.Skip("backslash is a path separator on Windows")
			}
			ing := newTestIngester(t)
			body := "synthetic note\n"
			source := writeTree(t, map[string]string{tc.ref: body})
			watcher, err := NewWatcher(ing, t.TempDir(), config.WatchConfig{Name: "notes", Source: source, Destination: "/archive", CaptureOnChange: true, ScanInterval: config.Duration(time.Second)}, runTestMutation, slog.New(slog.DiscardHandler))
			require.NoError(t, err)
			root := openWatcherRoot(t, watcher)
			require.NoError(t, watcher.scan(t.Context(), root))
			hash := sha256.Sum256([]byte(body))
			got, err := ing.Store.WatchedSourceAcceptance(t.Context(), "notes", tc.ref, hex.EncodeToString(hash[:]))
			require.NoError(t, err)
			require.True(t, got.Recorded)
			require.NotEmpty(t, got.VersionID)
		})
	}
}
