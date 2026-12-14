package daemonconn

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.kenn.io/docbank/internal/api"
)

type discoveryCase struct {
	Path    string         `json:"path"`
	Request jsontext.Value `json:"request"`
	Report  jsontext.Value `json:"report"`
}

func TestMemoryDiscoveryRequests(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("testdata/memory_discovery.json")
	require.NoError(t, err)
	var cases []discoveryCase
	require.NoError(t, json.Unmarshal(raw, &cases))
	require.Len(t, cases, 4)
	testDiscoveryOperation(t, cases[0], (*Connection).QueryMemory)
	testDiscoveryOperation(t, cases[1], (*Connection).ListMemoryLinks)
	testDiscoveryOperation(t, cases[2], (*Connection).InspectMemoryCitations)
	testDiscoveryOperation(t, cases[3], (*Connection).FindMemoryCitations)
}

func testDiscoveryOperation[Q, R any](t *testing.T, tc discoveryCase, call func(*Connection, context.Context, Q) (R, error)) {
	t.Helper()
	var q Q
	require.NoError(t, json.Unmarshal(tc.Request, &q, json.RejectUnknownMembers(true)))
	t.Run(tc.Path, func(t *testing.T) {
		fixture, _ := memoryHoldFixture()
		run := func(status int, body string) (R, error) {
			t.Helper()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, "synthetic-key", r.Header.Get("X-Api-Key"))
				w.Header().Set("Content-Type", "application/json")
				if r.URL.Path == "/api/v1/vault" {
					assert.NoError(t, json.MarshalWrite(w, api.VaultIdentity{VaultID: fixture.Observation.VaultID}))
					return
				}
				assert.Equal(t, http.MethodPost, r.Method)
				assert.Equal(t, tc.Path, r.URL.RequestURI())
				raw, err := io.ReadAll(r.Body)
				assert.NoError(t, err)
				assert.JSONEq(t, string(tc.Request), string(raw))
				w.Header().Set("Cache-Control", "no-store")
				w.WriteHeader(status)
				_, _ = io.WriteString(w, body)
			}))
			defer server.Close()
			c := New(server.URL, "synthetic-key")
			defer func() { require.NoError(t, c.Close()) }()
			return call(c, t.Context(), q)
		}
		report := string(tc.Report)
		got, err := run(200, report)
		require.NoError(t, err)
		encoded, err := json.Marshal(got)
		require.NoError(t, err)
		require.JSONEq(t, report, string(encoded))

		const collection = "00000000-0000-4000-8000-000000000001"
		nested := strings.LastIndex(report, collection)
		require.Greater(t, nested, strings.Index(report, collection))
		for _, bad := range []string{
			strings.Replace(report, collection, fixture.Observation.VaultID, 1),
			report[:nested] + fixture.Observation.VaultID + report[nested+len(collection):],
			strings.Replace(report, fixture.Observation.VaultID, fixture.Observation.LineageID, 1),
			`{"private":"secret.md",` + report[1:],
			`{"collection_id":"duplicate",` + report[1:],
			report + strings.Repeat(" ", 1<<20),
		} {
			got, err = run(200, bad)
			require.Error(t, err)
			require.True(t, IsResponseDecodeError(err))
			require.Zero(t, got)
			require.NotContains(t, err.Error(), "secret.md")
		}
		for status, code := range map[int]string{404: "memory_unavailable", 409: "memory_stale", 503: "memory_pending", 413: "memory_limit", 422: "memory_invalid"} {
			problem, err := json.Marshal(api.NewError(status, code, "secret.md"))
			require.NoError(t, err)
			got, err = run(status, string(problem))
			require.Error(t, err)
			require.Zero(t, got)
			require.NotContains(t, err.Error(), "secret.md")
			actual, _ := ProblemCode(err)
			require.Equal(t, code, actual)
		}
		_, err = run(404, "old daemon")
		require.ErrorContains(t, err, "does not support")
	})
}

func TestMemoryDiscoveryRefusesRedirects(t *testing.T) {
	fixture, _ := memoryHoldFixture()
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("discovery followed a redirect to a second origin")
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(target.Close)
	for _, redirectVault := range []bool{false, true} {
		source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api/v1/vault" && !redirectVault {
				w.Header().Set("Content-Type", "application/json")
				assert.NoError(t, json.MarshalWrite(w, api.VaultIdentity{VaultID: fixture.Observation.VaultID}))
				return
			}
			http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
		}))
		t.Cleanup(source.Close)
		c := New(source.URL, "synthetic-key")
		t.Cleanup(func() { require.NoError(t, c.Close()) })
		got, err := c.QueryMemory(t.Context(), api.QueryMemoryRequest{CollectionID: fixture.Observation.CollectionID, Mode: "count"})
		require.Error(t, err)
		require.Zero(t, got)
	}
}

