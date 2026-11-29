package daemonconn_test

import (
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/docbank/internal/api"
	"go.kenn.io/docbank/internal/daemonconn"
)

func TestWaitWatchedSourceValidatesReceipt(t *testing.T) {
	hash := strings.Repeat("a", 64)
	good := api.WatchedSourceWait{Outcome: "accepted", Watch: "notes", SourceRef: "draft.md", ExpectedSHA256: hash, Recorded: true, AcceptedSHA256: hash, NodeID: 7, ContentVersionID: "11111111-1111-4111-8111-111111111111", SHA256: hash, Size: new(int64(5)), IsCurrent: new(true), Indexing: &api.WatchedSourceIndexing{Lexical: "pending"}}
	for _, tc := range []struct {
		name    string
		change  func(*api.WatchedSourceWait)
		wantErr string
	}{
		{"valid", func(*api.WatchedSourceWait) {}, ""},
		{"wrong watch", func(r *api.WatchedSourceWait) { r.Watch = "other" }, "mismatched watch wait receipt"},
		{"wrong ref", func(r *api.WatchedSourceWait) { r.SourceRef = "other" }, "mismatched watch wait receipt"},
		{"wrong expected hash", func(r *api.WatchedSourceWait) { r.ExpectedSHA256 = strings.Repeat("b", 64) }, "mismatched watch wait receipt"},
		{"missing node", func(r *api.WatchedSourceWait) { r.NodeID = 0 }, "invalid watch acceptance"},
		{"wrong version", func(r *api.WatchedSourceWait) { r.ContentVersionID = "invalid" }, "invalid watch acceptance"},
		{"missing size", func(r *api.WatchedSourceWait) { r.Size = nil }, "invalid watch acceptance"},
		{"missing current", func(r *api.WatchedSourceWait) { r.IsCurrent = nil }, "invalid watch acceptance"},
		{"zero and noncurrent", func(r *api.WatchedSourceWait) { r.Size = new(int64(0)); r.IsCurrent = new(false) }, ""},
		{"negative size", func(r *api.WatchedSourceWait) { r.Size = new(int64(-1)) }, "invalid watch acceptance"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			receipt := good
			tc.change(&receipt)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, "/api/v1/watches/notes/sources/wait", r.URL.Path)
				assert.Equal(t, "draft.md", r.URL.Query().Get("source_ref"))
				assert.Equal(t, "0", r.URL.Query().Get("timeout_seconds"))
				w.Header().Set("Content-Type", "application/json")
				assert.NoError(t, json.MarshalWrite(w, receipt))
			}))
			t.Cleanup(server.Close)
			_, err := daemonconn.New(server.URL, "key").WaitWatchedSource(t.Context(), "notes", "draft.md", hash, 0)
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
			} else {
				require.NoError(t, err)
			}
		})
	}
}
