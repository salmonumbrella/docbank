package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json/v2"
	"io/fs"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/kit/fslink"
	"go.kenn.io/kit/telemetry/posthog"

	"go.kenn.io/docbank/internal/daemonconn"
	"go.kenn.io/docbank/internal/home"
)

type demoFixture struct {
	bin, user, current, dir, registry string
}

func newDemoFixture(t *testing.T) demoFixture {
	t.Helper()
	base := t.TempDir()
	f := demoFixture{bin: buildDocbank(t), user: base, current: filepath.Join(base, "current"),
		dir: filepath.Join(base, "club's demo"), registry: filepath.Join(base, "locks")}
	t.Setenv("DOCBANK_LOCK_DIR", f.registry)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), 30*time.Second)
		defer cancel()
		_, err := daemonconn.Stop(ctx, f.dir)
		assert.NoError(t, err)
		assert.NoDirExists(t, filepath.Join(base, ".docbank"))
		assert.NoDirExists(t, f.current)
		assert.NoDirExists(t, filepath.Join(base, "settings"))
	})
	return f
}

func (f demoFixture) run(t *testing.T, want int, args ...string) (string, string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, f.bin, args...)
	cmd.Env = []string{"HOME=" + f.user, "USERPROFILE=" + f.user, "DOCBANK_LOCK_DIR=" + f.registry,
		"DOCBANK_TELEMETRY_ENABLED=0", "PATH=" + os.Getenv("PATH"), "TMPDIR=" + f.user, "TEMP=" + f.user, "TMP=" + f.user}
	if args[0] == "demo" {
		cmd.Env = append(cmd.Env, "DOCBANK_HOME="+f.current, "DOCBANK_API_KEY=synthetic-demo-secret",
			"DOCBANK_MCP_HTTP_TOKEN=synthetic-demo-token", "DOCBANK_MCP_HTTP_ENABLED=true",
			"DOCBANK_BIND_ADDR=192.0.2.1", "DOCBANK_API_PORT=invalid", "DOCBANK_ALLOWED_HOSTS=invalid",
			"DOCBANK_CONFIG_HOME="+filepath.Join(f.user, "settings"), "DOCBANK_TELEMETRY_ENABLED=1")
	} else {
		cmd.Env = append(cmd.Env, "DOCBANK_HOME="+f.dir)
	}
	var out, diag bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &diag
	err := cmd.Run()
	require.NoError(t, ctx.Err(), "command %v", args)
	if want == 0 {
		require.NoError(t, err, "%v: %s", args, diag.String())
	} else {
		require.Error(t, err)
		require.Equal(t, want, cmd.ProcessState.ExitCode(), "%v: %s", args, diag.String())
	}
	return out.String(), diag.String()
}

func (f demoFixture) create(t *testing.T, flags ...string) demoTour {
	t.Helper()
	out, diag := f.run(t, exitSuccess, append([]string{"demo", f.dir, "--json"}, flags...)...)
	if len(flags) > 0 {
		assert.Contains(t, diag, "Deleting")
	}
	var tour demoTour
	require.NoError(t, json.Unmarshal([]byte(out), &tour))
	path, err := home.CanonicalRoot(f.dir)
	require.NoError(t, err)
	require.Equal(t, path, tour.Home)
	require.NotEmpty(t, tour.VaultID)
	require.EqualValues(t, 19, tour.Documents)
	return tour
}

