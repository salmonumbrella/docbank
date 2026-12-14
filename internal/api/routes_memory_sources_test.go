package api_test

import (
	"encoding/json/v2"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"go.kenn.io/docbank/internal/api"
	"go.kenn.io/docbank/internal/ingest"
	"go.kenn.io/docbank/internal/store"
)

const memoryCollectionsURL = "/api/v1/memory/collections"

func memorySourcesURL(id string) string {
	return memoryCollectionsURL + "/" + id + "/sources"
}

func TestMemoryUnknownCollection(t *testing.T) {
	t.Parallel()
	ts, _ := newTestServer(t, nil)
	resp, body := get(t, ts, memorySourcesURL(testMemoryCollectionID)+"?q=restore", nil)
	require.Equal(t, http.StatusNotFound, resp.StatusCode, body)
	require.Contains(t, body, "unavailable")
	require.NotContains(t, body, "total")
}

// Huma can add a top-level schema link. Everything else, including each
// collection entry, must conform to the opaque ID-only response.
func requireMemoryCollections(t *testing.T, body string, want ...api.MemoryCollectionRef) {
	t.Helper()
	var wire struct {
		api.MemoryCollectionPage

		Schema string `json:"$schema"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &wire, json.RejectUnknownMembers(true)))
	require.NotNil(t, wire.Items)
	require.ElementsMatch(t, want, wire.Items)
}

func TestMemoryCollectionsEmpty(t *testing.T) {
	t.Parallel()
	ts, _ := newTestServer(t, func(d *api.Deps) { memoryHTTPWatcher(t, d, false) })
	resp, body := get(t, ts, memoryCollectionsURL, nil)
	require.Equal(t, http.StatusOK, resp.StatusCode, body)
	requireMemoryCollections(t, body)
	resp, body = get(t, ts, memoryCollectionsURL+"?q=one&q=two", nil)
	require.Equal(t, http.StatusUnprocessableEntity, resp.StatusCode, body)
}

func sourceCollection(t *testing.T, s *testStore, watch string) store.MemoryCollection {
	t.Helper()
	c, _, err := s.MemoryCollectionByWatch(t.Context(), watch)
	require.NoError(t, err)
	return c
}

func addMemorySource(t *testing.T, s *testStore, c store.MemoryCollection, ref, body string, indexed bool) store.MemoryObservation {
	t.Helper()
	ctx := t.Context()
	hash, size, err := s.Blobs.WriteContext(ctx, strings.NewReader(body))
	require.NoError(t, err)
	run, err := s.BeginIngest(ctx, "watch", c.WatchName)
	require.NoError(t, err)
	capture := store.MemoryCapture{
		CollectionID: c.CollectionID, Generation: c.Generation, IdentityDigest: testHash(ref),
		ObservedAt: time.Date(2026, 1, 2, 3, 4, 5, 123, time.UTC), Checkpoint: true,
	}
	dir, name := path.Split(ref)
	parent, err := s.MkdirAll(ctx, dir)
	require.NoError(t, err)
	_, o, err := s.IngestMemoryFileExactTagged(ctx, run, parent.ID, name, hash, size, "text/plain", ref, "", nil, capture)
	require.NoError(t, err)
	if indexed {
		require.NoError(t, s.RecordExtraction(ctx, store.ExtractionResult{
			BlobHash: hash, Extractor: "plain-text", ExtractorVersion: 2, Status: store.ExtractionOK, Text: body,
		}))
	}
	return o
}

func getMemorySources(t *testing.T, ts *httptest.Server, endpoint string) api.MemorySourcePage {
	t.Helper()
	resp, body := get(t, ts, endpoint, nil)
	require.Equal(t, http.StatusOK, resp.StatusCode, body)
	require.Equal(t, "no-store", resp.Header.Get("Cache-Control"))
	require.NotContains(t, body, "canary")
	require.NotContains(t, body, "private.md")
	var wire struct {
		api.MemorySourcePage

		Schema string `json:"$schema"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &wire, json.RejectUnknownMembers(true)))
	page := wire.MemorySourcePage
	require.NotNil(t, page.Items)
	require.False(t, page.CompleteAsOf.IsZero())
	require.Equal(t, time.UTC, page.CompleteAsOf.Location())
	require.Equal(t, "starting", page.CaptureMode)
	if page.Next == "" {
		require.NotContains(t, body, `"next"`)
	}
	return page
}

