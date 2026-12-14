package api

import (
	"context"
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
	"go.kenn.io/docbank/internal/ingest"
	"go.kenn.io/docbank/internal/store"
)

func TestWatchWaitRetries(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		changeAfter time.Duration
		timeout     int64
		want        string
		calls       int
	}{
		{"check once", 0, 0, "source_changed", 1},
		{"periodic rehash", 0, 5, "source_changed", 4},
		{"hint", 250 * time.Millisecond, 5, "accepted", 2},
		{"final check", 0, 1, "source_changed", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				calls := 0
				changed := func(context.Context, string) bool { return tc.changeAfter > 0 && time.Since(start) >= tc.changeAfter }
				checkpoint := func(ctx context.Context, ref, digest string) (store.MemoryObservation, error) {
					calls++
					require.Equal(t, "a.md", ref)
					require.Equal(t, strings.Repeat("a", 64), digest)
					if changed(ctx, ref) {
						return store.MemoryObservation{NodeID: 9}, nil
					}
					return store.MemoryObservation{}, &ingest.MemoryMismatchError{SHA256: strings.Repeat("b", 64), Size: 0}
				}
				res, obs, err := waitMemoryCheckpoint(t.Context(), "notes", WatchedSourceWaitRequest{Path: "a.md", SHA256: strings.Repeat("a", 64), TimeoutSeconds: &tc.timeout}, checkpoint, changed)
				require.NoError(t, err)
				require.Equal(t, tc.want, res.Outcome)
				require.Equal(t, tc.calls, calls)
				if tc.want == "accepted" {
					require.Equal(t, int64(9), obs.NodeID)
					require.Nil(t, res.ObservedSize)
				} else {
					require.Equal(t, strings.Repeat("b", 64), res.ObservedSHA256)
					require.Equal(t, int64(0), *res.ObservedSize)
				}
			})
		})
	}
}

func TestWatchWaitDeadlineAndOutcomes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		err  error
		want string
	}{
		{ingest.ErrMemoryDifferent, "source_changed"}, {ingest.ErrMemoryMissing, "source_missing"}, {ingest.ErrMemoryUnobserved, "unobserved"},
		{ingest.ErrMemoryInaccessible, "inaccessible"}, {ingest.ErrMemoryRetired, "source_retired"}, {ingest.ErrMemoryUnavailable, "unavailable"},
		{nil, "timeout"},
	} {
		t.Run(tc.want, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				checkpoint := func(ctx context.Context, _, _ string) (store.MemoryObservation, error) {
					if tc.err == nil {
						<-ctx.Done()
					}
					return store.MemoryObservation{NodeID: 23}, tc.err
				}
				res, obs, err := waitMemoryCheckpoint(t.Context(), "notes", WatchedSourceWaitRequest{TimeoutSeconds: new(int64(0))}, checkpoint, func(context.Context, string) bool { return false })
				require.NoError(t, err)
				require.Equal(t, tc.want, res.Outcome)
				require.Zero(t, obs)
				require.Empty(t, res.ObservedSHA256)
				require.Nil(t, res.ObservedSize)
			})
		})
	}
}

func TestWatchWaitInternalFailureIsNotInaccessible(t *testing.T) {
	t.Parallel()
	for _, failure := range []error{errors.New("secret host path"), ingest.ErrMemoryStopped} {
		checkpoint := func(context.Context, string, string) (store.MemoryObservation, error) {
			return store.MemoryObservation{}, failure
		}
		res, obs, err := waitMemoryCheckpoint(t.Context(), "notes", WatchedSourceWaitRequest{}, checkpoint, func(context.Context, string) bool { return false })
		require.ErrorIs(t, err, failure)
		require.Zero(t, res)
		require.Zero(t, obs)
	}
}

func TestWatchWaitBackoffSurvivesRepeatedHints(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		calls := 0
		checkpoint := func(context.Context, string, string) (store.MemoryObservation, error) {
			calls++
			return store.MemoryObservation{}, ingest.ErrMemoryUnobserved
		}
		res, _, err := waitMemoryCheckpoint(t.Context(), "notes", WatchedSourceWaitRequest{TimeoutSeconds: new(int64(5))}, checkpoint, func(context.Context, string) bool { return true })
		require.NoError(t, err)
		require.Equal(t, "unobserved", res.Outcome)
		require.Equal(t, 7, calls)
	})
}
