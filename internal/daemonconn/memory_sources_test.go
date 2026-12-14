package daemonconn

import (
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.kenn.io/docbank/internal/api"
)

func memoryDiscoveryClient(t *testing.T, path string, query url.Values, result any) *Connection {
	t.Helper()
	req, _ := memoryHoldFixture()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodGet, r.Method)
		assert.Equal(t, "synthetic-key", r.Header.Get("X-Api-Key"))
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/api/v1/vault" {
			assert.NoError(t, json.MarshalWrite(w, api.VaultIdentity{VaultID: req.Observation.VaultID}))
			return
		}
		assert.Equal(t, path, r.URL.Path)
		assert.Equal(t, query, r.URL.Query())
		assert.NoError(t, json.MarshalWrite(w, result))
	}))
	t.Cleanup(server.Close)
	return New(server.URL, "synthetic-key")
}

func TestMemoryCollections(t *testing.T) {
	req, _ := memoryHoldFixture()
	ref := api.MemoryCollectionRef{CollectionID: req.Observation.CollectionID, VaultID: req.Observation.VaultID}
	for _, tc := range []struct {
		name  string
		items []api.MemoryCollectionRef
		valid bool
	}{
		{"empty", []api.MemoryCollectionRef{}, true},
		{"enrolled", []api.MemoryCollectionRef{ref}, true},
		{"duplicate", []api.MemoryCollectionRef{ref, ref}, false},
		{"bad ID", []api.MemoryCollectionRef{{CollectionID: "alias", VaultID: ref.VaultID}}, false},
		{"wrong vault", []api.MemoryCollectionRef{{CollectionID: ref.CollectionID, VaultID: req.Observation.LineageID}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			want := api.MemoryCollectionPage{Items: tc.items}
			c := memoryDiscoveryClient(t, "/api/v1/memory/collections", url.Values{}, want)
			got, err := c.MemoryCollections(t.Context())
			if tc.valid {
				require.NoError(t, err)
				require.Equal(t, want, got)
			} else {
				require.True(t, IsResponseDecodeError(err))
				require.Zero(t, got)
			}
		})
	}
}

func TestMemorySources(t *testing.T) {
	req, _ := memoryHoldFixture()
	o := req.Observation
	path := "/api/v1/memory/collections/" + o.CollectionID + "/sources"
	page := api.MemorySourcePage{Items: []api.MemorySource{}, CaptureMode: "native", CompleteAsOf: o.ObservedAt}
	c := memoryDiscoveryClient(t, path, url.Values{"limit": {"20"}}, page)
	got, err := c.MemorySources(t.Context(), o.CollectionID, "", "", 0)
	require.NoError(t, err)
	require.Equal(t, page, got)

	page.Items = []api.MemorySource{{MemoryObservation: o, Readiness: "ready", Snippet: "restore"}}
	page.Total = 3
	page.Next = "new.token"
	query := url.Values{"limit": {"1"}, "q": {"restore & drills"}, "cursor": {"old.token"}}
	c = memoryDiscoveryClient(t, path, query, page)
	got, err = c.MemorySources(t.Context(), o.CollectionID, "restore & drills", "old.token", 1)
	require.NoError(t, err)
	require.Equal(t, page, got)

	const folder = "ops/a,b + cafe\u0301"
	query.Set("folder", folder)
	page.Items[0].Path = folder + "/sub/restore.md"
	c = memoryDiscoveryClient(t, path, query, page)
	got, err = c.SearchMemoryFolder(t.Context(), o.CollectionID, "restore & drills", folder+"/", "old.token", 1)
	require.NoError(t, err)
	require.Equal(t, page, got)
}

func TestMemorySourcesFolderRejectsBadRequest(t *testing.T) {
	req, _ := memoryHoldFixture()
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected request %s", r.URL)
	}))
	t.Cleanup(server.Close)
	c := New(server.URL, "synthetic-key")
	for _, tc := range []struct{ q, folder string }{
		{"", "ops"}, {"  ", "ops"}, {"bad\x00query", "ops"}, {"\xff", "ops"}, {strings.Repeat("a", 8193), "ops"},
		{"restore", ""}, {"restore", "  "}, {"restore", "/"}, {"restore", "ops/.."}, {"restore", ".hidden"},
	} {
		got, err := c.SearchMemoryFolder(t.Context(), req.Observation.CollectionID, tc.q, tc.folder, "", 0)
		require.Error(t, err)
		require.Zero(t, got)
	}
}

