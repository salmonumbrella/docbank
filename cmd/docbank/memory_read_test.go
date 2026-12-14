package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json/v2"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"go.kenn.io/docbank/internal/api"
	"go.kenn.io/docbank/internal/store"
)

func TestMemoryReadCLI(t *testing.T) {
	// Reuse the preview, restart, activation and watch wait fixture for restore.md.
	checkpoint, _ := setupMemoryHoldWatch(t)
	const body = "# A\r\nz"
	var a store.MemoryObservation
	require.NoError(t, json.Unmarshal([]byte(checkpoint(body)), &a))
	resetFlags(rootCmd)
	var out, diag bytes.Buffer
	args := []string{"memory", "read", "--collection", a.CollectionID,
		"--version", a.ContentVersionID, "--heading", "A", "--raw"}
	require.Equal(t, exitSuccess, runProcess(args, &out, &diag), diag.String())
	require.Equal(t, body, out.String())
	require.Contains(t, diag.String(), a.ContentVersionID)
	require.Contains(t, diag.String(), a.SHA256)
	require.Contains(t, diag.String(), "complete=true")

	// A later save must not change what an old UUID reads or its history.
	var b store.MemoryObservation
	require.NoError(t, json.Unmarshal([]byte(checkpoint("# A\nfirst\n# A\nsecond")), &b))
	require.NotEqual(t, a.ContentVersionID, b.ContentVersionID)
	versions := []string{"memory", "history", "--collection", a.CollectionID, "--path", a.Path, "--limit", "1", "--json"}
	text, err := runCLI(t, versions...)
	require.NoError(t, err)
	var newest api.MemoryHistoryPage
	require.NoError(t, json.Unmarshal([]byte(text), &newest))
	require.Len(t, newest.Items, 1)
	require.Equal(t, b.ContentVersionID, newest.Items[0].Observation.ContentVersionID)
	require.NotEmpty(t, newest.NextCursor)
	text, err = runCLI(t, append(versions, "--cursor", newest.NextCursor)...)
	require.NoError(t, err)
	var older api.MemoryHistoryPage
	require.NoError(t, json.Unmarshal([]byte(text), &older))
	require.Len(t, older.Items, 1)
	require.Equal(t, a.ContentVersionID, older.Items[0].Observation.ContentVersionID)
	require.Contains(t, older.Items[0].CheckpointTimes, a.ObservedAt)
	text, err = runCLI(t, "memory", "history", "--collection", a.CollectionID, "--lineage-id", a.LineageID)
	require.NoError(t, err)
	require.Contains(t, text, a.ContentVersionID)
	require.Contains(t, text, a.LineageID)

	text, err = runCLI(t, "memory", "outline", "--collection", b.CollectionID, "--version", b.ContentVersionID, "--json")
	require.NoError(t, err)
	var outline api.MemoryOutlinePage
	require.NoError(t, json.Unmarshal([]byte(text), &outline))
	require.Len(t, outline.Headings, 2)
	require.Zero(t, outline.Headings[0].Start)
	byStart := []string{"memory", "read", "--collection", b.CollectionID, "--version", b.ContentVersionID}
	text, err = runCLI(t, append(byStart, "--heading", "A")...)
	require.Error(t, err)
	require.Empty(t, text)
	text, err = runCLI(t, append(byStart, "--heading-start", "0", "--json")...)
	require.NoError(t, err)
	var section api.MemoryReadPage
	require.NoError(t, json.Unmarshal([]byte(text), &section))
	require.Equal(t, base64.StdEncoding.EncodeToString([]byte("# A\nfirst\n")), section.DataBase64)

	pinned := []string{"memory", "read", "--collection", a.CollectionID, "--version", a.ContentVersionID,
		"--lineage-id", a.LineageID, "--observed-at", a.ObservedAt.Format(time.RFC3339Nano), "--raw", "--heading-start", "0"}
	out.Reset()
	diag.Reset()
	resetFlags(rootCmd)
	require.Equal(t, exitSuccess, runProcess(append(pinned, "--max-bytes", "3"), &out, &diag), diag.String())
	require.Equal(t, body[:3], out.String())
	require.Contains(t, diag.String(), "next_offset=3")
	diag.Reset()
	resetFlags(rootCmd)
	require.Equal(t, exitSuccess, runProcess(append(pinned, "--offset", "3"), &out, &diag), diag.String())
	require.Equal(t, body, out.String())
	require.Contains(t, diag.String(), "complete=true")
	require.NotContains(t, diag.String(), "next_offset")
}

const (
	testReadCollection = "00000000-0000-4000-8000-000000000001"
	testReadLineage    = "00000000-0000-4000-8000-000000000002"
	testReadVersion    = "00000000-0000-4000-8000-000000000003"
)

