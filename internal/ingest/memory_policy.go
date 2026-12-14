package ingest

import (
	"context"
	"crypto/sha256"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/google/uuid"

	"go.kenn.io/docbank/internal/config"
	"go.kenn.io/docbank/internal/store"
)

// CheckWatchReservation prevents ordinary watches from inheriting a disabled
// or restored collection's source namespace. Settings and startup share this check.
func CheckWatchReservation(ctx context.Context, s *store.Store, watch config.WatchConfig) error {
	if watch.Memory != "" {
		return nil
	}
	_, _, err := s.MemoryCollectionByWatch(ctx, watch.Name)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return nil
	case err != nil:
		return err
	default:
		return fmt.Errorf("watch %q is reserved for Memory: %w", watch.Name, store.ErrMemoryBinding)
	}
}

// MemorySuspended identifies a failed enrollment retained for local preview.
func (w *Watcher) MemorySuspended() bool { return w.CaptureMode() == "suspended" }

// MemoryCollectionID is empty for ordinary watches and preview handles.
func (w *Watcher) MemoryCollectionID() string {
	id, _, ok := strings.Cut(w.config.Memory, ":")
	if !ok {
		return ""
	}
	return id
}

// MemoryVaultID identifies the original catalog that owns this handle.
func (w *Watcher) MemoryVaultID() string { return w.ing.Store.VaultID() }

// MemoryEligible performs only lexical checks. A positive result still
// requires an exact directory entry under a pinned root, on the same mount.
func (w *Watcher) MemoryEligible(ref string, dir bool) bool {
	if w.config.Memory == "" || !fs.ValidPath(ref) || ref == "." || strings.ContainsAny(ref, "\\:\x00") ||
		!filepath.IsLocal(filepath.FromSlash(ref)) || !dir && !strings.EqualFold(path.Ext(ref), ".md") {
		return false
	}
	prefix := ""
	for part := range strings.SplitSeq(ref, "/") {
		lower := strings.ToLower(part)
		if part[0] == '.' || part[0] == '~' || part[0] == '#' || strings.HasSuffix(part, "~") || strings.HasSuffix(part, "#") ||
			strings.HasSuffix(lower, ".tmp.md") || strings.HasSuffix(lower, ".bak.md") {
			return false
		}
		if prefix != "" {
			prefix += "/"
		}
		prefix += part
		if w.excludes.matchRelative(filepath.FromSlash(prefix)) {
			return false
		}
	}
	return true
}

func (w *Watcher) checkMemoryAudit(ctx context.Context) error {
	status, err := w.ing.Store.AuditStatus(ctx, nil)
	if err != nil {
		return err
	}
	for _, scope := range status.Scopes {
		a, b := path.Clean(scope.TargetPath), path.Clean(w.config.Destination)
		if strings.HasPrefix(a+"/", b+"/") || strings.HasPrefix(b+"/", a+"/") || a == "/" || b == "/" {
			return store.ErrAuditMutationUnsupported
		}
	}
	return nil
}

// Reopening the path checks the live mount against the pinned directory.
// Linux mount IDs are transient and must never enter the enrollment digest.
func memoryWitness(ctx context.Context, root *watchRoot) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if err := checkMemoryPath(ctx, root.path); err != nil {
		return "", err
	}
	pinned, err := root.root.Open(".")
	if err != nil {
		return "", err
	}
	defer func() { _ = pinned.Close() }()
	mount, identity, err := watchMetadataForFile(pinned, root.identity)
	if err != nil {
		return "", err
	}
	if !matchableWatchIdentity(identity) {
		return "", errors.New("cannot verify directory identity and birth time for Memory")
	}
	reopened, err := os.OpenRoot(root.path)
	if err != nil {
		return "", err
	}
	defer func() { _ = reopened.Close() }()
	current, err := reopened.Open(".")
	if err != nil {
		return "", err
	}
	defer func() { _ = current.Close() }()
	info, err := current.Stat()
	if err != nil {
		return "", err
	}
	currentMount, currentID, err := watchMetadataForFile(current, info)
	if err != nil {
		return "", err
	}
	if !mount.same(currentMount) || identity != currentID || !os.SameFile(root.identity, info) {
		return "", ErrSourceChanged
	}
	device, err := memoryRootDevice(root.identity, mount)
	if err != nil {
		return "", err
	}
	return memoryRootDigest(device, identity)
}

func memoryRootDigest(device uint64, identity watchFileIdentity) (string, error) {
	return memoryPolicyDigest("root/v1", device, identity.object.file, identity.birth.seconds, identity.birth.nanoseconds)
}

func memoryPolicyDigest(values ...any) (string, error) {
	data, err := json.Marshal(values, json.Deterministic(true))
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", sha256.Sum256(data)), nil
}

