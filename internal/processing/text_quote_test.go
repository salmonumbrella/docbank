package processing

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/require"
	"go.kenn.io/docbank/document"
	"go.kenn.io/kit/packstore"
)

func quoteRequest(c document.TextCitation, quote string) document.TextQuoteRequest {
	return document.TextQuoteRequest{VaultUID: c.VaultUID, NodeID: c.NodeID, ContentVersionID: c.ContentVersionID,
		ContentSHA256: c.ContentSHA256, RenditionAttachmentID: c.RenditionAttachmentID, BuildID: c.BuildID,
		RenditionSHA256: c.RenditionSHA256, Quote: quote}
}

func TestLocateTextQuote(t *testing.T) {
	t.Parallel()
	f := NewTextCitationTestFixture(t)
	request := quoteRequest(f.Citation, "é界🙂")
	result, err := f.Service.LocateTextQuote(t.Context(), request)
	require.NoError(t, err)
	require.Equal(t, "unique", result.Status)
	require.Equal(t, "exact", result.Match)
	require.Len(t, result.Matches, 1)
	m := result.Matches[0]
	require.Equal(t, f.Citation, m.Citation)
	require.Equal(t, request.Quote, m.Text)
	resolved, err := f.Service.ResolveTextCitation(t.Context(), m.Citation)
	require.NoError(t, err)
	require.Equal(t, resolved.Text, m.Text)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err = f.Service.LocateTextQuote(ctx, request)
	require.ErrorIs(t, err, context.Canceled)

	layout, err := packstore.NewLayout(filepath.Join(filepath.Dir(f.fixture.databasePath), "blobs"),
		packstore.LayoutOptions{Staging: packstore.StagingStoreDirectory, StagingDir: "tmp"})
	require.NoError(t, err)
	hash, err := packstore.ParseHash(f.Citation.RenditionSHA256)
	require.NoError(t, err)
	data, err := os.ReadFile(layout.LoosePath(hash))
	require.NoError(t, err)
	data[len(data)-1] ^= 1
	require.NoError(t, os.WriteFile(layout.LoosePath(hash), data, 0o600))
	got, err := f.Service.LocateTextQuote(t.Context(), request)
	require.ErrorIs(t, err, document.ErrCitationIntegrity)
	require.Empty(t, got)
}

func TestTextQuoteRanges(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		body, quote string
		within      *document.TextSectionRange
		starts      []int
	}{
		{"aé界🙂z", "a", nil, []int{0}},
		{"aé界🙂z", "z", nil, []int{4}},
		{strings.Repeat("界", 15999) + "a🙂z", "a🙂", nil, []int{15999}},
		{"aaa", "aa", nil, []int{0, 1}},
		{"🙂🙂🙂", "🙂🙂", nil, []int{0, 1}},
		{"éaéa", "éa", &document.TextSectionRange{Start: 1, End: 4}, []int{2}},
		{"éaéa", "aé", &document.TextSectionRange{Start: 1, End: 2}, nil},
	} {
		result, err := locateTextQuote(t.Context(), document.TextQuoteRequest{Quote: tc.quote, Within: tc.within}, []byte(tc.body))
		require.NoError(t, err)
		require.NotNil(t, result.Matches)
		require.Equal(t, len(tc.starts), result.TotalMatches)
		require.False(t, result.Truncated)
		require.Len(t, result.Matches, len(tc.starts))
		for i, start := range tc.starts {
			m := result.Matches[i]
			require.Equal(t, start, m.Citation.Start)
			require.Equal(t, start+utf8.RuneCountInString(tc.quote), m.Citation.End)
			require.Equal(t, tc.quote, m.Text)
			body := []rune(tc.body)
			require.Equal(t, string(body[max(0, start-80):start]), m.Before)
			require.Equal(t, string(body[m.Citation.End:min(len(body), m.Citation.End+80)]), m.After)
		}
	}
	got, err := locateTextQuote(t.Context(), document.TextQuoteRequest{Quote: "ab"}, []byte(strings.Repeat("ab", 21)))
	require.NoError(t, err)
	require.Equal(t, "ambiguous", got.Status)
	require.Len(t, got.Matches, 20)
	require.Equal(t, 21, got.TotalMatches)
	require.True(t, got.Truncated)
	require.Equal(t, 38, got.Matches[19].Citation.Start)
	_, err = locateTextQuote(t.Context(), document.TextQuoteRequest{Quote: "x", Within: &document.TextSectionRange{End: 2}}, []byte("🙂"))
	require.ErrorIs(t, err, document.ErrInvalidTextQuote)
}

