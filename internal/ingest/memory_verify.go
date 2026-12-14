package ingest

import (
	"context"
	"go.kenn.io/docbank/internal/store"
)

// VerifyMemorySource checks the writer-visible path without capturing it. Use
// private traversal state so a concurrent scan cannot replace our mount proof.
func (w *Watcher) VerifyMemorySource(ctx context.Context, want store.MemoryObservation) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if w.MemorySuspended() || w.MemoryCollectionID() == "" || want.CollectionID != w.MemoryCollectionID() || want.VaultID != w.MemoryVaultID() || !w.MemoryEligible(want.Path, false) {
		return ErrMemoryInaccessible
	}
	reader := &Watcher{ing: w.ing, config: w.config, vaultRoot: w.vaultRoot, memoryProtected: w.memoryProtected, excludes: w.excludes, memory: newMemoryRunner()}
	root, err := reader.openRoot(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return ErrMemoryInaccessible
	}
	defer func() { _ = root.Close() }()
	state, err := reader.memoryObserve(ctx, root, want.Path)
	if err != nil {
		return err
	}
	if state.info.Size() != want.Size {
		return ErrMemoryDifferent
	}
	identity, err := memoryIdentity(state)
	if err != nil {
		return err
	}
	digest, err := reader.memoryDigest(ctx, root, want.Path, state)
	if err != nil {
		return err
	}
	if digest != want.SHA256 {
		return ErrMemoryDifferent
	}
	after, err := reader.memoryObserve(ctx, root, want.Path)
	if err != nil {
		return err
	}
	if !state.fingerprint.matches(after.fingerprint) || state.identity != after.identity {
		return ErrSourceChanged
	}
	if err := reader.checkpointRoot(ctx, root); err != nil {
		return err
	}
	if err := w.ing.Store.CheckMemoryIdentity(ctx, w.memoryScope(), want, identity); err != nil {
		return err
	}
	return ctx.Err()
}
