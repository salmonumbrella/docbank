package main

import (
	"encoding/json/v2"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.kenn.io/docbank/internal/mcp"
)

const (
	sourceCollection = "93a12748-f249-4c36-8ce6-4c6631abf242"
	sourceVault      = "00000000-0000-4000-8000-000000000002"
)

func TestMemorySourcesCLIAndMCP(t *testing.T) {
	const query = "restore + drills"
	snippet := "restore\nnow" + strings.Repeat("é", 229) // 240 runes
	ref := map[string]any{"vault_id": sourceVault, "collection_id": sourceCollection}
	collections := map[string]any{"items": []any{ref}}
	page := func(search bool) map[string]any {
		item := map[string]any{
			"collection_id": sourceCollection, "vault_id": sourceVault,
			"lineage_id":         "00000000-0000-4000-8000-000000000003",
			"content_version_id": "00000000-0000-4000-8000-000000000004",
			"node_id":            42, "sha256": strings.Repeat("a", 64), "size": 512, "path": "ops/drills/restore\nnotes.md",
			"observed_at": "2026-01-02T03:04:05.000000123Z", "readiness": "pending",
		}
		if search {
			item["readiness"] = "partial"
			item["snippet"] = snippet
		}
		return map[string]any{
			"items": []any{item}, "complete_as_of": "2026-01-02T03:05:00Z",
			"capture_mode": "polling", "total": 3, "next": "second.page",
		}
	}
	setupFakeDaemon(t, func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodGet, r.Method)
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/vault":
			assert.NoError(t, json.MarshalWrite(w, map[string]string{"vault_id": sourceVault}))
		case "/api/v1/memory/collections":
			assert.Empty(t, r.URL.RawQuery)
			assert.NoError(t, json.MarshalWrite(w, collections))
		case "/api/v1/memory/collections/" + sourceCollection + "/sources":
			if r.URL.Query().Get("q") == "absent" {
				assert.Equal(t, url.Values{"limit": {"20"}, "q": {"absent"}}, r.URL.Query())
				_, _ = fmt.Fprint(w, `{"items":[],"total":0,"complete_as_of":"2026-01-02T03:05:00Z","capture_mode":"native"}`)
				return
			}
			search := r.URL.Query().Has("q")
			want := url.Values{"limit": {"1"}}
			if r.URL.Query().Get("q") == "restore" {
				want.Set("q", "restore")
				want.Set("folder", "ops")
			} else if search {
				want.Set("q", query)
				want.Set("cursor", "first.page")
			}
			assert.Equal(t, want, r.URL.Query())
			assert.NoError(t, json.MarshalWrite(w, page(search)))
		default:
			t.Errorf("unexpected request %s", r.URL)
			http.NotFound(w, r)
		}
	})
	client := startWorkflowMCP(t, mcp.ServerOptions{})
	for _, tc := range []struct {
		tool        string
		args        []string
		input, want map[string]any
	}{
		{"list_memory_collections", []string{"collections"}, map[string]any{}, collections},
		{"list_memory_sources", []string{"list", "--collection", sourceCollection, "--limit", "1"}, map[string]any{"collection_id": sourceCollection, "limit": 1}, page(false)},
		{"search_memory_sources", []string{"search", "--collection", sourceCollection, query, "--limit", "1", "--cursor", "first.page"}, map[string]any{"collection_id": sourceCollection, "limit": 1, "q": query, "cursor": "first.page"}, page(true)},
		{"search_memory_sources", []string{"search", "--collection", sourceCollection, "--folder", "ops/", "restore", "--limit", "1"}, map[string]any{"collection_id": sourceCollection, "limit": 1, "q": "restore", "folder": "ops/"}, page(true)},
	} {
		t.Run(tc.tool, func(t *testing.T) {
			args := append([]string{"memory"}, tc.args...)
			out, err := runCLI(t, append(args, "--json")...)
			require.NoError(t, err)
			expected, err := json.Marshal(tc.want)
			require.NoError(t, err)
			require.JSONEq(t, string(expected), out)
			var got map[string]any
			require.NoError(t, json.Unmarshal(client.call(t, tc.tool, tc.input), &got))
			require.Equal(t, "private", got["cacheScope"])
			require.EqualValues(t, 0, got["ttlMs"])
			delete(got, "ttlMs")
			delete(got, "cacheScope")
			encoded, err := json.Marshal(got)
			require.NoError(t, err)
			require.JSONEq(t, out, string(encoded))
			human, err := runCLI(t, args...)
			require.NoError(t, err)
			if tc.tool == "list_memory_collections" {
				require.Contains(t, human, sourceCollection)
				require.Contains(t, human, sourceVault)
				return
			}
			for _, s := range []string{"2026-01-02T03:05:00Z", "polling", "2026-01-02T03:04:05.000000123Z", "--cursor second.page", `"ops/drills/restore\nnotes.md"`} {
				require.Contains(t, human, s)
			}
			if tc.tool == "list_memory_sources" {
				require.Contains(t, human, "pending")
			} else {
				require.Contains(t, human, fmt.Sprintf("snippet=%q", snippet))
			}
		})
	}
	t.Run("empty search", func(t *testing.T) {
		out, err := runCLI(t, "memory", "search", "--collection", sourceCollection, "absent", "--json")
		require.NoError(t, err)
		require.JSONEq(t, `{"items":[],"total":0,"complete_as_of":"2026-01-02T03:05:00Z","capture_mode":"native"}`, out)
		raw := client.call(t, "search_memory_sources", map[string]any{"collection_id": sourceCollection, "q": "absent"})
		require.JSONEq(t, `{"items":[],"total":0,"complete_as_of":"2026-01-02T03:05:00Z","capture_mode":"native","cacheScope":"private","ttlMs":0}`, string(raw))
	})
}

