package processing

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"strings"
	"unicode/utf8"

	"go.kenn.io/docbank/document"
)

// LocateTextQuote searches only after verifying the entire retained artifact.
func (service *Service) LocateTextQuote(ctx context.Context, r document.TextQuoteRequest) (document.TextQuoteResult, error) {
	if err := document.ValidateTextQuoteRequest(r); err != nil {
		return document.TextQuoteResult{}, err
	}
	if err := service.navigationSlots.Acquire(ctx, 1); err != nil {
		return document.TextQuoteResult{}, fmt.Errorf("waiting for text navigation: %w", err)
	}
	defer service.navigationSlots.Release(1)
	data, err := service.readTextNavigation(ctx, r.Anchor())
	if err != nil {
		return document.TextQuoteResult{}, err
	}
	return locateTextQuote(ctx, r, data)
}

func locateTextQuote(ctx context.Context, r document.TextQuoteRequest, data []byte) (document.TextQuoteResult, error) {
	body := data
	if bytes.HasPrefix(data, []byte("---\n")) {
		var err error
		_, body, err = document.ParseRenditionFrontMatterV1(data)
		if err != nil {
			return document.TextQuoteResult{}, document.ErrCitationIntegrity
		}
	}
	base := utf8.RuneCount(data[:len(data)-len(body)])
	begin, limit := 0, len(body)
	if w := r.Within; w != nil {
		// Intersect artifact coordinates with the body before normalizing.
		start, end := max(0, w.Start-base), max(0, w.End-base)
		limit = 0
		for i := range end {
			if i%4096 == 0 && ctx.Err() != nil {
				return document.TextQuoteResult{}, ctx.Err()
			}
			if limit == len(body) {
				return document.TextQuoteResult{}, document.ErrInvalidTextQuote
			}
			_, width := utf8.DecodeRune(body[limit:])
			limit += width
			if i+1 == start {
				begin = limit
			}
		}
		base += start
	}
	region := string(body[begin:limit])
	needle := r.Quote
	var offsets []int32
	if r.Match == document.TextQuoteNormalized {
		var err error
		region, offsets, err = normalizeForQuote(ctx, region, true)
		if err != nil {
			return document.TextQuoteResult{}, err
		}
		needle, err = NormalizeTextQuote(ctx, needle)
		if err != nil {
			return document.TextQuoteResult{}, err
		}
	}
	result := document.TextQuoteResult{Match: cmp.Or(r.Match, document.TextQuoteExact), Matches: []document.TextQuoteMatch{}}
	previous := begin
	for pos := 0; ; {
		if result.TotalMatches%4096 == 0 {
			if err := ctx.Err(); err != nil {
				return document.TextQuoteResult{}, err
			}
		}
		index := strings.Index(region[pos:], needle)
		if index < 0 {
			break
		}
		hit := pos + index
		_, width := utf8.DecodeRuneInString(region[hit:])
		pos = hit + width // Include overlaps.
		result.TotalMatches++
		if result.TotalMatches > document.MaxTextQuoteMatches {
			continue
		}
		start, end := hit, hit+len(needle)
		if offsets != nil {
			start, end = int(offsets[start]), int(offsets[end])
		}
		start += begin
		end += begin
		if end-start > document.MaxTextCitationChars && utf8.RuneCount(body[start:end]) > document.MaxTextCitationChars {
			return document.TextQuoteResult{}, document.ErrTextNavigationLimit
		}
		base += utf8.RuneCount(body[previous:start])
		previous = start
		citation := r.Anchor()
		citation.Start, citation.End = base, base+utf8.RuneCount(body[start:end])
		result.Matches = append(result.Matches, quoteMatch(body, start, end, citation))
	}
	result.Status = document.TextQuoteStatus(result.TotalMatches)
	for len(result.Matches) > 1 && checkQuoteResultSize(result) != nil {
		result.Matches = result.Matches[:len(result.Matches)-1]
	}
	result.Truncated = result.TotalMatches > len(result.Matches)
	if err := ctx.Err(); err != nil {
		return document.TextQuoteResult{}, err
	}
	if err := checkQuoteResultSize(result); err != nil {
		return document.TextQuoteResult{}, err
	}
	return result, nil
}

func quoteMatch(body []byte, start, end int, citation document.TextCitation) document.TextQuoteMatch {
	left, right := start, end
	for range document.TextQuoteContextChars {
		_, width := utf8.DecodeLastRune(body[:left])
		left -= width
		_, width = utf8.DecodeRune(body[right:])
		right += width
	}
	line := 1 + bytes.Count(body[:start], []byte{'\n'})
	return document.TextQuoteMatch{Citation: citation, Text: string(body[start:end]),
		Before: string(body[left:start]), After: string(body[end:right]),
		LineStart: line, LineEnd: line + bytes.Count(bytes.TrimSuffix(body[start:end], []byte("\n")), []byte("\n"))}
}

// MCP sends both structured JSON and a quoted copy. Reserve 1 KiB for the
// cache fields and protocol envelope.
func checkQuoteResultSize(result document.TextQuoteResult) error {
	encoded, err := json.Marshal(result, jsontext.EscapeForHTML(true), jsontext.EscapeForJS(true))
	if err != nil {
		return err
	}
	quoted, err := json.Marshal(string(encoded))
	if err != nil {
		return err
	}
	if len(encoded)+len(quoted)+1024 > 1<<20 {
		return document.ErrTextNavigationLimit
	}
	return nil
}
