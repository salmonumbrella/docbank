//go:build memory_acceptance

package acceptance

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"
)

type okfLink struct {
	okfSpan
	Source receipt `json:"source"`
	Target receipt `json:"target"`
	Status string  `json:"status"`
	Kind   string  `json:"source_kind"`
	Day    string  `json:"editorial_date"`
}

func (l okfLink) matches(body, literal string, from, to receipt, kind, day string) bool {
	start := strings.Index(body, literal)
	return start >= 0 && l.Start == start && l.End == start+len(literal) && l.Status == "resolved" &&
		l.Kind == kind && l.Day == day && sameLoadVersion(l.Source, from) && sameLoadVersion(l.Target, to)
}

type okfLinkCount struct {
	Kind        string `json:"source_kind"`
	Lineages    int    `json:"referring_lineages"`
	Occurrences int    `json:"occurrences"`
}

type okfLinkReport struct {
	Lineages    int            `json:"referring_lineages"`
	Notes       int            `json:"referring_notes"`
	Occurrences int            `json:"occurrences"`
	Counts      []okfLinkCount `json:"by_source_kind"`
	Items       []okfLink      `json:"items"`
	Truncated   bool           `json:"truncated"`
}

type okfInspection struct {
	Observation receipt    `json:"observation"`
	Support     string     `json:"support"`
	Labels      []okfLabel `json:"labels"`
}

type okfAudit struct {
	Resource string   `json:"resource"`
	Support  string   `json:"support"`
	Complete bool     `json:"complete"`
	Reasons  []string `json:"reasons"`
	Total    *int     `json:"total"`
	Items    []struct {
		receipt
		Count  int        `json:"count"`
		Labels []okfLabel `json:"labels"`
	} `json:"items"`
	Truncated bool `json:"truncated"`
}

const okfClaim = okfFields + `verified: {by: 'human:sample', at: '2026-03-09'}
stale_after: 2026-03-09
sources: [{id: s, resource: 'urn:fixture:one'}]
---
Claim[^s][^s] [Guide](guide.md)`

func (r *rig) okfAttribution(ctx context.Context, claim, guide receipt, body string) {
	r.t.Helper()
	links := r.okfLinks(ctx, "to", guide, "")
	if links.Lineages != 1 || links.Notes != 1 || len(links.Items) != 1 || !links.Items[0].matches(body, "[Guide](guide.md)", claim, guide, "note", "") {
		r.t.Fatal("missing resolved guide backlink")
	}
	inspection := r.okfInspect(ctx, claim)
	if !sameLoadVersion(inspection.Observation, claim) || inspection.Support != "Support unchecked" ||
		len(inspection.Labels) != 1 || !inspection.Labels[0].matches(body) {
		r.t.Fatal("citation inspection conflated occurrences or inferred support")
	}
	audit := r.okfFind(ctx, okfResource)
	if !audit.Complete || audit.Total == nil || *audit.Total != 1 || len(audit.Items) != 1 ||
		!sameLoadVersion(audit.Items[0].receipt, claim) || audit.Items[0].Count != 2 ||
		!reflect.DeepEqual(audit.Items[0].Labels, inspection.Labels) {
		r.t.Fatal("reverse citation lost the exact resource, lineage or spans")
	}
	prefix := r.okfFind(ctx, "urn:fixture:")
	if !prefix.Complete || prefix.Total == nil || *prefix.Total != 0 || len(prefix.Items) != 0 {
		r.t.Fatal("citation prefix matched a resource")
	}
}

func (r *rig) okfNoApproval(ctx context.Context, claim receipt) {
	r.t.Helper()
	var holds struct {
		Items []hold `json:"items"`
		Next  string `json:"next_after"`
	}
	check(r.t, readJSON(ctx, r.doc, &holds, "memory", "holds", "list", "--collection", r.collection))
	var cards struct {
		Items []struct {
			Node  int64  `json:"node_id"`
			State string `json:"state"`
		} `json:"items"`
	}
	check(r.t, readJSON(ctx, r.doc, &cards, "cards", "check", "--root", "/kata/notes"))
	found := false
	for _, card := range cards.Items {
		if card.State != "not_a_card" {
			r.t.Fatal("citation or reviewer created an answer-card decision")
		}
		if card.Node == claim.NodeID {
			found = true
		}
	}
	if !found || holds.Items == nil || len(holds.Items) != 0 || holds.Next != "" {
		r.t.Fatal("citation created retention or claim was missing from the card check")
	}
}

