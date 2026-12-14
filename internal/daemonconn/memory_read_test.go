package daemonconn

import (
	"crypto/sha256"
	"encoding/json/v2"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/docbank/internal/api"
	"go.kenn.io/docbank/internal/store"
)

func memoryClientPage() (api.MemorySelection, api.MemoryPage) {
	o := store.MemoryObservation{
		CollectionID: "11111111-1111-4111-8111-111111111111", LineageID: "22222222-2222-4222-8222-222222222222",
		ContentVersionID: "33333333-3333-4333-8333-333333333333", VaultID: "44444444-4444-4444-8444-444444444444",
		NodeID: 8, Path: "a.md", SHA256: fmt.Sprintf("%x", sha256.Sum256([]byte("# A\n# B\n"))), Size: 8, ObservedAt: time.Date(2026, 1, 2, 3, 4, 5, 6, time.UTC),
	}
	return api.MemorySelection{CollectionID: o.CollectionID, ContentVersionID: o.ContentVersionID, LineageID: o.LineageID, ObservedAt: o.ObservedAt.Format(time.RFC3339Nano)}, api.MemoryPage{Observation: o, Selection: "historical", IsCurrent: true, Indexing: api.WatchedSourceIndexing{Lexical: "pending"}, Complete: true}
}

func memoryClientServer(t *testing.T, path string, request, reply any) *Connection {
	t.Helper()
	want, err := json.Marshal(request)
	require.NoError(t, err)
	data, err := json.Marshal(reply)
	require.NoError(t, err)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/api/v1/memory/"+path, r.URL.Path)
		assert.Equal(t, http.MethodPost, r.Method)
		assert.Equal(t, "synthetic-key", r.Header.Get("X-Api-Key"))
		var q map[string]any
		assert.NoError(t, json.UnmarshalRead(r.Body, &q))
		got, err := json.Marshal(q)
		assert.NoError(t, err)
		assert.JSONEq(t, string(want), string(got))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(data)
	}))
	t.Cleanup(ts.Close)
	return New(ts.URL, "synthetic-key")
}

func TestMemoryReadClient(t *testing.T) {
	t.Parallel()
	s, p := memoryClientPage()
	q := api.MemoryReadRequest{MemorySelection: s, Offset: 1, MaxBytes: 2, HeadingStart: new(0)}
	p.Complete = false
	p.Offset = q.Offset
	p.NextOffset = new(3)
	valid := api.MemoryReadPage{MemoryPage: p, SectionEnd: 4, Start: 1, End: 3, DataBase64: "IEE="}
	for name, mutate := range map[string]func(*api.MemoryReadPage){
		"valid":      nil,
		"version":    func(p *api.MemoryReadPage) { p.Observation.ContentVersionID = p.Observation.VaultID },
		"collection": func(p *api.MemoryReadPage) { p.Observation.CollectionID = p.Observation.VaultID },
		"lineage":    func(p *api.MemoryReadPage) { p.Observation.LineageID = p.Observation.VaultID },
		"time":       func(p *api.MemoryReadPage) { p.Observation.ObservedAt = p.Observation.ObservedAt.Add(1) },
		"scope":      func(p *api.MemoryReadPage) { p.Selection = "current" },
		"indexing":   func(p *api.MemoryReadPage) { p.IsCurrent = false },
		"start":      func(p *api.MemoryReadPage) { p.Start++ },
		"offset":     func(p *api.MemoryReadPage) { p.Offset++ },
		"section":    func(p *api.MemoryReadPage) { p.SectionStart++ },
		"end":        func(p *api.MemoryReadPage) { p.SectionEnd = 9 },
		"short":      func(p *api.MemoryReadPage) { p.DataBase64 = "SA==" },
		"invalid":    func(p *api.MemoryReadPage) { p.DataBase64 = "IEE" },
		"newline":    func(p *api.MemoryReadPage) { p.DataBase64 = "IEE=\n" },
		"stalled":    func(p *api.MemoryReadPage) { p.NextOffset = new(1) },
		"complete":   func(p *api.MemoryReadPage) { p.Complete = true },
		"oversize":   func(p *api.MemoryReadPage) { p.DataBase64 = strings.Repeat("x", 256<<10) },
	} {
		t.Run(name, func(t *testing.T) {
			r := valid
			if mutate != nil {
				mutate(&r)
			}
			got, err := memoryClientServer(t, "read", q, r).ReadMemory(t.Context(), q)
			if mutate == nil {
				require.NoError(t, err)
				require.Equal(t, valid, got)
			} else {
				require.Error(t, err)
				require.Zero(t, got)
			}
		})
	}
}

