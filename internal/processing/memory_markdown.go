package processing

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"unicode/utf8"

	"github.com/yuin/goldmark/v2/ast"
	"go.kenn.io/docbank/document"
)

// ErrMemoryLimit signals that a source exceeds a Memory read or parsing limit.
var ErrMemoryLimit = errors.New("memory source exceeds the navigation limit")

// MemorySpan is a half-open byte range in the original Markdown.
type MemorySpan struct {
	Start, End int
}

// MemoryHeading covers a top-level heading and its entire section, including subsections.
type MemoryHeading struct {
	Start, End, Level int
	TitleMarkdown     string
}

// MemoryMarkdown borrows Raw unchanged. Root uses positions relative to
// Raw[BodyStart:], while Frontmatter and Headings use absolute byte offsets.
type MemoryMarkdown struct {
	Raw         []byte
	Frontmatter *MemorySpan
	BodyStart   int
	Unclosed    bool
	Root        ast.Node
	Headings    []MemoryHeading
}

// ParseMemoryMarkdown derives sections directly from the original bytes.
// Callers must keep raw immutable for the lifetime of the result.
func ParseMemoryMarkdown(ctx context.Context, raw []byte) (MemoryMarkdown, error) {
	if err := ctx.Err(); err != nil {
		return MemoryMarkdown{}, err
	}
	if len(raw) > document.MaxTextNavigationBytes ||
		bytes.Count(raw, []byte{'\n'}) > document.MaxTextNavigationLineBreaks {
		return MemoryMarkdown{}, ErrMemoryLimit
	}
	if !utf8.Valid(raw) {
		return MemoryMarkdown{}, ErrMemoryInvalid
	}

	start, end, body, found, unclosed := markdownHeader(raw)
	m := MemoryMarkdown{Raw: raw, BodyStart: body, Unclosed: unclosed}
	if found {
		m.Frontmatter = &MemorySpan{Start: start, End: end}
	}
	source := raw[body:]
	if err := ctx.Err(); err != nil {
		return MemoryMarkdown{}, err
	}
	m.Root = newTextSectionParser().Parse(source)
	if err := ctx.Err(); err != nil {
		return MemoryMarkdown{}, err
	}

	// Open sections end at EOF unless a later peer or ancestor closes them.
	var stack []int
	for node := m.Root.FirstChild(); node != nil; node = node.NextSibling() {
		if err := ctx.Err(); err != nil {
			return MemoryMarkdown{}, err
		}
		h, ok := node.(*ast.Heading)
		if !ok {
			continue
		}
		if len(m.Headings) == document.MaxTextNavigationHeadings {
			return MemoryMarkdown{}, ErrMemoryLimit
		}
		pos := bytes.LastIndexByte(source[:h.Pos()], '\n') + 1 + body
		for len(stack) > 0 {
			i := stack[len(stack)-1]
			if m.Headings[i].Level < h.Level {
				break
			}
			m.Headings[i].End = pos
			stack = stack[:len(stack)-1]
		}
		stack = append(stack, len(m.Headings))
		m.Headings = append(m.Headings, MemoryHeading{
			Start: pos, End: len(raw), Level: h.Level, TitleMarkdown: memoryHeadingTitle(h, source),
		})
	}
	if err := ctx.Err(); err != nil {
		return MemoryMarkdown{}, err
	}
	return m, nil
}

// Unlike a retained outline preview, an exact selector needs the full title.
func memoryHeadingTitle(h *ast.Heading, source []byte) string {
	var title strings.Builder
	for i, line := range h.Source() {
		if i > 0 {
			title.WriteByte(' ')
		}
		title.Write(bytes.TrimSpace(line.Bytes(source)))
	}
	return strings.TrimSpace(title.String())
}

// markdownHeader locates a delimited YAML payload without interpreting it.
// An incomplete header remains part of the Markdown body.
func markdownHeader(raw []byte) (start, end, body int, found, unclosed bool) {
	if bytes.HasPrefix(raw, []byte("\ufeff")) {
		body = len("\ufeff")
	}
	offset := body
	for line := range bytes.Lines(raw[body:]) {
		next := offset + len(line)
		if content, ok := bytes.CutSuffix(line, []byte("\n")); ok {
			line = bytes.TrimSuffix(content, []byte("\r"))
		}
		if offset == body {
			if !bytes.Equal(line, []byte("---")) {
				return 0, 0, body, false, false
			}
			start = next
		} else if bytes.Equal(line, []byte("---")) || bytes.Equal(line, []byte("...")) {
			return start, offset, next, true, false
		}
		offset = next
	}
	return 0, 0, body, false, start != 0
}
