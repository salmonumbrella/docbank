package api_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	"go.kenn.io/docbank/document"
	"go.kenn.io/docbank/internal/api"
	"go.kenn.io/docbank/internal/store"
)

const discoveryQueryURL = "/api/v1/memory/query"

type discoveryEmbeddingSpy struct {
	processingTestEmbeddingProvider

	calls atomic.Int64
}

func (s *discoveryEmbeddingSpy) Embed(ctx context.Context, in []document.EmbeddingInput, a document.EmbeddingAuthorization) (document.EmbeddingResult, error) {
	s.calls.Add(1)
	return s.processingTestEmbeddingProvider.Embed(ctx, in, a)
}

func TestMemoryDiscoveryQueryLocal(t *testing.T) {
	t.Parallel()
	spy := &discoveryEmbeddingSpy{processingTestEmbeddingProvider: newProcessingTestEmbeddingProvider(t)}
	ts, s, c := discoveryServer(t, configureProcessingTestServiceWithEmbeddingProvider(t, spy, true))
	for i, tail := range []string{"---\nBody", ""} {
		addMemorySource(t, s, c, fmt.Sprintf("%d.md", i), "---\nprivate_key: HEADER_CANARY\n"+tail, true)
	}
	q := api.QueryMemoryRequest{CollectionID: c.CollectionID, Mode: "note"}
	discoveryPost(t, ts, discoveryQueryURL, q, 503)
	s.SetMemoryHealth(c, true)
	checkDiscoveryAccess(t, ts, discoveryQueryURL, q, api.QueryMemoryRequest{CollectionID: testMemoryCollectionID, Mode: "note"})
	for _, mode := range []string{"metadata", "body", "note", "count", "path", "aggregate"} {
		q.Mode = mode
		if mode == "aggregate" {
			q.By = "folder"
		}
		got := discoveryRead[api.QueryMemoryReport](t, ts, discoveryQueryURL, q)
		require.Equal(t, 2, got.Total, mode)
		require.Equal(t, "indexed", got.Coverage)
		require.Equal(t, c.CollectionID, got.CollectionID)
		require.Equal(t, mode, got.Mode)
		require.Zero(t, spy.calls.Load())
	}
	for _, field := range []string{`"filters":{"x":"a","x":"b"}`, `"okf_filters":{"status":"a","status":"b"}`, `"okf_filters":{"superseded":"1"}`, `"okf_filters":{"unknown":"x"}`, `"filters":null`, `"path":null`, `"path":""`, `"folder":""`, `"limit":0`, `"limit":101`, `"limit":null`, `"cursor":""`, `"fuzzy":true`, `"text":42`} {
		raw := fmt.Sprintf(`{"collection_id":%q,"mode":"note",%s}`, c.CollectionID, field)
		checkInvalidDiscoveryJSON(t, ts, discoveryQueryURL, raw)
	}
}

