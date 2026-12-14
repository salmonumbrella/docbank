package main

import (
	"bytes"
	"encoding/json/v2"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.kenn.io/docbank/internal/api"
	"go.kenn.io/docbank/internal/store"

	"github.com/stretchr/testify/require"
)

const okfTestCollection = "00000000-0000-4000-8000-000000000001"

func TestMemoryOKFStrict(t *testing.T) {
	for _, tc := range []struct {
		base, profile, coverage string
		fails                   bool
	}{
		{"pass", "pass", "complete", false}, {"fail", "pass", "complete", true}, {"pass", "fail", "complete", true},
		{"unknown", "pass", "complete", true}, {"pass", "unknown", "partial", true}, {"pass", "pass", "partial", true},
	} {
		t.Run(tc.base+"-"+tc.profile+"-"+tc.coverage, func(t *testing.T) {
			base, profile, coverage := tc.base, tc.profile, tc.coverage
			setupFakeDaemon(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/v1/vault" {
					_, _ = w.Write([]byte(`{"vault_id":"00000000-0000-4000-8000-000000000002"}`))
					return
				}
				if r.URL.RequestURI() != "/api/v1/memory/okf" || r.Method != http.MethodPost {
					t.Errorf("unexpected %s %s", r.Method, r.URL)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				var q map[string]string
				if err := json.UnmarshalRead(r.Body, &q); err != nil || q["collection_id"] != okfTestCollection || q["mode"] != "validate" || len(q) != 2 {
					t.Errorf("invalid request %v: %v", q, err)
				}
				w.Header().Set("Content-Type", "application/json")
				if err := json.MarshalWrite(w, map[string]any{"collection_id": okfTestCollection, "mode": "validate", "profile": "curated", "coverage": coverage, "base_state": base, "profile_state": profile, "items": []any{}, "logs": []any{}}); err != nil {
					t.Error(err)
				}
			})
			for _, strict := range []bool{false, true} {
				resetFlags(rootCmd)
				var out, diag bytes.Buffer
				args := []string{"memory", "okf", "validate", "--collection", okfTestCollection, "--json"}
				if strict {
					args = append(args, "--strict")
				}
				code := runProcess(args, &out, &diag)
				want := exitSuccess
				if strict && tc.fails {
					want = exitGeneral
					require.Contains(t, diag.String(), "strict")
				}
				require.Equal(t, want, code, diag.String())
				var report map[string]any
				require.NoError(t, json.Unmarshal(out.Bytes(), &report))
				require.Equal(t, profile, report["profile_state"])
				require.Equal(t, base, report["base_state"])
				require.Equal(t, coverage, report["coverage"])
			}
		})
	}
}

func TestMemoryOKFInvalidFlags(t *testing.T) {
	setupFakeDaemon(t, func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("invalid selector reached daemon %s", r.URL.Path)
		w.WriteHeader(http.StatusBadRequest)
	})
	for _, args := range [][]string{
		{"validate", "--path="}, {"validate", "--folder="}, {"validate", "--folder", "../ops"}, {"validate", "--path", "ops/a.md", "--folder", "ops"},
		{"validate", "--date", "2026-12-14"}, {"navigate", "--path", "index.md"}, {"navigate", "--strict"}, {"navigate", "--date", "2026-12-14"},
		{"log"}, {"log", "--date", "2026-02-29"}, {"log", "--date", "2026-12-14", "--strict"}, {"log", "--date", "2026-12-14", "--path", "log.md"},
	} {
		resetFlags(rootCmd)
		var out, diag bytes.Buffer
		code := runProcess(append(append([]string{"memory", "okf"}, args...), "--collection", okfTestCollection), &out, &diag)
		require.Equal(t, exitUsage, code, "%v: %s", args, diag.String())
		require.Empty(t, out.String())
	}
}

