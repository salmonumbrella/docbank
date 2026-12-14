package processing

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"go.kenn.io/docbank/document"
)

func inspectCitationFixture(t *testing.T, raw string) MemoryAttribution {
	t.Helper()
	m, err := ParseMemoryMarkdown(t.Context(), []byte(raw))
	require.NoError(t, err)
	r, err := InspectMemoryCitations(t.Context(), m, document.ParseOKF("a.md", m.Raw))
	require.NoError(t, err)
	return r
}

func TestMemoryDiscoveryInspect(t *testing.T) {
	t.Parallel()
	raw := "---\r\nsources: [{id: a, resource: R}, {id: b, resource: X}, {id: b, resource: X}]\r\n---\r\né[^a][^a] [^b] [^A] `[^z]`\r\n\r\n[^z]: example"
	r := inspectCitationFixture(t, raw)
	require.Len(t, r.Labels, 3)
	a := r.Labels[0]
	require.Equal(t, "matched", a.Status)
	require.Equal(t, "R", a.Resource)
	require.Equal(t, []int{0}, a.SourceIndices)
	require.Equal(t, 2, a.Count)
	require.Len(t, a.Spans, 2)
	require.Equal(t, strings.Index(raw, "[^a]"), a.Spans[0].Start)
	require.Equal(t, a.Spans[0].End, a.Spans[1].Start)
	for _, span := range a.Spans {
		require.Equal(t, "[^a]", raw[span.Start:span.End])
	}
	require.Equal(t, "ambiguous", r.Labels[1].Status)
	require.Equal(t, []int{1, 2}, r.Labels[1].SourceIndices)
	require.Empty(t, r.Labels[1].Resource)
	require.Equal(t, []string{"b"}, r.DuplicateIDs)
	require.Equal(t, "unmatched", r.Labels[2].Status)
	require.Empty(t, r.Labels[2].SourceIndices)
}

func TestMemoryDiscoveryLabelIdentity(t *testing.T) {
	t.Parallel()
	r := inspectCitationFixture(t, "\ufeff---\nsources: [{id: α, resource: ' R '}, {id: b, resource: B}]\n---\n文[^α]")
	s := inspectCitationFixture(t, "---\nsources: [null, 7, {resource: S}, {id: b, resource: B}, {id: α, resource: ' R '}]\n---\n文[^α]")
	require.Len(t, r.Labels, 1)
	require.Len(t, s.Labels, 1)
	require.Equal(t, " R ", r.Labels[0].Resource)
	require.Equal(t, r.Labels[0].Resource, s.Labels[0].Resource)
	require.Equal(t, []int{0}, r.Labels[0].SourceIndices)
	require.Equal(t, []int{4}, s.Labels[0].SourceIndices)
	require.NotEqual(t, r.Labels[0].Spans, s.Labels[0].Spans)
	require.Len(t, s.Sources, 5)
	require.Equal(t, "S", s.Sources[2].Resource)
	require.Equal(t, []int{0, 1, 2}, s.UnkeyedIndices)
	require.Equal(t, []int{0, 1}, s.ShapeErrors)
}

func TestMemoryDiscoveryInspectSourceShapes(t *testing.T) {
	t.Parallel()
	r := inspectCitationFixture(t, "---\nsources: [{id: a}, {id: b, resource: '  '}, {id: c, resource: 2}, {id: d, resource: false}, {id: e, resource: R}, {id: e}, {id: true, resource: R}, {id: '1', resource: '2'}]\n---\n[^a] [^b] [^c] [^d] [^e] [^1]")
	require.Len(t, r.Labels, 6)
	for i, label := range r.Labels[:4] {
		require.Equal(t, "invalid_resource", label.Status)
		require.Equal(t, []int{i}, label.SourceIndices)
		require.Empty(t, label.Resource)
	}
	require.Equal(t, "ambiguous", r.Labels[4].Status)
	require.Equal(t, "2", r.Labels[5].Resource)
	require.Equal(t, []int{7}, r.Labels[5].SourceIndices)
	require.Equal(t, []int{6}, r.UnkeyedIndices)
	require.Equal(t, []int{0}, inspectCitationFixture(t, "---\nsources: R\n---\n[^R]").ShapeErrors)
	one := inspectCitationFixture(t, "---\nsources: {id: x, resource: R}\n---\n[^x]")
	require.Equal(t, []int{0}, one.Labels[0].SourceIndices)
	require.Equal(t, "R", one.Labels[0].Resource)
}

func TestMemoryDiscoveryInspectEmptySources(t *testing.T) {
	t.Parallel()
	for _, raw := range []string{"[^a]", "---\nsources: null\n---\n[^a]", "---\nsources: ''\n---\n[^a]", "---\nsources: []\n---\n[^a]"} {
		n := document.ParseOKF("a.md", []byte(raw))
		var r MemoryAttribution
		indices, err := r.indexSources(t.Context(), n.Fields)
		require.NoError(t, err)
		require.Equal(t, map[string][]int{}, indices)
		require.Empty(t, r.Sources)
	}
}

