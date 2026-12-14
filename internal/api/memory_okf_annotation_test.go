package api_test

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/stretchr/testify/require"
	"go.kenn.io/docbank/internal/api"
	"go.kenn.io/docbank/internal/processing"
	"go.kenn.io/docbank/internal/store"
)

func TestMemoryOKFAutomatic(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const raw = "---\ntype: Guide\nstale_after: 1990-01-01\nverified: {by: 'human:a', at: 1990-01-01}\n---\nrestore"
		f := newMemoryReadServer(t, "a.md", raw, nil)
		a := f.obs
		require.NoError(t, f.deps.Store.RecordExtraction(t.Context(), store.ExtractionResult{BlobHash: a.SHA256, Extractor: "plain-text", ExtractorVersion: 2, Status: store.ExtractionOK, Text: raw}))
		var read api.MemoryReadPage
		selection := api.MemorySelection{CollectionID: a.CollectionID, Path: a.Path}
		q := api.MemoryReadRequest{MemorySelection: selection, MaxBytes: 1}
		f.post(t, memoryReadURL, q, &read)
		require.Equal(t, "LQ==", read.DataBase64)
		require.NotNil(t, read.OKF)
		require.Equal(t, "concept", read.OKF.Kind)
		require.Equal(t, "fail", read.OKF.ProfileState)
		require.Subset(t, read.OKF.Findings, []string{"profile.missing_title", "profile.missing_description", "profile.missing_generated"})
		require.Equal(t, "stale", read.OKF.Expiry)
		require.Equal(t, "human-reviewed", read.OKF.RecordedTier)
		require.Equal(t, "unknown", read.OKF.ReviewApplicability)
		for _, suffix := range []string{"", "?q=restore"} {
			resp, body := get(t, f.server, memorySourcesURL(a.CollectionID)+suffix, nil)
			require.Equal(t, http.StatusOK, resp.StatusCode, body)
			var p api.MemorySourcePage
			require.NoError(t, json.Unmarshal([]byte(body), &p))
			require.Len(t, p.Items, 1)
			require.Equal(t, read.OKF, p.Items[0].OKF)
		}
		// Retention protects the original bytes, not the applicability of the review.
		scope := store.MemoryHoldScope{CollectionID: a.CollectionID, VaultID: a.VaultID, Owner: "vault-operator", Eligible: func(ref string) bool { return ref == a.Path }}
		_, err := f.deps.Store.CreateMemoryHold(t.Context(), scope, store.MemoryHoldRequest{Observation: a, Key: "restore-01", Reason: "Restore drill"})
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(f.file, []byte("plain"), 0600))
		_, err = f.watcher.Checkpoint(t.Context(), a.Path, testHash("plain"))
		require.NoError(t, err)
		var now, old api.MemoryReadPage
		f.post(t, memoryReadURL, q, &now)
		require.NotNil(t, now.OKF)
		require.Equal(t, "untyped", now.OKF.Kind)
		require.Empty(t, now.OKF.Status)
		q.Path, q.ContentVersionID, q.LineageID = "", a.ContentVersionID, a.LineageID
		f.post(t, memoryReadURL, q, &old)
		require.Equal(t, a.ContentVersionID, old.Observation.ContentVersionID)
		require.Equal(t, read.DataBase64, old.DataBase64)
		require.NotNil(t, old.OKF)
		require.Equal(t, "stale", old.OKF.Expiry)
		require.Equal(t, "human-reviewed", old.OKF.RecordedTier)
		require.Equal(t, "unknown", old.OKF.ProfileState)
	})
}

type okfReadGate struct {
	*api.OperationGate

	opens int
	after func()
}

func (g *okfReadGate) CaptureContext(ctx context.Context, fn func() error) error {
	g.opens++
	err := g.OperationGate.CaptureContext(ctx, fn)
	if g.after != nil {
		g.after()
	}
	return err
}