func okfClaims(t *testing.T) {
	ctx := t.Context()
	r := start(ctx, t)
	r.enrollWithInterval(ctx, "3s")
	claim := r.checkpointPath(ctx, "claim.md", okfClaim)
	guide := r.checkpointPath(ctx, "guide.md", okfGuide)
	for pass := range 2 {
		if pass == 1 {
			// Discovery derivatives are request-local. Force a cold rebuild.
			r.stop(ctx)
			check(t, r.launch(ctx))
		}
		r.readerReady(ctx, claim, guide)
		before := r.okfSnapshot(ctx)
		r.okfAttribution(ctx, claim, guide, okfClaim)
		r.okfNoApproval(ctx, claim)
		r.okfUnchanged(ctx, before)
	}

	edited := strings.Replace(okfClaim, "Claim[", "Revised claim[", 1)
	for _, tc := range []struct {
		body, tier string
		count      int
	}{
		{edited, "human-reviewed", 1},
		{strings.Replace(edited, "2026-03-08T12:00:00Z", "2026-03-10T12:00:00Z", 1), "unverified", 0},
	} {
		a := r.checkpointPath(ctx, claim.Path, tc.body)
		if a.ContentVersionID == claim.ContentVersionID || a.LineageID != claim.LineageID {
			t.Fatal("in-place claim edit did not advance one lineage")
		}
		claim = a
		r.readerReady(ctx, a)
		before := r.okfSnapshot(ctx)
		ann := r.okfRead(ctx, a, tc.body, false)
		if ann.Profile != "pass" || ann.Tier != tc.tier || ann.Applicability != "unknown" || ann.Expiry != "stale" || ann.Status != "stable" {
			t.Fatal("expiry, recorded review and applicability were conflated")
		}
		if tc.tier == "human-reviewed" {
			r.readerBrowser(ctx, `
const ref=new URL("/memory",launch);
ref.hash=new URLSearchParams({kind:"current",v:input.vault_id,c:input.collection_id,l:input.lineage_id});
await page.goto(ref.href);
const reader=page.getByRole("article",{name:"Memory reader"});
await expect(reader.getByText(input.sha256,{exact:true})).toBeVisible();
const badges=reader.getByRole("group",{name:"OKF advisories"});
for(const label of ["Curated","Stable","Stale","Recorded human review · applicability unknown","Support unchecked"]) {
  await expect(badges.getByText(label,{exact:true})).toBeVisible();
}
`, a)
		}
		find := func(expiry string) okfPage {
			return r.okfQuery(ctx, "note", "--okf-filter", "expiry="+expiry, "--okf-filter", "recorded_tier=human-reviewed")
		}
		stale := find("stale")
		if stale.Total != tc.count || !reflect.DeepEqual(stale, find("expired")) || tc.count == 1 && !sameLoadVersion(stale.Items[0].receipt, a) {
			t.Fatal("combined expiry and review filters or alias changed matches")
		}
		review := r.okfQuery(ctx, "note", "--okf-filter", "reviewer=human:sample")
		if review.Total != 1 || !sameLoadVersion(review.Items[0].receipt, a) || !reflect.DeepEqual(review.Items[0].OKF, ann) {
			t.Fatal("recorded reviewer was discarded or promoted")
		}
		r.okfAttribution(ctx, a, guide, tc.body)
		r.okfNoApproval(ctx, claim)
		r.okfUnchanged(ctx, before)
	}
	const future = okfFields + "stale_after: 2099-01-01\n---\nFuture\n"
	a := r.checkpointPath(ctx, "future.md", future)
	r.readerReady(ctx, a)
	before := r.okfSnapshot(ctx)
	ann := r.okfRead(ctx, a, future, false)
	if ann.Expiry != "fresh" || ann.Tier != "unverified" || r.okfInspect(ctx, a).Support != "Support unchecked" {
		t.Fatal("future expiry implied review or support")
	}
	r.okfNoApproval(ctx, claim)
	r.okfUnchanged(ctx, before)

	bad := r.checkpointPath(ctx, "broken.md", "---\nsources: [\n---\nUnknown[^s]\n")
	r.readerReady(ctx, bad)
	before = r.okfSnapshot(ctx)
	audit := r.okfFind(ctx, okfResource)
	if audit.Complete || audit.Total != nil || !slices.Contains(audit.Reasons, "malformed_frontmatter") || len(audit.Items) != 1 ||
		!sameLoadVersion(audit.Items[0].receipt, claim) {
		t.Fatal("malformed YAML produced a definitive citation total or hid a valid citation")
	}
	r.okfNoApproval(ctx, claim)
	r.okfUnchanged(ctx, before)
}
