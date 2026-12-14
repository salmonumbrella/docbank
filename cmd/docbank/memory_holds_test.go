package main

import (
	"crypto/sha256"
	"encoding/json/v2"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.kenn.io/docbank/internal/api"
	"go.kenn.io/docbank/internal/daemonconn"
	"go.kenn.io/docbank/internal/store"
)

func TestMemoryHoldsCLIRejectsInvalidReceipt(t *testing.T) {
	setupFakeDaemon(t, func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("invalid receipt reached daemon at %s", r.URL.Path)
		http.Error(w, "unexpected request", http.StatusBadRequest)
	})
	receipt := filepath.Join(t.TempDir(), "receipt.json")
	mismatched := fmt.Sprintf(`{"outcome":"accepted","expected_sha256":"%s","sha256":"%s"}`,
		strings.Repeat("a", 64), strings.Repeat("b", 64))
	for _, tc := range []struct{ name, input, want string }{
		{"not accepted", `{"outcome":"source_changed"}`, "accepted"},
		{"wrong digest", mismatched, "sha256"},
		{"extra value", `{"outcome":"accepted"} {}`, "JSON"},
		{"duplicate field", `{"outcome":"timeout","outcome":"accepted"}`, "JSON"},
		{"owner supplied", `{"outcome":"accepted","owner":"other"}`, "JSON"},
		{"over limit", `{}` + strings.Repeat(" ", 64<<10), "64 KiB"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.NoError(t, os.WriteFile(receipt, []byte(tc.input), 0o600))
			out, err := runCLI(t, "memory", "holds", "create", "--receipt", receipt,
				"--key", "drill-01", "--reason", "restore-drill", "--json")
			require.ErrorContains(t, err, tc.want)
			require.Equal(t, exitUsage, commandExitCode(err, true))
			require.Empty(t, out)
		})
	}
}

func TestMemoryHoldsCLIRejectsForeignVault(t *testing.T) {
	setupVaultHome(t)
	// An empty historical version is valid. Neither size zero nor is_current
	// false should mask the mismatch with the daemon's vault.
	hash := fmt.Sprintf("%x", sha256.Sum256(nil))
	wait := api.WatchedSourceWait{
		Outcome: "accepted", Watch: "notes", Path: "restore.md", ExpectedSHA256: hash,
		CollectionID:     "93a12748-f249-4c36-8ce6-4c6631abf242",
		VaultID:          "00000000-0000-4000-8000-000000000002",
		LineageID:        "00000000-0000-4000-8000-000000000003",
		ContentVersionID: "00000000-0000-4000-8000-000000000004",
		SHA256:           hash, NodeID: 3, Size: new(int64(0)), ObservedAt: "2026-12-14T01:02:03.000000123Z",
		IsCurrent: new(false), Indexing: &api.WatchedSourceIndexing{Lexical: "not_current"},
	}
	data, err := json.Marshal(struct {
		api.WatchedSourceWait

		Schema string `json:"$schema"`
	}{wait, "/schemas/WatchedSourceWait.json"})
	require.NoError(t, err)
	path := filepath.Join(t.TempDir(), "receipt.json")
	require.NoError(t, os.WriteFile(path, data, 0o600))
	out, err := runCLI(t, "memory", "holds", "create", "--receipt", path,
		"--key", "drill-01", "--reason", "restore proof", "--json")
	require.ErrorContains(t, err, "selected vault")
	require.Empty(t, out)
}

func TestMemoryHoldsCLIUnsupportedDaemon(t *testing.T) {
	setupFakeDaemon(t, http.NotFound)
	out, err := runCLI(t, "memory", "holds", "list", "--collection", "93a12748-f249-4c36-8ce6-4c6631abf242", "--json")
	require.ErrorContains(t, err, "does not support Memory holds")
	require.NotErrorIs(t, err, store.ErrNotFound)
	require.Empty(t, out)
}

func TestMemoryHoldsCLIRejectsInvalidFlags(t *testing.T) {
	setupFakeDaemon(t, func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("invalid flags reached daemon at %s", r.URL.Path)
		http.Error(w, "unexpected request", http.StatusBadRequest)
	})
	const collection = "93a12748-f249-4c36-8ce6-4c6631abf242"
	for _, args := range [][]string{
		{"create", "--receipt", filepath.Join(t.TempDir(), "receipt.json"), "--key", "drill-01"},
		{"list", "--collection", "notes"},
		{"list", "--collection", collection, "--after", "invalid"},
		{"list", "--collection", collection, "--limit", "0"},
		{"list", "--collection", collection, "--limit", "251"},
		{"release", "invalid", "--collection", collection},
	} {
		out, err := runCLI(t, append([]string{"memory", "holds"}, args...)...)
		require.Equal(t, exitUsage, commandExitCode(err, true), "%v: %v", args, err)
		require.Empty(t, out)
	}
}