func TestMemoryOKFPageBudget(t *testing.T) {
	t.Parallel()
	gate := &okfReadGate{OperationGate: api.NewOperationGate()}
	s, key := newTestAPIServer(t, func(d *api.Deps) {
		memoryHTTPWatcher(t, d, true)
		var err error
		d.Processing, err = processing.NewService(t.Context(), processing.ServiceConfig{Catalog: d.Store, Blobs: d.Blobs, Gate: gate, SpoolDirectory: filepath.Join(d.VaultRoot, "blobs", "tmp")})
		require.NoError(t, err)
	})
	c := sourceCollection(t, s, "notes")
	addMemorySource(t, s, c, "private.md", "restore denied", true)
	for i := range 101 {
		raw := fmt.Sprintf("---\ntype: Guide\n---\nrestore %d", i)
		if i == 0 {
			raw = "---\nbroken: [\n---\nrestore malformed"
		}
		addMemorySource(t, s, c, fmt.Sprintf("a%03d.md", i), raw, true)
	}
	s.SetMemoryHealth(c, true)
	for _, query := range []string{"", "restore"} {
		want, err := s.MemoryPage(t.Context(), store.MemoryScope{MemoryCollection: c, Eligible: func(p string) bool { return p != "private.md" }}, store.MemoryQuery{Text: query, Limit: 100})
		require.NoError(t, err)
		url := memorySourcesURL(c.CollectionID) + "?limit=100"
		if query != "" {
			url += "&q=" + query
		}
		fetch := func() *http.Response {
			return serveLoopback(t.Context(), s.Server.Handler(), http.MethodGet, url, map[string]string{"X-Api-Key": key}, nil).Result()
		}
		gate.opens = 0
		res := fetch()
		require.Equal(t, http.StatusOK, res.StatusCode)
		var page api.MemorySourcePage
		require.NoError(t, json.UnmarshalRead(res.Body, &page))
		require.NoError(t, res.Body.Close())
		require.Equal(t, 20, gate.opens)
		require.Equal(t, 101, page.Total)
		require.NotEmpty(t, page.Next)
		require.Len(t, page.Items, 100)
		size := 0
		for i, item := range page.Items {
			require.Equal(t, want.Items[i].MemoryObservation, item.MemoryObservation)
			require.Equal(t, want.Items[i].Snippet, item.Snippet)
			require.Equal(t, want.Items[i].Readiness, item.Readiness)
			require.NotNil(t, item.OKF)
			b, err := json.Marshal(item.OKF)
			require.NoError(t, err)
			require.LessOrEqual(t, len(b), 1024)
			size += len(b) + len(`,"okf":`)
			switch {
			case i == 0:
				require.Contains(t, item.OKF.Findings, "base.invalid_mapping")
			case i < 20:
				require.Equal(t, "concept", item.OKF.Kind)
			default:
				require.Equal(t, []string{"coverage.budget"}, item.OKF.Findings)
			}
		}
		require.LessOrEqual(t, size, 48<<10)
		url += "&cursor=" + page.Next
		gate.opens = 0
		res = fetch()
		require.Equal(t, http.StatusOK, res.StatusCode)
		var last api.MemorySourcePage
		require.NoError(t, json.UnmarshalRead(res.Body, &last))
		require.NoError(t, res.Body.Close())
		require.Len(t, last.Items, 1)
		require.Equal(t, "a100.md", last.Items[0].Path)
		require.Equal(t, 1, gate.opens)
	}
	// A scan can advance during an otherwise successful blob read.
	gate.after = func() { s.SetMemoryHealth(c, true) }
	r := serveLoopback(t.Context(), s.Server.Handler(), http.MethodGet, memorySourcesURL(c.CollectionID), map[string]string{"X-Api-Key": key}, nil)
	require.Equal(t, http.StatusConflict, r.Code)
	require.NotContains(t, r.Body.String(), "a000.md")
	require.NotContains(t, r.Body.String(), `"total"`)
}

