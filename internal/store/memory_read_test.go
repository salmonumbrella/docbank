package store

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestMemoryVersionRead(t *testing.T) {
	t.Parallel()
	t.Run("sqlite", func(t *testing.T) { checkMemoryVersionRead(t, newTestStore(t)) })
	t.Run("postgres", func(t *testing.T) { checkMemoryVersionRead(t, newPostgresQueryStore(t)) })
}

func checkMemoryVersionRead(t *testing.T, s *Store) {
	t.Helper()
	ctx := t.Context()
	scope, a := seedMemory(t, s, "a.md", "A")
	n, err := s.NodeByID(ctx, a.NodeID)
	require.NoError(t, err)
	head, _, err := s.ReplaceContent(ctx, n.ID, n.Revision, fakeHash("b2"), 1, "text/plain")
	require.NoError(t, err)
	_, err = s.ResolveMemoryCurrent(ctx, scope, a.LineageID)
	require.ErrorIs(t, err, ErrMemoryStale)
	got, err := s.MemoryVersionObservation(ctx, scope, a.ContentVersionID, a.LineageID, nil)
	require.NoError(t, err)
	require.Equal(t, a, got)

	// The node alone does not make either independent edit a Memory version.
	back, _, err := s.ReplaceContent(ctx, n.ID, head.Revision, a.SHA256, a.Size, "text/plain")
	require.NoError(t, err)
	for _, version := range []string{head.CurrentVersionID, back.CurrentVersionID} {
		denied, err := s.MemoryVersionObservation(ctx, scope, version, a.LineageID, nil)
		require.ErrorIs(t, err, ErrMemoryUnavailable)
		require.Zero(t, denied)
	}
	got, err = s.MemoryVersionObservation(ctx, scope, a.ContentVersionID, "", nil)
	require.NoError(t, err)
	require.Equal(t, a, got)
	_, err = s.PruneContentVersions(ctx, n.ID, back.Revision, VersionPruneSelector{VersionIDs: []string{a.ContentVersionID}}, true)
	require.NoError(t, err)
	got, err = s.MemoryVersionObservation(ctx, scope, a.ContentVersionID, a.LineageID, &a.ObservedAt)
	require.ErrorIs(t, err, ErrMemoryUnavailable)
	require.Zero(t, got)
}

func TestMemoryVersionReadProof(t *testing.T) {
	t.Parallel()
	s := newTestStore(t)
	ctx := t.Context()
	_, capture, _, first := memoryCaptureFixture(t, s, false)
	c, _, err := s.MemoryCollectionByWatch(ctx, "notes")
	require.NoError(t, err)
	scope := MemoryScope{MemoryCollection: c, Eligible: func(string) bool { return true }}
	read := func(lineage string, stamp *time.Time, want MemoryObservation) {
		t.Helper()
		got, err := s.MemoryVersionObservation(ctx, scope, first.ContentVersionID, lineage, stamp)
		if want == (MemoryObservation{}) {
			require.ErrorIs(t, err, ErrMemoryUnavailable)
		} else {
			require.NoError(t, err)
		}
		require.Equal(t, want, got)
	}
	capture.ObservedAt = first.ObservedAt.Add(time.Second)
	refresh, err := syncMemoryObservation(t, s, "notes", first.Path, first.SHA256, first.Size, "text/plain", capture)
	require.NoError(t, err)
	read("", nil, first)
	read("", &refresh.ObservedAt, MemoryObservation{})
	pinned, err := s.MemoryReadObservation(ctx, scope, refresh)
	require.NoError(t, err)
	require.Equal(t, first, pinned)
	bad := refresh
	bad.Size++
	pinned, err = s.MemoryReadObservation(ctx, scope, bad)
	require.ErrorIs(t, err, ErrMemoryUnavailable)
	require.Zero(t, pinned)
	capture.Checkpoint = true
	capture.ObservedAt = capture.ObservedAt.Add(time.Nanosecond)
	checkpoint, err := syncMemoryObservation(t, s, "notes", first.Path, first.SHA256, first.Size, "text/plain", capture)
	require.NoError(t, err)
	read("", nil, first)
	read("", &checkpoint.ObservedAt, checkpoint)

	// A move records a new path and move time without issuing a checkpoint.
	moved := first
	moved.Path = "after.md"
	moved.ObservedAt = checkpoint.ObservedAt.Add(time.Minute)
	require.NoError(t, s.withLogicalTx(ctx, func(tx *sql.Tx) error {
		return s.recordMemoryEvidenceTx(ctx, tx, moved, false)
	}))
	read(first.LineageID, nil, MemoryObservation{})
	read(first.LineageID, &first.ObservedAt, first)
	read(first.LineageID, &checkpoint.ObservedAt, checkpoint)
	read(first.LineageID, &moved.ObservedAt, moved)
	scope.Eligible = func(ref string) bool { return ref == moved.Path }
	read("", nil, moved)
	read("", &checkpoint.ObservedAt, MemoryObservation{})
	scope.Eligible = func(string) bool { return true }

	capture.IdentityDigest = fakeHash("e2")
	capture.ObservedAt = moved.ObservedAt.Add(time.Minute)
	replacement, err := syncMemoryObservation(t, s, "notes", first.Path, first.SHA256, first.Size, "text/plain", capture)
	require.NoError(t, err)
	require.NotEqual(t, first.LineageID, replacement.LineageID)
	read("", nil, MemoryObservation{})
	read("", &replacement.ObservedAt, MemoryObservation{})
	read(replacement.LineageID, &replacement.ObservedAt, replacement)
	read(replacement.LineageID, &checkpoint.ObservedAt, MemoryObservation{})
	read(first.LineageID, &moved.ObservedAt, moved)
}

