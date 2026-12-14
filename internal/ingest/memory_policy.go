package ingest

import (
	"context"
	"crypto/sha256"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"

	"go.kenn.io/docbank/internal/config"
	"go.kenn.io/docbank/internal/store"
)

// MemoryPreview is an inventory, never an acceptance or retention receipt.
type MemoryPreview struct {
	Action          string            `json:"action" enum:"enroll,resume,narrow,reattach"`
	CollectionID    string            `json:"collection_id"`
	Destination     string            `json:"destination"`
	Profile         string            `json:"profile"`
	Profiles        map[string]string `json:"profiles"`
	Included        []string          `json:"included"`
	Excluded        []string          `json:"excluded"`
	Retention       string            `json:"retention"`
	Activation      string            `json:"activation"`
	EntryUnits      int               `json:"entry_units"`
	EntryLimit      int               `json:"entry_limit"`
	PollingExpected bool              `json:"polling_expected"`
}

// Each traversed directory consumes a subscription plus every immediate
// entry, including names the content policy will subsequently exclude.
func (p *MemoryPreview) addDirectory(count int) {
	p.EntryLimit = maxWatchEntryUnits
	p.EntryUnits += 1 + count
	p.PollingExpected = p.EntryUnits > p.EntryLimit
}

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

// ProtectMemoryPaths registers local roots before the daemon publishes the
// handle. Recheck these paths on every preview and activation.
func (w *Watcher) ProtectMemoryPaths(paths ...string) {
	w.memoryProtected = append(w.memoryProtected, paths...)
}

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

// A preview must never release a checkout or wait for a user to move it.
func (w *Watcher) checkMemoryLocation(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := checkMemoryPath(w.config.Source); err != nil {
		return err
	}
	for _, protected := range w.memoryProtected {
		if protected == "" {
			continue
		}
		overlap, err := PathsOverlap(ctx, w.config.Source, protected)
		if err != nil && !CheckoutPathMissing(err) {
			return err
		}
		if overlap {
			return errors.New("source folder for Memory overlaps another configured root")
		}
	}
	checkouts, err := w.ing.Store.ListPhotoCheckouts(ctx)
	if err != nil {
		return err
	}
	if _, overlap, err := CheckoutPathOverlap(ctx, checkouts, w.config.Source); err != nil {
		return err
	} else if overlap {
		return errWatchCheckoutOverlap
	}
	return w.checkMemoryAudit(ctx)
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

func checkMemoryPath(source string) error {
	if !filepath.IsAbs(source) || filepath.Clean(source) != source {
		return errors.New("source path for Memory must be canonical and absolute")
	}
	for p := source; ; p = filepath.Dir(p) {
		fi, err := os.Lstat(p)
		if err != nil {
			return err
		}
		if !fi.IsDir() || fi.Mode()&fs.ModeSymlink != 0 {
			return fmt.Errorf("source path for Memory contains a symlink or non-directory: %w", ErrSourceChanged)
		}
		if filepath.Dir(p) == p {
			return nil
		}
	}
}

// Reopening the path checks the live mount against the pinned directory.
// Linux mount IDs are transient and must never enter the enrollment digest.
func memoryWitness(ctx context.Context, root *watchRoot) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if err := checkMemoryPath(root.path); err != nil {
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

// PreviewMemory pins only directories. Concurrent previews have independent
// traversal state and do not modify the daemon's watcher or the catalog.
func (w *Watcher) PreviewMemory(ctx context.Context) (MemoryPreview, error) {
	if w.config.Memory != "preview" && !w.MemorySuspended() {
		return MemoryPreview{}, errors.New("cannot preview a Memory watch unless it is inert or suspended")
	}
	reader := &Watcher{ing: w.ing, config: w.config, vaultRoot: w.vaultRoot, memoryProtected: w.memoryProtected, excludes: w.excludes, beforeDescend: w.beforeDescend}
	// Only a catalog binding may supply an existing collection ID. A stale
	// token on a suspended, unbound watch is not authority to reuse its UUID.
	reader.config.Memory = "preview"
	root, err := reader.pinWatchRoot(ctx)
	if err != nil {
		return MemoryPreview{}, err
	}
	defer func() { _ = root.Close() }()
	enrollment, err := reader.memoryEnrollment(ctx, root)
	if err != nil {
		return MemoryPreview{}, err
	}
	p := MemoryPreview{
		Action: "enroll", CollectionID: enrollment.collection.CollectionID,
		Destination: w.config.Destination, Profile: w.config.Profile, Profiles: maps.Clone(w.config.Profiles),
		Included: []string{}, Excluded: []string{},
		Retention: "Ordinary pruning and trash cleanup apply. Removed secrets can survive in history and backups.",
	}
	if err := reader.previewDirectory(ctx, root.root, "", &p); err != nil {
		return MemoryPreview{}, err
	}
	if err := enrollment.recheck(ctx, root); err != nil {
		return MemoryPreview{}, err
	}
	switch {
	case enrollment.reattach:
		p.Action = "reattach"
		p.Retention += " Reattachment breaks proof of source continuity. Check the mounted folder before confirming."
	case enrollment.narrow:
		p.Action = "narrow"
		p.Retention += " New exclusions stop future capture. Previously captured versions can remain in history."
	case enrollment.bound:
		p.Action = "resume"
	}
	slices.Sort(p.Included)
	slices.Sort(p.Excluded)
	if p.PollingExpected {
		p.Retention += " Notification budget exceeded. Expect polling instead of prompt capture."
	}
	p.Activation = enrollment.activation()
	return p, nil
}

func (w *Watcher) previewDirectory(ctx context.Context, dir *os.Root, parent string, p *MemoryPreview) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	f, err := dir.Open(".")
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	entries, err := f.ReadDir(-1)
	if err != nil {
		return err
	}
	p.addDirectory(len(entries))
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		name := entry.Name()
		if !utf8.ValidString(name) {
			return errors.New("path names must be valid UTF-8 for Memory preview")
		}
		ref := path.Join(parent, name)
		if !w.MemoryEligible(ref, true) {
			p.Excluded = append(p.Excluded, ref)
			continue
		}
		info, err := dir.Lstat(name)
		if err != nil {
			return err
		}
		switch {
		case info.Mode()&fs.ModeSymlink != 0:
			p.Excluded = append(p.Excluded, ref)
		case info.IsDir():
			if w.beforeDescend != nil {
				w.beforeDescend(ref)
			}
			child, err := openWatchDirectory(dir, name)
			if err != nil {
				return err
			}
			opened, err := child.Stat(".")
			if err == nil && !os.SameFile(info, opened) {
				err = ErrSourceChanged
			}
			var mount watchMount
			if err == nil {
				mount, err = watchMountForRoot(child)
			}
			if err == nil {
				switch {
				case matchesWatchDirectory(opened, w.vaultDirs):
					err = errors.New("directory in Memory source aliases protected storage")
				case !w.sourceMount.same(mount):
					p.Excluded = append(p.Excluded, ref)
				default:
					err = w.previewDirectory(ctx, child, ref, p)
				}
			}
			if err = errors.Join(err, child.Close()); err != nil {
				return err
			}
		case info.Mode().IsRegular() && w.MemoryEligible(ref, false):
			same, err := memoryLeafOnMount(f, name, w.sourceMount)
			if err != nil {
				return err
			}
			if same {
				p.Included = append(p.Included, ref)
			} else {
				p.Excluded = append(p.Excluded, ref)
			}
		default:
			p.Excluded = append(p.Excluded, ref)
		}
	}
	return nil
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