func TestDemoTour(t *testing.T) {
	f := newDemoFixture(t)
	tour := f.create(t)
	config, err := os.ReadFile(filepath.Join(f.dir, "config.toml"))
	require.NoError(t, err)
	assert.Equal(t, demoConfig, string(config))
	record, _, found, err := daemonconn.Find(t.Context(), f.dir)
	require.NoError(t, err)
	require.True(t, found)
	host, _, err := net.SplitHostPort(record.Address)
	require.NoError(t, err)
	assert.Equal(t, "127.0.0.1", host)
	assert.NotEmpty(t, record.Metadata["api_key"])
	assert.NotEqual(t, "synthetic-demo-secret", record.Metadata["api_key"])
	status, _ := postDaemonMCP(t, "http://"+record.Address+"/mcp", record.Address, "synthetic-demo-token", "server/discover")
	assert.NotEqual(t, http.StatusOK, status)
	assert.NoFileExists(t, filepath.Join(f.dir, posthog.InstallFileName))
	_, diag := f.run(t, exitBusy, "demo", f.dir, "--reset")
	require.Contains(t, diag, "daemon stop")
	_, diag = f.run(t, exitBusy, "demo", f.dir, "--reset", "--confirm-reset", "invalid")
	require.Contains(t, diag, "daemon stop")
	again, _, found, err := daemonconn.Find(t.Context(), f.dir)
	require.NoError(t, err)
	require.True(t, found)
	assert.Equal(t, record.PID, again.PID)

	require.NotEmpty(t, tour.Commands)
	assert.Equal(t, []string{"daemon", "stop"}, tour.Commands[len(tour.Commands)-1])
	var refs, verified bool
	for _, args := range tour.Commands {
		path := "docbank " + strings.Join(args, " ")
		cmd, _, err := rootCmd.Find(args)
		require.NoError(t, err)
		if path != "docbank daemon stop" {
			require.Contains(t, []string{"read", "introspect"}, commandEffects[cmd.CommandPath()].operation, path)
		}
		assert.NotEqual(t, "provider", args[0])
		out, _ := f.run(t, 0, args...)
		switch cmd.CommandPath() {
		case "docbank document refs":
			refs = true
			assert.Contains(t, out, "/survey/checklist.txt")
			assert.Contains(t, out, "/survey/checklist-copy.txt")
		case "docbank vault verify":
			verified = true
			assert.Contains(t, out, "0 problem(s)")
		case "docbank tag list":
			assert.Contains(t, out, "fieldwork")
			assert.Contains(t, out, "observations")
		case "docbank vault info":
			assert.Contains(t, out, "21 version(s)")
			assert.Contains(t, out, "trash: 1 node(s)")
		}
	}
	require.True(t, refs && verified)
	records, err := daemonconn.RuntimeStore(f.dir).List()
	require.NoError(t, err)
	assert.Empty(t, records)
	out, _ := f.run(t, 0, "vault", "info")
	assert.Contains(t, out, tour.VaultID)
	f.run(t, 0, "daemon", "stop")
}

func TestDemoDaemonEnv(t *testing.T) {
	layout := home.Layout{Root: t.TempDir()}
	env := demoDaemonEnv([]string{"DOCBANK_API_KEY=synthetic", "docbank_mcp_http_enabled=true", "Docbank_Lock_Dir=locks",
		"DOCBANK_TELEMETRY_ENABLED=1", "SOME_PROVIDER_KEY=synthetic", "HTTP_PROXY=http://example.invalid", "HOME=outside"}, layout)
	assert.Contains(t, env, "Docbank_Lock_Dir=locks")
	assert.Contains(t, env, "DOCBANK_TELEMETRY_ENABLED=0")
	assert.Contains(t, env, "HOME="+layout.Root)
	for _, entry := range env {
		key, _, _ := strings.Cut(entry, "=")
		assert.Contains(t, []string{"DOCBANK_DEMO_ISOLATED", "DOCBANK_TELEMETRY_ENABLED", "DOCBANK_LOCK_DIR", "HOME", "USERPROFILE", "TMPDIR", "TEMP", "TMP"}, strings.ToUpper(key))
	}
}

// Include links themselves without reading their targets.
func demoSnapshot(t *testing.T, dir string) map[string][sha256.Size]byte {
	t.Helper()
	files := make(map[string][sha256.Size]byte)
	require.NoError(t, filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		var data []byte
		if entry.Type().IsRegular() {
			data, err = os.ReadFile(path)
		}
		files[path] = sha256.Sum256(data)
		return err
	}))
	return files
}

func demoResetDigest(t *testing.T, diagnostic string) string {
	t.Helper()
	match := regexp.MustCompile(`Digest: ([0-9a-f]{64})`).FindStringSubmatch(diagnostic)
	require.Len(t, match, 2, diagnostic)
	return match[1]
}

