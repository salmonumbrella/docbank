package api_test

import (
	"context"
	"errors"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"go.kenn.io/docbank/internal/api"
	"go.kenn.io/docbank/internal/processing"
	"go.kenn.io/docbank/internal/store"
)

const discoveryFindURL = "/api/v1/memory/citations/find"

type discoveryReadGate struct {
	*api.OperationGate

	fail atomic.Bool
}

func (g *discoveryReadGate) CaptureContext(ctx context.Context, fn func() error) error {
	if g.fail.Load() {
		return errors.New("HEADER_CANARY")
	}
	return g.OperationGate.CaptureContext(ctx, fn)
}

func TestMemoryDiscoveryReverseRebuildHTTP(t *testing.T) {
	t.Parallel()
	gate := &discoveryReadGate{OperationGate: api.NewOperationGate()}
	var deps api.Deps
	ts, s, c := discoveryServer(t, func(d *api.Deps) {
		var err error
		d.Processing, err = processing.NewService(t.Context(), processing.ServiceConfig{Catalog: d.Store, Blobs: d.Blobs, Gate: gate, SpoolDirectory: filepath.Join(d.VaultRoot, "blobs", "tmp")})
		require.NoError(t, err)
		deps = *d
	})
	const text = "---\nsources: {id: x, resource: R}\n---\n[^x] [^x] [^other]"
	a := addMemorySource(t, s, c, "a.md", text, false)
	skipDiscoveryIndex(t, s, a)
	addMemorySource(t, s, c, "private.md", text+" [^hidden]", true)
	addMemorySource(t, s, c, "index.md", text+" [^reserved]", true)
	s.SetMemoryHealth(c, true)
	q := api.FindMemoryCitationsRequest{CollectionID: c.CollectionID, Resource: "R", Limit: 1}
	denied := q
	denied.CollectionID = testMemoryCollectionID
	checkDiscoveryAccess(t, ts, discoveryFindURL, q, denied)
	first := discoveryRead[api.FindMemoryCitationsReport](t, ts, discoveryFindURL, q)
	require.True(t, first.Complete)
	require.Equal(t, new(1), first.Total)
	require.Len(t, first.Items, 1)
	require.Equal(t, a, first.Items[0].MemoryObservation)
	require.Equal(t, "not_indexed", first.Items[0].Reason)
	require.Equal(t, 2, first.Items[0].Count)
	require.True(t, first.Truncated)
	require.NotEmpty(t, first.NextCursor)
	q.Cursor = first.NextCursor
	q.Resource = "R/"
	discoveryPost(t, ts, discoveryFindURL, q, 422)
	q.Resource = "R"
	second := discoveryRead[api.FindMemoryCitationsReport](t, ts, discoveryFindURL, q)
	require.Empty(t, second.Items)
	require.Len(t, second.Diagnostics, 1)
	require.Equal(t, "unmatched", second.Diagnostics[0].Status)
	require.Empty(t, second.NextCursor)
	gate.fail.Store(true)
	discoveryPost(t, ts, discoveryFindURL, q, 409)
	q.Cursor = ""
	partial := discoveryRead[api.FindMemoryCitationsReport](t, ts, discoveryFindURL, q)
	require.False(t, partial.Complete)
	require.Nil(t, partial.Total)
	require.Empty(t, partial.Items)
	require.Equal(t, []string{"unavailable"}, partial.Reasons)
	gate.fail.Store(false)
	s.SetMemoryHealth(c, false)
	discoveryPost(t, ts, discoveryFindURL, q, 503)
	s.SetMemoryHealth(c, true)
	revised := "---\nsources: {id: x, resource: R/}\n---\n[^x]"
	hash, size, err := s.Blobs.WriteContext(t.Context(), strings.NewReader(revised))
	require.NoError(t, err)
	_, _, changed, b, err := s.SyncMemoryContent(t.Context(), c.WatchName, a.Path, hash, size, "text/plain", store.MemoryCapture{
		CollectionID: c.CollectionID, Generation: c.Generation, IdentityDigest: testHash(a.Path), ObservedAt: a.ObservedAt.Add(time.Second), Checkpoint: true,
	})
	require.NoError(t, err)
	require.True(t, changed)
	restart := func(d api.Deps) *httptest.Server {
		server := api.NewServer(d)
		t.Cleanup(server.Close)
		next := httptest.NewServer(server.Handler())
		t.Cleanup(next.Close)
		next.Client().Transport = &apiKeyTransport{key: d.Cfg.Server.APIKey, next: next.Client().Transport}
		return next
	}
	next := restart(deps)
	old := discoveryRead[api.FindMemoryCitationsReport](t, next, discoveryFindURL, q)
	require.Equal(t, new(0), old.Total)
	require.Empty(t, old.Diagnostics)
	q.Resource = "R/"
	current := discoveryRead[api.FindMemoryCitationsReport](t, next, discoveryFindURL, q)
	require.Len(t, current.Items, 1)
	require.Equal(t, b, current.Items[0].MemoryObservation)
	scope := store.MemoryScope{MemoryCollection: c, Eligible: func(name string) bool { return name == b.Path }}
	require.NoError(t, s.ReconcileMemoryPresence(t.Context(), scope, store.WatchPresenceScan{ListedDirs: []string{""}}, []store.MemoryObservation{b}, b.ObservedAt.Add(time.Minute)))
	retired := discoveryRead[api.FindMemoryCitationsReport](t, next, discoveryFindURL, q)
	require.Equal(t, new(0), retired.Total)
	require.Empty(t, retired.Items)
	deps.MemoryWatches = nil
	discoveryPost(t, restart(deps), discoveryFindURL, q, 404)
}