func TestMemoryReadCLIInvalid(t *testing.T) {
	setupFakeDaemon(t, func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("invalid flags reached daemon at %s", r.URL.Path)
		http.Error(w, "unexpected request", http.StatusBadRequest)
	})
	for _, args := range [][]string{
		{"read", "--path", "a.md"},
		{"read", "--collection", "notes", "--path", "a.md"},
		{"read", "--collection", testReadCollection},
		{"outline", "--collection", testReadCollection, "--lineage-id", testReadLineage},
		{"read", "--collection", testReadCollection, "--path", "a.md", "--version", testReadVersion},
		{"read", "--collection", testReadCollection, "--path", "../a.md"},
		{"read", "--collection", testReadCollection, "--version=", "--lineage-id", testReadLineage},
		{"read", "--collection", testReadCollection, "--version", testReadVersion, "--observed-at="},
		{"read", "--collection", testReadCollection, "--path", "a.md", "--heading", strings.Repeat("x", 16<<10)},
		{"read", "--collection", testReadCollection, "--path", "a.md", "--heading", "A", "--heading-start", "0"},
		{"read", "--collection", testReadCollection, "--path", "a.md", "--heading-start", "-1"},
		{"read", "--collection", testReadCollection, "--path", "a.md", "--raw", "--json"},
		{"read", "--collection", testReadCollection, "--path", "a.md", "--max-bytes", "0"},
		{"read", "--collection", testReadCollection, "--path", "a.md", "--max-bytes", "65537"},
		{"read", "--collection", testReadCollection, "--path", "a.md", "--offset", "1"},
		{"outline", "--collection", testReadCollection, "--version", testReadVersion, "--offset", "1"},
		{"outline", "--collection", testReadCollection, "--path", "a.md", "--offset", "-1"},
		{"outline", "--collection", testReadCollection, "--version", "bad"},
		{"outline", "--collection", testReadCollection, "--path", "a.md", "--observed-at", "2026-12-14T12:00:00Z"},
		{"read", "--collection", testReadCollection, "--version", testReadVersion, "--observed-at", "yesterday"},
		{"history", "--collection", testReadCollection},
		{"history", "--collection", testReadCollection, "--path", "a.md", "--lineage-id", testReadLineage},
		{"history", "--collection", testReadCollection, "--lineage-id", testReadLineage, "--limit", "101"},
		{"history", "--collection", testReadCollection, "--path", "a.md", "--cursor="},
	} {
		out, err := runCLI(t, append([]string{"memory"}, args...)...)
		require.Equal(t, exitUsage, commandExitCode(err, true), "%v: %v", args, err)
		require.Empty(t, out)
	}
}

type memoryShortWriter struct{}

func (memoryShortWriter) Write(p []byte) (int, error) { return len(p) / 2, nil }

func TestMemoryReadCLIOutput(t *testing.T) {
	data := []byte("\x1b[2J\r\n\xf0")
	page := api.MemoryReadPage{DataBase64: base64.StdEncoding.EncodeToString(data)}
	page.Observation.Path = "name\x1b.md"
	var out bytes.Buffer
	require.NoError(t, writeMemoryReadPage(&out, io.Discard, page, false, false))
	require.NotContains(t, out.String(), "\x1b")
	require.Contains(t, out.String(), `"\x1b[2J\r\n\xf0"`)
	for _, mode := range [][2]bool{{false, false}, {true, false}, {false, true}} {
		require.ErrorIs(t, writeMemoryReadPage(memoryShortWriter{}, io.Discard, page, mode[0], mode[1]), io.ErrShortWrite)
	}
	require.ErrorIs(t, writeMemoryReadPage(io.Discard, memoryShortWriter{}, page, true, false), io.ErrShortWrite)
	out.Reset()
	page.DataBase64 = "YWJj!"
	require.Error(t, writeMemoryReadPage(&out, io.Discard, page, true, false))
	require.Empty(t, out.String())
}

func TestMemoryReadCLIRevoked(t *testing.T) {
	setupFakeDaemon(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/problem+json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"status":404,"code":"memory_unavailable","detail":"Memory unavailable"}`)
	})
	for _, command := range []string{"history", "read", "outline"} {
		var out, diag bytes.Buffer
		resetFlags(rootCmd)
		args := []string{"memory", command, "--collection", testReadCollection, "--path", "a.md", "--json"}
		require.NotEqual(t, exitSuccess, runProcess(args, &out, &diag))
		require.Empty(t, out.String())
		require.Contains(t, diag.String(), "Memory unavailable")
	}
}
