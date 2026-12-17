package processing

import (
	"context"
	"strings"
	"unicode"
	"unicode/utf8"

	"go.kenn.io/docbank/document"
)

// NormalizeTextQuote applies the same comparison rules to the needle and
// to candidate text received by a client.
func NormalizeTextQuote(ctx context.Context, text string) (string, error) {
	normalized, _, err := normalizeForQuote(ctx, text, false)
	return normalized, err
}

// Each normalized byte points to the first stored byte of its rune. The
// terminal offset lets an exclusive end include the entire last whitespace run.
// Both offsets fit int32 under the whole-artifact navigation limit.
func normalizeForQuote(ctx context.Context, text string, mapOffsets bool) (string, []int32, error) {
	if len(text) > document.MaxTextNavigationBytes {
		return "", nil, document.ErrTextNavigationLimit
	}
	var normalized strings.Builder
	normalized.Grow(len(text))
	var offsets []int32
	if mapOffsets {
		offsets = make([]int32, 0, len(text)+1)
	}
	space := false
	checked := 0
	for i := 0; i < len(text); {
		if i >= checked {
			if err := ctx.Err(); err != nil {
				return "", nil, err
			}
			checked = i + 4096
		}
		start := i
		if document.MarkdownPunctuationEscape(text[i:]) {
			i++
		}
		r, width := utf8.DecodeRuneInString(text[i:])
		i += width
		if unicode.IsSpace(r) {
			if space {
				continue
			}
			r = ' '
		}
		space = r == ' '
		written, _ := normalized.WriteRune(r)
		if mapOffsets {
			for range written {
				offsets = append(offsets, int32(start))
			}
		}
	}
	if mapOffsets {
		// The limit above makes this mask a no-op while keeping the conversion bounded.
		offsets = append(offsets, int32(len(text)&(document.MaxTextNavigationBytes*2-1)))
	}
	return normalized.String(), offsets, ctx.Err()
}
