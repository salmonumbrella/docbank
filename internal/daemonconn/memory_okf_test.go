package daemonconn

import (
	"crypto/sha256"
	"encoding/json/v2"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.kenn.io/docbank/internal/api"
)

func okfClient(t *testing.T, q api.MemoryOKFRequest, status int, result any) *Connection {
	t.Helper()
	fixture, _ := memoryHoldFixture()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "synthetic-key", r.Header.Get("X-Api-Key"))
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/api/v1/vault" {
			assert.NoError(t, json.MarshalWrite(w, api.VaultIdentity{VaultID: fixture.Observation.VaultID}))
			return
		}
		assert.Equal(t, http.MethodPost, r.Method)
		assert.Equal(t, "/api/v1/memory/okf", r.URL.RequestURI())
		var got api.MemoryOKFRequest
		assert.NoError(t, json.UnmarshalRead(r.Body, &got, json.RejectUnknownMembers(true)))
		assert.Equal(t, q, got)
		w.WriteHeader(status)
		assert.NoError(t, json.MarshalWrite(w, result))
	}))
	t.Cleanup(ts.Close)
	c := New(ts.URL, "synthetic-key")
	t.Cleanup(func() { require.NoError(t, c.Close()) })
	return c
}

func TestMemoryOKFReceipts(t *testing.T) {
	t.Parallel()
	fixture, _ := memoryHoldFixture()
	o := fixture.Observation
	q := api.MemoryOKFRequest{CollectionID: o.CollectionID, Mode: "validate", Path: o.Path}
	valid := api.MemoryOKFReport{CollectionID: o.CollectionID, Mode: q.Mode, Path: q.Path, Profile: "curated", BaseState: "pass", ProfileState: "fail", Coverage: "complete", Logs: []api.MemoryLogSource{}, Items: []api.MemoryOKFItem{{MemoryObservation: o, Kind: "untyped", Readiness: "pending"}}}
	check := func(r api.MemoryOKFReport, ok bool) {
		t.Helper()
		got, err := okfClient(t, q, 200, r).InspectMemoryBundle(t.Context(), q)
		if ok {
			require.NoError(t, err)
			require.Equal(t, q.Mode, got.Mode)
			return
		}
		require.Error(t, err)
		require.True(t, IsResponseDecodeError(err))
		require.Empty(t, got)
	}
	check(valid, true)
	for _, change := range []func(*api.MemoryOKFReport){
		func(r *api.MemoryOKFReport) { r.CollectionID = o.LineageID },
		func(r *api.MemoryOKFReport) { r.Folder = "runbooks" },
		func(r *api.MemoryOKFReport) { r.Path = "" },
		func(r *api.MemoryOKFReport) { r.Mode = "log" },
		func(r *api.MemoryOKFReport) { r.Date = "2026-12-14" },
		func(r *api.MemoryOKFReport) { r.Items = nil },
		func(r *api.MemoryOKFReport) { r.Items[0].Path = "runbooks/other.md" },
		func(r *api.MemoryOKFReport) { r.Items[0].VaultID = o.CollectionID },
		func(r *api.MemoryOKFReport) { r.Items[0].CollectionID = o.VaultID },
		func(r *api.MemoryOKFReport) { r.Items[0].SHA256 = "bad" },
		func(r *api.MemoryOKFReport) { r.IndexObservation = &o },
	} {
		r := valid
		r.Items = []api.MemoryOKFItem{valid.Items[0]}
		change(&r)
		check(r, false)
	}
	q.Path = ""
	missingRows := map[string]any{"collection_id": q.CollectionID, "mode": q.Mode, "profile": "curated", "base_state": "pass", "profile_state": "pass", "coverage": "complete"}
	_, err := okfClient(t, q, 200, missingRows).InspectMemoryBundle(t.Context(), q)
	require.True(t, IsResponseDecodeError(err))
	q.Mode = "navigate"
	q.Folder = "runbooks"
	nav := api.MemoryOKFReport{CollectionID: o.CollectionID, Mode: q.Mode, Folder: q.Folder, Profile: "curated", BaseState: "pass", ProfileState: "pass", Coverage: "complete", Logs: []api.MemoryLogSource{}, Origin: "synthesized", Paths: []string{o.Path}, Items: valid.Items}
	check(nav, true)
	nav.Paths = []string{"runbooks/other.md"}
	check(nav, false)
	for _, bad := range []string{"runbooks-old/a.md", "runbooks/a/b.md", "runbooks/../secret.md", "runbooks/index.md", "runbooks/.hidden.md"} {
		nav.Paths = []string{bad}
		check(nav, false)
	}
	nav.Paths = nil
	nav.Origin = "stored"
	check(nav, false)
	raw := []byte("# Notes\r\n")
	o.Path = "runbooks/index.md"
	o.Size = int64(len(raw))
	o.SHA256 = fmt.Sprintf("%x", sha256.Sum256(raw))
	nav.IndexObservation = &o
	nav.IndexBytes = raw
	nav.Drift = "none_observed"
	check(nav, false)
	nav.Items = []api.MemoryOKFItem{{MemoryObservation: o, Kind: "index", Readiness: "ready"}}
	check(nav, true)
	nav.Items[0].NodeID++
	check(nav, false)
	nav.Items[0].NodeID--
	nav.IndexBytes = []byte("# Other\r\n")
	check(nav, false)
	nav.Origin = "synthesized"
	check(nav, false)
	q.Mode = "log"
	q.Date = "2026-12-14"
	o.Path = "runbooks/log.md"
	log := api.MemoryOKFReport{CollectionID: o.CollectionID, Mode: q.Mode, Folder: q.Folder, Date: q.Date, Profile: "base", BaseState: "pass", ProfileState: "pass", Coverage: "complete", MatchedLogs: 1, EntryCount: 1, Items: []api.MemoryOKFItem{{MemoryObservation: o, Kind: "log", Readiness: "ready"}}, Logs: []api.MemoryLogSource{{MemoryObservation: o, Entries: []api.MemoryLogEntry{{Date: q.Date, Start: 1, End: 4, Text: "abc"}}}}}
	check(log, true)
	log.Items[0].NodeID++
	check(log, false)
	log.Items[0].NodeID--
	log.Logs[0].Entries[0].End = 100
	check(log, false)
	log.Logs[0].Entries[0].End = 4
	log.Logs[0].Entries[0].Date = "2026-12-13"
	check(log, false)
	log.Logs[0].Entries[0].Date = q.Date
	log.Logs[0].Path = "runbooks-old/log.md"
	check(log, false)
}

func TestMemoryOKFProblems(t *testing.T) {
	fixture, _ := memoryHoldFixture()
	q := api.MemoryOKFRequest{CollectionID: fixture.Observation.CollectionID, Mode: "validate"}
	for status, code := range map[int]string{404: "memory_unavailable", 409: "memory_stale", 503: "memory_pending", 413: "memory_okf_limit", 422: "memory_invalid"} {
		r, err := okfClient(t, q, status, api.NewError(status, code, "secret.md canary")).InspectMemoryBundle(t.Context(), q)
		require.Error(t, err)
		require.Empty(t, r)
		require.NotContains(t, err.Error(), "secret")
		got, _ := ProblemCode(err)
		require.Equal(t, code, got)
	}
	_, err := okfClient(t, q, 404, "unknown route").InspectMemoryBundle(t.Context(), q)
	require.ErrorContains(t, err, "does not support")
}
