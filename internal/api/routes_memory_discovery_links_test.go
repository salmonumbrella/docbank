package api_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"go.kenn.io/docbank/internal/api"
)

const discoveryLinksURL = "/api/v1/memory/links"

func TestMemoryDiscoveryLinkBoundariesHTTP(t *testing.T) {
	t.Parallel()
	ts, s, c := discoveryServer(t, nil)
	src := addMemorySource(t, s, c, "a.md", "[dup](guide.md#Dup) [[Title]] [late][id]\n\n~~~\n[[fake]]\n~~~\n\n"+strings.Repeat("z", 300<<10)+"\n\n[id]: guide.md\n", true)
	dst := addMemorySource(t, s, c, "guide.md", "---\ntitle: Title\n---\n# Dup\n# Dup", true)
	hidden := addMemorySource(t, s, c, "private.md", "---\ntitle: Title\n---\n[secret](guide.md)", true)
	s.SetMemoryHealth(c, true)
	q := api.ListMemoryLinksRequest{CollectionID: c.CollectionID, Direction: "from", LineageID: src.LineageID, Limit: 1}
	denied := q
	denied.LineageID = hidden.LineageID
	checkDiscoveryAccess(t, ts, discoveryLinksURL, q, denied)
	got := discoveryRead[api.ListMemoryLinksReport](t, ts, discoveryLinksURL, q)
	require.Equal(t, 3, got.Occurrences)
	require.Len(t, got.Items, 1)
	require.Equal(t, "ambiguous", got.Items[0].Status)
	require.Nil(t, got.Items[0].Target)
	require.True(t, got.Truncated)
	require.NotEmpty(t, got.NextCursor)
	q.Cursor = got.NextCursor
	q.SourceKind = "note"
	discoveryPost(t, ts, discoveryLinksURL, q, 422)
	q.SourceKind = ""
	discoveryPost(t, ts, discoveryQueryURL, api.QueryMemoryRequest{CollectionID: c.CollectionID, Mode: "note", Limit: 1, Cursor: q.Cursor}, 422)
	for i := range 2 {
		page := discoveryRead[api.ListMemoryLinksReport](t, ts, discoveryLinksURL, q)
		require.Equal(t, 3, page.Occurrences)
		require.Len(t, page.Items, 1)
		require.Equal(t, src, page.Items[0].Source)
		require.Equal(t, &dst, page.Items[0].Target)
		require.Equal(t, i == 0, page.Truncated)
		q.Cursor = page.NextCursor
	}
	require.Empty(t, q.Cursor)
	q.Direction, q.LineageID = "to", dst.LineageID
	reverse := discoveryRead[api.ListMemoryLinksReport](t, ts, discoveryLinksURL, q)
	require.Equal(t, 1, reverse.ReferringNotes)
	require.Equal(t, 2, reverse.Occurrences)
	replacement := replaceDiscoveryLineage(t, s, c, dst)
	discoveryPost(t, ts, discoveryLinksURL, q, 404)
	q.LineageID = src.LineageID
	q.Direction = "from"
	q.Cursor = got.NextCursor
	discoveryPost(t, ts, discoveryLinksURL, q, 409)
	q.Direction, q.LineageID, q.Cursor = "to", replacement.LineageID, ""
	again := discoveryRead[api.ListMemoryLinksReport](t, ts, discoveryLinksURL, q)
	require.Equal(t, 2, again.Occurrences)
	require.Equal(t, &replacement, again.Items[0].Target)
}

func TestMemoryDiscoveryLinksResponseLimit(t *testing.T) {
	t.Parallel()
	ts, s, c := discoveryServer(t, nil)
	src := addMemorySource(t, s, c, "a.md", strings.Repeat("[text][big] ", 100)+"\n\n[big]: "+strings.Repeat("a", 12000)+".md\n", true)
	s.SetMemoryHealth(c, true)
	q := api.ListMemoryLinksRequest{CollectionID: c.CollectionID, Direction: "from", LineageID: src.LineageID, Limit: 100}
	discoveryPost(t, ts, discoveryLinksURL, q, 413)
	q.Limit = 1
	got := discoveryRead[api.ListMemoryLinksReport](t, ts, discoveryLinksURL, q)
	require.Equal(t, 100, got.Occurrences)
	require.Len(t, got.Items, 1)
}