func TestDemoReset(t *testing.T) {
	for _, change := range []string{"pristine", "document", "trash", "tag", "config"} {
		t.Run(change, func(t *testing.T) {
			f := newDemoFixture(t)
			first := f.create(t)
			switch change {
			case "document":
				source := writeSourceFile(t, "added.txt", "a new observation")
				f.run(t, 0, "document", "add", source, "--dest", "/survey")
			case "tag":
				f.run(t, 0, "tag", "create", "additional")
			case "trash":
				f.run(t, 0, "document", "remove", "/survey/log.md")
			}
			f.run(t, 0, "daemon", "stop")
			if change == "config" {
				require.NoError(t, os.WriteFile(filepath.Join(f.dir, "config.toml"), []byte(demoConfig+"\n# added setting\n"), 0o600))
			}
			before := demoSnapshot(t, f.dir)
			_, diag := f.run(t, exitUsage, "demo", f.dir, "--reset")
			for _, line := range []string{"config.toml", "blobs", "docbank.db", demoMarker, "Total", "Everything under", "documents, tags and settings"} {
				assert.Contains(t, diag, line)
			}
			if change == "document" {
				assert.Contains(t, diag, "/survey/added.txt")
			}
			if change == "tag" {
				assert.Contains(t, diag, "additional")
			}
			if change == "config" {
				assert.Contains(t, diag, "config.toml changed")
			} else {
				_, _, found, err := daemonconn.Find(t.Context(), f.dir)
				require.NoError(t, err)
				assert.False(t, found, "preview daemon must stop")
			}
			require.Equal(t, before, demoSnapshot(t, f.dir), "preview must leave the demo unchanged")
			if change == "config" {
				f.run(t, exitUsage, "demo", f.dir, "--reset", "--confirm-reset", "invalid")
				require.NoError(t, os.WriteFile(filepath.Join(f.dir, "config.toml"), []byte(demoConfig), 0o600))
				_, diag = f.run(t, exitUsage, "demo", f.dir, "--reset")
			}
			digest := demoResetDigest(t, diag)
			f.run(t, exitUsage, "demo", f.dir, "--reset", "--confirm-reset", strings.Repeat("0", 64))
			second := f.create(t, "--reset", "--confirm-reset", digest)
			assert.NotEqual(t, first.VaultID, second.VaultID)
			assert.Equal(t, first.Commands, second.Commands)
			config, err := os.ReadFile(filepath.Join(f.dir, "config.toml"))
			require.NoError(t, err)
			assert.Equal(t, demoConfig, string(config))
			tags, _ := f.run(t, 0, "tag", listCommand)
			assert.NotContains(t, tags, "additional")
			f.run(t, 0, "vault", "verify")
			f.run(t, 0, "daemon", "stop")
		})
	}
}

func TestDemoResetStaleDigest(t *testing.T) {
	f := newDemoFixture(t)
	f.create(t)
	f.run(t, 0, "daemon", "stop")
	_, preview := f.run(t, exitUsage, "demo", f.dir, "--reset")
	digest := demoResetDigest(t, preview)
	// New logical work after preview must invalidate the confirmation.
	source := writeSourceFile(t, "new-work.txt", "synthetic new work")
	f.run(t, 0, "document", "add", source, "--dest", "/survey")
	f.run(t, 0, "tag", "create", "new-tag")
	f.run(t, 0, "daemon", "stop")
	_, diag := f.run(t, exitUsage, "demo", f.dir, "--reset", "--confirm-reset", digest)
	require.Contains(t, diag, "digest does not match")
	_, preview = f.run(t, exitUsage, "demo", f.dir, "--reset")
	require.Contains(t, preview, "/survey/new-work.txt")
	require.Contains(t, preview, "new-tag")
	digest = demoResetDigest(t, preview)
	configPath := filepath.Join(f.dir, "config.toml")
	require.NoError(t, os.Remove(configPath))
	_, diag = f.run(t, exitUsage, "demo", f.dir, "--reset", "--confirm-reset", digest)
	require.Contains(t, diag, "config.toml changed or missing")
	require.NoError(t, os.WriteFile(configPath, []byte(demoConfig), 0o600))
	// A changed byte in an otherwise recognized file also invalidates it.
	path := filepath.Join(f.dir, "logs", "tamper.txt")
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
	require.NoError(t, os.WriteFile(path, []byte("original"), 0o600))
	_, preview = f.run(t, exitUsage, "demo", f.dir, "--reset")
	digest = demoResetDigest(t, preview)
	require.NoError(t, os.WriteFile(path, []byte("tampered"), 0o600))
	_, diag = f.run(t, exitUsage, "demo", f.dir, "--reset", "--confirm-reset", digest)
	require.Contains(t, diag, "digest does not match")
	_, preview = f.run(t, exitUsage, "demo", f.dir, "--reset")
	f.create(t, "--reset", "--confirm-reset", demoResetDigest(t, preview))
	f.run(t, 0, "daemon", "stop")
}

