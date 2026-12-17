package main

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"text/tabwriter"

	"go.kenn.io/kit/fslink"
	"go.kenn.io/kit/pack"
	"go.kenn.io/kit/packstore"

	"go.kenn.io/docbank/internal/canonical"
	"go.kenn.io/docbank/internal/daemonconn"
	"go.kenn.io/docbank/internal/home"
	"go.kenn.io/docbank/internal/processing"
)

const (
	maxDemoEntries     = 100_000
	maxDemoUnknown     = 50
	maxDemoMarkerBytes = 256
)

// Runtime records and the temporary names used by Kit's runtime store.
var demoRuntimeFile = regexp.MustCompile(`^(daemon\.[1-9][0-9]*\.json|\.daemon\.[1-9][0-9]*\.json\.tmp-[0-9]+|\.daemon\.write-check-[0-9]+)$`)

var (
	demoLog       = regexp.MustCompile(`^docbank-[0-9]{4}-[0-9]{2}-[0-9]{2}\.log$`)
	demoShard     = regexp.MustCompile(`^[0-9a-f]{2}$`)
	demoPackShard = regexp.MustCompile(`^[0-9a-z]{2}$`)
)

// A recognized directory is not blanket permission to remove arbitrary
// files inside it. Only accept paths belonging to the managed layout.
func knownDemoEntry(prefix, name string, mode os.FileMode) bool {
	if !mode.IsRegular() && mode.Type() != os.ModeDir {
		return false
	}
	if prefix != "" {
		switch filepath.ToSlash(prefix) {
		case "logs":
			return mode.IsRegular() && demoLog.MatchString(name)
		case processing.ExportArchiveDirectory:
			id, ok := strings.CutSuffix(name, ".zip")
			return mode.IsRegular() && ok && daemonconn.IsCanonicalUUIDv4(id)
		case "blobs":
			if mode.IsRegular() {
				return name == ".packstore-owner.json"
			}
			return name == "tmp" || name == "packs" || demoShard.MatchString(name)
		case "blobs/packs":
			return mode.IsDir() && demoPackShard.MatchString(name)
		}
		parent, shard := filepath.Dir(prefix), filepath.Base(prefix)
		if !mode.IsRegular() || !strings.HasPrefix(name, shard) {
			return false
		}
		switch filepath.ToSlash(parent) {
		case "blobs":
			return demoShard.MatchString(shard) && canonical.IsSHA256Hex(strings.TrimSuffix(name, ".zst"))
		case "blobs/packs":
			id, ok := strings.CutSuffix(name, packstore.PackExt)
			return ok && pack.IsValidPackID(id)
		}
		return false
	}
	var layout home.Layout
	db := layout.DBPath()
	switch name {
	case layout.BlobsDir(), layout.EmailPDFSpoolDir(), layout.LogsDir(), processing.ExportArchiveDirectory:
		return mode.Type() == os.ModeDir
	case demoMarker, "config.toml", layout.LockPath(), db, db + "-wal", db + "-shm", db + "-journal", "daemon.lock", "daemon.listen.lock":
		return mode.IsRegular()
	default:
		return mode.IsRegular() && demoRuntimeFile.MatchString(name)
	}
}

type demoEntry struct {
	name, kind   string
	files, bytes int64
}

type demoInventory struct {
	entries        []demoEntry
	remove         []string
	files, bytes   int64
	count, unknown int
	unrecognized   []string
}

func readDemoMarker(ctx context.Context, root *os.Root) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	info, err := root.Lstat(demoMarker)
	if err != nil || demoFileType(info) != 0 || info.Size() > maxDemoMarkerBytes {
		return fmt.Errorf("missing or invalid %s in %q", demoMarker, root.Name())
	}
	file, err := fslink.OpenInRoot(root, demoMarker, os.O_RDONLY, 0)
	if err != nil {
		return fmt.Errorf("opening demo marker: %w", err)
	}
	defer func() { _ = file.Close() }()
	raw, err := io.ReadAll(io.LimitReader(file, maxDemoMarkerBytes+1))
	if err != nil {
		return fmt.Errorf("reading demo marker: %w", err)
	}
	var marker struct {
		Format int `json:"format"`
	}
	if len(raw) > maxDemoMarkerBytes || json.Unmarshal(raw, &marker, json.RejectUnknownMembers(true)) != nil || marker.Format != 1 {
		return fmt.Errorf("invalid or unknown %s format in %q", demoMarker, root.Name())
	}
	return nil
}

