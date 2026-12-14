package processing

import (
	"bytes"
	"context"
	"fmt"
	"regexp"
	"strings"
	"unicode"

	"github.com/yuin/goldmark/v2/ast"
	extast "github.com/yuin/goldmark/v2/extension/ast"
	"github.com/yuin/goldmark/v2/util"
)

// AuthoredLink records an inert, undecoded destination and a half-open
// occurrence span in the original Markdown, including the link delimiters.
type AuthoredLink struct {
	Kind        string `json:"kind"`
	Destination string `json:"destination"`
	Fragment    string `json:"fragment,omitzero"`
	Start       int    `json:"start"`
	End         int    `json:"end"`
}

// MemoryLinks returns local authored occurrences in source order.
func MemoryLinks(ctx context.Context, m MemoryMarkdown) ([]AuthoredLink, error) {
	s, err := scanMemoryProse(ctx, m, false)
	return s.links, err
}

// memoryCitationSpans returns absolute [^id] spans outside navigation links,
// images, escapes, definitions, code and HTML. Adjacent labels stay distinct.
func memoryCitationSpans(ctx context.Context, m MemoryMarkdown) ([]MemorySpan, error) {
	s, err := scanMemoryProse(ctx, m, true)
	return s.citations, err
}

// MaxMemoryLinks bounds the number of occurrences in one source.
const MaxMemoryLinks = 4096

type memoryProse struct {
	refs          map[string]AuthoredLink
	brackets      []memoryBracket
	wantCitations bool
	links         []AuthoredLink
	citations     []MemorySpan
}

