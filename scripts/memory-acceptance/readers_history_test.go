//go:build memory_acceptance

package acceptance

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json/v2"
	"os"
	"reflect"
	"strings"
	"time"

	"go.kenn.io/docbank/internal/apiclient"
)

func (r *rig) readerVersions(ctx context.Context, want ...receipt) {
	r.t.Helper()
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	page, err := r.readerClient(ctx).ListContentVersions(ctx, &apiclient.ListContentVersionsRequestOptions{
		PathParams: &apiclient.ListContentVersionsPath{ID: want[0].NodeID},
	})
	if err != nil || page == nil || page.Total != len(want) || len(page.Items) != len(want) {
		r.t.Fatal("unexpected archive version count")
	}
	for _, a := range want {
		found := false
		for _, v := range page.Items {
			if v.ID == a.ContentVersionID && v.NodeID == a.NodeID && v.BlobHash == a.SHA256 && v.Size == a.Size {
				found = true
			}
		}
		if !found {
			r.t.Fatal("accepted version absent from archive")
		}
	}
}

func (r *rig) readerOriginal(ctx context.Context, a receipt, body string) []byte {
	r.t.Helper()
	var page, tool readerPage
	args := readerExact(a)
	r.readerPost(ctx, "read", args, &page)
	check(r.t, r.readerMCP(ctx, "read_memory", args, &tool))
	data, err := r.doc(ctx, "memory", "read", "--collection", a.CollectionID, "--version", a.ContentVersionID,
		"--lineage-id", a.LineageID, "--observed-at", a.ObservedAt, "--raw")
	check(r.t, err)
	if !page.matches(a, "historical") || !page.window(0, len(body), 0, 65536, body) ||
		!reflect.DeepEqual(page, tool) || string(data) != body || digest(body) != a.SHA256 || int64(len(body)) != a.Size {
		r.t.Fatal("historical read changed the checkpoint or original bytes")
	}
	return data
}

func (r *rig) readerHistory(ctx context.Context, path string, want ...receipt) readerHistoryPage {
	r.t.Helper()
	q := readerArgs{"collection_id": r.collection, "path": path, "limit": 100}
	var page, cli, tool readerHistoryPage
	r.readerPost(ctx, "history", q, &page)
	check(r.t, readJSON(ctx, r.doc, &cli, "memory", "history", "--collection", r.collection, "--path", path, "--limit", "100"))
	check(r.t, r.readerMCP(ctx, "list_memory_history", q, &tool))
	if page.Items == nil || len(page.Items) != len(want) || page.Next != "" ||
		!reflect.DeepEqual(page, cli) || !reflect.DeepEqual(page, tool) {
		r.t.Fatal("history differs across readers or contains unexpected versions")
	}
	for _, a := range want {
		if !page.contains(a) {
			r.t.Fatal("checkpoint not discoverable by former path")
		}
	}
	return page
}

func (r *rig) readerGap(ctx context.Context, a receipt) {
	r.t.Helper()
	q := readerExact(a)
	r.readerDenied(ctx, "read", q, 404, "memory_unavailable")
	raw, err := r.doc(ctx, "memory", "read", "--collection", r.collection, "--version", a.ContentVersionID, "--lineage-id", a.LineageID, "--observed-at", a.ObservedAt, "--raw")
	if err == nil || len(raw) != 0 {
		r.t.Fatal("unavailable version produced CLI bytes")
	}
	tool, err := r.readerTool(ctx, "read_memory", q)
	check(r.t, err)
	data, err := json.Marshal(tool.StructuredContent)
	check(r.t, err)
	if !tool.IsError || !readerProblem(data, "memory_unavailable") {
		r.t.Fatal("MCP substituted unavailable evidence")
	}
}

// Do not run watch wait here. The only evidence for these uncited edits
// must come from ordinary stable capture and the resulting history rows.
func (r *rig) readerStable(ctx context.Context, ref, body string) receipt {
	r.t.Helper()
	check(r.t, os.WriteFile(r.path("source/"+ref), []byte(body), 0600))
	var saved receipt
	check(r.t, await(ctx, func(ctx context.Context) bool {
		live, ok := r.readerListPage(ctx, "", "", 1)
		if !ok || len(live.Items) != 1 || live.Items[0].SHA256 != digest(body) {
			return false
		}
		var page readerHistoryPage
		r.readerPost(ctx, "history", readerArgs{"collection_id": r.collection, "path": ref, "limit": 1}, &page)
		if len(page.Items) == 0 || !page.Items[0].Observation.matchesPath(r.vaultID, r.collection, ref, body) {
			return false
		}
		if page.Items[0].Checkpoints == nil || len(page.Items[0].Checkpoints) != 0 {
			r.t.Fatal("automatic edit acquired an invented checkpoint")
		}
		saved = page.Items[0].Observation
		return true
	}))
	r.readerReady(ctx, saved)
	return saved
}

