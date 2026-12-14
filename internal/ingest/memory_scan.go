package ingest

import (
	"context"
	"maps"
	"slices"
	"time"

	"go.kenn.io/docbank/internal/jobs"
	"go.kenn.io/docbank/internal/store"
)

// finishMemoryScan runs after rename proof and file processing. A quiet
// interval or a failed read leaves discovery withdrawn until a full pass.
// Only a full inventory can count toward confirming a majority loss.
func (w *Watcher) finishMemoryScan(ctx context.Context, root *watchRoot, inventory *watchInventory, expected []store.MemoryObservation, scannedAt time.Time) error {
	if err := w.verifyMemoryRoot(ctx, root); err != nil {
		return err
	}
	m := w.memory
	if !inventory.complete || m.readFailed || len(m.quiet) != 0 || len(w.admissions) != 0 {
		m.missing = nil
		return nil
	}
	scope := w.memoryScope()
	var missing []store.MemoryObservation
	for _, prior := range expected {
		if _, bound := inventory.bindings[prior.Path]; !bound {
			continue // successfully rebound
		}
		if _, protected := m.protected[prior.Path]; protected {
			continue // accepted by a point read during traversal
		}
		if _, present := inventory.files[prior.Path]; !present {
			missing = append(missing, prior)
		}
	}
	if len(missing) != 0 {
		scan := store.WatchPresenceScan{
			RegularFiles:  slices.Collect(maps.Keys(inventory.files)),
			ListedDirs:    slices.Collect(maps.Keys(inventory.listed)),
			ListedEntries: slices.Collect(maps.Keys(inventory.present)),
			Unsettled:     slices.Collect(maps.Keys(inventory.skipped)),
			Excluded:      func(ref string) bool { return !w.MemoryEligible(ref, true) },
		}
		// Confirm the same binding, not just a reused spelling. A failed
		// inventory breaks confirmation, but cannot restore continuity.
		var pending map[string]store.MemoryObservation
		if len(missing) > len(expected)/2 {
			for _, prior := range missing {
				if !prior.Equal(m.missing[prior.Path]) {
					pending = make(map[string]store.MemoryObservation, len(missing))
					break
				}
			}
		}
		w.reportWork(ctx)
		defer jobs.ReportBusy(ctx, false)
		err := w.mutate(ctx, func() error {
			if err := w.verifyMemoryRoot(ctx, root); err != nil {
				return err
			}
			for _, prior := range missing {
				if err := ctx.Err(); err != nil {
					return err
				}
				if !scope.Eligible(prior.Path) || !watchOldRefAbsent(root, prior.Path) {
					return ErrRetryLater
				}
				if pending != nil {
					pending[prior.Path] = prior
				}
			}
			if err := w.verifyMemoryRoot(ctx, root); err != nil {
				return err
			}
			if pending != nil {
				return nil
			}
			return w.ing.Store.ReconcileMemoryPresence(ctx, scope, scan, missing, w.now())
		})
		if err != nil {
			return err
		}
		if pending != nil {
			m.missing = pending
			for ref := range pending {
				m.gaps[ref] = struct{}{}
			}
			return nil
		}
		for _, prior := range missing {
			delete(m.gaps, prior.Path)
		}
	}
	m.missing = nil
	if err := ctx.Err(); err != nil {
		return err
	}
	w.ing.Store.PublishMemoryScan(scope.MemoryCollection, scannedAt)
	return nil
}
