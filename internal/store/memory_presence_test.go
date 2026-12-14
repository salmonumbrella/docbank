package store

import (
	"bytes"
	"path"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func seedMemory(t *testing.T, s *Store, ref, body string) (MemoryScope, MemoryObservation) {
	t.Helper()
	return seedMemoryFor(t, s, "notes", ref, body)
}

func seedMemoryFor(t *testing.T, s *Store, watch, ref, body string) (MemoryScope, MemoryObservation) {
	t.Helper()
	ctx := t.Context()
	id, err := newUUIDv4()
	require.NoError(t, err)
	c := MemoryCollection{CollectionID: id, VaultID: s.VaultID(), WatchName: watch, Generation: fakeHash("a1")}
	require.NoError(t, s.BindMemoryPolicy(ctx, c, MemoryPolicy{BaseFingerprint: fakeHash("a2"), RootWitness: fakeHash("a3")}))
	folder, err := s.Mkdir(ctx, s.RootID(), watch)
	require.NoError(t, err)
	run, err := s.BeginIngest(ctx, "watch", watch)
	require.NoError(t, err)
	capture := MemoryCapture{CollectionID: id, Generation: c.Generation, IdentityDigest: fakeHash("c3"), ObservedAt: time.Date(2026, 1, 2, 3, 4, 5, 123, time.UTC), Checkpoint: true}
	_, o, err := s.IngestMemoryFileExactTagged(ctx, run, folder.ID, path.Base(ref), testSHA256([]byte(body)), int64(len(body)), "text/markdown", ref, "", nil, capture)
	require.NoError(t, err)
	s.SetMemoryHealth(c, true)
	return MemoryScope{MemoryCollection: c, Eligible: func(name string) bool { return name == ref }}, o
}

func TestMemoryRetiresOnce(t *testing.T) {
	t.Parallel()
	checkMemoryRetiresOnce(t, newTestStore(t))
}

func checkMemoryRetiresOnce(t *testing.T, s *Store) {
	t.Helper()
	ctx := t.Context()
	scope, a := seedMemory(t, s, "a.md", "A")
	scan := WatchPresenceScan{ListedDirs: []string{""}}
	for range 2 {
		require.NoError(t, s.ReconcileMemoryPresence(ctx, scope, scan, []MemoryObservation{a}, a.ObservedAt.Add(time.Minute)))
	}
	_, err := s.ResolveMemoryCurrent(ctx, scope, a.LineageID)
	require.ErrorIs(t, err, ErrMemoryMissing)
	n, err := s.NodeByID(ctx, a.NodeID)
	require.NoError(t, err)
	require.Equal(t, a.ContentVersionID, n.CurrentVersionID)
	requireMemoryContractReceipt(t, s, a)
	var present bool
	require.NoError(t, s.db.QueryRowContext(ctx, "SELECT "+sourcePresentSQL+" FROM nodes n WHERE n.id=$1", a.NodeID).Scan(&present))
	require.False(t, present)
	var buf bytes.Buffer
	require.NoError(t, s.ExportMetadata(ctx, &buf))
	require.NoError(t, newTestStore(t).ImportMetadata(ctx, &buf))
}

func TestMemoryRetirementFence(t *testing.T) {
	t.Parallel()
	checkMemoryRetirementFence(t, newTestStore(t))
}

func checkMemoryRetirementFence(t *testing.T, s *Store) {
	t.Helper()
	ctx := t.Context()
	scope, a := seedMemory(t, s, "a.md", "A")
	capture := MemoryCapture{CollectionID: a.CollectionID, Generation: scope.Generation, IdentityDigest: fakeHash("c3"), ObservedAt: a.ObservedAt.Add(time.Second)}
	b, err := syncMemoryObservation(t, s, "notes", a.Path, fakeHash("b2"), 1, "text/markdown", capture)
	require.NoError(t, err)
	scan := WatchPresenceScan{ListedDirs: []string{""}}
	require.ErrorIs(t, s.ReconcileMemoryPresence(ctx, scope, scan, []MemoryObservation{a}, capture.ObservedAt), ErrMemoryStale)
	got, err := s.ResolveMemoryCurrent(ctx, scope, b.LineageID)
	require.NoError(t, err)
	require.Equal(t, b, got)
}

func captureScope(s *Store, capture MemoryCapture) MemoryScope {
	binding := MemoryCollection{CollectionID: capture.CollectionID, Generation: capture.Generation, WatchName: "notes", VaultID: s.VaultID()}
	return MemoryScope{MemoryCollection: binding,
		Eligible: func(string) bool { return true }, MoveProof: &capture,
	}
}

func TestMemoryMoveProofAndEpoch(t *testing.T) {
	t.Parallel()
	s, ctx := newTestStore(t), t.Context()
	scope, a := seedMemory(t, s, "a.md", "A")
	scope.Eligible = func(ref string) bool { return ref == "a.md" || ref == "b.md" }
	epoch, full, err := s.memoryHealthSnapshot(scope)
	require.NoError(t, err)
	_, err = s.RebindMemorySource(ctx, scope, a, "b.md")
	require.ErrorIs(t, err, ErrMemoryBinding)
	proof := MemoryCapture{CollectionID: a.CollectionID, Generation: scope.Generation, ObservedAt: a.ObservedAt.Add(time.Minute), IdentityDigest: fakeHash("dd")}
	scope.MoveProof = &proof
	_, err = s.RebindMemorySource(ctx, scope, a, "b.md")
	require.ErrorIs(t, err, ErrMemoryBinding)
	proof.IdentityDigest = fakeHash("c3")
	for _, change := range []func(*MemoryObservation){
		func(o *MemoryObservation) { o.LineageID = o.CollectionID },
		func(o *MemoryObservation) { o.NodeID++ },
		func(o *MemoryObservation) { o.ObservedAt = proof.ObservedAt },
		func(o *MemoryObservation) { o.ContentVersionID = o.CollectionID },
	} {
		stale := a
		change(&stale)
		_, err = s.RebindMemorySource(ctx, scope, stale, "b.md")
		require.ErrorIs(t, err, ErrMemoryStale)
	}
	_, err = s.RebindMemorySource(ctx, scope, a, "b.md")
	require.NoError(t, err)
	movedEpoch, asOf, err := s.memoryHealthSnapshot(scope)
	require.NoError(t, err)
	require.NotEqual(t, epoch, movedEpoch)
	require.Equal(t, full, asOf)
	// The byte observation stays at A, even though path history has move time.
	_, err = s.RebindMemorySource(ctx, scope, a, "b.md")
	require.NoError(t, err)
	moved, err := s.ResolveMemoryCurrent(ctx, scope, a.LineageID)
	require.NoError(t, err)
	require.Equal(t, "b.md", moved.Path)
	require.Equal(t, a.ObservedAt, moved.ObservedAt)
	forged := a
	forged.Path = "never-seen.md"
	permissive := scope
	permissive.Eligible = func(string) bool { return true }
	_, err = s.RebindMemorySource(ctx, permissive, forged, "b.md")
	require.ErrorIs(t, err, ErrMemoryStale)
	stale := a
	stale.ObservedAt = proof.ObservedAt
	_, err = s.RebindMemorySource(ctx, scope, stale, "b.md")
	require.ErrorIs(t, err, ErrMemoryStale)
	proof.ObservedAt = proof.ObservedAt.Add(time.Second)
	refreshed, err := syncMemoryObservation(t, s, "notes", moved.Path, moved.SHA256, moved.Size, "text/markdown", proof)
	require.NoError(t, err)
	_, err = s.RebindMemorySource(ctx, scope, a, "b.md")
	require.ErrorIs(t, err, ErrMemoryStale)
	pointEpoch, asOf, err := s.memoryHealthSnapshot(scope)
	require.NoError(t, err)
	require.NotEqual(t, movedEpoch, pointEpoch)
	require.Equal(t, full, asOf)
	scan := WatchPresenceScan{ListedDirs: []string{""}}
	require.ErrorIs(t, s.ReconcileMemoryPresence(ctx, scope, scan, []MemoryObservation{moved}, proof.ObservedAt), ErrMemoryStale)
	staleEpoch, _, err := s.memoryHealthSnapshot(scope)
	require.NoError(t, err)
	require.NotEqual(t, pointEpoch, staleEpoch)
	require.NoError(t, s.ReconcileMemoryPresence(ctx, scope, scan, []MemoryObservation{refreshed}, proof.ObservedAt))
	retiredEpoch, _, err := s.memoryHealthSnapshot(scope)
	require.NoError(t, err)
	require.NotEqual(t, staleEpoch, retiredEpoch)
	requireMemoryContractReceipt(t, s, a)
}

func TestMemoryContinuationChain(t *testing.T) {
	t.Parallel()
	s, ctx := newTestStore(t), t.Context()
	scope, first := seedMemory(t, s, "a.md", "A")
	req := MemoryHoldRequest{Observation: first, Key: "rotation", Reason: "restore-drill"}
	hold, err := s.CreateMemoryHold(ctx, memoryHoldTestScope(req), req)
	require.NoError(t, err)
	last := first
	capture := MemoryCapture{CollectionID: first.CollectionID, Generation: scope.Generation, ObservedAt: first.ObservedAt}
	var second MemoryObservation
	for i := 1; i <= 257; i++ {
		capture.ObservedAt = capture.ObservedAt.Add(time.Second)
		capture.IdentityDigest = testSHA256([]byte{byte(i), byte(i >> 8)})
		next, err := syncMemoryObservation(t, s, "notes", first.Path, first.SHA256, first.Size, "text/markdown", capture)
		require.NoError(t, err)
		require.NotEqual(t, last.LineageID, next.LineageID)
		require.Equal(t, first.ContentVersionID, next.ContentVersionID)
		last = next
		if i == 1 {
			second = last
		}
		if i == 50 || i == 256 {
			got, err := s.MemoryContinuation(ctx, scope, first.LineageID)
			require.NoError(t, err)
			require.Equal(t, last, got)
			_, err = s.ResolveMemoryCurrent(ctx, scope, first.LineageID)
			require.ErrorIs(t, err, ErrMemoryStale)
			require.NoError(t, s.ValidateMetadata(ctx))
		}
	}
	_, err = s.MemoryContinuation(ctx, scope, first.LineageID)
	require.ErrorIs(t, err, ErrNotFound)
	got, err := s.MemoryContinuation(ctx, scope, second.LineageID)
	require.NoError(t, err)
	require.Equal(t, last, got)
	// A corrupted edge must fail closed, even within the hop limit.
	var next string
	require.NoError(t, s.db.QueryRowContext(ctx, "SELECT next_lineage_id FROM memory_retirements WHERE lineage_id=$1", second.LineageID).Scan(&next))
	setNext := func(id string) {
		t.Helper()
		_, err := s.writeDB.ExecContext(ctx, "UPDATE memory_retirements SET next_lineage_id=$1 WHERE lineage_id=$2", id, second.LineageID)
		require.NoError(t, err)
	}
	setNext(first.LineageID)
	_, err = s.MemoryContinuation(ctx, scope, first.LineageID)
	require.ErrorIs(t, err, ErrNotFound)
	setNext(next)
	denied := scope
	denied.Eligible = func(string) bool { return false }
	_, err = s.MemoryContinuation(ctx, denied, second.LineageID)
	require.ErrorIs(t, err, ErrNotFound)
	_, err = s.ResolveMemoryCurrent(ctx, denied, first.LineageID)
	require.ErrorIs(t, err, ErrNotFound)
	scan := WatchPresenceScan{ListedDirs: []string{""}}
	require.NoError(t, s.ReconcileMemoryPresence(ctx, scope, scan, []MemoryObservation{last}, capture.ObservedAt))
	run, err := s.BeginIngest(ctx, "watch", "notes")
	require.NoError(t, err)
	_, reused, err := s.IngestMemoryFileExactTagged(ctx, run, s.RootID(), "reuse.md", first.SHA256, first.Size, "text/markdown", first.Path, "", nil, capture)
	require.NoError(t, err)
	require.NotEqual(t, first.NodeID, reused.NodeID)
	require.ErrorIs(t, s.ReconcileMemoryPresence(ctx, scope, scan, []MemoryObservation{last}, capture.ObservedAt), ErrMemoryStale)
	_, err = s.MemoryContinuation(ctx, scope, second.LineageID)
	require.ErrorIs(t, err, ErrNotFound)
	_, err = s.ResolveMemoryCurrent(ctx, scope, last.LineageID)
	require.ErrorIs(t, err, ErrMemoryMissing)
	_, err = s.ResolveMemoryCurrent(ctx, denied, last.LineageID)
	require.ErrorIs(t, err, ErrNotFound)
	got, err = s.ResolveMemoryCurrent(ctx, scope, reused.LineageID)
	require.NoError(t, err)
	require.Equal(t, reused, got)
	again, err := s.CreateMemoryHold(ctx, memoryHoldTestScope(req), req)
	require.NoError(t, err)
	require.Equal(t, hold, again)
	var snapshot bytes.Buffer
	require.NoError(t, s.ExportMetadata(ctx, &snapshot))
	require.NoError(t, newTestStore(t).ImportMetadata(ctx, &snapshot))
}

func TestMemoryContinuationBoundaries(t *testing.T) {
	t.Parallel()
	for _, boundary := range []string{"gap", "move-return", "policy"} {
		t.Run(boundary, func(t *testing.T) {
			s, ctx := newTestStore(t), t.Context()
			scope, first := seedMemory(t, s, "a.md", "A")
			capture := MemoryCapture{CollectionID: first.CollectionID, Generation: scope.Generation, ObservedAt: first.ObservedAt.Add(time.Minute), IdentityDigest: fakeHash("d4")}
			if boundary == "gap" {
				capture.Discontinuous = true
				capture.IdentityDigest = fakeHash("c3")
			}
			second, err := syncMemoryObservation(t, s, "notes", first.Path, first.SHA256, first.Size, "text/markdown", capture)
			require.NoError(t, err)
			require.NotEqual(t, first.LineageID, second.LineageID)
			switch boundary {
			case "move-return":
				scope.Eligible = func(string) bool { return true }
				scope.MoveProof = &capture
				_, err = s.RebindMemorySource(ctx, scope, second, "b.md")
				require.NoError(t, err)
				require.NoError(t, s.ValidateMetadata(ctx))
				moved, err := s.ResolveMemoryCurrent(ctx, scope, second.LineageID)
				require.NoError(t, err)
				_, err = s.RebindMemorySource(ctx, scope, moved, first.Path)
				require.NoError(t, err)
			case "policy":
				old := scope
				scope.Generation = fakeHash("e5")
				p := MemoryPolicy{PreviousGeneration: old.Generation, BaseFingerprint: fakeHash("a2"), RootWitness: fakeHash("a3"), Exclude: []string{"private"}}
				require.NoError(t, s.NarrowMemoryCollection(ctx, old.Generation, scope.MemoryCollection, p))
				_, _, err = s.memoryHealthSnapshot(old)
				require.ErrorIs(t, err, ErrMemoryUnknown)
				_, err = s.ResolveMemoryCurrent(ctx, scope, second.LineageID)
				require.ErrorIs(t, err, ErrMemoryUnknown)
				s.SetMemoryHealth(scope.MemoryCollection, true)
			}
			_, err = s.MemoryContinuation(ctx, scope, first.LineageID)
			require.ErrorIs(t, err, ErrNotFound)
			got, err := s.ResolveMemoryCurrent(ctx, scope, second.LineageID)
			require.NoError(t, err)
			require.Equal(t, second, got)
			require.NoError(t, s.ValidateMetadata(ctx))
		})
	}
}

func TestMemoryPrunedInventory(t *testing.T) {
	t.Parallel()
	s, ctx := newTestStore(t), t.Context()
	scope, a := seedMemory(t, s, "a.md", "A")
	edited, _, err := s.ReplaceContent(ctx, a.NodeID, UnconditionalRev, fakeHash("b2"), 2, "text/plain")
	require.NoError(t, err)
	_, err = s.ResolveMemoryCurrent(ctx, scope, a.LineageID)
	require.ErrorIs(t, err, ErrMemoryStale)
	capture := MemoryCapture{CollectionID: a.CollectionID, Generation: scope.Generation, IdentityDigest: fakeHash("c3"), ObservedAt: a.ObservedAt.Add(time.Minute)}
	_, err = syncMemoryObservation(t, s, "notes", a.Path, fakeHash("d1"), 2, "text/markdown", capture)
	require.ErrorIs(t, err, ErrMemoryDiverged)
	_, err = s.PruneContentVersions(ctx, a.NodeID, edited.Revision, VersionPruneSelector{AllPrior: true}, true)
	require.NoError(t, err)
	_, err = s.ResolveMemoryCurrent(ctx, scope, a.LineageID)
	require.ErrorIs(t, err, ErrMemoryUnavailable)
	_, err = syncMemoryObservation(t, s, "notes", a.Path, a.SHA256, a.Size, "text/markdown", capture)
	require.ErrorIs(t, err, ErrMemoryUnavailable)
	s.SetMemoryHealth(scope.MemoryCollection, false)
	bindings, err := s.MemoryBindings(ctx, scope)
	require.NoError(t, err)
	require.Equal(t, []MemoryObservation{a}, bindings)
	scan := WatchPresenceScan{ListedDirs: []string{""}}
	require.NoError(t, s.ReconcileMemoryPresence(ctx, scope, scan, bindings, capture.ObservedAt))
	s.SetMemoryHealth(scope.MemoryCollection, true)
	_, err = s.ResolveMemoryCurrent(ctx, scope, a.LineageID)
	require.ErrorIs(t, err, ErrMemoryMissing)
	require.Equal(t, edited.CurrentVersionID, requireNodeByID(t, s, a.NodeID).CurrentVersionID)
	require.NoError(t, s.ValidateMetadata(ctx))
}

func TestMemoryPresenceAuthorization(t *testing.T) {
	t.Parallel()
	s, ctx := newTestStore(t), t.Context()
	scope, a := seedMemory(t, s, "a.md", "A")
	absent := WatchPresenceScan{ListedDirs: []string{""}}
	for _, scan := range []WatchPresenceScan{
		{}, {ListedDirs: []string{""}, Unsettled: []string{a.Path}},
		{ListedDirs: []string{""}, Excluded: func(string) bool { return true }},
		{ListedDirs: []string{""}, RegularFiles: []string{a.Path}},
	} {
		require.ErrorIs(t, s.ReconcileMemoryPresence(ctx, scope, scan, []MemoryObservation{a}, a.ObservedAt), ErrMemoryStale)
	}
	denied := scope
	denied.Eligible = nil
	_, err := s.ResolveMemoryCurrent(ctx, denied, a.LineageID)
	require.ErrorIs(t, err, ErrNotFound)
	require.ErrorIs(t, s.ReconcileMemoryPresence(ctx, denied, absent, []MemoryObservation{a}, a.ObservedAt), ErrMemoryBinding)
	denied.Eligible = func(string) bool { return false }
	bindings, err := s.MemoryBindings(ctx, denied)
	require.NoError(t, err)
	require.Empty(t, bindings)
	require.ErrorIs(t, s.ReconcileMemoryPresence(ctx, denied, absent, []MemoryObservation{a}, a.ObservedAt), ErrMemoryBinding)
	denied.Eligible = func(string) bool { s.SetMemoryHealth(scope.MemoryCollection, true); return true }
	got, err := s.ResolveMemoryCurrent(ctx, denied, a.LineageID)
	require.ErrorIs(t, err, ErrMemoryStale)
	require.Zero(t, got)
	// A stale second candidate must roll back even an already retired first row.
	stale := a
	stale.ObservedAt = stale.ObservedAt.Add(time.Second)
	require.ErrorIs(t, s.ReconcileMemoryPresence(ctx, scope, absent, []MemoryObservation{a, stale}, stale.ObservedAt), ErrMemoryStale)
	got, err = s.ResolveMemoryCurrent(ctx, scope, a.LineageID)
	require.NoError(t, err)
	require.Equal(t, a, got)
}

func TestMemoryRetirementOwnership(t *testing.T) {
	t.Parallel()
	s, ctx := newTestStore(t), t.Context()
	scope, a := seedMemory(t, s, "a.md", "A")
	capture := MemoryCapture{CollectionID: a.CollectionID, Generation: scope.Generation, ObservedAt: a.ObservedAt.Add(time.Second), IdentityDigest: fakeHash("d4")}
	b, err := syncMemoryObservation(t, s, "notes", a.Path, a.SHA256, a.Size, "text/markdown", capture)
	require.NoError(t, err)
	forgeOwner := func() {
		t.Helper()
		_, err := s.writeDB.ExecContext(ctx, `UPDATE memory_retirements SET reason='missing',next_lineage_id='' WHERE lineage_id=$1`, a.LineageID)
		require.NoError(t, err)
		var out bytes.Buffer
		require.Error(t, s.ExportMetadata(ctx, &out))
		require.Empty(t, out.Bytes())
		_, err = s.writeDB.ExecContext(ctx, `UPDATE memory_retirements SET reason='superseded',next_lineage_id=$1 WHERE lineage_id=$2`, b.LineageID, a.LineageID)
		require.NoError(t, err)
		require.NoError(t, s.ValidateMetadata(ctx))
	}
	forgeOwner() // conflicting cursor and final retirement
	require.NoError(t, s.ReconcileMemoryPresence(ctx, scope, WatchPresenceScan{ListedDirs: []string{""}}, []MemoryObservation{b}, b.ObservedAt))
	forgeOwner() // duplicate final retirements
	_, _, err = s.Trash(ctx, a.NodeID, UnconditionalRev)
	require.NoError(t, err)
	_, err = s.TrashEmpty(ctx, 0, true)
	require.NoError(t, err)
	var count int
	require.NoError(t, s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM memory_retirements").Scan(&count))
	require.Zero(t, count)
	require.NoError(t, s.ValidateMetadata(ctx))
}
