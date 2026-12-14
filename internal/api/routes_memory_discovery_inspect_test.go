package api_test

import (
	"os"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/stretchr/testify/require"

	"go.kenn.io/docbank/internal/api"
)

const discoveryInspectURL = "/api/v1/memory/citations/inspect"

func TestMemoryDiscoveryLabelIdentityHTTP(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const raw = "---\r\nsources: [{id: a, resource: R}, {id: b, resource: X}]\r\n---\r\né[^a] [^A]"
		f := newMemoryReadServer(t, "a.md", raw, nil)
		q := api.InspectMemoryCitationsRequest{CollectionID: f.obs.CollectionID, LineageID: f.obs.LineageID}
		denied := q
		denied.LineageID = testMemoryCollectionID
		checkDiscoveryAccess(t, f.server, discoveryInspectURL, q, denied)
		first := discoveryRead[api.InspectMemoryCitationsReport](t, f.server, discoveryInspectURL, q)
		require.Equal(t, f.obs, first.Observation)
		require.Equal(t, q, first.InspectMemoryCitationsRequest)
		require.Equal(t, "Support unchecked", first.Support)
		require.NotEmpty(t, first.Syntax)
		require.Len(t, first.Labels, 2)
		require.Equal(t, []int{0}, first.Labels[0].SourceIndices)
		span := first.Labels[0].Spans[0]
		require.Equal(t, "[^a]", raw[span.Start:span.End])
		require.Equal(t, "unmatched", first.Labels[1].Status)
		revised := "---\nsources: [{id: b, resource: X}, {id: a, resource: R}]\n---\nchanged [^a]"
		require.NoError(t, os.WriteFile(f.file, []byte(revised), 0600))
		discoveryPost(t, f.server, discoveryInspectURL, q, 409)
		obs, err := f.watcher.Checkpoint(t.Context(), f.obs.Path, testHash(revised))
		require.NoError(t, err)
		require.NotEqual(t, f.obs.ContentVersionID, obs.ContentVersionID)
		q.LineageID = obs.LineageID
		next := discoveryRead[api.InspectMemoryCitationsReport](t, f.server, discoveryInspectURL, q)
		require.Equal(t, obs, next.Observation)
		require.Len(t, next.Labels, 1)
		require.Equal(t, []int{1}, next.Labels[0].SourceIndices)
		require.Equal(t, "R", next.Labels[0].Resource)
		require.NotEqual(t, span, next.Labels[0].Spans[0])
		require.NoError(t, os.Remove(f.file))
		discoveryPost(t, f.server, discoveryInspectURL, q, 404)
	})
}

func TestMemoryDiscoveryInspectFailureHTTP(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		raw    string
		status int
	}{{"---\nsources: [\n---\n[^a]", 422}, {strings.Repeat("[^a]", 4097), 413}} {
		synctest.Test(t, func(t *testing.T) {
			f := newMemoryReadServer(t, "a.md", tc.raw, nil)
			discoveryPost(t, f.server, discoveryInspectURL, api.InspectMemoryCitationsRequest{CollectionID: f.obs.CollectionID, LineageID: f.obs.LineageID}, tc.status)
		})
	}
}
