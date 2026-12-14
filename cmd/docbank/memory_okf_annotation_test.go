package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json/v2"
	"fmt"
	"maps"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/docbank/internal/api"
	"go.kenn.io/docbank/internal/mcp"
)

func TestMemoryOKFCLIAndMCP(t *testing.T) {
	const stamp = "2026-01-02T03:04:05Z"
	obs := map[string]any{"collection_id": sourceCollection, "vault_id": sourceVault, "lineage_id": testReadLineage, "content_version_id": testReadVersion,
		"path": "restore.md", "observed_at": stamp, "node_id": 5, "sha256": fmt.Sprintf("%x", sha256.Sum256([]byte("---\ntype: Guide\n---\n"))), "size": 20}
	okf := map[string]any{"kind": "concept", "profile_state": "fail", "expiry": "stale", "status": "draft", "recorded_tier": "human-reviewed", "review_applicability": "unknown", "findings": []string{"profile.missing_title"}}
	setupFakeDaemon(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/vault":
			assert.NoError(t, json.MarshalWrite(w, map[string]string{"vault_id": sourceVault}))
		case "/api/v1/memory/collections/" + sourceCollection + "/sources":
			item := map[string]any{"okf": okf, "readiness": "ready"}
			maps.Copy(item, obs)
			if r.URL.Query().Has("q") {
				item["snippet"] = "restore"
			}
			assert.NoError(t, json.MarshalWrite(w, map[string]any{"items": []any{item}, "complete_as_of": stamp, "capture_mode": "native", "total": 1}))
		case "/api/v1/memory/read":
			assert.NoError(t, json.MarshalWrite(w, map[string]any{"observation": obs, "selection": "current", "is_current": true, "indexing": map[string]string{"lexical": "ready"}, "offset": 0, "complete": false, "next_offset": 1, "section_start": 0, "section_end": 20, "start": 0, "end": 1, "data_base64": "LQ==", "okf": okf}))
		default:
			t.Errorf("unexpected request %s", r.URL)
			http.NotFound(w, r)
		}
	})
	client := startWorkflowMCP(t, mcp.ServerOptions{})
	for _, tc := range []struct {
		tool  string
		args  []string
		input map[string]any
	}{
		{"list_memory_sources", []string{"list"}, map[string]any{}},
		{"search_memory_sources", []string{"search", "restore"}, map[string]any{"q": "restore"}},
		{"read_memory", []string{"read", "--path", "restore.md", "--max-bytes", "1"}, map[string]any{"path": "restore.md", "max_bytes": 1, "offset": 0}},
	} {
		t.Run(tc.tool, func(t *testing.T) {
			args := append([]string{"memory"}, tc.args...)
			args = append(args, "--collection", sourceCollection)
			tc.input["collection_id"] = sourceCollection
			out, err := runCLI(t, append(args, "--json")...)
			require.NoError(t, err)
			require.Contains(t, out, "profile.missing_title")
			var result map[string]any
			require.NoError(t, json.Unmarshal(client.call(t, tc.tool, tc.input), &result))
			require.Equal(t, "private", result["cacheScope"])
			require.EqualValues(t, 0, result["ttlMs"])
			delete(result, "cacheScope")
			delete(result, "ttlMs")
			wire, err := json.Marshal(result)
			require.NoError(t, err)
			require.JSONEq(t, out, string(wire))
			human, err := runCLI(t, args...)
			require.NoError(t, err)
			for _, label := range []string{"Curated check failed", "Stale", "Recorded human review · applicability unknown", "Support unchecked", "draft"} {
				require.Contains(t, human, label)
			}
			if tc.tool == "read_memory" {
				var raw, diag bytes.Buffer
				resetFlags(rootCmd)
				require.Equal(t, exitSuccess, runProcess(append(args, "--raw"), &raw, &diag), diag.String())
				require.Equal(t, "-", raw.String())
			}
		})
	}
}

func TestMemoryOKFOptionalLabels(t *testing.T) {
	var b bytes.Buffer
	for _, state := range []string{"", "ordinary", "pass"} {
		b.Reset()
		var a *api.MemoryOKFAnnotation
		if state != "" {
			a = &api.MemoryOKFAnnotation{Kind: "untyped", ProfileState: state}
		}
		require.NoError(t, writeMemorySources(&b, api.MemorySourcePage{Items: []api.MemorySource{{OKF: a}}}))
		if state == "" {
			require.NotContains(t, b.String(), "Support unchecked")
			continue
		}
		require.Contains(t, b.String(), map[string]string{"ordinary": "Plain Markdown", "pass": "Curated"}[state])
	}
}
