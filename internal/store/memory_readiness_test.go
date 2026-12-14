package store

import (
	"testing"

	"github.com/jackc/pgx/v5/stdlib"
	"github.com/stretchr/testify/require"
)

func TestMemoryReadiness(t *testing.T) {
	t.Parallel()
	t.Run("sqlite", func(t *testing.T) { checkMemoryReadiness(t, newTestStore(t)) })
	t.Run("postgres", func(t *testing.T) { checkMemoryReadiness(t, newPostgresQueryStore(t)) })
}

func checkMemoryReadiness(t *testing.T, s *Store) {
	t.Helper()
	ctx := t.Context()
	run, capture, node, a := memoryCaptureFixture(t, s, true)
	check := func(o MemoryObservation, wantCurrent bool, want string) {
		t.Helper()
		current, state, err := s.MemoryReadiness(ctx, o)
		require.NoError(t, err)
		require.Equal(t, wantCurrent, current)
		require.Equal(t, want, state)
	}
	check(a, true, "pending")
	forged := a
	forged.Path = "different.md"
	_, _, err := s.MemoryReadiness(ctx, forged)
	require.Error(t, err)
	capture.Checkpoint = false
	_, automatic, err := s.IngestMemoryFileExactTagged(ctx, run, s.RootID(), "auto.md", a.SHA256, a.Size, "text/plain", "auto.md", "", nil, capture)
	require.NoError(t, err)
	check(automatic, true, "pending")
	forged = automatic
	forged.ObservedAt = forged.ObservedAt.Add(1)
	_, _, err = s.MemoryReadiness(ctx, forged)
	require.ErrorIs(t, err, ErrMemoryUnavailable)
	capture.Checkpoint = true
	for _, tc := range []struct{ name, status string }{{"failed", ExtractionFailed}, {"empty", ExtractionOK}} {
		hash := testSHA256([]byte("synthetic " + tc.name))
		_, o, err := s.IngestMemoryFileExactTagged(ctx, run, s.RootID(), tc.name+".md", hash, 5, "text/plain", tc.name+".md", "", nil, capture)
		require.NoError(t, err)
		extraction := ExtractionResult{BlobHash: hash, Extractor: "plain-text", ExtractorVersion: 1, Status: tc.status}
		if tc.status == ExtractionFailed {
			extraction.Error = "synthetic failure"
		}
		require.NoError(t, s.RecordExtraction(ctx, extraction))
		check(o, true, "not_indexed")
	}
	require.NoError(t, s.RecordExtraction(ctx, ExtractionResult{BlobHash: a.SHA256, Extractor: "plain-text", ExtractorVersion: 1, Status: ExtractionOK, Text: "synthetic searchable text"}))
	check(a, true, "ready")
	b, _, err := s.ReplaceContent(ctx, node.ID, node.Revision, fakeHash("b2"), 6, "text/plain")
	require.NoError(t, err)
	check(a, false, "not_current")
	again, _, err := s.ReplaceContent(ctx, node.ID, b.Revision, a.SHA256, a.Size, "text/plain")
	require.NoError(t, err)
	require.NotEqual(t, a.ContentVersionID, again.CurrentVersionID)
	check(a, false, "not_current")
	_, _, err = s.Trash(ctx, node.ID, again.Revision)
	require.NoError(t, err)
	_, _, err = s.MemoryReadiness(ctx, a)
	require.Error(t, err)
}

func TestMemoryReadinessSnapshotPostgres(t *testing.T) {
	t.Parallel()
	s := newPostgresQueryStore(t)
	ctx := t.Context()
	_, _, node, o := memoryCaptureFixture(t, s, true)
	require.NoError(t, s.RecordExtraction(ctx, ExtractionResult{BlobHash: o.SHA256, Extractor: "plain-text", ExtractorVersion: 1, Status: ExtractionOK, Text: "indexed text"}))
	config := s.postgresConfig.Copy()
	var writeErr error
	config.Tracer = &afterFirstSelect{run: func() {
		_, _, writeErr = s.ReplaceContent(ctx, node.ID, node.Revision, fakeHash("b2"), 6, "text/plain")
	}}
	db := stdlib.OpenDB(*config)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	reader := &Store{db: db, postgresSchema: s.postgresSchema, vaultID: s.VaultID()}
	current, state, err := reader.MemoryReadiness(ctx, o)
	require.NoError(t, writeErr)
	require.NoError(t, err)
	require.True(t, current)
	require.Equal(t, "ready", state)
	current, state, err = s.MemoryReadiness(ctx, o)
	require.NoError(t, err)
	require.False(t, current)
	require.Equal(t, "not_current", state)
}

func TestMemoryPartialRendition(t *testing.T) {
	t.Parallel()
	t.Run("sqlite", func(t *testing.T) { checkMemoryPartialRendition(t, newTestStore(t)) })
	t.Run("postgres", func(t *testing.T) { checkMemoryPartialRendition(t, newPostgresQueryStore(t)) })
}

func checkMemoryPartialRendition(t *testing.T, s *Store) {
	t.Helper()
	ctx := t.Context()
	run, capture, _, _ := memoryCaptureFixture(t, s, true)
	ingest := func(ref string) MemoryObservation {
		t.Helper()
		_, observation, err := s.IngestMemoryFileExactTagged(ctx, run, s.RootID(), ref, catalogSourceHash, 20, "application/pdf", ref, "", nil, capture)
		require.NoError(t, err)
		return observation
	}
	first, second := ingest("first.md"), ingest("second.md")
	seedRenditionCatalogArtifactBlobs(t, s)
	profile := catalogProcessingProfile(t, false)
	build := lexicalSearchBuild(s, profile, catalogBuildID, "synthetic indexed text")
	build.PartialSuccess = true
	require.NoError(t, s.StageRenditionBuild(ctx, build))
	generation, err := s.StageLexicalGeneration(ctx, fakeHash("91"))
	require.NoError(t, err)
	attachment := RenditionAttachmentRecord{ID: catalogAttachmentFirst, VaultID: s.VaultID(), ContentVersionID: first.ContentVersionID, BuildID: build.ID, Profile: profile, AttachedAt: "2026-08-22T10:00:00.000000000Z"}
	require.NoError(t, s.PublishRenditionAndLexicalHeads(ctx, attachment, RenditionHeadRecord{ContentVersionID: first.ContentVersionID, ProcessingProfileFingerprint: profile.Fingerprint, AttachmentID: attachment.ID, PublishedAt: "2026-08-22T10:01:00.000000000Z"}, generation.ID))

	check := func(o MemoryObservation, want string) {
		t.Helper()
		current, state, err := s.MemoryReadiness(ctx, o)
		require.NoError(t, err)
		require.True(t, current)
		require.Equal(t, want, state)
	}
	check(first, "partial")
	check(second, "not_indexed")
	request := renditionJobTestRequest(second.ContentVersionID, profile)
	request.CapturedArtifactPolicy = []byte(catalogCapturedPolicy)
	grantRenditionJobConsent(t, s, request)
	_, _, err = s.EnqueueRenditionJob(ctx, request)
	require.NoError(t, err)
	check(second, "pending")
}