// The base fingerprint excludes the activation and the literal exclusion set. The
// latter may only grow via a generation-checked policy change.
func (w *Watcher) memoryPolicy(ctx context.Context, root *watchRoot) (store.MemoryPolicy, error) {
	if root.path != w.config.Source {
		return store.MemoryPolicy{}, ErrSourceChanged
	}
	witness, err := memoryWitness(ctx, root)
	if err != nil {
		return store.MemoryPolicy{}, err
	}
	cfg := w.config
	patterns := cfg.EffectiveExcludePatterns()
	literals := slices.Clone(cfg.Exclude)
	slices.Sort(patterns)
	patterns = slices.Compact(patterns)
	slices.Sort(literals)
	literals = slices.Compact(literals)
	for _, literal := range literals {
		if !fs.ValidPath(literal) || literal == "." || strings.ContainsAny(literal, "\\:\x00") {
			return store.MemoryPolicy{}, errors.New("exclusions for Memory must be canonical relative paths")
		}
	}
	cfg.Memory, cfg.Exclude, cfg.ExcludePatterns, cfg.DefaultExcludes = "", nil, nil, nil
	base, err := memoryPolicyDigest("memory/v1", cfg, patterns)
	if err != nil {
		return store.MemoryPolicy{}, err
	}
	return store.MemoryPolicy{BaseFingerprint: base, RootWitness: witness, Exclude: literals, ExcludePatterns: patterns}, nil
}

type memoryEnrollment struct {
	bound      bool
	collection store.MemoryCollection
	policy     store.MemoryPolicy
	reattach   bool
	narrow     bool
}

func (w *Watcher) memoryEnrollment(ctx context.Context, root *watchRoot) (memoryEnrollment, error) {
	policy, err := w.memoryPolicy(ctx, root)
	if err != nil {
		return memoryEnrollment{}, err
	}
	c, old, err := w.ing.Store.MemoryCollectionByWatch(ctx, w.config.Name)
	var next memoryEnrollment
	switch {
	case errors.Is(err, store.ErrNotFound):
		id := w.MemoryCollectionID()
		if id == "" {
			u, err := uuid.NewRandom()
			if err != nil {
				return next, fmt.Errorf("creating Memory collection ID: %w", err)
			}
			id = u.String()
		}
		c = store.MemoryCollection{CollectionID: id, VaultID: w.MemoryVaultID(), WatchName: w.config.Name}
	case err != nil:
		return next, err
	case old.BaseFingerprint != policy.BaseFingerprint || !slices.Equal(old.ExcludePatterns, policy.ExcludePatterns):
		return next, store.ErrMemoryBinding
	default:
		next.bound = true
		next.reattach = old.RootWitness != policy.RootWitness
		next.narrow = !slices.Equal(old.Exclude, policy.Exclude)
		if next.narrow {
			if next.reattach || len(policy.Exclude) <= len(old.Exclude) {
				return next, store.ErrMemoryBinding
			}
			for _, literal := range old.Exclude {
				if _, ok := slices.BinarySearch(policy.Exclude, literal); !ok {
					return next, store.ErrMemoryBinding
				}
			}
		}
		policy.PreviousGeneration = old.PreviousGeneration
		if next.reattach || next.narrow {
			policy.PreviousGeneration = c.Generation
		}
	}
	generation, err := memoryPolicyDigest("activation/v1", c.VaultID, c.CollectionID, policy.BaseFingerprint, policy.Exclude, policy.RootWitness, policy.PreviousGeneration)
	if err != nil {
		return next, err
	}
	if !next.reattach && !next.narrow && c.Generation != "" && c.Generation != generation {
		return next, store.ErrMemoryBinding
	}
	c.Generation = generation
	next.collection, next.policy = c, policy
	return next, nil
}

func (e memoryEnrollment) activation() string {
	return e.collection.CollectionID + ":" + e.collection.Generation
}

func (e memoryEnrollment) recheck(ctx context.Context, root *watchRoot) error {
	witness, err := memoryWitness(ctx, root)
	if err != nil {
		return err
	}
	if witness != e.policy.RootWitness {
		return ErrSourceChanged
	}
	return nil
}

// ActivateMemory runs before the daemon starts workers. Only the exact
// confirmed generation may create, narrow or reattach a binding.
func (w *Watcher) ActivateMemory(ctx context.Context) (retErr error) {
	if w.MemoryCollectionID() == "" {
		return store.ErrMemoryBinding
	}
	w.invalidateMemory()
	defer func() {
		if retErr != nil {
			w.memory.setMode("suspended")
		} else {
			w.memory.setMode("starting")
		}
	}()
	root, err := w.pinWatchRoot(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	e, err := w.memoryEnrollment(ctx, root)
	if err != nil {
		return err
	}
	if w.config.Memory != e.activation() {
		return store.ErrMemoryBinding
	}
	return w.mutate(ctx, func() error {
		if err := e.recheck(ctx, root); err != nil {
			return err
		}
		if e.narrow || e.reattach {
			prior := e.collection
			prior.Generation = e.policy.PreviousGeneration
			w.ing.Store.SetMemoryHealth(prior, false)
		}
		switch {
		case e.narrow:
			return w.ing.Store.NarrowMemoryCollection(ctx, e.policy.PreviousGeneration, e.collection, e.policy)
		case e.reattach:
			return w.ing.Store.ReattachMemoryCollection(ctx, e.policy.PreviousGeneration, e.collection, e.policy)
		default:
			return w.ing.Store.BindMemoryPolicy(ctx, e.collection, e.policy)
		}
	})
}

func (w *Watcher) verifyMemoryRoot(ctx context.Context, root *watchRoot) error {
	if w.config.Memory == "" {
		return nil
	}
	if err := w.checkMemoryAudit(ctx); err != nil {
		return err
	}
	enrollment, err := w.memoryEnrollment(ctx, root)
	if err != nil {
		return err
	}
	if !enrollment.bound || enrollment.reattach || enrollment.narrow || enrollment.activation() != w.config.Memory {
		return store.ErrMemoryBinding
	}
	return nil
}