func TestDemoResetChangedDuringPreview(t *testing.T) {
	f := newDemoFixture(t)
	f.create(t)
	f.run(t, 0, "daemon", "stop")
	path := filepath.Join(f.dir, "logs", "user-file.txt")
	require.NoError(t, os.WriteFile(path, []byte("before"), 0o600))
	var out bytes.Buffer
	err := resetDemoWithInventory(t.Context(), home.Layout{Root: f.dir}, "", &out, func(_ context.Context, _ home.Layout) (string, error) {
		if err := os.WriteFile(path, []byte("after"), 0o600); err != nil {
			return "", err
		}
		return "Live documents:\n", nil
	})
	require.ErrorContains(t, err, "demo changed during preview, run it again")
	assert.NotContains(t, err.Error(), "--confirm-reset")
	assert.Empty(t, out.String())
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, "after", string(data))
}

func TestDemoRefusesUnsafeHomes(t *testing.T) {
	f := newDemoFixture(t)
	standard := filepath.Join(f.user, ".docbank")
	for _, dir := range []string{standard, f.current, f.user, filepath.Join(standard, "nested"), filepath.Join(f.current, "nested"), filepath.Join(f.user, "CURRENT"), f.registry} {
		f.run(t, exitUsage, "demo", dir)
		f.run(t, exitUsage, "demo", dir, "--reset", "--confirm-reset", "invalid")
	}
	f.run(t, exitUsage, "demo", f.dir, "--confirm-reset", "invalid")
	f.run(t, exitUsage, "demo", filepath.Join(f.dir, "missing-parent"))
	require.NoDirExists(t, f.dir)
	file := writeSourceFile(t, "existing", "retained")
	f.run(t, exitUsage, "demo", file)
	f.run(t, exitUsage, "demo", filepath.Dir(file))
	require.FileExists(t, file)
	require.NoFileExists(t, filepath.Join(filepath.Dir(file), "vault.lock"))
	alias := filepath.Join(t.TempDir(), "alias")
	if _, err := fslink.LinkDir(f.user, alias); err != nil {
		t.Skipf("directory links unavailable: %v", err)
	}
	f.run(t, exitUsage, "demo", filepath.Join(alias, "current", "nested"))
	f.run(t, exitUsage, "demo", filepath.Join(alias, "new-demo"))
	require.NoDirExists(t, filepath.Join(f.user, "new-demo"))
	f.run(t, exitUsage, "demo", alias+string(filepath.Separator))
}

