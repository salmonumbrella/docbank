package api_test

import (
	"context"
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	"go.kenn.io/docbank/internal/api"
	"go.kenn.io/docbank/internal/config"
	"go.kenn.io/docbank/internal/ingest"
	"go.kenn.io/docbank/internal/store"
)

const memoryWaitEndpoint = "/api/v1/memory/watches/notes/wait"
const testMemoryCollectionID = "11111111-1111-4111-8111-111111111111"

func TestWaitWatchedSourceRejectsInvalidInput(t *testing.T) {
	t.Parallel()
	ts, _ := newTestServer(t, nil)
	for _, tc := range []struct {
		key   string
		value any
	}{
		{"path", "../x.md"}, {"path", "a//x.md"}, {"path", "a\\b.md"}, {"path", "C:/draft.md"},
		{"sha256", "bad"}, {"timeout_seconds", 51}, {"timeout_seconds", -1}, {"timeout_seconds", 1.5}, {"node_id", 4},
	} {
		body := map[string]any{"path": "draft.md", "sha256": testHash("abc"), "collection_id": testMemoryCollectionID}
		body[tc.key] = tc.value
		resp, text := do(t, ts, http.MethodPost, memoryWaitEndpoint, nil, body)
		require.Equal(t, 422, resp.StatusCode, text)
	}
}

const memoryPreviewEndpoint = "/api/v1/memory/watches/notes/preview"

func memoryHTTPWatcher(t *testing.T, d *api.Deps, activate bool) *ingest.Watcher {
	t.Helper()
	src, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(src, "empty.md"), nil, 0600))
	require.NoError(t, os.WriteFile(filepath.Join(src, "private.md"), []byte("denied"), 0600))
	cfg := config.WatchConfig{Name: "notes", Memory: "preview", Source: src, Destination: "/notes", ScanInterval: config.Duration(15 * time.Minute), MinimumAge: config.Duration(5 * time.Second), Exclude: []string{"private.md"}}
	d.Gate = api.NewOperationGate()
	makeWatcher := func() *ingest.Watcher {
		w, err := ingest.NewWatcher(&ingest.Ingester{Store: d.Store, Blobs: d.Blobs}, d.VaultRoot, cfg, d.Gate.MutateContext, nil)
		require.NoError(t, err)
		return w
	}
	w := makeWatcher()
	if activate {
		preview, err := w.PreviewMemory(t.Context())
		require.NoError(t, err)
		cfg.Memory = preview.Activation
		w = makeWatcher()
		require.NoError(t, w.ActivateMemory(t.Context()))
	}
	d.Cfg.Watches = []config.WatchConfig{cfg}
	d.MemoryWatches = map[string]*ingest.Watcher{"notes": w}
	return w
}

func TestMemoryWatchPreviewRequiresLocalPeer(t *testing.T) {
	t.Parallel()
	ts, s := newTestServer(t, func(d *api.Deps) { memoryHTTPWatcher(t, d, false) })
	resp, body := get(t, ts, memoryPreviewEndpoint, nil)
	require.Equal(t, http.StatusOK, resp.StatusCode, body)
	require.Equal(t, "no-store", resp.Header.Get("Cache-Control"))
	var got api.MemoryWatchPreview
	require.NoError(t, json.Unmarshal([]byte(body), &got))
	require.Equal(t, []string{"empty.md"}, got.Included)
	require.Equal(t, []string{"private.md"}, got.Excluded)
	require.NotEmpty(t, got.Activation)
	require.Equal(t, "enroll", got.Action)
	require.Equal(t, "/notes", got.Destination)
	require.NotEmpty(t, got.CollectionID)
	require.Contains(t, got.Activation, got.CollectionID+":")
	_, _, err := s.MemoryCollectionByWatch(t.Context(), "notes")
	require.ErrorIs(t, err, store.ErrNotFound)
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, ts.URL+memoryPreviewEndpoint, nil)
	req.RemoteAddr = "192.0.2.45:12345"
	req.Header.Set("X-Api-Key", testAPIKey)
	out := httptest.NewRecorder()
	s.Server.Handler().ServeHTTP(out, req)
	require.Equal(t, http.StatusForbidden, out.Code, out.Body.String())
	require.NotContains(t, out.Body.String(), "activation")
}

