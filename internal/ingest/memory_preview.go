package ingest

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"
)

// MaxMemoryPreviewBytes bounds the complete JSON response.
const MaxMemoryPreviewBytes = 8 << 20

// ErrMemoryPreviewTooLarge indicates that the caller must narrow the watch.
var ErrMemoryPreviewTooLarge = errors.New("watch preview exceeds the response limit")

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

// ProtectMemoryPaths registers other configured roots before the daemon
// publishes the watcher. Each preview checks their current identities.
func (w *Watcher) ProtectMemoryPaths(paths ...string) {
	w.memoryProtected = append(w.memoryProtected, paths...)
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
	p := memoryInventory{
		EntryLimit: maxWatchEntryUnits,
		// Leave room for the schema URL, fixed fields and retention text.
		remaining: MaxMemoryPreviewBytes - 4096,
		Action:    "enroll", CollectionID: enrollment.collection.CollectionID,
		Destination: w.config.Destination, Profile: w.config.Profile, Profiles: maps.Clone(w.config.Profiles),
		Included: []string{}, Excluded: []string{},
		Retention: "Ordinary pruning and trash cleanup apply. Removed secrets can survive in history and backups.",
	}
	for _, name := range []string{p.Destination, p.Profile} {
		if err := p.charge(name); err != nil {
			return MemoryPreview{}, err
		}
	}
	for family, profile := range p.Profiles {
		if err := p.charge(family); err != nil {
			return MemoryPreview{}, err
		}
		if err := p.charge(profile); err != nil {
			return MemoryPreview{}, err
		}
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
	p.PollingExpected = p.EntryUnits > p.EntryLimit
	if p.PollingExpected {
		p.Retention += " Notification budget exceeded. Expect polling instead of prompt capture."
	}
	p.Activation = enrollment.activation()
	return p.MemoryPreview, nil
}

func checkMemoryPath(ctx context.Context, source string) error {
	if !filepath.IsAbs(source) || filepath.Clean(source) != source {
		return errors.New("source path for Memory must be canonical and absolute")
	}
	for p := source; ; p = filepath.Dir(p) {
		if err := ctx.Err(); err != nil {
			return err
		}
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

// Memory must neither wait for a checkout nor release its destination.
// Check aliases under the source during the policy-aware walk.
func (w *Watcher) checkMemoryRoots(ctx context.Context, root *watchRoot) error {
	checkouts, err := w.ing.Store.ListPhotoCheckouts(ctx)
	if err != nil {
		return err
	}
	// CheckoutPathOverlap also scans the source without exclusions. Instead
	// compare protected identities as the preview visits eligible directories.
	paths := slices.Clone(w.memoryProtected)
	for _, checkout := range checkouts {
		if checkoutPathProtection(checkout, root.path) {
			paths = append(paths, checkout.Destination)
		}
	}
	for _, other := range paths {
		if other == "" {
			continue
		}
		overlap, err := previewRootsOverlap(ctx, root.path, other)
		if err != nil && !CheckoutPathMissing(err) {
			return err
		}
		if overlap {
			return errors.New("memory source overlaps another configured root")
		}
		prefix, ok, err := existingDirectoryPrefix(ctx, other)
		if err != nil {
			return err
		}
		if ok {
			w.vaultDirs = append(w.vaultDirs, prefix)
		}
	}
	if matchesWatchDirectory(root.identity, w.vaultDirs) {
		return errors.New("memory source aliases protected storage")
	}
	return nil
}

type memoryInventory struct {
	MemoryPreview

	remaining int
}

func (p *memoryInventory) charge(name string) error {
	if len(name) > p.remaining {
		return ErrMemoryPreviewTooLarge
	}
	encoded, err := json.Marshal(name, jsontext.EscapeForHTML(true), jsontext.EscapeForJS(true))
	if err != nil {
		return err
	}
	p.remaining -= len(encoded) + 1 // quoted path and separator
	if p.remaining < 0 {
		return ErrMemoryPreviewTooLarge
	}
	return nil
}

func (w *Watcher) previewDirectory(ctx context.Context, dir *os.Root, parent string, p *memoryInventory) error {
	f, err := dir.Open(".")
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	// The notifier charges one subscription and every immediate entry,
	// including entries that are later excluded.
	p.EntryUnits++
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		names, err := f.Readdirnames(128)
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		p.EntryUnits += len(names)
		for _, name := range names {
			if err := ctx.Err(); err != nil {
				return err
			}
			if !utf8.ValidString(name) {
				return errors.New("path names must be valid UTF-8 for Memory preview")
			}
			ref := path.Join(parent, name)
			if err := w.previewEntry(ctx, dir, f, name, ref, p); err != nil {
				return err
			}
		}
	}
}

func (w *Watcher) previewEntry(ctx context.Context, dir *os.Root, f *os.File, name, ref string, p *memoryInventory) error {
	include := false
	if w.MemoryEligible(ref, true) {
		info, err := dir.Lstat(name)
		if err != nil {
			return err
		}
		switch {
		case info.IsDir() && info.Mode()&fs.ModeSymlink == 0:
			if w.beforeDescend != nil {
				w.beforeDescend(ref)
			}
			child, err := openWatchDirectory(dir, name)
			if err != nil {
				return err
			}
			defer func() { _ = child.Close() }()
			opened, err := child.Stat(".")
			if err != nil {
				return err
			}
			if !os.SameFile(info, opened) || matchesWatchDirectory(opened, w.vaultDirs) {
				return ErrSourceChanged
			}
			mount, err := watchMountForRoot(child)
			if err != nil {
				return err
			}
			if w.sourceMount.same(mount) {
				return w.previewDirectory(ctx, child, ref, p)
			}
		case info.Mode().IsRegular() && strings.EqualFold(path.Ext(name), ".md"):
			include, err = memoryLeafOnMount(ctx, f, name, info, w.sourceMount)
			if err != nil {
				return err
			}
		}
	}
	if err := p.charge(ref); err != nil {
		return err
	}
	if include {
		p.Included = append(p.Included, ref)
	} else {
		p.Excluded = append(p.Excluded, ref)
	}
	return nil
}
