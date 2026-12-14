package processing

import "errors"

var (
	ErrMemoryInvalid        = errors.New("invalid Memory read request")
	ErrMemoryHeadingMissing = errors.New("memory heading not found")
	ErrMemoryAmbiguous      = errors.New("ambiguous Memory heading")
)

// Section selects by full Markdown title or absolute heading start. With no
// selector, only Raw is needed and the span includes any BOM and frontmatter.
func (m MemoryMarkdown) Section(heading *string, headingStart *int) (MemorySpan, error) {
	if headingStart != nil {
		if heading != nil {
			return MemorySpan{}, ErrMemoryInvalid
		}
		for _, h := range m.Headings {
			if h.Start == *headingStart {
				return MemorySpan{Start: h.Start, End: h.End}, nil
			}
		}
		return MemorySpan{}, ErrMemoryInvalid
	}
	if heading == nil {
		return MemorySpan{End: len(m.Raw)}, nil
	}
	var match *MemoryHeading
	for i := range m.Headings {
		if m.Headings[i].TitleMarkdown == *heading {
			if match != nil {
				return MemorySpan{}, ErrMemoryAmbiguous
			}
			match = &m.Headings[i]
		}
	}
	if match == nil {
		return MemorySpan{}, ErrMemoryHeadingMissing
	}
	return MemorySpan{Start: match.Start, End: match.End}, nil
}

// MemoryWindow translates a section-relative byte offset into an absolute
// half-open page. A page may split a UTF-8 sequence or be empty at EOF.
func MemoryWindow(span MemorySpan, offset, maxBytes int) (MemorySpan, error) {
	if span.Start < 0 || span.End < span.Start || offset < 0 || offset > span.End-span.Start ||
		maxBytes < 1 || maxBytes > 65536 {
		return MemorySpan{}, ErrMemoryInvalid
	}
	start := span.Start + offset
	return MemorySpan{Start: start, End: start + min(maxBytes, span.End-start)}, nil
}
