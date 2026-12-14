//go:build memory_acceptance

package acceptance

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"slices"
	"strings"
	"time"
)

// Keep the five-second quiet period. A shorter periodic scan lets a second
// independent inventory run even when no further native hint arrives.
func (r *rig) readerEnroll(ctx context.Context, action string) {
	r.t.Helper()
	r.stop(ctx)
	exclude := `["private"]`
	if action == "narrow" {
		exclude = `["private","sealed"]`
	}
	configure := func(token string) {
		config := fmt.Sprintf(`[[watch]]
name = "notes"
source = %q
destination = "/kata/notes"
memory = %q
exclude = %s
capture_on_change = true
minimum_age = "5s"
scan_interval = "3s"
`, r.path("source"), token, exclude)
		check(r.t, os.WriteFile(r.path("docbank/config.toml"), []byte(config), 0600))
		check(r.t, r.launchDoc(ctx))
	}
	configure("preview")
	var preview struct {
		Action     string   `json:"action"`
		Collection string   `json:"collection_id"`
		Activation string   `json:"activation"`
		Included   []string `json:"included"`
	}
	check(r.t, readJSON(ctx, r.doc, &preview, "watch", "preview", "notes"))
	if preview.Action != action || !validID(preview.Collection) || !strings.HasPrefix(preview.Activation, preview.Collection+":") ||
		r.collection != "" && r.collection != preview.Collection || action == "narrow" && slices.Contains(preview.Included, "sealed/secret.md") {
		r.t.Fatal("preview changed collection identity or admitted excluded note")
	}
	r.stop(ctx)
	r.collection = preview.Collection
	configure(preview.Activation)
	r.readerScan(ctx)
}

func (r *rig) readerScan(ctx context.Context, want ...receipt) readerList {
	r.t.Helper()
	var page readerList
	check(r.t, await(ctx, func(ctx context.Context) bool {
		var ok bool
		page, ok = r.readerListPage(ctx, "", "", 100)
		if !ok {
			return false
		}
		for _, a := range want {
			if !page.contains(a, false) {
				return false
			}
		}
		return true
	}))
	return page
}

func (r *rig) readerSearch(ctx context.Context, q string, want ...receipt) {
	r.t.Helper()
	page, ok := r.readerListPage(ctx, q, "", 100)
	if !ok || len(page.Items) != len(want) || page.Total != len(want) || page.Next != "" {
		r.t.Fatal("unexpected discovery population")
	}
	for i, a := range want {
		if !sameLoadVersion(page.Items[i].receipt, a) || page.Items[i].Readiness != "ready" ||
			(q != "" && !strings.Contains(strings.ToLower(page.Items[i].Snippet), q)) {
			r.t.Fatal("wrong discovery order, version, readiness or snippet")
		}
	}
	args := []string{"memory", "list", "--collection", r.collection, "--limit", "100"}
	tool := "list_memory_sources"
	input := readerArgs{"collection_id": r.collection, "limit": 100}
	if q != "" {
		args[1] = "search"
		args = append(args, q)
		tool = "search_memory_sources"
		input["q"] = q
	}
	var cli, mcp readerList
	check(r.t, readJSON(ctx, r.doc, &cli, args...))
	check(r.t, r.readerMCP(ctx, tool, input, &mcp))
	for _, got := range []readerList{cli, mcp} {
		if got.Items == nil || got.Total != page.Total || got.Next != "" || got.Mode != page.Mode || got.Scan.Before(page.Scan) || !slices.Equal(got.Items, page.Items) {
			r.t.Fatal("CLI, MCP and HTTP discovery disagree")
		}
	}
}

func (r *rig) readerCurrentBytes(ctx context.Context, a receipt, body string) {
	r.t.Helper()
	var p readerPage
	r.readerPost(ctx, "read", readerCurrent(a), &p)
	if !p.matches(a, "current") || !p.window(0, len(body), 0, 65536, body) {
		r.t.Fatal("current read substituted a different observation")
	}
}

