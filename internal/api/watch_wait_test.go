package api_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	"go.kenn.io/docbank/internal/api"
	"go.kenn.io/docbank/internal/config"
	"go.kenn.io/docbank/internal/store"
)

// The accepted version carries the watch cursor's bytes; the cursor does not
// identify which write event created that version.
func TestWaitWatchedSourceReportsRetainedBytesAndSeparateIndexing(t *testing.T) {
	t.Parallel()
	ts, s := newTestServer(t, func(d *api.Deps) {
		d.Cfg.Watches = []config.WatchConfig{{Name: "notes"}}
	})
	content := []byte("synthetic watched note\n")
	digest := sha256.Sum256(content)
	hash := hex.EncodeToString(digest[:])
	run, err := s.BeginIngest(t.Context(), "watch", "notes")
	require.NoError(t, err)
	node, err := s.IngestFileExact(t.Context(), run, s.RootID(), "today.md", hash, int64(len(content)), "text/plain", "notes/today.md", "")
	require.NoError(t, err)
	resp, body := get(t, ts, "/api/v1/watches/notes/sources/wait?source_ref=notes%2Ftoday.md&sha256="+hash+"&timeout_seconds=0", nil)
	require.Equal(t, http.StatusOK, resp.StatusCode, body)
	var got struct {
		Outcome          string `json:"outcome"`
		NodeID           int64  `json:"node_id"`
		ContentVersionID string `json:"content_version_id"`
		SHA256           string `json:"sha256"`
		Size             int64  `json:"size"`
		IsCurrent        bool   `json:"is_current"`
		Indexing         struct {
			Lexical string `json:"lexical"`
		} `json:"indexing"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &got))
	require.Equal(t, "accepted", got.Outcome)
	require.Equal(t, node.ID, got.NodeID)
	require.Equal(t, node.CurrentVersionID, got.ContentVersionID)
	require.Equal(t, hash, got.SHA256)
	require.Equal(t, int64(len(content)), got.Size)
	require.True(t, got.IsCurrent)
	require.Equal(t, "pending", got.Indexing.Lexical)
}

func TestWaitWatchedSourceValidatesInputAndUnknownWatch(t *testing.T) {
	t.Parallel()
	ts, _ := newTestServer(t, func(d *api.Deps) {
		d.Cfg.Watches = []config.WatchConfig{{Name: "notes"}}
	})
	hash := testHash("synthetic")
	for _, tc := range []struct {
		name, url string
		status    int
	}{
		{"unknown watch", "/api/v1/watches/unknown/sources/wait?source_ref=note.txt&sha256=" + hash, http.StatusNotFound},
		{"invalid hash", "/api/v1/watches/notes/sources/wait?source_ref=note.txt&sha256=bad", http.StatusUnprocessableEntity},
		{"unix backslash ref", "/api/v1/watches/notes/sources/wait?source_ref=note%5Cpart.txt&sha256=" + hash + "&timeout_seconds=0", http.StatusOK},
		{"noncanonical ref", "/api/v1/watches/notes/sources/wait?source_ref=..%2Fnote.txt&sha256=" + hash, http.StatusUnprocessableEntity},
		{"timeout over limit", "/api/v1/watches/notes/sources/wait?source_ref=note.txt&sha256=" + hash + "&timeout_seconds=51", http.StatusUnprocessableEntity},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resp, body := get(t, ts, tc.url, nil)
			require.Equal(t, tc.status, resp.StatusCode, body)
		})
	}
	resp, body := get(t, ts, "/api/v1/watches/notes/sources/wait?source_ref=note.txt&sha256="+hash+"&timeout_seconds=0", nil)
	require.Equal(t, http.StatusOK, resp.StatusCode, body)
	var result struct {
		Outcome  string `json:"outcome"`
		Recorded bool   `json:"recorded"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &result))
	require.Equal(t, "timeout", result.Outcome)
	require.False(t, result.Recorded)
	require.NotContains(t, body, `"node_id"`)
	require.NotContains(t, body, `"size"`)
	require.NotContains(t, body, `"is_current"`)
}

