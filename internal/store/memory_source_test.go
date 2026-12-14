package store

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func checkMemoryBinding(t *testing.T, s *Store) {
	t.Helper()
	ctx := t.Context()
	c := MemoryCollection{"93a12748-f249-4c36-8ce6-4c6631abf242", s.VaultID(), "notes", fakeHash("a1")}
	require.NoError(t, s.BindMemoryCollection(ctx, c))
	require.NoError(t, s.BindMemoryCollection(ctx, c))
	changed := c
	changed.Generation = fakeHash("b2")
	require.ErrorIs(t, s.BindMemoryCollection(ctx, changed), ErrMemoryBinding)
	_, err := s.MemoryObservation(ctx, c.CollectionID, "a.md")
	require.ErrorIs(t, err, ErrNotFound)
	changed = c
	changed.CollectionID = "a82c8789-ff80-442a-a86c-11ffa2812f42"
	require.ErrorIs(t, s.BindMemoryCollection(ctx, changed), ErrMemoryBinding)
	replacement := c
	replacement.WatchName = "other"
	require.ErrorIs(t, s.BindMemoryCollection(ctx, replacement), ErrMemoryBinding)
	run, err := s.BeginIngest(ctx, "watch", "legacy")
	require.NoError(t, err)
	_, err = s.IngestFileExact(ctx, run, s.RootID(), "legacy.md", fakeHash("d1"), 1, "text/plain", "legacy.md", "")
	require.NoError(t, err)
	changed.WatchName = "legacy"
	require.ErrorIs(t, s.BindMemoryCollection(ctx, changed), ErrMemoryBinding)
	_, _, err = s.AcceptPush(ctx, PushSource{Name: "push", Ref: "push.md"}, PushContent{RunID: testRunID(t), ParentPath: "/", Name: "push.md", Hash: fakeHash("d2"), Size: 2, MIMEType: "text/plain"})
	require.NoError(t, err)
	changed.WatchName = "push"
	require.ErrorIs(t, s.BindMemoryCollection(ctx, changed), ErrMemoryBinding)
}

