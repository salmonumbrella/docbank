//go:build memory_acceptance

package acceptance

import (
	"archive/tar"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"go.kenn.io/docbank/document"
)

type okfFileState struct {
	Modified time.Time
	Hash     string
}

type okfTree struct {
	Files    map[string]okfFileState
	Versions int
}

// Include the whole fixture, even excluded files and empty directories.
// Never follow the fixture's symlink when hashing regular files.
func (r *rig) okfSnapshot(ctx context.Context) okfTree {
	r.t.Helper()
	tree := okfTree{Files: make(map[string]okfFileState)}
	base := r.path("source")
	err := filepath.WalkDir(base, func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(base, name)
		if err != nil {
			return err
		}
		entry := okfFileState{Modified: info.ModTime()}
		switch {
		case info.Mode().IsRegular():
			body, err := os.ReadFile(name)
			if err != nil {
				return err
			}
			entry.Hash = digest(string(body))
		case info.Mode()&os.ModeSymlink != 0:
			target, err := os.Readlink(name)
			if err != nil {
				return err
			}
			entry.Hash = digest(target)
		case !info.IsDir():
			return errors.New("unexpected file type")
		}
		tree.Files[rel] = entry
		return nil
	})
	if err != nil {
		r.t.Fatal("cannot inventory synthetic source tree")
	}
	var info struct {
		Versions *int `json:"content_versions"`
	}
	check(r.t, readJSON(ctx, r.doc, &info, "vault", "info"))
	if info.Versions == nil {
		r.t.Fatal("missing version count")
	}
	tree.Versions = *info.Versions
	return tree
}

func (r *rig) okfUnchanged(ctx context.Context, before okfTree) {
	r.t.Helper()
	if !reflect.DeepEqual(before, r.okfSnapshot(ctx)) {
		r.t.Fatal("inspection modified the source tree or archive version count")
	}
}

// Prefer an access-time witness. On noatime mounts deny reads at the
// filesystem boundary and verify that control before starting the watcher.
func okfPlainProfiles(t *testing.T) {
	ctx := t.Context()
	r := start(ctx, t)
	denied := r.path("source/private/log.md")
	check(t, os.MkdirAll(filepath.Dir(denied), 0700))
	check(t, os.WriteFile(denied, []byte("## 2026-12-14\n- excluded\n"), 0600))
	old := time.Unix(946684800, 0)
	check(t, os.Chtimes(denied, old, old))
	atime := func() time.Time {
		fi, err := os.Stat(denied)
		check(t, err)
		header, err := tar.FileInfoHeader(fi, "")
		check(t, err)
		return header.AccessTime
	}
	_, err := os.ReadFile(denied)
	check(t, err)
	trackAccess := atime().After(old)
	if trackAccess {
		check(t, os.Chtimes(denied, old, old))
	} else {
		check(t, os.Chmod(denied, 0))
		if _, readErr := os.ReadFile(denied); !errors.Is(readErr, fs.ErrPermission) {
			t.Fatal("excluded fixture can still be read")
		}
		t.Log("access times disabled; verified denied reads and checked inventory exclusion")
	}
	r.enrollWithInterval(ctx, "3s")
	if !trackAccess {
		check(t, os.Chmod(denied, 0600))
	}
	if trackAccess && !atime().Equal(old) {
		t.Fatal("preview or activation read excluded content")
	}

	a := r.checkpointPath(ctx, okfPlain, "paperfinch")
	r.readerReady(ctx, a)
	before := r.okfSnapshot(ctx)
	history := r.readerHistory(ctx, a.Path, a)
	for _, profile := range []string{"curated", "base"} {
		if profile == "base" {
			r.stop(ctx)
			config := r.path("docbank/config.toml")
			data, err := os.ReadFile(config)
			check(t, err)
			data = fmt.Appendf(data, "\n[memory_okf_profile]\n%s = \"base\"\n", r.collection)
			check(t, os.WriteFile(config, data, 0600))
			check(t, r.launch(ctx))
			r.readerReady(ctx, a)
		}
		folder := r.okfValidate(ctx, "--folder", "probe", false)
		if folder.Profile != profile || folder.Plain != 1 || folder.Concepts != 0 {
			t.Fatal("plain folder failed validation")
		}
		fail := profile == "curated"
		page := r.okfValidate(ctx, "--path", a.Path, fail)
		if page.Profile != profile || page.BaseState != "pass" || len(page.Items) != 1 || !sameLoadVersion(page.Items[0].receipt, a) ||
			slices.Contains(page.Items[0].OKF.Findings, "profile.missing_type") != fail {
			t.Fatal("wrong explicit plain-note validation")
		}
		ann := r.okfRead(ctx, a, "paperfinch", false)
		if ann.Profile != "ordinary" || ann.Kind != "untyped" || len(ann.Findings) != 0 ||
			!reflect.DeepEqual(history, r.readerHistory(ctx, a.Path, a)) {
			t.Fatal("explicit validation changed ordinary browsing or history")
		}
		r.okfUnchanged(ctx, before)
	}
}

