package api

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"go.kenn.io/docbank/internal/processing"
	"go.kenn.io/docbank/internal/store"
)

func TestMemoryDiscoveryInspectReceipt(t *testing.T) {
	t.Parallel()
	a := sample(t, "a.md", "---\nsources: {id: s, resource: R}\n---\né[^s]")
	a.Eligible, a.Readiness = false, "not_indexed"
	q := InspectMemoryCitationsRequest{CollectionID: a.Ref.CollectionID, LineageID: a.Ref.LineageID}
	r, err := inspectCitations(t.Context(), a, q)
	require.NoError(t, err)
	require.Equal(t, a.Ref, r.Observation)
	require.Equal(t, a.Readiness, r.Readiness)
	require.Equal(t, "Support unchecked", r.Support)
	require.Contains(t, r.Syntax, "[^id]")
	require.Len(t, r.Labels, 1)
	require.Equal(t, "R", r.Labels[0].Resource)
	reordered := sample(t, "a.md", "---\nsources: [{id: other, resource: X}, {id: s, resource: R}]\n---\né[^s]")
	reordered.Ref.LineageID = q.LineageID
	updated, err := inspectCitations(t.Context(), reordered, q)
	require.NoError(t, err)
	require.NotEqual(t, r.Observation.ContentVersionID, updated.Observation.ContentVersionID)
	require.NotEqual(t, r.Observation.SHA256, updated.Observation.SHA256)
	require.NotEqual(t, r.Labels[0].Spans, updated.Labels[0].Spans)
	require.Equal(t, []int{1}, updated.Labels[0].SourceIndices)
	require.Equal(t, "R", updated.Labels[0].Resource)
	other := sample(t, "a.md", string(a.Markdown.Raw))
	_, err = inspectCitations(t.Context(), other, q)
	require.ErrorIs(t, err, store.ErrMemoryUnavailable)
	other.Ref.LineageID = q.LineageID
	other.Ref.CollectionID = "other"
	_, err = inspectCitations(t.Context(), other, q)
	require.ErrorIs(t, err, store.ErrMemoryUnavailable)
	a.Unavailable = true
	r, err = inspectCitations(t.Context(), a, q)
	require.ErrorIs(t, err, store.ErrMemoryUnavailable)
	require.Empty(t, r.Labels)
}

func TestMemoryDiscoveryInspectSelection(t *testing.T) {
	t.Parallel()
	reader := memoryReader{}
	_, err := reader.inspectCitations(t.Context(), InspectMemoryCitationsRequest{})
	require.ErrorIs(t, err, processing.ErrMemoryInvalid)
	n := sample(t, "a.md", "---\nsources: [\n---\n[^x]")
	q := InspectMemoryCitationsRequest{CollectionID: n.Ref.CollectionID, LineageID: n.Ref.LineageID}
	_, err = inspectCitations(t.Context(), n, q)
	require.ErrorIs(t, err, processing.ErrMemoryInvalid)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err = reader.inspectCitations(ctx, q)
	require.ErrorIs(t, err, context.Canceled)
}

func TestMemoryDiscoveryReverse(t *testing.T) {
	t.Parallel()
	a := sample(t, "a.md", "---\ntitle: Alpha\nsources: {id: x, resource: R}\n---\n[^x] [^x]")
	a.Eligible, a.Reason = false, "retrieval_excluded"
	b := sample(t, "b.md", "---\nsources: [{id: x, resource: R}, {id: x, resource: R}]\n---\n[^x]")
	c := sample(t, "c.md", "---\nsources: {id: x, resource: r}\n---\n[^x] [R](R) [^absent]")
	q := FindMemoryCitationsRequest{Resource: "R"}
	r, err := findCiting(t.Context(), []discoveryNote{a, b, c}, q)
	require.NoError(t, err)
	require.True(t, r.Complete)
	require.Equal(t, new(1), r.Total)
	require.Len(t, r.Items, 1)
	require.Equal(t, "a.md", r.Items[0].Path)
	require.Equal(t, "Alpha", r.Items[0].Title)
	require.Equal(t, "retrieval_excluded", r.Items[0].Reason)
	require.Equal(t, a.Ref, r.Items[0].MemoryObservation)
	require.Equal(t, 2, r.Items[0].Labels[0].Count)
	require.Len(t, r.Diagnostics, 1)
	require.Equal(t, "ambiguous", r.Diagnostics[0].Status)
	require.Equal(t, "b.md", r.Diagnostics[0].Path)
	a.Unavailable = true
	r, err = findCiting(t.Context(), []discoveryNote{a, c}, q)
	require.NoError(t, err)
	require.False(t, r.Complete)
	require.Empty(t, r.Items)
	require.Nil(t, r.Total)
	require.Equal(t, []string{"unavailable"}, r.Reasons)
}