func TestMemoryOKFNoProvider(t *testing.T) {
	t.Parallel()
	spy := &observedProcessingEmbeddingProvider{inner: newProcessingTestEmbeddingProvider(t), started: make(chan struct{})}
	ts, s := newTestServer(t, func(d *api.Deps) {
		memoryHTTPWatcher(t, d, true)
		configureProcessingTestServiceWithEmbeddingProvider(t, spy, false)(d)
	})
	c := sourceCollection(t, s, "notes")
	addMemorySource(t, s, c, "a.md", "---\ntype: Guide\n---\nrestore", true)
	s.SetMemoryHealth(c, true)
	p := getMemorySources(t, ts, memorySourcesURL(c.CollectionID)+"?q=restore")
	require.Len(t, p.Items, 1)
	require.NotNil(t, p.Items[0].OKF)
	require.Equal(t, "concept", p.Items[0].OKF.Kind)
	select {
	case <-spy.started:
		t.Fatal("annotation called the embedding provider")
	default:
	}
}

func TestMemoryOKFSkillOwnership(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newMemoryReadServer(t, "article.md", "---\ntype: Note\nstatus: draft\n---\nbody", nil)
		a := f.obs
		selection := api.MemorySelection{CollectionID: a.CollectionID, Path: a.Path}
		q := api.MemoryReadRequest{MemorySelection: selection, MaxBytes: 1}
		check := func(want string) {
			t.Helper()
			var p api.MemoryReadPage
			f.post(t, memoryReadURL, q, &p)
			require.NotNil(t, p.OKF)
			require.Equal(t, want, p.OKF.ProfileState)
			require.Equal(t, "draft", p.OKF.Status)
			if want != "fail" {
				require.Empty(t, p.OKF.Findings)
			}
		}
		check("fail")
		// An unobserved entry cannot exempt other notes. The lookup cannot
		// capture it, and a later checkpoint applies only to current reads.
		file := filepath.Join(filepath.Dir(f.file), "SKILL.md")
		require.NoError(t, os.WriteFile(file, []byte("skill"), 0600))
		check("unknown")
		_, err := f.deps.Store.MemoryObservation(t.Context(), a.CollectionID, "SKILL.md")
		require.ErrorIs(t, err, store.ErrNotFound)
		_, err = f.watcher.Checkpoint(t.Context(), "SKILL.md", testHash("skill"))
		require.NoError(t, err)
		check("exempt")
		q.Path, q.ContentVersionID, q.LineageID = "", a.ContentVersionID, a.LineageID
		check("unknown")
		q.Path, q.ContentVersionID, q.LineageID = a.Path, "", ""
		require.NoError(t, os.Remove(file))
		check("unknown")
	})
}

func TestMemoryOKFPageBytes(t *testing.T) {
	t.Parallel()
	gate := &okfReadGate{OperationGate: api.NewOperationGate()}
	ts, s := newTestServer(t, func(d *api.Deps) {
		memoryHTTPWatcher(t, d, true)
		var err error
		d.Processing, err = processing.NewService(t.Context(), processing.ServiceConfig{Catalog: d.Store, Blobs: d.Blobs, Gate: gate, SpoolDirectory: filepath.Join(d.VaultRoot, "blobs", "tmp")})
		require.NoError(t, err)
	})
	c := sourceCollection(t, s, "notes")
	raw := strings.Repeat("x", 4<<20)
	for i, body := range []string{raw + "x", raw, raw, "one more"} {
		addMemorySource(t, s, c, fmt.Sprintf("z%d.md", i), body, false)
	}
	s.SetMemoryHealth(c, true)
	p := getMemorySources(t, ts, memorySourcesURL(c.CollectionID))
	require.Len(t, p.Items, 4)
	require.Equal(t, 2, gate.opens)
	for i, item := range p.Items {
		require.NotNil(t, item.OKF)
		if i == 0 || i == 3 {
			require.Contains(t, item.OKF.Findings, "coverage.budget")
		} else {
			require.Equal(t, "untyped", item.OKF.Kind)
		}
	}
}
