package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"embed"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/spf13/cobra"
	"go.kenn.io/kit/atomicfile"
	"go.kenn.io/kit/fslink"

	"go.kenn.io/docbank/internal/apiclient"
	"go.kenn.io/docbank/internal/daemonconn"
	"go.kenn.io/docbank/internal/home"
	"go.kenn.io/docbank/internal/ingest"
	"go.kenn.io/docbank/internal/telemetry"
)

const (
	demoMarker = "docbank-demo.json"
	demoConfig = `[server]
bind_addr = "127.0.0.1"

[mcp.http]
enabled = false
`
)

//go:embed demo_data/*
var demoFiles embed.FS

type demoTour struct {
	Home      string     `json:"home"`
	VaultID   string     `json:"vault_id"`
	Documents int64      `json:"documents"`
	Commands  [][]string `json:"commands"`
}

func init() {
	var reset, asJSON bool
	var confirm string
	cmd := &cobra.Command{
		Use: "demo <dir>", GroupID: groupOperations,
		Short: "Create a synthetic vault and print a tour",
		Long: `Create a separate, local demo in an empty directory. Docbank starts a
loopback daemon without inherited credentials or processing settings.
Use --reset to inspect what would be lost. Stop the demo daemon before
adding --confirm-reset <digest> from the preview to delete all contents.`,
		Example: `  docbank demo ./sample
  docbank demo ./sample --reset`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if confirm != "" && !reset {
				return usageError(errors.New("--confirm-reset requires --reset"))
			}
			layout, err := demoLayout(cmd.Context(), args[0])
			if err != nil {
				return usageError(err)
			}
			if reset {
				if err := resetDemo(cmd.Context(), layout, confirm, cmd.ErrOrStderr()); err != nil {
					return err
				}
			}
			if err := prepareDemo(cmd.Context(), layout); err != nil {
				return err
			}
			return createDemo(cmd.Context(), layout, asJSON, cmd.OutOrStdout())
		},
	}
	cmd.Flags().BoolVar(&reset, "reset", false, "report what rebuilding an existing demo would delete")
	cmd.Flags().StringVar(&confirm, "confirm-reset", "", "delete and rebuild using the digest from --reset")
	cmd.Flags().BoolVar(&asJSON, "json", false, "print JSON to stdout")
	rootCmd.AddCommand(cmd)
}

func demoLayout(ctx context.Context, path string) (home.Layout, error) {
	if path == "" || !utf8.ValidString(path) || strings.IndexFunc(path, unicode.IsControl) >= 0 {
		return home.Layout{}, errors.New("expected a demo directory without control characters")
	}
	target, err := demoDirectory(ctx, filepath.FromSlash(path))
	if err != nil {
		return home.Layout{}, err
	}
	user, err := os.UserHomeDir()
	if err != nil {
		return home.Layout{}, fmt.Errorf("locating the default vault: %w", err)
	}
	for _, protected := range []string{filepath.Join(user, ".docbank"), os.Getenv("DOCBANK_HOME"), os.Getenv("DOCBANK_LOCK_DIR")} {
		if err := ctx.Err(); err != nil {
			return home.Layout{}, err
		}
		if protected == "" {
			continue
		}
		if strings.HasPrefix(filepath.VolumeName(filepath.FromSlash(protected)), "\\") {
			return home.Layout{}, errors.New("demo requires local Docbank paths")
		}
		other, err := home.CanonicalRoot(protected)
		if err != nil {
			return home.Layout{}, err
		}
		for _, pair := range [][2]string{{target, other}, {other, target}} {
			inside, err := home.PathWithin(pair[0], pair[1])
			if err != nil {
				return home.Layout{}, err
			}
			// Missing components have no file identity yet. Also reject
			// case aliases on volumes that preserve their spelling.
			parent, child := strings.ToLower(pair[0]), strings.ToLower(pair[1])
			if inside || parent == child || strings.HasPrefix(child, parent+string(filepath.Separator)) {
				return home.Layout{}, fmt.Errorf("demo directory %q overlaps a protected Docbank directory", target)
			}
		}
	}
	return home.Layout{Root: target}, nil
}

