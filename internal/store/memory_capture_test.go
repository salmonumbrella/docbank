package store

import (
	"bytes"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func memoryCaptureFixture(t *testing.T, s *Store, checkpoint bool) (IngestRun, MemoryCapture, Node, MemoryObservation) {
	t.Helper()
	ctx := t.Context()
	c := MemoryCollection{CollectionID: "93a12748-f249-4c36-8ce6-4c6631abf242", VaultID: s.VaultID(), WatchName: "notes", Generation: fakeHash("a1")}
	require.NoError(t, s.BindMemoryPolicy(ctx, c, MemoryPolicy{BaseFingerprint: fakeHash("a2"), RootWitness: fakeHash("a3")}))
	run, err := s.BeginIngest(ctx, "watch", c.WatchName)
	require.NoError(t, err)
	capture := MemoryCapture{CollectionID: c.CollectionID, Generation: c.Generation, IdentityDigest: fakeHash("c3"), ObservedAt: time.Date(2026, 1, 2, 3, 4, 5, 123, time.UTC), Checkpoint: checkpoint}
	n, first, err := s.IngestMemoryFileExactTagged(ctx, run, s.RootID(), "a.md", fakeHash("a1"), 5, "text/plain", "a.md", "", nil, capture)
	require.NoError(t, err)
	require.Equal(t, n.CurrentVersionID, first.ContentVersionID)
	require.Equal(t, n.ID, first.NodeID)
	require.Equal(t, capture.ObservedAt, first.ObservedAt)
	require.NoError(t, validateUUIDv4(first.LineageID))
	return run, capture, n, first
}

func checkMemoryExactVersion(t *testing.T, s *Store) {
	t.Helper()
	ctx := t.Context()
	run, capture, n, first := memoryCaptureFixture(t, s, true)
	b, _, err := s.ReplaceContent(ctx, n.ID, n.Revision, fakeHash("b2"), 6, "text/plain")
	require.NoError(t, err)
	a, _, err := s.ReplaceContent(ctx, n.ID, b.Revision, first.SHA256, 5, "text/plain")
	require.NoError(t, err)
	_, _, changed, got, err := s.SyncMemoryContent(ctx, "notes", "a.md", first.SHA256, 5, "text/plain", capture)
	require.NoError(t, err)
	require.False(t, changed)
	require.Equal(t, first, got)
	require.NotEqual(t, a.CurrentVersionID, got.ContentVersionID)
	got, err = syncMemoryObservation(t, s, "notes", "a.md", fakeHash("d4"), 6, "text/plain", capture)
	require.ErrorIs(t, err, ErrMemoryDiverged)
	require.Zero(t, got)
	_, err = s.PruneContentVersions(ctx, n.ID, a.Revision, VersionPruneSelector{VersionIDs: []string{first.ContentVersionID}}, true)
	require.NoError(t, err)
	got, err = syncMemoryObservation(t, s, "notes", "a.md", first.SHA256, 5, "text/plain", capture)
	require.ErrorIs(t, err, ErrMemoryUnavailable)
	require.Zero(t, got)
	require.Equal(t, a.CurrentVersionID, requireNodeByID(t, s, n.ID).CurrentVersionID)

	// With source-only A → B → A, both transitions create new versions.
	const path = "source.md"
	start, original, err := s.IngestMemoryFileExactTagged(ctx, run, s.RootID(), path, first.SHA256, first.Size, "text/plain", path, "", nil, capture)
	require.NoError(t, err)
	for _, data := range []struct {
		hash string
		size int64
	}{{b.BlobHash, b.Size}, {first.SHA256, first.Size}} {
		capture.ObservedAt = capture.ObservedAt.Add(time.Second)
		node, version, changed, accepted, err := s.SyncMemoryContent(ctx, "notes", path, data.hash, data.size, "text/plain", capture)
		require.NoError(t, err)
		require.True(t, changed)
		require.Equal(t, start.ID, node.ID)
		require.Equal(t, version.ID, accepted.ContentVersionID)
		require.NotEqual(t, original.ContentVersionID, accepted.ContentVersionID)
		// A lost checkpoint response can be retried without another version.
		retried, _, changed, replay, err := s.SyncMemoryContent(ctx, "notes", path, data.hash, data.size, "text/plain", capture)
		require.NoError(t, err)
		require.False(t, changed)
		require.Equal(t, node.Revision, retried.Revision)
		require.Equal(t, accepted, replay)
	}
	beforeMove, err := s.MemoryObservation(ctx, capture.CollectionID, path)
	require.NoError(t, err)
	_, err = s.RebindMemorySource(ctx, captureScope(s, capture), beforeMove, "renamed.md")
	require.NoError(t, err)
	_, err = s.RebindMemorySource(ctx, captureScope(s, capture), beforeMove, "renamed.md")
	require.NoError(t, err)
	require.NoError(t, s.withReadTx(ctx, func(tx *sql.Tx) error {
		var lookupErr error
		got, lookupErr = s.memoryReceiptTx(ctx, tx, original)
		return lookupErr
	}))
	require.Equal(t, original, got)
}

// A live watch provenance still needs its cursor for metadata validation.
// Exercise cascade behavior in isolation and leave that invariant intact.
func checkMemoryHistoryWithoutCursor(t *testing.T, s *Store, first MemoryObservation) {
	t.Helper()
	ctx := t.Context()
	tx, err := s.writeDB.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer func() { require.NoError(t, tx.Rollback()) }()
	result, err := tx.ExecContext(ctx, "DELETE FROM watch_sources WHERE node_id=$1", first.NodeID)
	require.NoError(t, err)
	deleted, err := result.RowsAffected()
	require.NoError(t, err)
	require.EqualValues(t, 1, deleted)
	var count int
	require.NoError(t, tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM memory_sources WHERE collection_id=$1", first.CollectionID).Scan(&count))
	require.Zero(t, count)
	require.NoError(t, tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM memory_history WHERE content_version_id=$1", first.ContentVersionID).Scan(&count))
	require.Equal(t, 1, count)
}

func checkMemoryAutomaticHistory(t *testing.T, s *Store) {
	t.Helper()
	ctx := t.Context()
	_, capture, n, first := memoryCaptureFixture(t, s, false)
	for range 100 {
		capture.ObservedAt = capture.ObservedAt.Add(time.Second)
		_, _, changed, obs, err := s.SyncMemoryContent(ctx, "notes", "a.md", first.SHA256, 5, "text/plain", capture)
		require.NoError(t, err)
		require.False(t, changed)
		require.Equal(t, first.LineageID, obs.LineageID)
		require.Equal(t, capture.ObservedAt, obs.ObservedAt)
	}
	capture.ObservedAt = capture.ObservedAt.Add(time.Second)
	b, version, changed, second, err := s.SyncMemoryContent(ctx, "notes", "a.md", fakeHash("b2"), 6, "text/plain", capture)
	require.NoError(t, err)
	require.True(t, changed)
	require.Equal(t, version.ID, second.ContentVersionID)
	require.Equal(t, n.ID, b.ID)
	capture.ObservedAt = capture.ObservedAt.Add(time.Minute)
	_, err = s.RebindWatchedSource(ctx, "notes", "a.md", "moved.md", n.ID)
	require.ErrorIs(t, err, ErrMemoryBinding)
	wrong := capture
	wrong.IdentityDigest = fakeHash("f1")
	_, err = s.RebindMemorySource(ctx, captureScope(s, wrong), second, "moved.md")
	require.ErrorIs(t, err, ErrMemoryBinding)
	_, err = s.RebindMemorySource(ctx, captureScope(s, capture), second, "moved.md")
	require.NoError(t, err)
	moved, err := s.MemoryObservation(ctx, capture.CollectionID, "moved.md")
	require.NoError(t, err)
	require.Equal(t, first.LineageID, moved.LineageID)
	require.Equal(t, version.ID, moved.ContentVersionID)
	require.Equal(t, second.ObservedAt, moved.ObservedAt, "moving a file does not re-read its contents")
	var moveStamp string
	require.NoError(t, s.db.QueryRowContext(ctx, "SELECT observed_at FROM memory_history WHERE path=$1", storedString(s.postgresSchema != "", "moved.md")).Scan(&moveStamp))
	require.Equal(t, capture.ObservedAt.Format(timestampLayout), moveStamp)
	var count int
	require.NoError(t, s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM memory_history").Scan(&count))
	require.Equal(t, 3, count)
	require.NoError(t, s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM memory_receipts").Scan(&count))
	require.Zero(t, count)
	require.NoError(t, s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM blobs").Scan(&count))
	require.Equal(t, 2, count)
	var stamp string
	require.NoError(t, s.db.QueryRowContext(ctx, "SELECT observed_at FROM memory_history WHERE content_version_id=$1", first.ContentVersionID).Scan(&stamp))
	require.Equal(t, first.ObservedAt.Format(timestampLayout), stamp)
	err = s.withReadTx(ctx, func(tx *sql.Tx) error { _, e := s.memoryReceiptTx(ctx, tx, first); return e })
	require.ErrorIs(t, err, ErrMemoryUnavailable)

	checkMemoryHistoryWithoutCursor(t, s, first)

	// Recovery uses only portable evidence. Reopen the restored database
	// without a watcher or any of the original local identity witnesses.
	var snapshot bytes.Buffer
	require.NoError(t, s.ExportMetadata(ctx, &snapshot))
	path := filepath.Join(t.TempDir(), "portable.db")
	restored, err := Open(ctx, path)
	require.NoError(t, err)
	require.NoError(t, restored.ImportMetadata(ctx, &snapshot))
	require.NoError(t, restored.Close())
	reopened, err := Open(ctx, path)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, reopened.Close()) })
	got, err := reopened.MemoryObservation(ctx, capture.CollectionID, "moved.md")
	require.NoError(t, err)
	require.Equal(t, moved, got)
	// Portable metadata has no local root witness, even with the correct generation.
	empty := WatchPresenceScan{ListedDirs: []string{""}}
	require.ErrorIs(t, reopened.ReconcileWatchSourcePresence(ctx, "notes", empty, capture.ObservedAt), ErrMemoryBinding)
	require.ErrorIs(t, reopened.ReconcileMemoryPresence(ctx, captureScope(reopened, capture), empty, []MemoryObservation{moved}, capture.ObservedAt), ErrMemoryBinding)
	var retiredCount int
	require.NoError(t, reopened.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM watch_source_absences").Scan(&retiredCount))
	require.Zero(t, retiredCount)
	blocked, err := syncMemoryObservation(t, reopened, "notes", moved.Path, moved.SHA256, moved.Size, "text/plain", capture)
	require.ErrorIs(t, err, ErrMemoryBinding)
	require.Zero(t, blocked)
	_, err = reopened.RebindMemorySource(ctx, captureScope(reopened, capture), moved, "elsewhere.md")
	require.ErrorIs(t, err, ErrMemoryBinding)
	checkMemoryHistoryWithoutCursor(t, reopened, first)
	require.NoError(t, reopened.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM memory_history").Scan(&count))
	require.Equal(t, 3, count)
	result, err := reopened.PruneContentVersions(ctx, n.ID, b.Revision, VersionPruneSelector{VersionIDs: []string{first.ContentVersionID}}, true)
	require.NoError(t, err)
	require.Equal(t, 1, result.DeletedVersions)
	require.NoError(t, reopened.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM memory_history WHERE content_version_id=$1", first.ContentVersionID).Scan(&count))
	require.Zero(t, count)
	require.NoError(t, reopened.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM memory_history WHERE content_version_id=$1", version.ID).Scan(&count))
	require.Equal(t, 2, count)
	require.NoError(t, reopened.ValidateMetadata(ctx))
}

func TestMemoryCaptureReserved(t *testing.T) {
	t.Parallel()
	s := newTestStore(t)
	ctx := t.Context()
	run, _, n, first := memoryCaptureFixture(t, s, false)
	_, _, changedOrdinary, err := s.SyncWatchedContent(ctx, "notes", "a.md", fakeHash("b2"), 6, "text/plain")
	require.False(t, changedOrdinary)
	require.ErrorIs(t, err, ErrMemoryBinding)
	_, err = s.IngestFileExact(ctx, run, s.RootID(), "b.md", first.SHA256, 5, "text/plain", "b.md", "")
	require.ErrorIs(t, err, ErrMemoryBinding)
	for _, ref := range []string{"a.md", "other.md"} {
		_, _, err = s.AcceptPush(ctx, PushSource{Name: "notes", Ref: ref}, PushContent{RunID: testRunID(t), ParentPath: "/", Name: ref, Hash: first.SHA256, Size: 5, MIMEType: "text/plain"})
		require.ErrorIs(t, err, ErrMemoryBinding)
	}
	cursors, err := s.PushCursors(ctx, "notes", "", 10)
	require.NoError(t, err)
	require.Empty(t, cursors)
	require.Equal(t, first.ContentVersionID, requireNodeByID(t, s, n.ID).CurrentVersionID)
}

func TestMemoryCaptureTransitions(t *testing.T) {
	t.Parallel()
	s := newTestStore(t)
	ctx := t.Context()
	_, capture, n, first := memoryCaptureFixture(t, s, true)
	b, _, err := s.ReplaceContent(ctx, n.ID, n.Revision, fakeHash("b2"), 6, "text/plain")
	require.NoError(t, err)
	capture.ObservedAt = capture.ObservedAt.Add(time.Second)
	same, _, changed, obs, err := s.SyncMemoryContent(ctx, "notes", "a.md", b.BlobHash, b.Size, "text/plain", capture)
	require.NoError(t, err)
	require.False(t, changed)
	require.Equal(t, b.CurrentVersionID, same.CurrentVersionID)
	require.Equal(t, b.CurrentVersionID, obs.ContentVersionID)
	capture.ObservedAt = capture.ObservedAt.Add(time.Second)
	_, _, changed, latest, err := s.SyncMemoryContent(ctx, "notes", "a.md", first.SHA256, first.Size, "text/plain", capture)
	require.NoError(t, err)
	require.True(t, changed)
	require.NotEqual(t, first.ContentVersionID, latest.ContentVersionID)
	require.Equal(t, first.LineageID, latest.LineageID)
	capture.IdentityDigest = fakeHash("e5")
	_, _, changed, rotated, err := s.SyncMemoryContent(ctx, "notes", "a.md", first.SHA256, first.Size, "text/plain", capture)
	require.NoError(t, err)
	require.False(t, changed)
	require.NotEqual(t, first.LineageID, rotated.LineageID)
	require.Equal(t, latest.ContentVersionID, rotated.ContentVersionID)
	capture.IdentityDigest = ""
	unknown, err := syncMemoryObservation(t, s, "notes", "a.md", first.SHA256, first.Size, "text/plain", capture)
	require.ErrorIs(t, err, ErrMemoryBinding)
	require.Zero(t, unknown)
	still, err := s.MemoryObservation(ctx, capture.CollectionID, first.Path)
	require.NoError(t, err)
	require.Equal(t, rotated, still)
	bad := first
	bad.Size++
	err = s.withReadTx(ctx, func(tx *sql.Tx) error { _, e := s.memoryReceiptTx(ctx, tx, bad); return e })
	require.ErrorIs(t, err, ErrMemoryUnavailable)
}

func TestMemoryCaptureConfirmedAbsence(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "db")
	s, err := Open(ctx, path)
	require.NoError(t, err)
	_, capture, _, first := memoryCaptureFixture(t, s, true)
	require.NoError(t, s.ReconcileMemoryPresence(ctx, captureScope(s, capture), WatchPresenceScan{ListedDirs: []string{""}}, []MemoryObservation{first}, capture.ObservedAt))
	require.NoError(t, s.Close())
	s, err = Open(ctx, path)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, s.Close()) })
	require.NoError(t, s.DeleteWatchSourceAbsencesExcept(ctx, nil))
	scan := WatchPresenceScan{ListedDirs: []string{""}, RegularFiles: []string{"a.md"}, ListedEntries: []string{"a.md"}}
	changed, err := s.WatchSourcePresenceChanged(ctx, "notes", scan)
	require.NoError(t, err)
	require.False(t, changed)
	require.NoError(t, s.ReconcileMemoryPresence(ctx, captureScope(s, capture), scan, nil, capture.ObservedAt))
	got, err := syncMemoryObservation(t, s, "notes", "a.md", first.SHA256, first.Size, "text/plain", capture)
	require.ErrorIs(t, err, ErrNotFound)
	require.Zero(t, got)
	_, err = s.RebindMemorySource(ctx, captureScope(s, capture), first, "new.md")
	require.ErrorIs(t, err, ErrNotFound)
}

func TestMemoryRollback(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "db")
	s, err := Open(ctx, path)
	require.NoError(t, err)
	_, capture, n, first := memoryCaptureFixture(t, s, true)
	capture.ObservedAt = capture.ObservedAt.Add(time.Minute)
	_, err = s.db.ExecContext(ctx, `INSERT INTO memory_receipts SELECT collection_id,lineage_id,vault_id,path,$1,content_version_id,sha256,size,$2 FROM memory_receipts`, n.ID+1, capture.ObservedAt.Format(timestampLayout))
	require.NoError(t, err)
	obs, err := syncMemoryObservation(t, s, "notes", "a.md", first.SHA256, first.Size, "text/plain", capture)
	require.ErrorIs(t, err, ErrMemoryUnavailable)
	require.Zero(t, obs)
	require.NoError(t, s.Close())
	s, err = Open(ctx, path)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, s.Close()) })
	got, err := s.MemoryObservation(ctx, capture.CollectionID, "a.md")
	require.NoError(t, err)
	require.Equal(t, first, got)
	var count int
	require.NoError(t, s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM memory_receipts").Scan(&count))
	require.Equal(t, 2, count)
}

