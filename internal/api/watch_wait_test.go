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
	url := "/api/v1/watches/notes/sources/wait?source_ref=notes%2Ftoday.md&sha256=" + hash + "&timeout_seconds=0"
	read := func() (result struct {
		Outcome          string `json:"outcome"`
		NodeID           int64  `json:"node_id"`
		ContentVersionID string `json:"content_version_id"`
		SHA256           string `json:"sha256"`
		Size             int64  `json:"size"`
		IsCurrent        bool   `json:"is_current"`
		Indexing         struct {
			Lexical string `json:"lexical"`
		} `json:"indexing"`
	}) {
		t.Helper()
		resp, body := get(t, ts, url, nil)
		require.Equal(t, http.StatusOK, resp.StatusCode, body)
		require.NoError(t, json.Unmarshal([]byte(body), &result))
		return result
	}
	got := read()
	require.Equal(t, "accepted", got.Outcome)
	require.Equal(t, node.ID, got.NodeID)
	require.Equal(t, node.CurrentVersionID, got.ContentVersionID)
	require.Equal(t, hash, got.SHA256)
	require.Equal(t, int64(len(content)), got.Size)
	require.True(t, got.IsCurrent)
	require.Equal(t, "pending", got.Indexing.Lexical)
	require.NoError(t, s.RecordExtraction(t.Context(), store.ExtractionResult{
		BlobHash: hash, Extractor: "plain-text", ExtractorVersion: 1,
		Status: store.ExtractionOK, Text: string(content),
	}))
	require.Equal(t, "ready", read().Indexing.Lexical)
	_, _, err = s.ReplaceContent(t.Context(), node.ID, node.Revision, testHash("other"), 5, "text/plain")
	require.NoError(t, err)
	got = read()
	require.Equal(t, "accepted", got.Outcome)
	require.Equal(t, node.CurrentVersionID, got.ContentVersionID)
	require.False(t, got.IsCurrent)
	require.Equal(t, "not_current", got.Indexing.Lexical)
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

func TestWaitWatchedSourceReportsChangedAtDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ts, s := newBubbleTestServer(t, func(d *api.Deps) { d.Cfg.Watches = []config.WatchConfig{{Name: "notes"}} })
		run, err := s.BeginIngest(t.Context(), "watch", "notes")
		require.NoError(t, err)
		_, err = s.IngestFileExact(t.Context(), run, s.RootID(), "draft.md", testHash("initial"), 1, "text/plain", "draft.md", "")
		require.NoError(t, err)
		result := startWatchWait(t, ts, testHash("desired"), "2")
		synctest.Wait()
		_, _, _, err = s.SyncWatchedContent(t.Context(), "notes", "draft.md", testHash("different"), 2, "text/plain")
		require.NoError(t, err)
		var got struct {
			Outcome        string `json:"outcome"`
			AcceptedSHA256 string `json:"accepted_sha256"`
		}
		responseValue := <-result
		require.NoError(t, responseValue.err)
		require.Equal(t, http.StatusOK, responseValue.status, responseValue.body)
		require.NoError(t, json.Unmarshal([]byte(responseValue.body), &got))
		require.Equal(t, "source_changed", got.Outcome)
		require.NotContains(t, responseValue.body, `"node_id"`)
		require.Equal(t, testHash("different"), got.AcceptedSHA256)
	})
}

func TestWaitWatchedSourceStaleAbsenceDoesNotStopNewAcceptance(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ts, s := newBubbleTestServer(t, func(d *api.Deps) { d.Cfg.Watches = []config.WatchConfig{{Name: "notes"}} })
		run, err := s.BeginIngest(t.Context(), "watch", "notes")
		require.NoError(t, err)
		_, err = s.IngestFileExact(t.Context(), run, s.RootID(), "draft.md", testHash("initial"), 1, "text/plain", "draft.md", "")
		require.NoError(t, err)
		require.NoError(t, s.ReconcileWatchSourcePresence(t.Context(), "notes", store.WatchPresenceScan{ListedDirs: []string{""}}, time.Now().Add(-time.Hour)))
		expected := testHash("recreated")
		result := startWatchWait(t, ts, expected, "2")
		synctest.Wait()
		require.NoError(t, s.ReconcileWatchSourcePresence(t.Context(), "notes", store.WatchPresenceScan{RegularFiles: []string{"draft.md"}}, time.Now()))
		_, _, _, err = s.SyncWatchedContent(t.Context(), "notes", "draft.md", expected, 2, "text/plain")
		require.NoError(t, err)
		var got struct {
			Outcome string `json:"outcome"`
		}
		responseValue := <-result
		require.NoError(t, responseValue.err)
		require.Equal(t, http.StatusOK, responseValue.status, responseValue.body)
		require.NoError(t, json.Unmarshal([]byte(responseValue.body), &got))
		require.Equal(t, "accepted", got.Outcome)
	})
}

