package store

import (
	"strings"

	"go.kenn.io/docbank/internal/query"
)

type contentTerms struct {
	match string   // ordinary terms and quoted phrases
	words []string // exact unspaced words
}

func unspacedWord(word string) bool {
	n := 0
	for _, r := range word {
		n++
		if !query.UnspacedRune(r) {
			return false
		}
	}
	return n >= 2
}

type contentMatch struct {
	table, from, where, rank string
	args                     []any
}

// Both projections share row IDs. Intersect on the passage before resolving
// documents. A phrase of pairs alone can straddle punctuation between runs.
func (terms contentTerms) sqliteMatch(rendition bool) contentMatch {
	table, pairs := "content_fts", "content_pair_fts"
	if rendition {
		table, pairs = "rendition_lexical_fts", "rendition_lexical_pair_fts"
	}
	m := contentMatch{table: table, from: table, where: table + " MATCH ?", rank: table + ".rank", args: []any{terms.match}}
	if len(terms.words) == 0 {
		return m
	}
	var phrases []string
	for _, word := range terms.words {
		phrases = append(phrases, `"`+query.UnspacedPairs(word)+`"`)
	}
	match := strings.Join(phrases, " AND ")
	if terms.match == "" {
		m.from = pairs + " CROSS JOIN " + table + " ON " + table + ".rowid=" + pairs + ".rowid"
		m.where, m.rank, m.args = pairs+" MATCH ?", pairs+".rank", []any{match}
	} else {
		m.where += " AND " + table + ".rowid IN (SELECT rowid FROM " + pairs + " WHERE " + pairs + " MATCH ?)"
		m.args = append(m.args, match)
	}
	for _, word := range terms.words {
		m.where += " AND instr(" + table + ".text,?)>0"
		m.args = append(m.args, word)
	}
	return m
}

func (terms contentTerms) sqliteExcerpt(table string) (string, []any) {
	if terms.match != "" {
		return "snippet(" + table + ",2,char(1),char(2),' … ',24)", nil
	}
	// SQLite text substr stops at NUL. A byte window reaches matches on
	// either side and includes about 40 three-byte characters of context.
	word := terms.words[0]
	text := "CAST(" + table + ".text AS BLOB)"
	return "replace(substr(" + text + ",max(1,instr(" + text + ",CAST(? AS BLOB))-120),240+length(CAST(? AS BLOB))),?,char(1)||?||char(2))", []any{word, word, word, word}
}

// Each rendered group corresponds to one analyzed term. Quoted terms still
// include their delimiters, so even an all-Han phrase stays in the main index.
func splitUnspaced(terms, groups []string) (words, ordinary []string) {
	for i, term := range terms {
		if unspacedWord(term) {
			if len(words) == 0 {
				ordinary = append(ordinary, groups[:i]...)
			}
			words = append(words, term)
		} else if len(words) > 0 {
			ordinary = append(ordinary, groups[i])
		}
	}
	if len(words) == 0 {
		return nil, groups
	}
	return words, ordinary
}
