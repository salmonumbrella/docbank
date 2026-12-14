//go:build memory_acceptance

package acceptance

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/iotest"
)

func TestProofRecovery(t *testing.T) {
	ctx := t.Context()
	r := start(ctx, t)
	p, err := r.handoff(ctx, "")
	check(t, err)
	// Recover the attachment outside the watch while the live file is B.
	dir := r.path("beside-b")
	check(t, os.Mkdir(dir, 0700))
	check(t, publish(ctx, dir, bytes.NewReader(p.Downloaded), p.A))
	live, err := r.doc(ctx, "memory", "read", "--collection", p.B.CollectionID, "--path", note, "--raw")
	check(t, err)
	recovered, err := os.ReadFile(filepath.Join(dir, "restore.md"))
	check(t, err)
	if string(live) != contentB || string(recovered) != contentA {
		t.Fatal("recovery did not preserve both versions")
	}
	got, err := r.recoverHeld(ctx, p)
	check(t, err)
	if !bytes.Equal(got, p.Downloaded) {
		t.Fatal("restored attachment differs")
	}
}

func TestPublish(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	want := receipt{SHA256: digest(contentA), Size: int64(len(contentA))}
	for _, bad := range []string{"# A", contentB, contentA + "!"} {
		if publish(ctx, dir, strings.NewReader(bad), want) == nil {
			t.Fatal("published invalid data")
		}
	}
	if !errors.Is(publish(ctx, dir, iotest.ErrReader(os.ErrNotExist), want), os.ErrNotExist) {
		t.Fatal("missing source error lost")
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if publish(cancelled, dir, strings.NewReader(contentA), want) == nil {
		t.Fatal("published on cancellation")
	}
	entries, err := os.ReadDir(dir)
	check(t, err)
	if len(entries) != 0 {
		t.Fatal("leaked staging file")
	}
	check(t, publish(ctx, dir, strings.NewReader(contentA), want))
	if publish(ctx, dir, strings.NewReader(contentA), want) == nil {
		t.Fatal("overwrote existing file")
	}
}

func publish(ctx context.Context, dir string, src io.Reader, want receipt) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".recover-")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	h := sha256.New()
	n, copyErr := io.Copy(io.MultiWriter(tmp, h), io.LimitReader(src, want.Size+1))
	if err := errors.Join(copyErr, tmp.Close(), ctx.Err()); err != nil {
		return err
	}
	if n != want.Size || fmt.Sprintf("%x", h.Sum(nil)) != want.SHA256 {
		return errors.New("recovery digest mismatch")
	}
	return os.Link(tmp.Name(), filepath.Join(dir, "restore.md"))
}

func (r *rig) release(ctx context.Context, p result) {
	var h hold
	check(r.t, readJSON(ctx, r.doc, &h, "memory", "holds", "release", p.Hold, "--collection", r.collection))
	if h.ID != p.Hold || h.ReleasedAt == nil || h.Observation != p.A {
		r.t.Fatal("incorrect hold release")
	}
}

func (r *rig) prune(ctx context.Context, a receipt, held bool) {
	type version struct {
		ID string `json:"id"`
	}
	for _, run := range []bool{false, true} {
		var report struct {
			Retained   []version `json:"dependency_retained"`
			Candidates []version `json:"candidates"`
			Deleted    int       `json:"deleted_versions"`
			Run        bool      `json:"run"`
		}
		args := []string{"document", "versions", "prune", "id:" + a.node(), "--version", a.ContentVersionID}
		if run {
			args = append(args, "--run")
		}
		check(r.t, readJSON(ctx, r.doc, &report, args...))
		chosen, other := report.Candidates, report.Retained
		if held {
			chosen, other = other, chosen
		}
		if report.Run != run || len(chosen) != 1 || chosen[0].ID != a.ContentVersionID || len(other) != 0 || (report.Deleted == 1) != (run && !held) {
			r.t.Fatal("prune selected wrong history")
		}
	}
	_, err := r.doc(ctx, "vault", "gc")
	check(r.t, err)
	_, err = r.doc(ctx, "vault", "gc", "--run")
	check(r.t, err)
	data, err := r.doc(ctx, "document", "versions", "cat", a.ContentVersionID)
	if held {
		check(r.t, err)
		if digest(string(data)) != a.SHA256 {
			r.t.Fatal("held bytes changed")
		}
	} else if err == nil || len(data) > 0 {
		r.t.Fatal("unheld version survived prune")
	}
}