func TestMemorySourcesDiscovery(t *testing.T) {
	t.Parallel()
	ts, s := newTestServer(t, func(d *api.Deps) { memoryHTTPWatcher(t, d, true) })
	c := sourceCollection(t, s, "notes")
	endpoint := memorySourcesURL(c.CollectionID)
	for _, route := range []string{memoryCollectionsURL, endpoint} {
		resp, body := get(t, ts, route, map[string]string{"X-Api-Key": ""})
		require.Equal(t, http.StatusUnauthorized, resp.StatusCode, body)
		require.NotContains(t, body, c.CollectionID)
	}
	resp, body := get(t, ts, memoryCollectionsURL, nil)
	require.Equal(t, http.StatusOK, resp.StatusCode, body)
	require.Equal(t, "no-store", resp.Header.Get("Cache-Control"))
	requireMemoryCollections(t, body, api.MemoryCollectionRef{VaultID: c.VaultID, CollectionID: c.CollectionID})

	resp, body = get(t, ts, endpoint, nil)
	require.Equal(t, http.StatusServiceUnavailable, resp.StatusCode, body)
	require.Contains(t, body, "memory_unknown")
	require.NotContains(t, body, "total")
	s.SetMemoryHealth(c, true)
	require.Empty(t, getMemorySources(t, ts, endpoint).Items)
	addMemorySource(t, s, c, "private.md", "restore denied canary", true)
	a := addMemorySource(t, s, c, "a.md", "restore the archive", true)
	b := addMemorySource(t, s, c, "b.md", "waiting", false)
	s.SetMemoryHealth(c, true)
	page := getMemorySources(t, ts, endpoint)
	require.Equal(t, 2, page.Total)
	// This fixture has no processing service. Unavailable annotations keep both rows.
	missing := &api.MemoryOKFAnnotation{Kind: "unavailable", ProfileState: "unknown", Findings: []string{"coverage.unavailable"}}
	require.Equal(t, []api.MemorySource{
		{MemoryObservation: a, Readiness: "ready", OKF: missing},
		{MemoryObservation: b, Readiness: "pending", OKF: missing},
	}, page.Items)
	search := getMemorySources(t, ts, endpoint+"?q=restore&limit=100")
	require.Equal(t, page.CompleteAsOf, search.CompleteAsOf)
	require.Equal(t, 1, search.Total)
	require.Len(t, search.Items, 1)
	require.Equal(t, a, search.Items[0].MemoryObservation)
	require.Contains(t, search.Items[0].Snippet, "restore")
	empty := getMemorySources(t, ts, endpoint+"?q=canary")
	require.Zero(t, empty.Total)
	require.Empty(t, empty.Items)
}

func TestMemorySourcesNormalizeFolder(t *testing.T) {
	t.Parallel()
	for _, raw := range []string{"", " ", "/", "ops//", "ops/..", "ops/.hidden", strings.Repeat("a", 16385)} {
		_, ok := api.NormalizeMemorySearchFolder(raw)
		require.False(t, ok, "%q", raw)
	}
	folder, ok := api.NormalizeMemorySearchFolder("Ops/Cafe\u0301 + 100%/")
	require.True(t, ok)
	require.Equal(t, "Ops/Cafe\u0301 + 100%", folder)
}

func TestMemorySourcesRejectInvalidQuery(t *testing.T) {
	t.Parallel()
	ts, s := newTestServer(t, func(d *api.Deps) { memoryHTTPWatcher(t, d, true) })
	c := sourceCollection(t, s, "notes")
	s.SetMemoryHealth(c, true)
	for _, query := range []string{
		"q=", "q", "q=+%09", "q=%ff", "q=a%00b", "q=%ZZ", "q=a&%71=b", "q=a&q=b",
		"limit=", "limit=0", "limit=101", "limit=2&limit=2", "cursor=", "cursor=x&cursor=y",
		"cursor=bad", "path=anything", "q=a;b",
		"folder=ops", "q=a&folder", "q=a&folder=", "q=a&folder=+", "q=a&folder=+/",
		"q=a&folder=ops&%66older=ops", "q=a&folder=/", "q=a&folder=/ops", "q=a&folder=ops//",
		"q=a&folder=ops//sub", "q=a&folder=ops/../sub", "q=a&folder=./ops", "q=a&folder=ops/.",
		"q=a&folder=.hidden", "q=a&folder=ops/.hidden", "q=a&folder=C:/ops", "q=a&folder=ops%5Csub",
		"q=a&folder=%ff", "q=a&folder=ops%00", "q=a&folder=" + strings.Repeat("a", 16385),
	} {
		resp, body := get(t, ts, memorySourcesURL(c.CollectionID)+"?"+query, nil)
		require.Equal(t, http.StatusUnprocessableEntity, resp.StatusCode, "%s: %s", query, body)
		require.NotContains(t, body, "total")
	}
}