// Read in batches so even one directory with too many files is bounded.
// Descend only through held, no-follow directories.
func (inv *demoInventory) walk(ctx context.Context, root *os.Root, prefix string, top *demoEntry) error {
	dir, err := root.Open(".")
	if err != nil {
		return fmt.Errorf("opening %q: %w", prefix, err)
	}
	defer func() { _ = dir.Close() }()
	for {
		entries, err := dir.ReadDir(128)
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("reading %q: %w", prefix, err)
		}
		for _, entry := range entries {
			if err := ctx.Err(); err != nil {
				return err
			}
			inv.count++
			if inv.count > maxDemoEntries {
				return fmt.Errorf("demo contains more than %d entries", maxDemoEntries)
			}
			name := entry.Name()
			path := filepath.Join(prefix, name)
			info, err := root.Lstat(name)
			if err != nil {
				return fmt.Errorf("inspecting %q: %w", path, err)
			}
			mode := demoFileType(info)
			if !knownDemoEntry(prefix, name, mode) || (path == "vault.lock" && info.Size() != 0) {
				inv.unknown++
				if inv.unknown <= maxDemoUnknown {
					inv.unrecognized = append(inv.unrecognized, fmt.Sprintf("%q", path))
				}
				continue
			}
			if path != "vault.lock" && path != demoMarker {
				inv.remove = append(inv.remove, path)
			}
			item := top
			if item == nil {
				inv.entries = append(inv.entries, demoEntry{name: name, kind: "regular"})
				item = &inv.entries[len(inv.entries)-1]
				if mode.IsDir() {
					item.kind = "directory"
				}
			}
			if mode.IsRegular() {
				item.files++
				item.bytes += info.Size()
				inv.files++
				inv.bytes += info.Size()
				continue
			}
			child, err := fslink.OpenRootNoFollow(root, name)
			if err != nil {
				return fmt.Errorf("opening %q: %w", path, err)
			}
			err = inv.walk(ctx, child, path, item)
			_ = child.Close()
			if err != nil {
				return err
			}
		}
	}
}

func inspectDemo(ctx context.Context, root *os.Root) (demoInventory, error) {
	var inv demoInventory
	if err := readDemoMarker(ctx, root); err != nil {
		return inv, usageError(err)
	}
	if err := inv.walk(ctx, root, "", nil); err != nil {
		return inv, usageError(err)
	}
	if inv.unknown > 0 {
		slices.Sort(inv.unrecognized)
		return inv, usageError(fmt.Errorf("%d unrecognized paths in %q: %s\nMove them out by hand or choose another directory",
			inv.unknown, root.Name(), strings.Join(inv.unrecognized, ", ")))
	}
	slices.SortFunc(inv.entries, func(a, b demoEntry) int { return strings.Compare(a.name, b.name) })
	return inv, nil
}

func (inv *demoInventory) warning(dir string) error {
	var report strings.Builder
	w := tabwriter.NewWriter(&report, 2, 4, 2, ' ', 0)
	_, _ = fmt.Fprintln(w, "NAME\tKIND\tFILES\tBYTES")
	for _, item := range inv.entries {
		_, _ = fmt.Fprintf(w, "%s\t%s\t%d\t%d\n", item.name, item.kind, item.files, item.bytes)
	}
	_, _ = fmt.Fprintf(w, "Total\t\t%d\t%d\n", inv.files, inv.bytes)
	_ = w.Flush()
	_, _ = fmt.Fprintf(&report, "Everything under %s will be deleted, including documents, tags and settings added since the demo was created. Docbank cannot tell which those are.\nTo delete and rebuild, run docbank demo %s --reset --confirm-reset", dir, quoteDemoPath(dir))
	return usageError(errors.New(report.String()))
}

func resetDemo(ctx context.Context, layout home.Layout, confirm bool, out io.Writer) (retErr error) {
	// The first inspection is strictly read-only, even with a live daemon.
	root, err := fslink.OpenRoot(layout.Root)
	if err != nil {
		return usageError(fmt.Errorf("opening demo directory: %w", err))
	}
	defer func() { _ = root.Close() }()
	inv, err := inspectDemo(ctx, root)
	if err != nil {
		return err
	}
	if !confirm {
		return inv.warning(layout.Root)
	}
	// Lock this exact directory, not a replacement at the same path.
	lock, err := layout.TryLockExclusiveRoot(root)
	if errors.Is(err, home.ErrVaultLocked) {
		return withHint(err, "stop the demo first with "+demoCommand(layout.Root, []string{"daemon", "stop"}))
	}
	if err != nil {
		return err
	}
	defer func() { retErr = errors.Join(retErr, lock.Release()) }()
	inv, err = inspectDemo(ctx, root)
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintf(out, "Deleting %d files, %d bytes from %s\n", inv.files-1, inv.bytes, layout.Root); err != nil {
		return fmt.Errorf("reporting demo reset: %w", err)
	}
	// Remove children before their parents. A newly added entry makes
	// removal of its directory fail rather than silently deleting it.
	for _, path := range slices.Backward(inv.remove) {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := root.Remove(path); err != nil {
			return fmt.Errorf("removing %q: %w", path, err)
		}
	}
	// A failed or interrupted reset can be retried while the marker remains.
	if err := root.Remove(demoMarker); err != nil {
		return fmt.Errorf("removing demo marker: %w", err)
	}
	return nil
}
