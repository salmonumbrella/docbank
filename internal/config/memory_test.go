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

func TestMemoryCuratedSettings(t *testing.T) {
	clearServerEnvironment(t)
	root := privateTestConfigDir(t)
	const id = "11111111-1111-4111-8111-111111111111"
	watch := fmt.Sprintf("[[watch]]\nname='notes'\nsource=%q\ndestination='/notes'\nmemory='%s:%s'\nexclude=['ops/private']\n",
		filepath.Join(root, "notes"), id, strings.Repeat("a", 64))
	file := filepath.Join(root, "config.toml")
	require.NoError(t, os.WriteFile(file, []byte(watch), 0o600))
	before, err := Load(root)
	require.NoError(t, err)
	settings := "[memory_okf_profile]\n" + id + " = 'base'\n[memory_curated_paths]\n" + id + " = ['ops/', 'Guide.MD']\n"
	require.NoError(t, os.WriteFile(file, []byte(watch+settings), 0o600))
	cfg, err := Load(root)
	require.NoError(t, err)
	require.NoError(t, cfg.Validate())
	require.Equal(t, before.Watches, cfg.Watches)
	edited, err := PrepareWindowSettings(root, new(filepath.Join(root, "backup")), nil, nil)
	require.NoError(t, err)
	require.NoError(t, PublishWindowSettings(root, edited))
	after, err := Load(root)
	require.NoError(t, err)
	require.NoError(t, after.Validate())
	require.Equal(t, cfg.Watches, after.Watches)
	require.Equal(t, "base", after.EffectiveMemoryOKFProfile(id))
	require.Equal(t, []string{"ops/", "Guide.MD"}, after.MemoryCuratedPaths[id])
	require.False(t, after.MemoryCuratedPath(id, "ops/a.md"))
}

func TestMemoryCuratedPaths(t *testing.T) {
	clearServerEnvironment(t)
	root := privateTestConfigDir(t)
	const a = "11111111-1111-4111-8111-111111111111"
	const b = "22222222-2222-4222-8222-222222222222"
	const settings = "[memory_curated_paths]\n" +
		a + " = ['ops/', 'Guide.MD', 'café notes/一.md']\n" +
		b + " = ['ops-old/']\n" +
		"[memory_okf_profile]\n" + b + " = 'curated'\n"
	require.NoError(t, os.WriteFile(filepath.Join(root, "config.toml"), []byte(settings), 0o600))
	cfg, err := Load(root)
	require.NoError(t, err)
	require.NoError(t, cfg.Validate())
	require.Equal(t, "curated", cfg.EffectiveMemoryOKFProfile(a))
	require.Equal(t, "curated", cfg.EffectiveMemoryOKFProfile(b))
	for _, ref := range []string{"ops/a.md", "ops/Deep/A.md", "Guide.MD", "café notes/一.md"} {
		require.True(t, cfg.MemoryCuratedPath(a, ref), ref)
		require.False(t, cfg.MemoryCuratedPath(b, ref), ref)
	}
	require.True(t, cfg.MemoryCuratedPath(b, "ops-old/a.md"))
	for _, ref := range []string{"ops-old/a.md", "Ops/a.md", "guide.md", "Guide.MD/a.md", "ops/../a.md", "ops//a.md", "ops/a.pdf", "ops/"} {
		require.False(t, cfg.MemoryCuratedPath(a, ref), ref)
	}
}

func TestMemoryCuratedInvalidSettings(t *testing.T) {
	clearServerEnvironment(t)
	root := privateTestConfigDir(t)
	const id = "11111111-1111-4111-8111-111111111111"
	check := func(table, key, value string) {
		t.Helper()
		body := fmt.Sprintf("[%s]\n%q = %s\n", table, key, value)
		require.NoError(t, os.WriteFile(filepath.Join(root, "config.toml"), []byte(body), 0o600))
		cfg, err := Load(root)
		if err == nil {
			err = cfg.Validate()
		}
		require.ErrorContains(t, err, table, body)
	}
	for _, selector := range []string{"", "/", "./", "../ops", "../ops/", "/ops/a.md", "ops/./a.md", "ops/../a.md", "ops//", "ops//a.md", "ops/a.txt", "ops", "C:/ops/", `ops\a.md`} {
		check("memory_curated_paths", id, fmt.Sprintf("[%q]", selector))
	}
	for _, profile := range []string{"", "Base", "base ", "custom"} {
		check("memory_okf_profile", id, fmt.Sprintf("%q", profile))
	}
	check("memory_okf_profile", "notes", "'base'")
	check("memory_curated_paths", "", "['ops/']")
}