var (
	memoryFootnoteDefinition = regexp.MustCompile(`^\s*\[\^[^\[\]\s]+\]:`)
	memoryUnclosedField      = regexp.MustCompile(`^---\r?\n(?:[ \t]*(?:#[^\n]*)?\r?\n)*[ \t]*[^\s\[\]<>:][^\n:]*:(?:\s|$)`)
	memoryScheme             = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9+.\-]*:`)
	memoryMarkupToken        = regexp.MustCompile(`\x60+|<!--|<[A-Za-z][A-Za-z0-9+.\-]*:[^<>\s]*>|<(/?)([a-zA-Z][a-zA-Z0-9:-]*)(?:\s+(?:[^<>"']|"[^"]*"|'[^']*')*)?/?>`)
)

// Goldmark's block transformer retains definitions (including their original
// destination indices) separately from paragraphs. Collect them before the
// inline pass so even a shortcut at byte zero can use the final definition.
func scanMemoryProse(ctx context.Context, m MemoryMarkdown, wantCitations bool) (memoryProse, error) {
	if err := ctx.Err(); err != nil {
		return memoryProse{}, err
	}
	if m.Root == nil || m.BodyStart < 0 || m.BodyStart > len(m.Raw) {
		return memoryProse{}, ErrMemoryInvalid
	}
	var s memoryProse
	body := m.Raw[m.BodyStart:]
	// The Markdown parser retains an unmatched initial horizontal rule as Markdown.
	// Suppress an apparent YAML mapping without a closing delimiter.
	if m.Unclosed && memoryUnclosedField.Match(body) {
		return s, nil
	}
	root, err := memoryProseRoot(ctx, m.Root, body)
	if err != nil {
		return memoryProse{}, err
	}
	s.wantCitations = wantCitations
	s.refs = make(map[string]AuthoredLink)
	err = ast.Walk(root, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if def, ok := n.(*ast.LinkReferenceDefinition); entering && ok {
			label := def.Label.Bytes(body)
			if !bytes.HasPrefix(label, []byte("^")) {
				key := util.ToLinkReference(label)
				if _, found := s.refs[key]; !found {
					s.refs[key] = memoryDestination("reference", string(def.Destination.Bytes(body)))
				}
			}
		}
		return ast.WalkContinue, ctx.Err()
	})
	if err != nil {
		return memoryProse{}, fmt.Errorf("collect Markdown reference definitions: %w", err)
	}
	err = ast.Walk(root, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		switch n.(type) {
		case *ast.Paragraph, *ast.Heading, *extast.TableCell:
		default:
			return ast.WalkContinue, ctx.Err()
		}
		block, ok := n.(ast.BlockNode)
		if !ok || len(block.Source()) == 0 {
			return ast.WalkContinue, nil
		}
		lines := block.Source()
		start := lines[0].Start
		// A one-word footnote definition may have been lifted out of a
		// paragraph as a CommonMark reference, leaving its indented tail.
		if prev, ok := n.PreviousSibling().(*ast.LinkReferenceDefinition); ok && bytes.HasPrefix(prev.Label.Bytes(body), []byte("^")) {
			lineStart := bytes.LastIndexByte(body[:start], '\n') + 1
			if lineStart < start && len(bytes.TrimSpace(body[lineStart:start])) == 0 {
				return ast.WalkContinue, nil
			}
		}
		end := start
		for _, line := range lines {
			if memoryFootnoteDefinition.Match(body[line.Start:line.Stop]) {
				break
			}
			end = line.Stop
		}
		if err := s.scanBlock(ctx, body[start:end], m.BodyStart+start); err != nil {
			return ast.WalkStop, err
		}
		return ast.WalkContinue, ctx.Err()
	})
	if err != nil {
		return memoryProse{}, fmt.Errorf("scan Markdown prose: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return memoryProse{}, err
	}
	return s, nil
}

// A completed outer link or image consumes any provisional labels in its text.
// Delimiter state is local to the block. Never restart a parse at each opener.
type memoryBracket struct {
	start, links, citations int
	image                   bool
}

const memoryDelimiterLimit = 64

// A line-leading HTML opener can make Goldmark consume the remaining prose
// as one HTML block. Rebuild the block boundaries at most once, masking only
// unmatched openers in a same-length copy. Inline parsing and all evidence
// still use the original bytes, and fenced examples remain code blocks.
func memoryProseRoot(ctx context.Context, root ast.Node, body []byte) (ast.Node, error) {
	var masked []byte
	err := ast.Walk(root, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		block, ok := n.(*ast.HTMLBlock)
		if !entering || !ok {
			return ast.WalkContinue, ctx.Err()
		}
		switch block.HTMLBlockKind {
		case ast.HTMLBlockKind1, ast.HTMLBlockKind2, ast.HTMLBlockKind6, ast.HTMLBlockKind7:
		default:
			return ast.WalkContinue, nil
		}
		lines := block.Value.Segments()
		if len(lines) == 0 {
			return ast.WalkContinue, nil
		}
		start := lines[0].Start
		raw := body[start:lines[len(lines)-1].Stop]
		spans, err := memoryMarkupSpans(ctx, raw)
		if err != nil {
			return ast.WalkStop, err
		}
		for _, line := range lines {
			content := bytes.TrimLeft(body[line.Start:line.Stop], " \t")
			if len(content) == 0 || content[0] != '<' {
				continue
			}
			at := line.Stop - len(content)
			for len(spans) > 0 && spans[0].End <= at-start {
				spans = spans[1:]
			}
			if len(spans) > 0 && spans[0].Start <= at-start {
				continue
			}
			if masked == nil {
				masked = bytes.Clone(body)
			}
			masked[at] = 'x'
		}
		return ast.WalkContinue, ctx.Err()
	})
	if err != nil {
		return nil, fmt.Errorf("inspect Markdown HTML blocks: %w", err)
	}
	if masked != nil {
		root = newTextSectionParser().Parse(masked)
	}
	return root, ctx.Err()
}