func (r *rig) readerMissing(ctx context.Context, a receipt) {
	r.t.Helper()
	check(r.t, await(ctx, func(ctx context.Context) bool {
		page, ok := r.readerListPage(ctx, "", "", 100)
		if !ok || page.contains(a, false) {
			return false
		}
		status, raw := r.readerHTTP(ctx, "POST", readerBase+"read", readerCurrent(a))
		return status == 410 && readerProblem(raw, "memory_missing")
	}))
}

func (r *rig) readerFailure(ctx context.Context, ref, body, outcome string) []byte {
	r.t.Helper()
	raw, err := r.doc(ctx, "watch", "wait", "notes", ref, "--sha256", digest(body), "--timeout", "0s", "--json")
	exit, ok := errors.AsType[*exec.ExitError](err)
	if !ok || !readerWaitFailure(raw, exit.ExitCode(), outcome, ref, body) {
		r.t.Fatalf("expected %s without evidence", outcome)
	}
	return raw
}

func (r *rig) readerReplace(ctx context.Context, ref, body string) {
	r.t.Helper()
	check(r.t, ctx.Err())
	dst := r.path("source/" + ref)
	st, err := os.Stat(dst)
	check(r.t, err)
	tmp := r.path("writer/replacement")
	check(r.t, os.WriteFile(tmp, []byte(body), 0600))
	check(r.t, os.Chtimes(tmp, st.ModTime(), st.ModTime()))
	check(r.t, os.Rename(tmp, dst))
	after, err := os.Stat(dst)
	check(r.t, err)
	if os.SameFile(st, after) || st.Size() != after.Size() || !st.ModTime().Equal(after.ModTime()) {
		r.t.Fatal("replacement did not preserve size and mtime on a distinct object")
	}
}

func (r *rig) readerMoves(ctx context.Context) {
	const dst = "renamed.md"
	a := r.checkpointPath(ctx, note, contentA)
	r.readerScan(ctx, a)
	check(r.t, os.Rename(r.path("source/"+note), r.path("source/"+dst)))
	b, _ := r.waitPath(ctx, dst, contentA)
	if a.LineageID != b.LineageID || a.NodeID != b.NodeID || a.ContentVersionID != b.ContentVersionID {
		r.t.Fatal("proven live rename lost original identity")
	}
	r.readerScan(ctx, b)
	r.readerCurrentBytes(ctx, b, contentA)
	r.readerOriginal(ctx, a, contentA)
	r.stop(ctx)
	check(r.t, os.Rename(r.path("source/"+dst), r.path("source/offline.md")))
	check(r.t, r.launchDoc(ctx))
	c, _ := r.waitPath(ctx, "offline.md", contentA)
	if c.LineageID == b.LineageID || c.NodeID == b.NodeID || c.ContentVersionID == b.ContentVersionID {
		r.t.Fatal("offline move inferred continuity from identical bytes")
	}
	r.readerMissing(ctx, b)
	r.readerOriginal(ctx, b, contentA)
}

func (r *rig) readerReuse(ctx context.Context, old, fresh receipt) {
	r.t.Helper()
	var stat struct {
		Path string `json:"path"`
	}
	check(r.t, readJSON(ctx, r.doc, &stat, "document", "stat", "id:"+fresh.node()))
	dir := path.Dir(stat.Path)
	if old.Path != fresh.Path || old.NodeID == fresh.NodeID || old.ContentVersionID == fresh.ContentVersionID ||
		old.LineageID == fresh.LineageID || path.Dir(dir) != "/kata/notes/.memory-reuse" ||
		!validID(path.Base(dir)) || path.Base(stat.Path) != path.Base(fresh.Path) {
		r.t.Fatal("reused path did not receive an independent collision-safe identity")
	}
}