func TestWaitWatchedSourceScope(t *testing.T) {
	t.Parallel()
	var w *ingest.Watcher
	ts, s := newTestServer(t, func(d *api.Deps) { w = memoryHTTPWatcher(t, d, true) })
	id := w.MemoryCollectionID()
	foreign, _ := newTestServer(t, func(d *api.Deps) {
		d.Cfg.Watches = []config.WatchConfig{{Name: "notes", Memory: id + ":" + testHash("foreign")}}
		d.MemoryWatches = map[string]*ingest.Watcher{"notes": w}
	})
	for _, tc := range []struct {
		srv              *httptest.Server
		collection, path string
		status           int
	}{
		{ts, id, "private.md", 404}, {ts, id, ".hidden.md", 404}, {ts, id, "image.png", 404},
		{ts, testMemoryCollectionID, "empty.md", 404}, {foreign, id, "empty.md", 404}, {ts, id, "empty.md", 200},
	} {
		q := api.WatchedSourceWaitRequest{CollectionID: tc.collection, Path: tc.path, SHA256: testHash(""), TimeoutSeconds: new(int64(0))}
		resp, text := do(t, tc.srv, http.MethodPost, memoryWaitEndpoint, nil, q)
		require.Equal(t, tc.status, resp.StatusCode, text)
		require.NotContains(t, text, "node_id")
		require.NotContains(t, text, "observed_sha256")
		if tc.status == 200 {
			require.Contains(t, text, "unobserved")
		} else {
			require.Contains(t, text, "memory_watch_unavailable")
		}
	}
	_, err := s.MemoryObservation(t.Context(), id, "empty.md")
	require.ErrorIs(t, err, store.ErrNotFound)
	resp, _ := get(t, ts, memoryPreviewEndpoint, nil)
	require.Equal(t, http.StatusNotFound, resp.StatusCode)
}

func TestWaitWatchedSourceUsesRunner(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var w *ingest.Watcher
		ts, s := newBubbleTestServer(t, func(d *api.Deps) { w = memoryHTTPWatcher(t, d, true) })
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() { done <- w.Run(ctx) }()
		defer func() { cancel(); require.ErrorIs(t, <-done, context.Canceled) }()
		synctest.Wait()
		resp, body := get(t, ts, "/api/v1/watches", nil)
		require.Equal(t, 200, resp.StatusCode, body)
		require.Contains(t, body, `"capture_mode":"polling"`)
		require.Contains(t, body, w.MemoryCollectionID())
		q := api.WatchedSourceWaitRequest{CollectionID: w.MemoryCollectionID(), Path: "empty.md", SHA256: testHash("different"), TimeoutSeconds: new(int64(0))}
		resp, body = do(t, ts, http.MethodPost, memoryWaitEndpoint, nil, q)
		require.Equal(t, 200, resp.StatusCode, body)
		require.Contains(t, body, `"outcome":"source_changed"`)
		require.Contains(t, body, `"observed_size":0`)
		require.NotContains(t, body, "content_version_id")
		q.SHA256 = testHash("")
		resp, body = do(t, ts, http.MethodPost, memoryWaitEndpoint, nil, q)
		require.Equal(t, 200, resp.StatusCode, body)
		var r api.WatchedSourceWait
		require.NoError(t, json.Unmarshal([]byte(body), &r))
		require.Equal(t, "accepted", r.Outcome, body)
		require.Equal(t, s.VaultID(), r.VaultID)
		require.Equal(t, q.CollectionID, r.CollectionID)
		require.Equal(t, q.SHA256, r.SHA256)
		require.Equal(t, int64(0), *r.Size)
		require.True(t, *r.IsCurrent)
		require.NotEmpty(t, r.Indexing.Lexical)
		observed, err := s.MemoryObservation(t.Context(), q.CollectionID, q.Path)
		require.NoError(t, err)
		require.Equal(t, observed.ContentVersionID, r.ContentVersionID)
		require.Equal(t, observed.LineageID, r.LineageID)
		require.Equal(t, observed.ObservedAt.UTC().Format(time.RFC3339Nano), r.ObservedAt)
	})
}

