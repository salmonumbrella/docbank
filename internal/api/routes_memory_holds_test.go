package api_test

import (
	"bytes"
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"go.kenn.io/docbank/internal/api"
	"go.kenn.io/docbank/internal/config"
	"go.kenn.io/docbank/internal/ingest"
	"go.kenn.io/docbank/internal/store"
)

const memoryHoldURL = "/api/v1/memory/collections/93a12748-f249-4c36-8ce6-4c6631abf242/holds"

func TestMemoryHoldScopeAndValidation(t *testing.T) {
	t.Parallel()
	ts, _ := newTestServer(t, nil)
	res, body := get(t, ts, memoryHoldURL, nil)
	require.Equal(t, http.StatusNotFound, res.StatusCode, body)
	require.Contains(t, body, `"code":"not_found"`)
	for _, query := range []string{"?limit=0", "?limit=251", "?after=invalid"} {
		res, body = get(t, ts, memoryHoldURL+query, nil)
		require.Equal(t, http.StatusUnprocessableEntity, res.StatusCode, body)
	}
}

func memoryHoldServer(t *testing.T) (*httptest.Server, *testStore, *api.OperationGate, store.MemoryHoldRequest) {
	t.Helper()
	ctx := t.Context()
	gate := api.NewOperationGate()
	ts, s := newTestServer(t, func(d *api.Deps) {
		d.Gate = gate
		source, err := filepath.EvalSymlinks(t.TempDir())
		require.NoError(t, err)
		cfg := config.WatchConfig{Name: "notes", Source: source, Destination: "/notes", Memory: "preview",
			CaptureOnChange: true, MinimumAge: config.Duration(5 * time.Second), ScanInterval: config.Duration(15 * time.Minute), Exclude: []string{"private"}}
		ing := &ingest.Ingester{Store: d.Store, Blobs: d.Blobs}
		preview, err := ingest.NewWatcher(ing, d.VaultRoot, cfg, gate.MutateContext, nil)
		require.NoError(t, err)
		inventory, err := preview.PreviewMemory(ctx)
		require.NoError(t, err)
		cfg.Memory = inventory.Activation
		w, err := ingest.NewWatcher(ing, d.VaultRoot, cfg, gate.MutateContext, nil)
		require.NoError(t, err)
		require.NoError(t, w.ActivateMemory(ctx))
		d.Cfg.Watches = []config.WatchConfig{cfg}
		d.MemoryWatches = map[string]*ingest.Watcher{cfg.Name: w}
	})
	hash, size, err := s.Blobs.WriteContext(ctx, strings.NewReader("A"))
	require.NoError(t, err)
	run, err := s.BeginIngest(ctx, "watch", "notes")
	require.NoError(t, err)
	collection, _, err := s.MemoryCollectionByWatch(ctx, "notes")
	require.NoError(t, err)
	capture := store.MemoryCapture{
		CollectionID: collection.CollectionID, Generation: collection.Generation, IdentityDigest: testHash("identity"),
		ObservedAt: time.Date(2026, 1, 2, 3, 4, 5, 123, time.UTC), Checkpoint: true,
	}
	_, obs, err := s.IngestMemoryFileExactTagged(ctx, run, s.RootID(), "restore.md", hash, size, "text/plain", "restore.md", "", nil, capture)
	require.NoError(t, err)
	return ts, s, gate, store.MemoryHoldRequest{Observation: obs, Key: "drill-01", Reason: "Restore drill"}
}

