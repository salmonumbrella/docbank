package api

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"go.kenn.io/docbank/internal/processing"
	"go.kenn.io/docbank/internal/store"
)

func TestMemoryDiscoveryLinks(t *testing.T) {
	t.Parallel()
	a := sample(t, "ops/a.md", "[local](b.md) [[Plan|go]] [bad](%2e%2e/%2e%2e/x.md) `[[fake]]`")
	b := sample(t, "ops/b.md", "# Local")
	notes := []discoveryNote{a, b, sample(t, "b.md", "# Other"),
		sample(t, "x.md", "---\ntitle: Plan\n---\n"), sample(t, "y.md", "---\ntitle: Plan\n---\n")}
	q := ListMemoryLinksRequest{Direction: "from", LineageID: a.Ref.LineageID}
	r, err := listLinks(t.Context(), notes, q)
	require.NoError(t, err)
	require.Len(t, r.Items, 3)
	require.Equal(t, b.Ref.LineageID, r.Items[0].Target.LineageID)
	require.Equal(t, "ambiguous", r.Items[1].Status)
	require.Equal(t, "unresolved", r.Items[2].Status)
	q.Direction, q.LineageID = "to", b.Ref.LineageID
	r, err = listLinks(t.Context(), notes, q)
	require.NoError(t, err)
	require.Len(t, r.Items, 1)
	require.Equal(t, a.Ref.LineageID, r.Items[0].Source.LineageID)
}

func TestMemoryDiscoveryOKFPaths(t *testing.T) {
	t.Parallel()
	const body = "\ufeff---\r\ntype: Page\r\nstatus: deprecated\r\nsuperseded_by: /guide.md\r\nresource: ./guide.md\r\nsources: [{id: 文, resource: '/guide.md'}, {resource: https://example.invalid}, {resource: some prose}]\r\ncomputation: ./guide.md\r\nexecutor: {resource: ./guide.md}\r\nattester: {resource: /guide.md}\r\n---\r\n" +
		"[root](/guide.md) [local](./guide.md) [[guide.md]] [missing](gone.md) [[Twin]] [escape](%2e%2e/guide.md)"
	a := sample(t, "ops/a.md", body)
	root := sample(t, "guide.md", "---\ntype: Page\n---\n")
	local := sample(t, "ops/guide.md", "---\ntype: Page\n---\n")
	denied := sample(t, "ops/gone.md", "---\ntype: Page\n---\n")
	denied.Eligible = false
	notes := []discoveryNote{a, root, local, denied, sample(t, "other/gone.md", ""), sample(t, "one.md", "---\ntitle: Twin\n---\n"), sample(t, "two.md", "---\naliases: [Twin]\n---\n")}
	q := ListMemoryLinksRequest{Direction: "from", LineageID: a.Ref.LineageID}
	r, err := listLinks(t.Context(), notes, q)
	require.NoError(t, err)
	require.Len(t, r.Items, 12)
	for i, target := range []discoveryNote{root, local, root, local, local, root, root, local, local} {
		item := r.Items[i]
		require.NotNil(t, item.Target)
		require.Equal(t, target.Ref, *item.Target)
		require.Equal(t, i != 8, item.OKFEdge)
		require.Contains(t, body[item.Start:item.End], item.Destination)
	}
	for _, status := range []string{"unresolved", "ambiguous"} {
		q.Status = status
		filtered, err := listLinks(t.Context(), notes, q)
		require.NoError(t, err)
		want := 2
		if status == "ambiguous" {
			want = 1
		}
		require.Len(t, filtered.Items, want)
		for _, item := range filtered.Items {
			require.Nil(t, item.Target)
			require.Equal(t, status, item.Status)
		}
	}
	plain := sample(t, "plain.md", "---\n\n[still prose](guide.md)")
	r, err = listLinks(t.Context(), []discoveryNote{plain, root}, ListMemoryLinksRequest{Direction: "from", LineageID: plain.Ref.LineageID})
	require.NoError(t, err)
	require.Len(t, r.Items, 1)
	require.False(t, r.Items[0].OKFEdge)
}