func TestMemoryCaptureAuthority(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s := newTestStore(t)
	run, capture, n, first := memoryCaptureFixture(t, s, true)
	for _, invalidate := range []func(*MemoryCapture){
		func(c *MemoryCapture) { c.Generation = "" },
		func(c *MemoryCapture) { c.IdentityDigest = "" },
		func(c *MemoryCapture) { c.IdentityDigest = "malformed" },
	} {
		invalid := capture
		invalidate(&invalid)
		_, obs, err := s.IngestMemoryFileExactTagged(ctx, run, s.RootID(), "b.md", first.SHA256, 5, "text/plain", "b.md", "", nil, invalid)
		require.ErrorIs(t, err, ErrMemoryBinding)
		require.Zero(t, obs)
		_, err = s.RebindMemorySource(ctx, captureScope(s, invalid), first, "b.md")
		require.ErrorIs(t, err, ErrMemoryBinding)
	}
	other := capture
	other.CollectionID = "a82c8789-ff80-442a-a86c-11ffa2812f42"
	got, err := syncMemoryObservation(t, s, "notes", "a.md", first.SHA256, 5, "text/plain", other)
	require.ErrorIs(t, err, ErrMemoryBinding)
	require.Zero(t, got)
	got, err = syncMemoryObservation(t, s, "notes", ".hidden/b.md", first.SHA256, 5, "text/plain", capture)
	require.ErrorIs(t, err, ErrMemoryBinding)
	require.Zero(t, got)
	got, err = syncMemoryObservation(t, s, "notes", "b.md", first.SHA256, 5, "text/plain", capture)
	require.ErrorIs(t, err, ErrNotFound)
	require.Zero(t, got)
	_, _, err = s.Trash(ctx, n.ID, n.Revision)
	require.NoError(t, err)
	// Admission checks HasWatchSource before sync and must see the same typed failure.
	_, err = s.HasWatchSource(ctx, "notes", first.Path)
	require.ErrorIs(t, err, ErrMemoryTrashed)
	got, err = syncMemoryObservation(t, s, "notes", "a.md", first.SHA256, 5, "text/plain", capture)
	require.ErrorIs(t, err, ErrMemoryTrashed)
	require.NotErrorIs(t, err, ErrNotFound)
	_, err = s.RebindMemorySource(ctx, captureScope(s, capture), first, "other.md")
	require.ErrorIs(t, err, ErrMemoryTrashed)
	require.Zero(t, got)
	_, got, err = s.IngestMemoryFileExactTagged(ctx, run, s.RootID(), "other.md", first.SHA256, 5, "text/plain", "a.md", "", nil, capture)
	require.Error(t, err)
	require.Zero(t, got)
	_, err = s.NodeByPath(ctx, "/other.md")
	require.ErrorIs(t, err, ErrNotFound)
}