// Inspect each component before descending. Cleaning the whole path first
// could hide a link followed by ".." or turn a link with a trailing slash
// into its target. Never probe a Windows network share or device namespace.
func demoDirectory(ctx context.Context, path string) (string, error) {
	volume := filepath.VolumeName(path)
	if strings.HasPrefix(volume, "\\") || volume != "" && !filepath.IsAbs(path) {
		return "", errors.New("demo requires a local directory")
	}
	base := volume + string(filepath.Separator)
	if !filepath.IsAbs(path) {
		var err error
		base, err = os.Getwd()
		if err != nil {
			return "", fmt.Errorf("locating working directory: %w", err)
		}
	}
	parts := strings.Split(strings.TrimRight(path[len(volume):], string(filepath.Separator)), string(filepath.Separator))
	for i, part := range parts {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		if part == "" || part == "." {
			continue
		}
		base = filepath.Join(base, part)
		// macOS exposes its system temporary directories via these links.
		if runtime.GOOS == "darwin" && (base == "/var" || base == "/tmp") && i < len(parts)-1 {
			base = "/private" + base
		}
		info, err := os.Lstat(base)
		if errors.Is(err, os.ErrNotExist) {
			// The normal vault initializer can create every missing ancestor.
			// A demo may only create the selected directory itself.
			if i != len(parts)-1 {
				return "", fmt.Errorf("demo parent directory must already exist: %q", base)
			}
			break
		}
		if err != nil {
			return "", fmt.Errorf("checking demo path: %w", err)
		}
		if demoFileType(info) != os.ModeDir {
			return "", fmt.Errorf("demo requires a real directory: %q", base)
		}
	}
	return home.CanonicalRoot(path)
}

func checkEmptyDemo(ctx context.Context, root *os.Root) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	dir, err := root.Open(".")
	if err != nil {
		return fmt.Errorf("opening demo directory: %w", err)
	}
	defer func() { _ = dir.Close() }()
	names, err := dir.Readdirnames(2)
	if err != nil && !errors.Is(err, io.EOF) {
		return fmt.Errorf("reading demo directory: %w", err)
	}
	if len(names) == 0 {
		return nil
	}
	// Windows cannot remove the open lock. A crash after deleting the
	// marker may therefore leave this one file behind.
	if len(names) == 1 && names[0] == "vault.lock" {
		info, err := root.Lstat(names[0])
		if err == nil && demoFileType(info) == 0 && info.Size() == 0 {
			return nil
		}
	}
	return usageError(fmt.Errorf("demo directory %q must be empty", root.Name()))
}

