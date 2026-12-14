package ingest

import (
	"context"
	"errors"
	"sync"
	"time"

	"go.kenn.io/docbank/internal/canonical"
	"go.kenn.io/docbank/internal/store"
)

var (
	ErrMemoryDifferent    = errors.New("memory source changed")
	ErrMemoryMissing      = errors.New("memory source missing")
	ErrMemoryInaccessible = errors.New("memory source inaccessible")
	ErrMemoryUnobserved   = errors.New("memory watch starting")
	ErrMemoryRetired      = errors.New("memory source retired")
	ErrMemoryStopped      = errors.New("memory runner stopped")
	ErrMemoryUnavailable  = errors.New("memory capture unavailable")
)

// MemoryMismatchError is returned only after verifying a stable, authorized read.
// An identity change without stable bytes returns ErrMemoryDifferent alone.
type MemoryMismatchError struct {
	SHA256 string
	Size   int64
}

func (*MemoryMismatchError) Error() string { return ErrMemoryDifferent.Error() }
func (*MemoryMismatchError) Unwrap() error { return ErrMemoryDifferent }

type memoryRequest struct {
	ctx           context.Context
	ref, expected string
	done          <-chan struct{}
	reply         chan memoryReply
}
type memoryReply struct {
	observation store.MemoryObservation
	changed     bool
	err         error
}

type memoryRunner struct {
	mu        sync.Mutex // protects mode and lifetime; only the watcher handles requests
	mode      string
	done      chan struct{}
	requests  chan memoryRequest
	reconcile chan struct{}

	// Everything below belongs to the same goroutine as w.observations.
	beforeOpen func(string)
	missing    map[string]store.MemoryObservation
	gaps       map[string]struct{}
	readFailed bool
	protected  map[string]struct{}
	entries    int
	yieldEvery int
	rotation   int
	rehash     map[string]struct{}
	quiet      map[string]time.Time
	next       time.Time
	mismatch   map[string]watchFingerprint
}

func newMemoryRunner() *memoryRunner {
	return &memoryRunner{
		yieldEvery: 64,
		requests:   make(chan memoryRequest, 8),
		reconcile:  make(chan struct{}, 1),
		quiet:      make(map[string]time.Time),
		gaps:       make(map[string]struct{}),
		mismatch:   make(map[string]watchFingerprint),
	}
}

func (w *Watcher) CaptureMode() string {
	if w.config.Memory == "" {
		return ""
	}
	if w.config.Memory == "preview" {
		return "preview"
	}
	m := w.memory
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.mode == "" {
		return "starting"
	}
	return m.mode
}

func (m *memoryRunner) setMode(mode string) {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.mode = mode
	m.mu.Unlock()
}

func (m *memoryRunner) start() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.done = make(chan struct{})
	m.mode = "starting"
}

func (m *memoryRunner) stop() {
	m.mu.Lock()
	defer m.mu.Unlock()
	close(m.done)
	if m.mode != "suspended" {
		m.mode = "stopped"
	}
}

// Checkpoint runs on the enrolled watcher, serially with ordinary capture.
// Queueing and waiting for a reply both respect the caller's deadline.
func (w *Watcher) Checkpoint(ctx context.Context, ref, expected string) (store.MemoryObservation, error) {
	if !canonical.IsSHA256Hex(expected) {
		return store.MemoryObservation{}, ErrMemoryInaccessible
	}
	r := w.memoryRequest(ctx, ref, expected)
	return r.observation, r.err
}

// MemoryCheckpointChanged is only a polling hint. A matching fingerprint
// never acknowledges bytes; the caller must periodically rehash as well.
func (w *Watcher) MemoryCheckpointChanged(ctx context.Context, ref string) bool {
	r := w.memoryRequest(ctx, ref, "")
	return r.changed || (r.err != nil && !errors.Is(r.err, ErrMemoryUnobserved))
}

