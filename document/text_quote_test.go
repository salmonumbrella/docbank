package document_test

import (
	"strings"
	"testing"
	"uuid"

	"github.com/stretchr/testify/require"
	"go.kenn.io/docbank/document"
)

func TestTextQuoteValidation(t *testing.T) {
	t.Parallel()
	valid := document.TextQuoteRequest{VaultUID: uuid.New(), NodeID: 42, ContentVersionID: uuid.New(),
		ContentSHA256: strings.Repeat("a", 64), RenditionAttachmentID: strings.Repeat("b", 64),
		BuildID: strings.Repeat("c", 64), RenditionSHA256: strings.Repeat("d", 64), Quote: strings.Repeat("🙂", 2000)}
	require.NoError(t, document.ValidateTextQuoteRequest(valid))
	for name, change := range map[string]func(*document.TextQuoteRequest){
		"empty":         func(r *document.TextQuoteRequest) { r.Quote = "" },
		"spaces":        func(r *document.TextQuoteRequest) { r.Quote = "\t\u2003\n" },
		"invalid UTF-8": func(r *document.TextQuoteRequest) { r.Quote = "\xff" },
		"too long":      func(r *document.TextQuoteRequest) { r.Quote += "x" },
		"mode":          func(r *document.TextQuoteRequest) { r.Match = "fuzzy" },
		"reversed":      func(r *document.TextQuoteRequest) { r.Within = &document.TextSectionRange{Start: 2, End: 1} },
		"negative":      func(r *document.TextQuoteRequest) { r.Within = &document.TextSectionRange{Start: -1, End: 1} },
		"empty range":   func(r *document.TextQuoteRequest) { r.Within = &document.TextSectionRange{} },
	} {
		t.Run(name, func(t *testing.T) {
			bad := valid
			change(&bad)
			require.ErrorIs(t, document.ValidateTextQuoteRequest(bad), document.ErrInvalidTextQuote)
		})
	}
	valid.BuildID = ""
	require.ErrorIs(t, document.ValidateTextQuoteRequest(valid), document.ErrInvalidTextCitation)
}