func TestMemoryDiscoveryLinkRevenueSources(t *testing.T) {
	t.Parallel()
	const policy = "policies/revenue-recognition.md"
	index := sample(t, "index.md", "---\nokf_version: \"0.3\"\n---\n# Catalog")
	root := sample(t, policy, "---\ntype: Policy\n---\n# Company policy")
	near := sample(t, "metrics/"+policy, "---\ntype: Policy\n---\n# Metrics policy")
	revenue := sample(t, "metrics/revenue.md", `---
type: Metric
title: Revenue
sources:
  - id: metrics
    resource: policies/revenue-recognition.md
  - id: company
    resource: /policies/revenue-recognition.md
---
`)
	q := ListMemoryLinksRequest{CollectionID: revenue.Ref.CollectionID, Direction: "from", LineageID: revenue.Ref.LineageID}
	r, err := listLinks(t.Context(), []discoveryNote{index, revenue, root, near}, q)
	require.NoError(t, err)
	require.Len(t, r.Items, 2)
	for i, target := range []discoveryNote{near, root} {
		item := r.Items[i]
		require.Equal(t, "sources.resource", item.Kind)
		require.Equal(t, "resolved", item.Status)
		require.True(t, item.OKFEdge)
		require.Equal(t, &target.Ref, item.Target)
	}
	require.Equal(t, policy, r.Items[0].Destination)
	require.Equal(t, "/"+policy, r.Items[1].Destination)

	// Losing the nearer policy must not redirect a bare resource to the root.
	after, err := listLinks(t.Context(), []discoveryNote{index, revenue, root}, q)
	require.NoError(t, err)
	require.Len(t, after.Items, 2)
	require.Equal(t, policy, after.Items[0].Destination)
	require.Equal(t, "unresolved", after.Items[0].Status)
	require.Nil(t, after.Items[0].Target)
	require.False(t, after.Items[0].OKFEdge)
	require.Equal(t, r.Items[1], after.Items[1])
}

func TestMemoryDiscoveryLogLinks(t *testing.T) {
	t.Parallel()
	guide := sample(t, "guide.md", "# Guide")
	a := sample(t, "a.md", "[guide](guide.md)")
	index := sample(t, "index.md", "* [Guide](guide.md)")
	log := sample(t, "log.md", "# Changes\r\n## 2024-02-29\r\n- é [one](guide.md)\r\n  [two](guide.md)\r\n")
	denied := sample(t, "hidden.md", "[guide](guide.md)")
	denied.Eligible = false
	notes := []discoveryNote{log, index, denied, guide, a}
	q := ListMemoryLinksRequest{Direction: "to", LineageID: guide.Ref.LineageID, Limit: 1}
	r, err := listLinks(t.Context(), notes, q)
	require.NoError(t, err)
	require.Len(t, r.Items, 4)
	require.Equal(t, 3, r.ReferringLineages)
	require.Equal(t, 4, r.Occurrences)
	require.Equal(t, 1, r.ReferringNotes)
	require.Equal(t, []MemoryLinkCount{{"note", 1, 1}, {"index", 1, 1}, {"log", 1, 2}}, r.BySourceKind)
	for i, kind := range []string{"note", "index", "log", "log"} {
		require.Equal(t, kind, r.Items[i].SourceKind)
		if kind == "log" {
			require.Equal(t, "2024-02-29", r.Items[i].EditorialDate)
		} else {
			require.Empty(t, r.Items[i].EditorialDate)
		}
	}
	q.SourceKind = "log"
	r, err = listLinks(t.Context(), notes, q)
	require.NoError(t, err)
	require.Len(t, r.Items, 2)
	require.Zero(t, r.ReferringNotes)
	bad := sample(t, "log.md", "---\ntype: Note\n---\n## yesterday\n- [undated](guide.md)\n")
	r, err = listLinks(t.Context(), []discoveryNote{guide, bad}, q)
	require.NoError(t, err)
	require.Len(t, r.Items, 1)
	require.Equal(t, "log", r.Items[0].OKFKind)
	require.Empty(t, r.Items[0].EditorialDate)
}

