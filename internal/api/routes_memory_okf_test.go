package api_test

import (
	"encoding/json/v2"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"testing/synctest"

	"go.kenn.io/docbank/internal/api"
	"go.kenn.io/docbank/internal/processing"
	"go.kenn.io/docbank/internal/store"

	"github.com/stretchr/testify/require"
)

const memoryOKFURL = "/api/v1/memory/okf"

func TestMemoryOKFHTTPContract(t *testing.T) {
	t.Parallel()
	route := api.NewOfflineServer().API().OpenAPI().Paths[memoryOKFURL]
	require.NotNil(t, route)
	require.NotNil(t, route.Post)
	require.Equal(t, "inspectMemoryBundle", route.Post.OperationID)
	require.NotNil(t, route.Post.RequestBody)
	require.True(t, route.Post.RequestBody.Required)
	media := route.Post.RequestBody.Content["application/json"]
	require.NotNil(t, media)
	require.NotNil(t, media.Schema)
	require.Equal(t, "#/components/schemas/MemoryOKFRequest", media.Schema.Ref)
}

func TestMemoryOKFRequest(t *testing.T) {
	t.Parallel()
	ts, _ := newTestServer(t, nil)
	for _, tc := range []struct {
		mode, folder, path, date, extra, query string
	}{
		{mode: "other"}, {mode: "validate", folder: "../d"}, {mode: "validate", folder: "ops", path: "ops/a.md"},
		{mode: "navigate", path: "index.md"}, {mode: "navigate", date: "2026-12-14"}, {mode: "validate", date: "2026-12-14"},
		{mode: "log"}, {mode: "log", date: "2026-02-29"}, {mode: "log", date: "2026-12-14", path: "log.md"},
		{mode: "validate", extra: "root"}, {mode: "validate", extra: "observation"}, {mode: "validate", extra: "profile"},
		{mode: "validate", extra: "strict"}, {mode: "navigate", query: "?folder=ops"}, {mode: "log", date: "2026-12-14", query: "?%xx"},
	} {
		in := map[string]string{"collection_id": testMemoryCollectionID, "mode": tc.mode}
		for k, v := range map[string]string{"folder": tc.folder, "path": tc.path, "date": tc.date} {
			if v != "" {
				in[k] = v
			}
		}
		if tc.extra != "" {
			in[tc.extra] = "canary"
		}
		r, body := do(t, ts, http.MethodPost, memoryOKFURL+tc.query, nil, in)
		require.Equal(t, 422, r.StatusCode, "%+v %s", tc, body)
		require.Equal(t, "no-store", r.Header.Get("Cache-Control"))
		require.NotContains(t, body, "canary")
	}
	for _, fields := range []map[string]any{{"path": map[string]any{"canary": true}}, {"path": nil}, {"path": ""}, {"folder": nil}, {"path": "a.md", "folder": ""}, {"date": ""}} {
		fields["mode"], fields["collection_id"] = "validate", testMemoryCollectionID
		r, body := do(t, ts, http.MethodPost, memoryOKFURL, nil, fields)
		require.Equal(t, 422, r.StatusCode, body)
		require.NotContains(t, body, "canary")
	}
	q := map[string]string{"collection_id": testMemoryCollectionID, "mode": "validate"}
	r, _ := do(t, ts, http.MethodPost, memoryOKFURL, map[string]string{"X-Api-Key": ""}, q)
	require.Equal(t, 401, r.StatusCode)
	r, body := do(t, ts, http.MethodPost, memoryOKFURL, nil, q)
	require.Equal(t, 404, r.StatusCode, body)
	require.Contains(t, body, "memory_unavailable")
	q["folder"] = strings.Repeat("canary", 3000)
	r, body = do(t, ts, http.MethodPost, memoryOKFURL, nil, q)
	require.Equal(t, 413, r.StatusCode)
	require.NotContains(t, body, "canary")
}