func TestMemoryHoldUnavailableReceiptRequiresScope(t *testing.T) {
	t.Parallel()
	ts, _, _, req := memoryHoldServer(t)
	path := "/api/v1/memory/collections/" + req.Observation.CollectionID + "/holds"
	// The version exists, but this exact checkpoint was never accepted.
	req.Observation.ObservedAt = req.Observation.ObservedAt.Add(time.Nanosecond)
	res, body := do(t, ts, http.MethodPost, path, nil, req)
	require.Equal(t, http.StatusConflict, res.StatusCode, body)
	var problem api.Error
	require.NoError(t, json.Unmarshal([]byte(body), &problem))
	require.Equal(t, "memory_receipt_unavailable", problem.Code)
	for _, secret := range []string{req.Observation.Path, req.Observation.ContentVersionID, req.Key, req.Reason} {
		require.NotContains(t, body, secret)
	}

	_, unknown := do(t, ts, http.MethodPost, memoryHoldURL, nil, req)
	req.Observation.Path = "private/restore.md"
	res, body = do(t, ts, http.MethodPost, path, nil, req)
	require.Equal(t, http.StatusNotFound, res.StatusCode, body)
	require.JSONEq(t, unknown, body)
	require.NotContains(t, body, "memory_receipt_unavailable")
}

func TestMemoryBrowserCollectionHolds(t *testing.T) {
	t.Parallel()
	ts, _, _, req := memoryHoldServer(t)
	path := "/api/v1/memory/collections/" + req.Observation.CollectionID + "/holds"
	archive := "/api/v1/memory/archive/collections/" + req.Observation.CollectionID + "/holds"
	headers := map[string]string{"X-Api-Key": "", api.WebSessionHeader: issueWebSession(t, ts)}
	res, body := do(t, ts, http.MethodPost, path, headers, req)
	require.Equal(t, http.StatusOK, res.StatusCode, body)
	var hold store.MemoryHold
	require.NoError(t, json.Unmarshal([]byte(body), &hold))
	release := "/" + hold.ID + "/release"
	res, body = get(t, ts, path+"?limit=100", headers)
	require.Equal(t, http.StatusOK, res.StatusCode, body)
	var page api.MemoryHoldPage
	require.NoError(t, json.Unmarshal([]byte(body), &page))
	require.Equal(t, []store.MemoryHold{hold}, page.Items)

	// Browser access still requires an eligible path and the original collection.
	excluded := req
	excluded.Observation.Path = "private/restore.md"
	res, body = do(t, ts, http.MethodPost, path, headers, excluded)
	require.Equal(t, http.StatusNotFound, res.StatusCode, body)
	require.NotContains(t, body, req.Reason)
	res, body = do(t, ts, http.MethodPost, memoryHoldURL+release, headers, nil)
	require.Equal(t, http.StatusNotFound, res.StatusCode, body)
	require.NotContains(t, body, hold.ID)

	for _, tc := range []struct {
		method, url string
	}{
		{http.MethodGet, archive},
		{http.MethodPost, archive + release},
	} {
		res, body := do(t, ts, tc.method, tc.url, headers, nil)
		require.Equal(t, http.StatusForbidden, res.StatusCode, body)
		require.Contains(t, body, "web_session_read_only")
		require.NotContains(t, body, hold.ID)
		require.NotContains(t, body, req.Observation.Path)
		require.NotContains(t, body, req.Reason)
	}
	res, body = do(t, ts, http.MethodPost, path+release, headers, nil)
	require.Equal(t, http.StatusOK, res.StatusCode, body)
	var released store.MemoryHold
	require.NoError(t, json.Unmarshal([]byte(body), &released))
	require.Equal(t, hold.ID, released.ID)
	require.NotNil(t, released.ReleasedAt)
}

func TestMemoryHoldKeyBoundary(t *testing.T) {
	t.Parallel()
	ts, _, _, req := memoryHoldServer(t)
	path := "/api/v1/memory/collections/" + req.Observation.CollectionID + "/holds"
	for _, key := range []string{
		"kata:01ARZ3NDEKTSV4RRFFQ69G5FAV:" + req.Observation.ContentVersionID,
		strings.Repeat("a", 128),
	} {
		req.Key = key
		res, body := do(t, ts, http.MethodPost, path, nil, req)
		require.Equal(t, http.StatusOK, res.StatusCode, body)
		var hold store.MemoryHold
		require.NoError(t, json.Unmarshal([]byte(body), &hold))
		require.Equal(t, key, hold.Key)
	}
	req.Key = strings.Repeat("a", 129)
	res, body := do(t, ts, http.MethodPost, path, nil, req)
	require.Equal(t, http.StatusUnprocessableEntity, res.StatusCode, body)
}