func TestSuspendedMemoryWatchCanOnlyPreview(t *testing.T) {
	t.Parallel()
	var id string
	ts, _ := newTestServer(t, func(d *api.Deps) {
		id = memoryHTTPWatcher(t, d, true).MemoryCollectionID()
		cfg := &d.Cfg.Watches[0]
		cfg.Memory = id + ":" + testHash("stale activation")
		w, err := ingest.NewWatcher(&ingest.Ingester{Store: d.Store, Blobs: d.Blobs}, d.VaultRoot, *cfg, d.Gate.MutateContext, nil)
		require.NoError(t, err)
		require.ErrorIs(t, w.ActivateMemory(t.Context()), store.ErrMemoryBinding)
		require.True(t, w.MemorySuspended())
		d.MemoryWatches["notes"] = w
	})
	resp, body := get(t, ts, "/api/v1/watches", nil)
	require.Equal(t, http.StatusOK, resp.StatusCode, body)
	require.Contains(t, body, `"capture_mode":"suspended"`)
	require.NotContains(t, body, id)
	resp, body = get(t, ts, "/api/v1/memory/collections/"+id+"/holds", nil)
	require.Equal(t, http.StatusNotFound, resp.StatusCode, body)
	require.NotContains(t, body, "items")
	resp, body = do(t, ts, http.MethodPost, memoryWaitEndpoint, nil, api.WatchedSourceWaitRequest{CollectionID: id, Path: "empty.md", SHA256: testHash(""), TimeoutSeconds: new(int64(0))})
	require.Equal(t, http.StatusNotFound, resp.StatusCode, body)
	require.NotContains(t, body, "node_id")
	resp, body = get(t, ts, memoryPreviewEndpoint, nil)
	require.Equal(t, http.StatusOK, resp.StatusCode, body)
	var p api.MemoryWatchPreview
	require.NoError(t, json.Unmarshal([]byte(body), &p))
	require.Equal(t, "resume", p.Action)
	require.Equal(t, id, p.CollectionID)
	require.Equal(t, "/notes", p.Destination)
}

func TestSettingsRejectsReservedMemoryWatch(t *testing.T) {
	t.Parallel()
	ts, live := newTestServer(t, func(d *api.Deps) {
		memoryHTTPWatcher(t, d, true)
		d.Cfg.Watches = nil
		d.MemoryWatches = nil
	})
	headers := map[string]string{"X-Api-Key": "", api.WebSessionHeader: issueWebSession(t, ts)}
	watch := map[string]any{"name": "notes", "source": t.TempDir(), "destination": "/Inbox", "tags": []string{}, "exclude": []string{}, "exclude_patterns": []string{}, "default_excludes": true}
	res, body := do(t, ts, http.MethodPost, "/api/v1/settings/watches", headers, watch)
	require.Equal(t, http.StatusUnprocessableEntity, res.StatusCode, body)
	require.Contains(t, body, "reserved")
	require.NoFileExists(t, filepath.Join(filepath.Dir(live.DBPath), "config.toml"))
}

func TestWaitWatchedSourceStoppedReturnsRetryableError(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var w *ingest.Watcher
		ts, _ := newBubbleTestServer(t, func(d *api.Deps) { w = memoryHTTPWatcher(t, d, true) })
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() { done <- w.Run(ctx) }()
		synctest.Wait()
		cancel()
		require.ErrorIs(t, <-done, context.Canceled)
		q := api.WatchedSourceWaitRequest{CollectionID: w.MemoryCollectionID(), Path: "empty.md", SHA256: testHash(""), TimeoutSeconds: new(int64(0))}
		resp, body := do(t, ts, http.MethodPost, memoryWaitEndpoint, nil, q)
		require.Equal(t, http.StatusServiceUnavailable, resp.StatusCode, body)
		require.Contains(t, body, "memory_watch_stopped")
		require.NotContains(t, body, "node_id")
	})
}