func okfServer(t *testing.T) (*httptest.Server, string, string) {
	t.Helper()
	seed := func(name, body string) (*httptest.Server, *testStore, store.MemoryCollection) {
		ts, s := newTestServer(t, func(d *api.Deps) {
			memoryHTTPWatcher(t, d, true)
			var err error
			d.Processing, err = processing.NewService(t.Context(), processing.ServiceConfig{Catalog: d.Store, Blobs: d.Blobs, Gate: d.Gate, SpoolDirectory: filepath.Join(d.VaultRoot, "blobs", "tmp")})
			require.NoError(t, err)
		})
		c := sourceCollection(t, s, "notes")
		addMemorySource(t, s, c, name, body, true)
		s.SetMemoryHealth(c, true)
		return ts, s, c
	}
	ts, s, c := seed("visible.md", "visible")
	addMemorySource(t, s, c, "bad.md", "---\nx: [\n---\n", false)
	addMemorySource(t, s, c, "private.md", "secret.md", true)
	s.SetMemoryHealth(c, true)
	_, _, other := seed("foreign.md", "foreign")
	return ts, c.CollectionID, other.CollectionID
}

func TestMemoryOKFScope(t *testing.T) {
	t.Parallel()
	ts, id, other := okfServer(t)
	for _, collection := range []string{id, other} {
		r, body := do(t, ts, http.MethodPost, memoryOKFURL, nil, api.MemoryOKFRequest{CollectionID: collection, Mode: "validate"})
		require.Equal(t, "no-store", r.Header.Get("Cache-Control"))
		for _, denied := range []string{"foreign.md", "secret.md", "private.md"} {
			require.NotContains(t, body, denied)
		}
		if collection == other {
			require.Equal(t, 404, r.StatusCode, body)
			continue
		}
		require.Equal(t, 200, r.StatusCode, body)
		var got api.MemoryOKFReport
		require.NoError(t, json.Unmarshal([]byte(body), &got))
		require.Len(t, got.Items, 2)
		require.Equal(t, "bad.md", got.Items[0].Path)
		require.Contains(t, got.Items[0].Errors, "invalid_mapping")
		require.Equal(t, "pending", got.Items[0].Readiness)
		require.Equal(t, "visible.md", got.Items[1].Path)
		require.Equal(t, "fail", got.BaseState)
	}
}

func TestMemoryOKFHTTPPagination(t *testing.T) {
	t.Parallel()
	gate := &okfReadGate{OperationGate: api.NewOperationGate()}
	ts, s := newTestServer(t, func(d *api.Deps) {
		memoryHTTPWatcher(t, d, true)
		var err error
		d.Processing, err = processing.NewService(t.Context(), processing.ServiceConfig{Catalog: d.Store, Blobs: d.Blobs, Gate: gate, SpoolDirectory: filepath.Join(d.VaultRoot, "blobs", "tmp")})
		require.NoError(t, err)
	})
	c := sourceCollection(t, s, "notes")
	var want []store.MemoryObservation
	for i := range 101 {
		want = append(want, addMemorySource(t, s, c, fmt.Sprintf("a%03d.md", i), "shared", false))
	}
	addMemorySource(t, s, c, "private.md", "shared", false)
	s.SetMemoryHealth(c, true)
	in := api.MemoryOKFRequest{Mode: "validate", CollectionID: c.CollectionID}
	resp, body := do(t, ts, http.MethodPost, memoryOKFURL, nil, in)
	require.Equal(t, 200, resp.StatusCode, body)
	var got api.MemoryOKFReport
	require.NoError(t, json.Unmarshal([]byte(body), &got))
	require.Len(t, got.Items, 101)
	for i, row := range got.Items {
		require.Equal(t, want[i], row.MemoryObservation)
	}
	require.Equal(t, 101, gate.opens)
	s.SetMemoryHealth(c, false)
	in.Mode = "navigate"
	resp, body = do(t, ts, http.MethodPost, memoryOKFURL, nil, in)
	require.Equal(t, 503, resp.StatusCode, body)
	require.NotContains(t, body, "synthesized")
	require.Equal(t, 101, gate.opens)
}

