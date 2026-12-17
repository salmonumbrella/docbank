package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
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
	"time"

	"go.kenn.io/kit/fslink"

	"go.kenn.io/docbank/internal/api"
	"go.kenn.io/docbank/internal/apiclient"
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

// Managed subdirectories are walked without following links. Their regular
// contents are included in the confirmation inventory.
func knownDemoEntry(prefix, name string, mode os.FileMode) bool {
	if !mode.IsRegular() && mode.Type() != os.ModeDir {
		return false
	}
	if prefix != "" {
		return true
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

func (inv *demoInventory) warning(dir, logical, digest string) error {
	var report strings.Builder
	w := tabwriter.NewWriter(&report, 2, 4, 2, ' ', 0)
	_, _ = fmt.Fprintln(w, "NAME\tKIND\tFILES\tBYTES")
	for _, item := range inv.entries {
		_, _ = fmt.Fprintf(w, "%s\t%s\t%d\t%d\n", item.name, item.kind, item.files, item.bytes)
	}
	_, _ = fmt.Fprintf(w, "Total\t\t%d\t%d\n", inv.files, inv.bytes)
	_ = w.Flush()
	report.WriteString("Paths to remove:\n")
	paths := append([]string(nil), inv.remove...)
	paths = append(paths, demoMarker)
	slices.Sort(paths)
	for _, path := range paths {
		_, _ = fmt.Fprintf(&report, "  %q\n", path)
	}
	report.WriteString(logical)
	_, _ = fmt.Fprintf(&report, "Everything under %s will be deleted, including documents, tags and settings added since the demo was created. Docbank cannot tell which those are.\n", dir)
	if digest != "" {
		_, _ = fmt.Fprintf(&report, "Digest: %s\nTo delete and rebuild, run docbank demo %s --reset --confirm-reset %s", digest, quoteDemoPath(dir), digest)
	} else {
		report.WriteString("Restore the original demo config.toml and preview again, or remove the directory by hand.")
	}
	return usageError(errors.New(report.String()))
}

func resetDemo(ctx context.Context, layout home.Layout, confirm string, out io.Writer) (retErr error) {
	return resetDemoWithInventory(ctx, layout, confirm, out, demoLogicalInventory)
}

func resetDemoWithInventory(ctx context.Context, layout home.Layout, confirm string, out io.Writer, logicalInventory func(context.Context, home.Layout) (string, error)) (retErr error) {
	root, err := fslink.OpenRoot(layout.Root)
	if err != nil {
		return usageError(fmt.Errorf("opening demo directory: %w", err))
	}
	defer func() { _ = root.Close() }()
	_, err = inspectDemo(ctx, root)
	if err != nil {
		return err
	}
	lock, err := layout.TryLockExclusiveRoot(root)
	if errors.Is(err, home.ErrVaultLocked) {
		return withHint(err, "stop the demo first with "+demoCommand(layout.Root, []string{"daemon", "stop"}))
	}
	if err != nil {
		return err
	}
	held := true
	defer func() {
		if held {
			retErr = errors.Join(retErr, lock.Release())
		}
	}()
	inv, err := inspectDemo(ctx, root)
	if err != nil {
		return err
	}
	config, readErr := readDemoConfig(root)
	if readErr != nil || !bytes.Equal(config, []byte(demoConfig)) {
		return inv.warning(layout.Root, "config.toml changed or missing; logical contents unavailable (configuration was not run).\n", "")
	}
	if confirm == "" {
		_, statErr := root.Lstat(filepath.Base(layout.DBPath()))
		if errors.Is(statErr, os.ErrNotExist) {
			digest, err := demoDigest(ctx, root, inv)
			if err != nil {
				return err
			}
			return inv.warning(layout.Root, "No database exists; seed was interrupted.\n", digest)
		}
		if statErr != nil {
			return statErr
		}
		before, err := demoDigest(ctx, root, inv)
		if err != nil {
			return err
		}
		if err := lock.Release(); err != nil {
			return err
		}
		held = false
		logical, err := logicalInventory(ctx, layout)
		if err != nil {
			return err
		}
		lock, err = layout.TryLockExclusiveRoot(root)
		if errors.Is(err, home.ErrVaultLocked) {
			return withHint(err, "stop the demo first with "+demoCommand(layout.Root, []string{"daemon", "stop"}))
		}
		if err != nil {
			return err
		}
		held = true
		inv, err = inspectDemo(ctx, root)
		if err != nil {
			return err
		}
		digest, err := demoDigest(ctx, root, inv)
		if err != nil {
			return err
		}
		if before != digest {
			return usageError(errors.New("demo changed during preview, run it again"))
		}
		config, err := readDemoConfig(root)
		if err != nil || !bytes.Equal(config, []byte(demoConfig)) {
			return inv.warning(layout.Root, "config.toml changed or missing; logical contents unavailable.\n", "")
		}
		return inv.warning(layout.Root, logical, digest)
	}
	digest, err := demoDigest(ctx, root, inv)
	if err != nil {
		return err
	}
	if confirm != digest {
		return usageError(errors.New("reset digest does not match current contents; preview again"))
	}
	files := inv.files
	for _, entry := range inv.entries {
		if entry.name == "vault.lock" {
			files -= entry.files
		}
	}
	if _, err := fmt.Fprintf(out, "Deleting %d files, %d bytes from %s\n", files, inv.bytes, layout.Root); err != nil {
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

// demoDigest binds confirmation to the names, types and bytes of every
// removable entry, including SQLite sidecars. The caller holds the vault lock.
func demoDigest(ctx context.Context, root *os.Root, inv demoInventory) (string, error) {
	paths := append([]string(nil), inv.remove...)
	paths = append(paths, demoMarker)
	slices.Sort(paths)
	h := sha256.New()
	for _, path := range paths {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		info, err := root.Lstat(path)
		if err != nil {
			return "", fmt.Errorf("inspecting %q: %w", path, err)
		}
		var size [8]byte
		binary.BigEndian.PutUint64(size[:], uint64(len(path)))
		_, _ = h.Write(size[:])
		_, _ = io.WriteString(h, filepath.ToSlash(path))
		if info.IsDir() {
			_, _ = h.Write([]byte{1})
			continue
		}
		if !info.Mode().IsRegular() {
			return "", fmt.Errorf("unsafe demo entry %q", path)
		}
		fileSize := info.Size()
		if fileSize < 0 {
			return "", fmt.Errorf("negative size for demo entry %q", path)
		}
		_, _ = h.Write([]byte{0})
		binary.BigEndian.PutUint64(size[:], uint64(fileSize))
		_, _ = h.Write(size[:])
		f, err := fslink.OpenInRoot(root, path, os.O_RDONLY, 0)
		if err != nil {
			return "", fmt.Errorf("opening %q: %w", path, err)
		}
		_, err = io.Copy(h, f)
		closeErr := f.Close()
		if err != nil || closeErr != nil {
			return "", fmt.Errorf("hashing %q: %w", path, errors.Join(err, closeErr))
		}
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// readDemoConfig opens only the validated regular file, without following links.
func readDemoConfig(root *os.Root) ([]byte, error) {
	f, err := fslink.OpenInRoot(root, "config.toml", os.O_RDONLY, 0)
	if err != nil {
		return nil, fmt.Errorf("opening demo config: %w", err)
	}
	defer func() { _ = f.Close() }()
	return io.ReadAll(io.LimitReader(f, int64(len(demoConfig)+1)))
}

func demoLogicalInventory(ctx context.Context, layout home.Layout) (report string, retErr error) {
	env := append(demoDaemonEnv(os.Environ(), layout), "DOCBANK_DEMO_PREVIEW=1")
	c, stop, err := daemonconn.EnsureAt(ctx, layout.Root, env)
	if err != nil {
		return "", err
	}
	defer func() {
		_ = c.Close()
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		retErr = errors.Join(retErr, stop(cleanup))
	}()
	var b strings.Builder
	b.WriteString("Live documents:\n")
	cursor := ""
	for {
		page, err := c.ListDocuments(ctx, api.DocumentQuery{PageSize: 250, Cursor: cursor})
		if err != nil {
			return "", err
		}
		for _, item := range page.Items {
			_, _ = fmt.Fprintf(&b, "  %q\n", item.Path)
		}
		if page.NextCursor == "" {
			break
		}
		cursor = page.NextCursor
	}
	b.WriteString("Trash roots (directory descendants are not individually listed):\n")
	trash, err := c.API().ListTrash(ctx, &apiclient.ListTrashRequestOptions{Query: &apiclient.ListTrashQuery{Limit: new(int64(0))}})
	if err != nil {
		return "", err
	}
	for _, item := range trash.Items {
		_, _ = fmt.Fprintf(&b, "  %q (id %d, %s)\n", item.Name, item.ID, item.Kind)
	}
	b.WriteString("Tags:\n")
	for offset := 0; ; {
		page, err := c.Tags(ctx, 100, offset)
		if err != nil {
			return "", err
		}
		for _, item := range page.Items {
			_, _ = fmt.Fprintf(&b, "  %q\n", item.Name)
		}
		offset += len(page.Items)
		if offset >= page.Total {
			break
		}
		if len(page.Items) == 0 {
			return "", errors.New("empty tag page")
		}
	}
	return b.String(), nil
}
