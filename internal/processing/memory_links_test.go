package processing

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestMemoryDiscoveryLinkSpans(t *testing.T) {
	t.Parallel()
	raw := "\ufeff---\r\ntitle: '[[hidden]]'\r\n---\r\né [inline](<a b.md#H%201> \"title\") [[wiki#Topic|show]] [ref][Name] [name][] [name]\r\n\r\n" +
		strings.Repeat("x", 300<<10) + "\r\n\r\n[name]: <d.md#go> 'title'\r\n"
	m, err := ParseMemoryMarkdown(t.Context(), []byte(raw))
	require.NoError(t, err)
	got, err := MemoryLinks(t.Context(), m)
	require.NoError(t, err)
	want := []string{`[inline](<a b.md#H%201> "title")`, "[[wiki#Topic|show]]", "[ref][Name]", "[name][]", "[name]"}
	require.Len(t, got, len(want))
	for i, link := range got {
		require.Equal(t, want[i], raw[link.Start:link.End])
		require.Equal(t, []string{"a b.md", "wiki", "d.md", "d.md", "d.md"}[i], link.Destination)
		require.Equal(t, []string{"H%201", "Topic", "go", "go", "go"}[i], link.Fragment)
	}
}

func TestMemoryDiscoveryLinkContexts(t *testing.T) {
	t.Parallel()
	raw := "é[^a][^a] [^b] \\[^escaped] \\[[escaped]] \\[no](no.md) " +
		"`[[fake]] [^fake]` ``[x](x.md) ` [^no]`` <span>[[html]] [^html]</span> " +
		"![alt [^image]](img) ![[image]] [^linked](https://example.org) [[yes|[^wiki]]] " +
		"[ref [^ref]][label] [web](mailto:a@example.org)\n\n" +
		"[label]: https://example.org\n\n[^note]: [x](x.md) [^ignored]\n    [[more]]\n\n" +
		"```md\n[[fake]] [^fake]\n```\n\n    [[indented]]\n\n<div>\n[[html]]\n</div>\n\n" +
		"> [real](ok.md)\n\n- [[second]]\n"
	m, err := ParseMemoryMarkdown(t.Context(), []byte(raw))
	require.NoError(t, err)
	got, err := MemoryLinks(t.Context(), m)
	require.NoError(t, err)
	var destinations, labels []string
	for _, link := range got {
		destinations = append(destinations, link.Destination)
	}
	require.Equal(t, []string{"yes", "ok.md", "second"}, destinations)
	spans, err := memoryCitationSpans(t.Context(), m)
	require.NoError(t, err)
	for _, span := range spans {
		labels = append(labels, raw[span.Start:span.End])
	}
	require.Equal(t, []string{"[^a]", "[^a]", "[^b]"}, labels)
}

func TestMemoryDiscoveryLinkUnclosedHTML(t *testing.T) {
	t.Parallel()
	for _, prefix := range []string{
		"Set <your-key> first ",
		"Set <!-- unfinished ",
		"<!-- unfinished\n\n```md\n[^code] [[code]]\n```\n\n",
		"<your-key>\n",
		"Set <span> <span>[^hidden] [[hidden]]</span> ",
		"Set <outer> <SPAN title='>'><em>[^hidden] [[hidden]]</em></span> ",
		"Set <!-- [^hidden] [[hidden]] --> then <!-- unfinished ",
		"Set " + strings.Repeat("<your-key> <!-- ", 8192) + "<i>[^hidden] [[hidden]]</i> ",
		"Set <your-key> first `<other>` ",
	} {
		raw := "\ufeff---\r\ntype: Note\r\n---\r\n" + prefix + "[^s] [next](next.md) `</your-key>`"
		m, err := ParseMemoryMarkdown(t.Context(), []byte(raw))
		require.NoError(t, err)
		spans, err := memoryCitationSpans(t.Context(), m)
		require.NoError(t, err)
		start := strings.Index(raw, "[^s]")
		require.Equal(t, []MemorySpan{{Start: start, End: start + len("[^s]")}}, spans)
		links, err := MemoryLinks(t.Context(), m)
		require.NoError(t, err)
		require.Len(t, links, 1)
		require.Equal(t, "next.md", links[0].Destination)
		require.Equal(t, "[next](next.md)", raw[links[0].Start:links[0].End])
		require.Equal(t, raw, string(m.Raw))
	}
}