func TestMemoryOKFHTTPPath(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		gate := &okfReadGate{OperationGate: api.NewOperationGate()}
		f := newMemoryReadServer(t, "restore.md", "plain", gate)
		dir := filepath.Dir(f.file)
		sibling := filepath.Join(dir, "sibling.md")
		require.NoError(t, os.WriteFile(sibling, []byte("unavailable"), 0600))
		_, err := f.watcher.Checkpoint(t.Context(), "sibling.md", testHash("unavailable"))
		require.NoError(t, err)
		require.NoError(t, os.Remove(sibling))
		denied := []string{"private.md", ".hidden.md", "draft.tmp.md"}
		if err := os.Symlink(f.file, filepath.Join(dir, "link.md")); err == nil {
			denied = append(denied, "link.md")
		} else if runtime.GOOS != "windows" {
			t.Fatal(err)
		}
		for _, name := range []string{".hidden.md", "draft.tmp.md"} {
			require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte("denied"), 0600))
		}
		in := api.MemoryOKFRequest{Mode: "validate", CollectionID: f.obs.CollectionID}
		for _, name := range denied {
			in.Path = name
			r, body := do(t, f.server, http.MethodPost, memoryOKFURL, nil, in)
			require.Contains(t, []int{404, 422}, r.StatusCode, body)
			require.NotContains(t, body, name)
		}
		require.Zero(t, gate.opens)
		in.Path = f.obs.Path
		var report api.MemoryOKFReport
		f.post(t, memoryOKFURL, in, &report)
		require.Equal(t, "curated", report.Profile)
		require.Equal(t, "fail", report.ProfileState)
		require.Len(t, report.Items, 1)
		require.Equal(t, f.obs, report.Items[0].MemoryObservation)
		require.Equal(t, 1, gate.opens)
		f.deps.Cfg.MemoryOKFProfile[f.obs.CollectionID] = "base"
		f.post(t, memoryOKFURL, in, &report)
		require.Equal(t, "base", report.Profile)
		require.Equal(t, "pass", report.ProfileState)
		require.NoError(t, os.WriteFile(f.file, []byte("replacement"), 0600))
		r, body := do(t, f.server, http.MethodPost, memoryOKFURL, nil, in)
		require.Equal(t, 409, r.StatusCode, body)
		require.NotContains(t, body, f.obs.Path)
		require.NotContains(t, body, f.obs.ContentVersionID)
	})
}

func TestMemoryOKFHTTPLog(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const raw = "# Log\r\n## 2026-12-14\r\n* first\r\n* second\r\n## 2026-12-13\r\n* earlier\r\n"
		gate := &okfReadGate{OperationGate: api.NewOperationGate()}
		f := newMemoryReadServer(t, "log.md", raw, gate)
		dir := filepath.Dir(f.file)
		require.NoError(t, os.WriteFile(filepath.Join(dir, "a.md"), []byte("sibling"), 0600))
		_, err := f.watcher.Checkpoint(t.Context(), "a.md", testHash("sibling"))
		require.NoError(t, err)
		before, err := os.ReadDir(dir)
		require.NoError(t, err)
		in := api.MemoryOKFRequest{Mode: "log", CollectionID: f.obs.CollectionID, Date: "2026-12-14"}
		var got api.MemoryOKFReport
		f.post(t, memoryOKFURL, in, &got)
		require.Equal(t, "complete", got.Coverage)
		require.Equal(t, 1, got.MatchedLogs)
		require.Equal(t, 2, got.EntryCount)
		require.Len(t, got.Logs, 1)
		require.Equal(t, f.obs, got.Logs[0].MemoryObservation)
		require.Len(t, got.Logs[0].Entries, 2)
		require.Contains(t, got.Logs[0].Entries[0].Text, "first")
		require.Contains(t, got.Logs[0].Entries[1].Text, "second")
		require.Equal(t, 1, gate.opens)
		in.Folder = "other"
		var empty api.MemoryOKFReport
		f.post(t, memoryOKFURL, in, &empty)
		require.Zero(t, empty.EntryCount)
		require.Equal(t, "complete", empty.Coverage)
		require.Equal(t, 1, gate.opens)
		after, err := os.ReadDir(dir)
		require.NoError(t, err)
		require.Equal(t, before, after)
		data, err := os.ReadFile(f.file)
		require.NoError(t, err)
		require.Equal(t, raw, string(data))
		delete(f.deps.MemoryWatches, "notes")
		in.Folder = ""
		r, body := do(t, f.server, http.MethodPost, memoryOKFURL, nil, in)
		require.Equal(t, 404, r.StatusCode, body)
		require.NotContains(t, body, "first")
		require.Equal(t, 1, gate.opens)
	})
}

