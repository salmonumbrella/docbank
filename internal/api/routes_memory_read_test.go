package api_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json/v2"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
	"go.kenn.io/docbank/internal/api"
	"go.kenn.io/docbank/internal/ingest"
	"go.kenn.io/docbank/internal/processing"
	"go.kenn.io/docbank/internal/store"
)

const (
	memoryHistoryURL = "/api/v1/memory/history"
	memoryReadURL    = "/api/v1/memory/read"
	memoryOutlineURL = "/api/v1/memory/outline"
)

func TestMemoryHistoryValidation(t *testing.T) {
	t.Parallel()
	ts, _ := newTestServer(t, nil)
	r, body := do(t, ts, http.MethodPost, memoryHistoryURL, nil, map[string]any{"collection_id": testMemoryCollectionID, "limit": 1})
	require.Equal(t, 422, r.StatusCode, body)
}

type memoryReadFixture struct {
	server  *httptest.Server
	deps    api.Deps
	watcher *ingest.Watcher
	obs     store.MemoryObservation
	file    string
}

// Run inside synctest so the watcher can complete scheduled scans without real waits.
func newMemoryReadServer(t *testing.T, path, text string, gate citationTestGate) *memoryReadFixture {
	t.Helper()
	f := new(memoryReadFixture)
	f.server, _ = newBubbleTestServer(t, func(d *api.Deps) {
		f.watcher = memoryHTTPWatcher(t, d, true)
		f.file = filepath.Join(d.Cfg.Watches[0].Source, path)
		require.NoError(t, os.Remove(filepath.Join(d.Cfg.Watches[0].Source, "empty.md")))
		if gate == nil {
			gate = d.Gate
		}
		var err error
		d.Processing, err = processing.NewService(t.Context(), processing.ServiceConfig{Catalog: d.Store, Blobs: d.Blobs, Gate: gate, SpoolDirectory: filepath.Join(d.VaultRoot, "blobs", "tmp")})
		require.NoError(t, err)
		f.deps = *d
	})
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- f.watcher.Run(ctx) }()
	t.Cleanup(func() { cancel(); require.ErrorIs(t, <-done, context.Canceled) })
	synctest.Wait()
	require.NoError(t, os.WriteFile(f.file, []byte(text), 0600))
	var err error
	f.obs, err = f.watcher.Checkpoint(ctx, path, testHash(text))
	require.NoError(t, err)
	collection, _, err := f.deps.Store.MemoryCollectionByWatch(ctx, "notes")
	require.NoError(t, err)
	f.deps.Store.SetMemoryHealth(collection, true)
	return f
}

func (f *memoryReadFixture) post(t *testing.T, url string, q, out any) {
	t.Helper()
	r, body := do(t, f.server, http.MethodPost, url, nil, q)
	require.Equal(t, 200, r.StatusCode, body)
	require.Equal(t, "no-store", r.Header.Get("Cache-Control"))
	require.NoError(t, json.Unmarshal([]byte(body), out))
}

func TestMemoryReadHTTP(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newMemoryReadServer(t, "a.md", "# A\r\n🙂", nil)
		q := map[string]any{"collection_id": f.obs.CollectionID, "path": "a.md", "heading": "A", "offset": 0, "max_bytes": 6}
		var p api.MemoryReadPage
		f.post(t, memoryReadURL, q, &p)
		require.Equal(t, f.obs, p.Observation)
		require.True(t, p.IsCurrent)
		require.NotEmpty(t, p.Indexing.Lexical)
		require.Equal(t, "current", p.Selection)
		require.Equal(t, base64.StdEncoding.EncodeToString([]byte("# A\r\n\xf0")), p.DataBase64)
		require.Equal(t, 9, p.SectionEnd)
		require.Equal(t, new(6), p.NextOffset)
		require.False(t, p.Complete)
	})
}

func (f *memoryReadFixture) requireRetired(t *testing.T) {
	t.Helper()
	selection := api.MemorySelection{CollectionID: f.obs.CollectionID, LineageID: f.obs.LineageID}
	q := api.MemoryOutlineRequest{MemorySelection: selection}
	r, body := do(t, f.server, http.MethodPost, memoryOutlineURL, nil, q)
	require.Equal(t, 410, r.StatusCode, body)
	require.Contains(t, body, "memory_missing")
	require.NotContains(t, body, "headings")
}

