package store

import (
	"bytes"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestMemoryLegacyAbsenceActivation(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"restart", "restore", "narrow"} {
		t.Run(mode, func(t *testing.T) {
			ctx, s := t.Context(), newTestStore(t)
			_, capture, _, a := memoryCaptureFixture(t, s, true)
			c, policy, err := s.MemoryCollectionByWatch(ctx, "notes")
			require.NoError(t, err)
			when := a.ObservedAt.Add(time.Minute).Truncate(time.Second)
			_, err = s.writeDB.ExecContext(ctx, `INSERT INTO watch_source_absences(watch_name,source_ref,absent_since) VALUES('notes','a.md',$1)`, when.Format(time.RFC3339))
			require.NoError(t, err)
			if mode == "restore" {
				var snapshot bytes.Buffer
				require.NoError(t, s.ExportMetadata(ctx, &snapshot))
				s = newTestStore(t)
				require.NoError(t, s.ImportMetadata(ctx, &snapshot))
			}
			wrong := policy
			wrong.RootWitness = fakeHash("ff")
			require.ErrorIs(t, s.BindMemoryPolicy(ctx, c, wrong), ErrMemoryBinding)
			blocked, err := s.MemorySourceRetired(ctx, c.WatchName, a.Path)
			require.NoError(t, err)
			require.True(t, blocked)
			switch mode {
			case "restore", "narrow":
				policy.PreviousGeneration = c.Generation
				c.Generation = fakeHash("e5")
				if mode == "restore" {
					policy.RootWitness = fakeHash("b4")
					require.NoError(t, s.ReattachMemoryCollection(ctx, policy.PreviousGeneration, c, policy))
				} else {
					policy.Exclude = []string{"private"}
					require.NoError(t, s.NarrowMemoryCollection(ctx, policy.PreviousGeneration, c, policy))
				}
				_, err = syncMemoryObservation(t, s, "notes", a.Path, a.SHA256, a.Size, "text/plain", capture)
				require.ErrorIs(t, err, ErrMemoryBinding)
				capture.Generation = c.Generation
			default:
				require.NoError(t, s.BindMemoryPolicy(ctx, c, policy))
			}
			blocked, err = s.MemorySourceRetired(ctx, c.WatchName, a.Path)
			require.NoError(t, err)
			require.False(t, blocked)
			var stamp string
			require.NoError(t, s.db.QueryRowContext(ctx, `SELECT retired_at FROM memory_retirements WHERE lineage_id=$1 AND reason='missing'`, a.LineageID).Scan(&stamp))
			require.Equal(t, when.Format(timestampLayout), stamp)
			_, err = syncMemoryObservation(t, s, "notes", a.Path, a.SHA256, a.Size, "text/plain", capture)
			require.ErrorIs(t, err, ErrNotFound)
			run, err := s.BeginIngest(ctx, "watch", "notes")
			require.NoError(t, err)
			capture.ObservedAt = when.Add(time.Minute)
			_, newcomer, err := s.IngestMemoryFileExactTagged(ctx, run, s.RootID(), "new.md", a.SHA256, a.Size, "text/plain", a.Path, "", nil, capture)
			require.NoError(t, err)
			require.NotEqual(t, a.NodeID, newcomer.NodeID)
			require.NotEqual(t, a.LineageID, newcomer.LineageID)
			requireMemoryContractReceipt(t, s, a)
			require.NoError(t, s.ValidateMetadata(ctx))
		})
	}
}

func TestMemoryDiscontinuousReplay(t *testing.T) {
	t.Parallel()
	s := newTestStore(t)
	_, capture, _, a := memoryCaptureFixture(t, s, true)
	// Even identical timestamps and native proofs cannot turn the first
	// observation after a gap into a retry of a pre-gap checkpoint.
	capture.Discontinuous = true
	syncCapture := func(c MemoryCapture, hash string) MemoryObservation {
		t.Helper()
		o, err := syncMemoryObservation(t, s, "notes", a.Path, hash, a.Size, "text/plain", c)
		require.NoError(t, err)
		return o
	}
	b := syncCapture(capture, a.SHA256)
	require.NotEqual(t, a.LineageID, b.LineageID)
	require.Equal(t, b, syncCapture(capture, a.SHA256))
	requireMemoryContractReceipt(t, s, b)
	invalid := capture
	invalid.Generation = fakeHash("aa")
	_, err := syncMemoryObservation(t, s, "notes", a.Path, a.SHA256, a.Size, "text/plain", invalid)
	require.ErrorIs(t, err, ErrMemoryBinding)
	invalid = capture
	invalid.IdentityDigest = ""
	_, err = syncMemoryObservation(t, s, "notes", a.Path, a.SHA256, a.Size, "text/plain", invalid)
	require.ErrorIs(t, err, ErrMemoryBinding)
	capture.IdentityDigest = fakeHash("e5")
	c := syncCapture(capture, a.SHA256)
	require.NotEqual(t, b.LineageID, c.LineageID)
	d := syncCapture(capture, fakeHash("bb"))
	require.NotEqual(t, c.LineageID, d.LineageID)
	require.Equal(t, d, syncCapture(capture, d.SHA256))
	capture.ObservedAt = capture.ObservedAt.Add(time.Second)
	e := syncCapture(capture, d.SHA256)
	require.NotEqual(t, d.LineageID, e.LineageID)
	collection, policy, err := s.MemoryCollectionByWatch(t.Context(), "notes")
	require.NoError(t, err)
	policy.PreviousGeneration = collection.Generation
	policy.Exclude = []string{"private"}
	collection.Generation = fakeHash("f6")
	require.NoError(t, s.NarrowMemoryCollection(t.Context(), policy.PreviousGeneration, collection, policy))
	capture.Generation = collection.Generation
	f := syncCapture(capture, e.SHA256)
	require.NotEqual(t, e.LineageID, f.LineageID)
	require.Equal(t, f, syncCapture(capture, e.SHA256))
	require.NoError(t, s.ValidateMetadata(t.Context()))
}
