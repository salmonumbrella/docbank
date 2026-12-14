package api

import (
	"crypto/sha256"
	"encoding/json/v2"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"go.kenn.io/docbank/internal/store"
)

func TestMemorySourcesCursorScope(t *testing.T) {
	t.Parallel()
	now := time.Unix(1800000000, 0)
	service := newDocumentCursorTestService(&now)
	scope := store.MemoryScope{Eligible: func(string) bool { return true }}
	in := memorySourcesInput{Folder: "ops/sub", Q: "restore", Limit: 1}
	last := MemorySource{Path: "ops/sub/a.md", LineageID: "a"}
	raw, err := service.encodeMemoryCursor(&in, scope, last, "epoch")
	require.NoError(t, err)

	// Each scope contains the cursor path, so the binding must prevent replay.
	for _, replay := range []memorySourcesInput{
		{Folder: "ops", Q: "restore"},
		{Folder: "ops/sub", Q: "other"},
		{Folder: "ops", Q: "/subrestore"}, // Same concatenation without a length.
		{Q: "7:ops/subrestore"},           // Same digest under the legacy purpose.
	} {
		replay.Limit, replay.Cursor = in.Limit, raw
		_, err = service.decodeMemoryCursor(&replay, scope)
		require.Error(t, err, "folder %q, query %q", replay.Folder, replay.Q)
	}

	last.Path = "ops/sub-old/a.md"
	in.Cursor, err = service.encodeMemoryCursor(&in, scope, last, "epoch")
	require.NoError(t, err)
	_, err = service.decodeMemoryCursor(&in, scope)
	require.Error(t, err)

	// A legacy unscoped search remains resumable only without a folder.
	payload, err := json.Marshal(memorySourceCursor{
		Purpose: "memory-sources/v1", IssuedAt: now.Unix(), QueryHash: sha256.Sum256([]byte("restore")),
		Limit: 1, Epoch: "epoch", Path: []byte("ops/sub/a.md"), Lineage: "a",
	})
	require.NoError(t, err)
	in.Cursor = service.signCursorEnvelope(payload)
	_, err = service.decodeMemoryCursor(&in, scope)
	require.Error(t, err)
	in.Folder = ""
	_, err = service.decodeMemoryCursor(&in, scope)
	require.NoError(t, err)
}