func TestMemoryDiscoveryLinkBoundaries(t *testing.T) {
	t.Parallel()
	a := sample(t, "a.md", "# Café\n\n[dup](target.md#Dup) [self](#Caf%C3%A9) [missing](target.md#Missing) [[Title]] [late][id]\n\n~~~\n[[fake]]\n~~~\n\n"+strings.Repeat("z", 300<<10)+"\n\n[id]: target.md\n")
	b := sample(t, "target.md", "---\ntitle: Title\n---\n# Dup\n# Dup")
	twin := sample(t, "hidden.md", string(b.Markdown.Raw))
	twin.Eligible = false
	q := ListMemoryLinksRequest{Direction: "from", LineageID: a.Ref.LineageID}
	got, err := listLinks(t.Context(), []discoveryNote{twin, b, a}, q)
	require.NoError(t, err)
	require.Len(t, got.Items, 5)
	require.Equal(t, "ambiguous", got.Items[0].Status)
	require.Nil(t, got.Items[0].Target)
	require.Equal(t, a.Ref, *got.Items[1].Target)
	require.Equal(t, "unresolved", got.Items[2].Status)
	require.Equal(t, b.Ref, *got.Items[3].Target)
	require.Equal(t, b.Ref, *got.Items[4].Target)
	visible, err := listLinks(t.Context(), []discoveryNote{a, b}, q)
	require.NoError(t, err)
	require.Equal(t, visible, got)
	q.Direction, q.LineageID = "to", b.Ref.LineageID
	next := sample(t, b.Ref.Path, string(b.Markdown.Raw))
	for _, notes := range [][]discoveryNote{{a}, {a, next}} {
		_, err = listLinks(t.Context(), notes, q)
		require.ErrorIs(t, err, store.ErrMemoryUnavailable)
	}
	q.LineageID = next.Ref.LineageID
	got, err = listLinks(t.Context(), []discoveryNote{a, next}, q)
	require.NoError(t, err)
	require.Len(t, got.Items, 2)
	require.Equal(t, next.Ref, *got.Items[0].Target)
}