func (w *Watcher) memoryRequest(ctx context.Context, ref, expected string) memoryReply {
	if err := ctx.Err(); err != nil {
		return memoryReply{err: err}
	}
	if w.MemoryCollectionID() == "" || !w.MemoryEligible(ref, false) {
		return memoryReply{err: ErrMemoryInaccessible}
	}
	m := w.memory
	m.mu.Lock()
	done, mode := m.done, m.mode
	m.mu.Unlock()
	if mode == "suspended" {
		return memoryReply{err: ErrMemoryInaccessible}
	}
	if mode == "stopped" {
		return memoryReply{err: ErrMemoryStopped}
	}
	if done == nil {
		return memoryReply{err: ErrMemoryUnobserved}
	}
	req := memoryRequest{ctx: ctx, ref: ref, expected: expected, done: done, reply: make(chan memoryReply, 1)}
	select {
	case <-done:
		return memoryReply{err: ErrMemoryStopped}
	case <-ctx.Done():
		return memoryReply{err: ctx.Err()}
	case m.requests <- req:
	}
	select {
	case <-done:
		return memoryReply{err: ErrMemoryStopped}
	case <-ctx.Done():
		return memoryReply{err: ctx.Err()}
	case result := <-req.reply:
		if err := ctx.Err(); err != nil {
			return memoryReply{err: err}
		}
		return result
	}
}

func (w *Watcher) serveMemory(ctx context.Context, root *watchRoot, req memoryRequest) {
	select {
	case <-req.done:
		return
	case <-req.ctx.Done():
		return
	default:
	}
	// Keep the runner's job reporting context and stop on either cancellation.
	var work context.Context
	var cancel context.CancelFunc
	if deadline, ok := req.ctx.Deadline(); ok {
		work, cancel = context.WithDeadline(ctx, deadline)
	} else {
		work, cancel = context.WithCancel(ctx)
	}
	defer cancel()
	stop := context.AfterFunc(req.ctx, cancel)
	defer stop()
	m := w.memory
	if req.expected == "" {
		prior, known := m.mismatch[req.ref]
		changed := true
		if known {
			current, err := w.memoryObserve(work, root, req.ref)
			// A poll that confirms the same absence adds no new evidence.
			// Withdrawing a fresh inventory here would block unrelated
			// readers for the entire wait on a future file.
			if err != nil && (prior.info != nil || !errors.Is(err, ErrMemoryMissing)) {
				w.memoryPointFailed()
			}
			if prior.info == nil {
				changed = !errors.Is(err, ErrMemoryMissing)
			} else {
				changed = err != nil || !prior.matches(current.fingerprint)
			}
		}
		req.reply <- memoryReply{changed: changed}
		return
	}
	obs, err := w.checkpointOne(work, root, req.ref, req.expected)
	if errors.Is(err, ErrMemoryMissing) {
		m.rememberProbe(req.ref, watchFingerprint{})
	}
	if m.protected != nil && (err == nil || errors.Is(err, ErrMemoryDifferent)) {
		m.protected[req.ref] = struct{}{}
	}
	req.reply <- memoryReply{observation: obs, err: err}
	if errors.Is(err, ErrMemoryUnobserved) {
		// Only a complete inventory can settle an apparent rename. Coalesce
		// these like filesystem hints, never enter a scan recursively.
		m.requestScan()
	}
}

// A zero fingerprint denotes verified absence. Bound arbitrary missing
// names independently of the inventory. Eviction only forces a fresh read.
func (m *memoryRunner) rememberProbe(ref string, fp watchFingerprint) {
	if len(m.mismatch) >= 1024 {
		clear(m.mismatch)
	}
	m.mismatch[ref] = fp
}

// yieldMemory services at most one queued point request between scan units.
// Never call this from within a mutation gate or while publishing a blob.
func (w *Watcher) yieldMemory(ctx context.Context, root *watchRoot) {
	select {
	case req := <-w.memory.requests:
		w.serveMemory(ctx, root, req)
	default:
	}
}
