package mcp

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json/v2"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.kenn.io/docbank/internal/daemonconn"
	"go.kenn.io/docbank/internal/store"
)

const (
	memoryTestCollection = "00000000-0000-4000-8000-000000000001"
	memoryTestLineage    = "00000000-0000-4000-8000-000000000002"
	memoryTestVersion    = "00000000-0000-4000-8000-000000000003"
)

func TestMCPMemoryTools(t *testing.T) {
	names := catalogNames(toolCatalog(ServerOptions{}))
	for _, name := range []string{"read_memory", "get_memory_outline", "list_memory_history"} {
		require.Contains(t, names, name)
	}
}

func TestMCPMemoryTransports(t *testing.T) {
	const stamp = "2026-12-14T12:00:00.123Z"
	body := "# A\r\n" + strings.Repeat("x", 65530) + "🙂"
	obs := store.MemoryObservation{
		CollectionID: memoryTestCollection, LineageID: memoryTestLineage, ContentVersionID: memoryTestVersion,
		VaultID: "00000000-0000-4000-8000-000000000004", NodeID: 5, Path: "restore.md",
		Size: int64(len(body)), SHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(body))),
		ObservedAt: time.Date(2026, 12, 14, 12, 0, 0, 123000000, time.UTC),
	}
	heading := map[string]any{"start": 0, "end": len(body), "level": 1, "title_markdown": "A", "title_truncated": false}
	history := map[string]any{"observation": obs, "checkpoint_times": []string{stamp}}
	older := obs
	older.ObservedAt = obs.ObservedAt.Add(-time.Hour)
	older.LineageID = "00000000-0000-4000-8000-000000000005"
	older.ContentVersionID = "00000000-0000-4000-8000-000000000006"
	previous := map[string]any{"observation": older, "checkpoint_times": []string{}, "same_path_unproven": obs}
	const cursor = "cGFnZQ.c2ln"
	daemon := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodPost, r.Method)
		var q map[string]any
		if !assert.NoError(t, json.UnmarshalRead(r.Body, &q)) {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		assert.Equal(t, memoryTestCollection, q["collection_id"])
		p := map[string]any{"selection": "current", "observation": obs, "indexing": map[string]string{"lexical": "ready"},
			"is_current": true, "offset": 0, "complete": true}
		switch r.URL.Path {
		case "/api/v1/memory/read":
			assert.EqualValues(t, 0, q["heading_start"])
			assert.EqualValues(t, 65536, q["max_bytes"])
			start, end := 0, 65536
			if q["offset"] == float64(0) {
				assert.Equal(t, obs.Path, q["path"])
				assert.Equal(t, obs.LineageID, q["lineage_id"])
				p["complete"], p["next_offset"] = false, end
			} else {
				assert.EqualValues(t, 65536, q["offset"])
				assert.Equal(t, obs.ContentVersionID, q["content_version_id"])
				assert.Equal(t, obs.LineageID, q["lineage_id"])
				assert.Equal(t, stamp, q["observed_at"])
				start, end = end, len(body)
				p["selection"], p["offset"] = "historical", start
			}
			p["section_start"], p["section_end"] = 0, len(body)
			p["start"], p["end"] = start, end
			p["data_base64"] = base64.StdEncoding.EncodeToString([]byte(body[start:end]))
		case "/api/v1/memory/outline":
			assert.Equal(t, obs.LineageID, q["lineage_id"])
			p["total"], p["headings"] = 1, []any{heading}
		case "/api/v1/memory/history":
			assert.Equal(t, obs.Path, q["path"])
			assert.EqualValues(t, 1, q["limit"])
			if after, ok := q["cursor"]; ok {
				assert.Equal(t, cursor, after)
				p = map[string]any{"items": []any{previous}}
			} else {
				p = map[string]any{"items": []any{history}, "next_cursor": cursor}
			}
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		assert.NoError(t, json.MarshalWrite(w, p))
	}))
	t.Cleanup(daemon.Close)
	server := newServerWithOptionsAndDaemon(testImplementation(), ServerOptions{}, exportTestLease(t, daemon.URL))
	for _, transport := range []string{"stdio", "http"} {
		t.Run(transport, func(t *testing.T) {
			listed := listedToolsByName(t, decodeResult(t, exportExchange(t, server, transport, "tools/list", nil)))
			call := func(name string, args map[string]any) map[string]any {
				t.Helper()
				hints := objectField(t, listed[name], "annotations")
				require.Equal(t, true, hints["readOnlyHint"])
				require.Equal(t, true, hints["idempotentHint"])
				require.Equal(t, false, hints["destructiveHint"])
				args["collection_id"] = obs.CollectionID
				raw := exportExchange(t, server, transport, "tools/call", map[string]any{"name": name, "arguments": args})
				require.Less(t, len(raw), maxToolResponseBytes)
				result := decodeResult(t, raw)
				require.NotEqual(t, true, result["isError"])
				out := objectField(t, result, "structuredContent")
				require.Equal(t, "private", out["cacheScope"])
				require.EqualValues(t, 0, out["ttlMs"])
				return out
			}
			first := call("read_memory", map[string]any{"path": obs.Path, "lineage_id": obs.LineageID, "heading_start": 0, "offset": 0, "max_bytes": 65536})
			require.Equal(t, base64.StdEncoding.EncodeToString([]byte(body[:65536])), first["data_base64"])
			require.Equal(t, false, first["complete"])
			last := call("read_memory", map[string]any{"content_version_id": obs.ContentVersionID, "lineage_id": obs.LineageID,
				"observed_at": stamp, "heading_start": 0, "offset": first["next_offset"], "max_bytes": 65536})
			require.Equal(t, base64.StdEncoding.EncodeToString([]byte(body[65536:])), last["data_base64"])
			require.Equal(t, true, last["complete"])
			require.NotContains(t, last, "next_offset")
			outline := call("get_memory_outline", map[string]any{"lineage_id": obs.LineageID, "offset": 0})
			versions := call("list_memory_history", map[string]any{"path": obs.Path, "limit": 1})
			require.Equal(t, cursor, versions["next_cursor"])
			next := call("list_memory_history", map[string]any{"path": obs.Path, "limit": 1, "cursor": versions["next_cursor"]})
			require.NotContains(t, next, "next_cursor")
			for _, pair := range [][2]any{
				{[]any{heading}, outline["headings"]}, {[]any{history}, versions["items"]},
				{[]any{previous}, next["items"]}, {obs, first["observation"]},
			} {
				want, err := json.Marshal(pair[0])
				require.NoError(t, err)
				got, err := json.Marshal(pair[1])
				require.NoError(t, err)
				require.JSONEq(t, string(want), string(got))
			}
		})
	}
}

