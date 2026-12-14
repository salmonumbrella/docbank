package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestMemoryDefaults(t *testing.T) {
	root := t.TempDir()
	c := Config{Watches: []WatchConfig{
		{Name: "notes", Source: filepath.Join(root, "notes"), Destination: "/notes", Memory: "preview"},
		{Name: "ordinary", Source: filepath.Join(root, "ordinary"), Destination: "/ordinary"},
	}}
	require.NoError(t, resolveWatches(&c))
	w := c.Watches[0]
	require.True(t, w.CaptureOnChange)
	require.Equal(t, 15*time.Minute, w.ScanInterval.Std())
	require.Equal(t, 5*time.Second, w.MinimumAge.Std())
	require.Equal(t, 5*time.Second, w.SettleTime.Std())
	require.False(t, c.Watches[1].CaptureOnChange)
	require.Equal(t, 5*time.Second, c.Watches[1].ScanInterval.Std())
	require.Zero(t, c.Watches[1].MinimumAge.Std())
	token := "93a12748-f249-4c36-8ce6-4c6631abf242:" + strings.Repeat("a", 64)
	for _, v := range []string{"active", "preview ", strings.ToUpper(token), token + "0", strings.Replace(token, "4c36", "1c36", 1)} {
		w.Memory = v
		require.Error(t, validateWatch(w), v)
	}
	w.Memory = token
	require.NoError(t, validateWatch(w))
	w.DefaultExcludes = new(false)
	require.Error(t, validateWatch(w))
}

func TestMemorySettingsGuard(t *testing.T) {
	root := t.TempDir()
	data := fmt.Sprintf("[[watch]]\nname='notes'\nsource=%q\ndestination='/notes'\nmemory='preview'\n", filepath.Join(root, "notes"))
	require.NoError(t, os.WriteFile(filepath.Join(root, "config.toml"), []byte(data), 0600))
	for _, action := range []string{"remove", "update"} {
		_, _, err := PrepareWatchSettings(root, action, "notes", WatchSettings{})
		require.ErrorContains(t, err, "Memory")
	}
}