func TestMemorySourcesFolderNoFallback(t *testing.T) {
	setupFakeDaemon(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/vault" {
			w.Header().Set("Content-Type", "application/json")
			assert.NoError(t, json.MarshalWrite(w, map[string]string{"vault_id": sourceVault}))
			return
		}
		// A daemon without folder support rejects unknown query parameters.
		assert.Equal(t, url.Values{"limit": {"20"}, "q": {"restore"}, "folder": {"ops"}}, r.URL.Query())
		w.Header().Set("Content-Type", "application/problem+json")
		w.WriteHeader(http.StatusUnprocessableEntity)
		_, _ = fmt.Fprint(w, `{"status":422,"code":"validation","detail":"denied-canary"}`)
	})
	out, err := runCLI(t, "memory", "search", "--collection", sourceCollection, "--folder", "ops", "restore")
	require.ErrorContains(t, err, "invalid")
	require.NotContains(t, err.Error(), "denied-canary")
	require.Equal(t, exitUsage, commandExitCode(err, true))
	require.Empty(t, out)
}

func TestMemorySourcesCLIFailures(t *testing.T) {
	for _, tc := range []struct {
		status int
		code   string
		exit   int
		want   string
	}{
		{404, "memory_unavailable", exitNotFound, "unavailable"},
		{409, "memory_stale", exitStale, "stale"},
		{503, "memory_unknown", exitGeneral, "unknown"},
		{422, "validation", exitUsage, "invalid"},
		{404, "", exitGeneral, "does not support"},
	} {
		t.Run(tc.want, func(t *testing.T) {
			setupFakeDaemon(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/v1/vault" {
					w.Header().Set("Content-Type", "application/json")
					assert.NoError(t, json.MarshalWrite(w, map[string]string{"vault_id": sourceVault}))
					return
				}
				if tc.code == "" {
					http.NotFound(w, r)
					return
				}
				w.Header().Set("Content-Type", "application/problem+json")
				w.WriteHeader(tc.status)
				_, _ = fmt.Fprintf(w, `{"status":%d,"code":%q,"detail":"denied-canary.md"}`, tc.status, tc.code)
			})
			out, err := runCLI(t, "memory", "list", "--collection", sourceCollection, "--cursor", "other.collection", "--json")
			require.ErrorContains(t, err, tc.want)
			require.NotContains(t, err.Error(), "denied-canary")
			require.Equal(t, tc.exit, commandExitCode(err, true))
			require.Empty(t, out)
		})
	}
}

func TestMemorySourcesCLIArguments(t *testing.T) {
	setupFakeDaemon(t, func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected request %s", r.URL)
		http.NotFound(w, r)
	})
	for _, args := range [][]string{
		{"list"}, {"collections", "path"}, {"list", "--collection", "alias"}, {"list", "--collection", sourceCollection, "query"},
		{"list", "--collection", sourceCollection, "--limit", "0"}, {"list", "--collection", sourceCollection, "--cursor", ""},
		{"search", "--collection", sourceCollection, "q", "--limit", "101"}, {"search", "--collection", sourceCollection},
		{"search", "--collection", sourceCollection, "   "},
		{"list", "--collection", sourceCollection, "--folder", "ops"},
		{"search", "--collection", sourceCollection, "--folder", "ops", "--folder", "ops", "restore"},
		{"search", "--collection", sourceCollection, "--folder=", "restore"},
		{"search", "--collection", sourceCollection, "--folder", "   ", "restore"},
		{"search", "--collection", sourceCollection, "--folder", "/", "restore"},
		{"search", "--collection", sourceCollection, "--folder", "/ops", "restore"},
		{"search", "--collection", sourceCollection, "--folder", "ops/.hidden", "restore"},
		{"search", "--collection", sourceCollection, "--folder", "ops/../other", "restore"},
		{"search", "--collection", sourceCollection, "--folder", "ops//", "restore"},
	} {
		out, err := runCLI(t, append([]string{"memory"}, args...)...)
		require.Error(t, err, "%v", args)
		require.Empty(t, out)
	}
}
