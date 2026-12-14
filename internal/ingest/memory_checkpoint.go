package ingest

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"go.kenn.io/docbank/internal/canonical"
	"go.kenn.io/docbank/internal/jobs"
	"go.kenn.io/docbank/internal/store"
)

// Check spelling on the actual directory handle. On case-insensitive volumes
// Lstat alone can succeed for a different name. Never open sibling contents.
func (w *Watcher) memoryEntry(ctx context.Context, dir *os.Root, name string, leaf bool) error {
	f, err := dir.Open(".")
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		names, err := f.Readdirnames(128)
		if slices.Contains(names, name) {
			if !leaf {
				return nil
			}
			// Apply the preview policy before opening the file, including
			// single-file bind mounts and Windows reparse points.
			info, err := dir.Lstat(name)
			if err != nil {
				return err
			}
			if !info.Mode().IsRegular() {
				return ErrMemoryInaccessible
			}
			same, err := memoryLeafOnMount(ctx, f, name, info, w.sourceMount)
			if err != nil {
				return err
			}
			if !same {
				return ErrMemoryInaccessible
			}
			return nil
		}
		if errors.Is(err, io.EOF) {
			// The filesystem may resolve a different case or normalization.
			_, lookupErr := dir.Lstat(name)
			if lookupErr == nil {
				return ErrMemoryInaccessible
			}
			return lookupErr
		}
		if err != nil {
			return err
		}
	}
}

// Every reopen descends through pinned directories. A mount at an intermediate
// component is rejected even if the final leaf would be back on the root mount.
func (w *Watcher) openMemoryFile(ctx context.Context, root *watchRoot, ref string) (*os.File, error) {
	if w.memory.beforeOpen != nil {
		w.memory.beforeOpen(ref)
	}
	f, err := w.openMemoryHandle(ctx, root, ref)
	if err == nil {
		return f, nil
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if errors.Is(err, fs.ErrNotExist) {
		if verifyErr := w.checkpointRoot(ctx, root); verifyErr != nil {
			return nil, verifyErr
		}
		return nil, ErrMemoryMissing
	}
	if errors.Is(err, fs.ErrPermission) || errors.Is(err, ErrSourceChanged) {
		return nil, ErrMemoryInaccessible
	}
	return nil, err
}

func (w *Watcher) checkpointRoot(ctx context.Context, root *watchRoot) error {
	err := w.verifyMemoryRoot(ctx, root)
	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case errors.Is(err, fs.ErrNotExist), errors.Is(err, fs.ErrPermission), errors.Is(err, ErrSourceChanged), errors.Is(err, store.ErrMemoryBinding), errors.Is(err, store.ErrAuditMutationUnsupported):
		return ErrMemoryInaccessible
	default:
		return err
	}
}

func (w *Watcher) openMemoryHandle(ctx context.Context, root *watchRoot, ref string) (*os.File, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !w.MemoryEligible(ref, false) || root.verify() != nil {
		return nil, ErrMemoryInaccessible
	}
	dir := root.root
	defer func() {
		if dir != root.root {
			_ = dir.Close()
		}
	}()
	for {
		name, rest, more := strings.Cut(ref, "/")
		if err := w.memoryEntry(ctx, dir, name, !more); err != nil {
			return nil, err
		}
		if !more {
			break
		}
		child, err := openWatchDirectory(dir, name)
		if err != nil {
			return nil, err
		}
		if dir != root.root {
			_ = dir.Close()
		}
		dir = child
		mount, err := watchMountForRoot(child)
		if err != nil || !w.sourceMount.same(mount) {
			return nil, ErrMemoryInaccessible
		}
		info, err := child.Stat(".")
		if err != nil || matchesWatchDirectory(info, w.vaultDirs) {
			return nil, ErrMemoryInaccessible
		}
		ref = rest
	}
	f, err := openWatchFile(dir, ref)
	if err != nil {
		return nil, err
	}
	mount, err := watchMountForFile(f)
	if err != nil || !w.sourceMount.same(mount) || root.verify() != nil {
		_ = f.Close()
		return nil, ErrMemoryInaccessible
	}
	return f, nil
}

func (w *Watcher) memoryObserve(ctx context.Context, root *watchRoot, ref string) (watchFileState, error) {
	f, err := w.openMemoryFile(ctx, root, ref)
	if err != nil {
		return watchFileState{}, err
	}
	return observeWatchHandle(f, true)
}

func memoryIdentity(state watchFileState) (string, error) {
	id := state.identity
	if !matchableWatchIdentity(id) {
		return "", ErrMemoryInaccessible
	}
	// A Linux mount ID is ephemeral. Persist the filesystem identifier,
	// native file number and birth stamp, and check mount crossings live.
	device, err := memoryRootDevice(state.info, state.mount)
	if err != nil {
		return "", err
	}
	return memoryPolicyDigest("file/v1", device, id.object.file, id.birth.seconds, id.birth.nanoseconds)
}