func TestMemoryDiscoveryReversePlaceholder(t *testing.T) {
	t.Parallel()
	n := sample(t, "keys.md", "---\nsources: {id: s, resource: R}\n---\nSet <your-key> first [^s]")
	r, err := findCiting(t.Context(), []discoveryNote{n}, FindMemoryCitationsRequest{Resource: "R"})
	require.NoError(t, err)
	require.True(t, r.Complete)
	require.Equal(t, new(1), r.Total)
	require.Len(t, r.Items, 1)
	require.Equal(t, n.Ref, r.Items[0].MemoryObservation)
	require.Equal(t, 1, r.Items[0].Count)
	require.Len(t, r.Items[0].Labels, 1)
	require.Equal(t, "s", r.Items[0].Labels[0].Label)
	require.Empty(t, r.Diagnostics)
}

func TestMemoryDiscoveryReverseThematicBreak(t *testing.T) {
	t.Parallel()
	q := FindMemoryCitationsRequest{Resource: "R"}
	plain := sample(t, "plain.md", "---\nPlain prose [^s]")
	r, err := findCiting(t.Context(), []discoveryNote{plain}, q)
	require.NoError(t, err)
	require.True(t, r.Complete)
	require.Equal(t, new(0), r.Total)
	require.Empty(t, r.Diagnostics)
	require.Empty(t, r.Reasons)

	unclosed := sample(t, "broken.md", "\ufeff---\r\n# comment\r\nsources: {id: s, resource: R}\r\n[^s]")
	r, err = findCiting(t.Context(), []discoveryNote{plain, unclosed}, q)
	require.NoError(t, err)
	require.False(t, r.Complete)
	require.Nil(t, r.Total)
	require.Equal(t, []string{"malformed_frontmatter"}, r.Reasons)
	require.Empty(t, r.Items)
	require.Empty(t, r.Diagnostics)
}

func TestMemoryDiscoveryReverseLiteral(t *testing.T) {
	t.Parallel()
	a := sample(t, "a.md", "---\nsources: [{id: x, resource: ' R '}, {id: y, resource: ' R '}, {id: z, resource: R}, {id: bad}]\n---\n[^missing] [^y] [^x] [^bad] [^y] [^z]")
	a.Eligible, a.Reason, a.Readiness = false, "not_indexed", "not_indexed"
	b := sample(t, "b.md", "---\nsources: {resource: ' R '}\n---\n[R](R)")
	c := sample(t, "sub/index.md", "---\nsources: {id: x, resource: ' R '}\n---\n[^x]")
	d := sample(t, "log.md", string(a.Markdown.Raw))
	d.Unavailable = true
	r, err := findCiting(t.Context(), []discoveryNote{b, a, d, c, a}, FindMemoryCitationsRequest{Resource: " R "})
	require.NoError(t, err)
	require.True(t, r.Complete)
	require.Equal(t, new(1), r.Total)
	require.Len(t, r.Items, 1)
	item := r.Items[0]
	require.Equal(t, "not_indexed", item.Readiness)
	require.Equal(t, 3, item.Count)
	require.Len(t, item.Labels, 2)
	require.Equal(t, "y", item.Labels[0].Label)
	require.Equal(t, "x", item.Labels[1].Label)
	require.Len(t, r.Diagnostics, 2)
	require.Equal(t, "unmatched", r.Diagnostics[0].Status)
	require.Equal(t, "invalid_resource", r.Diagnostics[1].Status)
}