func TestMemoryVersionReadAuthority(t *testing.T) {
	t.Parallel()
	s := newTestStore(t)
	ctx := t.Context()
	scope, a := seedMemory(t, s, "a.md", "A")
	req := MemoryHoldRequest{Observation: a, Key: "read-test", Reason: "recovery"}
	_, err := s.CreateMemoryHold(ctx, memoryHoldTestScope(req), req)
	require.NoError(t, err)
	foreign, _ := seedMemoryFor(t, s, "other", a.Path, "A")
	for _, change := range []func(*MemoryScope){
		func(sc *MemoryScope) { sc.VaultID = foreign.CollectionID },
		func(sc *MemoryScope) { *sc = foreign },
		func(sc *MemoryScope) { sc.Eligible = nil },
		func(sc *MemoryScope) { sc.Eligible = func(string) bool { return false } },
	} {
		bad := scope
		change(&bad)
		got, err := s.MemoryVersionObservation(ctx, bad, a.ContentVersionID, a.LineageID, &a.ObservedAt)
		require.ErrorIs(t, err, ErrMemoryUnavailable)
		require.Zero(t, got)
	}
	got, err := s.MemoryVersionObservation(ctx, scope, a.ContentVersionID, foreign.CollectionID, nil)
	require.ErrorIs(t, err, ErrMemoryUnavailable)
	require.Zero(t, got)
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	_, err = s.MemoryVersionObservation(canceled, scope, a.ContentVersionID, "", nil)
	require.ErrorIs(t, err, context.Canceled)

	// Neither a cursor nor a hold can repair missing or mismatched provenance.
	_, err = s.db.ExecContext(ctx, "UPDATE memory_history SET size=size+1 WHERE content_version_id=$1", a.ContentVersionID)
	require.NoError(t, err)
	got, err = s.MemoryVersionObservation(ctx, scope, a.ContentVersionID, a.LineageID, &a.ObservedAt)
	require.ErrorIs(t, err, ErrMemoryUnavailable)
	require.Zero(t, got)
}

func TestMemoryHistory(t *testing.T) {
	t.Parallel()
	t.Run("sqlite", func(t *testing.T) { checkMemoryHistory(t, newTestStore(t)) })
	t.Run("postgres", func(t *testing.T) { checkMemoryHistory(t, newPostgresQueryStore(t)) })
}