func checkMemoryPolicyChanges(t *testing.T, s *Store) {
	t.Helper()
	ctx := t.Context()
	c := MemoryCollection{"93a12748-f249-4c36-8ce6-4c6631abf242", s.VaultID(), "notes", fakeHash("a1")}
	initial := MemoryPolicy{BaseFingerprint: fakeHash("a2"), RootWitness: fakeHash("a3"), Exclude: []string{"private"}, ExcludePatterns: []string{"*.tmp"}}
	require.NoError(t, s.BindMemoryPolicy(ctx, c, initial))
	require.NoError(t, s.BindMemoryPolicy(ctx, c, initial))
	run, err := s.BeginIngest(ctx, "watch", c.WatchName)
	require.NoError(t, err)
	capture := MemoryCapture{CollectionID: c.CollectionID, Generation: c.Generation, IdentityDigest: fakeHash("c3"), ObservedAt: time.Date(2026, 1, 2, 3, 4, 5, 123, time.UTC)}
	_, first, err := s.IngestMemoryFileExactTagged(ctx, run, s.RootID(), "café.md", fakeHash("ab"), 5, "text/markdown", "café.md", "", nil, capture)
	require.NoError(t, err)
	_, err = s.MemoryObservation(ctx, c.CollectionID, "cafe\u0301.md")
	require.ErrorIs(t, err, ErrNotFound)
	identity := func() string {
		t.Helper()
		var digest string
		require.NoError(t, s.db.QueryRowContext(ctx, "SELECT identity_digest FROM memory_sources WHERE collection_id=$1", c.CollectionID).Scan(&digest))
		return digest
	}
	next := c
	next.Generation = fakeHash("b1")
	narrowed := initial
	narrowed.PreviousGeneration = c.Generation
	narrowed.Exclude = []string{"tmp", "private"}
	require.ErrorIs(t, s.BindMemoryPolicy(ctx, next, narrowed), ErrMemoryBinding)
	require.ErrorIs(t, s.NarrowMemoryCollection(ctx, fakeHash("ff"), next, narrowed), ErrMemoryBinding)
	for _, alter := range []func(*MemoryPolicy){
		func(p *MemoryPolicy) { p.Exclude = []string{"tmp"} },
		func(p *MemoryPolicy) { p.Exclude = []string{"private", "private"} },
		func(p *MemoryPolicy) { p.BaseFingerprint = fakeHash("aa") },
		func(p *MemoryPolicy) { p.RootWitness = fakeHash("bb") },
		func(p *MemoryPolicy) { p.ExcludePatterns = []string{"*.secret"} },
		func(p *MemoryPolicy) { p.PreviousGeneration = fakeHash("cc") },
	} {
		bad := narrowed
		alter(&bad)
		require.ErrorIs(t, s.NarrowMemoryCollection(ctx, c.Generation, next, bad), ErrMemoryBinding)
	}
	require.NoError(t, s.NarrowMemoryCollection(ctx, c.Generation, next, narrowed))
	checkStale := func() {
		t.Helper()
		empty := WatchPresenceScan{ListedDirs: []string{""}}
		require.ErrorIs(t, s.ReconcileWatchSourcePresence(ctx, "notes", empty, capture.ObservedAt), ErrMemoryBinding)
		require.ErrorIs(t, s.ReconcileMemoryPresence(ctx, "notes", capture.CollectionID, capture.Generation, empty, capture.ObservedAt), ErrMemoryBinding)
		var retiredCount int
		require.NoError(t, s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM watch_source_absences").Scan(&retiredCount))
		require.Zero(t, retiredCount)
		blocked, err := syncMemoryObservation(t, s, c.WatchName, first.Path, first.SHA256, first.Size, "text/markdown", capture)
		require.ErrorIs(t, err, ErrMemoryBinding)
		require.Zero(t, blocked)
		_, _, err = s.IngestMemoryFileExactTagged(ctx, run, s.RootID(), "b.md", first.SHA256, first.Size, "text/markdown", "tmp/b.md", "", nil, capture)
		require.ErrorIs(t, err, ErrMemoryBinding)
		_, err = s.RebindMemorySource(ctx, c.WatchName, first.Path, "tmp/b.md", first.NodeID, capture)
		require.ErrorIs(t, err, ErrMemoryBinding)
	}
	checkStale()
	capture.Generation = next.Generation
	require.ErrorIs(t, s.NarrowMemoryCollection(ctx, c.Generation, next, narrowed), ErrMemoryBinding)
	require.ErrorIs(t, s.BindMemoryPolicy(ctx, c, initial), ErrMemoryBinding)
	require.NoError(t, s.BindMemoryPolicy(ctx, next, narrowed))
	current, policy, err := s.MemoryCollectionByWatch(ctx, c.WatchName)
	require.NoError(t, err)
	require.Equal(t, next, current)
	require.Equal(t, narrowed, policy)
	require.Equal(t, capture.IdentityDigest, identity())

	latest := next
	latest.Generation = fakeHash("d1")
	attached := narrowed
	attached.RootWitness = fakeHash("d2")
	attached.PreviousGeneration = next.Generation
	widened := attached
	widened.Exclude = initial.Exclude
	require.ErrorIs(t, s.ReattachMemoryCollection(ctx, next.Generation, latest, widened), ErrMemoryBinding)
	require.NoError(t, s.ReattachMemoryCollection(ctx, next.Generation, latest, attached))
	require.ErrorIs(t, s.ReattachMemoryCollection(ctx, next.Generation, latest, attached), ErrMemoryBinding)
	current, policy, err = s.MemoryCollectionByWatch(ctx, c.WatchName)
	require.NoError(t, err)
	require.Equal(t, latest, current)
	require.Equal(t, attached, policy)
	require.Empty(t, identity())
	checkStale()
	got, err := s.MemoryObservation(ctx, c.CollectionID, "café.md")
	require.NoError(t, err)
	require.Equal(t, first, got)
	capture.Generation = latest.Generation
	_, err = s.RebindMemorySource(ctx, c.WatchName, first.Path, "new.md", first.NodeID, capture)
	require.ErrorIs(t, err, ErrMemoryBinding, "a cleared native identity cannot prove a rename")
	resumed, err := syncMemoryObservation(t, s, c.WatchName, first.Path, first.SHA256, first.Size, "text/markdown", capture)
	require.NoError(t, err)
	require.NotEqual(t, first.LineageID, resumed.LineageID)
	repeated, err := syncMemoryObservation(t, s, c.WatchName, first.Path, first.SHA256, first.Size, "text/markdown", capture)
	require.NoError(t, err)
	require.Equal(t, resumed, repeated)
}

func checkMemoryObservation(t *testing.T, s *Store) {
	t.Helper()
	ctx := t.Context()
	_, capture, n, first := memoryCaptureFixture(t, s, false)
	_, err := s.MemoryObservation(ctx, "a82c8789-ff80-442a-a86c-11ffa2812f42", first.Path)
	require.ErrorIs(t, err, ErrNotFound)
	newer, _, err := s.ReplaceContent(ctx, n.ID, n.Revision, fakeHash("b2"), 6, "text/plain")
	require.NoError(t, err)
	got, err := s.MemoryObservation(ctx, first.CollectionID, first.Path)
	require.NoError(t, err)
	require.Equal(t, first, got)
	pruned, err := s.PruneContentVersions(ctx, n.ID, newer.Revision, VersionPruneSelector{VersionIDs: []string{first.ContentVersionID}}, true)
	require.NoError(t, err)
	got, err = s.MemoryObservation(ctx, first.CollectionID, first.Path)
	require.ErrorIs(t, err, ErrMemoryUnavailable)
	require.Zero(t, got)

	// Even a cursor pointing at an identical manual edit needs an actual
	// acceptance for that UUID, lineage and path.
	repeated, _, err := s.ReplaceContent(ctx, n.ID, pruned.Node.Revision, first.SHA256, first.Size, "text/plain")
	require.NoError(t, err)
	_, err = s.db.ExecContext(ctx, "UPDATE memory_sources SET content_version_id=$1 WHERE collection_id=$2", repeated.CurrentVersionID, first.CollectionID)
	require.NoError(t, err)
	got, err = s.MemoryObservation(ctx, first.CollectionID, first.Path)
	require.ErrorIs(t, err, ErrMemoryUnavailable)
	require.Zero(t, got)
	got, err = syncMemoryObservation(t, s, "notes", first.Path, first.SHA256, first.Size, "text/plain", capture)
	require.ErrorIs(t, err, ErrMemoryUnavailable)
	require.Zero(t, got)
}

func TestMemoryBindingValidation(t *testing.T) {
	t.Parallel()
	s := newTestStore(t)
	ctx := t.Context()
	c := MemoryCollection{"93a12748-f249-4c36-8ce6-4c6631abf242", s.VaultID(), "notes", fakeHash("a1")}
	for _, bad := range []MemoryCollection{
		{"bad", c.VaultID, c.WatchName, c.Generation},
		{c.CollectionID, "a82c8789-ff80-442a-a86c-11ffa2812f42", c.WatchName, c.Generation},
		{c.CollectionID, c.VaultID, "other/watch", c.Generation},
		{c.CollectionID, c.VaultID, c.WatchName, fakeHash("FF")},
	} {
		require.ErrorIs(t, s.BindMemoryCollection(ctx, bad), ErrMemoryBinding)
	}
	for _, rule := range []string{"", "/home/example", "../x", "./a", "C:/tmp", "a\\b", "x\x00.md"} {
		policy := MemoryPolicy{BaseFingerprint: fakeHash("12"), RootWitness: fakeHash("13"), Exclude: []string{rule}}
		require.ErrorIs(t, s.BindMemoryPolicy(ctx, c, policy), ErrMemoryBinding)
	}
	for _, ref := range []string{".private/a.md", "a/.b.md", "x/../a.md", "dir/a:b.md", "a.txt", "/a.md", "x\\a.md", "x\x00.md"} {
		_, err := s.MemoryObservation(ctx, c.CollectionID, ref)
		require.ErrorIs(t, err, ErrMemoryBinding, ref)
	}
	_, _, err := s.MemoryCollectionByWatch(ctx, c.WatchName)
	require.ErrorIs(t, err, ErrNotFound)
	seedInitialAuditAuthority(t, s, s.RootID())
	require.ErrorIs(t, s.BindMemoryCollection(ctx, c), ErrAuditMutationUnsupported)
}
