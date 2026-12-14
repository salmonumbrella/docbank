package processing

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/yuin/goldmark/v2/ast"
	"go.kenn.io/docbank/document"
)

func TestMemoryMarkdownSpans(t *testing.T) {
	t.Parallel()
	pre := "\ufeff---\r\n# YAML\r\n---\r\n"
	part := "# A\r\n🙂\r\n~~~\r\n# fake\r\n~~~\r\n## B\r\nx\r\n\r\n"
	raw := []byte(pre + part + "A\r\n===\r\nz")
	original := bytes.Clone(raw)
	m, err := ParseMemoryMarkdown(t.Context(), raw)
	require.NoError(t, err)
	require.Equal(t, original, raw)
	require.Same(t, &raw[0], &m.Raw[0])
	require.Equal(t, len(pre), m.BodyStart)
	require.NotNil(t, m.Frontmatter)
	require.Equal(t, "# YAML\r\n", string(raw[m.Frontmatter.Start:m.Frontmatter.End]))
	require.Len(t, m.Headings, 3)
	h := m.Headings[0]
	require.Equal(t, part, string(m.Raw[h.Start:h.End]))
	require.Equal(t, h.End, m.Headings[1].End)
	require.Equal(t, "A", m.Headings[2].TitleMarkdown)
	require.Equal(t, len(raw), m.Headings[2].End)
	require.Equal(t, h.End, m.Headings[2].Start)
	require.Equal(t, bytes.Index(raw, []byte("## B")), m.Headings[1].Start)
	require.NotNil(t, m.Root)
	first, ok := m.Root.FirstChild().(*ast.Heading)
	require.True(t, ok)
	require.Zero(t, first.Pos())
	require.Equal(t, "A", string(first.Source()[0].Bytes(raw[m.BodyStart:])))
}

func TestMemoryMarkdownHeader(t *testing.T) {
	t.Parallel()
	const bom = "\ufeff"
	for _, tc := range []struct {
		name, source, body string
		payload            *MemorySpan
		unclosed           bool
	}{
		{"empty", "", "", nil, false},
		{"BOM only", bom, "", nil, false},
		{"one BOM skipped", bom + bom + "---\n---", bom + "---\n---", nil, false},
		{"empty payload", "---\n---", "", &MemorySpan{4, 4}, false},
		{"dots at EOF", "---\na\n...", "", &MemorySpan{4, 6}, false},
		{"mixed endings", "---\r\na\n...\r\n# After", "# After", &MemorySpan{5, 7}, false},
		{"inexact opener", "--- \n---\n", "--- \n---\n", nil, false},
		{"late opener", "\n---\n---", "\n---\n---", nil, false},
		{"inexact closer", "---\n ---\n--- \n...", "", &MemorySpan{4, 14}, false},
		{"bare CR at EOF", "---\n---\r", "---\n---\r", nil, true},
		{"opener at EOF", "---", "---", nil, true},
		{"unclosed", bom + "---\n# Original", "---\n# Original", nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, err := ParseMemoryMarkdown(t.Context(), []byte(tc.source))
			require.NoError(t, err)
			require.Equal(t, tc.payload, m.Frontmatter)
			require.Equal(t, tc.unclosed, m.Unclosed)
			require.Equal(t, tc.body, string(m.Raw[m.BodyStart:]))
			require.NotNil(t, m.Root)
			require.Equal(t, tc.source, string(m.Raw))
		})
	}
}

func TestMemoryMarkdownBlocks(t *testing.T) {
	t.Parallel()
	pre := "\ufeff---\n# Kept\n\n> - # Quote\n\n- # List\n  - ## Nested\n\n" +
		"    # Indented\n\n```md\n# Fence\n```\n\n\\# Escaped\n\n" +
		"| A | B |\n| - | - |\n| # Cell | ok |\n\n" + strings.Repeat("[a](", 4096) + "\n\n"
	long := strings.Repeat("界", document.MaxTextOutlineTitleChars+1)
	parent := "   # **" + long + "** ###\n"
	child := "  First  \nsecond *line*\n----\n"
	peer := " ##\n"
	last := "#"
	raw := []byte(pre + parent + child + peer + last)
	m, err := ParseMemoryMarkdown(t.Context(), raw)
	require.NoError(t, err)
	require.True(t, m.Unclosed)
	require.Nil(t, m.Frontmatter)
	require.Equal(t, []MemoryHeading{
		{len("\ufeff---\n"), len(pre), 1, "Kept"},
		{len(pre), len(raw) - 1, 1, "**" + long + "**"},
		{len(pre + parent), len(pre + parent + child), 2, "First second *line*"},
		{len(pre + parent + child), len(raw) - 1, 2, ""},
		{len(raw) - 1, len(raw), 1, ""},
	}, m.Headings)
}

func TestMemoryMarkdownLimits(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, atLimit, extra string
		headings             int
	}{
		{"bytes", "\ufeff" + strings.Repeat("x", (4<<20)-3), "x", 0},
		{"line breaks", "---\n---\n" + strings.Repeat("\n", 65_534), "\n", 0},
		{"headings", strings.Repeat("# x\n", 4096), "#", 4096},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, err := ParseMemoryMarkdown(t.Context(), []byte(tc.atLimit))
			require.NoError(t, err)
			require.Len(t, m.Headings, tc.headings)
			require.Equal(t, tc.atLimit, string(m.Raw))
			m, err = ParseMemoryMarkdown(t.Context(), []byte(tc.atLimit+tc.extra))
			require.ErrorIs(t, err, ErrMemoryLimit)
			require.Zero(t, m)
		})
	}
}

func TestMemoryMarkdownInvalidUTF8(t *testing.T) {
	t.Parallel()
	for _, source := range []string{"---\n\xff\n---\n# Good", "# Good\n\xf0\x9f"} {
		m, err := ParseMemoryMarkdown(t.Context(), []byte(source))
		require.ErrorIs(t, err, ErrMemoryInvalid)
		require.Zero(t, m)
	}
}

func TestMemoryMarkdownCanceled(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	m, err := ParseMemoryMarkdown(ctx, []byte("# heading"))
	require.ErrorIs(t, err, context.Canceled)
	require.Zero(t, m)

	// Cancel during the walk, after the checks around the block parse.
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	walk := &markdownWalkContext{Context: ctx, cancel: stop, remaining: 6}
	m, err = ParseMemoryMarkdown(walk, []byte(strings.Repeat("# heading\n", 20)))
	require.ErrorIs(t, err, context.Canceled)
	require.Zero(t, m)
}

type markdownWalkContext struct {
	context.Context

	cancel    context.CancelFunc
	remaining int
}

func (c *markdownWalkContext) Err() error {
	c.remaining--
	if c.remaining == 0 {
		c.cancel()
	}
	return c.Context.Err()
}
