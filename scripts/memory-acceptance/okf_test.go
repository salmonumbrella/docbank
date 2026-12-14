//go:build memory_acceptance

package acceptance

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
)

type noteReport struct {
	Files, Concepts, Guides, Curated, PlainHits int
	Origin                                      string
}

func TestFullOKF(t *testing.T) {
	t.Run("defaults", func(t *testing.T) {
		ctx := t.Context()
		got, err := start(ctx, t).inspectNotes(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if got.Files != 3 || got.Concepts != 2 || got.Guides != 2 ||
			got.Curated != 1 || got.PlainHits != 1 || got.Origin != "synthesized" {
			t.Fatalf("unexpected counts or navigation: %+v", got)
		}
	})
	t.Run("plain", okfPlainProfiles)
	t.Run("log-only", func(t *testing.T) { okfReserved(t, true, false) })
	t.Run("index-only", func(t *testing.T) { okfReserved(t, false, true) })
	t.Run("both", func(t *testing.T) { okfReserved(t, true, true) })
	t.Run("citations", okfClaims)
	t.Run("catalog", okfCatalog)
	t.Run("sign-off", okfSignOff)
	t.Run("editorial-day", okfEditorialDay)
}

type okfAnnotation struct {
	Kind          string   `json:"kind"`
	Profile       string   `json:"profile_state"`
	Status        string   `json:"status"`
	Expiry        string   `json:"expiry"`
	Tier          string   `json:"recorded_tier"`
	Applicability string   `json:"review_applicability"`
	Findings      []string `json:"findings"`
}

type okfRow struct {
	Evidence struct {
		Verified []struct {
			By string `json:"by"`
			At string `json:"at"`
		} `json:"verified"`
	} `json:"evidence"`
	receipt
	OKF         okfAnnotation `json:"okf"`
	Readiness   string        `json:"readiness"`
	Errors      []string      `json:"errors"`
	Warnings    []string      `json:"warnings"`
	LogFindings []struct {
		okfSpan
		Code string `json:"code"`
	} `json:"log_findings"`
}

type okfPage struct {
	Items     []okfRow `json:"items"`
	Total     int      `json:"total"`
	Concepts  int      `json:"concepts"`
	Coverage  string   `json:"coverage"`
	Next      string   `json:"next_cursor"`
	Truncated bool     `json:"truncated"`
}

func (r *rig) okfRead(ctx context.Context, a receipt, body string, historical bool) okfAnnotation {
	r.t.Helper()
	args := []string{"memory", "read", "--collection", r.collection}
	if historical {
		args = append(args, "--version", a.ContentVersionID, "--lineage-id", a.LineageID, "--observed-at", a.ObservedAt)
	} else {
		args = append(args, "--path", a.Path)
	}
	raw, err := r.doc(ctx, append(args, "--json")...)
	check(r.t, err)
	var page struct {
		OKF       okfAnnotation `json:"okf"`
		Ref       receipt       `json:"observation"`
		Selection string        `json:"selection"`
		Data      []byte        `json:"data_base64"`
		Complete  bool          `json:"complete"`
	}
	check(r.t, json.Unmarshal(raw, &page))
	if historical {
		if page.Ref != a || page.Selection != "historical" || !page.Complete || string(page.Data) != body {
			r.t.Fatal("historical read lost the selected original")
		}
	} else if !validLoadRead(raw, a, body) {
		r.t.Fatal("current read lost the verified original")
	}
	if page.OKF.Kind == "" {
		r.t.Fatal("missing default OKF annotation")
	}
	return page.OKF
}

func (r *rig) okfProbe(ctx context.Context) []receipt {
	r.t.Helper()
	// Use the default 15-minute reconciliation interval. A successful
	// checkpoint must not leave the reader waiting for a periodic scan.
	r.enroll(ctx)
	refs := []receipt{
		r.checkpointPath(ctx, okfPlain, "paperfinch"),
		r.checkpointPath(ctx, okfMinimal, okfTypeOnly),
		r.checkpointPath(ctx, okfRestore, okfGuide),
	}
	r.readerReady(ctx, refs...)
	return refs
}

func (r *rig) inspectNotes(ctx context.Context) (noteReport, error) {
	var got noteReport
	refs := r.okfProbe(ctx)
	before := r.okfSnapshot(ctx)
	// A fresh reader must see labels before anyone validates this folder.
	r.readerBrowser(ctx, `
const memory = page.getByRole("button", {name:"Memory", exact:true});
await memory.click();
await expect(memory).toHaveAttribute("aria-current","page");
stage="inventory";
const list = page.getByRole("list", {name:"Observed notes",exact:true});
const rows = list.getByRole("listitem");
await expect(rows).toHaveCount(3);
for (const {note,label} of input) {
  stage="list label";
  const button = page.getByRole("button", {name:note.path, exact:true});
  const row = rows.filter({has:button});
  const badges = row.getByRole("group", {name:"OKF advisories"});
  await expect(badges.getByText(label,{exact:true})).toBeVisible();
  await expect(badges.getByText("Support unchecked",{exact:true})).toBeVisible();
  stage="open note";
  await list.getByRole("button",{name:note.path,exact:true}).click();
  const article = page.getByRole("article",{name:"Memory reader"});
  stage="reader path";
  await expect(article.getByRole("heading",{name:note.path,exact:true})).toBeVisible();
  stage="reader identity";
  for (const value of [note.content_version_id,note.sha256])
    await expect(article.getByText(value,{exact:true})).toBeVisible();
  stage="reader label";
  const group=article.getByRole("group",{name:"OKF advisories"});
  await expect(group.getByText(label,{exact:true})).toBeVisible();
  await expect(group.getByText("Support unchecked",{exact:true})).toBeVisible();
  stage="back";
  await page.getByRole("button",{name:"Back to results",exact:true}).click();
  await expect(rows).toHaveCount(3);
}
`, []readerArgs{
		{"note": refs[0], "label": "Plain Markdown"},
		{"note": refs[1], "label": "Curated check failed"},
		{"note": refs[2], "label": "Curated"},
	})

	var listed okfPage
	check(r.t, readJSON(ctx, r.doc, &listed, "memory", "list", "--collection", r.collection))
	if listed.Total != 3 || len(listed.Items) != 3 {
		return got, errors.New("unexpected default source inventory")
	}
	annotations := map[string]okfAnnotation{}
	for i, a := range refs {
		body := []string{"paperfinch", okfTypeOnly, okfGuide}[i]
		ann := r.okfRead(ctx, a, body, false)
		if ann.Profile != []string{"ordinary", "fail", "pass"}[i] || ann.Kind != []string{"untyped", "concept", "concept"}[i] ||
			!slices.ContainsFunc(listed.Items, func(row okfRow) bool { return sameLoadVersion(row.receipt, a) && reflect.DeepEqual(row.OKF, ann) }) {
			return got, errors.New("list and current read disagree about a default annotation")
		}
		annotations[a.ContentVersionID] = ann
	}
	var cursor string
	for i := 0; i < 3; i++ {
		page := r.okfQueryPage(ctx, cursor)
		if i == 0 {
			got.Files, got.Concepts = page.Total, page.Concepts
		}
		if page.Total != 3 || page.Concepts != 2 || len(page.Items) != 1 || page.Truncated != (i < 2) || (page.Next != "") != page.Truncated {
			return got, errors.New("discovery paged before computing exact totals")
		}
		row := page.Items[0]
		ann, ok := annotations[row.ContentVersionID]
		if !ok || !reflect.DeepEqual(row.OKF, ann) || !slices.ContainsFunc(refs, func(a receipt) bool { return sameLoadVersion(row.receipt, a) }) {
			return got, errors.New("discovery changed or repeated a source annotation")
		}
		delete(annotations, row.ContentVersionID)
		cursor = page.Next
	}
	got.Guides = r.okfQuery(ctx, "count", "--folder", "probe", "--filter", "type=Guide").Total
	got.Curated = r.okfQuery(ctx, "count", "--folder", "probe", "--okf-filter", "profile_state=pass").Total
	hits := r.okfQuery(ctx, "body", "--folder", "probe", "--text", "paperfinch")
	got.PlainHits = hits.Total
	raw, err := r.doc(ctx, "memory", "search", "--collection", r.collection, "paperfinch", "--json")
	if err != nil {
		return got, err
	}
	ready, err := loadSearchReady(raw, refs[0])
	if err != nil || !ready || len(hits.Items) != 1 || !sameLoadVersion(hits.Items[0].receipt, refs[0]) {
		return got, errors.New("plain Markdown missing from lexical or body search")
	}

	report := r.okfValidate(ctx, "--folder", "probe", true)
	if report.Profile != "curated" || report.BaseState != "pass" || report.ProfileState != "fail" || report.Concepts != 2 ||
		report.Plain != 1 || report.Inspected != 3 || report.Reserved != 0 || len(report.Items) != 3 {
		return got, errors.New("wrong default validation inventory")
	}
	validated := make(map[string]bool)
	for _, row := range report.Items {
		if validated[row.ContentVersionID] {
			return got, errors.New("validation repeated a source version")
		}
		validated[row.ContentVersionID] = true
		var want []string
		if row.Path == okfMinimal {
			want = []string{"profile.missing_title", "profile.missing_description", "profile.missing_generated"}
		}
		if !slices.Equal(row.OKF.Findings, want) || len(row.Errors) != 0 || !slices.ContainsFunc(refs, func(a receipt) bool { return sameLoadVersion(row.receipt, a) }) {
			return got, errors.New("validation invented or lost a profile finding")
		}
	}
	got.Origin = r.okfNavigate(ctx, nil)
	r.okfUnchanged(ctx, before)
	r.okfEvidence(ctx, refs[1])
	r.okfEdits(ctx, refs[2])
	return got, nil
}

// Keep the P02 handoff's fixed A/B fixture independent of these arbitrary notes.
func (r *rig) okfHold(ctx context.Context, a receipt) result {
	r.t.Helper()
	check(r.t, r.verifyVersion(ctx, a))
	p := result{A: a, Issue: r.issue, Key: "kata:" + r.issue + ":" + a.ContentVersionID}
	h, err := r.createHold(ctx, a, p.Key, reason)
	check(r.t, err)
	if !validID(h.ID) || h.Owner == "" || h.Observation != a || h.Key != p.Key || h.Reason != reason || h.ReleasedAt != nil {
		r.t.Fatal("invalid OKF hold")
	}
	p.Hold, p.Owner = h.ID, h.Owner
	check(r.t, r.active(ctx, p))
	return p
}

func (r *rig) okfEvidence(ctx context.Context, a receipt) {
	r.t.Helper()
	p := r.okfHold(ctx, a)
	p.B = r.checkpointPath(ctx, a.Path, okfTypeOnly+"Replacement text.\n")
	if p.B.NodeID != a.NodeID || p.B.ContentVersionID == a.ContentVersionID {
		r.t.Fatal("type-only note did not advance before linking")
	}
	r.readerReady(ctx, p.B)
	tree := r.okfSnapshot(ctx)
	r.readerOriginal(ctx, a, okfTypeOnly)
	// The held, non-curated checkpoint must remain usable as exact evidence.
	r.readerCompareLines(ctx, p, "", "Replacement text.")
	check(r.t, r.active(ctx, p))
	before := r.state(ctx)
	l, err := r.linkVersion(ctx, a)
	check(r.t, err)
	files := r.attachments(ctx)
	if l.ID == "" || len(files) != 1 || files[l.ID] != l.File || l.File != (attachment{Version: a.ContentVersionID, Size: a.Size, Hash: a.SHA256}) {
		r.t.Fatal("wrong type-only attachment")
	}
	dest := filepath.Join(r.path("recovery"), "minimal.md")
	_, err = r.kata(ctx, "docbank", "attachments", "get", r.issue, l.ID, "-o", dest)
	check(r.t, err)
	data, err := os.ReadFile(dest)
	check(r.t, err)
	state := r.state(ctx)
	if string(data) != okfTypeOnly || !a.matchesPath(r.vaultID, r.collection, okfMinimal, string(data)) || state.Status != "open" || state.Revision <= before.Revision {
		r.t.Fatal("type-only attachment verification failed")
	}
	check(r.t, r.active(ctx, p))
	p.Attachment, p.Revision = l.ID, state.Revision
	p.CloseKey = fmt.Sprintf("close:%s:%d", r.issue, p.Revision)
	p, err = r.close(ctx, p, "")
	check(r.t, err)
	if p.ClosedVersion != a.ContentVersionID || r.closes(ctx, p) != 1 {
		r.t.Fatal("curated findings blocked verified evidence")
	}
	check(r.t, r.active(ctx, p))
	r.okfUnchanged(ctx, tree)
}