func TestMemorySourcesFolderPagination(t *testing.T) {
	t.Parallel()
	ts, s := newTestServer(t, func(d *api.Deps) { memoryHTTPWatcher(t, d, true) })
	c := sourceCollection(t, s, "notes")
	addMemorySource(t, s, c, "ops-old/a.md", "restore restore canary", true)
	addMemorySource(t, s, c, "ops/a.md", "restore archive", true)
	addMemorySource(t, s, c, "ops/sub/z.md", "restore backup", true)
	s.SetMemoryHealth(c, true)

	endpoint := memorySourcesURL(c.CollectionID) + "?q=restore&limit=1"
	first := getMemorySources(t, ts, endpoint+"&folder=ops/")
	require.Equal(t, 2, first.Total)
	require.Len(t, first.Items, 1)
	require.Equal(t, "ops/a.md", first.Items[0].Path)
	require.NotEmpty(t, first.Next)
	next := endpoint + "&folder=ops&cursor=" + first.Next
	last := getMemorySources(t, ts, next)
	require.Equal(t, 2, last.Total)
	require.Len(t, last.Items, 1)
	require.Equal(t, "ops/sub/z.md", last.Items[0].Path)
	require.Empty(t, last.Next)

	for _, folder := range []string{"", "&folder=ops-old", "&folder=Ops"} {
		resp, body := get(t, ts, endpoint+folder+"&cursor="+first.Next, nil)
		require.Equal(t, http.StatusUnprocessableEntity, resp.StatusCode, body)
		require.NotContains(t, body, "total")
	}
	s.SetMemoryHealth(c, true)
	resp, body := get(t, ts, next, nil)
	require.Equal(t, http.StatusConflict, resp.StatusCode, body)
	require.Contains(t, body, "memory_stale")
}

func TestMemorySourcesPagination(t *testing.T) {
	t.Parallel()
	var now atomic.Int64
	now.Store(1800000000)
	ts, s := newTestServer(t, func(d *api.Deps) {
		d.DocumentCursorNow = func() time.Time { return time.Unix(now.Load(), 0) }
		memoryHTTPWatcher(t, d, true)
		cfg := d.Cfg.Watches[0]
		source, err := filepath.EvalSymlinks(t.TempDir())
		require.NoError(t, err)
		cfg.Name, cfg.Destination, cfg.Source, cfg.Memory = "lab", "/lab", source, "preview"
		ing := &ingest.Ingester{Store: d.Store, Blobs: d.Blobs}
		w, err := ingest.NewWatcher(ing, d.VaultRoot, cfg, d.Gate.MutateContext, nil)
		require.NoError(t, err)
		preview, err := w.PreviewMemory(t.Context())
		require.NoError(t, err)
		cfg.Memory = preview.Activation
		w, err = ingest.NewWatcher(ing, d.VaultRoot, cfg, d.Gate.MutateContext, nil)
		require.NoError(t, err)
		require.NoError(t, w.ActivateMemory(t.Context()))
		d.Cfg.Watches = append(d.Cfg.Watches, cfg)
		d.MemoryWatches[cfg.Name] = w
	})
	c, lab := sourceCollection(t, s, "notes"), sourceCollection(t, s, "lab")
	addMemorySource(t, s, lab, "foreign.md", "restore canary", true)
	s.SetMemoryHealth(lab, true)
	for i := range 21 {
		addMemorySource(t, s, c, fmt.Sprintf("note-%02d.md", i), fmt.Sprintf("restore %d", i), true)
	}
	s.SetMemoryHealth(c, true)
	endpoint := memorySourcesURL(c.CollectionID)
	first := getMemorySources(t, ts, endpoint+"?q=restore")
	require.Len(t, first.Items, 20)
	require.Equal(t, 21, first.Total)
	require.NotEmpty(t, first.Next)
	next := "?q=restore&cursor=" + first.Next
	last := getMemorySources(t, ts, endpoint+next)
	require.Equal(t, 21, last.Total)
	require.Len(t, last.Items, 1)
	require.Equal(t, "note-20.md", last.Items[0].Path)
	require.Empty(t, last.Next)

	_, docBody := get(t, ts, "/api/v1/documents?page_size=1", nil)
	var documents api.DocumentPage
	require.NoError(t, json.Unmarshal([]byte(docBody), &documents))
	require.NotEmpty(t, documents.NextCursor)
	payload, signature, ok := strings.Cut(first.Next, ".")
	require.True(t, ok)
	require.NotEmpty(t, signature)
	replacement := "A"
	if signature[0] == 'A' {
		replacement = "B"
	}
	tampered := payload + "." + replacement + signature[1:]
	for _, invalid := range []string{
		endpoint + "?q=restore&cursor=" + tampered,
		endpoint + "?q=restore&cursor=" + documents.NextCursor,
		endpoint + "?cursor=" + first.Next,
		endpoint + "?q=other&cursor=" + first.Next, endpoint + next + "&limit=1",
		memorySourcesURL(lab.CollectionID) + next,
	} {
		resp, body := get(t, ts, invalid, nil)
		require.Equal(t, http.StatusUnprocessableEntity, resp.StatusCode, body)
		require.NotContains(t, body, "note-")
		require.NotContains(t, body, "canary")
	}
	stale := func() {
		t.Helper()
		resp, body := get(t, ts, endpoint+next, nil)
		require.Equal(t, http.StatusConflict, resp.StatusCode, body)
		require.Contains(t, body, "memory_stale")
		require.NotContains(t, body, "total")
	}
	now.Add(15 * 60)
	stale()
	now.Add(-15 * 60)
	s.SetMemoryHealth(c, false)
	resp, body := get(t, ts, endpoint+next, nil)
	require.Equal(t, http.StatusServiceUnavailable, resp.StatusCode, body)
	s.SetMemoryHealth(c, true)
	stale()
}

