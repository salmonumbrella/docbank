package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync/atomic"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.kenn.io/docbank/internal/daemonconn"
)

const memorySourceID = "93a12748-f249-4c36-8ce6-4c6631abf242"

func TestMemorySourcesArguments(t *testing.T) {
	daemon := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected request %s", r.URL)
		http.NotFound(w, r)
	}))
	t.Cleanup(daemon.Close)
	lease := exportTestLease(t, daemon.URL)
	server := newServerWithOptionsAndDaemon(testImplementation(), ServerOptions{}, lease)
	for _, tc := range []struct {
		tool string
		args map[string]any
	}{
		{"list_memory_collections", map[string]any{"path": "/denied"}},
		{"list_memory_sources", map[string]any{}},
		{"list_memory_sources", map[string]any{"collection_id": memorySourceID, "q": "query"}},
		{"list_memory_sources", map[string]any{"collection_id": memorySourceID, "folder": "ops"}},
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
	for _, folder := range []any{nil, "", " \t ", "/", "/ops", "ops//", ".hidden", "ops/.hidden", "ops/../other", []string{"ops", "other"}} {
		args := map[string]any{"collection_id": memorySourceID, "q": "restore", "folder": folder}
		raw := exchangeRaw(t, server, requestFor("tools/call", map[string]any{"name": "search_memory_sources", "arguments": args}))
		require.EqualValues(t, jsonrpc.CodeInvalidParams, decodeWireError(t, raw).Code, "folder %v", folder)

		// Even without schema middleware, explicit null must not become omission.
		data, err := json.Marshal(args)
		require.NoError(t, err)
		_, err = readMemorySources(t.Context(), lease, data, true)
		require.Equal(t, invalidToolArgumentsError(), err)
	}
	repeated := json.RawMessage(`{"collection_id":"` + memorySourceID + `","q":"restore","folder":"ops","folder":"other"}`)
	raw := exchangeRaw(t, server, requestFor("tools/call", map[string]any{"name": "search_memory_sources", "arguments": repeated}))
	require.EqualValues(t, jsonrpc.CodeInvalidParams, decodeWireError(t, raw).Code)
}

func TestMemorySourcesProblems(t *testing.T) {
	for code, status := range map[string]int{"memory_unavailable": 404, "memory_stale": 409, "memory_unknown": 503, "validation": 422} {
		t.Run(code, func(t *testing.T) {
			args := map[string]any{"collection_id": memorySourceID, "q": "restore", "cursor": "tampered.signature"}
			want := url.Values{"q": {"restore"}, "cursor": {"tampered.signature"}, "limit": {"20"}}
			if status == http.StatusUnprocessableEntity {
				// A daemon rejecting folder must never receive a broader retry.
				args["folder"] = "Ops/Cafe\u0301 +%/"
				want.Set("folder", "Ops/Cafe\u0301 +%")
			}
			daemon := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/v1/vault" {
					w.Header().Set("Content-Type", "application/json")
					_, _ = fmt.Fprint(w, `{"vault_id":"00000000-0000-4000-8000-000000000002"}`)
					return
				}
				assert.Equal(t, want, r.URL.Query())
				w.Header().Set("Content-Type", "application/problem+json")
				w.WriteHeader(status)
				_, _ = fmt.Fprintf(w, `{"status":%d,"code":%q,"detail":"denied-canary.md"}`, status, code)
			}))
			t.Cleanup(daemon.Close)
			server := newServerWithOptionsAndDaemon(testImplementation(), ServerOptions{}, exportTestLease(t, daemon.URL))
			raw := exchangeRaw(t, server, requestFor("tools/call", map[string]any{"name": "search_memory_sources", "arguments": args}))
			require.NotContains(t, string(raw), "denied-canary")
			result := decodeResult(t, raw)
			require.Equal(t, true, result["isError"])
			require.Equal(t, code, objectField(t, result, "structuredContent")["code"])
		})
	}
}

func TestMemorySourcesFolderDoesNotReplayOnDaemonLoss(t *testing.T) {
	old := disconnectedDaemonClient(t)
	var attempts atomic.Int32
	closed := newClosedClients()
	lease := newDaemonLeaseWith(func(context.Context) (*daemonconn.Connection, error) {
		if attempts.Add(1) != 1 {
			return nil, errors.New("scoped search tried to replace daemon")
		}
		return old, nil
	}, closed.close)
	raw := []byte(`{"collection_id":"` + memorySourceID + `","q":"restore","folder":"ops"}`)
	_, err := readMemorySources(t.Context(), lease, raw, true)
	require.ErrorIs(t, err, errDaemonRequestFailed)
	require.Equal(t, int32(1), attempts.Load())
	require.Equal(t, 1, closed.count(old))
}