func TestMemoryReadContinuation(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		raw := "# H\n" + strings.Repeat("x", 262141)
		f := newMemoryReadServer(t, "a.md", raw, nil)
		a := f.obs
		selection := api.MemorySelection{CollectionID: a.CollectionID, Path: a.Path}
		q := api.MemoryReadRequest{MemorySelection: selection, Heading: new("H"), MaxBytes: 65536}
		var assembled bytes.Buffer
		var ends []int
		for {
			var p api.MemoryReadPage
			f.post(t, memoryReadURL, q, &p)
			require.Equal(t, a, p.Observation)
			require.Equal(t, assembled.Len(), p.Start)
			require.Equal(t, q.Offset, p.Offset)
			data, err := base64.StdEncoding.DecodeString(p.DataBase64)
			require.NoError(t, err)
			assembled.Write(data)
			ends = append(ends, p.End)
			if p.Complete {
				require.Nil(t, p.NextOffset)
				break
			}
			require.Equal(t, new(assembled.Len()), p.NextOffset)
			q.Offset = *p.NextOffset
			if len(ends) == 1 {
				require.NoError(t, os.Remove(f.file))
				// Two full scans also cover the majority-disappearance guard.
				time.Sleep(31 * time.Minute)
				synctest.Wait()
				f.requireRetired(t)
				require.NoError(t, os.WriteFile(f.file, []byte("# H\nreplacement"), 0600))
				replacement, err := f.watcher.Checkpoint(t.Context(), a.Path, testHash("# H\nreplacement"))
				require.NoError(t, err)
				require.NotEqual(t, a.LineageID, replacement.LineageID)
				r, body := do(t, f.server, http.MethodPost, memoryReadURL, nil, q)
				require.Equal(t, 422, r.StatusCode, body)
				q.Path = ""
				q.ContentVersionID = a.ContentVersionID
				r, body = do(t, f.server, http.MethodPost, memoryReadURL, nil, q)
				require.Equal(t, 422, r.StatusCode, body)
				q.LineageID = a.LineageID
				q.ObservedAt = a.ObservedAt.Format(time.RFC3339Nano)
			} else {
				require.Equal(t, "historical", p.Selection)
			}
		}
		require.Equal(t, []int{65536, 131072, 196608, 262144, 262145}, ends)
		require.Equal(t, []byte(raw), assembled.Bytes())
		delete(f.deps.MemoryWatches, "notes")
		r, body := do(t, f.server, http.MethodPost, memoryReadURL, nil, q)
		require.Equal(t, 404, r.StatusCode, body)
		require.Contains(t, body, "memory_unavailable")
		require.NotContains(t, body, "data_base64")
		require.NotContains(t, body, a.SHA256)
	})
}

func TestMemoryOutlineHTTP(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		prefix := strings.Repeat("界", 160)
		raw := "# " + prefix + "x\n" + strings.Repeat("# H\n", 50)
		f := newMemoryReadServer(t, "a.md", raw, nil)
		a := f.obs
		selection := api.MemorySelection{CollectionID: a.CollectionID, LineageID: a.LineageID}
		q := api.MemoryOutlineRequest{MemorySelection: selection}
		var p api.MemoryOutlinePage
		f.post(t, memoryOutlineURL, q, &p)
		require.Equal(t, 51, p.Total)
		require.Len(t, p.Headings, 50)
		require.Equal(t, prefix, p.Headings[0].TitleMarkdown)
		require.True(t, p.Headings[0].TitleTruncated)
		require.Equal(t, new(50), p.NextOffset)
		require.False(t, p.Complete)
		q.Offset = 50
		r, body := do(t, f.server, http.MethodPost, memoryOutlineURL, nil, q)
		require.Equal(t, 422, r.StatusCode, body)
		q.ContentVersionID = a.ContentVersionID
		var last api.MemoryOutlinePage
		f.post(t, memoryOutlineURL, q, &last)
		require.Equal(t, []api.MemoryHeading{{Start: len(raw) - 4, End: len(raw), Level: 1, TitleMarkdown: "H"}}, last.Headings)
		require.True(t, last.Complete)
		require.Nil(t, last.NextOffset)
		q.Offset = 52
		r, body = do(t, f.server, http.MethodPost, memoryOutlineURL, nil, q)
		require.Equal(t, 422, r.StatusCode, body)
	})
}

