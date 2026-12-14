package store

import (
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func checkMemoryHoldCleanup(t *testing.T, s *Store) {
	t.Helper()
	ctx, req := t.Context(), acceptedHoldRequest(t, s)
	scope, a := memoryHoldTestScope(req), req.Observation
	// Make A eligible for the age selector without waiting for a clock tick.
	old := time.Now().UTC().Add(-2 * time.Hour).Format(timestampLayout)
	_, err := s.db.ExecContext(ctx, `UPDATE content_versions SET recorded_at=$1 WHERE version_id=$2`, old, a.ContentVersionID)
	require.NoError(t, err)
	first, err := s.CreateMemoryHold(ctx, scope, req)
	require.NoError(t, err)
	req.Key = "drill-02"
	second, err := s.CreateMemoryHold(ctx, scope, req)
	require.NoError(t, err)
	require.NotEqual(t, first.ID, second.ID)
	_, err = s.ReleaseMemoryHold(ctx, scope, a.CollectionID, first.ID)
	require.NoError(t, err)

	n := requireNodeByID(t, s, a.NodeID)
	b, _, err := s.ReplaceContent(ctx, n.ID, n.Revision, fakeHash("b2"), 6, "text/plain")
	require.NoError(t, err)
	all := VersionPruneSelector{AllPrior: true}
	for _, selector := range []VersionPruneSelector{
		{VersionIDs: []string{a.ContentVersionID}},
		{KeepNewest: 1},
		{OlderThan: time.Hour},
		all,
	} {
		for _, run := range []bool{false, true} {
			report, err := s.PruneContentVersions(ctx, n.ID, b.Revision, selector, run)
			require.NoError(t, err)
			require.Empty(t, report.Candidates)
			require.Equal(t, []string{a.ContentVersionID}, contentVersionIDs(report.DependencyRetained))
			require.False(t, report.Changed)
		}
	}
	blob := BlobInfo{Hash: a.SHA256, Size: a.Size}
	dead, err := s.UnreachableBlobs(ctx)
	require.NoError(t, err)
	require.NotContains(t, dead, blob)
	require.Error(t, s.DeleteBlobRows(ctx, []string{a.SHA256}))

	// Checkpoint B without holding it. Neither that citation nor a second
	// occurrence of A's bytes should protect another version.
	capture := MemoryCapture{CollectionID: a.CollectionID, Generation: fakeHash("a1"), IdentityDigest: fakeHash("c3"),
		ObservedAt: a.ObservedAt.Add(time.Second), Checkpoint: true}
	cited, err := syncMemoryObservation(t, s, "notes", a.Path, b.BlobHash, b.Size, b.MimeType, capture)
	require.NoError(t, err)
	require.Equal(t, b.CurrentVersionID, cited.ContentVersionID)
	again, _, err := s.ReplaceContent(ctx, n.ID, b.Revision, a.SHA256, a.Size, "text/plain")
	require.NoError(t, err)
	require.NotEqual(t, a.ContentVersionID, again.CurrentVersionID)
	c, _, err := s.ReplaceContent(ctx, n.ID, again.Revision, fakeHash("c3"), 7, "text/plain")
	require.NoError(t, err)
	report, err := s.PruneContentVersions(ctx, n.ID, c.Revision, all, true)
	require.NoError(t, err)
	require.Equal(t, []string{again.CurrentVersionID, cited.ContentVersionID}, contentVersionIDs(report.Candidates))
	require.Equal(t, []string{a.ContentVersionID}, contentVersionIDs(report.DependencyRetained))
	require.Equal(t, 2, report.DeletedVersions)
	require.Equal(t, 1, report.SharedBlobs)
	dead, err = s.UnreachableBlobs(ctx)
	require.NoError(t, err)
	require.NotContains(t, dead, blob)
	require.Contains(t, dead, BlobInfo{Hash: b.BlobHash, Size: b.Size})

	_, err = s.ReleaseMemoryHold(ctx, scope, a.CollectionID, second.ID)
	require.NoError(t, err)
	_, err = s.ContentVersionByID(ctx, a.ContentVersionID)
	require.NoError(t, err)
	dead, err = s.UnreachableBlobs(ctx)
	require.NoError(t, err)
	require.NotContains(t, dead, blob)
	report, err = s.PruneContentVersions(ctx, n.ID, report.Node.Revision, all, true)
	require.NoError(t, err)
	require.Equal(t, 1, report.DeletedVersions)
	_, err = s.ContentVersionByID(ctx, a.ContentVersionID)
	require.ErrorIs(t, err, ErrNotFound)
	dead, err = s.UnreachableBlobs(ctx)
	require.NoError(t, err)
	require.Contains(t, dead, blob)
}

func checkMemoryHoldRevert(t *testing.T, s *Store) {
	t.Helper()
	ctx, req := t.Context(), acceptedHoldRequest(t, s)
	a := req.Observation
	n := requireNodeByID(t, s, a.NodeID)
	b, _, err := s.ReplaceContent(ctx, n.ID, n.Revision, fakeHash("b2"), 6, "text/plain")
	require.NoError(t, err)
	c, _, err := s.ReplaceContent(ctx, n.ID, b.Revision, fakeHash("c3"), 7, "text/plain")
	require.NoError(t, err)
	revert, _, _, err := s.RevertContent(ctx, n.ID, c.Revision, b.CurrentVersionID)
	require.NoError(t, err)
	// A changed source matching the current revert checkpoints that exact head.
	req.Observation, err = syncMemoryObservation(t, s, "notes", a.Path, b.BlobHash, b.Size, b.MimeType,
		MemoryCapture{CollectionID: a.CollectionID, Generation: fakeHash("a1"), IdentityDigest: fakeHash("c3"),
			ObservedAt: a.ObservedAt.Add(time.Second), Checkpoint: true})
	require.NoError(t, err)
	require.Equal(t, revert.CurrentVersionID, req.Observation.ContentVersionID)
	_, err = s.CreateMemoryHold(ctx, memoryHoldTestScope(req), req)
	require.NoError(t, err)
	for _, run := range []bool{false, true} {
		report, err := s.PruneContentVersions(ctx, n.ID, revert.Revision, VersionPruneSelector{AllPrior: true}, run)
		require.NoError(t, err)
		require.False(t, report.CheckpointRequired)
		require.Nil(t, report.Checkpoint)
		require.Equal(t, revert.CurrentVersionID, report.Node.CurrentVersionID)
		require.Equal(t, []string{revert.CurrentVersionID, b.CurrentVersionID}, contentVersionIDs(report.DependencyRetained))
		require.Equal(t, []string{c.CurrentVersionID, a.ContentVersionID}, contentVersionIDs(report.Candidates))
	}
}

func checkMemoryHoldTrashBounded(t *testing.T, s *Store) {
	t.Helper()
	checkMemoryHoldTrash(t, s, true)
}

func checkMemoryHoldTrashUnbounded(t *testing.T, s *Store) {
	t.Helper()
	checkMemoryHoldTrash(t, s, false)
}

func checkMemoryHoldTrash(t *testing.T, s *Store, bounded bool) {
	t.Helper()
	ctx, req := t.Context(), acceptedHoldRequest(t, s)
	scope, a := memoryHoldTestScope(req), req.Observation
	first, err := s.CreateMemoryHold(ctx, scope, req)
	require.NoError(t, err)
	req.Key = "drill-02"
	second, err := s.CreateMemoryHold(ctx, scope, req)
	require.NoError(t, err)
	n := requireNodeByID(t, s, a.NodeID)
	_, _, err = s.ReplaceContent(ctx, n.ID, n.Revision, fakeHash("b2"), 6, "text/plain")
	require.NoError(t, err)
	_, _, err = s.TrashPath(ctx, "/runbooks")
	require.NoError(t, err)
	other, err := s.CreateFile(ctx, s.RootID(), "unrelated.txt", fakeHash("dd"), 4, "text/plain")
	require.NoError(t, err)
	_, _, err = s.Trash(ctx, other.ID, other.Revision)
	require.NoError(t, err)

	for _, run := range []bool{false, true} {
		var report TrashEmptyResult
		if bounded {
			report, err = s.TrashEmptyBounded(ctx, 0, 1, run)
		} else {
			report, err = s.TrashEmpty(ctx, 0, run)
		}
		require.NoError(t, err)
		want := TrashEmptyResult{Candidates: 1, Retained: 1, Run: run}
		if run {
			want.Deleted = 1
		}
		require.Equal(t, want, report)
	}
	_, err = s.NodeByID(ctx, other.ID)
	require.ErrorIs(t, err, ErrNotFound)
	require.NotNil(t, requireNodeByID(t, s, n.ID).TrashedAt)
	for _, id := range []string{first.ID, second.ID} {
		_, err = s.ReleaseMemoryHold(ctx, scope, a.CollectionID, id)
		require.NoError(t, err)
	}
	_, err = s.ContentVersionByID(ctx, a.ContentVersionID)
	require.NoError(t, err)
	report, err := s.TrashEmpty(ctx, 0, true)
	require.NoError(t, err)
	require.Equal(t, TrashEmptyResult{Candidates: 1, Deleted: 1, Run: true}, report)
	_, err = s.ContentVersionByID(ctx, a.ContentVersionID)
	require.ErrorIs(t, err, ErrNotFound)
}

func checkMemoryHoldPackageCancellation(t *testing.T, s *Store) {
	t.Helper()
	ctx, req := t.Context(), acceptedHoldRequest(t, s)
	_, err := s.CreateMemoryHold(ctx, memoryHoldTestScope(req), req)
	require.NoError(t, err)
	job, _, _, unheld := receivedRecordPublication(t, s)
	run, err := s.PackageIngestRun(ctx, job.PackageID)
	require.NoError(t, err)
	// Stage a replacement on the watched node. Only its prior version is held.
	n := requireNodeByID(t, s, req.Observation.NodeID)
	staged, changed, err := s.ReplaceContentForIngest(ctx, run, n.ID, n.Revision,
		fakeHash("d4"), 8, "text/plain", "staged.md", "")
	require.NoError(t, err)
	require.True(t, changed)
	_, err = s.CancelPackageImportJob(ctx, job.Owner, job.OperationID)
	require.NoError(t, err)
	_, err = s.ContentVersionByID(ctx, unheld.ContentVersionID)
	require.ErrorIs(t, err, ErrNotFound)
	require.Equal(t, staged.Node.CurrentVersionID, requireNodeByID(t, s, n.ID).CurrentVersionID)
	_, err = s.ContentVersionByID(ctx, req.Observation.ContentVersionID)
	require.NoError(t, err)
}

func checkMemoryHoldPruneRace(t *testing.T, s *Store) {
	t.Helper()
	ctx, req := t.Context(), acceptedHoldRequest(t, s)
	scope, a := memoryHoldTestScope(req), req.Observation
	n := requireNodeByID(t, s, a.NodeID)
	b, _, err := s.ReplaceContent(ctx, n.ID, n.Revision, fakeHash("b2"), 6, "text/plain")
	require.NoError(t, err)

	start := make(chan struct{})
	var wg sync.WaitGroup
	var hold MemoryHold
	var holdErr error
	wg.Go(func() {
		<-start
		hold, holdErr = s.CreateMemoryHold(ctx, scope, req)
	})
	// Rendezvous with the creator before either writer enters its transaction.
	start <- struct{}{}
	report, err := s.PruneContentVersions(ctx, n.ID, b.Revision, VersionPruneSelector{AllPrior: true}, true)
	wg.Wait()
	require.NoError(t, err)
	holds, err := s.ListMemoryHolds(ctx, scope, a.CollectionID, "", 0)
	require.NoError(t, err)
	_, err = s.ContentVersionByID(ctx, a.ContentVersionID)
	if holdErr != nil {
		require.ErrorIs(t, holdErr, ErrMemoryUnavailable)
		require.ErrorIs(t, err, ErrNotFound)
		require.Empty(t, holds)
		require.Equal(t, 1, report.DeletedVersions)
		return
	}
	require.NoError(t, err)
	require.Equal(t, []MemoryHold{hold}, holds)
	require.Equal(t, a.ContentVersionID, hold.Observation.ContentVersionID)
	require.Nil(t, hold.ReleasedAt)
	require.Equal(t, []string{a.ContentVersionID}, contentVersionIDs(report.DependencyRetained))
	require.Zero(t, report.DeletedVersions)
}