func TestMemoryHoldRoutes(t *testing.T) {
	t.Parallel()
	ts, _, gate, req := memoryHoldServer(t)
	path := "/api/v1/memory/collections/" + req.Observation.CollectionID + "/holds"
	res, body := do(t, ts, http.MethodPost, path, nil, req)
	require.Equal(t, http.StatusOK, res.StatusCode, body)
	var hold store.MemoryHold
	require.NoError(t, json.Unmarshal([]byte(body), &hold))
	require.Equal(t, req.Observation, hold.Observation)
	require.Equal(t, req.Key, hold.Key)
	require.Equal(t, req.Reason, hold.Reason)
	require.Equal(t, "vault-operator", hold.Owner)
	require.NotEmpty(t, hold.ID)
	require.NotContains(t, body, "released_at")
	release := path + "/" + hold.ID + "/release"
	res, replay := do(t, ts, http.MethodPost, path, nil, req)
	require.Equal(t, http.StatusOK, res.StatusCode, replay)
	require.JSONEq(t, body, replay)

	changed := req
	changed.Reason = "other"
	res, body = do(t, ts, http.MethodPost, path, nil, changed)
	require.Equal(t, http.StatusConflict, res.StatusCode, body)
	require.Contains(t, body, "memory_hold_conflict")
	res, body = do(t, ts, http.MethodPost, path, nil, map[string]any{
		"observation": req.Observation, "idempotency_key": req.Key, "reason": req.Reason, "owner": "other",
	})
	require.Equal(t, http.StatusUnprocessableEntity, res.StatusCode, body)
	changed = req
	changed.Key = "invalid/key"
	res, body = do(t, ts, http.MethodPost, path, nil, changed)
	require.Equal(t, http.StatusUnprocessableEntity, res.StatusCode, body)

	_, denied := get(t, ts, memoryHoldURL, nil)
	for _, mutate := range []func(*store.MemoryObservation){
		func(o *store.MemoryObservation) { o.VaultID = hold.ID },
		func(o *store.MemoryObservation) { o.CollectionID = hold.ID },
		func(o *store.MemoryObservation) { o.Path = "private/note.md" },
	} {
		changed = req
		mutate(&changed.Observation)
		res, body = do(t, ts, http.MethodPost, path, nil, changed)
		require.Equal(t, http.StatusNotFound, res.StatusCode, body)
		require.JSONEq(t, denied, body)
	}
	require.NoError(t, gate.MaintainContext(t.Context(), func() error {
		for url, payload := range map[string]any{path: req, release: nil} {
			res, body := do(t, ts, http.MethodPost, url, nil, payload)
			require.Equal(t, http.StatusServiceUnavailable, res.StatusCode, body)
			require.Contains(t, body, "maintenance_busy")
		}
		return nil
	}))
	res, body = get(t, ts, path+"?limit=1", nil)
	require.Equal(t, http.StatusOK, res.StatusCode, body)
	var page api.MemoryHoldPage
	require.NoError(t, json.Unmarshal([]byte(body), &page))
	require.Equal(t, []store.MemoryHold{hold}, page.Items)
	require.Equal(t, hold.ID, page.NextAfter)
	res, body = get(t, ts, path+"?limit=1&after="+page.NextAfter, nil)
	require.Equal(t, http.StatusOK, res.StatusCode, body)
	var last struct {
		Items     []store.MemoryHold `json:"items"`
		NextAfter *string            `json:"next_after"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &last))
	require.Equal(t, []store.MemoryHold{}, last.Items)
	require.Equal(t, new(""), last.NextAfter)

	res, body = do(t, ts, http.MethodPost, release, nil, nil)
	require.Equal(t, http.StatusOK, res.StatusCode, body)
	var released store.MemoryHold
	require.NoError(t, json.Unmarshal([]byte(body), &released))
	require.NotNil(t, released.ReleasedAt)
	require.Equal(t, hold.ID, released.ID)
	res, replay = do(t, ts, http.MethodPost, path, nil, req)
	require.Equal(t, http.StatusOK, res.StatusCode, replay)
	require.JSONEq(t, body, replay)
}

func TestMemoryHoldDetachedArchive(t *testing.T) {
	t.Parallel()
	ts, s, _, req := memoryHoldServer(t)
	path := "/api/v1/memory/collections/" + req.Observation.CollectionID + "/holds"
	res, body := do(t, ts, http.MethodPost, path, nil, req)
	require.Equal(t, http.StatusOK, res.StatusCode, body)
	var hold store.MemoryHold
	require.NoError(t, json.Unmarshal([]byte(body), &hold))
	var snapshot bytes.Buffer
	require.NoError(t, s.ExportMetadata(t.Context(), &snapshot))
	restored, dst := newTestServer(t, func(d *api.Deps) {
		d.Cfg.Server.APIKey = "new-synthetic-key"
		require.NoError(t, d.Store.ImportMetadata(t.Context(), &snapshot))
		_, _, err := d.Blobs.WriteContext(t.Context(), strings.NewReader("A"))
		require.NoError(t, err)
	})
	archive := "/api/v1/memory/archive/collections/" + req.Observation.CollectionID + "/holds"
	release := "/" + hold.ID + "/release"
	content := "/api/v1/versions/" + req.Observation.ContentVersionID + "/content"
	for _, tc := range []struct {
		method, url string
		payload     any
	}{
		{http.MethodPost, path, req}, {http.MethodGet, path, nil}, {http.MethodPost, path + release, nil},
		{http.MethodGet, archive, nil}, {http.MethodPost, archive + release, nil}, {http.MethodGet, content, nil},
	} {
		for _, key := range []string{"", testAPIKey} {
			res, body = do(t, restored, tc.method, tc.url, map[string]string{"X-Api-Key": key}, tc.payload)
			require.Equal(t, http.StatusUnauthorized, res.StatusCode, body)
		}
		if strings.HasPrefix(tc.url, path) {
			res, body = do(t, restored, tc.method, tc.url, nil, tc.payload)
			require.Equal(t, http.StatusNotFound, res.StatusCode, body)
			for _, secret := range []string{hold.ID, req.Reason, req.Observation.Path, "items", "count"} {
				require.NotContains(t, body, secret)
			}
		}
	}
	for _, tc := range []struct{ method, url string }{{http.MethodGet, archive}, {http.MethodPost, archive + release}} {
		r := httptest.NewRequestWithContext(t.Context(), tc.method, "http://127.0.0.1"+tc.url, nil)
		r.RemoteAddr = "192.0.2.1:1234"
		r.Header.Set("X-Api-Key", "new-synthetic-key")
		w := httptest.NewRecorder()
		dst.Server.Handler().ServeHTTP(w, r)
		require.Equal(t, http.StatusNotFound, w.Code, w.Body.String())
	}
	res, body = get(t, restored, content, nil)
	require.Equal(t, http.StatusOK, res.StatusCode, body)
	require.Equal(t, "A", body)
	res, body = get(t, restored, archive, nil)
	require.Equal(t, http.StatusOK, res.StatusCode, body)
	var page api.MemoryHoldPage
	require.NoError(t, json.Unmarshal([]byte(body), &page))
	require.Equal(t, []store.MemoryHold{hold}, page.Items)
	res, body = do(t, restored, http.MethodPost, archive+release, nil, nil)
	require.Equal(t, http.StatusOK, res.StatusCode, body)
	var released store.MemoryHold
	require.NoError(t, json.Unmarshal([]byte(body), &released))
	require.Equal(t, hold.ID, released.ID)
	require.NotNil(t, released.ReleasedAt)
}
