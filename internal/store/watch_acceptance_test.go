package store

import (
	"testing"
	"time"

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
	edited, _, err := s.ReplaceContent(ctx, node.ID, node.Revision, fakeHash("b2"), 6, "text/plain")
	require.NoError(t, err)
	got, err = s.WatchedSourceAcceptance(ctx, "notes", ref, fakeHash("a1"))
	require.NoError(t, err)
	require.NotNil(t, got.Version)
	require.Equal(t, node.CurrentVersionID, got.Version.ID)
	require.NotEqual(t, got.Node.CurrentVersionID, got.Version.ID)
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
