package main

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"io"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.kenn.io/docbank/internal/api"
)

const discoveryCollection = "00000000-0000-4000-8000-000000000001"

func TestMemoryDiscoveryCLI(t *testing.T) {
	raw, err := os.ReadFile("../../internal/daemonconn/testdata/memory_discovery.json")
	require.NoError(t, err)
	var cases []struct {
		Path    string         `json:"path"`
		Args    []string       `json:"args"`
		Request jsontext.Value `json:"request"`
		Report  jsontext.Value `json:"report"`
		Marker  string         `json:"marker"`
	}
	require.NoError(t, json.Unmarshal(raw, &cases))
	require.Len(t, cases, 4)
	for _, tc := range cases {
		for _, status := range []int{200, 404, 409, 503} {
			t.Run(tc.Path+"/"+http.StatusText(status), func(t *testing.T) {
				defer resetFlags(rootCmd)
				var mismatch atomic.Bool
				setupFakeDaemon(t, func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					if r.URL.Path == "/api/v1/vault" {
						_, _ = io.WriteString(w, `{"vault_id":"00000000-0000-4000-8000-000000000002"}`)
						return
					}
					assert.Equal(t, http.MethodPost, r.Method)
					assert.Equal(t, tc.Path, r.URL.RequestURI())
					body, err := io.ReadAll(r.Body)
					assert.NoError(t, err)
					assert.JSONEq(t, string(tc.Request), string(body))
					w.Header().Set("Cache-Control", "no-store")
					w.WriteHeader(status)
					if status != 200 {
						code := map[int]string{404: "memory_unavailable", 409: "memory_stale", 503: "memory_pending"}[status]
						assert.NoError(t, json.MarshalWrite(w, api.NewError(status, code, "secret.md")))
						return
					}
					if mismatch.Load() {
						_, _ = io.WriteString(w, strings.Replace(string(tc.Report), discoveryCollection, "00000000-0000-4000-8000-000000000007", 1))
						return
					}
					_, _ = w.Write(tc.Report)
				})
				args := append([]string{"memory"}, tc.Args...)
				out, err := runCLI(t, append(args, "--json")...)
				if status != 200 {
					require.Error(t, err)
					require.Empty(t, out)
					require.NotContains(t, err.Error(), "secret.md")
					require.Equal(t, map[int]int{404: exitNotFound, 409: exitStale, 503: exitBusy}[status], commandExitCode(err, false))
					return
				}
				require.NoError(t, err)
				require.JSONEq(t, string(tc.Report), out)
				for _, extra := range [][]string{nil, {"--agent"}} {
					out, err = runCLI(t, append(args, extra...)...)
					require.NoError(t, err)
					require.Contains(t, out, tc.Marker)
					require.NotContains(t, out, "\x1b")
					if tc.Marker == "incomplete" {
						require.NotContains(t, out, "total=")
						require.Contains(t, out, "not_indexed")
					}
				}
				mismatch.Store(true)
				out, err = runCLI(t, append(args, "--json")...)
				require.Error(t, err)
				require.Empty(t, out)
				require.NotContains(t, err.Error(), "restore.md")
			})
		}
	}
}

func TestMemoryDiscoveryCoverage(t *testing.T) {
	for _, agent := range []bool{false, true} {
		var out strings.Builder
		r := api.FindMemoryCitationsReport{Resource: " R ", Support: "Support unchecked", Reasons: []string{"unavailable"}}
		formatMemoryAudit(&out, r, agent)
		require.Contains(t, out.String(), "incomplete")
		require.Contains(t, out.String(), "unavailable")
		require.NotContains(t, out.String(), "total=")
		out.Reset()
		r.Complete, r.Total, r.Reasons = true, new(0), nil
		formatMemoryAudit(&out, r, agent)
		require.Contains(t, out.String(), "coverage=complete total=0")
	}
}

func TestMemoryDiscoveryCLIInvalid(t *testing.T) {
	defer resetFlags(rootCmd)
	setupFakeDaemon(t, func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("invalid selector reached daemon %s", r.URL.Path)
		w.WriteHeader(http.StatusBadRequest)
	})
	for _, args := range [][]string{
		{"query"}, {"query", "--mode", "other"}, {"query", "--mode", "aggregate"}, {"query", "--mode", "body", "--fuzzy"},
		{"query", "--mode", "count", "--filter", "tags=x", "--filter", "tags=y"},
		{"query", "--mode", "count", "--filter", "broken"}, {"query", "--mode", "note", "--filter", "tags="},
		{"query", "--mode", "note", "--okf-filter", "status=draft", "--okf-filter", "status=stable"},
		{"query", "--mode", "note", "--okf-filter", "superseded=1"}, {"query", "--mode", "count", "--okf-filter", "unknown=x"},
		{"query", "--mode", "path", "--limit", "0"}, {"query", "--mode", "path", "--json", "--agent"},
		{"query", "--mode", "metadata", "--path="}, {"query", "--mode", "note", "--text", strings.Repeat("x", 16<<10)},
		{"links", "--direction", "to"}, {"links", "--direction", "broken", "--lineage-id", discoveryCollection},
		{"links", "--direction", "broken", "--source-kind", "concept"}, {"links", "--direction", "broken", "--status", "resolved"},
		{"citations", "inspect"}, {"citations", "inspect", "--lineage-id", discoveryCollection, "--limit", "1"},
		{"citations", "find", "--resource", "  "}, {"citations", "find", "--resource", "R", "--cursor="},
		{"citations", "find", "--resource", "R", "--limit", "101"},
	} {
		resetFlags(rootCmd)
		var out, diag strings.Builder
		code := runProcess(append(append([]string{"memory"}, args...), "--collection", discoveryCollection), &out, &diag)
		require.Equal(t, exitUsage, code, diag.String())
		require.Empty(t, out.String())
	}
}
