package daemonconn

import (
	"encoding/json/v2"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.kenn.io/docbank/internal/api"
	"go.kenn.io/docbank/internal/store"
)

func memoryHoldFixture() (store.MemoryHoldRequest, store.MemoryHold) {
	req := store.MemoryHoldRequest{
		Key: "drill-01", Reason: "Restore drill",
		Observation: store.MemoryObservation{
			CollectionID:     "93a12748-f249-4c36-8ce6-4c6631abf242",
			VaultID:          "00000000-0000-4000-8000-000000000002",
			LineageID:        "00000000-0000-4000-8000-000000000003",
			ContentVersionID: "00000000-0000-4000-8000-000000000004",
			Path:             "runbooks/restore.md", NodeID: 42, SHA256: strings.Repeat("a", 64), Size: 9,
			ObservedAt: time.Date(2026, 1, 2, 3, 4, 5, 123, time.UTC),
		},
	}
	return req, store.MemoryHold{
		ID: "00000000-0000-4000-8000-000000000005", Owner: "vault-operator",
		Observation: req.Observation, Key: req.Key, Reason: req.Reason, CreatedAt: "2026-01-02T03:04:06.000000000Z",
	}
}

func memoryHoldClient(t *testing.T, out any) *Connection {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		assert.NoError(t, json.MarshalWrite(w, out))
	}))
	t.Cleanup(server.Close)
	return New(server.URL, "synthetic-key")
}

func TestMemoryHoldCreateReceipt(t *testing.T) {
	t.Parallel()
	req, hold := memoryHoldFixture()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodPost, r.Method)
		assert.Equal(t, "/api/v1/memory/collections/"+req.Observation.CollectionID+"/holds", r.URL.Path)
		var got store.MemoryHoldRequest
		assert.NoError(t, json.UnmarshalRead(r.Body, &got))
		assert.Equal(t, req, got)
		w.Header().Set("Content-Type", "application/json")
		assert.NoError(t, json.MarshalWrite(w, hold))
	}))
	t.Cleanup(server.Close)
	got, err := New(server.URL, "synthetic-key").CreateMemoryHold(t.Context(), req)
	require.NoError(t, err)
	require.Equal(t, hold, got)

	offset := hold
	offset.Observation.ObservedAt = hold.Observation.ObservedAt.In(time.FixedZone("test", 3600))
	got, err = memoryHoldClient(t, offset).CreateMemoryHold(t.Context(), req)
	require.NoError(t, err)
	require.True(t, got.Observation.ObservedAt.Equal(req.Observation.ObservedAt))

	for name, change := range map[string]func(*store.MemoryHold){
		"node":            func(h *store.MemoryHold) { h.Observation.NodeID++ },
		"version":         func(h *store.MemoryHold) { h.Observation.ContentVersionID = h.ID },
		"digest":          func(h *store.MemoryHold) { h.Observation.SHA256 = strings.Repeat("b", 64) },
		"vault":           func(h *store.MemoryHold) { h.Observation.VaultID = h.ID },
		"collection":      func(h *store.MemoryHold) { h.Observation.CollectionID = h.ID },
		"lineage":         func(h *store.MemoryHold) { h.Observation.LineageID = h.ID },
		"path":            func(h *store.MemoryHold) { h.Observation.Path = "other.md" },
		"size":            func(h *store.MemoryHold) { h.Observation.Size++ },
		"time":            func(h *store.MemoryHold) { h.Observation.ObservedAt = h.Observation.ObservedAt.Add(time.Nanosecond) },
		"key":             func(h *store.MemoryHold) { h.Key = "another" },
		"reason":          func(h *store.MemoryHold) { h.Reason = "other" },
		"owner":           func(h *store.MemoryHold) { h.Owner = "other" },
		"id":              func(h *store.MemoryHold) { h.ID = "bogus" },
		"invalid release": func(h *store.MemoryHold) { h.ReleasedAt = new("invalid") },
	} {
		t.Run(name, func(t *testing.T) {
			bad := hold
			change(&bad)
			got, err := memoryHoldClient(t, bad).CreateMemoryHold(t.Context(), req)
			require.Error(t, err)
			require.Zero(t, got)
		})
	}
	_, err = memoryHoldClient(t, nil).CreateMemoryHold(t.Context(), req)
	require.Error(t, err)
}

func TestMemoryHoldReleasedReplay(t *testing.T) {
	t.Parallel()
	req, hold := memoryHoldFixture()
	hold.ReleasedAt = new("2026-01-02T03:04:07.000000000Z")
	got, err := memoryHoldClient(t, hold).CreateMemoryHold(t.Context(), req)
	require.ErrorIs(t, err, ErrMemoryHoldReleased)
	require.Equal(t, hold, got)

	hold.Observation.NodeID++
	got, err = memoryHoldClient(t, hold).CreateMemoryHold(t.Context(), req)
	require.True(t, IsResponseDecodeError(err))
	require.NotErrorIs(t, err, ErrMemoryHoldReleased)
	require.Zero(t, got)
}

