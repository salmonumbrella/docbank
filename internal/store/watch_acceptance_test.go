package store

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5/stdlib"
	"github.com/stretchr/testify/require"
)

func checkWatchedSourceAcceptance(t *testing.T, open func(*testing.T) *Store) {
	t.Helper()
	s := open(t)
	ctx := t.Context()
	ref := "notes/café.md"
	node := seedWatchRebind(t, s, ref, "draft.md")
	missing, err := s.WatchedSourceAcceptance(ctx, "notes", "other.md", fakeHash("a1"))
	require.NoError(t, err)
	require.False(t, missing.Recorded)
	got, err := s.WatchedSourceAcceptance(ctx, "notes", ref, fakeHash("a1"))
	require.NoError(t, err)
	require.True(t, got.Recorded)
	require.Equal(t, node.ID, got.NodeID)
	require.NotEmpty(t, got.VersionID)
	require.Equal(t, node.CurrentVersionID, got.VersionID)
	require.Equal(t, "pending", got.Lexical)
	run, err := s.BeginIngest(ctx, "watch", "notes")
	require.NoError(t, err)
	_, err = s.IngestFileExact(ctx, run, s.RootID(), "same.bin", fakeHash("a1"), 5, "application/octet-stream", "same.bin", "")
	require.NoError(t, err)
	binary, err := s.WatchedSourceAcceptance(ctx, "notes", "same.bin", fakeHash("a1"))
	require.NoError(t, err)
	require.Equal(t, "not_indexed", binary.Lexical, "another version's queued blob is not eligibility")
	for _, tc := range []struct{ name, status, text string }{
		{"failed", ExtractionFailed, ""}, {"empty", ExtractionOK, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hash := testSHA256([]byte("synthetic " + tc.name))
			_, err := s.IngestFileExact(ctx, run, s.RootID(), tc.name+".txt", hash, 5, "text/plain", tc.name+".txt", "")
			require.NoError(t, err)
			extraction := ExtractionResult{BlobHash: hash, Extractor: "plain-text", ExtractorVersion: 1, Status: tc.status, Text: tc.text}
			if tc.status == ExtractionFailed {
				extraction.Error = "synthetic failure"
			}
			require.NoError(t, s.RecordExtraction(ctx, extraction))
			result, err := s.WatchedSourceAcceptance(ctx, "notes", tc.name+".txt", hash)
			require.NoError(t, err)
			require.NotEmpty(t, result.VersionID)
			require.Equal(t, "not_indexed", result.Lexical)
		})
	}
	require.NoError(t, s.RecordExtraction(ctx, ExtractionResult{BlobHash: fakeHash("a1"), Extractor: "plain-text", ExtractorVersion: 1, Status: ExtractionOK, Text: "synthetic searchable text"}))
	got, err = s.WatchedSourceAcceptance(ctx, "notes", ref, fakeHash("a1"))
	require.NoError(t, err)
	require.Equal(t, "ready", got.Lexical)
	edited, _, err := s.ReplaceContent(ctx, node.ID, node.Revision, fakeHash("b2"), 6, "text/plain")
	require.NoError(t, err)
	got, err = s.WatchedSourceAcceptance(ctx, "notes", ref, fakeHash("a1"))
	require.NoError(t, err)
	require.NotEmpty(t, got.VersionID)
	require.Equal(t, node.CurrentVersionID, got.VersionID)
	require.False(t, got.IsCurrent)
	require.Equal(t, "not_current", got.Lexical)
	mismatch, err := s.WatchedSourceAcceptance(ctx, "notes", ref, fakeHash("b2"))
	require.NoError(t, err)
	require.Empty(t, mismatch.VersionID, "a manual head is not watch acceptance")
	// A manual write can repeat the watched bytes; the cursor stores no version ID.
	repeated, repeatedVersion, err := s.ReplaceContent(ctx, node.ID, edited.Revision, fakeHash("a1"), 5, "text/plain")
	require.NoError(t, err)
	got, err = s.WatchedSourceAcceptance(ctx, "notes", ref, fakeHash("a1"))
	require.NoError(t, err)
	require.Equal(t, repeatedVersion.ID, got.VersionID)
	edited, _, err = s.ReplaceContent(ctx, node.ID, repeated.Revision, fakeHash("b2"), 6, "text/plain")
	require.NoError(t, err)
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	require.NoError(t, s.ReconcileWatchSourcePresence(ctx, "notes", WatchPresenceScan{ListedDirs: []string{""}}, now))
	got, err = s.WatchedSourceAcceptance(ctx, "notes", ref, fakeHash("a1"))
	require.NoError(t, err)
	require.Equal(t, now.UTC().Format(timestampLayout), got.AbsentSince)
	// An unrelated same-hash node cannot substitute for pruned evidence.
	_, err = s.CreateFile(ctx, s.RootID(), "other.md", fakeHash("a1"), 5, "text/plain")
	require.NoError(t, err)
	_, err = s.PruneContentVersions(ctx, node.ID, edited.Revision, VersionPruneSelector{VersionIDs: []string{node.CurrentVersionID, repeatedVersion.ID}}, true)
	require.NoError(t, err)
	got, err = s.WatchedSourceAcceptance(ctx, "notes", ref, fakeHash("a1"))
	require.NoError(t, err)
	require.True(t, got.Recorded)
	require.Empty(t, got.VersionID)
	trashed, _, err := s.Trash(ctx, node.ID, UnconditionalRev)
	require.NoError(t, err)
	got, err = s.WatchedSourceAcceptance(ctx, "notes", ref, fakeHash("a1"))
	require.NoError(t, err)
	require.NotNil(t, trashed.TrashedAt)
	require.True(t, got.Trashed)
}

