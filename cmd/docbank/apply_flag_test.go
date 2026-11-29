package main

import (
	"bytes"
	"encoding/json/v2"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.kenn.io/docbank/internal/api"
)

func TestCleanupApplyFlags(t *testing.T) {
	commands := []struct {
		name    string
		args    []string
		preview string
	}{
		{"gc", []string{"vault", "gc"}, "dry run — pass --run to delete"},
		{"legacy gc", []string{"gc"}, "dry run — pass --run to delete"},
		{"trash", []string{"trash", "empty"}, "dry run — pass --run to delete"},
	}
	for _, command := range commands {
		t.Run(command.name, func(t *testing.T) {
			var gotRun atomic.Bool
			var calls atomic.Int32
			setupFakeDaemon(t, func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				var body struct {
					Run bool `json:"run"`
				}
				if err := json.UnmarshalRead(r.Body, &body); err != nil {
					http.Error(w, "invalid request body: "+err.Error(), http.StatusBadRequest)
					return
				}
				gotRun.Store(body.Run)
				w.Header().Set("Content-Type", "application/json")
				if command.name == "trash" {
					assert.NoError(t, json.MarshalWrite(w, api.TrashEmptyReport{Run: body.Run, CandidateRoots: 1}))
				} else {
					assert.NoError(t, json.MarshalWrite(w, api.GCReport{Run: body.Run, CandidateBlobs: 1}))
				}
			})
			var appliedOutput string
			for _, tc := range []struct {
				name  string
				flags []string
				run   bool
			}{
				{"default", nil, false}, {"run false", []string{"--run=false"}, false},
				{"apply false", []string{"--apply=false"}, false}, {"both false", []string{"--run=false", "--apply=false"}, false},
				{"run", []string{"--run"}, true}, {"apply", []string{"--apply"}, true},
				{"both", []string{"--run", "--apply"}, true},
			} {
				if command.name == "trash" && (tc.name == "run false" || tc.name == "apply false" || tc.name == "both false") {
					continue
				}
				t.Run(tc.name, func(t *testing.T) {
					before := calls.Load()
					out, err := runCLI(t, append(append([]string{}, command.args...), tc.flags...)...)
					require.NoError(t, err)
					assert.Equal(t, before+1, calls.Load())
					assert.Equal(t, tc.run, gotRun.Load())
					if !tc.run {
						assert.Contains(t, out, command.preview)
					} else if appliedOutput == "" {
						appliedOutput = out
					} else {
						assert.Equal(t, appliedOutput, out)
					}
				})
			}
		})
	}
}

func TestCleanupApplyConflictsBeforeVaultInitialization(t *testing.T) {
	commands := [][]string{
		{"vault", "gc"}, {"gc"}, {"trash", "empty"},
		{"document", "versions", "prune", "id:1", "--keep-newest", "1"},
		{"versions", "prune", "id:1", "--keep-newest", "1"},
	}
	for _, command := range commands {
		for _, flags := range [][]string{{"--run", "--apply=false"}, {"--apply=false", "--run"}, {"--apply", "--run=false"}, {"--run=false", "--apply"}} {
			t.Run(strings.Join(append(append([]string{}, command...), flags...), " "), func(t *testing.T) {
				vault := filepath.Join(t.TempDir(), "vault")
				t.Setenv("DOCBANK_HOME", vault)
				resetFlags(rootCmd)
				var stdout, stderr bytes.Buffer
				code := runProcess(append(append([]string{}, command...), flags...), &stdout, &stderr)
				assert.Equal(t, exitUsage, code)
				assert.Contains(t, stderr.String(), "--run and --apply")
				_, err := os.Stat(vault)
				assert.True(t, os.IsNotExist(err), "conflict must not initialize a vault")
			})
		}
	}
}
