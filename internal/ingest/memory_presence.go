package ingest

import (
	"context"
	"strings"

	"go.kenn.io/docbank/internal/jobs"
	"go.kenn.io/docbank/internal/store"
)

// A traversal can see an empty mount just before it disappears. Recheck
// enrollment after the walk and inside the mutation gate. For a majority
// loss, confirm each missing path on another healthy pass.
func (w *Watcher) reconcileMemoryAbsence(ctx context.Context, root *watchRoot, scan store.WatchPresenceScan) error {
	if err := w.verifyMemoryRoot(ctx, root); err != nil {
		return err
	}
	scan.Excluded = func(ref string) bool { return !w.MemoryEligible(ref, true) }
	live, gone, err := w.ing.Store.MemoryPresenceCandidates(ctx, w.config.Name, scan)
	if err != nil {
		return err
	}
	previous := w.memory.missing
	w.memory.missing = nil
	if len(gone) == 0 {
		return nil
	}
	if len(gone) > live/2 {
		w.memory.missing = make(map[string]struct{}, len(gone))
		confirmed := 0
		for _, ref := range gone {
			if _, ok := previous[ref]; !ok {
				scan.Unsettled = append(scan.Unsettled, ref)
				w.memory.missing[ref] = struct{}{}
			} else {
				confirmed++
			}
		}
		if confirmed == 0 {
			return nil
		}
	}
	w.reportWork(ctx)
	defer jobs.ReportBusy(ctx, false)
	return w.mutate(ctx, func() error {
		if err := w.verifyMemoryRoot(ctx, root); err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		collection, generation, _ := strings.Cut(w.config.Memory, ":")
		return w.ing.Store.ReconcileMemoryPresence(ctx, w.config.Name, collection, generation, scan, w.now())
	})
}
