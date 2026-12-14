package mcp

import (
	"context"
	"encoding/json/v2"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.kenn.io/docbank/internal/api"
	"go.kenn.io/docbank/internal/daemonconn"
)

func TestMemoryDiscoveryTools(t *testing.T) {
	raw, err := os.ReadFile("../daemonconn/testdata/memory_discovery.json")
	require.NoError(t, err)
	var cases []struct {
		Tool    string         `json:"tool"`
		Path    string         `json:"path"`
		Request map[string]any `json:"request"`
		Report  map[string]any `json:"report"`
	}
	require.NoError(t, json.Unmarshal(raw, &cases))
	require.Len(t, cases, 4)
	for _, tc := range cases {
		t.Run(tc.Tool, func(t *testing.T) {
			var denied, mismatch atomic.Bool
			daemon := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.Header().Set("Cache-Control", "no-store")
				if r.URL.Path == "/api/v1/vault" {
					_, _ = io.WriteString(w, `{"vault_id":"00000000-0000-4000-8000-000000000002"}`)
					return
				}
				assert.Equal(t, http.MethodPost, r.Method)
				assert.Equal(t, tc.Path, r.URL.RequestURI())
				var got map[string]any
				assert.NoError(t, json.UnmarshalRead(r.Body, &got))
				assert.Equal(t, tc.Request, got)
				if denied.Load() {
					w.WriteHeader(http.StatusNotFound)
					assert.NoError(t, json.MarshalWrite(w, api.NewError(http.StatusNotFound, "memory_unavailable", "secret.md")))
					return
				}
				reply := maps.Clone(tc.Report)
				if mismatch.Load() {
					reply["collection_id"] = "00000000-0000-4000-8000-000000000007"
				}
				assert.NoError(t, json.MarshalWrite(w, reply))
			}))
			t.Cleanup(daemon.Close)
			server := newServerWithOptionsAndDaemon(testImplementation(), ServerOptions{}, exportTestLease(t, daemon.URL))
			listed := listedToolsByName(t, decodeResult(t, exportExchange(t, server, "stdio", "tools/list", nil)))
			hints := objectField(t, listed[tc.Tool], "annotations")
			require.Equal(t, true, hints["readOnlyHint"])
			require.Equal(t, true, hints["idempotentHint"])
			require.Equal(t, false, hints["destructiveHint"])
			for _, transport := range []string{"stdio", "http"} {
				mismatch.Store(false)
				for _, deny := range []bool{false, true} {
					denied.Store(deny)
					wire := exportExchange(t, server, transport, "tools/call", map[string]any{"name": tc.Tool, "arguments": tc.Request})
					require.NotContains(t, string(wire), "secret.md")
					result := decodeResult(t, wire)
					out := objectField(t, result, "structuredContent")
					if deny {
						require.Equal(t, true, result["isError"])
						require.Equal(t, "memory_unavailable", out["code"])
						require.NotContains(t, string(wire), "restore.md")
						continue
					}
					require.NotEqual(t, true, result["isError"])
					require.Equal(t, "private", out["cacheScope"])
					require.EqualValues(t, 0, out["ttlMs"])
					delete(out, "cacheScope")
					delete(out, "ttlMs")
					require.Equal(t, tc.Report, out)
				}
				denied.Store(false)
				mismatch.Store(true)
				wire := exportExchange(t, server, transport, "tools/call", map[string]any{"name": tc.Tool, "arguments": tc.Request})
				require.EqualValues(t, jsonrpc.CodeInternalError, decodeWireError(t, wire).Code)
				require.NotContains(t, string(wire), "restore.md")
			}
		})
	}
}

func TestMemoryDiscoveryInvalidTools(t *testing.T) {
	const id = "00000000-0000-4000-8000-000000000001"
	daemon := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("invalid selector reached daemon %s", r.URL.Path)
		w.WriteHeader(http.StatusBadRequest)
	}))
	t.Cleanup(daemon.Close)
	server := newServerWithOptionsAndDaemon(testImplementation(), ServerOptions{}, exportTestLease(t, daemon.URL))
	for tool, tests := range map[string][]map[string]any{
		"query_memory":             {{"mode": "aggregate"}, {"mode": "path", "limit": 0}, {"mode": "body", "fuzzy": true}, {"mode": "note", "filters": map[string]any{"k": 3}}, {"mode": "note", "okf_filters": map[string]any{"superseded": "yes"}}, {"mode": "count", "text": strings.Repeat("x", 16<<10)}},
		"list_memory_links":        {{"direction": "to"}, {"direction": "broken", "lineage_id": id}, {"direction": "to", "lineage_id": id, memoryStatusField: "ambiguous"}, {"direction": "broken", "source_kind": "concept"}},
		"inspect_memory_citations": {{"lineage_id": id, "limit": 1}, {"lineage_id": "bad"}},
		"find_memory_citations":    {{"resource": " "}, {"resource": "R", "limit": 101}, {"resource": "R", "cursor": ""}},
	} {
		for _, args := range tests {
			args["collection_id"] = id
			wire := exchangeRaw(t, server, requestFor("tools/call", map[string]any{"name": tool, "arguments": args}))
			require.EqualValues(t, jsonrpc.CodeInvalidParams, decodeWireError(t, wire).Code, tool)
		}
	}
}

func TestMemoryDiscoveryOfflineNoFallback(t *testing.T) {
	offline := httptest.NewServer(http.NotFoundHandler())
	offline.Close()
	var attempts atomic.Int32
	lease := newDaemonLeaseWith(func(context.Context) (*daemonconn.Connection, error) {
		attempts.Add(1)
		c := daemonconn.New(offline.URL, "synthetic")
		t.Cleanup(func() { require.NoError(t, c.Close()) })
		return c, nil
	}, func(c *daemonconn.Connection) error { return c.Close() })
	server := newServerWithOptionsAndDaemon(testImplementation(), ServerOptions{}, lease)
	wire := exchangeRaw(t, server, requestFor("tools/call", map[string]any{"name": "query_memory", "arguments": map[string]any{
		"collection_id": "00000000-0000-4000-8000-000000000001", "mode": "count",
	}}))
	require.EqualValues(t, 1, attempts.Load())
	require.NotContains(t, string(wire), schemaTotalField)
	require.NotContains(t, string(wire), offline.URL)
	require.Contains(t, string(wire), "error")
}