func TestTextQuoteNormalized(t *testing.T) {
	t.Parallel()
	stored := "INV\\-5\r\n\u2003 \tpaid"
	data := []byte("é🙂\n" + stored + "!")
	r := document.TextQuoteRequest{Quote: "INV-5 paid"}
	exact, err := locateTextQuote(t.Context(), r, data)
	require.NoError(t, err)
	require.Equal(t, "not_found", exact.Status)
	r.Match = "normalized"
	for _, quote := range []string{"INV-5 paid", "INV\\-5 \npaid"} {
		r.Quote = quote
		got, err := locateTextQuote(t.Context(), r, data)
		require.NoError(t, err)
		require.Equal(t, "unique", got.Status)
		m := got.Matches[0]
		require.Equal(t, stored, m.Text)
		require.Equal(t, 3, m.Citation.Start)
		require.Equal(t, 3+utf8.RuneCountInString(stored), m.Citation.End)
		require.Equal(t, 2, m.LineStart)
		require.Equal(t, 3, m.LineEnd)
		require.Equal(t, "é🙂\n", m.Before)
		require.Equal(t, "!", m.After)
	}
	r.Quote = "a b"
	span := "a" + strings.Repeat(" ", 15998) + "b"
	omitted := strings.Repeat("a b;", 20) + "a" + strings.Repeat(" ", 16000) + "b"
	many, err := locateTextQuote(t.Context(), r, []byte(omitted))
	require.NoError(t, err)
	require.Equal(t, "ambiguous", many.Status)
	require.Equal(t, 21, many.TotalMatches)
	require.Len(t, many.Matches, 20)
	require.True(t, many.Truncated)
	got, err := locateTextQuote(t.Context(), r, []byte(span))
	require.NoError(t, err)
	require.Equal(t, span, got.Matches[0].Text)
	got, err = locateTextQuote(t.Context(), r, []byte("a "+span[1:]))
	require.ErrorIs(t, err, document.ErrTextNavigationLimit)
	require.Empty(t, got)
	got, err = locateTextQuote(t.Context(), r, []byte(strings.Repeat("a"+strings.Repeat("\v", 15998)+"b", 20)))
	require.NoError(t, err)
	require.Equal(t, "ambiguous", got.Status)
	require.Equal(t, 20, got.TotalMatches)
	require.True(t, got.Truncated)
	require.NotEmpty(t, got.Matches)
	require.Less(t, len(got.Matches), 20)
	require.NoError(t, checkQuoteResultSize(got))
	for i, m := range got.Matches {
		require.Equal(t, i*16000, m.Citation.Start)
		require.Equal(t, 16000, utf8.RuneCountInString(m.Text))
	}
}

func TestTextQuoteEnvelope(t *testing.T) {
	t.Parallel()
	body := "aé界🙂z"
	hash := processingHash(body)
	rendition, _, err := document.EnvelopeRenditionV1(document.RenditionV1{
		Markdown: []byte(body), MarkdownChecksum: hash, Completeness: document.EvidenceComplete,
		Units: []document.NormalizedUnitV1{{EvidenceUnitID: "page:1", Text: body,
			Locator: document.EvidenceLocatorV1{Kind: document.EvidenceLocatorPage}}},
	}, document.RenditionEnvelopeV1{Title: "Résumé", BuildID: hash, SourceSHA256: hash, SourceFormat: "pdf",
		SourceMediaType: "application/pdf", RenditionRequestFingerprint: hash, EvidenceLexicalFingerprint: hash,
		NormalizedEvidenceContract: document.NormalizedEvidenceContractV1, UnitKind: document.EvidenceUnitPage})
	require.NoError(t, err)
	r := document.TextQuoteRequest{Quote: "Résumé"}
	got, err := locateTextQuote(t.Context(), r, rendition.Markdown)
	require.NoError(t, err)
	require.Equal(t, "not_found", got.Status)
	r.Quote = body
	start := utf8.RuneCount(rendition.Markdown) - 5
	r.Within = &document.TextSectionRange{Start: start - 1, End: start + 5}
	got, err = locateTextQuote(t.Context(), r, rendition.Markdown)
	require.NoError(t, err)
	require.Len(t, got.Matches, 1)
	m := got.Matches[0]
	require.Equal(t, start, m.Citation.Start)
	require.Equal(t, start+5, m.Citation.End)
	require.Empty(t, m.Before)
	require.Empty(t, m.After)
	require.Equal(t, 1, m.LineStart)
	for _, malformed := range [][]byte{
		[]byte("---\nbroken"),
		[]byte("---\n\nA thematic break without an envelope"),
		bytes.Replace(rendition.Markdown, []byte("docbank:"), []byte("damaged:"), 1),
	} {
		_, err = locateTextQuote(t.Context(), r, malformed)
		require.ErrorIs(t, err, document.ErrCitationIntegrity)
	}
}