func TestMemoryDiscoveryInspectLiteralIDs(t *testing.T) {
	t.Parallel()
	// The OKF reader preserves authored decimal labels as strings, including leading
	// zeros. Keep the same identity when a resource is missing.
	r := inspectCitationFixture(t, "---\nsources: [{id: 001, resource: R}, {id: '001'}, {id: 1, resource: S}, {id: 2}]\n---\n[^001] [^1] [^2]")
	require.Len(t, r.Labels, 3)
	require.Equal(t, "ambiguous", r.Labels[0].Status)
	require.Equal(t, []int{0, 1}, r.Labels[0].SourceIndices)
	require.Equal(t, "S", r.Labels[1].Resource)
	require.Equal(t, "invalid_resource", r.Labels[2].Status)
	require.Empty(t, inspectCitationFixture(t, "---\nsources: null\n---\n").Sources)
}

func TestMemoryDiscoveryInspectProse(t *testing.T) {
	t.Parallel()
	raw := "---\ntitle: '[^header]'\n---\n" +
		"\\[^escaped] `[^inline]` [^two words] [^a\u00a0b] [^] [^yes]\n\n" +
		"[^nav](page.md) [see [^inside]](https://example.invalid) ![img [^img]](pic) [[page|[^wiki]]]\n\n" +
		"[see [^reference]][ref]\n\n[ref]: page.md\n\n" +
		"[^def]: example [^example]\n\n    [^indent]\n\n~~~\n[^fence]\n~~~\n\n" +
		"<div>[^html]</div>\n\n<!-- [^comment] -->\n\n" +
		"> 文[^yes]\n"
	r := inspectCitationFixture(t, raw)
	require.Len(t, r.Labels, 1)
	require.Equal(t, "yes", r.Labels[0].Label)
	require.Equal(t, 2, r.Labels[0].Count)
	require.Equal(t, "unmatched", r.Labels[0].Status)
	require.Equal(t, strings.LastIndex(raw, "[^yes]"), r.Labels[0].Spans[1].Start)
}

func TestMemoryDiscoveryInspectPlaceholder(t *testing.T) {
	t.Parallel()
	const raw = "---\nsources: {id: s, resource: R}\n---\nSet <your-key> first [^s]"
	r := inspectCitationFixture(t, raw)
	require.Len(t, r.Labels, 1)
	label := r.Labels[0]
	require.Equal(t, "s", label.Label)
	require.Equal(t, "matched", label.Status)
	require.Equal(t, "R", label.Resource)
	require.Equal(t, 1, label.Count)
	require.Equal(t, []MemoryCitationSpan{{Start: strings.Index(raw, "[^s]"), End: len(raw)}}, label.Spans)
}

func TestMemoryDiscoveryInspectThematicBreak(t *testing.T) {
	t.Parallel()
	for _, raw := range []string{"---\nPlain prose [^s]", "\ufeff---\r\n\r\nPlain prose [^s]"} {
		r := inspectCitationFixture(t, raw)
		require.Empty(t, r.Sources)
		require.Len(t, r.Labels, 1)
		require.Equal(t, "unmatched", r.Labels[0].Status)
		require.Equal(t, strings.Index(raw, "[^s]"), r.Labels[0].Spans[0].Start)
	}
}

func TestMemoryDiscoveryInspectBoundaries(t *testing.T) {
	t.Parallel()
	for _, raw := range []string{"---\nx: [\n---\n[^x]", "---\nsources: [^x]", "---\na: b\na: c\n---\n[^x]"} {
		m, err := ParseMemoryMarkdown(t.Context(), []byte(raw))
		require.NoError(t, err)
		_, err = InspectMemoryCitations(t.Context(), m, document.ParseOKF("a.md", m.Raw))
		require.ErrorIs(t, err, ErrMemoryInvalid)
	}
	for _, raw := range []string{
		strings.Repeat("[^a] ", 4097),
		"---\nx: " + strings.Repeat("x", 256<<10) + "\n---\n[^x]",
		"---\nsources: [" + strings.Repeat("null, ", 4096) + "null]\n---\n[^x]",
		"---\nr: &r " + strings.Repeat("x", 128<<10) + "\nsources:\n" + strings.Repeat("- {resource: *r}\n", 9) + "---\n",
	} {
		m, err := ParseMemoryMarkdown(t.Context(), []byte(raw))
		require.NoError(t, err)
		r, err := InspectMemoryCitations(t.Context(), m, document.ParseOKF("a.md", m.Raw))
		require.ErrorIs(t, err, ErrMemoryLimit)
		require.Empty(t, r.Labels)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := InspectMemoryCitations(ctx, MemoryMarkdown{}, document.OKFNote{})
	require.ErrorIs(t, err, context.Canceled)
}