func TestMemoryDiscoveryLinkLimits(t *testing.T) {
	t.Parallel()
	m, err := ParseMemoryMarkdown(t.Context(), []byte(strings.Repeat("[[a]] ", 4097)))
	require.NoError(t, err)
	links, err := MemoryLinks(t.Context(), m)
	require.ErrorIs(t, err, ErrMemoryLimit)
	require.Empty(t, links)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err = MemoryLinks(ctx, m)
	require.ErrorIs(t, err, context.Canceled)
}

func TestMemoryDiscoveryLinkExclusions(t *testing.T) {
	t.Parallel()
	for _, raw := range []string{
		"---\nprivate_key: '[[secret]]'\n",
		"[^id]: example\n    [fake](fake.md)\n",
		"See <https://example.invalid/[[example]]> and <https://example.invalid/[^id]>.",
		"\\[[escaped]]\n\n[escaped]: e.md",
		"[^id]: [hidden](fake.md)\n    [[more]]\n",
		"See <!-- before\n[hidden](ignore.md)\nafter -->.",
	} {
		m, err := ParseMemoryMarkdown(t.Context(), []byte(raw))
		require.NoError(t, err)
		links, err := MemoryLinks(t.Context(), m)
		require.NoError(t, err)
		require.Empty(t, links, raw)
		spans, err := memoryCitationSpans(t.Context(), m)
		require.NoError(t, err)
		require.Empty(t, spans, raw)
	}
}

func TestMemoryDiscoveryLinkProse(t *testing.T) {
	t.Parallel()
	for _, raw := range []string{
		"unmatched ` then [yes](a.md)",
		"[yes](a.md)\n-------",
		"[bad](bad.md (nested (title) ) [yes](a.md)",
		strings.Repeat("[bad](bad.md (", 4096) + " [yes](a.md)",
		"[yes](a.md)\n\n---",
		"| A | B |\n| - | - |\n| [yes](a.md) | text |",
		"---\nx: [\n---\n[yes](a.md)",
		"[[a.md]]",
		"[yes](\na.md\n)",
		"[[a.md]]\n\n[^id]: note",
	} {
		m, err := ParseMemoryMarkdown(t.Context(), []byte(raw))
		require.NoError(t, err)
		links, err := MemoryLinks(t.Context(), m)
		require.NoError(t, err)
		require.Len(t, links, 1, raw)
		require.Equal(t, "a.md", links[0].Destination, raw)
	}
}

func TestMemoryDiscoveryLinksIndependentLimits(t *testing.T) {
	t.Parallel()
	m, err := ParseMemoryMarkdown(t.Context(), []byte(strings.Repeat("[^x] ", 4097)+"[real](x.md)"))
	require.NoError(t, err)
	links, err := MemoryLinks(t.Context(), m)
	require.NoError(t, err)
	require.Len(t, links, 1)
	require.Equal(t, "x.md", links[0].Destination)
	_, err = memoryCitationSpans(t.Context(), m)
	require.ErrorIs(t, err, ErrMemoryLimit)
	m, err = ParseMemoryMarkdown(t.Context(), []byte(strings.Repeat("[x][r] ", 4096)+"\n\n[r]: a.md#fragment"))
	require.NoError(t, err)
	links, err = MemoryLinks(t.Context(), m)
	require.NoError(t, err)
	require.Len(t, links, 4096)
	require.Equal(t, "fragment", links[4095].Fragment)
}
