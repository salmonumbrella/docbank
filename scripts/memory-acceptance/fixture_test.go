//go:build memory_acceptance

// Package acceptance exercises the two real CLI processes without importing
// either application. Only explicitly supplied local executables are used.
package acceptance

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"
)

const (
	vaultMessage    = "receipt vault does not match the selected vault"
	conflictMessage = "this key already identifies a different Memory hold request"
)

var (
	docbankBin = flag.String("docbank-bin", "", "absolute path to the approved Docbank executable")
	kataBin    = flag.String("kata-bin", "", "absolute path to the approved Kata executable")
)

const kataConfig = `autostart = false
[docbank]
local = true
folder = "/kata"
`

type rig struct {
	// Only the observer sees the discarded replies. Recovery reads the journal.
	lostHoldID, lostLinkID                 string
	t                                      *testing.T
	root, home, vaultID, collection, issue string
	project                                int64
	docbank, tracker                       *exec.Cmd
	life                                   context.Context
}

func newRig(ctx context.Context, t *testing.T) *rig {
	t.Helper()
	// Keep local Unix socket paths short, including during nested subtests.
	parent := "/tmp"
	if runtime.GOOS == "windows" {
		parent = os.TempDir()
	}
	dir, err := os.MkdirTemp(parent, "ma-")
	check(t, err)
	t.Cleanup(func() { check(t, os.RemoveAll(dir)) })
	root, err := filepath.EvalSymlinks(dir)
	check(t, err)
	r := &rig{t: t, root: root, home: filepath.Join(root, "docbank")}
	// The testing package cancels t.Context before it runs Cleanup. Give
	// foreground children a bounded lifetime independent of that cancellation
	// and reserve time for shutdown before go test panics at its own timeout.
	deadline := time.Now().Add(10 * time.Minute)
	if limit, ok := t.Deadline(); ok && limit.Add(-30*time.Second).Before(deadline) {
		deadline = limit.Add(-30 * time.Second)
	}
	if !time.Now().Before(deadline) {
		t.Fatal("insufficient time for safe daemon cleanup")
	}
	// Unix daemon groups do not receive the terminal's interrupt directly.
	signalCtx, stopSignals := signal.NotifyContext(context.WithoutCancel(ctx), os.Interrupt, syscall.SIGTERM)
	life, cancel := context.WithDeadline(signalCtx, deadline)
	r.life = life
	t.Cleanup(func() {
		defer stopSignals()
		defer cancel()
		cleanup, end := context.WithTimeout(context.WithoutCancel(ctx), 24*time.Second)
		defer end()
		r.stop(cleanup)
	})
	for _, name := range []string{"bin", "empty", "workspace", "writer/runbooks", "source/runbooks", "recovery", "home", "tmp", "docbank", "providers", "kata", "config", "cache", "data", "state", "runtime"} {
		check(t, os.MkdirAll(r.path(name), 0700))
	}
	for d := r.root; ; d = filepath.Dir(d) {
		for _, name := range []string{".kata.toml", ".kata.local.toml", ".git"} {
			if _, err := os.Lstat(filepath.Join(d, name)); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("unsafe ancestor workspace binding")
			}
		}
		if filepath.Dir(d) == d {
			break
		}
	}
	check(t, copyTool(ctx, *docbankBin, r.tool("docbank")))
	check(t, os.WriteFile(r.path("docbank/config.toml"), nil, 0600))
	return r
}

func start(ctx context.Context, t *testing.T) *rig {
	t.Helper()
	r := newRig(ctx, t)
	check(t, copyTool(ctx, *kataBin, r.tool("kata")))
	check(t, os.WriteFile(r.path("kata/config.toml"), []byte(kataConfig), 0600))

	check(t, r.launch(ctx))
	_, err := r.kata(ctx, "init", "--project", "proof")
	check(t, err)
	var created struct {
		Issue issueState `json:"issue"`
	}
	check(t, readJSON(ctx, r.kata, &created, "create", "Verify restore"))
	r.issue = created.Issue.UID
	r.project = created.Issue.ProjectID
	if r.issue == "" || r.project <= 0 {
		t.Fatal("no synthetic issue identity")
	}
	return r
}

type issueState struct {
	UID          string `json:"uid"`
	ProjectID    int64  `json:"project_id"`
	Revision     int64  `json:"revision"`
	Status       string `json:"status"`
	ClosedReason string `json:"closed_reason"`
}

