package processing

import (
	"math"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestMemoryPageDuplicate(t *testing.T) {
	t.Parallel()
	m, err := ParseMemoryMarkdown(t.Context(), []byte("# A\nx\n# A\n🙂"))
	require.NoError(t, err)
	_, err = m.Section(new("A"), nil)
	require.ErrorIs(t, err, ErrMemoryAmbiguous)
	s, err := m.Section(nil, new(6))
	require.NoError(t, err)
	w, err := MemoryWindow(s, 4, 2)
	require.NoError(t, err)
	require.Equal(t, MemorySpan{10, 12}, w)
	require.Equal(t, []byte{0xf0, 0x9f}, m.Raw[w.Start:w.End])
}

func TestMemoryPageSelection(t *testing.T) {
	t.Parallel()
	const header = "\ufeff---\r\n# Hidden\r\n---\r\n"
	preview := strings.Repeat("界", 160)
	first := "# " + preview + "a\r\n## Child\r\ntext\r\n"
	second := "# " + preview + "b\r\nend"
	raw := []byte(header + first + second)
	m, err := ParseMemoryMarkdown(t.Context(), raw)
	require.NoError(t, err)
	whole, err := m.Section(nil, nil)
	require.NoError(t, err)
	require.Equal(t, MemorySpan{0, len(raw)}, whole)
	for suffix, want := range map[string]string{"a": first, "b": second} {
		span, err := m.Section(new(preview+suffix), nil)
		require.NoError(t, err)
		require.Equal(t, want, string(raw[span.Start:span.End]))
		byStart, err := m.Section(nil, &span.Start)
		require.NoError(t, err)
		require.Equal(t, span, byStart)
	}
	for _, title := range []string{preview, "Hidden", "child", " Child", "Child "} {
		_, err := m.Section(&title, nil)
		require.ErrorIs(t, err, ErrMemoryHeadingMissing)
	}
	_, err = m.Section(new(preview+"a"), new(len(header)))
	require.ErrorIs(t, err, ErrMemoryInvalid)
	for _, start := range []int{-1, 0, len(header) + 1, len(raw), math.MaxInt} {
		_, err := m.Section(nil, &start)
		require.ErrorIs(t, err, ErrMemoryInvalid)
	}
	blank, err := ParseMemoryMarkdown(t.Context(), []byte("#\nbody\n# Next"))
	require.NoError(t, err)
	span, err := blank.Section(nil, new(0))
	require.NoError(t, err)
	require.Equal(t, MemorySpan{0, 7}, span)
}

func TestMemoryPageWindow(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		span          MemorySpan
		offset, limit int
		want          MemorySpan
	}{
		{MemorySpan{}, 0, 1, MemorySpan{}},
		{MemorySpan{2, 8}, 6, 1, MemorySpan{8, 8}},
		{MemorySpan{2, 8}, 5, 65536, MemorySpan{7, 8}},
		{MemorySpan{3, 70000}, 1, 65536, MemorySpan{4, 65540}},
		{MemorySpan{math.MaxInt - 2, math.MaxInt}, 1, 65536, MemorySpan{math.MaxInt - 1, math.MaxInt}},
	} {
		got, err := MemoryWindow(tc.span, tc.offset, tc.limit)
		require.NoError(t, err)
		require.Equal(t, tc.want, got)
	}
	for _, tc := range []struct {
		span          MemorySpan
		offset, limit int
	}{
		{MemorySpan{-1, 8}, 0, 1}, {MemorySpan{8, 2}, 0, 1},
		{MemorySpan{2, 8}, -1, 1}, {MemorySpan{2, 8}, 7, 1}, {MemorySpan{2, 8}, math.MaxInt, 1},
		{MemorySpan{2, 8}, 0, -1}, {MemorySpan{2, 8}, 0, 0}, {MemorySpan{2, 8}, 0, 65537}, {MemorySpan{2, 8}, 6, math.MaxInt},
	} {
		got, err := MemoryWindow(tc.span, tc.offset, tc.limit)
		require.ErrorIs(t, err, ErrMemoryInvalid)
		require.Zero(t, got)
	}
}