func (r *rig) recoverHeld(ctx context.Context, p result) ([]byte, error) {
	r.stop(ctx)
	check(r.t, r.launch(ctx))
	check(r.t, r.active(ctx, p))
	if r.state(ctx).Status != "closed" || r.closes(ctx, p) != 1 {
		r.t.Fatal("lost issue after restart")
	}
	second, err := r.createHold(ctx, p.A, p.Key+":second", reason)
	check(r.t, err)
	if second.ID == p.Hold || !validID(second.ID) {
		r.t.Fatal("independent hold not created")
	}
	r.release(ctx, p)
	p.Hold, p.Key = second.ID, second.Key
	check(r.t, r.active(ctx, p))
	r.checkpoint(ctx, "# C\r\n")
	r.prune(ctx, p.A, true)
	r.prune(ctx, p.B, false)

	repo := r.path("backup")
	_, err = r.doc(ctx, "backup", "init", "--repo", repo)
	check(r.t, err)
	var snapshot struct {
		ID string `json:"id"`
	}
	check(r.t, readJSON(ctx, r.doc, &snapshot, "backup", "create", "--repo", repo))
	if !filepath.IsLocal(snapshot.ID) || filepath.Base(snapshot.ID) != snapshot.ID {
		r.t.Fatal("invalid snapshot")
	}
	_, err = r.doc(ctx, "backup", "verify", snapshot.ID, "--repo", repo)
	check(r.t, err)
	damaged := r.path("damaged")
	check(r.t, os.CopyFS(damaged, os.DirFS(repo)))
	manifest := filepath.Join(damaged, "snapshots", snapshot.ID+".mvmanifest")
	f, err := os.OpenFile(manifest, os.O_WRONLY|os.O_TRUNC, 0)
	check(r.t, err)
	check(r.t, f.Close())
	if _, err = r.doc(ctx, "backup", "verify", snapshot.ID, "--repo", damaged); err == nil {
		r.t.Fatal("corrupt backup verified")
	}
	if _, err = r.doc(ctx, "backup", "restore", snapshot.ID, "--repo", damaged, "--target", r.path("broken")); err == nil {
		r.t.Fatal("corrupt backup restored")
	}
	if _, err = os.Stat(r.path("broken/docbank.db")); !errors.Is(err, os.ErrNotExist) {
		r.t.Fatal("partial restore published")
	}

	restored := r.path("restored")
	_, err = r.doc(ctx, "backup", "restore", snapshot.ID, "--repo", repo, "--target", restored)
	check(r.t, err)
	r.stop(ctx)
	// Neither the old catalog nor its watch can help the restored services.
	check(r.t, os.Rename(r.home, r.path("offline-vault")))
	check(r.t, os.Rename(r.path("source"), r.path("offline-source")))
	r.home = restored
	check(r.t, r.launch(ctx))
	var watches struct {
		Items []any `json:"items"`
	}
	check(r.t, readJSON(ctx, r.doc, &watches, "watch", "list"))
	if len(watches.Items) != 0 {
		r.t.Fatal("restored live watch")
	}
	check(r.t, r.verifyVersion(ctx, p.A))
	check(r.t, r.archiveHold(ctx, p))
	r.prune(ctx, p.A, true)
	got := r.download(ctx, p)
	check(r.t, publish(ctx, r.path("recovery"), bytes.NewReader(got), p.A))
	unchanged, err := os.ReadFile(r.path("offline-source/" + note))
	check(r.t, err)
	if string(unchanged) != "# C\r\n" {
		r.t.Fatal("rewrote editor source")
	}
	return os.ReadFile(r.path("recovery/restore.md"))
}

// Detached holds require explicit archive administration after restore.
func (r *rig) archiveHold(ctx context.Context, p result) error {
	var page struct {
		Items []hold `json:"items"`
		Next  string `json:"next_after"`
	}
	if err := readJSON(ctx, r.doc, &page, "memory", "holds", "list", "--collection", r.collection, "--archive-admin"); err != nil {
		return err
	}
	if page.Next != "" || len(page.Items) != 2 {
		return errors.New("lost hold history")
	}
	for _, h := range page.Items {
		if h.ID == p.Hold && h.Key == p.Key && h.Owner == p.Owner && h.Observation == p.A && h.ReleasedAt == nil {
			return nil
		}
	}
	return errors.New("held observation not restored")
}

func TestProofTrash(t *testing.T) {
	ctx := t.Context()
	r := start(ctx, t)
	p, err := r.handoff(ctx, "")
	check(t, err)
	control := r.path("unheld.md")
	check(t, os.WriteFile(control, []byte("unheld"), 0600))
	_, err = r.doc(ctx, "document", "add", control, "--dest", "/control", "--json")
	check(t, err)
	for _, selector := range []string{"id:" + p.A.node(), "/control/unheld.md"} {
		_, err = r.doc(ctx, "document", "remove", selector)
		check(t, err)
	}
	for _, run := range []bool{false, true} {
		args := []string{"trash", "empty"}
		if run {
			args = append(args, "--run")
		}
		var report struct {
			Retained   int `json:"retained_roots"`
			Candidates int `json:"candidate_roots"`
			Deleted    int `json:"deleted"`
		}
		check(t, readJSON(ctx, r.doc, &report, args...))
		if report.Retained != 1 || report.Candidates != 1 || (report.Deleted == 1) != run {
			t.Fatal("wrong trash selection")
		}
	}
	_, err = r.doc(ctx, "vault", "gc", "--run")
	check(t, err)
	_, err = r.doc(ctx, "document", "restore", "id:"+p.A.node())
	check(t, err)
	r.download(ctx, p)
	r.release(ctx, p)
	if err := r.active(ctx, p); !errors.Is(err, errRejected) {
		t.Fatal("released hold remained active")
	}
	r.download(ctx, p)
	r.prune(ctx, p.A, false)
	if _, err = r.kata(ctx, "docbank", "attachments", "get", r.issue, p.Attachment, "-o", r.path("gone.md")); err == nil {
		t.Fatal("missing historical attachment silently replaced")
	}
	if _, err = os.Stat(r.path("gone.md")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("missing attachment published")
	}
}
