package mcp

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/stretchr/testify/require"
)

const memorySourceID = "93a12748-f249-4c36-8ce6-4c6631abf242"

func TestMemorySourcesArguments(t *testing.T) {
	daemon := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected request %s", r.URL)
		http.NotFound(w, r)
	}))
	t.Cleanup(daemon.Close)
	server := newServerWithOptionsAndDaemon(testImplementation(), ServerOptions{}, exportTestLease(t, daemon.URL))
	for _, tc := range []struct {
		tool string
		args map[string]any
	}{
		{"list_memory_collections", map[string]any{"path": "/denied"}},
		{"list_memory_sources", map[string]any{}},
		{"list_memory_sources", map[string]any{"collection_id": memorySourceID, "q": "query"}},
		{"list_memory_sources", map[string]any{"collection_id": "alias"}},
		{"list_memory_sources", map[string]any{"collection_id": memorySourceID, "limit": 0}},
		{"list_memory_sources", map[string]any{"collection_id": memorySourceID, "cursor": ""}},
		{"search_memory_sources", map[string]any{"collection_id": memorySourceID, "q": "q", "limit": 101}},
		{"search_memory_sources", map[string]any{"collection_id": memorySourceID}},
		{"search_memory_sources", map[string]any{"collection_id": memorySourceID, "q": " \t "}},
	} {
		raw := exchangeRaw(t, server, requestFor("tools/call", map[string]any{"name": tc.tool, "arguments": tc.args}))
		require.EqualValues(t, jsonrpc.CodeInvalidParams, decodeWireError(t, raw).Code, "%s %v", tc.tool, tc.args)
	}
}

func TestMemorySourcesProblems(t *testing.T) {
	for code, status := range map[string]int{"memory_unavailable": 404, "memory_stale": 409, "memory_unknown": 503, "validation": 422} {
		t.Run(code, func(t *testing.T) {
			daemon := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/v1/vault" {
					w.Header().Set("Content-Type", "application/json")
					_, _ = fmt.Fprint(w, `{"vault_id":"00000000-0000-4000-8000-000000000002"}`)
					return
				}
				w.Header().Set("Content-Type", "application/problem+json")
				w.WriteHeader(status)
				_, _ = fmt.Fprintf(w, `{"status":%d,"code":%q,"detail":"denied-canary.md"}`, status, code)
			}))
			t.Cleanup(daemon.Close)
			server := newServerWithOptionsAndDaemon(testImplementation(), ServerOptions{}, exportTestLease(t, daemon.URL))
			raw := exchangeRaw(t, server, requestFor("tools/call", map[string]any{"name": "search_memory_sources", "arguments": map[string]any{"collection_id": memorySourceID, "q": "restore", "cursor": "tampered.signature"}}))
			require.NotContains(t, string(raw), "denied-canary")
			result := decodeResult(t, raw)
			require.Equal(t, true, result["isError"])
			require.Equal(t, code, objectField(t, result, "structuredContent")["code"])
		})
	}
}