func TestMemoryDiscoveryQueryExpiry(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 13, 23, 59, 59, 123, time.UTC)
	var delta atomic.Int64
	ts, s, c := discoveryServer(t, func(d *api.Deps) {
		d.DocumentCursorNow = func() time.Time { return start.Add(time.Duration(delta.Load())) }
	})
	for i, date := range []string{"2026-12-10", "2026-12-11", "2026-12-14"} {
		addMemorySource(t, s, c, fmt.Sprintf("%d.md", i), "---\ntype: Note\nstatus: draft\nstale_after: "+date+"\n---\nBody", true)
	}
	s.SetMemoryHealth(c, true)
	q := api.QueryMemoryRequest{CollectionID: c.CollectionID, Mode: "note", Limit: 1, OKFFilters: map[string]string{"expiry": "expired", "status": "draft"}}
	first := discoveryRead[api.QueryMemoryReport](t, ts, discoveryQueryURL, q)
	require.Equal(t, 2, first.Total)
	require.Equal(t, start, first.AsOf)
	require.True(t, first.Truncated)
	require.NotEmpty(t, first.NextCursor)
	q.Cursor = first.NextCursor
	q.OKFFilters = map[string]string{"status": "draft", "expiry": "stale"}
	delta.Store(int64(2 * time.Second))
	second := discoveryRead[api.QueryMemoryReport](t, ts, discoveryQueryURL, q)
	require.Equal(t, first.AsOf, second.AsOf)
	require.Equal(t, 2, second.Total)
	require.Len(t, second.Items, 1)
	require.Equal(t, "1.md", second.Items[0].Path)
	require.Empty(t, second.NextCursor)
	require.False(t, second.Truncated)
	for _, change := range []func(*api.QueryMemoryRequest){
		func(q *api.QueryMemoryRequest) { q.Cursor += "x" },
		func(q *api.QueryMemoryRequest) { q.Limit++ },
		func(q *api.QueryMemoryRequest) { q.OKFFilters = nil },
		func(q *api.QueryMemoryRequest) { q.Mode = "metadata" },
	} {
		altered := q
		change(&altered)
		discoveryPost(t, ts, discoveryQueryURL, altered, 422)
	}
	delta.Store(int64(15 * time.Minute))
	discoveryPost(t, ts, discoveryQueryURL, q, 409)
	q.Cursor = ""
	fresh := discoveryRead[api.QueryMemoryReport](t, ts, discoveryQueryURL, q)
	require.Equal(t, 3, fresh.Total)
	require.Equal(t, start.Add(15*time.Minute), fresh.AsOf)
	q.Cursor = fresh.NextCursor
	s.SetMemoryHealth(c, false)
	discoveryPost(t, ts, discoveryQueryURL, q, 503)
	s.SetMemoryHealth(c, true)
	resumed := discoveryRead[api.QueryMemoryReport](t, ts, discoveryQueryURL, q)
	require.Equal(t, fresh.Total, resumed.Total)
	require.Equal(t, fresh.AsOf, resumed.AsOf)
}

func TestMemoryDiscoveryQueryRevokedDuringRead(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		gate := &pausedCitationGate{OperationGate: api.NewOperationGate(), entered: make(chan struct{}), resume: make(chan struct{})}
		f := newMemoryReadServer(t, "a.md", "private excerpt", gate)
		q := api.QueryMemoryRequest{CollectionID: f.obs.CollectionID, Mode: "note"}
		done := make(chan struct{})
		var response *http.Response
		var body string
		var err error
		go func() {
			defer close(done)
			response, body, err = try(t, f.server, http.MethodPost, discoveryQueryURL, nil, q)
		}()
		select {
		case <-done:
			t.Fatalf("request finished before the original read: %v %s", err, body)
		case <-gate.entered:
		}
		delete(f.deps.MemoryWatches, "notes")
		close(gate.resume)
		<-done
		require.NoError(t, err)
		require.Equal(t, 404, response.StatusCode, body)
		for _, s := range []string{"total", "items", "private excerpt", f.obs.Path, f.obs.SHA256, f.obs.ContentVersionID} {
			require.NotContains(t, body, s)
		}
	})
}

func TestMemoryDiscoveryQueryContinuationBudget(t *testing.T) {
	t.Parallel()
	ts, s, c := discoveryServer(t, nil)
	text := strings.Repeat("x", (16<<10)-128)
	addMemorySource(t, s, c, "a.md", text+" A", true)
	addMemorySource(t, s, c, "b.md", text+" B", true)
	s.SetMemoryHealth(c, true)
	q := api.QueryMemoryRequest{CollectionID: c.CollectionID, Mode: "note", Text: text, Limit: 2}
	got := discoveryRead[api.QueryMemoryReport](t, ts, discoveryQueryURL, q)
	require.Equal(t, 2, got.Total)
	q.Limit = 1
	discoveryPost(t, ts, discoveryQueryURL, q, 413)
}

