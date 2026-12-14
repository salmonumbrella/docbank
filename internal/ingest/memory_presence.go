package ingest

import (
	"strings"

	"go.kenn.io/docbank/internal/store"
)

func (w *Watcher) memoryScope() store.MemoryScope {
	collection, generation, _ := strings.Cut(w.config.Memory, ":")
	binding := store.MemoryCollection{CollectionID: collection, Generation: generation, VaultID: w.MemoryVaultID(), WatchName: w.config.Name}
	return store.MemoryScope{MemoryCollection: binding,
		Eligible: func(ref string) bool { return w.MemoryEligible(ref, false) },
	}
}

func (w *Watcher) invalidateMemory() {
	if w.MemoryCollectionID() != "" {
		w.ing.Store.SetMemoryHealth(w.memoryScope().MemoryCollection, false)
	}
}

// Point reads share the runner with inventory. A failed probe while the
// traversal is yielding must also prevent that traversal from publishing.
func (w *Watcher) memoryReadFailed() {
	w.invalidateMemory()
	w.memory.readFailed = true
}

func (m *memoryRunner) requestScan() {
	select {
	case m.reconcile <- struct{}{}:
	default:
	}
}

// A failed checkpoint withdraws discovery. If no quiet timer remains,
// arrange one coalesced inventory pass instead of waiting for the ticker.
func (w *Watcher) memoryPointFailed() {
	w.memoryReadFailed()
	if len(w.memory.quiet) == 0 {
		w.memory.requestScan()
	}
}