func setupMemoryHoldWatch(t *testing.T) (checkpoint func(string) string, detach func()) {
	t.Helper()
	// Start with a preview so the receipt comes from a real, enrolled watcher.
	home := daemonMCPEnvironment(t)
	t.Setenv("HOME", t.TempDir())
	source, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	file := filepath.Join(source, "restore.md")
	configure := func(memory string) {
		t.Helper()
		config := fmt.Sprintf("[[watch]]\nname = \"notes\"\nsource = %q\ndestination = \"/notes\"\nscan_interval = \"2s\"\nmemory = %q\n", filepath.ToSlash(source), memory)
		require.NoError(t, os.WriteFile(filepath.Join(home, "config.toml"), []byte(config), 0o600))
	}
	configure("preview")
	stop := startServe(t)
	out, err := runCLI(t, "watch", "preview", "notes", "--json")
	require.NoError(t, err)
	var preview struct {
		Activation string `json:"activation"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &preview))
	require.NotEmpty(t, preview.Activation)
	stop()
	configure(preview.Activation)
	stopActive := startServe(t)
	detach = func() {
		t.Helper()
		stopActive()
		require.NoError(t, os.Remove(filepath.Join(home, "config.toml")))
		startTestDaemon(t, home)
	}
	checkpoint = func(content string) string {
		t.Helper()
		require.NoError(t, os.WriteFile(file, []byte(content), 0o600))
		hash := fmt.Sprintf("%x", sha256.Sum256([]byte(content)))
		out, err := runCLI(t, "watch", "wait", "notes", "restore.md", "--sha256", hash, "--json")
		require.NoError(t, err)
		return out
	}
	return checkpoint, detach
}

func TestMemoryHoldsCLIArchiveAdmin(t *testing.T) {
	checkpoint, detach := setupMemoryHoldWatch(t)
	receipt := filepath.Join(t.TempDir(), "receipt.json")
	require.NoError(t, os.WriteFile(receipt, []byte(checkpoint("archive evidence")), 0o600))
	create := []string{"memory", "holds", "create", "--receipt", receipt, "--key", "archive-01", "--reason", "restore proof", "--json"}
	out, err := runCLI(t, append(create, "--archive-admin")...)
	require.ErrorContains(t, err, "unknown flag")
	require.Empty(t, out)
	out, err = runCLI(t, create...)
	require.NoError(t, err)
	var h store.MemoryHold
	require.NoError(t, json.Unmarshal([]byte(out), &h))
	detach()

	list := []string{"memory", "holds", "list", "--collection", h.Observation.CollectionID, "--limit", "1", "--json"}
	release := []string{"memory", "holds", "release", h.ID, "--collection", h.Observation.CollectionID, "--json"}
	for _, args := range [][]string{list, release} {
		out, err := runCLI(t, args...)
		require.ErrorIs(t, err, store.ErrNotFound)
		require.Empty(t, out)
	}
	out, err = runCLI(t, append(list, "--archive-admin")...)
	require.NoError(t, err)
	var page api.MemoryHoldPage
	require.NoError(t, json.Unmarshal([]byte(out), &page))
	require.Equal(t, []store.MemoryHold{h}, page.Items)
	require.Equal(t, h.ID, page.NextAfter)
	out, err = runCLI(t, append(release, "--archive-admin")...)
	require.NoError(t, err)
	var released store.MemoryHold
	require.NoError(t, json.Unmarshal([]byte(out), &released))
	require.Equal(t, h.ID, released.ID)
	require.NotNil(t, released.ReleasedAt)
}

func TestMemoryHoldsCLI(t *testing.T) {
	checkpoint, _ := setupMemoryHoldWatch(t)
	const first = "Restore A\r\n"
	raw := checkpoint(first)
	var a store.MemoryObservation
	require.NoError(t, json.Unmarshal([]byte(raw), &a))
	require.NotEmpty(t, a.ContentVersionID)
	receipt := filepath.Join(t.TempDir(), "receipt.json")
	require.NoError(t, os.WriteFile(receipt, []byte(raw), 0o600))
	create := func(key string) (string, error) {
		t.Helper()
		return runCLI(t, "memory", "holds", "create", "--receipt", receipt,
			"--key", key, "--reason", "restore proof", "--json")
	}
	key := "kata:01ARZ3NDEKTSV4RRFFQ69G5FAV:" + a.ContentVersionID
	_, err := create(key) // Lose the first response.
	require.NoError(t, err)
	var b store.MemoryObservation
	require.NoError(t, json.Unmarshal([]byte(checkpoint("Restore B\r\n")), &b))
	require.NotEmpty(t, b.ContentVersionID)
	require.Equal(t, a.NodeID, b.NodeID)
	require.NotEqual(t, a.ContentVersionID, b.ContentVersionID)

	out, err := create(key)
	require.NoError(t, err)
	var h store.MemoryHold
	require.NoError(t, json.Unmarshal([]byte(out), &h))
	require.Equal(t, a, h.Observation)
	require.Nil(t, h.ReleasedAt)
	require.NotContains(t, out, "released_at")
	require.Equal(t, key, h.Key)
	require.Equal(t, "restore proof", h.Reason)
	require.Equal(t, "vault-operator", h.Owner)
	list := func(flags ...string) api.MemoryHoldPage {
		t.Helper()
		args := []string{"memory", "holds", "list", "--collection", a.CollectionID, "--json"}
		out, err := runCLI(t, append(args, flags...)...)
		require.NoError(t, err)
		var page api.MemoryHoldPage
		require.NoError(t, json.Unmarshal([]byte(out), &page))
		return page
	}
	require.Equal(t, []store.MemoryHold{h}, list().Items)
	out, err = create(strings.Repeat("k", 129))
	require.Equal(t, exitUsage, commandExitCode(err, true))
	require.Empty(t, out)
	out, err = create(strings.Repeat("k", 128))
	require.NoError(t, err)
	var other store.MemoryHold
	require.NoError(t, json.Unmarshal([]byte(out), &other))
	require.NotEqual(t, h.ID, other.ID)
	page := list("--limit", "1")
	require.Len(t, page.Items, 1)
	require.Equal(t, page.Items[0].ID, page.NextAfter)
	next := list("--after", page.NextAfter)
	require.Empty(t, next.NextAfter)
	require.ElementsMatch(t, []store.MemoryHold{h, other}, append(page.Items, next.Items...))

	release := func(id string) store.MemoryHold {
		t.Helper()
		out, err := runCLI(t, "memory", "holds", "release", id, "--collection", a.CollectionID, "--json")
		require.NoError(t, err)
		var released store.MemoryHold
		require.NoError(t, json.Unmarshal([]byte(out), &released))
		require.Equal(t, id, released.ID)
		require.NotNil(t, released.ReleasedAt)
		return released
	}
	prune := func() {
		t.Helper()
		_, err := runCLI(t, "document", "versions", "prune", formatNodeSelector(a.NodeID), "--all-prior", "--run")
		require.NoError(t, err)
		_, err = runCLI(t, "vault", "gc", "--run")
		require.NoError(t, err)
	}
	cat := func() (string, error) {
		return runCLI(t, "document", "versions", "cat", a.ContentVersionID)
	}
	released := release(h.ID)
	out, err = create(key)
	require.ErrorIs(t, err, daemonconn.ErrMemoryHoldReleased)
	require.Equal(t, exitStale, commandExitCode(err, true))
	var replay store.MemoryHold
	require.NoError(t, json.Unmarshal([]byte(out), &replay))
	require.Equal(t, released, replay)
	require.Contains(t, list().Items, other)
	out, err = runCLI(t, "memory", "holds", "list", "--collection", a.CollectionID)
	require.NoError(t, err)
	assert.Contains(t, out, h.ID+" released")
	assert.Contains(t, out, other.ID+" active")
	assert.Contains(t, out, a.ContentVersionID)
	prune()
	out, err = cat()
	require.NoError(t, err)
	assert.Equal(t, first, out)
	release(other.ID)
	out, err = cat()
	require.NoError(t, err)
	assert.Equal(t, first, out)
	prune()
	_, err = cat()
	require.ErrorIs(t, err, store.ErrNotFound)
}