func TestMemoryDiscoveryReverseRebuild(t *testing.T) {
	t.Parallel()
	const body = "---\nsources: {id: s, resource: R}\n---\n[^s]"
	q := FindMemoryCitationsRequest{Resource: "R"}
	first := sample(t, "a.md", body)
	second := sample(t, "a.md", strings.Replace(body, "R", "R/", 1))
	for _, notes := range [][]discoveryNote{{first}, {second}, nil, {first}, nil} {
		r, err := findCiting(t.Context(), notes, q)
		require.NoError(t, err)
		require.Empty(t, r.Diagnostics)
		if len(notes) > 0 && notes[0].Ref.Equal(first.Ref) {
			require.Len(t, r.Items, 1)
			require.Equal(t, first.Ref, r.Items[0].MemoryObservation)
		} else {
			require.Empty(t, r.Items)
			require.Equal(t, new(0), r.Total)
		}
	}
	malformed := sample(t, "bad.md", "---\nx: [\n---\n[^secret]")
	large := sample(t, "large.md", strings.Repeat("[^a] ", 4097))
	unreadable := sample(t, "missing.md", body)
	unreadable.Unavailable, unreadable.Reason = true, "private_error_detail"
	r, err := findCiting(t.Context(), []discoveryNote{large, unreadable, malformed, first}, q)
	require.NoError(t, err)
	require.False(t, r.Complete)
	require.Len(t, r.Items, 1)
	require.Nil(t, r.Total)
	require.ElementsMatch(t, []string{"malformed_frontmatter", "unavailable", "limit"}, r.Reasons)
	data, err := json.Marshal(r)
	require.NoError(t, err)
	for _, s := range []string{`"total"`, "private_error_detail", "secret"} {
		require.NotContains(t, string(data), s)
	}
}

func TestMemoryDiscoveryReversePaging(t *testing.T) {
	t.Parallel()
	const header = "---\nsources: {id: s, resource: R}\n---\n"
	b := sample(t, "b.md", header+"[^s]")
	a := sample(t, "a.md", header+"[^none] [^s] [^other]")
	q := FindMemoryCitationsRequest{Resource: "R", Limit: 1}
	for offset, want := range []string{"none", "a.md", "other", "b.md"} {
		r, err := findCitingPage(t.Context(), []discoveryNote{b, a}, q, offset)
		require.NoError(t, err)
		require.Equal(t, new(2), r.Total)
		require.Equal(t, offset < 3, r.Truncated)
		require.Equal(t, 1, len(r.Items)+len(r.Diagnostics))
		if len(r.Items) > 0 {
			require.Equal(t, want, r.Items[0].Path)
		} else {
			require.Equal(t, want, r.Diagnostics[0].Label)
		}
	}
	_, err := findCitingPage(t.Context(), []discoveryNote{b, a}, q, 4)
	require.ErrorIs(t, err, store.ErrMemoryStale)
	q.Cursor = "unsigned"
	_, err = findCiting(t.Context(), []discoveryNote{b, a}, q)
	require.ErrorIs(t, err, processing.ErrMemoryInvalid)
}