// Only complete elements hide their contents. Keep nested matches until
// the corresponding outer close arrives, so a literal placeholder cannot
// hide subsequent prose. Never search the rest of the block per opener.
func memoryMarkupSpans(ctx context.Context, raw []byte) ([]MemorySpan, error) {
	if !bytes.ContainsAny(raw, "<`") {
		return nil, nil
	}
	type opener struct {
		name         string
		start, prior int
	}
	var stack []opener
	var discarded bool
	var lastRun map[int]int
	var spans []MemorySpan
	lastClose := bytes.LastIndex(raw, []byte("</"))
	lastComment := bytes.LastIndex(raw, []byte("-->"))
	for pos := 0; pos < len(raw); {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		match := memoryMarkupToken.FindSubmatchIndex(raw[pos:])
		if match == nil {
			break
		}
		base := pos
		start := base + match[0]
		pos = base + match[1]
		// A Markdown escape makes the first delimiter literal.
		backslashes := 0
		for j := start - 1; j >= 0 && raw[j] == '\\'; j-- {
			backslashes++
		}
		if backslashes%2 != 0 {
			pos = start + 1
			continue
		}
		if raw[start] == '`' {
			// Only runs of the same length close a code span. Index once
			// so an unmatched run stays literal without rescanning suffixes.
			if lastRun == nil {
				lastRun = memoryCodeClosers(raw, pos)
			}
			width := pos - start
			if lastRun[width] < pos {
				continue
			}
			for pos <= lastRun[width] {
				next := pos + bytes.IndexByte(raw[pos:], '`')
				pos = next + 1
				for pos < len(raw) && raw[pos] == '`' {
					pos++
				}
				if pos-next == width {
					break
				}
			}
		} else if bytes.HasPrefix(raw[start:], []byte("<!--")) {
			if pos > lastComment {
				continue
			}
			pos += bytes.Index(raw[pos:], []byte("-->")) + 3
		} else if match[4] >= 0 {
			name := strings.ToLower(string(raw[base+match[4] : base+match[5]]))
			if match[2] != match[3] {
				matched := false
				for i := len(stack) - 1; i >= 0; i-- {
					if stack[i].name == name {
						matched = true
						start = stack[i].start
						spans = spans[:stack[i].prior]
						stack = stack[:i]
						break
					}
				}
				if !matched && discarded {
					return nil, ErrMemoryLimit
				}
			} else if raw[pos-2] != '/' {
				switch name {
				case "area", "base", "br", "col", "embed", "hr", "img", "input", "link", "meta", "param", "source", "track", "wbr":
				default:
					if pos <= lastClose {
						if len(stack) == memoryDelimiterLimit {
							// Keep the innermost candidates. A long list of
							// placeholders is harmless unless a later close
							// needs one of the discarded openers.
							stack = stack[1:]
							discarded = true
						}
						stack = append(stack, opener{name, start, len(spans)})
					}
					continue
				}
			}
		}
		spans = append(spans, MemorySpan{Start: start, End: pos})
	}
	return spans, nil
}

func (s *memoryProse) scanBlock(ctx context.Context, raw []byte, base int) error {
	s.brackets = s.brackets[:0]
	ignored, err := memoryMarkupSpans(ctx, raw)
	if err != nil {
		return err
	}
	for i := 0; i < len(raw); {
		if i%4096 == 0 {
			if err := ctx.Err(); err != nil {
				return err
			}
		}
		for len(ignored) > 0 && ignored[0].Start < i {
			ignored = ignored[1:]
		}
		if len(ignored) > 0 && ignored[0].Start == i {
			i = ignored[0].End
			continue
		}
		c := raw[i]
		switch c {
		case '\\':
			if i+1 < len(raw) && util.IsPunct(raw[i+1]) {
				i++
				if raw[i] == '[' && i+1 < len(raw) && raw[i+1] == '[' {
					i++
				}
			}
		case '!', '[':
			image := c == '!'
			if image {
				if i+1 >= len(raw) || raw[i+1] != '[' {
					break
				}
				i++
			}
			if len(s.brackets) == memoryDelimiterLimit {
				return ErrMemoryLimit
			}
			s.brackets = append(s.brackets, memoryBracket{base + i, len(s.links), len(s.citations), image})
		case ']':
			if len(s.brackets) > 0 {
				end, err := s.closeBracket(raw, base, i)
				if err != nil {
					return err
				}
				i = end
				continue
			}
		}
		i++
	}
	return nil
}

func memoryCodeClosers(raw []byte, i int) map[int]int {
	last := make(map[int]int)
	for i < len(raw) {
		step := bytes.IndexByte(raw[i:], '`')
		if step < 0 {
			break
		}
		start := i + step
		i = start + 1
		for i < len(raw) && raw[i] == '`' {
			i++
		}
		last[i-start] = start
	}
	return last
}

