package api

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"slices"

	"github.com/yuin/goldmark/v2/ast"

	"go.kenn.io/docbank/document"
	"go.kenn.io/docbank/internal/processing"
)

func (r *MemoryOKFReport) inspectLog(ctx context.Context, item *MemoryOKFItem, n *document.OKFNote, md processing.MemoryMarkdown, budget *int) error {
	entries, findings, err := walkMemoryLog(ctx, md.Raw, md)
	if err != nil {
		return err
	}
	item.LogFindings = findings
	if r.Mode != okfLog && len(findings) != 0 {
		// Include repeated structural diagnostics in the byte budget, even
		// when none of the malformed groups contributed a dated result.
		if err := chargeOKFLog(budget, findings); err != nil {
			return err
		}
	}
	for _, finding := range findings {
		codes := &n.Errors
		if finding.Code == "log_repeated_date" {
			codes = &n.Warnings
		}
		if !slices.Contains(*codes, finding.Code) {
			*codes = append(*codes, finding.Code)
		}
	}
	if r.Mode != okfLog {
		return nil
	}
	if len(n.Errors) > 0 {
		r.Coverage = "partial"
	}
	source := MemoryLogSource{MemoryObservation: item.MemoryObservation}
	for _, e := range entries {
		if e.Date != r.Date {
			continue
		}
		if r.EntryCount >= maxOKFLogEntries || len(e.Text) > *budget {
			return okfLimit()
		}
		source.Entries = append(source.Entries, e)
		r.EntryCount++
	}
	if len(source.Entries) > 0 {
		if err := chargeOKFLog(budget, source); err != nil {
			return err
		}
		r.Logs = append(r.Logs, source)
	}
	return nil
}

func chargeOKFLog(budget *int, value any) error {
	encoded, err := json.Marshal(value)
	if err != nil {
		return err
	}
	*budget -= len(encoded) + 1
	if *budget < 0 {
		return okfLimit()
	}
	return nil
}

// walkMemoryLog uses only root blocks, so examples, quotes and nested lists
// cannot start a date group. Offsets include the marker, exclude the final
// line ending, and always refer to the immutable original. Text is untrusted
// prose with inline Markdown and internal line endings left intact.
func walkMemoryLog(ctx context.Context, raw []byte, md processing.MemoryMarkdown) ([]MemoryLogEntry, []MemoryLogFinding, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	if md.Root == nil || len(raw) > document.MaxTextNavigationBytes || !bytes.Equal(raw, md.Raw) || md.BodyStart < 0 || md.BodyStart > len(raw) {
		return nil, nil, processing.ErrMemoryInvalid
	}
	var entries []MemoryLogEntry
	var findings []MemoryLogFinding
	finding := func(code string, start, end int) {
		findings = append(findings, MemoryLogFinding{Code: code, Start: start, End: end})
	}
	var day, previous string
	var groupStart, groupEnd int
	groupHasList := false
	closeGroup := func() {
		if day != "" && !groupHasList {
			finding("log_empty_group", groupStart, groupEnd)
		}
	}
	heading := 0
	for block := md.Root.FirstChild(); block != nil; block = block.NextSibling() {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		switch b := block.(type) {
		case *ast.Heading:
			closeGroup()
			if heading >= len(md.Headings) {
				return nil, nil, processing.ErrMemoryInvalid
			}
			h := md.Headings[heading]
			heading++
			groupStart, groupEnd = h.Start, okfLineEnd(raw, h.Start)
			groupHasList = false
			adjacent := day
			day = ""
			if !okfDay(h.TitleMarkdown) {
				if h.Level == 1 && heading == 1 && len(md.Headings) > 1 && md.Headings[1].Level > 1 {
					continue // Optional title before the first dated section.
				}
				finding("log_date", groupStart, groupEnd)
				continue
			}
			day = h.TitleMarkdown
			if previous != "" && day > previous {
				finding("log_order", groupStart, groupEnd)
			}
			if day == adjacent {
				finding("log_repeated_date", groupStart, groupEnd)
			}
			previous = day
		case *ast.Paragraph:
			if day != "" {
				start := md.BodyStart + b.Pos()
				finding("log_entry", start, okfLineEnd(raw, start))
			}
		case *ast.List:
			groupHasList = true
			for item := b.FirstChild(); item != nil; item = item.NextSibling() {
				if err := ctx.Err(); err != nil {
					return nil, nil, err
				}
				start := md.BodyStart + item.Pos()
				end := okfLineEnd(raw, start)
				if day == "" {
					finding("log_ungrouped", start, end)
					continue
				}
				first, ok := item.FirstChild().(*ast.Paragraph)
				if !ok || len(first.Source()) == 0 || b.IsOrdered() {
					finding("log_entry", start, end)
					continue
				}
				lines := first.Source()
				content := md.BodyStart + lines[0].Start
				end = okfLineEnd(raw, md.BodyStart+lines[len(lines)-1].Start)
				for child := first.NextSibling(); child != nil; child = child.NextSibling() {
					at := md.BodyStart + child.Pos()
					if _, nested := child.(*ast.List); nested {
						finding("log_nested", at, okfLineEnd(raw, at))
					} else {
						finding("log_entry", at, okfLineEnd(raw, at))
					}
				}
				entries = append(entries, MemoryLogEntry{Date: day, Text: string(raw[content:end]), Start: start, End: end})
			}
		}
	}
	closeGroup()
	if heading == 0 && len(findings) == 0 {
		finding("log_date", md.BodyStart, okfLineEnd(raw, md.BodyStart))
	}
	return entries, findings, ctx.Err()
}

func okfLineEnd(raw []byte, start int) int {
	end := bytes.IndexByte(raw[start:], '\n')
	if end < 0 {
		return len(raw)
	}
	end += start
	if end > start && raw[end-1] == '\r' {
		end--
	}
	return end
}