func (w *Watcher) memoryCapture(state watchFileState, checkpoint bool) (store.MemoryCapture, error) {
	identity, err := memoryIdentity(state)
	if err != nil {
		return store.MemoryCapture{}, err
	}
	collection, generation, _ := strings.Cut(w.config.Memory, ":")
	return store.MemoryCapture{CollectionID: collection, Generation: generation, IdentityDigest: identity, ObservedAt: w.now().UTC(), Checkpoint: checkpoint}, nil
}

func (w *Watcher) checkpointOne(ctx context.Context, root *watchRoot, ref, expected string) (_ store.MemoryObservation, retErr error) {
	var zero store.MemoryObservation
	if err := ctx.Err(); err != nil {
		return zero, err
	}
	if !canonical.IsSHA256Hex(expected) || w.MemoryCollectionID() == "" || !w.MemoryEligible(ref, false) {
		return zero, ErrMemoryInaccessible
	}
	defer func() {
		if retErr != nil {
			w.memoryPointFailed()
		}
	}()
	if err := w.checkpointRoot(ctx, root); err != nil {
		return zero, err
	}
	state, err := w.memoryObserve(ctx, root, ref)
	if err != nil {
		return zero, err
	}
	// A full scan, not a point request, can prove a unique move.
	if prior := w.observations[ref]; prior.accepted == nil && matchableWatchIdentity(state.identity) {
		for old, other := range w.observations {
			if old != ref && other.accepted != nil && other.accepted.identity == state.identity && os.SameFile(other.accepted.info, state.info) && watchOldRefAbsent(root, old) {
				w.memory.rememberProbe(ref, state.fingerprint)
				return zero, ErrMemoryUnobserved
			}
		}
	}
	// Verify bytes before taking a mutation lease. A writer waiting for a
	// different digest must neither publish a blob nor postpone quiet capture.
	digest, err := w.memoryDigest(ctx, root, ref, state)
	if err == nil && digest != expected {
		var current watchFileState
		current, err = w.memoryObserve(ctx, root, ref)
		if err == nil && !state.fingerprint.matches(current.fingerprint) {
			err = ErrSourceChanged
		}
		if err == nil {
			err = w.checkpointRoot(ctx, root)
		}
		if err == nil {
			retired, readErr := w.ing.Store.MemorySourceRetired(ctx, w.config.Name, ref)
			if readErr != nil {
				return zero, readErr
			}
			if retired {
				return zero, ErrMemoryRetired
			}
			w.noteMemoryMismatch(ref, state, digest)
			return zero, &MemoryMismatchError{SHA256: digest, Size: state.info.Size()}
		}
	}
	var obs store.MemoryObservation
	if err == nil {
		obs, err = w.captureMemory(ctx, root, ref, state, expected, true)
	}
	if err != nil {
		if ctx.Err() != nil {
			return zero, ctx.Err()
		}
		switch {
		case errors.Is(err, ErrMemoryMissing):
			return zero, ErrMemoryMissing
		case errors.Is(err, ErrMemoryInaccessible), errors.Is(err, fs.ErrPermission), errors.Is(err, store.ErrMemoryBinding):
			return zero, ErrMemoryInaccessible
		case errors.Is(err, store.ErrMemoryRetired):
			return zero, ErrMemoryRetired
		case errors.Is(err, store.ErrMemoryTrashed), errors.Is(err, store.ErrMemoryDiverged), errors.Is(err, store.ErrMemoryUnavailable):
			return zero, ErrMemoryUnavailable
		case errors.Is(err, ErrSourceChanged):
			return zero, ErrMemoryDifferent
		}
		return zero, err
	}
	return obs, nil
}