func check(t *testing.T, err error) {
	t.Helper()
	if err == nil {
		return
	}
	if e, ok := errors.AsType[*os.PathError](err); ok {
		t.Fatalf("fixture %s: %v", e.Op, e.Err)
	}
	if e, ok := errors.AsType[*os.LinkError](err); ok {
		t.Fatalf("fixture %s: %v", e.Op, e.Err)
	}
	t.Fatal(err)
}

func (r *rig) path(relative string) string { return filepath.Join(r.root, relative) }
func (r *rig) tool(name string) string {
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	return r.path("bin/" + name)
}

func copyTool(ctx context.Context, src, dst string) error {
	if !filepath.IsAbs(src) {
		return fmt.Errorf("supply absolute -%s-bin path", filepath.Base(dst))
	}
	info, err := os.Lstat(src)
	if err != nil || !info.Mode().IsRegular() || (runtime.GOOS != "windows" && info.Mode().Perm()&0111 == 0) {
		return fmt.Errorf("expected regular executable for %s", filepath.Base(dst))
	}
	f, err := os.Open(src)
	if err != nil {
		return err
	}
	defer f.Close()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0700)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, f)
	return errors.Join(err, out.Close(), ctx.Err())
}

func (r *rig) env() []string {
	return []string{
		"PATH=" + r.path("empty"), "HOME=" + r.path("home"), "TMPDIR=" + r.path("tmp"),
		"XDG_CONFIG_HOME=" + r.path("config"), "XDG_DATA_HOME=" + r.path("data"),
		"XDG_STATE_HOME=" + r.path("state"), "XDG_CACHE_HOME=" + r.path("cache"),
		"XDG_RUNTIME_DIR=" + r.path("runtime"), "DOCBANK_HOME=" + r.home,
		"DOCBANK_CONFIG_HOME=" + r.path("providers"), "KATA_HOME=" + r.path("kata"),
		"KATA_DB=" + r.path("kata/kata.db"), "KATA_AUTHOR=fixture", "KATA_CLOSE_TRANSCRIPT_ENABLED=false",
		"KATA_MCP_ENABLED=false", "TELEMETRY_ENABLED=0", "GOMAXPROCS=2",
	}
}

func (r *rig) command(ctx context.Context, tool string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, r.tool(tool), args...)
	isolateCommand(cmd)
	cmd.Env = r.env()
	cmd.Dir = r.path("workspace")
	cmd.WaitDelay = 3 * time.Second
	return cmd
}

type command func(context.Context, ...string) ([]byte, error)

func readJSON(ctx context.Context, run command, out any, args ...string) error {
	data, err := run(ctx, append(args, "--json")...)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("%s: invalid JSON response: %w", args[0], err)
	}
	return nil
}