func TestMCPMemoryInvalidArguments(t *testing.T) {
	var acquisitions atomic.Int32
	lease := newDaemonLeaseWith(func(context.Context) (*daemonconn.Connection, error) {
		acquisitions.Add(1)
		return nil, errors.New("unexpected acquisition")
	}, func(*daemonconn.Connection) error { return nil })
	server := newServerWithOptionsAndDaemon(testImplementation(), ServerOptions{}, lease)
	for _, name := range []string{"read_memory", "get_memory_outline", "list_memory_history"} {
		valid := map[string]any{"collection_id": memoryTestCollection, "path": "restore.md"}
		invalid := []map[string]any{{"extra": true}, {"path": "../a.md"}, {"collection_id": "notes"}}
		if name == "list_memory_history" {
			valid["limit"] = 1
			invalid = append(invalid, map[string]any{"lineage_id": memoryTestLineage}, map[string]any{"cursor": ""},
				map[string]any{"limit": 0}, map[string]any{"limit": 101})
		} else {
			valid["offset"] = 0
			invalid = append(invalid, map[string]any{"content_version_id": memoryTestVersion}, map[string]any{"offset": 1},
				map[string]any{"offset": -1}, map[string]any{"observed_at": "2026-12-14T12:00:00Z"})
		}
		if name == "read_memory" {
			valid["max_bytes"] = 65536
			invalid = append(invalid, map[string]any{"heading": strings.Repeat("x", 16<<10)},
				map[string]any{"heading": "A", "heading_start": 0}, map[string]any{"heading_start": -1},
				map[string]any{"max_bytes": 0}, map[string]any{"max_bytes": 65537})
		}
		check := func(args map[string]any) {
			t.Helper()
			raw := exchangeRaw(t, server, requestFor("tools/call", map[string]any{"name": name, "arguments": args}))
			require.EqualValues(t, jsonrpc.CodeInvalidParams, decodeWireError(t, raw).Code, args)
		}
		for field := range valid {
			bad := maps.Clone(valid)
			delete(bad, field)
			check(bad)
			bad[field] = nil
			check(bad)
		}
		for _, extra := range invalid {
			bad := maps.Clone(valid)
			maps.Copy(bad, extra)
			check(bad)
		}
	}
	require.Zero(t, acquisitions.Load())
}

func TestMCPMemoryFailures(t *testing.T) {
	for code, status := range map[string]int{
		"memory_unavailable": 404, "memory_missing": 410, "memory_pending": 503, "memory_stale": 409,
		"memory_ambiguous_heading": 409, "memory_invalid": 422, "memory_heading_missing": 422,
		"memory_limit": 422, "memory_integrity": 500, "memory_canceled": 408, "memory_timeout": 504,
	} {
		t.Run(code, func(t *testing.T) {
			daemon := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/problem+json")
				w.WriteHeader(status)
				_, _ = fmt.Fprintf(w, `{"status":%d,"code":%q,"detail":"private detail"}`, status, code)
			}))
			t.Cleanup(daemon.Close)
			server := newServerWithOptionsAndDaemon(testImplementation(), ServerOptions{}, exportTestLease(t, daemon.URL))
			for _, transport := range []string{"stdio", "http"} {
				args := map[string]any{"collection_id": memoryTestCollection, "path": "restore.md", "offset": 0, "max_bytes": 16}
				name := "read_memory"
				if code == "memory_unavailable" {
					name = "list_memory_history"
					args = map[string]any{"collection_id": memoryTestCollection, "lineage_id": memoryTestLineage, "limit": 1}
				}
				raw := exportExchange(t, server, transport, "tools/call", map[string]any{"name": name, "arguments": args})
				require.NotContains(t, string(raw), "private detail")
				result := decodeResult(t, raw)
				require.Equal(t, true, result["isError"])
				out := objectField(t, result, "structuredContent")
				require.Equal(t, code, out["code"])
				require.NotEmpty(t, out["message"])
				require.NotContains(t, out, "items")
				require.NotContains(t, out, "data_base64")
			}
		})
	}
}
