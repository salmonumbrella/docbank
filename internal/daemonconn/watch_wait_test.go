package daemonconn_test

import (
	"encoding/json/v2"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/docbank/internal/api"
	"go.kenn.io/docbank/internal/daemonconn"
	"go.kenn.io/docbank/internal/store"
)

func TestWaitWatchedSourceValidatesReceipt(t *testing.T) {
	const (
		vault      = "11111111-1111-4111-8111-111111111111"
		collection = "22222222-2222-4222-8222-222222222222"
		lineage    = "33333333-3333-4333-8333-333333333333"
		version    = "44444444-4444-4444-8444-444444444444"
	)
	hash := strings.Repeat("a", 64)
	for _, tc := range []struct {
		name   string
		change map[string]any
		valid  bool
	}{
		{"valid", nil, true},
		{"wrong vault", map[string]any{"vault_id": collection}, false},
		{"wrong collection", map[string]any{"collection_id": vault}, false},
		{"invalid version", map[string]any{"content_version_id": "bad"}, false},
		{"invalid lineage", map[string]any{"lineage_id": "no"}, false},
		{"wrong watch", map[string]any{"watch": "other"}, false},
		{"wrong path", map[string]any{"path": "b.md"}, false},
		{"wrong expected hash", map[string]any{"expected_sha256": strings.Repeat("b", 64)}, false},
		{"wrong digest", map[string]any{"sha256": strings.Repeat("b", 64)}, false},
		{"bad timestamp", map[string]any{"observed_at": "yesterday"}, false},
		{"non UTC", map[string]any{"observed_at": "2026-12-14T12:30:00+03:00"}, false},
		{"invalid node", map[string]any{"node_id": 0}, false},
		{"negative size", map[string]any{"size": -1}, false},
		{"missing size", map[string]any{"size": nil}, false},
		{"missing current", map[string]any{"is_current": nil}, false},
		{"not current", map[string]any{"is_current": false, "indexing": map[string]string{"lexical": "not_current"}}, true},
		{"inconsistent current", map[string]any{"is_current": false}, false},
		{"bad lexical", map[string]any{"indexing": map[string]string{"lexical": "unknown"}}, false},
		{"unexpected mismatch", map[string]any{"observed_sha256": hash, "observed_size": 0}, false},
		{"extra field", map[string]any{"unverified": true}, false},
		{"evidence on failure", map[string]any{"outcome": "timeout"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			receipt := map[string]any{"outcome": "accepted", "watch": "notes", "path": "draft.md", "expected_sha256": hash, "collection_id": collection, "vault_id": vault, "lineage_id": lineage, "node_id": 7, "content_version_id": version, "sha256": hash, "size": 0, "is_current": true, "observed_at": "2026-12-14T12:30:00.123Z", "indexing": map[string]string{"lexical": "pending"}}
			maps.Copy(receipt, tc.change)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/api/v1/vault":
					assert.NoError(t, json.MarshalWrite(w, api.VaultIdentity{VaultID: vault}))
				case "/api/v1/watches":
					assert.NoError(t, json.MarshalWrite(w, api.WatchedInboxList{Items: []api.WatchedInbox{{Name: "notes", CollectionID: collection, CaptureMode: "native"}}}))
				case "/api/v1/memory/watches/notes/wait":
					assert.Equal(t, http.MethodPost, r.Method)
					assert.Empty(t, r.URL.RawQuery)
					var body map[string]any
					assert.NoError(t, json.UnmarshalRead(r.Body, &body))
					assert.Equal(t, map[string]any{"collection_id": collection, "path": "draft.md", "sha256": hash, "timeout_seconds": float64(0)}, body)
					assert.NoError(t, json.MarshalWrite(w, receipt))
				default:
					t.Errorf("unexpected route %q", r.URL.Path)
					http.NotFound(w, r)
				}
			}))
			t.Cleanup(server.Close)
			got, err := daemonconn.New(server.URL, "key").WaitWatchedSource(t.Context(), "notes", "draft.md", hash, 0)
			if tc.valid {
				require.NoError(t, err)
				require.Equal(t, version, got.ContentVersionID)
				require.Equal(t, int64(0), *got.Size)
			} else {
				require.Error(t, err)
				require.Zero(t, got)
			}
		})
	}
}

func TestWatchWaitUnavailableBeforeMutation(t *testing.T) {
	for _, mode := range []string{"unknown", "preview", "suspended", "ordinary"} {
		t.Run(mode, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/api/v1/vault":
					assert.NoError(t, json.MarshalWrite(w, api.VaultIdentity{VaultID: "11111111-1111-4111-8111-111111111111"}))
				case "/api/v1/watches":
					var list api.WatchedInboxList
					if mode != "unknown" {
						item := api.WatchedInbox{Name: "notes", CaptureMode: mode}
						if mode == "suspended" {
							item.CollectionID = "22222222-2222-4222-8222-222222222222"
						}
						list.Items = []api.WatchedInbox{item}
					}
					assert.NoError(t, json.MarshalWrite(w, list))
				default:
					t.Errorf("unexpected mutation %s", r.URL.Path)
					http.NotFound(w, r)
				}
			}))
			t.Cleanup(server.Close)
			got, err := daemonconn.New(server.URL, "key").WaitWatchedSource(t.Context(), "notes", "draft.md", strings.Repeat("a", 64), 0)
			require.ErrorIs(t, err, store.ErrNotFound)
			require.Zero(t, got)
		})
	}
}

func TestPreviewMemoryWatchValidatesProposal(t *testing.T) {
	const id = "11111111-1111-4111-8111-111111111111"
	for _, tc := range []struct {
		action, collection string
		valid              bool
	}{
		{"enroll", id, true}, {"resume", id, true}, {"reattach", id, true}, {"narrow", id, true},
		{"unknown", id, false}, {"enroll", "22222222-2222-4222-8222-222222222222", false},
	} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			assert.Equal(t, "/api/v1/memory/watches/notes/preview", r.URL.Path)
			w.Header().Set("Content-Type", "application/json")
			assert.NoError(t, json.MarshalWrite(w, api.MemoryWatchPreview{Action: tc.action, CollectionID: tc.collection, Destination: "/notes", Activation: id + ":" + strings.Repeat("a", 64), Retention: "Pruning applies", EntryLimit: 32768, EntryUnits: 1}))
		}))
		t.Cleanup(server.Close)
		got, err := daemonconn.New(server.URL, "key").PreviewMemoryWatch(t.Context(), "notes")
		if tc.valid {
			require.NoError(t, err)
			require.Equal(t, tc.action, got.Action)
		} else {
			require.Error(t, err)
			require.Zero(t, got)
		}
	}
}