func prepareDemo(ctx context.Context, layout home.Layout) (retErr error) {
	// Never create a lock leaf in a directory we would refuse.
	existing, err := fslink.OpenRoot(layout.Root)
	if err == nil {
		err = checkEmptyDemo(ctx, existing)
		_ = existing.Close()
		if err != nil {
			return err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return usageError(fmt.Errorf("opening demo directory: %w", err))
	}
	root, lock, err := layout.OpenAndLockExclusive()
	if err != nil {
		return err
	}
	defer func() { retErr = errors.Join(retErr, lock.Release(), root.Close()) }()
	if err := checkEmptyDemo(ctx, root); err != nil {
		return err
	}
	if err := atomicfile.WriteNew(filepath.Join(layout.Root, demoMarker), []byte("{\"format\":1}\n"), atomicfile.WithPrivate()); err != nil {
		return fmt.Errorf("marking demo: %w", err)
	}
	if err := atomicfile.WriteNew(filepath.Join(layout.Root, "config.toml"), []byte(demoConfig), atomicfile.WithPrivate()); err != nil {
		return fmt.Errorf("writing demo configuration: %w", err)
	}
	return nil
}

// Allow only OS bootstrap variables and the ordinary ownership registry.
// Provider bindings can name arbitrary variables, including non-DOCBANK keys.
func demoDaemonEnv(base []string, layout home.Layout) []string {
	env := []string{"DOCBANK_DEMO_ISOLATED=1", telemetry.EnabledEnv + "=0", "HOME=" + layout.Root, "USERPROFILE=" + layout.Root,
		"TMPDIR=" + layout.BlobTmpDir(), "TEMP=" + layout.BlobTmpDir(), "TMP=" + layout.BlobTmpDir()}
	for _, entry := range base {
		key, _, _ := strings.Cut(entry, "=")
		switch strings.ToUpper(key) {
		case "DOCBANK_LOCK_DIR", "SYSTEMROOT", "WINDIR":
			env = append(env, entry)
		}
	}
	return env
}

func createDemo(ctx context.Context, layout home.Layout, asJSON bool, out io.Writer) (retErr error) {
	c, stop, err := daemonconn.EnsureAt(ctx, layout.Root, demoDaemonEnv(os.Environ(), layout))
	if err != nil {
		return err
	}
	defer func() {
		_ = c.Close()
		if retErr != nil {
			retErr = errors.Join(retErr, stop(context.WithoutCancel(ctx)))
		}
	}()
	tour, err := seedDemo(ctx, c, layout.Root)
	if err != nil {
		return fmt.Errorf("seeding demo: %w", err)
	}
	if asJSON {
		return writeCLIJSON(out, tour)
	}
	var text strings.Builder
	_, _ = fmt.Fprintf(&text, "Created %d live documents in %s.\n", tour.Documents, tour.Home)
	text.WriteString("Keep other DOCBANK_* settings unset for the tour. After daemon stop, a data command starts a new daemon with your shell settings.\n\n")
	for _, args := range tour.Commands {
		_, _ = fmt.Fprintln(&text, demoCommand(tour.Home, args))
	}
	if _, err := io.WriteString(out, text.String()); err != nil {
		return fmt.Errorf("writing demo tour: %w", err)
	}
	return nil
}

func seedDemo(ctx context.Context, c *daemonconn.Connection, dir string) (demoTour, error) {
	const folder = "/survey"
	parent, err := c.MkdirPath(ctx, folder)
	if err != nil {
		return demoTour{}, err
	}
	files, err := demoFiles.ReadDir("demo_data")
	if err != nil {
		return demoTour{}, fmt.Errorf("listing demo data: %w", err)
	}
	var duplicate string
	for _, file := range files {
		name := file.Name()
		if name == "brief-revised.md" {
			continue
		}
		data, err := demoFiles.ReadFile("demo_data/" + name)
		if err != nil {
			return demoTour{}, fmt.Errorf("reading %s: %w", name, err)
		}
		contentType := ingest.DetectMIME(name, data)
		hash := fmt.Sprintf("%x", sha256.Sum256(data))
		receipt, err := c.Upload(ctx, parent.ID, name, contentType, hash, int64(len(data)), bytes.NewReader(data))
		if err != nil {
			return demoTour{}, fmt.Errorf("uploading %s: %w", name, err)
		}
		switch name {
		case "checklist.txt":
			duplicate = receipt.ComputedHash
		case "brief.md":
			revision, err := demoFiles.ReadFile("demo_data/brief-revised.md")
			if err != nil {
				return demoTour{}, fmt.Errorf("reading revised brief: %w", err)
			}
			if _, err := c.ReplaceContent(ctx, receipt.Node.ID, receipt.Node.Revision, contentType,
				fmt.Sprintf("%x", sha256.Sum256(revision)), int64(len(revision)), bytes.NewReader(revision)); err != nil {
				return demoTour{}, err
			}
		}
	}
	for _, item := range []struct{ tag, name string }{{"fieldwork", "brief.md"}, {"observations", "counts.json"}} {
		tag, err := c.CreateTag(ctx, item.tag)
		if err != nil {
			return demoTour{}, err
		}
		if _, err := c.AssignTagPath(ctx, tag.ID, folder+"/"+item.name); err != nil {
			return demoTour{}, err
		}
	}
	if _, err := c.API().TrashPath(ctx, &apiclient.TrashPathRequestOptions{Body: &apiclient.TrashPathBody{Path: folder + "/draft.txt"}}); err != nil {
		return demoTour{}, err
	}
	info, err := c.API().VaultInfo(ctx)
	if err != nil {
		return demoTour{}, err
	}
	return demoTour{Home: dir, VaultID: info.VaultID, Documents: info.LiveFiles, Commands: [][]string{
		{"vault", "info"}, {"document", "tree"}, {"document", "versions", listCommand, folder + "/brief.md"},
		{"document", "refs", duplicate}, {"tag", listCommand}, {"trash", listCommand}, {"vault", "verify"}, {"daemon", "stop"},
	}}, nil
}