func checkMemoryHistory(t *testing.T, s *Store) {
	t.Helper()
	ctx := t.Context()
	scope, a := seedMemory(t, s, "a.md", "A")
	capture := MemoryCapture{CollectionID: a.CollectionID, Generation: scope.Generation, IdentityDigest: fakeHash("c3"), ObservedAt: a.ObservedAt.Add(time.Second), Checkpoint: true}
	again, err := syncMemoryObservation(t, s, "notes", a.Path, a.SHA256, a.Size, "text/markdown", capture)
	require.NoError(t, err)
	capture.Checkpoint = false
	capture.ObservedAt = a.ObservedAt.Add(time.Minute)
	b, err := syncMemoryObservation(t, s, "notes", a.Path, fakeHash("b2"), 1, "text/markdown", capture)
	require.NoError(t, err)
	back, err := syncMemoryObservation(t, s, "notes", a.Path, a.SHA256, 1, "text/markdown", capture)
	require.NoError(t, err)
	require.NotEqual(t, a.ContentVersionID, back.ContentVersionID)
	s.SetMemoryHealth(scope.MemoryCollection, false)
	first, second := b, back
	if first.ContentVersionID < second.ContentVersionID {
		first, second = second, first
	}
	items, next, err := s.MemoryHistory(ctx, scope, a.Path, "", "", 1)
	require.NoError(t, err)
	require.NotEmpty(t, next)
	require.Len(t, items, 1)
	require.Equal(t, first, items[0].Observation)
	require.Empty(t, items[0].CheckpointTimes)
	require.Nil(t, items[0].SamePathUnproven)
	items, end, err := s.MemoryHistory(ctx, scope, a.Path, "", next, 2)
	require.NoError(t, err)
	require.Empty(t, end)
	require.Len(t, items, 2)
	require.Equal(t, second, items[0].Observation)
	require.Equal(t, a, items[1].Observation)
	require.Equal(t, []time.Time{a.ObservedAt, again.ObservedAt}, items[1].CheckpointTimes)
	require.False(t, items[1].CheckpointTimesTruncated)
	items, _, err = s.MemoryHistory(ctx, scope, "", a.LineageID, "", 100)
	require.NoError(t, err)
	require.Len(t, items, 3)
	for _, bad := range []struct {
		path, lineage, cursor string
		limit                 int
	}{
		{"", "", "", 1}, {a.Path, a.LineageID, "", 1}, {a.Path, "", "garbage", 1}, {a.Path, "", "", 0}, {a.Path, "", "", 101},
	} {
		page, cursor, err := s.MemoryHistory(ctx, scope, bad.path, bad.lineage, bad.cursor, bad.limit)
		require.ErrorIs(t, err, ErrMemoryBinding)
		require.Empty(t, page)
		require.Empty(t, cursor)
	}
	// Repeated saves of unchanged bytes share one history item. Exercise both
	// sides of the limit without changing the outer history cursor.
	times := []time.Time{a.ObservedAt, again.ObservedAt}
	for _, total := range []int{MemoryCheckpointTimeLimit, MemoryCheckpointTimeLimit + 2} {
		require.NoError(t, s.withLogicalTx(ctx, func(tx *sql.Tx) error {
			for len(times) < total {
				checkpoint := a
				checkpoint.ObservedAt = a.ObservedAt.Add(time.Duration(len(times)) * time.Second)
				if err := s.recordMemoryEvidenceTx(ctx, tx, checkpoint, true); err != nil {
					return err
				}
				times = append(times, checkpoint.ObservedAt)
			}
			return nil
		}))
		page, cursor, err := s.MemoryHistory(ctx, scope, a.Path, "", next, 2)
		require.NoError(t, err)
		require.Empty(t, cursor)
		require.Len(t, page, 2)
		require.Equal(t, a, page[1].Observation)
		require.Equal(t, times[total-MemoryCheckpointTimeLimit:], page[1].CheckpointTimes)
		require.Equal(t, total > MemoryCheckpointTimeLimit, page[1].CheckpointTimesTruncated)
	}
	// The second receipt is now outside the window and differs from the
	// original history time, so only the exact checkpoint can prove it.
	old, err := s.MemoryVersionObservation(ctx, scope, a.ContentVersionID, a.LineageID, &again.ObservedAt)
	require.NoError(t, err)
	require.Equal(t, again, old)
	n := requireNodeByID(t, s, a.NodeID)
	_, err = s.PruneContentVersions(ctx, n.ID, n.Revision, VersionPruneSelector{VersionIDs: []string{a.ContentVersionID}}, true)
	require.NoError(t, err)
	items, end, err = s.MemoryHistory(ctx, scope, a.Path, "", next, 2)
	require.NoError(t, err)
	require.Empty(t, end)
	require.Len(t, items, 1)
	require.Equal(t, second, items[0].Observation)
}