func (r *rig) run(ctx context.Context, tool string, args ...string) ([]byte, error) {
	deadline := time.Now().Add(55 * time.Second)
	if limit, ok := r.life.Deadline(); ok && limit.Before(deadline) {
		deadline = limit
	}
	ctx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	cmd := r.command(ctx, tool, args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	data, err := cmd.Output()
	if err != nil {
		// Only print diagnostic categories. CLI output may contain credential hints.
		detail := ""
		for _, code := range []string{"memory_unknown", "memory scan health unknown", "invalid Memory discovery response", "Memory discovery failed", "Memory collection unavailable", "memory_pending", "invalid Memory", "503", vaultMessage, conflictMessage, "attachment_version_mismatch", "docbank_unreachable", "docbank_key_unavailable", "invalid attachment evidence", "revision_conflict", "idempotency_mismatch", "attachment_content_missing", "docbank_not_found", "attachment_invalid", "validation", "conflict", "unknown command", "unknown flag", "invalid configuration"} {
			if bytes.Contains(stderr.Bytes(), []byte(code)) || bytes.Contains(data, []byte(code)) {
				detail = code
				break
			}
		}
		return data, fmt.Errorf("%s %s %s: %w", tool, args[0], detail, err)
	}
	return data, nil
}
func (r *rig) doc(ctx context.Context, args ...string) ([]byte, error) {
	// Discovery by status cannot start Docbank. Data commands can, so
	// reject a missing or replaced foreground daemon before invoking them.
	if !r.ownsDoc(ctx) {
		return nil, errors.New("private Docbank daemon unavailable")
	}
	return r.run(ctx, "docbank", args...)
}
func (r *rig) kata(ctx context.Context, args ...string) ([]byte, error) {
	return r.run(ctx, "kata", append([]string{"--workspace", r.path("workspace")}, args...)...)
}

func (r *rig) launch(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := r.launchDoc(ctx); err != nil {
		return err
	}
	return r.launchKata(ctx)
}

func (r *rig) launchDoc(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if r.docbank != nil {
		return errors.New("Docbank already launched")
	}
	home, err := filepath.EvalSymlinks(r.home)
	if err != nil || home != r.home || filepath.Dir(home) != r.root {
		return errors.New("unsafe vault home")
	}
	cmd := r.command(r.life, "docbank", "daemon", "run")
	if err := cmd.Start(); err != nil {
		return err
	}
	r.docbank = cmd
	if err := await(ctx, r.ownsDoc); err != nil {
		return fmt.Errorf("private Docbank readiness: %w", err)
	}
	var info struct {
		ID   string `json:"vault_id"`
		Path string `json:"vault_path"`
	}
	if err := readJSON(ctx, r.doc, &info, "info"); err != nil {
		return err
	}
	if info.ID == "" || info.Path != r.home || r.vaultID != "" && r.vaultID != info.ID {
		return errors.New("wrong private vault identity")
	}
	r.vaultID = info.ID
	return nil
}

func (r *rig) launchKata(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if r.tracker != nil {
		return errors.New("Kata already launched")
	}
	cmd := r.command(r.life, "kata", "daemon", "start", "--foreground")
	if err := cmd.Start(); err != nil {
		return err
	}
	r.tracker = cmd
	if err := await(ctx, r.ownsKata); err != nil {
		return fmt.Errorf("private Kata readiness: %w", err)
	}
	return nil
}

func await(ctx context.Context, ready func(context.Context) bool) error {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	// External foreground processes publish runtime records asynchronously.
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for ctx.Err() == nil && !ready(ctx) {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
	return ctx.Err()
}

func (r *rig) stop(ctx context.Context) {
	r.t.Helper()
	r.stopChild(ctx, &r.tracker)
	r.stopChild(ctx, &r.docbank)
	// A CLI call can lose the foreground daemon after its identity check
	// and start a replacement. Stop only within this fixture's private home.
	home, err := filepath.EvalSymlinks(r.home)
	if err != nil || home != r.home || filepath.Dir(home) != r.root {
		r.t.Error("unsafe vault home during cleanup")
		return
	}
	cmd := r.command(ctx, "docbank", "daemon", "stop")
	if out, err := cmd.Output(); err != nil || strings.TrimSpace(string(out)) != "no daemon running" {
		r.t.Errorf("unexpected replacement daemon or cleanup failure: %v", err)
	}
}
func (r *rig) stopChild(ctx context.Context, slot **exec.Cmd) {
	r.t.Helper()
	cmd := *slot
	if cmd == nil {
		return
	}
	probe, stopProbe := context.WithTimeout(ctx, 2*time.Second)
	owned := r.ownsDoc
	if slot == &r.tracker {
		owned = r.ownsKata
	}
	if !owned(probe) {
		r.t.Errorf("lost owned %s daemon identity before shutdown", filepath.Base(cmd.Path))
	}
	stopProbe()
	*slot = nil
	// Target the child we started, never a daemon discovered by name.
	_ = interruptChild(cmd)
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	deadline, cancel := context.WithTimeout(ctx, 10*time.Second)
	select {
	case <-deadline.Done():
		_ = cmd.Cancel()
		<-done
		r.t.Errorf("forced shutdown of %s", filepath.Base(cmd.Path))
	case err := <-done:
		if err != nil && !strings.Contains(err.Error(), "signal: interrupt") {
			r.t.Errorf("unexpected %s exit: %v", filepath.Base(cmd.Path), err)
		}
	}
	cancel()
}

func (r *rig) ownsDoc(ctx context.Context) bool {
	if r.docbank == nil {
		return false
	}
	var status struct {
		Running bool `json:"running"`
		PID     int  `json:"pid"`
	}
	// Use the non-starting status command directly for this preflight.
	raw, err := r.run(ctx, "docbank", "daemon", "status", "--json")
	return err == nil && json.Unmarshal(raw, &status) == nil && status.Running && status.PID == r.docbank.Process.Pid
}

func (r *rig) ownsKata(ctx context.Context) bool {
	if r.tracker == nil {
		return false
	}
	var status struct {
		Daemons []struct {
			PID int    `json:"pid"`
			DB  string `json:"db_path"`
		} `json:"daemons"`
	}
	return readJSON(ctx, r.kata, &status, "daemon", "status") == nil && len(status.Daemons) == 1 && status.Daemons[0].PID == r.tracker.Process.Pid && status.Daemons[0].DB == r.path("kata/kata.db")
}