func TestDemoRefusesUnrecognizedReset(t *testing.T) {
	for _, name := range []string{"missing", "marker-dir", "unknown-format", "large-marker", "marker-link", "stray-file", "stray-dir", "nested-link", "root-link", "junction", "top-link", "lock-link", "wrong-kind"} {
		t.Run(name, func(t *testing.T) {
			f := newDemoFixture(t)
			require.NoError(t, os.Mkdir(f.dir, 0o700))
			target := writeSourceFile(t, "outside", "keep this")
			marker := filepath.Join(f.dir, demoMarker)
			require.NoError(t, os.WriteFile(marker, []byte(`{"format":1}`), 0o600))
			path := f.dir
			want := demoMarker
			switch name {
			case "missing":
				require.NoError(t, os.Remove(marker))
			case "marker-dir":
				require.NoError(t, os.Remove(marker))
				require.NoError(t, os.Mkdir(marker, 0o700))
			case "unknown-format":
				require.NoError(t, os.WriteFile(marker, []byte(`{"format":2}`), 0o600))
			case "large-marker":
				require.NoError(t, os.WriteFile(marker, bytes.Repeat([]byte("x"), maxDemoMarkerBytes+1), 0o600))
			case "stray-file", "wrong-kind":
				want = "unexpected.txt"
				if name == "wrong-kind" {
					want = "blobs"
				}
				require.NoError(t, os.WriteFile(filepath.Join(f.dir, want), []byte("unrecognized"), 0o600))

			case "stray-dir":
				want = "extra"
				require.NoError(t, os.Mkdir(filepath.Join(f.dir, want), 0o700))
			case "root-link":
				want = "alias"
				path = filepath.Join(f.user, want)
				if _, err := fslink.LinkDir(f.dir, path); err != nil {
					t.Skipf("directory links unavailable: %v", err)
				}
				f.run(t, exitUsage, "demo", path)
			case "junction":
				if runtime.GOOS != "windows" {
					t.Skip("Windows junction")
				}
				want = "blobs"
				require.NoError(t, fslink.CreateJunction(filepath.Dir(target), filepath.Join(f.dir, want)))
			default:
				want = "linked"
				link := filepath.Join(f.dir, want)
				switch name {
				case "nested-link":
					require.NoError(t, os.Mkdir(filepath.Join(f.dir, "blobs"), 0o700))
					link = filepath.Join(f.dir, "blobs", want)
				case "marker-link":
					want, link = demoMarker, marker
					require.NoError(t, os.Remove(marker))
				case "lock-link":
					want = "vault.lock"
					link = filepath.Join(f.dir, want)
				}
				if err := os.Symlink(target, link); err != nil {
					t.Skipf("symlinks unavailable: %v", err)
				}
			}
			before := demoSnapshot(t, f.dir)
			_, diag := f.run(t, exitUsage, "demo", path, "--reset", "--confirm-reset", "invalid")
			assert.Contains(t, diag, want)
			require.Equal(t, before, demoSnapshot(t, f.dir))
			data, err := os.ReadFile(target)
			require.NoError(t, err)
			assert.Equal(t, "keep this", string(data))
		})
	}
}

func TestDemoInterruptedAndLocked(t *testing.T) {
	f := newDemoFixture(t)
	require.NoError(t, os.Mkdir(f.dir, 0o700))
	layout := home.Layout{Root: f.dir}
	lock, err := layout.TryLockExclusive()
	require.NoError(t, err)
	defer func() { _ = lock.Release() }()
	f.run(t, exitBusy, "demo", f.dir)
	require.NoError(t, os.WriteFile(filepath.Join(f.dir, demoMarker), []byte(`{"format":1}`), 0o600))
	f.run(t, exitBusy, "demo", f.dir, "--reset")
	f.run(t, exitBusy, "demo", f.dir, "--reset", "--confirm-reset", "invalid")
	require.NoError(t, lock.Release())
	require.NoError(t, os.WriteFile(filepath.Join(f.dir, "config.toml"), []byte(demoConfig), 0o600))
	_, diag := f.run(t, exitUsage, "demo", f.dir, "--reset")
	f.create(t, "--reset", "--confirm-reset", demoResetDigest(t, diag))
	f.run(t, 0, "daemon", "stop")
}

func TestDemoLoneLock(t *testing.T) {
	f := newDemoFixture(t)
	require.NoError(t, os.Mkdir(f.dir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(f.dir, "vault.lock"), nil, 0o600))
	out, _ := f.run(t, 0, "demo", f.dir)
	assert.Contains(t, out, "DOCBANK_HOME=")
	assert.Contains(t, out, "document refs")
	dir, err := home.CanonicalRoot(f.dir)
	require.NoError(t, err)
	assert.True(t, strings.HasSuffix(out, demoCommand(dir, []string{"daemon", "stop"})+"\n"))
	f.run(t, 0, "daemon", "stop")
}