func (r *rig) readerRecovery(ctx context.Context) {
	const ref = "uncited.md"
	const first = "unlinkedquartz first\r\n"
	const second = "unlinkedquartz second\r\n"
	a := r.readerStable(ctx, ref, first)
	b := r.readerStable(ctx, ref, second)
	if a.LineageID != b.LineageID || a.NodeID != b.NodeID || a.ContentVersionID == b.ContentVersionID {
		r.t.Fatal("in-place save did not advance one lineage")
	}
	r.readerVersions(ctx, a, b)
	r.readerHistory(ctx, ref, a, b)
	q := readerArgs{"collection_id": r.collection, "path": ref, "limit": 1}
	var page readerHistoryPage
	r.readerPost(ctx, "history", q, &page)
	if len(page.Items) != 1 || !page.contains(b) || page.Next == "" {
		r.t.Fatal("invalid first history page")
	}
	q["cursor"] = page.Next
	var next readerHistoryPage
	r.readerPost(ctx, "history", q, &next)
	if len(next.Items) != 1 || !next.contains(a) || next.Next != "" {
		r.t.Fatal("skipped or repeated historical version")
	}
	r.readerSearch(ctx, "unlinkedquartz", b)
	check(r.t, os.Remove(r.path("source/"+ref)))
	r.readerMissing(ctx, b)
	r.readerHistory(ctx, ref, a, b)
	data := r.readerOriginal(ctx, a, first)
	r.readerOriginal(ctx, b, second)
	check(r.t, publish(ctx, r.path("recovery"), bytes.NewReader(data), a))
	if publish(ctx, r.path("recovery"), strings.NewReader(second), b) == nil {
		r.t.Fatal("historical export overwrote a prior recovery")
	}
	saved, err := os.ReadFile(r.path("recovery/restore.md"))
	check(r.t, err)
	if !bytes.Equal(saved, data) {
		r.t.Fatal("recovery differs from selected original")
	}
	if _, err := os.Lstat(r.path("source/" + ref)); !os.IsNotExist(err) {
		r.t.Fatal("export recreated source")
	}
	r.readerSearch(ctx, "unlinkedquartz")
	c := r.checkpointPath(ctx, ref, "new occupant\n")
	r.readerReady(ctx, c)
	r.readerReuse(ctx, b, c)
	for _, item := range r.readerHistory(ctx, ref, a, b, c).Items {
		if item.Candidate != nil {
			r.t.Fatal("retired history offered a successor")
		}
	}
	r.prune(ctx, a, false)
	r.readerGap(ctx, a)
	r.readerHistory(ctx, ref, b, c)
	r.readerOriginal(ctx, b, second)
	r.readerVersions(ctx, b)
	r.readerSearch(ctx, "unlinkedquartz")
}

func (r *rig) readerPaging(ctx context.Context) {
	const ref = "sections.md"
	const prefix = "# Duplicate\r\nfirst\r\n"
	const pageSize = 65536
	// The blank CRLF puts the first byte of 雪 at section offset 65535.
	section := "# Duplicate\r\n\r\n" + strings.Repeat("雪 and sky\r\n", 24000)
	if section[pageSize-1:pageSize+2] != "雪" {
		r.t.Fatal("fixture no longer splits a three-byte rune across pages")
	}
	original := prefix + section + "# Tail\r\nend\r\n"
	a := r.checkpointPath(ctx, ref, original)
	r.readerScan(ctx, a)
	q := readerArgs{"collection_id": r.collection, "path": ref, "offset": 0}
	var outline, tool readerOutline
	r.readerPost(ctx, "outline", q, &outline)
	check(r.t, r.readerMCP(ctx, "get_memory_outline", q, &tool))
	if !reflect.DeepEqual(tool, outline) || !outline.Complete || outline.Total != 3 || len(outline.Headings) != 3 ||
		!sameLoadVersion(outline.Observation, a) || outline.Headings[0].Title != "Duplicate" ||
		outline.Headings[1].Title != "Duplicate" || outline.Headings[1].Start != len(prefix) ||
		outline.Headings[1].End != len(prefix)+len(section) {
		r.t.Fatal("duplicate headings or original byte spans lost")
	}
	q["heading"] = "Duplicate"
	q["max_bytes"] = pageSize
	r.readerDenied(ctx, "read", q, 409, "memory_ambiguous_heading")
	delete(q, "heading")
	start := outline.Headings[1].Start
	q["heading_start"] = start
	q["offset"] = 1
	r.readerDenied(ctx, "read", q, 422, "memory_invalid")
	q["offset"] = 0
	var joined bytes.Buffer
	pin := outline.Observation
	for {
		var p readerPage
		r.readerPost(ctx, "read", q, &p)
		selection := "historical"
		if joined.Len() == 0 {
			selection = "current"
		}
		if !p.matches(pin, selection) || p.Observation != pin || !p.window(start, start+len(section), joined.Len(), pageSize, section) {
			r.t.Fatal("page retargeted or advanced outside selected section")
		}
		raw, err := base64.StdEncoding.Strict().DecodeString(p.Data)
		check(r.t, err)
		if joined.Len() == 0 {
			if len(raw) != pageSize || raw[pageSize-1] != "雪"[0] {
				r.t.Fatal("first page did not end with the leading UTF-8 byte")
			}
			b := r.checkpointPath(ctx, ref, "# Duplicate\r\nreplacement\r\n")
			if b.ContentVersionID == a.ContentVersionID {
				r.t.Fatal("source failed to advance between pages")
			}
			q = readerExact(pin)
			q["heading_start"] = start
		} else if p.Current {
			r.t.Fatal("superseded page advertised as current")
		}
		joined.Write(raw)
		if p.Offset == pageSize && string(joined.Bytes()[pageSize-1:pageSize+2]) != "雪" {
			r.t.Fatal("pinned continuation did not reconstruct the split rune")
		}
		if p.Complete {
			break
		}
		q["offset"] = *p.Next
	}
	if joined.String() != section || joined.Len() <= 256<<10 {
		r.t.Fatal("incomplete original section")
	}
}