func TestMemoryOKFHTTPLogRace(t *testing.T) {
	t.Parallel()
	for _, revoke := range []bool{true, false} {
		synctest.Test(t, func(t *testing.T) {
			gate := &pausedCitationGate{OperationGate: api.NewOperationGate(), entered: make(chan struct{}), resume: make(chan struct{})}
			f := newMemoryReadServer(t, "log.md", "# Log\n## 2026-12-14\n* private statement\n", gate)
			q := api.MemoryOKFRequest{CollectionID: f.obs.CollectionID, Mode: "log", Date: "2026-12-14"}
			done := make(chan struct{})
			var resp *http.Response
			var body string
			var err error
			go func() { defer close(done); resp, body, err = try(t, f.server, http.MethodPost, memoryOKFURL, nil, q) }()
			select {
			case <-done:
				t.Fatalf("did not enter read: %v %s", err, body)
			case <-gate.entered:
			}
			want := 404
			func() {
				defer close(gate.resume)
				if revoke {
					delete(f.deps.MemoryWatches, "notes")
					return
				}
				want = 409
				const next = "# Log\n## 2026-12-14\n* new statement\n"
				require.NoError(t, os.WriteFile(f.file, []byte(next), 0600))
				_, checkpointErr := f.watcher.Checkpoint(t.Context(), f.obs.Path, testHash(next))
				require.NoError(t, checkpointErr)
			}()
			<-done
			require.NoError(t, err)
			require.Equal(t, want, resp.StatusCode, body)
			for _, value := range []string{"statement", f.obs.Path, f.obs.SHA256, f.obs.ContentVersionID} {
				require.NotContains(t, body, value)
			}
		})
	}
}

func TestMemoryOKFHTTPIndex(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newMemoryReadServer(t, "a.md", "plain", nil)
		in := api.MemoryOKFRequest{CollectionID: f.obs.CollectionID, Mode: "navigate"}
		var virtual api.MemoryOKFReport
		f.post(t, memoryOKFURL, in, &virtual)
		require.Equal(t, "synthesized", virtual.Origin)
		require.Equal(t, []string{"a.md"}, virtual.Paths)
		require.Nil(t, virtual.IndexObservation)
		index := filepath.Join(filepath.Dir(f.file), "index.md")
		_, err := os.Stat(index)
		require.ErrorIs(t, err, os.ErrNotExist)
		const raw = "# Index\r\n* [A](a.md)\r\n"
		require.NoError(t, os.WriteFile(index, []byte(raw), 0600))
		r, body := do(t, f.server, http.MethodPost, memoryOKFURL, nil, in)
		require.Equal(t, 503, r.StatusCode, body)
		require.NotContains(t, body, "synthesized")
		o, err := f.watcher.Checkpoint(t.Context(), "index.md", testHash(raw))
		require.NoError(t, err)
		var authored api.MemoryOKFReport
		f.post(t, memoryOKFURL, in, &authored)
		require.Equal(t, "stored", authored.Origin)
		require.Equal(t, &o, authored.IndexObservation)
		require.Equal(t, []byte(raw), authored.IndexBytes)
		node, _, err := f.deps.Store.ReplaceContent(t.Context(), o.NodeID, store.UnconditionalRev, testHash("edit"), 4, "text/plain")
		require.NoError(t, err)
		_, err = f.deps.Store.PruneContentVersions(t.Context(), o.NodeID, node.Revision, store.VersionPruneSelector{AllPrior: true}, true)
		require.NoError(t, err)
		r, body = do(t, f.server, http.MethodPost, memoryOKFURL, nil, in)
		require.Contains(t, []int{409, 503}, r.StatusCode, body)
		require.NotContains(t, body, "synthesized")
		require.NotContains(t, body, o.ContentVersionID)
	})
}

func TestMemoryOKFHTTPAdvisory(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const raw = "---\ntype: Guide\n---\nRestore"
		f := newMemoryReadServer(t, "guide.md", raw, nil)
		var report api.MemoryOKFReport
		f.post(t, memoryOKFURL, api.MemoryOKFRequest{CollectionID: f.obs.CollectionID, Mode: "validate", Path: f.obs.Path}, &report)
		require.Equal(t, "fail", report.ProfileState)
		require.NoError(t, f.deps.Store.RecordExtraction(t.Context(), store.ExtractionResult{BlobHash: f.obs.SHA256, Extractor: "plain-text", ExtractorVersion: 2, Status: store.ExtractionOK, Text: raw}))
		resp, body := get(t, f.server, memorySourcesURL(f.obs.CollectionID)+"?q=restore", nil)
		require.Equal(t, http.StatusOK, resp.StatusCode, body)
		var page api.MemorySourcePage
		require.NoError(t, json.Unmarshal([]byte(body), &page))
		require.Len(t, page.Items, 1)
		require.Equal(t, f.obs.ContentVersionID, page.Items[0].ContentVersionID)
	})
}