func TestWaitWatchedSourceWaitsForCursorAdvance(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ts, s := newBubbleTestServer(t, func(d *api.Deps) { d.Cfg.Watches = []config.WatchConfig{{Name: "notes"}} })
		run, err := s.BeginIngest(t.Context(), "watch", "notes")
		require.NoError(t, err)
		node, err := s.IngestFileExact(t.Context(), run, s.RootID(), "draft.md", testHash("before"), 5, "text/plain", "draft.md", "")
		require.NoError(t, err)
		expected := testHash("after")
		result := startWatchWait(t, ts, expected, "5")
		synctest.Wait()
		_, version, changed, err := s.SyncWatchedContent(t.Context(), "notes", "draft.md", expected, 6, "text/plain")
		require.NoError(t, err)
		require.True(t, changed)
		responseValue := <-result
		require.NoError(t, responseValue.err)
		require.Equal(t, http.StatusOK, responseValue.status, responseValue.body)
		var got struct {
			Outcome string `json:"outcome"`
			NodeID  int64  `json:"node_id"`
			Version string `json:"content_version_id"`
		}
		require.NoError(t, json.Unmarshal([]byte(responseValue.body), &got))
		require.Equal(t, "accepted", got.Outcome)
		require.Equal(t, node.ID, got.NodeID)
		require.Equal(t, version.ID, got.Version)
	})
}

// Each case seeds draft.md, optionally marks it absent before the call, then
// changes watch state while the wait polls.
func TestWaitWatchedSourceObservedTransitions(t *testing.T) {
	absent := store.WatchPresenceScan{ListedDirs: []string{""}}
	present := store.WatchPresenceScan{RegularFiles: []string{"draft.md"}}
	accept := func(t *testing.T, s *testStore, hash string) {
		_, _, _, err := s.SyncWatchedContent(t.Context(), "notes", "draft.md", hash, 2, "text/plain")
		require.NoError(t, err)
	}
	for _, tc := range []struct {
		name, expected, timeout, outcome, accepted string
		markAge                                    time.Duration // zero: no absence before the call
		during                                     func(t *testing.T, s *testStore, mark time.Time)
	}{
		{"new absence", "expected", "50", "source_missing", "", 0, func(t *testing.T, s *testStore, _ time.Time) {
			require.NoError(t, s.ReconcileWatchSourcePresence(t.Context(), "notes", absent, time.Now()))
		}},
		{"changed at deadline", "desired", "2", "source_changed", testHash("different"), 0, func(t *testing.T, s *testStore, _ time.Time) {
			accept(t, s, testHash("different"))
		}},
		{"stale absence then new bytes", "recreated", "2", "accepted", testHash("recreated"), time.Hour, func(t *testing.T, s *testStore, _ time.Time) {
			require.NoError(t, s.ReconcileWatchSourcePresence(t.Context(), "notes", present, time.Now()))
			accept(t, s, testHash("recreated"))
		}},
		{"stale absence then same bytes", "initial", "2", "accepted", testHash("initial"), time.Hour, func(t *testing.T, s *testStore, _ time.Time) {
			require.NoError(t, s.ReconcileWatchSourcePresence(t.Context(), "notes", present, time.Now()))
		}},
		{"stale absence with changed cursor", "desired", "2", "source_changed", testHash("different"), time.Hour, func(t *testing.T, s *testStore, _ time.Time) {
			accept(t, s, testHash("different"))
		}},
		{"absence reappears between polls", "desired", "2", "source_missing", "", time.Second, func(t *testing.T, s *testStore, mark time.Time) {
			require.NoError(t, s.ReconcileWatchSourcePresence(t.Context(), "notes", present, mark))
			require.NoError(t, s.ReconcileWatchSourcePresence(t.Context(), "notes", absent, mark.Add(time.Nanosecond)))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ts, s := newBubbleTestServer(t, func(d *api.Deps) { d.Cfg.Watches = []config.WatchConfig{{Name: "notes"}} })
				run, err := s.BeginIngest(t.Context(), "watch", "notes")
				require.NoError(t, err)
				_, err = s.IngestFileExact(t.Context(), run, s.RootID(), "draft.md", testHash("initial"), 1, "text/plain", "draft.md", "")
				require.NoError(t, err)
				mark := time.Now().Add(-tc.markAge)
				if tc.markAge != 0 {
					require.NoError(t, s.ReconcileWatchSourcePresence(t.Context(), "notes", absent, mark))
				}
				result := startWatchWait(t, ts, testHash(tc.expected), tc.timeout)
				synctest.Wait()
				tc.during(t, s, mark)
				response := <-result
				require.NoError(t, response.err)
				require.Equal(t, http.StatusOK, response.status, response.body)
				var got struct {
					Outcome        string `json:"outcome"`
					AcceptedSHA256 string `json:"accepted_sha256"`
				}
				require.NoError(t, json.Unmarshal([]byte(response.body), &got))
				require.Equal(t, tc.outcome, got.Outcome)
				if tc.accepted != "" {
					require.Equal(t, tc.accepted, got.AcceptedSHA256)
				}
				if tc.outcome != "accepted" {
					require.NotContains(t, response.body, `"node_id"`)
				}
			})
		})
	}
}