func TestMemoryReadInvalid(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newMemoryReadServer(t, "a.md", "# A\n# A\n", nil)
		for _, tc := range []struct {
			extra  map[string]any
			status int
			code   string
		}{
			{map[string]any{"heading": "A"}, 409, "memory_ambiguous_heading"},
			{map[string]any{"heading": "unknown"}, 422, "memory_heading_missing"},
			{map[string]any{"heading_start": 1}, 422, "memory_invalid"},
			{map[string]any{"heading_start": 0, "heading": "A"}, 422, "memory_invalid"},
			{map[string]any{"content_version_id": f.obs.ContentVersionID}, 422, "memory_invalid"},
			{map[string]any{"max_bytes": 0}, 422, ""},
			{map[string]any{"max_bytes": 65537}, 422, ""},
			{map[string]any{"path": "private.md"}, 404, "memory_unavailable"},
			{map[string]any{"unknown": 0}, 422, ""},
			{map[string]any{"heading": strings.Repeat("x", 16384)}, 413, ""},
		} {
			q := map[string]any{"collection_id": f.obs.CollectionID, "path": "a.md", "offset": 0, "max_bytes": 4}
			maps.Copy(q, tc.extra)
			r, body := do(t, f.server, http.MethodPost, memoryReadURL, nil, q)
			require.Equal(t, tc.status, r.StatusCode, body)
			require.Contains(t, body, tc.code)
			require.NotContains(t, body, "data_base64")
			require.NotContains(t, body, f.obs.SHA256)
		}
		for _, url := range []string{memoryReadURL, memoryOutlineURL, memoryHistoryURL} {
			r, body := do(t, f.server, http.MethodPost, url, map[string]string{"X-Api-Key": ""}, map[string]any{})
			require.Equal(t, 401, r.StatusCode, body)
		}
	})
}

func TestMemoryHistory(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newMemoryReadServer(t, "restore.md", "first", nil)
		a := f.obs
		time.Sleep(time.Second)
		b, err := f.watcher.Checkpoint(t.Context(), a.Path, a.SHA256)
		require.NoError(t, err)
		require.NotEqual(t, a.ObservedAt, b.ObservedAt)
		require.NoError(t, os.Remove(f.file))
		// Two full scans also cover the majority-disappearance guard.
		time.Sleep(31 * time.Minute)
		synctest.Wait()
		f.requireRetired(t)
		q := api.MemoryHistoryRequest{CollectionID: a.CollectionID, Path: a.Path, Limit: 1}
		// A fresh API instance must recover the deleted path from durable history.
		restarted := api.NewServer(f.deps)
		defer restarted.Close()
		data, err := json.Marshal(q)
		require.NoError(t, err)
		r := serveLoopback(t.Context(), restarted.Handler(), http.MethodPost, memoryHistoryURL, map[string]string{"X-Api-Key": testAPIKey, "Content-Type": "application/json"}, bytes.NewReader(data))
		require.Equal(t, 200, r.Code, r.Body.String())
		var page api.MemoryHistoryPage
		require.NoError(t, json.Unmarshal(r.Body.Bytes(), &page))
		require.Len(t, page.Items, 1)
		require.Equal(t, a, page.Items[0].Observation)
		require.ElementsMatch(t, []time.Time{a.ObservedAt, b.ObservedAt}, page.Items[0].CheckpointTimes)
		require.Nil(t, page.Items[0].SamePathUnproven)
		require.NoError(t, os.WriteFile(f.file, []byte("second"), 0600))
		time.Sleep(16 * time.Minute)
		synctest.Wait()
		c, err := f.watcher.Checkpoint(t.Context(), a.Path, testHash("second"))
		require.NoError(t, err)
		require.NotEqual(t, a.LineageID, c.LineageID)
		var newest api.MemoryHistoryPage
		f.post(t, memoryHistoryURL, q, &newest)
		require.Len(t, newest.Items, 1)
		require.Equal(t, c.ContentVersionID, newest.Items[0].Observation.ContentVersionID)
		require.NotEmpty(t, newest.NextCursor)
		q.Cursor = newest.NextCursor
		var older api.MemoryHistoryPage
		f.post(t, memoryHistoryURL, q, &older)
		require.Equal(t, page, older)
		for _, invalid := range []api.MemoryHistoryRequest{
			{CollectionID: a.CollectionID, Path: a.Path, LineageID: a.LineageID, Limit: 1},
			{CollectionID: a.CollectionID, LineageID: a.LineageID, Cursor: q.Cursor, Limit: 1},
			{CollectionID: a.CollectionID, Path: a.Path, Cursor: q.Cursor + "x", Limit: 1},
		} {
			res, body := do(t, f.server, http.MethodPost, memoryHistoryURL, nil, invalid)
			require.Equal(t, 422, res.StatusCode, body)
			require.NotContains(t, body, a.SHA256)
		}
		delete(f.deps.MemoryWatches, "notes")
		res, body := do(t, f.server, http.MethodPost, memoryHistoryURL, nil, q)
		require.Equal(t, 404, res.StatusCode, body)
		require.NotContains(t, body, "items")
	})
}

