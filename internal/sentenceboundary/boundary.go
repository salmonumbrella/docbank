// Package sentenceboundary holds paragraph normalization shared by grounding
// and embedding generation.
package sentenceboundary

import (
	"regexp"
	"strings"
)

// These rules are frozen with embedding input generation 3. Changing them
// requires a new generation; grounding may instead adopt separate rules.
var paragraphBreak = regexp.MustCompile("(?m)\\n[ \\t\\r]*\\n|^[ \\t]*(?:`{3,}|~{3,})[ \\t\\r]*(?:\\n|$)")
var hardWrap = strings.NewReplacer("\n", " ", "\r", " ")

// Breaks returns paragraph separator byte ranges.
func Breaks(text string) [][]int { return paragraphBreak.FindAllStringIndex(text, -1) }

// NextBreak returns the first paragraph separator byte range.
func NextBreak(text string) []int { return paragraphBreak.FindStringIndex(text) }

// Normalize replaces hard wraps without changing byte offsets.
func Normalize(text string) string { return hardWrap.Replace(text) }
