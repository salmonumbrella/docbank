package api_test

import (
	"encoding/json/v2"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"go.kenn.io/docbank/internal/api"
	"go.kenn.io/docbank/internal/processing"
	"go.kenn.io/docbank/internal/store"
)

func discoveryServer(t *testing.T, configure func(*api.Deps)) (*httptest.Server, *testStore, store.MemoryCollection) {
	t.Helper()
	ts, s := newTestServer(t, func(d *api.Deps) {
		memoryHTTPWatcher(t, d, true)
		d.DocumentCursorNow = func() time.Time { return time.Unix(1800000000, 123).UTC() }
		if configure != nil {
			configure(d)
		}
		if d.Processing == nil {
			var err error
			d.Processing, err = processing.NewService(t.Context(), processing.ServiceConfig{Catalog: d.Store, Blobs: d.Blobs, Gate: d.Gate, SpoolDirectory: filepath.Join(d.VaultRoot, "blobs", "tmp")})
			require.NoError(t, err)
		}
	})
	return ts, s, sourceCollection(t, s, "notes")
}

func discoveryPost(t *testing.T, ts *httptest.Server, endpoint string, q any, status int) string {
	t.Helper()
	resp, body := do(t, ts, http.MethodPost, endpoint, nil, q)
	require.Equal(t, status, resp.StatusCode, body)
	require.Contains(t, resp.Header.Get("Cache-Control"), "no-store")
	if status == http.StatusOK {
		require.Equal(t, "application/json", resp.Header.Get("Content-Type"))
		require.LessOrEqual(t, len(body), 1<<20)
	}
	require.NotContains(t, body, "private.md")
	require.NotContains(t, body, "HEADER_CANARY")
	if status != 200 {
		for _, key := range []string{`"items"`, `"total"`, `"observation"`, `"labels"`, `"diagnostics"`, `"next_cursor"`} {
			require.NotContains(t, body, key)
		}
	}
	return body
}

func discoveryRead[R any](t *testing.T, ts *httptest.Server, endpoint string, q any) R {
	t.Helper()
	var r R
	require.NoError(t, json.Unmarshal([]byte(discoveryPost(t, ts, endpoint, q, 200)), &r))
	return r
}

// Both supported credentials must reach the same read, with the identical
// authorized projection. A browser cannot widen the operation via its URL.
func checkDiscoveryAccess(t *testing.T, ts *httptest.Server, endpoint string, q, denied any) {
	t.Helper()
	web := map[string]string{"X-Api-Key": "", api.WebSessionHeader: issueWebSession(t, ts)}
	for _, tc := range []struct {
		q      any
		status int
	}{{q, 200}, {denied, 404}} {
		want := discoveryPost(t, ts, endpoint, tc.q, tc.status)
		resp, body := do(t, ts, http.MethodPost, endpoint, web, tc.q)
		require.Equal(t, tc.status, resp.StatusCode, body)
		require.Contains(t, resp.Header.Get("Cache-Control"), "no-store")
		require.JSONEq(t, want, body)
	}
	resp, _ := do(t, ts, http.MethodPost, endpoint, map[string]string{"X-Api-Key": ""}, q)
	require.Equal(t, 401, resp.StatusCode)
	require.Contains(t, resp.Header.Get("Cache-Control"), "no-store")
	for _, suffix := range []string{"?", "?extra=1"} {
		discoveryPost(t, ts, endpoint+suffix, q, 422)
		resp, _ = do(t, ts, http.MethodPost, endpoint+suffix, web, q)
		require.Equal(t, 403, resp.StatusCode)
	}
	resp, _ = do(t, ts, http.MethodPost, strings.Replace(endpoint, "memory/", "memory%2F", 1), web, q)
	require.Equal(t, 403, resp.StatusCode)
	resp, _ = do(t, ts, http.MethodGet, endpoint, web, nil)
	require.Equal(t, 403, resp.StatusCode)
	data, err := json.Marshal(q)
	require.NoError(t, err)
	for _, extra := range []string{`"unexpected":"HEADER_CANARY"`, `"collection_id":"HEADER_CANARY"`} {
		raw := `{` + extra + `,` + string(data[1:])
		checkInvalidDiscoveryJSON(t, ts, endpoint, raw)
	}
	discoveryPost(t, ts, endpoint, map[string]string{"text": strings.Repeat("x", 16<<10)}, 413)
}

func checkInvalidDiscoveryJSON(t *testing.T, ts *httptest.Server, endpoint, raw string) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, ts.URL+endpoint, strings.NewReader(raw))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	resp, err := ts.Client().Do(req)
	require.NoError(t, err)
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, resp.Body.Close())
	require.NoError(t, err)
	require.Equal(t, 422, resp.StatusCode, string(body))
	require.Contains(t, string(body), "memory_invalid")
	require.NotContains(t, string(body), "HEADER_CANARY")
}

func skipDiscoveryIndex(t *testing.T, s *testStore, o store.MemoryObservation) {
	t.Helper()
	require.NoError(t, s.RecordExtraction(t.Context(), store.ExtractionResult{BlobHash: o.SHA256, Extractor: "plain-text", ExtractorVersion: 2, Status: store.ExtractionFailed, Error: "synthetic failure"}))
}

func replaceDiscoveryLineage(t *testing.T, s *testStore, c store.MemoryCollection, o store.MemoryObservation) store.MemoryObservation {
	t.Helper()
	_, _, changed, next, err := s.SyncMemoryContent(t.Context(), c.WatchName, o.Path, o.SHA256, o.Size, "text/plain", store.MemoryCapture{
		CollectionID: c.CollectionID, Generation: c.Generation, IdentityDigest: testHash("replacement:" + o.Path), ObservedAt: o.ObservedAt.Add(time.Second), Checkpoint: true,
	})
	require.NoError(t, err)
	require.False(t, changed)
	require.NotEqual(t, o.LineageID, next.LineageID)
	require.Equal(t, o.SHA256, next.SHA256)
	return next
}