func TestMemoryDiscoveryInvalidBeforeVault(t *testing.T) {
	fixture, _ := memoryHoldFixture()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("invalid request reached the network")
		w.WriteHeader(http.StatusBadRequest)
	}))
	t.Cleanup(server.Close)
	c := New(server.URL, "synthetic-key")
	t.Cleanup(func() { require.NoError(t, c.Close()) })
	_, err := c.QueryMemory(t.Context(), api.QueryMemoryRequest{CollectionID: fixture.Observation.CollectionID, Mode: "note", Text: strings.Repeat("x", 16<<10)})
	require.Error(t, err)
	_, err = c.ListMemoryLinks(t.Context(), api.ListMemoryLinksRequest{CollectionID: fixture.Observation.CollectionID, Direction: "from"})
	require.Error(t, err)
	_, err = c.InspectMemoryCitations(t.Context(), api.InspectMemoryCitationsRequest{LineageID: fixture.Observation.LineageID})
	require.Error(t, err)
	_, err = c.FindMemoryCitations(t.Context(), api.FindMemoryCitationsRequest{CollectionID: fixture.Observation.CollectionID, Resource: " "})
	require.Error(t, err)
}

func TestMemoryDiscoveryMismatchedSelectors(t *testing.T) {
	fixture, _ := memoryHoldFixture()
	o := fixture.Observation
	q := api.QueryMemoryRequest{CollectionID: o.CollectionID, Mode: "metadata", Folder: "runbooks"}
	r := api.QueryMemoryReport{CollectionID: o.CollectionID, Mode: q.Mode, AsOf: o.ObservedAt, Coverage: "indexed", Total: 1, Items: []api.MemoryQueryItem{{MemoryObservation: o, Readiness: "ready"}}}
	require.True(t, validQueryMemory(q, o.VaultID, r))
	q.Folder = "run"
	require.False(t, validQueryMemory(q, o.VaultID, r))
	q.Folder = ""
	r.Items[0].Excerpt = "hidden body"
	require.False(t, validQueryMemory(q, o.VaultID, r))
	r.Items[0].Excerpt = ""
	r.Mode = "note"
	require.False(t, validQueryMemory(q, o.VaultID, r))
	q.Mode, r.Mode, q.Text = "path", "path", "unrelated.md"
	require.False(t, validQueryMemory(q, o.VaultID, r))
	q.Text = "restore"
	require.True(t, validQueryMemory(q, o.VaultID, r))
	q.OKFFilters = map[string]string{"expiry": "expired"}
	require.False(t, validQueryMemory(q, o.VaultID, r))
	r.Items[0].OKF = &api.MemoryOKFAnnotation{Kind: "concept", ProfileState: "pass", Expiry: "fresh", RecordedTier: "unverified", Status: "stable", ReviewApplicability: "unknown", Findings: []string{}}
	r.Concepts = 1
	require.False(t, validQueryMemory(q, o.VaultID, r))
	r.Items[0].OKF.Expiry = "stale"
	require.True(t, validQueryMemory(q, o.VaultID, r))

	l := api.ListMemoryLinksRequest{CollectionID: o.CollectionID, Direction: "to", LineageID: o.LineageID}
	links := api.ListMemoryLinksReport{CollectionID: o.CollectionID, Direction: l.Direction, LineageID: o.LineageID, Population: "indexed", Occurrences: 1, ReferringLineages: 1, ReferringNotes: 1,
		BySourceKind: []api.MemoryLinkCount{{SourceKind: "note", Occurrences: 1, ReferringLineages: 1}, {SourceKind: "index"}, {SourceKind: "log"}},
		Items:        []api.MemoryLinkItem{{Source: o, SourceKind: "note", SourceReadiness: "ready", OKFKind: "untyped", Target: &o, TargetReadiness: "ready", Status: "resolved", Resolution: "exact"}}}
	links.Items[0].Kind = "markdown"
	links.Items[0].Destination = "restore.md"
	links.Items[0].End = 8
	require.True(t, validMemoryLinks(l, o.VaultID, links))
	other := o
	other.LineageID = o.VaultID
	links.Items[0].Target = &other
	require.False(t, validMemoryLinks(l, o.VaultID, links))
	links.Items[0].Target = nil
	require.False(t, validMemoryLinks(l, o.VaultID, links))
	links.Items[0].Target = &o
	links.Items[0].End = int(o.Size) + 1
	require.False(t, validMemoryLinks(l, o.VaultID, links))

	inspect := api.InspectMemoryCitationsRequest{CollectionID: o.CollectionID, LineageID: o.LineageID}
	attribution := api.InspectMemoryCitationsReport{InspectMemoryCitationsRequest: inspect, Observation: o, Readiness: "ready", Support: "Support unchecked", Syntax: "Prose only"}
	require.True(t, validMemoryInspection(inspect, o.VaultID, attribution))
	attribution.Observation.LineageID = o.VaultID
	require.False(t, validMemoryInspection(inspect, o.VaultID, attribution))

	find := api.FindMemoryCitationsRequest{CollectionID: o.CollectionID, Resource: " R "}
	audit := api.FindMemoryCitationsReport{CollectionID: o.CollectionID, Resource: find.Resource, Support: "Support unchecked", Reasons: []string{"unavailable"}}
	require.True(t, validMemoryAudit(find, o.VaultID, audit))
	audit.Total = new(0)
	require.False(t, validMemoryAudit(find, o.VaultID, audit))
	audit.Complete = true
	audit.Reasons = nil
	require.True(t, validMemoryAudit(find, o.VaultID, audit))
	audit.Resource = "R"
	require.False(t, validMemoryAudit(find, o.VaultID, audit))
}
