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
	ref := "notes\x00/draft.md"
	node := seedWatchRebind(t, s, ref, "draft.md")
	missing, err := s.WatchedSourceAcceptance(ctx, "notes", "other.md", fakeHash("a1"))
	require.NoError(t, err)
	require.False(t, missing.Recorded)
	got, err := s.WatchedSourceAcceptance(ctx, "notes", ref, fakeHash("a1"))
	require.NoError(t, err)
	require.True(t, got.Recorded)
	require.Equal(t, node.ID, got.Node.ID)
	require.NotNil(t, got.Version)
	require.Equal(t, node.CurrentVersionID, got.Version.ID)
	require.Equal(t, "pending", got.Lexical)
	require.NoError(t, s.RecordExtraction(ctx, ExtractionResult{BlobHash: fakeHash("a1"), Extractor: "plain-text", ExtractorVersion: 1, Status: ExtractionOK, Text: "synthetic searchable text"}))
	got, err = s.WatchedSourceAcceptance(ctx, "notes", ref, fakeHash("a1"))
	require.NoError(t, err)
	require.Equal(t, "ready", got.Lexical)
	edited, _, err := s.ReplaceContent(ctx, node.ID, node.Revision, fakeHash("b2"), 6, "text/plain")
	require.NoError(t, err)
	got, err = s.WatchedSourceAcceptance(ctx, "notes", ref, fakeHash("a1"))
	require.NoError(t, err)
	require.NotNil(t, got.Version)
	require.Equal(t, node.CurrentVersionID, got.Version.ID)
	require.NotEqual(t, got.Node.CurrentVersionID, got.Version.ID)
	require.Equal(t, "not_current", got.Lexical)
	mismatch, err := s.WatchedSourceAcceptance(ctx, "notes", ref, fakeHash("b2"))
	require.NoError(t, err)
	require.Nil(t, mismatch.Version, "a manual head is not watch acceptance")
	// A manual write can repeat the watched bytes; the cursor stores no version ID.
	repeated, repeatedVersion, err := s.ReplaceContent(ctx, node.ID, edited.Revision, fakeHash("a1"), 5, "text/plain")
	require.NoError(t, err)
	got, err = s.WatchedSourceAcceptance(ctx, "notes", ref, fakeHash("a1"))
	require.NoError(t, err)
	require.Equal(t, repeatedVersion.ID, got.Version.ID)
	edited, _, err = s.ReplaceContent(ctx, node.ID, repeated.Revision, fakeHash("b2"), 6, "text/plain")
	require.NoError(t, err)
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	require.NoError(t, s.ReconcileWatchSourcePresence(ctx, "notes", WatchPresenceScan{ListedDirs: []string{""}}, now))
	got, err = s.WatchedSourceAcceptance(ctx, "notes", ref, fakeHash("a1"))
	require.NoError(t, err)
	require.Equal(t, now.Format(time.RFC3339), got.AbsentSince)
	// An unrelated same-hash node cannot substitute for pruned evidence.
	_, err = s.CreateFile(ctx, s.RootID(), "other.md", fakeHash("a1"), 5, "text/plain")
	require.NoError(t, err)
	_, err = s.PruneContentVersions(ctx, node.ID, edited.Revision, VersionPruneSelector{VersionIDs: []string{node.CurrentVersionID, repeatedVersion.ID}}, true)
	require.NoError(t, err)
	got, err = s.WatchedSourceAcceptance(ctx, "notes", ref, fakeHash("a1"))
	require.NoError(t, err)
	require.True(t, got.Recorded)
	require.Nil(t, got.Version)
	trashed, _, err := s.Trash(ctx, node.ID, UnconditionalRev)
	require.NoError(t, err)
	got, err = s.WatchedSourceAcceptance(ctx, "notes", ref, fakeHash("a1"))
	require.NoError(t, err)
	require.NotNil(t, trashed.TrashedAt)
	require.NotNil(t, got.Node.TrashedAt)

}

// Replacement commits between the cursor read and evidence query. Both must
// reflect the same read snapshot rather than a missing current-version row.
func checkWatchedSourceAcceptanceSnapshotPostgres(t *testing.T) {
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
	require.Equal(t, node.CurrentVersionID, result.Node.CurrentVersionID)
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
	require.NoError(t, s.StageRenditionBuild(ctx, build))
	generation, err := s.StageLexicalGeneration(ctx, fakeHash("91"))
	require.NoError(t, err)
	attachment := RenditionAttachmentRecord{ID: catalogAttachmentFirst, VaultID: s.VaultID(), ContentVersionID: first.CurrentVersionID, BuildID: build.ID, Profile: profile, AttachedAt: "2026-08-22T10:00:00.000000000Z"}
	require.NoError(t, s.PublishRenditionAndLexicalHeads(ctx, attachment, RenditionHeadRecord{ContentVersionID: first.CurrentVersionID, ProcessingProfileFingerprint: profile.Fingerprint, AttachmentID: attachment.ID, PublishedAt: "2026-08-22T10:01:00.000000000Z"}, generation.ID))
	got, err := s.WatchedSourceAcceptance(ctx, "notes", "first.pdf", catalogSourceHash)
	require.NoError(t, err)
	require.Equal(t, "ready", got.Lexical)
	got, err = s.WatchedSourceAcceptance(ctx, "notes", "second.pdf", catalogSourceHash)
	require.NoError(t, err)
	require.Equal(t, "no_text", got.Lexical)
}