func TestMemoryCaptureAuditSuspension(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s := newTestStore(t)
	run, capture, _, first := memoryCaptureFixture(t, s, false)
	plan, err := s.PreviewInitialAudit(ctx, s.RootID(), "cli", nil)
	require.NoError(t, err)
	_, err = s.EnableInitialAudit(ctx, plan)
	require.NoError(t, err)
	capture.Checkpoint = true
	got, err := syncMemoryObservation(t, s, "notes", "a.md", first.SHA256, 5, "text/plain", capture)
	require.ErrorIs(t, err, ErrAuditMutationUnsupported)
	require.Zero(t, got)
	_, got, err = s.IngestMemoryFileExactTagged(ctx, run, s.RootID(), "b.md", first.SHA256, 5, "text/plain", "b.md", "", nil, capture)
	require.ErrorIs(t, err, ErrAuditMutationUnsupported)
	require.Zero(t, got)
	_, err = s.RebindMemorySource(ctx, captureScope(s, capture), first, "b.md")
	require.ErrorIs(t, err, ErrAuditMutationUnsupported)
	var count int
	require.NoError(t, s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM memory_receipts").Scan(&count))
	require.Zero(t, count)
}

// Tests that only inspect source evidence need neither the archive head
// nor the content transition returned by SyncMemoryContent.
func syncMemoryObservation(t *testing.T, s *Store, watch, ref, hash string, size int64, mimeType string, capture MemoryCapture) (MemoryObservation, error) {
	t.Helper()
	_, _, changed, o, err := s.SyncMemoryContent(t.Context(), watch, ref, hash, size, mimeType, capture)
	if err != nil {
		require.False(t, changed)
	}
	return o, err
}
