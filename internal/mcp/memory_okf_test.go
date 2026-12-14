package mcp

import (
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.kenn.io/docbank/internal/api"
	"go.kenn.io/docbank/internal/store"
)

func TestMemoryOKFTool(t *testing.T) {
	server := newServerWithOptionsAndDaemon(testImplementation(), ServerOptions{}, exportTestLease(t, "http://127.0.0.1:1"))
	listed := listedToolsByName(t, decodeResult(t, exportExchange(t, server, "stdio", "tools/list", nil)))
	require.Contains(t, listed, "inspect_memory_bundle")
	hints := objectField(t, listed["inspect_memory_bundle"], "annotations")
	require.Equal(t, true, hints["readOnlyHint"])
	require.Equal(t, true, hints["idempotentHint"])
	require.Equal(t, false, hints["destructiveHint"])
}

func TestMemoryOKFMCP(t *testing.T) {
	const vault = "00000000-0000-4000-8000-000000000004"
	obs := store.MemoryObservation{CollectionID: memoryTestCollection, VaultID: vault, LineageID: memoryTestLineage, ContentVersionID: memoryTestVersion,
		Path: "ops/log.md", Size: 80, NodeID: 3, SHA256: strings.Repeat("a", 64), ObservedAt: time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)}
	daemon := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/api/v1/vault" {
			assert.NoError(t, json.MarshalWrite(w, api.VaultIdentity{VaultID: vault}))
			return
		}
		assert.Equal(t, http.MethodPost, r.Method)
		assert.Equal(t, "/api/v1/memory/okf", r.URL.RequestURI())
		var q api.MemoryOKFRequest
		if !assert.NoError(t, json.UnmarshalRead(r.Body, &q, json.RejectUnknownMembers(true))) {
			return
		}
		assert.Equal(t, memoryTestCollection, q.CollectionID)
		report := api.MemoryOKFReport{CollectionID: q.CollectionID, Mode: q.Mode, Folder: q.Folder, Path: q.Path, Date: q.Date, Profile: "curated", Coverage: "complete", BaseState: "pass", ProfileState: "pass"}
		switch q.Mode {
		case "validate":
			if failure, ok := map[string]struct {
				status int
				code   string
			}{
				"denied": {404, "memory_unavailable"}, "stale": {409, "memory_stale"}, "pending": {503, "memory_pending"}, "over": {413, "memory_okf_limit"},
			}[q.Folder]; ok {
				w.WriteHeader(failure.status)
				assert.NoError(t, json.MarshalWrite(w, api.NewError(failure.status, failure.code, "secret.md")))
				return
			}
			if q.Folder == "huge" {
				report.DeclaredVersion = strings.Repeat("x", maxToolResponseBytes/2)
				break
			}
			assert.Equal(t, "ops/log.md", q.Path)
			report.Inspected = 1
			report.Reserved = 1
			report.Items = []api.MemoryOKFItem{{MemoryObservation: obs, Kind: "log", Readiness: "ready", OKF: &api.MemoryOKFAnnotation{Kind: "log", ProfileState: "exempt"}}}
		case "navigate":
			report.Origin = "synthesized"
			report.Paths = []string{"ops/child/"}
		case "log":
			assert.Equal(t, "ops", q.Folder)
			assert.Equal(t, "2026-12-14", q.Date)
			report.EntryCount, report.MatchedLogs = 1, 1
			report.Items = []api.MemoryOKFItem{{MemoryObservation: obs, Kind: "log", Readiness: "ready"}}
			report.Logs = []api.MemoryLogSource{{MemoryObservation: obs, Entries: []api.MemoryLogEntry{{Date: q.Date, Text: "restore", Start: 26, End: 35}}}}
		default:
			t.Errorf("unexpected mode %q", q.Mode)
		}
		assert.NoError(t, json.MarshalWrite(w, report))
	}))
	t.Cleanup(daemon.Close)
	server := newServerWithOptionsAndDaemon(testImplementation(), ServerOptions{}, exportTestLease(t, daemon.URL))
	for _, transport := range []string{"stdio", "http"} {
		call := func(args map[string]any, code string) map[string]any {
			t.Helper()
			args["collection_id"] = memoryTestCollection
			raw := exportExchange(t, server, transport, "tools/call", map[string]any{"name": "inspect_memory_bundle", "arguments": args})
			require.Less(t, len(raw), maxToolResponseBytes)
			require.NotContains(t, string(raw), "secret.md")
			result := decodeResult(t, raw)
			out := objectField(t, result, "structuredContent")
			if code != "" {
				require.Equal(t, true, result["isError"])
				require.Equal(t, code, out["code"])
				require.NotContains(t, out, "items")
				return out
			}
			require.NotEqual(t, true, result["isError"])
			require.Equal(t, "private", out["cacheScope"])
			require.EqualValues(t, 0, out["ttlMs"])
			require.Equal(t, "complete", out["coverage"])
			return out
		}
		require.Equal(t, obs.Path, call(map[string]any{"mode": "validate", "path": obs.Path}, "")["path"])
		require.Equal(t, "synthesized", call(map[string]any{"mode": "navigate", "folder": "ops"}, "")["origin"])
		require.EqualValues(t, 1, call(map[string]any{"mode": "log", "folder": "ops", "date": "2026-12-14"}, "")["entry_count"])
		for folder, code := range map[string]string{"denied": "memory_unavailable", "stale": "memory_stale", "pending": "memory_pending", "over": "memory_okf_limit"} {
			call(map[string]any{"mode": "validate", "folder": folder}, code)
		}
		require.Contains(t, call(map[string]any{"mode": "validate", "folder": "huge"}, "memory_okf_limit")["message"], "narrow")
	}
}

func TestMemoryOKFMCPInvalid(t *testing.T) {
	server := newServerWithOptionsAndDaemon(testImplementation(), ServerOptions{}, exportTestLease(t, "http://127.0.0.1:1"))
	for _, args := range []map[string]any{
		{"mode": "validate", "folder": "ops", "path": "ops/a.md"}, {"mode": "validate", "date": "2026-12-14"}, {"mode": "validate", "path": ""}, {"mode": "validate", "strict": true},
		{"mode": "navigate", "path": "index.md"}, {"mode": "navigate", "date": "2026-12-14"}, {"mode": "log", "date": "2026-02-29"},
		{"mode": "log", "date": "2026-12-14", "path": "log.md"}, {"mode": "log"}, {"mode": "write"}, {"mode": "validate", "folder": "../ops"},
	} {
		args["collection_id"] = memoryTestCollection
		raw := exchangeRaw(t, server, requestFor("tools/call", map[string]any{"name": "inspect_memory_bundle", "arguments": args}))
		require.EqualValues(t, jsonrpc.CodeInvalidParams, decodeWireError(t, raw).Code, args)
	}
}
