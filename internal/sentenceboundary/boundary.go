// Package sentenceboundary holds paragraph normalization shared by grounding
// and embedding generation.
package sentenceboundary

import (
	"regexp"
	"strings"

	"github.com/rivo/uniseg"
)

// These rules and uniseg determine boundaries for newly generated inputs.
// Stored context fragments keep existing generations independent of later changes.
var paragraphBreak = regexp.MustCompile("(?m)\\n[ \\t\\r]*\\n|^[ \\t]*(?:`{3,}|~{3,})[ \\t\\r]*(?:\\n|$)")
var hardWrap = strings.NewReplacer("\n", " ", "\r", " ")

// Breaks returns paragraph separator byte ranges.
func Breaks(text string) [][]int { return paragraphBreak.FindAllStringIndex(text, -1) }

// Normalize replaces hard wraps without changing byte offsets.
func Normalize(text string) string { return hardWrap.Replace(text) }

// Spans returns sentence byte ranges in normalized text, excluding paragraph breaks.
// Normalization preserves byte offsets, so the ranges also address the source.
func Spans(text string) []Span {
	var spans []Span
	breaks := Breaks(text)
	breaks = append(breaks, []int{len(text), len(text)})
	start := 0
	for _, boundary := range breaks {
		paragraph := Normalize(text[start:boundary[0]])
		offset, state := start, -1
		for paragraph != "" {
			var sentence string
			sentence, paragraph, state = uniseg.FirstSentenceInString(paragraph, state)
			spans = append(spans, Span{Start: offset, End: offset + len(sentence)})
			offset += len(sentence)
		}
		start = boundary[1]
	}
	return spans
}

// Span is a half-open byte range.
type Span struct{ Start, End int }