func TestMemoryDiscoveryLinkUnsafeTargets(t *testing.T) {
	t.Parallel()
	unsafe := []string{"//server/guide.md", "C:/guide.md", "C:\\guide.md", "../guide.md", "%2fguide.md", "%5cguide.md", "%00guide.md", "%252fguide.md", "sub%2fguide.md", "%zz", "%ff", "./../guide.md"}
	var body strings.Builder
	for _, target := range unsafe {
		body.WriteString("[x](" + target + ") ")
	}
	a := sample(t, "a.md", body.String())
	notes := []discoveryNote{a, sample(t, "guide.md", ""), sample(t, "sub/guide.md", ""), sample(t, "server/guide.md", "")}
	r, err := listLinks(t.Context(), notes, ListMemoryLinksRequest{Direction: "broken"})
	require.NoError(t, err)
	require.Len(t, r.Items, len(unsafe))
	for _, item := range r.Items {
		require.Nil(t, item.Target)
		require.Equal(t, "unresolved", item.Status)
	}
	for _, q := range []ListMemoryLinksRequest{{}, {Direction: "to"}, {Direction: "from"}, {Direction: "broken", SourceKind: "concept"}, {Direction: "broken", Status: "resolved"}, {Direction: "broken", Limit: 101}} {
		_, err = listLinks(t.Context(), notes, q)
		require.ErrorIs(t, err, processing.ErrMemoryInvalid)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err = listLinks(ctx, notes, ListMemoryLinksRequest{Direction: "broken"})
	require.ErrorIs(t, err, context.Canceled)
}

func TestMemoryDiscoveryLinkSelectors(t *testing.T) {
	t.Parallel()
	a := sample(t, "ops/a.md", "[path](../b.md) [[b]] [[C]] [[D]] [[Titles]] [encoded](%C3%A9.md) [absent](b.md) [[../b]]")
	b := sample(t, "b.md", "---\ntitle: C\naliases: [D,D]\n---\n")
	c := sample(t, "ops/é.md", "")
	left, right := sample(t, "left/Titles.md", ""), sample(t, "right/Titles.md", "")
	q := ListMemoryLinksRequest{CollectionID: a.Ref.CollectionID, LineageID: a.Ref.LineageID, Direction: "from"}
	require.NoError(t, q.Validate())
	r, err := listLinks(t.Context(), []discoveryNote{c, b, left, a, right, a}, q)
	require.NoError(t, err)
	require.Equal(t, 8, r.Occurrences)
	require.Equal(t, 1, r.ReferringLineages)
	for i, method := range []string{"exact", "basename", "title", "alias", "", "exact", "", "omitted_extension"} {
		require.Equal(t, method, r.Items[i].Resolution)
		require.False(t, r.Items[i].OKFEdge)
	}
	require.Equal(t, "ambiguous", r.Items[4].Status)
	require.Equal(t, "unresolved", r.Items[6].Status)
	q.CollectionID = "00000000-0000-4000-8000-000000000009"
	_, err = listLinks(t.Context(), []discoveryNote{a}, q)
	require.ErrorIs(t, err, store.ErrMemoryUnavailable)
	q.CollectionID = ""
	require.ErrorIs(t, q.Validate(), processing.ErrMemoryInvalid)
	_, err = listLinks(t.Context(), []discoveryNote{a, sample(t, "ops/a.md", "new")}, q)
	require.ErrorIs(t, err, store.ErrMemoryStale)
	a.Unavailable = true
	_, err = listLinks(t.Context(), []discoveryNote{a}, q)
	require.ErrorIs(t, err, store.ErrMemoryUnknown)
}

func TestMemoryDiscoveryLinkBudgets(t *testing.T) {
	t.Parallel()
	const header = "---\ntype: Page\nresource: b.md\n---\n"
	a := sample(t, "a.md", header+strings.Repeat("[[b.md]] ", 4096))
	r, err := listLinks(t.Context(), []discoveryNote{a}, ListMemoryLinksRequest{Direction: "broken"})
	require.ErrorIs(t, err, processing.ErrMemoryLimit)
	require.Empty(t, r.Items)
}

func TestMemoryDiscoveryLinkPathScalars(t *testing.T) {
	t.Parallel()
	const raw = "---\ntype: Page\nresource: &src 'b.md'\nsources: [{resource: *src}, {resource: !!str b.md}]\ncomputation: |-\n  b.md\nstatus: draft\nsuperseded_by: b.md\n---\n"
	a := sample(t, "a.md", raw)
	b := sample(t, "b.md", "---\ntype: Page\n---\n")
	r, err := listLinks(t.Context(), []discoveryNote{a, b}, ListMemoryLinksRequest{Direction: "to", LineageID: b.Ref.LineageID})
	require.NoError(t, err)
	want := []string{"&src 'b.md'", "*src", "!!str b.md", "|-\n  b.md"}
	require.Len(t, r.Items, len(want))
	for i, item := range r.Items {
		require.True(t, item.OKFEdge)
		require.Equal(t, want[i], raw[item.Start:item.End])
	}
}

func TestMemoryDiscoveryLinkYAMLLineBreaks(t *testing.T) {
	t.Parallel()
	for _, sep := range []string{"\r", "\n", "\r\n", "\u0085", "\u2028", "\u2029"} {
		// The frontmatter fences use Markdown line endings. Inside the
		// payload, positions come from the YAML scanner.
		block := "|-" + sep + "  two.md"
		raw := "\ufeff---\r\ntype: Metric" + sep + "sources: [{id: 文, resource: 'one.md'}]" +
			sep + "computation: " + block + "\r\nresource: three.md\n---\n"
		a := sample(t, "metrics/a.md", raw)
		r, err := listLinks(t.Context(), []discoveryNote{a}, ListMemoryLinksRequest{Direction: "from", LineageID: a.Ref.LineageID})
		require.NoError(t, err, "separator %q", sep)
		require.Len(t, r.Items, 3, "separator %q", sep)
		for i, literal := range []string{"'one.md'", block, "three.md"} {
			start := strings.Index(raw, literal)
			require.Equal(t, start, r.Items[i].Start)
			require.Equal(t, start+len(literal), r.Items[i].End)
		}
	}
}