func TestMemoryHoldArchiveRequiresExplicitRequest(t *testing.T) {
	t.Parallel()
	req, hold := memoryHoldFixture()
	collection := req.Observation.CollectionID
	scoped := "/api/v1/memory/collections/" + collection + "/holds"
	archive := "/api/v1/memory/archive/collections/" + collection + "/holds"
	release := "/" + hold.ID + "/release"
	cursor := req.Observation.LineageID
	released := hold
	released.ReleasedAt = new("2026-01-02T03:04:07.000000000Z")
	var archiveCalls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.Method + " " + r.URL.Path {
		case "GET " + scoped, "POST " + scoped + release:
			w.WriteHeader(http.StatusNotFound)
			assert.NoError(t, json.MarshalWrite(w, api.NewError(http.StatusNotFound, "not_found", "not found")))
		case "GET " + archive:
			archiveCalls.Add(1)
			assert.Equal(t, cursor, r.URL.Query().Get("after"))
			assert.Equal(t, "1", r.URL.Query().Get("limit"))
			assert.NoError(t, json.MarshalWrite(w, api.MemoryHoldPage{Items: []store.MemoryHold{hold}, NextAfter: hold.ID}))
		case "POST " + archive + release:
			archiveCalls.Add(1)
			assert.NoError(t, json.MarshalWrite(w, released))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	client := New(server.URL, "synthetic-key")
	_, err := client.ListMemoryHolds(t.Context(), collection, cursor, 1)
	require.ErrorIs(t, err, store.ErrNotFound)
	_, err = client.ReleaseMemoryHold(t.Context(), collection, hold.ID)
	require.ErrorIs(t, err, store.ErrNotFound)
	require.Zero(t, archiveCalls.Load())

	page, err := client.ListArchiveMemoryHolds(t.Context(), collection, cursor, 1)
	require.NoError(t, err)
	require.Equal(t, []store.MemoryHold{hold}, page.Items)
	require.Equal(t, hold.ID, page.NextAfter)
	got, err := client.ReleaseArchiveMemoryHold(t.Context(), collection, hold.ID)
	require.NoError(t, err)
	require.Equal(t, released, got)
	require.Equal(t, int32(2), archiveCalls.Load())

	_, err = memoryHoldClient(t, page).ListArchiveMemoryHolds(t.Context(), hold.ID, "", 1)
	require.Error(t, err)
	_, err = memoryHoldClient(t, released).ReleaseArchiveMemoryHold(t.Context(), collection, cursor)
	require.Error(t, err)
	_, err = memoryHoldClient(t, hold).ReleaseArchiveMemoryHold(t.Context(), collection, hold.ID)
	require.Error(t, err)
}

func TestMemoryHoldListAndReleaseReceipts(t *testing.T) {
	t.Parallel()
	req, hold := memoryHoldFixture()
	collection := req.Observation.CollectionID
	page := api.MemoryHoldPage{Items: []store.MemoryHold{hold}, NextAfter: hold.ID}
	got, err := memoryHoldClient(t, page).ListMemoryHolds(t.Context(), collection, "", 1)
	require.NoError(t, err)
	require.Equal(t, page, got)
	_, err = memoryHoldClient(t, page).ListMemoryHolds(t.Context(), collection, hold.ID, 1)
	require.Error(t, err)
	_, err = memoryHoldClient(t, page).ListMemoryHolds(t.Context(), collection, "", 2)
	require.Error(t, err)
	_, err = memoryHoldClient(t, page).ListMemoryHolds(t.Context(), hold.ID, "", 1)
	require.Error(t, err)
	_, err = memoryHoldClient(t, nil).ListMemoryHolds(t.Context(), collection, "", 1)
	require.Error(t, err)
	_, err = memoryHoldClient(t, hold).ReleaseMemoryHold(t.Context(), collection, hold.ID)
	require.Error(t, err)
	hold.ReleasedAt = new("2026-01-02T03:04:07.000000000Z")
	released, err := memoryHoldClient(t, hold).ReleaseMemoryHold(t.Context(), collection, hold.ID)
	require.NoError(t, err)
	require.Equal(t, hold, released)
	_, err = memoryHoldClient(t, hold).ReleaseMemoryHold(t.Context(), collection, req.Observation.LineageID)
	require.Error(t, err)
	_, err = memoryHoldClient(t, hold).ReleaseMemoryHold(t.Context(), hold.ID, hold.ID)
	require.Error(t, err)
}

func TestMemoryHoldReceiptErrors(t *testing.T) {
	t.Parallel()
	req, _ := memoryHoldFixture()
	for _, tc := range []struct {
		status int
		code   string
		want   error
	}{
		{http.StatusConflict, "memory_receipt_unavailable", store.ErrMemoryUnavailable},
		{http.StatusNotFound, "not_found", store.ErrNotFound},
		{http.StatusConflict, "memory_hold_conflict", store.ErrMemoryHoldConflict},
	} {
		t.Run(tc.code, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/problem+json")
				w.WriteHeader(tc.status)
				assert.NoError(t, json.MarshalWrite(w, api.NewError(tc.status, tc.code, "cannot create hold")))
			}))
			t.Cleanup(server.Close)
			hold, err := New(server.URL, "synthetic-key").CreateMemoryHold(t.Context(), req)
			require.Error(t, err)
			require.Zero(t, hold)
			status, ok := ResponseStatus(err)
			require.True(t, ok)
			require.Equal(t, tc.status, status)
			code, ok := ProblemCode(err)
			require.True(t, ok)
			require.Equal(t, tc.code, code)
			require.ErrorIs(t, err, tc.want)
			if !errors.Is(tc.want, store.ErrMemoryUnavailable) {
				require.NotErrorIs(t, err, store.ErrMemoryUnavailable)
			} else {
				require.NotErrorIs(t, err, store.ErrNotFound)
			}
		})
	}
}

func TestMemoryHoldPredecessor(t *testing.T) {
	t.Parallel()
	req, _ := memoryHoldFixture()
	server := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(server.Close)
	_, err := New(server.URL, "synthetic-key").ListMemoryHolds(t.Context(), req.Observation.CollectionID, "", 100)
	require.ErrorContains(t, err, "does not support Memory holds")
	require.NotErrorIs(t, err, store.ErrNotFound)
}