// Replacement commits between the cursor read and evidence query. Both must
// reflect the same read snapshot rather than a missing current-version row.
func checkWatchedSourceAcceptanceSnapshotPostgres(t *testing.T) {
	t.Helper()
	s := newPostgresQueryStore(t)
	ctx := t.Context()
	node := seedWatchRebind(t, s, "draft.md", "draft.md")
	require.NoError(t, s.RecordExtraction(ctx, ExtractionResult{BlobHash: fakeHash("a1"), Extractor: "plain-text", ExtractorVersion: 1, Status: ExtractionOK, Text: "synthetic searchable text"}))
	config := s.postgresConfig.Copy()
	var writeErr error
	config.Tracer = &afterFirstSelect{run: func() {
		_, _, writeErr = s.ReplaceContent(ctx, node.ID, node.Revision, fakeHash("b2"), 6, "text/plain")
	}}
	db := stdlib.OpenDB(*config)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	reader := &Store{db: db, postgresSchema: s.postgresSchema}
	result, err := reader.WatchedSourceAcceptance(ctx, "notes", "draft.md", fakeHash("a1"))
	require.NoError(t, writeErr)
	require.NoError(t, err)
	require.True(t, result.IsCurrent)
	require.Equal(t, "ready", result.Lexical)
	after, err := s.WatchedSourceAcceptance(ctx, "notes", "draft.md", fakeHash("a1"))
	require.NoError(t, err)
	require.Equal(t, "not_current", after.Lexical)
}

func checkWatchedSourceRenditionReadiness(t *testing.T, open func(*testing.T) *Store) {
	t.Helper()
	s := open(t)
	ctx := t.Context()
	run, err := s.BeginIngest(ctx, "watch", "notes")
	require.NoError(t, err)
	first, err := s.IngestFileExact(ctx, run, s.RootID(), "first.pdf", catalogSourceHash, 20, "application/pdf", "first.pdf", "")
	require.NoError(t, err)
	_, err = s.IngestFileExact(ctx, run, s.RootID(), "second.pdf", catalogSourceHash, 20, "application/pdf", "second.pdf", "")
	require.NoError(t, err)
	seedRenditionCatalogArtifactBlobs(t, s)
	profile := catalogProcessingProfile(t, false)
	build := lexicalSearchBuild(s, profile, catalogBuildID, "synthetic indexed text")
	build.PartialSuccess = true
	require.NoError(t, s.StageRenditionBuild(ctx, build))
	generation, err := s.StageLexicalGeneration(ctx, fakeHash("91"))
	require.NoError(t, err)
	attachment := RenditionAttachmentRecord{ID: catalogAttachmentFirst, VaultID: s.VaultID(), ContentVersionID: first.CurrentVersionID, BuildID: build.ID, Profile: profile, AttachedAt: "2026-08-22T10:00:00.000000000Z"}
	require.NoError(t, s.PublishRenditionAndLexicalHeads(ctx, attachment, RenditionHeadRecord{ContentVersionID: first.CurrentVersionID, ProcessingProfileFingerprint: profile.Fingerprint, AttachmentID: attachment.ID, PublishedAt: "2026-08-22T10:01:00.000000000Z"}, generation.ID))
	got, err := s.WatchedSourceAcceptance(ctx, "notes", "first.pdf", catalogSourceHash)
	require.NoError(t, err)
	require.Equal(t, "partial", got.Lexical)
	got, err = s.WatchedSourceAcceptance(ctx, "notes", "second.pdf", catalogSourceHash)
	require.NoError(t, err)
	require.Equal(t, "not_indexed", got.Lexical)
	request := renditionJobTestRequest(got.VersionID, profile)
	request.CapturedArtifactPolicy = []byte(catalogCapturedPolicy)
	grantRenditionJobConsent(t, s, request)
	_, _, err = s.EnqueueRenditionJob(ctx, request)
	require.NoError(t, err)
	got, err = s.WatchedSourceAcceptance(ctx, "notes", "second.pdf", catalogSourceHash)
	require.NoError(t, err)
	require.Equal(t, "pending", got.Lexical)
}