func (s *memoryProse) closeBracket(raw []byte, base, i int) (int, error) {
	n := len(s.brackets) - 1
	open := s.brackets[n]
	s.brackets = s.brackets[:n]
	label := raw[open.start-base+1 : i]
	end := i + 1
	var link AuthoredLink
	switch {
	case n > 0 && s.brackets[n-1].start+1 == open.start && end < len(raw) && raw[end] == ']':
		open = s.brackets[n-1]
		s.brackets = s.brackets[:n-1]
		target, _, _ := bytes.Cut(label, []byte("|"))
		link = memoryDestination("wikilink", string(bytes.TrimSpace(target)))
		end++
	case end < len(raw) && raw[end] == '(':
		if target, consumed := memoryInlineTail(raw[end:]); consumed > 0 {
			link = memoryDestination("markdown", string(target))
			end += consumed
		}
	default:
		if len(s.refs) > 0 {
			ref, consumed := label, 0
			if end < len(raw) && raw[end] == '[' {
				tail := raw[end+1 : min(len(raw), end+1+4*999+1)]
				if stop := bytes.IndexAny(tail, "[]"); stop >= 0 && tail[stop] == ']' {
					if stop > 0 {
						ref = tail[:stop]
					}
					consumed = stop + 2
				}
			}
			if len(ref) > 0 && len(ref) <= 4*999 {
				if target, ok := s.refs[util.ToLinkReference(ref)]; ok {
					link = target
					end += consumed
				}
			}
		}
	}
	if link.Kind == "" {
		if s.wantCitations && !open.image && len(label) > 1 && label[0] == '^' && !bytes.ContainsAny(label, "[]") && bytes.IndexFunc(label, unicode.IsSpace) < 0 {
			if len(s.citations) == MaxMemoryLinks {
				return 0, ErrMemoryLimit
			}
			s.citations = append(s.citations, MemorySpan{Start: open.start, End: base + end})
		}
		return end, nil
	}
	s.links, s.citations = s.links[:open.links], s.citations[:open.citations]
	if s.wantCitations || open.image || link.Destination == "" && link.Fragment == "" {
		return end, nil
	}
	if len(s.links) == MaxMemoryLinks {
		return 0, ErrMemoryLimit
	}
	link.Start, link.End = open.start, base+end
	s.links = append(s.links, link)
	return end, nil
}

// Split a reference definition once, even when thousands of shortcuts use it.
// External destinations still consume their label (including any footnotes).
func memoryDestination(kind, dest string) AuthoredLink {
	link := AuthoredLink{Kind: kind}
	if !ExternalMemoryLink(dest) {
		link.Destination, link.Fragment, _ = strings.Cut(dest, "#")
	}
	return link
}

// ExternalMemoryLink recognizes URI schemes without treating drive paths as
// external links. Drive paths and network paths remain visibly unresolved.
func ExternalMemoryLink(dest string) bool {
	if len(dest) >= 3 && dest[1] == ':' && (dest[2] == '/' || dest[2] == '\\') {
		return false
	}
	return memoryScheme.MatchString(dest)
}

// Parse an inline destination and optional title. A bare destination cannot
// contain whitespace. Limit nested parentheses just as we limit link labels.
func memoryInlineTail(b []byte) ([]byte, int) {
	i := 1
	space := func() {
		for i < len(b) && util.IsSpace(b[i]) {
			i++
		}
	}
	space()
	start := i
	var dest []byte
	if i < len(b) && b[i] == '<' {
		i++
		start = i
		for i < len(b) && b[i] != '>' {
			if b[i] == '<' || b[i] == '\n' {
				return nil, 0
			}
			i++
		}
		if i == len(b) {
			return nil, 0
		}
		dest = b[start:i]
		i++
	} else {
		depth := 0
		for i < len(b) && !util.IsSpace(b[i]) {
			if b[i] == '(' {
				depth++
				if depth > memoryDelimiterLimit {
					return nil, 0
				}
			} else if b[i] == ')' {
				if depth == 0 {
					break
				}
				depth--
			}
			i++
		}
		if depth != 0 {
			return nil, 0
		}
		dest = b[start:i]
	}
	last := i
	space()
	if i > last && i < len(b) && (b[i] == '"' || b[i] == '\'' || b[i] == '(') {
		closeTitle := b[i]
		if closeTitle == '(' {
			closeTitle = ')'
		}
		i++
		for i < len(b) && b[i] != closeTitle {
			// Parenthesized titles cannot nest. Stopping at the next
			// opener also bounds lookahead on repeated incomplete tails.
			if closeTitle == ')' && b[i] == '(' {
				return nil, 0
			}
			if b[i] == '\\' && i+1 < len(b) {
				i++
			}
			i++
		}
		if i == len(b) {
			return nil, 0
		}
		i++
		space()
	}
	if i == len(b) || b[i] != ')' {
		return nil, 0
	}
	return dest, i + 1
}