func TestMemoryDiscoveryPopulationHTTP(t *testing.T) {
	t.Parallel()
	ts, s, c := discoveryServer(t, nil)
	addMemorySource(t, s, c, "private.md", "HEADER_CANARY", true)
	skipDiscoveryIndex(t, s, addMemorySource(t, s, c, "skipped.md", "unsearchable", false))
	first := addMemorySource(t, s, c, "a.md", "---\ntype: Note\ntitle: MetadataOnly\nflag: 'true'\n---\nText", true)
	// Many distinct observations can share one original and extraction.
	ctx := t.Context()
	run, err := s.BeginIngest(ctx, "watch", c.WatchName)
	require.NoError(t, err)
	const text = "---\nflag: true\n---\nRepeated"
	hash, size, err := s.Blobs.WriteContext(ctx, strings.NewReader(text))
	require.NoError(t, err)
	seed := func(i int) {
		t.Helper()
		name := fmt.Sprintf("n%04d.md", i)
		dir := "ops"
		if i%2 == 1 {
			dir = "ops2"
		}
		ref := dir + "/" + name
		_, _, err := s.IngestMemoryFileExactTagged(ctx, run, s.RootID(), name, hash, size, "text/plain", ref, "", nil, store.MemoryCapture{
			CollectionID: c.CollectionID, Generation: c.Generation, ObservedAt: first.ObservedAt, IdentityDigest: testHash(ref), Checkpoint: true,
		})
		require.NoError(t, err)
	}
	seed(0)
	seed(1)
	require.NoError(t, s.RecordExtraction(ctx, store.ExtractionResult{BlobHash: hash, Extractor: "plain-text", ExtractorVersion: 2, Status: store.ExtractionOK, Text: text}))
	s.SetMemoryHealth(c, true)
	checkDiscoveryFilters(t, ts, c)
	for i := 2; i < 4096; i++ {
		seed(i)
	}
	q := api.QueryMemoryRequest{CollectionID: c.CollectionID, Mode: "note"}
	page := discoveryRead[api.QueryMemoryReport](t, ts, discoveryQueryURL, q)
	require.Equal(t, 4097, page.Total)
	require.Len(t, page.Items, 20)
	require.Equal(t, first, page.Items[0].MemoryObservation)
	require.NotEmpty(t, page.NextCursor)
	q.Cursor = page.NextCursor
	next := discoveryRead[api.QueryMemoryReport](t, ts, discoveryQueryURL, q)
	require.Equal(t, 4097, next.Total)
	require.Len(t, next.Items, 20)
	require.Equal(t, "ops/n0038.md", next.Items[0].Path)
	replaceDiscoveryLineage(t, s, c, first)
	discoveryPost(t, ts, discoveryQueryURL, q, 409)
}

func checkDiscoveryFilters(t *testing.T, ts *httptest.Server, c store.MemoryCollection) {
	t.Helper()
	for _, name := range []string{"unknown.md", "private.md", "skipped.md"} {
		discoveryPost(t, ts, discoveryQueryURL, api.QueryMemoryRequest{CollectionID: c.CollectionID, Mode: "note", Path: name}, 404)
	}
	for _, tc := range []struct {
		q     api.QueryMemoryRequest
		total int
	}{
		{api.QueryMemoryRequest{Mode: "count", Folder: "ops/"}, 1},
		{api.QueryMemoryRequest{Mode: "count", Filters: map[string]string{"flag": "true"}}, 1},
		{api.QueryMemoryRequest{Mode: "metadata", Text: "MetadataOnly"}, 1},
		{api.QueryMemoryRequest{Mode: "body", Text: "MetadataOnly"}, 0},
		{api.QueryMemoryRequest{Mode: "path", Text: "ab.md", Fuzzy: true}, 0},
	} {
		tc.q.CollectionID = c.CollectionID
		got := discoveryRead[api.QueryMemoryReport](t, ts, discoveryQueryURL, tc.q)
		require.Equal(t, tc.total, got.Total)
		if tc.q.Fuzzy {
			require.Zero(t, got.ExactTotal)
			require.Len(t, got.Suggestions, 1)
			require.Equal(t, "a.md", got.Suggestions[0].Path)
		}
	}
}
