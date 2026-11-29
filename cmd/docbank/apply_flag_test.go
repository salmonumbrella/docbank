package main

import (
	"bytes"
	"encoding/json/v2"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.kenn.io/docbank/internal/api"
)

func TestCleanupApplyGC(t *testing.T) {
	var run bool
	setupFakeDaemon(t, func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Run bool `json:"run"`
		}
		require.NoError(t, json.UnmarshalRead(r.Body, &body))
		run = body.Run
		w.Header().Set("Content-Type", "application/json")
		assert.NoError(t, json.MarshalWrite(w, api.GCReport{Run: run}))
	})
	_, err := runCLI(t, "vault", "gc", "--apply")
	require.NoError(t, err)
	assert.True(t, run)
}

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
			var gotRun bool
			var calls int
			setupFakeDaemon(t, func(w http.ResponseWriter, r *http.Request) {
				calls++
				var body struct {
					Run bool `json:"run"`
				}
				require.NoError(t, json.UnmarshalRead(r.Body, &body))
				gotRun = body.Run
				w.Header().Set("Content-Type", "application/json")
				if command.name == "trash" {
					assert.NoError(t, json.MarshalWrite(w, api.TrashEmptyReport{Run: gotRun, CandidateRoots: 1}))
				} else {
					assert.NoError(t, json.MarshalWrite(w, api.GCReport{Run: gotRun, CandidateBlobs: 1}))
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
				t.Run(tc.name, func(t *testing.T) {
					before := calls
					out, err := runCLI(t, append(append([]string{}, command.args...), tc.flags...)...)
					require.NoError(t, err)
					assert.Equal(t, before+1, calls)
					assert.Equal(t, tc.run, gotRun)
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
