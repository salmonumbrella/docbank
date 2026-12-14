package ingest

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"math"
	"time"

	"go.kenn.io/docbank/internal/store"
)

// A quiet interval starts with observed bytes, never with a filesystem mtime.
// Only the second matching read is eligible for publication.
func (w *Watcher) memoryDigest(ctx context.Context, root *watchRoot, ref string, state watchFileState) (string, error) {
	f, err := w.openMemoryFile(ctx, root, ref)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return "", err
	}
	if !state.fingerprint.matches(fingerprintOpenFile(f, info, true)) || info.Size() == math.MaxInt64 {
		return "", ErrSourceChanged
	}
	h := sha256.New()
	n, err := io.Copy(h, progressReader{ctx: ctx, Reader: io.LimitReader(f, info.Size()+1)})
	if err != nil {
		return "", err
	}
	after, err := f.Stat()
	if err != nil {
		return "", err
	}
	if n != info.Size() || !state.fingerprint.matches(fingerprintOpenFile(f, after, true)) {
		return "", ErrSourceChanged
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func (w *Watcher) deferMemory(ref string, state watchFileState, digest string, at time.Time) {
	prior := w.observations[ref]
	w.observations[ref] = watchObservation{accepted: prior.accepted, fingerprint: state.fingerprint, digest: digest, stableSince: at}
	w.scheduleMemory(ref, at)
}

func (w *Watcher) scheduleMemory(ref string, at time.Time) {
	due := at.Add(max(5*time.Second, w.config.MinimumAge.Std()))
	w.memory.quiet[ref] = due
	if w.memory.next.IsZero() || due.Before(w.memory.next) {
		w.memory.next = due
	}
}

// Sample a bounded rotation even on volumes with native change times.
// Coarse timestamps can hide an otherwise identical rewrite.
func (m *memoryRunner) rotateRehash(order []string) {
	n := min(len(order), 64)
	if n == 0 {
		return
	}
	m.rehash = make(map[string]struct{}, n)
	for i := range n {
		m.rehash[order[(m.rotation+i)%len(order)]] = struct{}{}
	}
	m.rotation = (m.rotation + n) % len(order)
}

func (w *Watcher) processMemory(ctx context.Context, root *watchRoot, ref string, state watchFileState, hints watchScanHints) error {
	prior, exists := w.observations[ref]
	changed := !exists || prior.settlingInterrupted || !prior.fingerprint.matches(state.fingerprint) ||
		(prior.processed && prior.accepted != nil && prior.accepted.identity != state.identity)
	dirty := hints.matches(ref)
	if dirty || changed {
		delete(w.memory.mismatch, ref)
	}
	_, sample := w.memory.rehash[ref]
	if !changed && !dirty && prior.processed && !sample && (!hints.Reconcile || state.fingerprint.change != 0) {
		return nil
	}
	due, pending := w.memory.quiet[ref]
	if changed || dirty || prior.digest == "" || prior.processed || !pending {
		digest, err := w.memoryDigest(ctx, root, ref, state)
		if err != nil {
			if errors.Is(err, ErrMemoryMissing) || errors.Is(err, ErrMemoryInaccessible) || errors.Is(err, ErrSourceChanged) || transientWatchObservationError(err) {
				w.memoryReadFailed()
				w.deferMemory(ref, state, "", w.now())
				return nil
			}
			return err
		}
		// A delayed hint still requires a digest. An identical accepted
		// file needs no second quiet period. Preserve retries for rejected
		// bindings and for paths whose identity became uncertain.
		_, gap := w.memory.gaps[ref]
		if !changed && prior.processed && digest == prior.digest && (!dirty || prior.accepted != nil && !gap) {
			return nil
		}
		w.deferMemory(ref, state, digest, w.now())
		return nil
	}
	if w.now().Before(due) {
		return nil
	}
	delete(w.memory.quiet, ref)
	_, err := w.captureMemory(ctx, root, ref, state, prior.digest, false)
	switch {
	case err == nil, errors.Is(err, ErrMemoryDifferent):
		return nil
	case errors.Is(err, ErrMemoryMissing), errors.Is(err, ErrMemoryInaccessible), onlyUnavailableTags(err),
		errors.Is(err, ErrSourceChanged), errors.Is(err, ErrRetryLater), transientWatchObservationError(err):
		w.memoryReadFailed()
		w.deferMemory(ref, state, "", w.now())
		return nil
	case errors.Is(err, store.ErrMemoryRetired), errors.Is(err, store.ErrMemoryDiverged), errors.Is(err, store.ErrMemoryTrashed),
		errors.Is(err, ErrMemoryUnavailable), errors.Is(err, store.ErrMemoryUnavailable), errors.Is(err, ErrMemoryRetired):
		// This file settled, but the archive rejected it. Do not start a
		// new quiet interval on every full scan or use it as move proof.
		// Current reads independently exclude the stale archive binding.
		prior.processed = true
		prior.accepted = nil
		w.observations[ref] = prior
		w.logger.Warn("Memory automatic capture unavailable", "watch", w.config.Name, "source", ref)
		return nil
	default:
		return err
	}
}

// retryMemory handles only matured paths. The map coalesces repeated hints;
// no timer or goroutine is retained per path.
func (w *Watcher) retryMemory(ctx context.Context, root *watchRoot) error {
	m := w.memory
	m.next = time.Time{}
	now := w.now()
	for ref, due := range m.quiet {
		if err := ctx.Err(); err != nil {
			return err
		}
		if due.After(now) {
			if m.next.IsZero() || due.Before(m.next) {
				m.next = due
			}
			continue
		}
		w.yieldMemory(ctx, root)
		if !m.quiet[ref].Equal(due) {
			continue
		}
		state, err := w.memoryObserve(ctx, root, ref)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			w.memoryReadFailed()
			w.interruptSettling(ref)
			if errors.Is(err, ErrMemoryMissing) {
				delete(m.quiet, ref)
			} else {
				w.scheduleMemory(ref, w.now())
			}
			continue
		}
		if err := w.processMemory(ctx, root, ref, state, watchScanHints{}); err != nil {
			return err
		}
	}
	return nil
}