func TestWaitWatchedSourceReportsNewAbsence(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ts, s := newBubbleTestServer(t, func(d *api.Deps) { d.Cfg.Watches = []config.WatchConfig{{Name: "notes"}} })
		run, err := s.BeginIngest(t.Context(), "watch", "notes")
		require.NoError(t, err)
		_, err = s.IngestFileExact(t.Context(), run, s.RootID(), "draft.md", testHash("initial"), 1, "text/plain", "draft.md", "")
		require.NoError(t, err)
		result := startWatchWait(t, ts, testHash("expected"), "50")
		synctest.Wait()
		require.NoError(t, s.ReconcileWatchSourcePresence(t.Context(), "notes", store.WatchPresenceScan{ListedDirs: []string{""}}, time.Now()))
		var got struct {
			Outcome string `json:"outcome"`
		}
		responseValue := <-result
		require.NoError(t, responseValue.err)
		require.Equal(t, http.StatusOK, responseValue.status, responseValue.body)
		require.NoError(t, json.Unmarshal([]byte(responseValue.body), &got))
		require.Equal(t, "source_missing", got.Outcome)
		require.NotContains(t, responseValue.body, `"node_id"`)
	})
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

func TestWaitWatchedSourceBackslashReference(t *testing.T) {
	ts, s := newTestServer(t, func(d *api.Deps) { d.Cfg.Watches = []config.WatchConfig{{Name: "notes"}} })
	hash := testHash("backslash")
	run, err := s.BeginIngest(t.Context(), "watch", "notes")
	require.NoError(t, err)
	_, err = s.IngestFileExact(t.Context(), run, s.RootID(), "draft.md", hash, 5, "text/plain", `notes\draft.md`, "")
	require.NoError(t, err)
	resp, body := get(t, ts, "/api/v1/watches/notes/sources/wait?source_ref=notes%5Cdraft.md&sha256="+hash+"&timeout_seconds=0", nil)
	require.Equal(t, http.StatusOK, resp.StatusCode, body)
	require.Contains(t, body, `"outcome":"accepted"`)
}

func TestWaitWatchedSourceAcceptsSameBytesAfterPresenceClears(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ts, s := newBubbleTestServer(t, func(d *api.Deps) { d.Cfg.Watches = []config.WatchConfig{{Name: "notes"}} })
		hash := testHash("initial")
		run, err := s.BeginIngest(t.Context(), "watch", "notes")
		require.NoError(t, err)
		_, err = s.IngestFileExact(t.Context(), run, s.RootID(), "draft.md", hash, 1, "text/plain", "draft.md", "")
		require.NoError(t, err)
		require.NoError(t, s.ReconcileWatchSourcePresence(t.Context(), "notes", store.WatchPresenceScan{ListedDirs: []string{""}}, time.Now().Add(-time.Hour)))
		response := startWatchWait(t, ts, hash, "2")
		synctest.Wait()
		require.NoError(t, s.ReconcileWatchSourcePresence(t.Context(), "notes", store.WatchPresenceScan{RegularFiles: []string{"draft.md"}}, time.Now()))
		got := <-response
		require.NoError(t, got.err)
		require.Equal(t, http.StatusOK, got.status, got.body)
		var result struct {
			Outcome string `json:"outcome"`
		}
		require.NoError(t, json.Unmarshal([]byte(got.body), &result))
		require.Equal(t, "accepted", result.Outcome)
	})
}

func TestWaitWatchedSourceAbsenceReappearsBetweenPolls(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ts, s := newBubbleTestServer(t, func(d *api.Deps) { d.Cfg.Watches = []config.WatchConfig{{Name: "notes"}} })
		run, err := s.BeginIngest(t.Context(), "watch", "notes")
		require.NoError(t, err)
		_, err = s.IngestFileExact(t.Context(), run, s.RootID(), "draft.md", testHash("initial"), 1, "text/plain", "draft.md", "")
		require.NoError(t, err)
		old := time.Now().Add(-time.Second)
		absent := store.WatchPresenceScan{ListedDirs: []string{""}}
		require.NoError(t, s.ReconcileWatchSourcePresence(t.Context(), "notes", absent, old))
		result := startWatchWait(t, ts, testHash("desired"), "2")
		synctest.Wait()
		require.NoError(t, s.ReconcileWatchSourcePresence(t.Context(), "notes", store.WatchPresenceScan{RegularFiles: []string{"draft.md"}}, old))
		require.NoError(t, s.ReconcileWatchSourcePresence(t.Context(), "notes", absent, old.Add(time.Nanosecond)))
		response := <-result
		require.NoError(t, response.err)
		var got struct {
			Outcome string `json:"outcome"`
		}
		require.NoError(t, json.Unmarshal([]byte(response.body), &got))
		require.Equal(t, "source_missing", got.Outcome)
	})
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

func TestWaitWatchedSourceStaleAbsenceWithChangedCursorAtDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ts, s := newBubbleTestServer(t, func(d *api.Deps) { d.Cfg.Watches = []config.WatchConfig{{Name: "notes"}} })
		run, err := s.BeginIngest(t.Context(), "watch", "notes")
		require.NoError(t, err)
		_, err = s.IngestFileExact(t.Context(), run, s.RootID(), "draft.md", testHash("initial"), 1, "text/plain", "draft.md", "")
		require.NoError(t, err)
		require.NoError(t, s.ReconcileWatchSourcePresence(t.Context(), "notes", store.WatchPresenceScan{ListedDirs: []string{""}}, time.Now().Add(-time.Hour)))
		result := startWatchWait(t, ts, testHash("desired"), "2")
		synctest.Wait()
		_, _, _, err = s.SyncWatchedContent(t.Context(), "notes", "draft.md", testHash("different"), 2, "text/plain")
		require.NoError(t, err)
		response := <-result
		require.NoError(t, response.err)
		var got struct {
			Outcome string `json:"outcome"`
		}
		require.NoError(t, json.Unmarshal([]byte(response.body), &got))
		require.Equal(t, "source_changed", got.Outcome)
	})
}