func (r *rig) readerReplacements(ctx context.Context) {
	a := r.checkpointPath(ctx, note, contentA)
	r.readerReplace(ctx, note, contentB)
	failure := r.readerFailure(ctx, note, contentA, "source_changed")
	var observed struct {
		Hash string `json:"observed_sha256"`
		Size int    `json:"observed_size"`
	}
	check(r.t, json.Unmarshal(failure, &observed))
	if observed.Hash != digest(contentB) || observed.Size != len(contentB) {
		r.t.Fatal("old digest returned stale metadata")
	}
	b, _ := r.waitPath(ctx, note, contentB)
	if b.NodeID != a.NodeID || b.LineageID == a.LineageID || b.ContentVersionID == a.ContentVersionID {
		r.t.Fatal("atomic edit silently retargeted original")
	}
	last := b
	seen := map[string]bool{a.LineageID: true, b.LineageID: true}
	for range 50 {
		r.readerReplace(ctx, note, contentB)
		last, _ = r.waitPath(ctx, note, contentB)
		if seen[last.LineageID] || last.NodeID != b.NodeID || last.ContentVersionID != b.ContentVersionID {
			r.t.Fatal("same-byte replacement conflated file identity with version identity")
		}
		seen[last.LineageID] = true
	}
	r.readerScan(ctx, last)
	r.readerVersions(ctx, a, b)
	r.readerDenied(ctx, "read", readerCurrent(a), 409, "memory_stale")
	history := readerArgs{"collection_id": r.collection, "lineage_id": a.LineageID, "limit": 1}
	var page readerHistoryPage
	r.readerPost(ctx, "history", history, &page)
	if len(page.Items) != 1 || !page.contains(a) || page.Items[0].Candidate == nil || !sameLoadVersion(*page.Items[0].Candidate, last) {
		r.t.Fatal("expected only an unverified same-path suggestion")
	}
	r.readerOriginal(ctx, a, contentA)
	check(r.t, os.Remove(r.path("source/"+note)))
	r.readerMissing(ctx, last)
	fresh := r.checkpointPath(ctx, note, contentB)
	r.readerScan(ctx, fresh)
	r.readerReuse(ctx, last, fresh)
	var retired readerHistoryPage
	r.readerPost(ctx, "history", history, &retired)
	if len(retired.Items) != 1 || !retired.contains(a) || retired.Items[0].Candidate != nil {
		r.t.Fatal("suggestion crossed an observed deletion")
	}
	r.readerOriginal(ctx, a, contentA)
}

func (r *rig) readerBurst(ctx context.Context) {
	r.readerFailure(ctx, "never-written.md", contentA, "source_missing")
	// No runner could observe the overwritten first save.
	r.stop(ctx)
	name := r.path("source/" + note)
	check(r.t, os.WriteFile(name, []byte(contentA), 0600))
	check(r.t, os.WriteFile(name, []byte(contentB), 0600))
	check(r.t, r.launchDoc(ctx))
	r.readerFailure(ctx, note, contentA, "source_changed")
	b, _ := r.waitPath(ctx, note, contentB)
	r.readerVersions(ctx, b)
	r.readerHistory(ctx, note, b)
	var final string
	for i := range 200 {
		final = fmt.Sprintf("%04d\n", i)
		r.readerReplace(ctx, note, final)
	}
	got, _ := r.waitPath(ctx, note, final)
	r.readerScan(ctx, got)
	r.readerCurrentBytes(ctx, got, final)
	r.readerOriginal(ctx, got, final)
}

func (r *rig) readerDivergence(ctx context.Context) {
	const independent = "independent archived edit\n"
	a := r.checkpointPath(ctx, note, contentA)
	sibling := r.checkpointPath(ctx, "other.md", "visible\n")
	r.readerReady(ctx, a, sibling)
	file := r.path("writer/manual.md")
	check(r.t, os.WriteFile(file, []byte(independent), 0600))
	_, err := r.doc(ctx, "document", "put", file, "id:"+a.node())
	check(r.t, err)
	r.prune(ctx, a, false)
	r.readerGap(ctx, a)
	before := time.Now()
	check(r.t, await(ctx, func(ctx context.Context) bool {
		page, ok := r.readerListPage(ctx, "", "", 100)
		return ok && page.Scan.After(before) && page.Total == 1 && page.contains(sibling, false)
	}))
	r.readerFailure(ctx, note, contentA, "unavailable")
	head, err := r.doc(ctx, "document", "cat", "id:"+a.node())
	check(r.t, err)
	if !bytes.Equal(head, []byte(independent)) {
		r.t.Fatal("scan replaced independent archive head")
	}
	r.readerGap(ctx, a)
}
