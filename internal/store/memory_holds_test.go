package store

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

const memoryHoldCollectionID = "93a12748-f249-4c36-8ce6-4c6631abf242"

func acceptedHoldRequest(t *testing.T, s *Store) MemoryHoldRequest {
	t.Helper()
	return memoryHoldFixture(t, s, memoryHoldCollectionID, "notes", "runbooks", true)
}

func memoryHoldFixture(t *testing.T, s *Store, id, watch, dir string, checkpoint bool) MemoryHoldRequest {
	t.Helper()
	ctx := t.Context()
	c := MemoryCollection{CollectionID: id, VaultID: s.VaultID(), WatchName: watch, Generation: fakeHash("a1")}
	require.NoError(t, s.BindMemoryPolicy(ctx, c, MemoryPolicy{
		BaseFingerprint: fakeHash("a2"), RootWitness: fakeHash("a3"),
	}))
	parent, err := s.Mkdir(ctx, s.RootID(), dir)
	require.NoError(t, err)
	run, err := s.BeginIngest(ctx, "watch", watch)
	require.NoError(t, err)
	capture := MemoryCapture{CollectionID: id, Generation: c.Generation, IdentityDigest: fakeHash("c3"), ObservedAt: time.Date(2026, 1, 2, 3, 4, 5, 123, time.UTC), Checkpoint: checkpoint}
	_, obs, err := s.IngestMemoryFileExactTagged(ctx, run, parent.ID, "restore.md", fakeHash("a1"), 5, "text/plain", dir+"/restore.md", "", nil, capture)
	require.NoError(t, err)
	return MemoryHoldRequest{Observation: obs, Key: "drill-01", Reason: "restore-drill"}
}

func memoryHoldTestScope(req MemoryHoldRequest) MemoryHoldScope {
	return MemoryHoldScope{VaultID: req.Observation.VaultID, CollectionID: req.Observation.CollectionID, Owner: "vault-operator", Eligible: func(string) bool { return true }}
}

func checkMemoryHoldReplay(t *testing.T, s *Store) {
	t.Helper()
	ctx, req := t.Context(), acceptedHoldRequest(t, s)
	scope := memoryHoldTestScope(req)
	a := req.Observation
	capture := MemoryCapture{CollectionID: a.CollectionID, Generation: fakeHash("a1"), IdentityDigest: fakeHash("c3"), ObservedAt: a.ObservedAt.Add(time.Second), Checkpoint: true}
	b, err := syncMemoryObservation(t, s, "notes", a.Path, fakeHash("b2"), 6, "text/plain", capture)
	require.NoError(t, err)
	require.NotEqual(t, a.ContentVersionID, b.ContentVersionID)
	// A different wire offset preserves the exact instant, including nanoseconds.
	offset := req
	offset.Observation.ObservedAt = a.ObservedAt.In(time.FixedZone("offset", 5*60*60))
	require.True(t, a.Equal(offset.Observation))
	h, err := s.CreateMemoryHold(ctx, scope, offset)
	require.NoError(t, err)
	require.Equal(t, a, h.Observation)
	require.Equal(t, scope.Owner, h.Owner)
	require.NoError(t, validateUUIDv4(h.ID))
	require.Nil(t, h.ReleasedAt)
	again, err := s.CreateMemoryHold(ctx, scope, req)
	require.NoError(t, err)
	require.Equal(t, h, again)
	changed := req
	changed.Observation.ObservedAt = a.ObservedAt.Add(time.Nanosecond)
	require.False(t, a.Equal(changed.Observation))
	_, err = s.CreateMemoryHold(ctx, scope, changed)
	require.ErrorIs(t, err, ErrMemoryHoldConflict)
	changed = req
	changed.Reason = "other"
	_, err = s.CreateMemoryHold(ctx, scope, changed)
	require.ErrorIs(t, err, ErrMemoryHoldConflict)
	changed = req
	changed.Observation = b
	_, err = s.CreateMemoryHold(ctx, scope, changed)
	require.ErrorIs(t, err, ErrMemoryHoldConflict)
	released, err := s.ReleaseMemoryHold(ctx, scope, a.CollectionID, h.ID)
	require.NoError(t, err)
	require.NotNil(t, released.ReleasedAt)
	h.ReleasedAt = released.ReleasedAt
	require.Equal(t, h, released)
	again, err = s.ReleaseMemoryHold(ctx, scope, a.CollectionID, h.ID)
	require.NoError(t, err)
	require.Equal(t, released, again)
	node := requireNodeByID(t, s, a.NodeID)
	pruned, err := s.PruneContentVersions(ctx, a.NodeID, node.Revision, VersionPruneSelector{AllPrior: true}, true)
	require.NoError(t, err)
	require.Equal(t, 1, pruned.DeletedVersions)
	again, err = s.CreateMemoryHold(ctx, scope, req)
	require.NoError(t, err)
	require.Equal(t, released, again)
	req.Key = "new-after-prune"
	_, err = s.CreateMemoryHold(ctx, scope, req)
	require.ErrorIs(t, err, ErrMemoryUnavailable)
	all, err := s.ListMemoryHolds(ctx, scope, a.CollectionID, "", 0)
	require.NoError(t, err)
	require.Equal(t, []MemoryHold{released}, all)
}

