package ingest

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"strings"

	"go.kenn.io/docbank/internal/store"
)

// VerifyMemoryAbsence proves absence of the final entry only. A missing
// parent, an inaccessible folder or a dangling symlink is inconclusive.
// This metadata check must never open a leaf or trigger a capture.
func (w *Watcher) VerifyMemoryAbsence(ctx context.Context, ref string) error {
	return w.verifyMemoryEntry(ctx, ref, nil)
}

// VerifyMemoryEntry checks the metadata of a previously authorized entry.
// Only VerifyMemorySource can prove the identity and digest of its bytes.
func (w *Watcher) VerifyMemoryEntry(ctx context.Context, ref string, size int64) error {
	return w.verifyMemoryEntry(ctx, ref, &size)
}

func (w *Watcher) verifyMemoryEntry(ctx context.Context, ref string, size *int64) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if w.MemorySuspended() || w.MemoryCollectionID() == "" || !w.MemoryEligible(ref, false) {
		return ErrMemoryInaccessible
	}
	reader := w.memoryVerifier()
	root, err := reader.openRoot(ctx)
	if err != nil {
		return errors.Join(ctx.Err(), ErrMemoryInaccessible)
	}
	defer func() { _ = root.Close() }()
	if !reader.memoryEntryMatches(ctx, root.root, ref, size) || w.MemorySuspended() {
		return errors.Join(ctx.Err(), ErrMemoryInaccessible)
	}
	return reader.checkpointRoot(ctx, root)
}

func (w *Watcher) memoryEntryMatches(ctx context.Context, dir *os.Root, ref string, size *int64) bool {
	if ctx.Err() != nil {
		return false
	}
	name, rest, more := strings.Cut(ref, "/")
	if !more && size == nil {
		_, err := dir.Lstat(name)
		return errors.Is(err, fs.ErrNotExist)
	}
	if memoryEntry(ctx, dir, name) != nil {
		return false
	}
	if !more {
		info, err := dir.Lstat(name)
		return err == nil && info.Mode().IsRegular() && info.Size() == *size
	}
	child, err := openWatchDirectory(dir, name)
	if err != nil {
		return false
	}
	defer func() { _ = child.Close() }()
	mount, err := watchMountForRoot(child)
	if err != nil || !w.sourceMount.same(mount) {
		return false
	}
	info, err := child.Stat(".")
	if err != nil || matchesWatchDirectory(info, w.vaultDirs) || !w.memoryEntryMatches(ctx, child, rest, size) {
		return false
	}
	after, err := dir.Lstat(name)
	return err == nil && after.IsDir() && os.SameFile(info, after)
}

func (w *Watcher) memoryVerifier() *Watcher {
	return &Watcher{ing: w.ing, config: w.config, vaultRoot: w.vaultRoot, memoryProtected: w.memoryProtected, excludes: w.excludes, memory: newMemoryRunner()}
}

// VerifyMemorySource checks the writer-visible path without capturing it. Use
// private traversal state so a concurrent scan cannot replace our mount proof.
func (w *Watcher) VerifyMemorySource(ctx context.Context, want store.MemoryObservation) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if w.MemorySuspended() || w.MemoryCollectionID() == "" || want.CollectionID != w.MemoryCollectionID() || want.VaultID != w.MemoryVaultID() || !w.MemoryEligible(want.Path, false) {
		return ErrMemoryInaccessible
	}
	reader := w.memoryVerifier()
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