type watchWaitResponse struct {
	status int
	body   string
	err    error
}

func startWatchWait(t *testing.T, ts *httptest.Server, hash, timeout string) <-chan watchWaitResponse {
	t.Helper()
	result := make(chan watchWaitResponse, 1)
	go func() {
		response, body, err := try(t, ts, http.MethodGet, "/api/v1/watches/notes/sources/wait?source_ref=draft.md&sha256="+hash+"&timeout_seconds="+timeout, nil, nil)
		if err != nil {
			result <- watchWaitResponse{err: err}
			return
		}
		result <- watchWaitResponse{status: response.StatusCode, body: body}
	}()
	return result
}

func TestWaitWatchedSourceNoSearchableText(t *testing.T) {
	for _, tc := range []struct{ name, status, text string }{
		{"failed", store.ExtractionFailed, ""}, {"empty", store.ExtractionOK, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ts, s := newTestServer(t, func(d *api.Deps) { d.Cfg.Watches = []config.WatchConfig{{Name: "notes"}} })
			hash := testHash(tc.name)
			run, err := s.BeginIngest(t.Context(), "watch", "notes")
			require.NoError(t, err)
			_, err = s.IngestFileExact(t.Context(), run, s.RootID(), "draft.md", hash, 5, "text/plain", "draft.md", "")
			require.NoError(t, err)
			extraction := store.ExtractionResult{BlobHash: hash, Extractor: "plain-text", ExtractorVersion: 1, Status: tc.status, Text: tc.text}
			if tc.status == store.ExtractionFailed {
				extraction.Error = "synthetic failure"
			}
			require.NoError(t, s.RecordExtraction(t.Context(), extraction))
			resp, body := get(t, ts, "/api/v1/watches/notes/sources/wait?source_ref=draft.md&sha256="+hash+"&timeout_seconds=0", nil)
			require.Equal(t, http.StatusOK, resp.StatusCode, body)
			var got struct {
				Outcome  string `json:"outcome"`
				Indexing struct {
					Lexical string `json:"lexical"`
				} `json:"indexing"`
			}
			require.NoError(t, json.Unmarshal([]byte(body), &got))
			require.Equal(t, "accepted", got.Outcome)
			require.Equal(t, "not_indexed", got.Indexing.Lexical)
		})
	}
}

func TestWaitWatchedSourceStaleAbsenceAtDeadline(t *testing.T) {
	ts, s := newTestServer(t, func(d *api.Deps) { d.Cfg.Watches = []config.WatchConfig{{Name: "notes"}} })
	hash := testHash("stale")
	run, err := s.BeginIngest(t.Context(), "watch", "notes")
	require.NoError(t, err)
	_, err = s.IngestFileExact(t.Context(), run, s.RootID(), "draft.md", hash, 5, "text/plain", "draft.md", "")
	require.NoError(t, err)
	require.NoError(t, s.ReconcileWatchSourcePresence(t.Context(), "notes", store.WatchPresenceScan{ListedDirs: []string{""}}, time.Now().Add(-time.Hour)))
	for _, expected := range []string{hash, testHash("other")} {
		resp, body := get(t, ts, "/api/v1/watches/notes/sources/wait?source_ref=draft.md&sha256="+expected+"&timeout_seconds=0", nil)
		require.Equal(t, http.StatusOK, resp.StatusCode, body)
		var got struct {
			Outcome string `json:"outcome"`
		}
		require.NoError(t, json.Unmarshal([]byte(body), &got))
		require.Equal(t, "timeout", got.Outcome)
	}
}

func TestWaitWatchedSourceZeroSizeReceipt(t *testing.T) {
	ts, s := newTestServer(t, func(d *api.Deps) { d.Cfg.Watches = []config.WatchConfig{{Name: "notes"}} })
	hash := testHash("empty synthetic file")
	run, err := s.BeginIngest(t.Context(), "watch", "notes")
	require.NoError(t, err)
	node, err := s.IngestFileExact(t.Context(), run, s.RootID(), "empty.txt", hash, 0, "text/plain", "empty.txt", "")
	require.NoError(t, err)
	_, _, err = s.ReplaceContent(t.Context(), node.ID, node.Revision, testHash("replacement"), 1, "text/plain")
	require.NoError(t, err)
	resp, body := get(t, ts, "/api/v1/watches/notes/sources/wait?source_ref=empty.txt&sha256="+hash+"&timeout_seconds=0", nil)
	require.Equal(t, http.StatusOK, resp.StatusCode, body)
	require.True(t, strings.Contains(body, `"size":0`), body)
	require.True(t, strings.Contains(body, `"is_current":false`), body)
}