// captureMemory publishes through the ordinary watched-file admission and
// blob gates. Both automatic and writer-approved reads compare a digest:
// for automatic capture the reference is the start of the quiet interval.
func (w *Watcher) captureMemory(ctx context.Context, root *watchRoot, ref string, state watchFileState, expected string, checkpoint bool) (store.MemoryObservation, error) {
	var result WatchResult
	var receipt store.MemoryObservation
	w.reportWork(ctx)
	defer jobs.ReportBusy(ctx, false)
	err := w.mutate(ctx, func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := w.checkpointRoot(ctx, root); err != nil {
			return err
		}
		return w.ing.Blobs.WithMutation(ctx, func() (retErr error) {
			retired, err := w.ing.Store.MemorySourceRetired(ctx, w.config.Name, ref)
			if err != nil {
				return err
			}
			if retired {
				return ErrMemoryRetired
			}
			if _, err := w.ing.admitWatchedSource(ctx, w.config.Name, w.config.Destination, ref, w.config.Tags); err != nil {
				return err
			}
			// readLocalFileWith reopens the path after publishing the blob.
			// Carry native birth and mount proof across both descriptor checks,
			// even if size, mtime and the file number were all reused.
			open := func() (*os.File, error) {
				f, err := w.openMemoryFile(ctx, root, ref)
				if err != nil {
					return nil, err
				}
				info, err := f.Stat()
				if err == nil {
					var id watchFileIdentity
					_, id, err = watchMetadataForFile(f, info)
					if err == nil && (id != state.identity || !os.SameFile(info, state.info)) {
						err = ErrSourceChanged
					}
				}
				if err != nil {
					_ = f.Close()
					return nil, err
				}
				return f, nil
			}
			content, err := w.ing.readLocalFileWith(ctx, open, ref, nil, &state.fingerprint)
			if err != nil {
				return err
			}
			defer func() { retErr = mutationCleanupResult(retErr, w.ing.cleanupLoose(ctx, content.hash)) }()
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := w.checkpointRoot(ctx, root); err != nil {
				return err
			}
			if content.hash != expected {
				return &MemoryMismatchError{SHA256: content.hash, Size: content.size}
			}
			capture, err := w.memoryCapture(state, checkpoint)
			if err != nil {
				return err
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			_, capture.Discontinuous = w.memory.gaps[ref]
			result, receipt, err = w.recordMemory(ctx, ref, content, capture)
			return err
		})
	})
	if err != nil {
		if mismatch, ok := errors.AsType[*MemoryMismatchError](err); ok {
			if checkpoint {
				w.noteMemoryMismatch(ref, state, mismatch.SHA256)
			} else {
				w.deferMemory(ref, state, mismatch.SHA256, w.now())
			}
		}
		return store.MemoryObservation{}, err
	}
	delete(w.memory.missing, ref)
	delete(w.memory.gaps, ref)
	delete(w.memory.mismatch, ref)
	_, pending := w.memory.quiet[ref]
	delete(w.memory.quiet, ref)
	if len(w.memory.quiet) == 0 {
		w.memory.next = time.Time{}
		if pending && checkpoint {
			// The last settling file just lost its timer. Queue the same
			// inventory retry as timer expiry, outside the point read.
			w.memory.requestScan()
		}
	}
	w.finishWatchImport(ctx, ref, state, watchObservation{fingerprint: state.fingerprint, stableSince: receipt.ObservedAt, digest: receipt.SHA256}, result)
	w.observations[ref].accepted.lineageID = receipt.LineageID
	return receipt, nil
}

func (w *Watcher) noteMemoryMismatch(ref string, state watchFileState, digest string) {
	delete(w.memory.missing, ref)
	w.memory.rememberProbe(ref, state.fingerprint)
	prior := w.observations[ref]
	_, pending := w.memory.quiet[ref]
	if !prior.settlingInterrupted && (pending || prior.processed) && prior.digest == digest && prior.fingerprint.matches(state.fingerprint) {
		return
	}
	w.deferMemory(ref, state, digest, w.now())
}

func (w *Watcher) recordMemory(ctx context.Context, ref string, c localFileContent, capture store.MemoryCapture) (WatchResult, store.MemoryObservation, error) {
	s := w.ing.Store
	n, _, changed, obs, err := s.SyncMemoryContent(ctx, w.config.Name, ref, c.hash, c.size, c.mimeType, capture, c.physical)
	if err == nil {
		outcome := WatchSkipped
		if changed {
			outcome = WatchUpdated
		}
		return WatchResult{Node: n, Outcome: outcome}, obs, nil
	}
	if !errors.Is(err, store.ErrNotFound) {
		return WatchResult{}, store.MemoryObservation{}, err
	}
	recorded, err := s.HasWatchSource(ctx, w.config.Name, ref)
	if err != nil {
		return WatchResult{}, store.MemoryObservation{}, err
	}
	if recorded {
		return WatchResult{}, store.MemoryObservation{}, ErrMemoryUnavailable
	}
	parent, err := s.MkdirAll(ctx, path.Join(w.config.Destination, path.Dir(ref)))
	if err != nil {
		return WatchResult{}, store.MemoryObservation{}, err
	}
	run, err := s.BeginIngest(ctx, "watch", w.config.Name)
	if err != nil {
		return WatchResult{}, store.MemoryObservation{}, err
	}
	ingest := func(parentID int64) (store.Node, store.MemoryObservation, error) {
		return s.IngestMemoryFileExactTagged(ctx, run, parentID, path.Base(ref), c.hash, c.size, c.mimeType, ref, c.mtime, w.config.Tags, capture, c.physical)
	}
	n, obs, err = ingest(parent.ID)
	if errors.Is(err, store.ErrExists) {
		// The old archive leaf still belongs to its document after a
		// retirement or rename. Never deduplicate by bytes or overwrite it.
		reuse, mkErr := s.MkdirAll(ctx, path.Join(w.config.Destination, ".memory-reuse"))
		if mkErr != nil {
			return WatchResult{}, store.MemoryObservation{}, mkErr
		}
		id, idErr := uuid.NewRandom()
		if idErr != nil {
			return WatchResult{}, store.MemoryObservation{}, fmt.Errorf("choosing a Memory archive destination: %w", idErr)
		}
		dir, mkErr := s.Mkdir(ctx, reuse.ID, id.String())
		if mkErr != nil {
			return WatchResult{}, store.MemoryObservation{}, mkErr
		}
		n, obs, err = ingest(dir.ID)
	}
	return WatchResult{Node: n, Outcome: WatchAdded}, obs, err
}