func TestMemorySourcesFolderRejectsBadPage(t *testing.T) {
	req, _ := memoryHoldFixture()
	o := req.Observation
	const folder = "ops/cafe\u0301"
	query := url.Values{"limit": {"20"}, "q": {"restore"}, "folder": {folder}}
	for _, tc := range []struct{ path, snippet string }{
		{"ops/cafe\u0301-old", "restore"},
		{"Ops/cafe\u0301", "restore"},
		{"ops/café", "restore"},
		{"other", "restore"},
		{folder, strings.Repeat("é", 241)},
	} {
		o.Path = tc.path + "/denied-canary.md"
		page := api.MemorySourcePage{
			Items:       []api.MemorySource{{MemoryObservation: o, Readiness: "ready", Snippet: tc.snippet}},
			CaptureMode: "native", CompleteAsOf: o.ObservedAt, Total: 1,
		}
		c := memoryDiscoveryClient(t, "/api/v1/memory/collections/"+o.CollectionID+"/sources", query, page)
		got, err := c.SearchMemoryFolder(t.Context(), o.CollectionID, "restore", folder, "", 0)
		require.True(t, IsResponseDecodeError(err), "%s: %v", tc.path, err)
		require.NotContains(t, err.Error(), "denied-canary")
		require.Zero(t, got)
	}
}

func TestMemorySourcesRejectBadPage(t *testing.T) {
	req, hold := memoryHoldFixture()
	o := req.Observation
	for name, change := range map[string]func(*api.MemorySourcePage){
		"wrong vault":         func(p *api.MemorySourcePage) { p.Items[0].VaultID = hold.ID },
		"wrong collection":    func(p *api.MemorySourcePage) { p.Items[0].CollectionID = hold.ID },
		"bad version":         func(p *api.MemorySourcePage) { p.Items[0].ContentVersionID = "x" },
		"bad lineage":         func(p *api.MemorySourcePage) { p.Items[0].LineageID = "x" },
		"bad node":            func(p *api.MemorySourcePage) { p.Items[0].NodeID = 0 },
		"bad digest":          func(p *api.MemorySourcePage) { p.Items[0].SHA256 = strings.Repeat("A", 64) },
		"negative size":       func(p *api.MemorySourcePage) { p.Items[0].Size = -1 },
		"host path":           func(p *api.MemorySourcePage) { p.Items[0].Path = "/denied-canary.md" },
		"hidden":              func(p *api.MemorySourcePage) { p.Items[0].Path = ".hidden/denied-canary.md" },
		"non markdown":        func(p *api.MemorySourcePage) { p.Items[0].Path = "denied-canary.txt" },
		"missing observed":    func(p *api.MemorySourcePage) { p.Items[0].ObservedAt = time.Time{} },
		"missing scan":        func(p *api.MemorySourcePage) { p.CompleteAsOf = time.Time{} },
		"non UTC scan":        func(p *api.MemorySourcePage) { p.CompleteAsOf = o.ObservedAt.In(time.FixedZone("test", 3600)) },
		"unknown mode":        func(p *api.MemorySourcePage) { p.CaptureMode = "suspended" },
		"readiness":           func(p *api.MemorySourcePage) { p.Items[0].Readiness = "not_current" },
		"unsolicited snippet": func(p *api.MemorySourcePage) { p.Items[0].Snippet = "denied-canary" },
		"short total":         func(p *api.MemorySourcePage) { p.Total = 0 },
		"missing next":        func(p *api.MemorySourcePage) { p.Total = 2 },
		"bad continuation":    func(p *api.MemorySourcePage) { p.Next = "denied-canary" },
		"duplicate lineage": func(p *api.MemorySourcePage) {
			p.Total++
			p.Items = append(p.Items, p.Items[0])
			p.Items[1].Path = "z.md"
		},
	} {
		t.Run(name, func(t *testing.T) {
			page := api.MemorySourcePage{Items: []api.MemorySource{{MemoryObservation: o, Readiness: "pending"}}, CaptureMode: "native", CompleteAsOf: o.ObservedAt, Total: 1}
			change(&page)
			c := memoryDiscoveryClient(t, "/api/v1/memory/collections/"+o.CollectionID+"/sources", url.Values{"limit": {"20"}}, page)
			got, err := c.MemorySources(t.Context(), o.CollectionID, "", "", 20)
			require.True(t, IsResponseDecodeError(err), "%v", err)
			require.NotContains(t, err.Error(), "denied-canary")
			require.Zero(t, got)
		})
	}
}
