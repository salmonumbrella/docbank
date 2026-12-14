package store

import (
	"database/sql"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// Conflict at the last insert, after the source has caught up with a manual
// edit. Both cursors and the new history row must roll back together.
func checkMemoryReceiptRollback(t *testing.T, s *Store) {
	t.Helper()
	ctx := t.Context()
	_, capture, n, first := memoryCaptureFixture(t, s, true)
	head, _, err := s.ReplaceContent(ctx, n.ID, n.Revision, fakeHash("b2"), 6, "text/plain")
	require.NoError(t, err)
	capture.ObservedAt = capture.ObservedAt.Add(time.Minute)
	_, err = s.db.ExecContext(ctx, `INSERT INTO memory_receipts
		(collection_id, lineage_id, vault_id, path, node_id, content_version_id, sha256, size, observed_at)
		SELECT collection_id, lineage_id, vault_id, path, node_id, $1, sha256, size, $2
		FROM memory_receipts WHERE content_version_id=$3`,
		head.CurrentVersionID, capture.ObservedAt.Format(timestampLayout), first.ContentVersionID)
	require.NoError(t, err)
	_, _, changed, got, err := s.SyncMemoryContent(ctx, "notes", first.Path, head.BlobHash, head.Size, "text/plain", capture)
	require.ErrorIs(t, err, ErrMemoryUnavailable)
	require.False(t, changed)
	require.Zero(t, got)
	got, err = s.MemoryObservation(ctx, first.CollectionID, first.Path)
	require.NoError(t, err)
	require.Equal(t, first, got)
	var history int
	require.NoError(t, s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM memory_history WHERE content_version_id=$1", head.CurrentVersionID).Scan(&history))
	require.Zero(t, history)
	require.Equal(t, head.CurrentVersionID, requireNodeByID(t, s, n.ID).CurrentVersionID)

	// Remove only the synthetic conflicting receipt. The same checkpoint
	// should now succeed without producing another version.
	_, err = s.db.ExecContext(ctx, "DELETE FROM memory_receipts WHERE content_version_id=$1", head.CurrentVersionID)
	require.NoError(t, err)
	_, _, changed, got, err = s.SyncMemoryContent(ctx, "notes", first.Path, head.BlobHash, head.Size, "text/plain", capture)
	require.NoError(t, err)
	require.False(t, changed)
	require.Equal(t, head.CurrentVersionID, got.ContentVersionID)
	require.Equal(t, first.LineageID, got.LineageID)
	requireMemoryContractReceipt(t, s, got)

	// Returning to the original bytes after convergence creates a new
	// version. The original checkpoint must still resolve independently.
	capture.ObservedAt = capture.ObservedAt.Add(time.Second)
	_, version, changed, returned, err := s.SyncMemoryContent(ctx, "notes", first.Path, first.SHA256, first.Size, "text/plain", capture)
	require.NoError(t, err)
	require.True(t, changed)
	require.Equal(t, version.ID, returned.ContentVersionID)
	require.NotEqual(t, first.ContentVersionID, returned.ContentVersionID)
	require.Equal(t, first.LineageID, returned.LineageID)
	requireMemoryContractReceipt(t, s, first)
	requireMemoryContractReceipt(t, s, returned)
	require.NoError(t, s.ValidateMetadata(ctx))
}

// Cleanup can drop a disabled ordinary watch's mark. A disabled Memory
// collection must still refuse a reappearing file at a retired path.
func checkMemoryDisabledAbsence(t *testing.T, s *Store) {
	t.Helper()
	ctx := t.Context()
	_, capture, n, first := memoryCaptureFixture(t, s, true)
	run, err := s.BeginIngest(ctx, "watch", "ordinary")
	require.NoError(t, err)
	_, err = s.IngestFileExact(ctx, run, s.RootID(), "ordinary.md", first.SHA256, first.Size, "text/plain", first.Path, "")
	require.NoError(t, err)
	absent := WatchPresenceScan{ListedDirs: []string{""}}
	require.NoError(t, s.ReconcileWatchSourcePresence(ctx, "ordinary", absent, first.ObservedAt))
	require.NoError(t, s.ReconcileMemoryPresence(ctx, "notes", capture.CollectionID, capture.Generation, absent, first.ObservedAt))
	require.NoError(t, s.DeleteWatchSourceAbsencesExcept(ctx, nil))
	changed, err := s.WatchSourcePresenceChanged(ctx, "ordinary", absent)
	require.NoError(t, err)
	require.True(t, changed)
	changed, err = s.WatchSourcePresenceChanged(ctx, "notes", absent)
	require.NoError(t, err)
	require.False(t, changed)
	present := WatchPresenceScan{ListedDirs: []string{""}, ListedEntries: []string{first.Path}, RegularFiles: []string{first.Path}}
	capture.ObservedAt = capture.ObservedAt.Add(time.Minute)
	require.NoError(t, s.ReconcileMemoryPresence(ctx, "notes", capture.CollectionID, capture.Generation, present, capture.ObservedAt))
	got, err := syncMemoryObservation(t, s, "notes", first.Path, fakeHash("b2"), 6, "text/plain", capture)
	require.ErrorIs(t, err, ErrMemoryRetired)
	require.Zero(t, got)
	_, err = s.RebindMemorySource(ctx, "notes", first.Path, "new.md", n.ID, capture)
	require.ErrorIs(t, err, ErrMemoryRetired)
	require.Equal(t, first.ContentVersionID, requireNodeByID(t, s, n.ID).CurrentVersionID)
	requireMemoryContractReceipt(t, s, first)
}

// Returning to a former file identity cannot resurrect its old lineage.
// Each replacement needs independent proof, even with identical bytes.
func checkMemoryLineageTransitions(t *testing.T, s *Store) {
	t.Helper()
	ctx := t.Context()
	_, capture, n, first := memoryCaptureFixture(t, s, true)
	proofs := []MemoryObservation{first}
	for _, digest := range []string{fakeHash("ef"), capture.IdentityDigest} {
		capture.IdentityDigest = digest
		capture.ObservedAt = capture.ObservedAt.Add(time.Second)
		head, _, changed, got, err := s.SyncMemoryContent(ctx, "notes", first.Path, first.SHA256, first.Size, "text/plain", capture)
		require.NoError(t, err)
		require.False(t, changed)
		require.Equal(t, n.Revision, head.Revision)
		require.Equal(t, first.ContentVersionID, got.ContentVersionID)
		require.Equal(t, capture.ObservedAt, got.ObservedAt)
		for _, previous := range proofs {
			require.NotEqual(t, previous.LineageID, got.LineageID)
		}
		proofs = append(proofs, got)
	}
	capture.IdentityDigest = ""
	capture.ObservedAt = capture.ObservedAt.Add(time.Second)
	rejected, err := syncMemoryObservation(t, s, "notes", first.Path, first.SHA256, first.Size, "text/plain", capture)
	require.ErrorIs(t, err, ErrMemoryBinding)
	require.Zero(t, rejected)
	current, err := s.MemoryObservation(ctx, first.CollectionID, first.Path)
	require.NoError(t, err)
	require.Equal(t, proofs[len(proofs)-1], current)
	_, total, err := s.ContentVersions(ctx, n.ID, 10, 0)
	require.NoError(t, err)
	require.Equal(t, 1, total)
	for _, proof := range proofs {
		requireMemoryContractReceipt(t, s, proof)
	}
	// Taking a valid time from another lineage cannot prove this observation.
	mixed := first
	mixed.ObservedAt = proofs[1].ObservedAt
	err = s.withReadTx(ctx, func(tx *sql.Tx) error {
		_, err := s.memoryReceiptTx(ctx, tx, mixed)
		return err
	})
	require.ErrorIs(t, err, ErrMemoryUnavailable)
	require.NoError(t, s.ValidateMetadata(ctx))
}

func requireMemoryContractReceipt(t *testing.T, s *Store, want MemoryObservation) {
	t.Helper()
	ctx := t.Context()
	var got MemoryObservation
	require.NoError(t, s.withReadTx(ctx, func(tx *sql.Tx) error {
		var err error
		got, err = s.memoryReceiptTx(ctx, tx, want)
		return err
	}))
	require.Equal(t, want, got)
}

// A second enrolled collection has a valid UUID, but no authority over
// the first watch. Its own name is reserved even before its first import.
func checkMemoryCollectionAuthority(t *testing.T, s *Store) {
	t.Helper()
	ctx := t.Context()
	run, capture, n, first := memoryCaptureFixture(t, s, true)
	other := MemoryCollection{CollectionID: "a82c8789-ff80-442a-a86c-11ffa2812f42", VaultID: s.VaultID(), WatchName: "second", Generation: fakeHash("e1")}
	require.NoError(t, s.BindMemoryCollection(ctx, other))
	ordinary, err := s.BeginIngest(ctx, "watch", other.WatchName)
	require.NoError(t, err)
	_, err = s.IngestFileExact(ctx, ordinary, s.RootID(), "other.md", first.SHA256, first.Size, "text/plain", first.Path, "")
	require.ErrorIs(t, err, ErrMemoryBinding)
	_, _, err = s.AcceptPush(ctx, PushSource{Name: other.WatchName, Ref: "other.md"},
		PushContent{RunID: testRunID(t), ParentPath: "/", Name: "other.md", Hash: first.SHA256, Size: first.Size, MIMEType: "text/plain"})
	require.ErrorIs(t, err, ErrMemoryBinding)

	foreign := capture
	foreign.CollectionID = other.CollectionID
	foreign.Generation = other.Generation
	// A reserved name without a local root witness cannot capture files.
	_, denied, err := s.IngestMemoryFileExactTagged(ctx, ordinary, s.RootID(), "other.md", first.SHA256, first.Size, "text/plain", first.Path, "", nil, foreign)
	require.ErrorIs(t, err, ErrMemoryBinding)
	require.Zero(t, denied)
	// Match the active generation so only the collection ID is foreign.
	foreign.Generation = capture.Generation
	got, err := syncMemoryObservation(t, s, "notes", first.Path, fakeHash("b2"), 6, "text/plain", foreign)
	require.ErrorIs(t, err, ErrMemoryBinding)
	require.Zero(t, got)
	_, got, err = s.IngestMemoryFileExactTagged(ctx, run, s.RootID(), "other.md", first.SHA256, first.Size, "text/plain", "other.md", "", nil, foreign)
	require.ErrorIs(t, err, ErrMemoryBinding)
	require.Zero(t, got)
	_, _, changedOrdinary, err := s.SyncWatchedContent(ctx, "notes", first.Path, fakeHash("b2"), 6, "text/plain")
	require.False(t, changedOrdinary)
	require.ErrorIs(t, err, ErrMemoryBinding)
	_, err = s.NodeByPath(ctx, "/other.md")
	require.ErrorIs(t, err, ErrNotFound)
	require.Equal(t, first.ContentVersionID, requireNodeByID(t, s, n.ID).CurrentVersionID)

	_, err = s.RebindMemorySource(ctx, "notes", first.Path, "other.md", n.ID, foreign)
	require.ErrorIs(t, err, ErrMemoryBinding)
	_, err = s.RebindWatchedSource(ctx, "notes", first.Path, "other.md", n.ID)
	require.ErrorIs(t, err, ErrMemoryBinding)
	_, _, err = s.Trash(ctx, n.ID, n.Revision)
	require.NoError(t, err)
	got, err = syncMemoryObservation(t, s, "notes", first.Path, first.SHA256, first.Size, "text/plain", capture)
	require.ErrorIs(t, err, ErrMemoryTrashed)
	require.Zero(t, got)
	_, err = s.RebindMemorySource(ctx, "notes", first.Path, "other.md", n.ID, capture)
	require.ErrorIs(t, err, ErrMemoryTrashed)
	requireMemoryContractReceipt(t, s, first)
}

func checkMemoryAuditBoundary(t *testing.T, s *Store) {
	t.Helper()
	ctx := t.Context()
	run, capture, n, first := memoryCaptureFixture(t, s, false)
	plan, err := s.PreviewInitialAudit(ctx, s.RootID(), "cli", nil)
	require.NoError(t, err)
	_, err = s.EnableInitialAudit(ctx, plan)
	require.NoError(t, err)
	capture.Checkpoint = true
	capture.ObservedAt = capture.ObservedAt.Add(time.Minute)
	for _, hash := range []string{first.SHA256, fakeHash("b2")} {
		got, err := syncMemoryObservation(t, s, "notes", first.Path, hash, first.Size, "text/plain", capture)
		require.ErrorIs(t, err, ErrAuditMutationUnsupported)
		require.Zero(t, got)
	}
	_, got, err := s.IngestMemoryFileExactTagged(ctx, run, s.RootID(), "b.md", first.SHA256, first.Size, "text/plain", "b.md", "", nil, capture)
	require.ErrorIs(t, err, ErrAuditMutationUnsupported)
	require.Zero(t, got)
	_, err = s.RebindMemorySource(ctx, "notes", first.Path, "b.md", n.ID, capture)
	require.ErrorIs(t, err, ErrAuditMutationUnsupported)
	err = s.BindMemoryCollection(ctx, MemoryCollection{CollectionID: "a82c8789-ff80-442a-a86c-11ffa2812f42", VaultID: s.VaultID(), WatchName: "second", Generation: fakeHash("e1")})
	require.ErrorIs(t, err, ErrAuditMutationUnsupported)
	got, err = s.MemoryObservation(ctx, first.CollectionID, first.Path)
	require.NoError(t, err)
	require.Equal(t, first, got)
	var receipts int
	require.NoError(t, s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM memory_receipts").Scan(&receipts))
	require.Zero(t, receipts)
}