func TestMemoryHistoryRetirement(t *testing.T) {
	t.Parallel()
	s, ctx := newTestStore(t), t.Context()
	scope, a := seedMemory(t, s, "restore.md", "A")
	capture := MemoryCapture{CollectionID: a.CollectionID, Generation: scope.Generation, IdentityDigest: fakeHash("ef"), ObservedAt: a.ObservedAt.Add(time.Second)}
	replaced, err := syncMemoryObservation(t, s, "notes", a.Path, a.SHA256, a.Size, "text/markdown", capture)
	require.NoError(t, err)
	require.NotEqual(t, a.LineageID, replaced.LineageID)
	items, _, err := s.MemoryHistory(ctx, scope, "", a.LineageID, "", 1)
	require.NoError(t, err)
	require.Len(t, items, 1)
	require.Equal(t, &replaced, items[0].SamePathUnproven)

	require.NoError(t, s.ReconcileMemoryPresence(ctx, scope, WatchPresenceScan{ListedDirs: []string{""}}, []MemoryObservation{replaced}, capture.ObservedAt.Add(time.Second)))
	run, err := s.BeginIngest(ctx, "watch", "notes")
	require.NoError(t, err)
	capture.ObservedAt = capture.ObservedAt.Add(time.Minute)
	_, newFile, err := s.IngestMemoryFileExactTagged(ctx, run, s.RootID(), "new.md", a.SHA256, a.Size, "text/markdown", a.Path, "", nil, capture)
	require.NoError(t, err)
	require.NotEqual(t, a.NodeID, newFile.NodeID)
	items, _, err = s.MemoryHistory(ctx, scope, a.Path, "", "", 3)
	require.NoError(t, err)
	require.Len(t, items, 3)
	for i, want := range []MemoryObservation{newFile, replaced, a} {
		require.Equal(t, want, items[i].Observation)
		require.Nil(t, items[i].SamePathUnproven)
		got, err := s.MemoryVersionObservation(ctx, scope, want.ContentVersionID, want.LineageID, &want.ObservedAt)
		require.NoError(t, err)
		require.Equal(t, want, got)
	}
}

func TestMemoryHistoryNarrowing(t *testing.T) {
	t.Parallel()
	s, ctx := newTestStore(t), t.Context()
	scope, a := seedMemory(t, s, "before.md", "A")
	scope.Eligible = func(string) bool { return true }
	scope.MoveProof = &MemoryCapture{CollectionID: a.CollectionID, Generation: scope.Generation, IdentityDigest: fakeHash("c3"), ObservedAt: a.ObservedAt.Add(time.Second)}
	_, err := s.RebindMemorySource(ctx, scope, a, "after.md")
	require.NoError(t, err)
	old := scope
	c, p, err := s.MemoryCollectionByWatch(ctx, scope.WatchName)
	require.NoError(t, err)
	p.PreviousGeneration = c.Generation
	c.Generation = fakeHash("ef")
	p.Exclude = []string{"after.md"}
	require.NoError(t, s.NarrowMemoryCollection(ctx, old.Generation, c, p))
	scope.MemoryCollection = c
	scope.Eligible = func(ref string) bool { return ref == a.Path }
	for _, deny := range []MemoryScope{old, scope} {
		items, next, err := s.MemoryHistory(ctx, deny, "after.md", "", "", 1)
		require.ErrorIs(t, err, ErrMemoryUnavailable)
		require.Empty(t, items)
		require.Empty(t, next)
	}
	items, next, err := s.MemoryHistory(ctx, scope, "", a.LineageID, "", 1)
	require.NoError(t, err)
	require.Len(t, items, 1)
	require.Equal(t, a, items[0].Observation)
	require.Empty(t, next)
	got, err := s.MemoryVersionObservation(ctx, scope, a.ContentVersionID, a.LineageID, &a.ObservedAt)
	require.NoError(t, err)
	require.Equal(t, a, got)
	got, err = s.MemoryVersionObservation(ctx, old, a.ContentVersionID, a.LineageID, &a.ObservedAt)
	require.ErrorIs(t, err, ErrMemoryUnavailable)
	require.Zero(t, got)
}
