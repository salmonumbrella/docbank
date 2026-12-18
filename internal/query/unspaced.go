package query

import (
	"strings"
	"unicode"
)

// UnspacedRune includes the shared kana sound mark and combining voice marks.
func UnspacedRune(r rune) bool {
	return r >= 0x0e01 && (r == 'ー' || r == '\u3099' || r == '\u309a' || unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Hangul, unicode.Thai))
}

// UnspacedPairs emits overlapping ASCII tokens, keeping repeated occurrences
// for FTS ranking. All supported code points fit in five hex digits.
func UnspacedPairs(text string) string {
	var b strings.Builder
	var prev rune
	for _, r := range text {
		if !UnspacedRune(r) {
			prev = 0
			continue
		}
		if prev != 0 {
			if b.Len() != 0 {
				b.WriteByte(' ')
			}
			for _, ch := range [...]rune{prev, r} {
				for shift := 16; shift >= 0; shift -= 4 {
					b.WriteByte("0123456789abcdef"[ch>>shift&15])
				}
			}
		}
		prev = r
	}
	return b.String()
}