func TestMemoryDiscoveryReverseCoverageAfterPage(t *testing.T) {
	t.Parallel()
	var notes []discoveryNote
	for i := 20; i >= 0; i-- {
		notes = append(notes, sample(t, fmt.Sprintf("%02d.md", i), "---\nsources: {id: s, resource: R}\n---\n[^s]"))
	}
	notes = append(notes, sample(t, "z.md", "---\nbroken: [\n---\n"))
	q := FindMemoryCitationsRequest{Resource: "R"}
	r, err := findCiting(t.Context(), notes, q)
	require.NoError(t, err)
	require.Len(t, r.Items, 20)
	require.Equal(t, "00.md", r.Items[0].Path)
	require.Equal(t, "20.md", notes[0].Ref.Path)
	require.True(t, r.Truncated)
	require.False(t, r.Complete)
	require.Nil(t, r.Total)
	next, err := findCitingPage(t.Context(), notes, q, 20)
	require.NoError(t, err)
	require.Len(t, next.Items, 1)
	require.Equal(t, "20.md", next.Items[0].Path)
	require.False(t, next.Truncated)
	require.False(t, next.Complete)
	require.Nil(t, next.Total)
}

func TestMemoryDiscoveryReverseOutputLimit(t *testing.T) {
	t.Parallel()
	// Repeated scalar aliases expand in the reply even for small originals.
	q := FindMemoryCitationsRequest{Resource: strings.Repeat("x", 8<<10)}
	var header, body strings.Builder
	fmt.Fprintf(&header, "---\nr: &r '%s'\nsources:\n", q.Resource)
	for i := range 80 {
		fmt.Fprintf(&header, "- {id: s%d, resource: *r}\n", i)
		fmt.Fprintf(&body, "[^s%d]", i)
	}
	raw := header.String() + "---\n" + body.String()
	notes := []discoveryNote{sample(t, "a.md", raw), sample(t, "b.md", raw)}
	_, err := findCiting(t.Context(), notes, q)
	require.ErrorIs(t, err, processing.ErrMemoryLimit)
	q.Limit = 1
	r, err := findCiting(t.Context(), notes, q)
	require.NoError(t, err)
	require.True(t, r.Truncated)
	require.Equal(t, new(2), r.Total)
}

func TestMemoryDiscoveryReverseScope(t *testing.T) {
	t.Parallel()
	a := sample(t, "a.md", "---\nsources: {id: s, resource: R}\n---\n[^s]")
	b := sample(t, "b.md", "---\nsources: {id: x, resource: R}\n---\n[^missing]")
	q := FindMemoryCitationsRequest{CollectionID: a.Ref.CollectionID, Resource: "R"}
	require.NoError(t, q.Validate())
	require.NoError(t, (InspectMemoryCitationsRequest{CollectionID: q.CollectionID, LineageID: a.Ref.LineageID}).Validate())
	require.Error(t, (InspectMemoryCitationsRequest{CollectionID: q.CollectionID}).Validate())
	require.Error(t, (FindMemoryCitationsRequest{Resource: "R"}).Validate())
	for _, mutate := range []func(*discoveryNote){
		func(n *discoveryNote) { n.Ref.CollectionID = "other" },
		func(n *discoveryNote) { n.Ref.VaultID = "other" },
		func(n *discoveryNote) { n.Ref.LineageID = a.Ref.LineageID },
		func(n *discoveryNote) { n.Ref.Path = a.Ref.Path },
		func(n *discoveryNote) { n.Snapshot[0]++ },
	} {
		changed := b
		mutate(&changed)
		r, err := findCiting(t.Context(), []discoveryNote{a, changed}, q)
		require.Error(t, err)
		require.Empty(t, r.Items)
		require.Empty(t, r.Diagnostics)
		require.Nil(t, r.Total)
	}
}

func TestMemoryDiscoveryReverseInvalid(t *testing.T) {
	t.Parallel()
	for _, q := range []FindMemoryCitationsRequest{{}, {Resource: " \t "}, {Resource: "R", Limit: -1}, {Resource: "R", Limit: 101}} {
		_, err := findCiting(t.Context(), nil, q)
		require.ErrorIs(t, err, processing.ErrMemoryInvalid)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := findCiting(ctx, nil, FindMemoryCitationsRequest{Resource: "R"})
	require.ErrorIs(t, err, context.Canceled)
}