func (r *rig) okfEdits(ctx context.Context, original receipt) {
	r.t.Helper()
	current := r.okfRead(ctx, original, okfGuide, false)
	if current.Profile != "pass" || current.Kind != "concept" || current.Applicability != "unknown" {
		r.t.Fatalf("unexpected current guide annotation: %+v", current)
	}
	root := r.checkpointPath(ctx, "guide.md", okfGuide)
	sibling := r.checkpointPath(ctx, "probe/sub/guide.md", okfGuide)
	const links = "[Root](/guide.md) [Sibling](./guide.md)\n"
	body := strings.Replace(okfGuide, `"2026-03-08T12:00:00Z"`, "2026-03-08T12:00:00Z", 1) + links
	native := r.checkpointPath(ctx, okfRestore, body)
	r.readerReady(ctx, root, sibling, native)
	before := r.okfSnapshot(ctx)
	if r.okfRead(ctx, native, body, false).Profile != "pass" {
		r.t.Fatal("YAML-native UTC instant failed curated validation")
	}
	page := r.okfLinks(ctx, "from", native, "note")
	if len(page.Items) != 2 || !page.Items[0].matches(body, "[Root](/guide.md)", native, root, "note", "") ||
		!page.Items[1].matches(body, "[Sibling](./guide.md)", native, sibling, "note", "") {
		r.t.Fatal("root-relative and sibling links were conflated")
	}
	r.okfUnchanged(ctx, before)
	previous := native
	for _, tc := range []struct{ body, code string }{
		{strings.Replace(okfGuide, okfDescription, strings.Repeat("é", 279)+".", 1), ""},
		{strings.Replace(okfGuide, okfDescription, strings.Repeat("é", 280)+".", 1), "profile.invalid_description"},
		{strings.Replace(okfGuide, "2026-03-08T12:00:00Z", "2026-02-29T12:00:00Z", 1), "profile.invalid_generated"},
	} {
		a := r.checkpointPath(ctx, okfRestore, tc.body)
		if a.ContentVersionID == previous.ContentVersionID {
			r.t.Fatal("edit reused a version")
		}
		previous = a
		r.readerReady(ctx, a)
		before = r.okfSnapshot(ctx)
		report := r.okfValidate(ctx, "--path", okfRestore, tc.code != "")
		ann := r.okfRead(ctx, a, tc.body, false)
		if len(report.Items) != 1 || !reflect.DeepEqual(report.Items[0].OKF, ann) || ann.Profile != report.ProfileState ||
			tc.code != "" && !slices.Contains(ann.Findings, tc.code) {
			r.t.Fatal("wrong curated boundary verdict")
		}
		r.okfUnchanged(ctx, before)
	}
	before = r.okfSnapshot(ctx)
	// The receipt preserves claims, but cannot establish historical SKILL.md ownership.
	historical := r.okfRead(ctx, original, okfGuide, true)
	want := current
	want.Profile = "unknown"
	if !reflect.DeepEqual(historical, want) {
		r.t.Fatalf("historical guide annotation = %+v, want %+v", historical, want)
	}
	n := document.ParseOKF(original.Path, r.readerOriginal(ctx, original, okfGuide))
	at := time.Date(2026, time.March, 8, 12, 0, 0, 0, time.UTC)
	generated := document.AssessOKF(n, at).Generated
	if n.Kind != "concept" || n.Type != "Guide" || n.Title != "Restore a copy" || n.Description != okfDescription ||
		len(n.Errors) != 0 || generated == nil || generated.By != "fixture/writer" || !generated.At.Equal(at) {
		r.t.Fatal("historical guide lost its original parsed fields")
	}
	r.okfUnchanged(ctx, before)
}

