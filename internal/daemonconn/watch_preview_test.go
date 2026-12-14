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

func TestPreviewMemoryWatch(t *testing.T) {
	t.Parallel()
	const id = "11111111-1111-4111-8111-111111111111"
	for _, tc := range []struct {
		name, action, collection string
		polling                  bool
		valid                    bool
	}{
		{"over the subscription limit", "enroll", id, true, true},
		{"resume", "resume", id, true, true},
		{"reattach", "reattach", id, true, true},
		{"narrow", "narrow", id, true, true},
		{"unknown action", "unknown", id, true, false},
		{"wrong collection", "enroll", "22222222-2222-4222-8222-222222222222", true, false},
		{"inconsistent polling forecast", "enroll", id, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			preview := api.MemoryWatchPreview{
				Action: tc.action, CollectionID: tc.collection, Activation: id + ":" + strings.Repeat("a", 64), Retention: "Pruning applies",
				Destination: "/notes", Profiles: map[string]string{}, Included: []string{"runbook.md"}, Excluded: []string{},
				EntryLimit: 1, EntryUnits: 2, PollingExpected: tc.polling,
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, http.MethodGet, r.Method)
				assert.Equal(t, "/api/v1/memory/watches/notes/preview", r.URL.RequestURI())
				assert.Equal(t, "key", r.Header.Get("X-Api-Key"))
				w.Header().Set("Content-Type", "application/json")
				assert.NoError(t, json.MarshalWrite(w, preview))
			}))
			t.Cleanup(server.Close)
			got, err := daemonconn.New(server.URL, "key").PreviewMemoryWatch(t.Context(), "notes")
			if tc.valid {
				require.NoError(t, err)
				require.Equal(t, preview, got)
			} else {
				require.Error(t, err)
				require.Zero(t, got)
			}
		})
	}
}