func TestMemoryReadReauthorizes(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		gate := &pausedCitationGate{OperationGate: api.NewOperationGate(), entered: make(chan struct{}), resume: make(chan struct{})}
		f := newMemoryReadServer(t, "a.md", "# private title\n", gate)
		selection := api.MemorySelection{CollectionID: f.obs.CollectionID, ContentVersionID: f.obs.ContentVersionID}
		q := api.MemoryOutlineRequest{MemorySelection: selection}
		done := make(chan struct{})
		var resp *http.Response
		var body string
		var err error
		go func() {
			defer close(done)
			resp, body, err = try(t, f.server, http.MethodPost, memoryOutlineURL, nil, q)
		}()
		select {
		case <-gate.entered:
		case <-done:
			t.Fatalf("read did not reach capture: %s %v", body, err)
		}
		delete(f.deps.MemoryWatches, "notes")
		close(gate.resume)
		<-done
		require.NoError(t, err)
		require.Equal(t, 404, resp.StatusCode, body)
		require.Contains(t, body, "memory_unavailable")
		require.NotContains(t, body, "private title")
		require.NotContains(t, body, f.obs.SHA256)
	})
}

func TestMemoryReadHealthAndPruning(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newMemoryReadServer(t, "a.md", "plain text", nil)
		a := f.obs
		scope, _, err := f.deps.Store.MemoryCollectionByWatch(t.Context(), "notes")
		require.NoError(t, err)
		f.deps.Store.SetMemoryHealth(scope, false)
		selection := api.MemorySelection{CollectionID: a.CollectionID, LineageID: a.LineageID}
		q := api.MemoryOutlineRequest{MemorySelection: selection}
		r, body := do(t, f.server, http.MethodPost, memoryOutlineURL, nil, q)
		require.Equal(t, 503, r.StatusCode, body)
		require.Contains(t, body, "memory_pending")
		q.ContentVersionID = a.ContentVersionID
		var outline api.MemoryOutlinePage
		f.post(t, memoryOutlineURL, q, &outline)
		require.Equal(t, []api.MemoryHeading{}, outline.Headings)
		require.True(t, outline.Complete)
		require.Nil(t, outline.NextOffset)

		require.NoError(t, os.WriteFile(f.file, []byte("next"), 0600))
		b, err := f.watcher.Checkpoint(t.Context(), a.Path, testHash("next"))
		require.NoError(t, err)
		require.Equal(t, a.NodeID, b.NodeID)
		node, err := f.deps.Store.NodeByID(t.Context(), b.NodeID)
		require.NoError(t, err)
		_, err = f.deps.Store.PruneContentVersions(t.Context(), b.NodeID, node.Revision, store.VersionPruneSelector{VersionIDs: []string{a.ContentVersionID}}, true)
		require.NoError(t, err)
		r, body = do(t, f.server, http.MethodPost, memoryOutlineURL, nil, q)
		require.Equal(t, 404, r.StatusCode, body)
		require.NotContains(t, body, a.SHA256)
		var history api.MemoryHistoryPage
		f.post(t, memoryHistoryURL, api.MemoryHistoryRequest{CollectionID: b.CollectionID, LineageID: b.LineageID, Limit: 10}, &history)
		require.Len(t, history.Items, 1)
		require.Equal(t, b.ContentVersionID, history.Items[0].Observation.ContentVersionID)
	})
}

func TestMemoryHistoryCandidate(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newMemoryReadServer(t, "a.md", "original", nil)
		a := f.obs
		temp := f.file + ".tmp"
		require.NoError(t, os.WriteFile(temp, []byte("replacement"), 0600))
		require.NoError(t, os.Rename(temp, f.file))
		b, err := f.watcher.Checkpoint(t.Context(), a.Path, testHash("replacement"))
		require.NoError(t, err)
		require.NotEqual(t, a.LineageID, b.LineageID)
		scope, _, err := f.deps.Store.MemoryCollectionByWatch(t.Context(), "notes")
		require.NoError(t, err)
		f.deps.Store.SetMemoryHealth(scope, true)
		q := api.MemoryHistoryRequest{CollectionID: a.CollectionID, LineageID: a.LineageID, Limit: 10}
		var before api.MemoryHistoryPage
		f.post(t, memoryHistoryURL, q, &before)
		require.Len(t, before.Items, 1)
		require.Equal(t, a, before.Items[0].Observation)
		require.Equal(t, &b, before.Items[0].SamePathUnproven)
		require.NoError(t, os.WriteFile(f.file, []byte("unobserved"), 0600))
		var after api.MemoryHistoryPage
		f.post(t, memoryHistoryURL, q, &after)
		require.Len(t, after.Items, 1)
		require.Equal(t, a, after.Items[0].Observation)
		require.Nil(t, after.Items[0].SamePathUnproven)
	})
}
