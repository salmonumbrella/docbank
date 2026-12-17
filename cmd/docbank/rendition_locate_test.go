package main

import (
	"context"
	"encoding/json/v2"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"uuid"

	"github.com/stretchr/testify/require"
	"go.kenn.io/docbank/document"
	"go.kenn.io/docbank/internal/api"
	"go.kenn.io/docbank/internal/blob"
	"go.kenn.io/docbank/internal/daemonconn"
	"go.kenn.io/docbank/internal/processing"
	"go.kenn.io/docbank/internal/store"
)

func TestRenditionLocatePreflight(t *testing.T) {
	home := filepath.Join(t.TempDir(), "absent")
	t.Setenv("DOCBANK_HOME", home)
	for _, flags := range [][]string{nil, {"--quote", " "}, {"--quote", strings.Repeat("🙂", 2001)},
		{"--quote", "x", "--match", "fuzzy"}, {"--quote", "x", "--version", "bad"},
		{"--quote", "x", "--profile", ""}, {"--quote", "x", "--attachment", "bad"}} {
		_, err := runCLI(t, append([]string{"rendition", "locate", "id:42"}, flags...)...)
		require.Equal(t, exitUsage, commandExitCode(err, true))
		require.NoDirExists(t, home)
	}
}

func TestRenditionLocateCLI(t *testing.T) {
	f := newDocumentInspectionFixture(t)
	t.Setenv("DOCBANK_HOME", f.root)
	catalog, err := store.Open(t.Context(), filepath.Join(f.root, "docbank.db"))
	require.NoError(t, err)
	defer func() { require.NoError(t, catalog.Close()) }()
	blobs, err := blob.New(store.NewPackCatalog(catalog), filepath.Join(f.root, "blobs"))
	require.NoError(t, err)
	defer func() { require.NoError(t, blobs.Close()) }()
	gate := api.NewOperationGate()
	service, err := processing.NewService(t.Context(), processing.ServiceConfig{Catalog: catalog, Blobs: blobs,
		Gate: gate, SpoolDirectory: t.TempDir(), Lifecycle: t.Context()})
	require.NoError(t, err)
	defer func() { require.NoError(t, service.Shutdown(context.WithoutCancel(t.Context()))) }()
	f.config.Server.APIKey = "synthetic-key"
	server := api.NewServer(api.Deps{Store: catalog, Blobs: blobs, VaultRoot: f.root, Cfg: f.config, Gate: gate, Processing: service})
	defer server.Close()
	endpoint := httptest.NewServer(server.Handler())
	defer endpoint.Close()
	client := daemonconn.New(endpoint.URL, f.config.Server.APIKey)
	defer func() { require.NoError(t, client.Close()) }()

	node := f.nodes["notes.txt"]
	attachment := f.publish(t, catalog, blobs, node, "archive", "aé界🙂z repeat repeat")
	options := renditionWindowOptions{selector: nodeSelector{id: node.ID}, attachment: attachment.ID, profile: "archive"}
	for _, tc := range []struct {
		quote, status string
		exit          int
	}{
		{"é界🙂", "unique", exitSuccess}, {"repeat", "ambiguous", exitUsage}, {"absent", "not_found", exitNotFound},
	} {
		cmd, out := processingTestCommand()
		err := runRenditionLocate(cmd, client, options, tc.quote, "exact")
		require.Equal(t, tc.exit, commandExitCode(err, true), "%v", err)
		var result document.TextQuoteResult
		require.NoError(t, json.Unmarshal(out.Bytes(), &result))
		require.Equal(t, tc.status, result.Status)
		view, err := catalog.ActiveRendition(t.Context(), node.CurrentVersionID, attachment.Profile.Fingerprint)
		require.NoError(t, err)
		wire, err := client.LocateTextQuote(t.Context(), document.TextQuoteRequest{
			VaultUID: uuid.MustParse(catalog.VaultID()), NodeID: node.ID, ContentVersionID: uuid.MustParse(node.CurrentVersionID),
			ContentSHA256: node.BlobHash, RenditionAttachmentID: attachment.ID, BuildID: attachment.BuildID,
			RenditionSHA256: view.Build.MarkdownChecksum, Quote: tc.quote})
		require.NoError(t, err)
		require.Equal(t, wire, result)
	}

	hash, size, err := blobs.WriteContext(t.Context(), strings.NewReader("different bytes"))
	require.NoError(t, err)
	current, _, err := catalog.ReplaceContent(t.Context(), node.ID, store.UnconditionalRev, hash, size, "text/plain")
	require.NoError(t, err)
	next := f.publish(t, catalog, blobs, current, "archive", "only in replacement")
	options.version = uuid.MustParse(node.CurrentVersionID)
	cmd, out := processingTestCommand()
	require.NoError(t, runRenditionLocate(cmd, client, options, "é界🙂", "normalized"))
	var result document.TextQuoteResult
	require.NoError(t, json.Unmarshal(out.Bytes(), &result))
	require.Len(t, result.Matches, 1)
	citation := result.Matches[0].Citation
	require.Equal(t, options.version, citation.ContentVersionID)
	require.Equal(t, node.BlobHash, citation.ContentSHA256)
	require.Equal(t, attachment.ID, citation.RenditionAttachmentID)
	reopened, err := client.ResolveTextCitation(t.Context(), citation)
	require.NoError(t, err)
	require.Equal(t, "é界🙂", reopened.Text)
	for _, pin := range []string{next.ID, ""} {
		options.attachment = pin
		cmd, out = processingTestCommand()
		require.Error(t, runRenditionLocate(cmd, client, options, "replacement", "exact"))
		require.Empty(t, out.String())
	}
}