func TestMemoryOKFCheckpoint(t *testing.T) {
	checkpoint, _ := setupMemoryHoldWatch(t)
	var first store.MemoryObservation
	raw := checkpoint("---\ntype: Guide\n---\nRestore")
	require.NoError(t, json.Unmarshal([]byte(raw), &first))
	validate := func(path bool, want int) api.MemoryOKFReport {
		t.Helper()
		args := []string{"memory", "okf", "validate", "--collection", first.CollectionID, "--strict", "--json"}
		if path {
			args = append(args, "--path", first.Path)
		}
		// A checkpoint acknowledges one save. Wait for the inventory barrier
		// without retrying validation failures or other unexpected responses.
		var out, diag bytes.Buffer
		deadline := time.Now().Add(15 * time.Second)
		poll := time.NewTicker(100 * time.Millisecond)
		defer poll.Stop()
		for {
			resetFlags(rootCmd)
			out.Reset()
			diag.Reset()
			code := runProcess(args, &out, &diag)
			if code != exitBusy || time.Now().After(deadline) {
				require.Equal(t, want, code, diag.String())
				break
			}
			<-poll.C
		}
		var r api.MemoryOKFReport
		require.NoError(t, json.Unmarshal(out.Bytes(), &r))
		require.Len(t, r.Items, 1)
		return r
	}
	report := validate(true, exitGeneral)
	require.Equal(t, "pass", report.BaseState)
	require.Equal(t, "fail", report.ProfileState)
	require.Equal(t, first.ContentVersionID, report.Items[0].ContentVersionID)
	receipt := filepath.Join(t.TempDir(), "receipt.json")
	require.NoError(t, os.WriteFile(receipt, []byte(raw), 0600))
	out, err := runCLI(t, "memory", "holds", "create", "--receipt", receipt, "--key", "guide", "--reason", "Drill", "--json")
	require.NoError(t, err)
	require.Contains(t, out, first.ContentVersionID)
	checkpoint("plain")
	require.Equal(t, "ordinary", validate(false, exitSuccess).Items[0].OKF.ProfileState)
	require.Equal(t, "fail", validate(true, exitGeneral).ProfileState)
	checkpoint("---\ntype: Guide\ntitle: Restore\ndescription: Restore a workspace.\ngenerated: {by: tool/v1, at: '2000-01-01T00:00:00Z'}\nstale_after: 2001-01-01\n---\nA")
	stale := validate(true, exitSuccess)
	require.Equal(t, "stale", stale.Items[0].OKF.Expiry)
	require.NotEqual(t, first.ContentVersionID, stale.Items[0].ContentVersionID)
}

func TestMemoryOKFCLIViews(t *testing.T) {
	setupFakeDaemon(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/vault" {
			_, _ = w.Write([]byte(`{"vault_id":"00000000-0000-4000-8000-000000000002"}`))
			return
		}
		var q api.MemoryOKFRequest
		if err := json.UnmarshalRead(r.Body, &q); err != nil || q.Folder != "ops" {
			t.Errorf("bad request %v %v", q, err)
		}
		report := api.MemoryOKFReport{CollectionID: q.CollectionID, Mode: q.Mode, Folder: q.Folder, Path: q.Path, Date: q.Date, Profile: "curated", BaseState: "pass", ProfileState: "pass", Coverage: "complete"}
		if q.Mode == "navigate" {
			report.Origin = "synthesized"
			report.Paths = []string{"ops/sub/"}
		} else if q.Mode != "log" || q.Date != "2026-12-14" {
			t.Errorf("unexpected selection %+v", q)
		}
		if err := json.MarshalWrite(w, report); err != nil {
			t.Error(err)
		}
	})
	for _, mode := range []string{"navigate", "log"} {
		args := []string{"memory", "okf", mode, "--collection", okfTestCollection, "--folder", "ops"}
		if mode == "log" {
			args = append(args, "--date", "2026-12-14")
		}
		out, err := runCLI(t, args...)
		require.NoError(t, err)
		require.Contains(t, out, "coverage=complete")
		if mode == "navigate" {
			require.Contains(t, out, "ops/sub/")
		} else {
			require.Contains(t, out, "2026-12-14")
		}
	}
	var out strings.Builder
	require.NoError(t, writeMemoryOKF(&out, api.MemoryOKFReport{Mode: "navigate", Origin: "stored", IndexObservation: &store.MemoryObservation{}, IndexBytes: []byte("\x1b[2J")}, false))
	require.Contains(t, out.String(), `\x1b`)
	require.NotContains(t, out.String(), "\x1b")
}

func TestMemoryOKFCLIProblems(t *testing.T) {
	for _, tc := range []struct {
		status  int
		problem string
		exit    int
	}{
		{404, "memory_unavailable", exitNotFound},
		{409, "memory_stale", exitStale},
		{503, "memory_pending", exitBusy},
		{413, "memory_okf_limit", exitUsage},
		{422, "memory_invalid", exitUsage},
		{500, "memory_integrity", exitIntegrity},
	} {
		t.Run(tc.problem, func(t *testing.T) {
			setupFakeDaemon(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if r.URL.Path == "/api/v1/vault" {
					_, _ = w.Write([]byte(`{"vault_id":"00000000-0000-4000-8000-000000000002"}`))
					return
				}
				w.WriteHeader(tc.status)
				if err := json.MarshalWrite(w, api.NewError(tc.status, tc.problem, "secret.md canary")); err != nil {
					t.Error(err)
				}
			})
			resetFlags(rootCmd)
			var out, diag bytes.Buffer
			code := runProcess([]string{"memory", "okf", "validate", "--strict", "--json", "--collection", okfTestCollection}, &out, &diag)
			require.Equal(t, tc.exit, code, diag.String())
			require.Empty(t, out.String())
			require.NotEmpty(t, diag.String())
			require.NotContains(t, diag.String(), "secret.md")
		})
	}
}