func TestMemoryOutlineClient(t *testing.T) {
	t.Parallel()
	s, p := memoryClientPage()
	q := api.MemoryOutlineRequest{MemorySelection: s}
	for name, mutate := range map[string]func(*api.MemoryOutlinePage){
		"valid":     nil,
		"bad level": func(p *api.MemoryOutlinePage) { p.Headings[0].Level = 7 },
		"missing":   func(p *api.MemoryOutlinePage) { p.Total = 3 },
		"truncated": func(p *api.MemoryOutlinePage) { p.Headings[1].TitleTruncated = true },
		"overlap":   func(p *api.MemoryOutlinePage) { p.Headings[0].End = 7 },
		"order":     func(p *api.MemoryOutlinePage) { p.Headings[1].Start = 0 },
		"next":      func(p *api.MemoryOutlinePage) { p.NextOffset = new(2) },
	} {
		t.Run(name, func(t *testing.T) {
			r := api.MemoryOutlinePage{MemoryPage: p, Total: 2, Headings: []api.MemoryHeading{{Start: 0, End: 4, Level: 1, TitleMarkdown: "A"}, {Start: 4, End: 8, Level: 1, TitleMarkdown: "B"}}}
			if mutate != nil {
				mutate(&r)
			}
			got, err := memoryClientServer(t, "outline", q, r).GetMemoryOutline(t.Context(), q)
			if mutate == nil {
				require.NoError(t, err)
				require.Equal(t, r, got)
			} else {
				require.Error(t, err)
				require.Zero(t, got)
			}
		})
	}
}

func TestMemoryHistoryClient(t *testing.T) {
	t.Parallel()
	_, p := memoryClientPage()
	o := p.Observation
	q := api.MemoryHistoryRequest{CollectionID: o.CollectionID, Path: o.Path, Limit: 1}
	for name, mutate := range map[string]func(*api.MemoryHistoryPage){
		"valid":            nil,
		"other path":       func(p *api.MemoryHistoryPage) { p.Items[0].Observation.Path = "other.md" },
		"same lineage":     func(p *api.MemoryHistoryPage) { p.Items[0].SamePathUnproven = &o },
		"too many":         func(p *api.MemoryHistoryPage) { p.Items = append(p.Items, p.Items[0]) },
		"false truncation": func(p *api.MemoryHistoryPage) { p.Items[0].CheckpointTimesTruncated = true },
		"unbounded times": func(p *api.MemoryHistoryPage) {
			for i := 1; i <= store.MemoryCheckpointTimeLimit; i++ {
				p.Items[0].CheckpointTimes = append(p.Items[0].CheckpointTimes, o.ObservedAt.Add(time.Duration(i)*time.Second))
			}
		},
		"zero time": func(p *api.MemoryHistoryPage) { p.Items[0].CheckpointTimes = []time.Time{{}} },
	} {
		t.Run(name, func(t *testing.T) {
			r := api.MemoryHistoryPage{Items: []store.MemoryHistoryItem{{Observation: o, CheckpointTimes: []time.Time{o.ObservedAt}}}}
			if mutate != nil {
				mutate(&r)
			}
			got, err := memoryClientServer(t, "history", q, r).ListMemoryHistory(t.Context(), q)
			if mutate == nil {
				require.NoError(t, err)
				require.Equal(t, r, got)
			} else {
				require.Error(t, err)
				require.Zero(t, got)
			}
		})
	}
}

func TestMemoryReadClientUnsupported(t *testing.T) {
	t.Parallel()
	ts := httptest.NewServer(http.NotFoundHandler())
	defer ts.Close()
	s, _ := memoryClientPage()
	got, err := New(ts.URL, "synthetic-key").ReadMemory(t.Context(), api.MemoryReadRequest{MemorySelection: s, MaxBytes: 8})
	require.ErrorContains(t, err, "does not support")
	require.Zero(t, got)
}

func TestMemoryReadClientWholeFile(t *testing.T) {
	t.Parallel()
	_, p := memoryClientPage()
	p.Selection = "current"
	selection := api.MemorySelection{CollectionID: p.Observation.CollectionID, Path: p.Observation.Path}
	q := api.MemoryReadRequest{MemorySelection: selection, MaxBytes: 8}
	valid := api.MemoryReadPage{MemoryPage: p, SectionEnd: 8, End: 8, DataBase64: "IyBBCiMgQgo="}
	got, err := memoryClientServer(t, "read", q, valid).ReadMemory(t.Context(), q)
	require.NoError(t, err)
	require.Equal(t, valid, got)
	for _, mutate := range []func(*api.MemoryReadPage){
		func(p *api.MemoryReadPage) { p.Observation.SHA256 = strings.Repeat("0", 64) },
		func(p *api.MemoryReadPage) { p.Observation.Path = "other.md" },
		func(p *api.MemoryReadPage) { p.Observation.Size++ },
	} {
		response := valid
		mutate(&response)
		got, err := memoryClientServer(t, "read", q, response).ReadMemory(t.Context(), q)
		require.Error(t, err)
		require.Zero(t, got)
	}
}