func checkMemoryHoldProof(t *testing.T, s *Store) {
	t.Helper()
	ctx, req := t.Context(), acceptedHoldRequest(t, s)
	scope := memoryHoldTestScope(req)
	for _, forge := range []func(*MemoryObservation){
		func(a *MemoryObservation) { a.LineageID = "face0691-566d-41fa-8c97-2b831752924b" },
		func(a *MemoryObservation) { a.Size++ },
		func(a *MemoryObservation) { a.SHA256 = fakeHash("ff") },
		func(a *MemoryObservation) { a.Path = "other.md" },
		func(a *MemoryObservation) { a.NodeID++ },
		func(a *MemoryObservation) { a.ObservedAt = a.ObservedAt.Add(time.Nanosecond) },
		func(a *MemoryObservation) { a.ContentVersionID = "beee0691-566d-41fa-8c97-2b831752924b" },
	} {
		invalid := req
		forge(&invalid.Observation)
		_, err := s.CreateMemoryHold(ctx, scope, invalid)
		require.ErrorIs(t, err, ErrMemoryUnavailable)
	}
	auto := memoryHoldFixture(t, s, "aa1e0691-566d-41fa-8c97-2b831752924b", "auto", "auto", false)
	_, err := s.CreateMemoryHold(ctx, memoryHoldTestScope(auto), auto)
	require.ErrorIs(t, err, ErrMemoryUnavailable)
	var count int
	require.NoError(t, s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM memory_version_holds`).Scan(&count))
	require.Zero(t, count)
}

func checkMemoryHoldPages(t *testing.T, s *Store) {
	t.Helper()
	ctx, req := t.Context(), acceptedHoldRequest(t, s)
	scope := memoryHoldTestScope(req)
	other := memoryHoldFixture(t, s, "ca1e0691-566d-41fa-8c97-2b831752924b", "other", "other", true)
	_, err := s.CreateMemoryHold(ctx, memoryHoldTestScope(other), other)
	require.NoError(t, err)
	a, err := s.CreateMemoryHold(ctx, scope, req)
	require.NoError(t, err)
	foreign := scope
	foreign.Owner = "other-operator"
	_, err = s.CreateMemoryHold(ctx, foreign, req)
	require.NoError(t, err)
	_, err = s.ReleaseMemoryHold(ctx, foreign, scope.CollectionID, a.ID)
	require.ErrorIs(t, err, ErrNotFound)
	run, err := s.BeginIngest(ctx, "watch", "notes")
	require.NoError(t, err)
	_, visible, err := s.IngestMemoryFileExactTagged(ctx, run, s.RootID(), "second.md", fakeHash("c1"), 3,
		"text/plain", "second.md", "", nil, MemoryCapture{CollectionID: scope.CollectionID, Generation: fakeHash("a1"),
			IdentityDigest: fakeHash("c2"), ObservedAt: req.Observation.ObservedAt, Checkpoint: true})
	require.NoError(t, err)
	req.Observation = visible
	req.Key = "drill-02"
	b, err := s.CreateMemoryHold(ctx, scope, req)
	require.NoError(t, err)
	if a.ID > b.ID {
		a, b = b, a
	}
	narrow := scope
	narrow.Eligible = func(path string) bool { return path == b.Observation.Path }
	filtered, err := s.ListMemoryHolds(ctx, narrow, scope.CollectionID, "", 1)
	require.NoError(t, err)
	require.Equal(t, []MemoryHold{b}, filtered, "a hidden first row must not take the only page slot")
	first, err := s.ListMemoryHolds(ctx, scope, scope.CollectionID, "", 1)
	require.NoError(t, err)
	require.Equal(t, []MemoryHold{a}, first)
	second, err := s.ListMemoryHolds(ctx, scope, scope.CollectionID, a.ID, 1)
	require.NoError(t, err)
	require.Equal(t, []MemoryHold{b}, second)
	last, err := s.ListMemoryHolds(ctx, scope, scope.CollectionID, b.ID, 1)
	require.NoError(t, err)
	require.Empty(t, last)
	for _, limit := range []int{-1, 251} {
		_, err = s.ListMemoryHolds(ctx, scope, scope.CollectionID, "", limit)
		require.ErrorIs(t, err, ErrInvalidMemoryHold)
	}
	_, err = s.ListMemoryHolds(ctx, scope, scope.CollectionID, "bad", 10)
	require.ErrorIs(t, err, ErrInvalidMemoryHold)
	_, err = s.ListMemoryHolds(ctx, scope, other.Observation.CollectionID, "", 10)
	require.ErrorIs(t, err, ErrNotFound)
}

func checkMemoryHoldConcurrent(t *testing.T, s *Store) {
	t.Helper()
	ctx, req := t.Context(), acceptedHoldRequest(t, s)
	scope := memoryHoldTestScope(req)
	type result struct {
		h   MemoryHold
		err error
	}
	start := make(chan struct{})
	done := make(chan result, 2)
	for range 2 {
		go func() {
			<-start
			h, err := s.CreateMemoryHold(ctx, scope, req)
			done <- result{h, err}
		}()
	}
	close(start)
	a, b := <-done, <-done
	require.NoError(t, a.err)
	require.NoError(t, b.err)
	require.Equal(t, a.h, b.h)
	rows, err := s.ListMemoryHolds(ctx, scope, scope.CollectionID, "", 0)
	require.NoError(t, err)
	require.Equal(t, []MemoryHold{a.h}, rows)
}

func TestMemoryHoldRestart(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db := filepath.Join(t.TempDir(), "vault.db")
	s, err := Open(ctx, db)
	require.NoError(t, err)
	req := acceptedHoldRequest(t, s)
	scope := memoryHoldTestScope(req)
	h, err := s.CreateMemoryHold(ctx, scope, req)
	require.NoError(t, err)
	require.NoError(t, s.Close())
	reopened, err := Open(ctx, db)
	require.NoError(t, err)
	defer func() { require.NoError(t, reopened.Close()) }()
	again, err := reopened.CreateMemoryHold(ctx, scope, req)
	require.NoError(t, err)
	require.Equal(t, h, again)
}

func TestMemoryHoldValidation(t *testing.T) {
	t.Parallel()
	req := acceptedHoldRequest(t, newTestStore(t))
	req.Reason = strings.Repeat("é", 128)
	req.Key = strings.Repeat("k", 128)
	require.NoError(t, ValidateMemoryHoldRequest(req))
	for _, key := range []string{"", "a b", "?", "/", "é", req.Key + "x"} {
		bad := req
		bad.Key = key
		require.ErrorIs(t, ValidateMemoryHoldRequest(bad), ErrInvalidMemoryHold)
	}
	req.Key = "kata:case#A-1.b_ok"
	req.Reason = "Restore drill"
	require.NoError(t, ValidateMemoryHoldRequest(req))
	for _, reason := range []string{"", " ", "a/b", "a\\b", "a\tb", "a\nb", "a\x00b", "\xff", strings.Repeat("é", 129)} {
		bad := req
		bad.Reason = reason
		require.ErrorIs(t, ValidateMemoryHoldRequest(bad), ErrInvalidMemoryHold)
	}
}

func TestMemoryHoldNarrowing(t *testing.T) {
	t.Parallel()
	checkMemoryHoldNarrowing(t, newTestStore(t))
}

func checkMemoryHoldNarrowing(t *testing.T, s *Store) {
	t.Helper()
	ctx, req := t.Context(), acceptedHoldRequest(t, s)
	scope := memoryHoldTestScope(req)
	h, err := s.CreateMemoryHold(ctx, scope, req)
	require.NoError(t, err)
	denied := scope
	denied.Eligible = func(path string) bool { return !strings.HasPrefix(path, "runbooks/") }
	_, err = s.CreateMemoryHold(ctx, denied, req)
	require.ErrorIs(t, err, ErrNotFound)
	different := req
	different.Key = "excluded"
	_, err = s.CreateMemoryHold(ctx, denied, different)
	require.ErrorIs(t, err, ErrNotFound)
	// A caller must not probe a hidden hold by pairing its key with a visible path.
	different = req
	different.Observation.Path = "public.md"
	_, err = s.CreateMemoryHold(ctx, denied, different)
	require.ErrorIs(t, err, ErrNotFound)
	hidden, err := s.ListMemoryHolds(ctx, denied, scope.CollectionID, "", 1)
	require.NoError(t, err)
	require.Empty(t, hidden)
	_, err = s.ReleaseMemoryHold(ctx, denied, scope.CollectionID, h.ID)
	require.ErrorIs(t, err, ErrNotFound)
	node := requireNodeByID(t, s, h.Observation.NodeID)
	b, _, err := s.ReplaceContent(ctx, node.ID, node.Revision, fakeHash("b2"), 6, "text/plain")
	require.NoError(t, err)
	result, err := s.PruneContentVersions(ctx, b.ID, b.Revision, VersionPruneSelector{AllPrior: true}, true)
	require.NoError(t, err)
	require.Zero(t, result.DeletedVersions)
	admin := scope
	admin.Eligible = nil
	_, err = s.ListMemoryHolds(ctx, admin, scope.CollectionID, "", 0)
	require.ErrorIs(t, err, ErrNotFound)
	admin.ArchiveAdmin = true
	_, err = s.CreateMemoryHold(ctx, admin, req)
	require.ErrorIs(t, err, ErrNotFound)
	holds, err := s.ListMemoryHolds(ctx, admin, scope.CollectionID, "", 0)
	require.NoError(t, err)
	require.Equal(t, []MemoryHold{h}, holds)
	released, err := s.ReleaseMemoryHold(ctx, admin, scope.CollectionID, h.ID)
	require.NoError(t, err)
	require.NotNil(t, released.ReleasedAt)
}

func checkMemoryHoldScope(t *testing.T, s *Store) {
	t.Helper()
	ctx, req := t.Context(), acceptedHoldRequest(t, s)
	scope := memoryHoldTestScope(req)
	h, err := s.CreateMemoryHold(ctx, scope, req)
	require.NoError(t, err)
	for _, deny := range []func(*MemoryHoldScope){
		func(m *MemoryHoldScope) { m.Owner = "" },
		func(m *MemoryHoldScope) { m.Eligible = nil },
		func(m *MemoryHoldScope) { m.CollectionID = "" },
		func(m *MemoryHoldScope) { m.VaultID = "ca1e0691-566d-41fa-8c97-2b831752924b" },
	} {
		invalid := scope
		deny(&invalid)
		_, err = s.CreateMemoryHold(ctx, invalid, req)
		require.ErrorIs(t, err, ErrNotFound)
		_, err = s.ListMemoryHolds(ctx, invalid, scope.CollectionID, "", 0)
		require.ErrorIs(t, err, ErrNotFound)
		_, err = s.ReleaseMemoryHold(ctx, invalid, scope.CollectionID, h.ID)
		require.ErrorIs(t, err, ErrNotFound)
	}
	req.Observation.VaultID = "ca1e0691-566d-41fa-8c97-2b831752924b"
	_, err = s.CreateMemoryHold(ctx, scope, req)
	require.ErrorIs(t, err, ErrNotFound)
	scope.ArchiveAdmin = true
	scope.CollectionID = "ca1e0691-566d-41fa-8c97-2b831752924b"
	_, err = s.ListMemoryHolds(ctx, scope, scope.CollectionID, "", 0)
	require.ErrorIs(t, err, ErrNotFound)
}

func checkMemoryHoldAudit(t *testing.T, s *Store) {
	t.Helper()
	ctx, req := t.Context(), acceptedHoldRequest(t, s)
	scope := memoryHoldTestScope(req)
	h, err := s.CreateMemoryHold(ctx, scope, req)
	require.NoError(t, err)
	original := req
	ended := req
	ended.Key = "released-before-audit"
	held, err := s.CreateMemoryHold(ctx, scope, ended)
	require.NoError(t, err)
	released, err := s.ReleaseMemoryHold(ctx, scope, scope.CollectionID, held.ID)
	require.NoError(t, err)
	require.NotNil(t, released.ReleasedAt)
	plan, err := s.PreviewInitialAudit(ctx, s.RootID(), "api", nil)
	require.NoError(t, err)
	req.Key = "concurrent"
	a := req.Observation
	checkpoint := func() error {
		_, err := syncMemoryObservation(t, s, "notes", a.Path, a.SHA256, a.Size, "text/plain", MemoryCapture{
			CollectionID: a.CollectionID, Generation: fakeHash("a1"), IdentityDigest: fakeHash("c3"), ObservedAt: a.ObservedAt.Add(time.Second), Checkpoint: true,
		})
		return err
	}
	start := make(chan struct{})
	holdDone, auditDone := make(chan error, 1), make(chan error, 1)
	go func() { <-start; _, err := s.CreateMemoryHold(ctx, scope, req); holdDone <- err }()
	go func() { <-start; _, err := s.EnableInitialAudit(ctx, plan); auditDone <- err }()
	close(start)
	checkpointErr := checkpoint()
	holdErr, err := <-holdDone, <-auditDone
	if errors.Is(err, ErrAuditPreviewStale) {
		plan, err = s.PreviewInitialAudit(ctx, s.RootID(), "api", nil)
		require.NoError(t, err)
		_, err = s.EnableInitialAudit(ctx, plan)
	}
	require.NoError(t, err)
	expected := 3
	if holdErr != nil {
		require.ErrorIs(t, holdErr, ErrAuditMutationUnsupported)
		expected = 2
	}
	if checkpointErr != nil {
		require.ErrorIs(t, checkpointErr, ErrAuditMutationUnsupported)
	}
	// A lost response must still be recoverable after enrollment. Replaying
	// either operation is a read, even for a previously released claim.
	before, err := s.ListMemoryHolds(ctx, scope, scope.CollectionID, "", 0)
	require.NoError(t, err)
	require.Len(t, before, expected)
	for _, retry := range []struct {
		req  MemoryHoldRequest
		want MemoryHold
	}{{original, h}, {ended, released}} {
		got, err := s.CreateMemoryHold(ctx, scope, retry.req)
		require.NoError(t, err)
		require.Equal(t, retry.want, got)
	}
	again, err := s.ReleaseMemoryHold(ctx, scope, scope.CollectionID, released.ID)
	require.NoError(t, err)
	require.Equal(t, released, again)
	conflict := original
	conflict.Reason = "changed intent"
	_, err = s.CreateMemoryHold(ctx, scope, conflict)
	require.ErrorIs(t, err, ErrMemoryHoldConflict)
	denied := scope
	denied.Eligible = func(string) bool { return false }
	_, err = s.CreateMemoryHold(ctx, denied, original)
	require.ErrorIs(t, err, ErrNotFound)
	_, err = s.ReleaseMemoryHold(ctx, denied, scope.CollectionID, released.ID)
	require.ErrorIs(t, err, ErrNotFound)
	req.Key = "after-audit"
	_, err = s.CreateMemoryHold(ctx, scope, req)
	require.ErrorIs(t, err, ErrAuditMutationUnsupported)
	_, err = s.ReleaseMemoryHold(ctx, scope, scope.CollectionID, h.ID)
	require.ErrorIs(t, err, ErrAuditMutationUnsupported)
	require.ErrorIs(t, checkpoint(), ErrAuditMutationUnsupported)
	got, err := s.ListMemoryHolds(ctx, scope, scope.CollectionID, "", 0)
	require.NoError(t, err)
	require.Equal(t, before, got)
	require.Contains(t, got, h)
	require.Contains(t, got, released)
	version, err := s.ContentVersionByID(ctx, a.ContentVersionID)
	require.NoError(t, err)
	require.Equal(t, a.SHA256, version.BlobHash)
	status, err := s.AuditStatus(ctx, nil)
	require.NoError(t, err)
	require.True(t, status.Enabled)
	require.Equal(t, int64(1), status.OperationSequenceHighWater)
}

func TestMemoryHoldSeparateVault(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	original, other := newTestStore(t), newTestStore(t)
	req := acceptedHoldRequest(t, original)
	scope := memoryHoldTestScope(req)
	first, err := original.CreateMemoryHold(ctx, scope, req)
	require.NoError(t, err)
	plan, err := original.PreviewInitialAudit(ctx, original.RootID(), "api", nil)
	require.NoError(t, err)
	_, err = original.EnableInitialAudit(ctx, plan)
	require.NoError(t, err)
	next := acceptedHoldRequest(t, other)
	require.NotEqual(t, req.Observation.VaultID, next.Observation.VaultID)
	require.Equal(t, req.Observation.SHA256, next.Observation.SHA256)
	_, err = other.CreateMemoryHold(ctx, memoryHoldTestScope(next), req)
	require.ErrorIs(t, err, ErrNotFound)
	second, err := other.CreateMemoryHold(ctx, memoryHoldTestScope(next), next)
	require.NoError(t, err)
	require.NotEqual(t, first.Observation.ContentVersionID, second.Observation.ContentVersionID)
	got, err := original.ListMemoryHolds(ctx, scope, scope.CollectionID, "", 0)
	require.NoError(t, err)
	require.Equal(t, []MemoryHold{first}, got)
}