func TestMemorySourcesRevokedAccess(t *testing.T) {
	t.Parallel()
	// Change the durable policy after page selection, while the API is
	// signing the continuation. Even page one must be withheld.
	var revoke func()
	s, key := newTestAPIServer(t, func(d *api.Deps) {
		memoryHTTPWatcher(t, d, true)
		d.DocumentCursorNow = func() time.Time {
			if revoke != nil {
				revoke()
				revoke = nil
			}
			return time.Unix(1800000000, 0)
		}
	})
	ctx := t.Context()
	c, policy, err := s.MemoryCollectionByWatch(ctx, "notes")
	require.NoError(t, err)
	addMemorySource(t, s, c, "canary.md", "private content", false)
	addMemorySource(t, s, c, "second.md", "other", false)
	s.SetMemoryHealth(c, true)
	revoke = func() {
		policy.PreviousGeneration = c.Generation
		policy.Exclude = []string{"canary.md", "private.md"}
		c.Generation = testHash("new generation")
		require.NoError(t, s.NarrowMemoryCollection(ctx, policy.PreviousGeneration, c, policy))
	}
	read := func(endpoint string, code int) string {
		t.Helper()
		resp := serveLoopback(ctx, s.Server.Handler(), http.MethodGet, endpoint, map[string]string{"X-Api-Key": key}, nil)
		require.Equal(t, code, resp.Code, resp.Body.String())
		return resp.Body.String()
	}
	denied := read(memorySourcesURL(c.CollectionID)+"?limit=1", http.StatusNotFound)
	require.Nil(t, revoke)
	require.JSONEq(t, read(memorySourcesURL(testMemoryCollectionID), http.StatusNotFound), denied)
	require.NotContains(t, denied, "canary")
	require.NotContains(t, denied, "total")
	requireMemoryCollections(t, read(memoryCollectionsURL, http.StatusOK))
}

func TestMemorySourcesAuditSuspension(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	ts, s := newTestServer(t, func(d *api.Deps) { memoryHTTPWatcher(t, d, true) })
	c := sourceCollection(t, s, "notes")
	s.SetMemoryHealth(c, true)
	dir, err := s.Mkdir(ctx, s.RootID(), "notes")
	require.NoError(t, err)
	plan, err := s.PreviewInitialAudit(ctx, dir.ID, "cli", nil)
	require.NoError(t, err)
	_, err = s.EnableInitialAudit(ctx, plan)
	require.NoError(t, err)
	resp, body := get(t, ts, memorySourcesURL(c.CollectionID), nil)
	require.Equal(t, http.StatusNotFound, resp.StatusCode, body)
	require.Contains(t, body, "memory_unavailable")
	resp, body = get(t, ts, memoryCollectionsURL, nil)
	require.Equal(t, http.StatusOK, resp.StatusCode, body)
	requireMemoryCollections(t, body)
}

func TestMemorySourcesPolicyMismatch(t *testing.T) {
	t.Parallel()
	ts, s := newTestServer(t, func(d *api.Deps) {
		memoryHTTPWatcher(t, d, true)
		d.Cfg.Watches[0].Exclude = []string{"private.md", "canary.md"}
	})
	c := sourceCollection(t, s, "notes")
	addMemorySource(t, s, c, "canary.md", "excluded", false)
	s.SetMemoryHealth(c, true)
	resp, body := get(t, ts, memorySourcesURL(c.CollectionID), nil)
	require.Equal(t, http.StatusNotFound, resp.StatusCode, body)
	require.NotContains(t, body, "canary")
	resp, body = get(t, ts, memoryCollectionsURL, nil)
	require.Equal(t, http.StatusOK, resp.StatusCode, body)
	requireMemoryCollections(t, body)
}