const okfIndex = "# Guides\r\n\r\n- [Restore](sub/restore.md)\r\n- [Plain](plain.md)\r\n- [Minimal](minimal.md)\r\n"

func (r *rig) okfNavigate(ctx context.Context, index *receipt) string {
	r.t.Helper()
	nav := r.okfBundle(ctx, "navigate", "probe", "", "")
	if index == nil {
		status, raw := r.readerHTTP(ctx, "POST", readerBase+"okf", readerArgs{"collection_id": r.collection, "mode": "navigate", "folder": "probe"})
		if status != 200 || !okfVirtual(raw) || nav.Origin != "synthesized" || nav.Index != nil || len(nav.Bytes) != 0 ||
			!slices.Equal(nav.Paths, []string{okfMinimal, okfPlain, "probe/sub/"}) {
			r.t.Fatal("virtual navigation invented evidence or changed directory order")
		}
	} else if nav.Origin != "stored" || nav.Index == nil || !sameLoadVersion(*nav.Index, *index) || string(nav.Bytes) != okfIndex || len(nav.Paths) != 0 {
		r.t.Fatal("authored navigation was replaced, reordered or normalized")
	}
	return nav.Origin
}

func okfReserved(t *testing.T, log, index bool) {
	ctx := t.Context()
	r := start(ctx, t)
	refs := r.okfProbe(ctx)
	var stored *receipt
	if log {
		refs = append(refs, r.checkpointPath(ctx, "probe/log.md", "## 2026-12-14\n- [Restore](sub/restore.md)\n"))
	}
	if index {
		a := r.checkpointPath(ctx, "probe/index.md", okfIndex)
		stored = &a
		refs = append(refs, a)
	}
	r.readerReady(ctx, refs...)
	before := r.okfSnapshot(ctx)
	report := r.okfValidate(ctx, "--folder", "probe", true)
	page := r.okfQuery(ctx, "note", "--folder", "probe")
	if report.BaseState != "pass" || report.Reserved != len(refs)-3 || report.Concepts != 2 || page.Total != len(refs) || page.Concepts != 2 {
		t.Fatal("reserved files changed concept counts or disappeared")
	}
	for _, ref := range refs[3:] {
		for _, rows := range [][]okfRow{report.Items, page.Items} {
			if !slices.ContainsFunc(rows, func(row okfRow) bool {
				return sameLoadVersion(row.receipt, ref) && row.OKF.Profile == "exempt" && row.OKF.Kind == strings.TrimSuffix(filepath.Base(ref.Path), ".md")
			}) {
				t.Fatal("reserved file received a curated verdict")
			}
		}
	}
	r.okfNavigate(ctx, stored)
	r.okfUnchanged(ctx, before)
	if !index || log {
		return
	}

	// Prune the accepted version after advancing only the archive head.
	// The editor's index still exists and must block a virtual fallback.
	edit := r.path("writer/index.md")
	check(t, os.WriteFile(edit, []byte("# Archive only\n"), 0600))
	_, err := r.doc(ctx, "document", "put", edit, "id:"+stored.node())
	check(t, err)
	r.prune(ctx, *stored, false)
	before = r.okfSnapshot(ctx)
	data, err := r.doc(ctx, "memory", "okf", "navigate", "--collection", r.collection, "--folder", "probe", "--json")
	var exit *exec.ExitError
	if !errors.As(err, &exit) || (exit.ExitCode() != 4 && exit.ExitCode() != 5) || len(data) != 0 {
		t.Fatal("pruned index did not block synthetic navigation")
	}
	// A dangling cursor may be reported as stale or as an uncertain scan.
	status, raw := r.readerHTTP(ctx, "POST", readerBase+"okf", readerArgs{"collection_id": r.collection, "mode": "navigate", "folder": "probe"})
	if !(status == 409 && readerProblem(raw, "memory_stale") || status == 503 && (readerProblem(raw, "memory_pending") || readerProblem(raw, "memory_unknown"))) || strings.Contains(string(raw), "synthesized") {
		t.Fatal("pruned index produced an unexpected navigation response")
	}
	r.okfUnchanged(ctx, before)
}
