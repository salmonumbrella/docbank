package main

import (
	"context"
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"uuid"

	"github.com/spf13/cobra"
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
		{"é界🙂", "unique", exitSuccess}, {"repeat", "ambiguous", exitQuoteNotUnique}, {"absent", "not_found", exitQuoteNotUnique},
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

	cmdWithFlag := newRenditionLocateCommand()
	cmdWithFlag.SetArgs([]string{"id:42", "--quote", "é界🙂", "--json"})
	cmdWithFlag.RunE = func(cmd *cobra.Command, _ []string) error {
		explicit, err := cmd.Flags().GetBool("json")
		require.NoError(t, err)
		require.True(t, explicit)
		return runRenditionLocate(cmd, client, options, "é界🙂", "exact")
	}
	var output strings.Builder
	cmdWithFlag.SetOut(&output)
	require.NoError(t, cmdWithFlag.Execute())
	var flagged document.TextQuoteResult
	require.NoError(t, json.Unmarshal([]byte(output.String()), &flagged))
	require.Equal(t, document.TextQuoteUnique, flagged.Status)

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

func TestRenditionLocateVerifiedEmpty(t *testing.T) {
	profile, attachment, build := sha256Hex("profile"), sha256Hex("attachment"), sha256Hex("build")
	server := windowTestServer(t, func(w http.ResponseWriter, r *http.Request) bool {
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v1/processing/profiles":
			require.NoError(t, json.MarshalWrite(w, []api.ProcessingProfileSummary{{Name: "archive", Fingerprint: profile}}))
		case "POST /api/v1/documents/resolve":
			require.NoError(t, json.MarshalWrite(w, api.DocumentSummaryResolveResponse{Items: []api.DocumentSummary{{NodeID: 42, ContentVersionID: processingTestVersionID, Name: "notes.pdf", Path: "/notes.pdf", ModifiedAt: "2026-10-04T12:00:00Z", ActiveRenditions: []api.DocumentRenditionIdentity{{ProfileFingerprint: profile, AttachmentID: attachment, BuildID: build}}}}}))
		case "POST /api/v1/renditions/text":
			require.NoError(t, json.MarshalWrite(w, map[string]any{"state": "verified_empty"}))
		case "POST /api/v1/renditions/windows":
			require.NoError(t, json.MarshalWrite(w, api.RenditionTextWindow{VaultID: inspectionTestVaultID, NodeID: 42, ContentVersionID: processingTestVersionID, AttachmentID: attachment, BuildID: build, ProfileFingerprint: profile, Checksum: sha256Hex("artifact"), MediaType: "text/markdown", Text: "-", ActualEnd: 1, NextOffset: 1, ResponseBytes: 1}))
		case "POST /api/v1/text-citations/locate":
			require.NoError(t, json.MarshalWrite(w, document.TextQuoteResult{Status: document.TextQuoteNotFound, Match: document.TextQuoteExact, Matches: []document.TextQuoteMatch{}}))
		default:
			return false
		}
		return true
	})
	client := daemonconn.New(server.URL, "test-key")
	t.Cleanup(func() { require.NoError(t, client.Close()) })
	cmd, out := processingTestCommand()
	err := runRenditionLocate(cmd, client, renditionWindowOptions{selector: nodeSelector{id: 42}}, "missing", "exact")
	require.Equal(t, exitQuoteNotUnique, commandExitCode(err, true))
	var result document.TextQuoteResult
	require.NoError(t, json.Unmarshal(out.Bytes(), &result))
	require.Equal(t, document.TextQuoteNotFound, result.Status)
}
