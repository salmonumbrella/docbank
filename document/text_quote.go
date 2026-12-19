package document

import (
	"errors"
	"strings"
	"unicode/utf8"
	"uuid"

	"github.com/yuin/goldmark/v2/util"
)

const (
	MaxTextQuoteChars     = 2000
	MaxTextQuoteMatches   = 20
	TextQuoteContextChars = 80

	TextQuoteExact      = "exact"
	TextQuoteNormalized = "normalized"
	TextQuoteUnique     = "unique"
	TextQuoteAmbiguous  = "ambiguous"
	TextQuoteNotFound   = "not_found"
)

var ErrInvalidTextQuote = errors.New("text quote or search range is invalid")

// TextQuoteRequest identifies one retained rendition without requiring a known quotation range.
type TextQuoteRequest struct {
	VaultUID              uuid.UUID         `json:"vault_uid" format:"uuid" minLength:"36" maxLength:"36" pattern:"^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$"`
	NodeID                int64             `json:"node_id" minimum:"1"`
	ContentVersionID      uuid.UUID         `json:"content_version_id" format:"uuid" minLength:"36" maxLength:"36" pattern:"^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$"`
	ContentSHA256         string            `json:"content_sha256" pattern:"^[0-9a-f]{64}$"`
	RenditionAttachmentID string            `json:"rendition_attachment_id" pattern:"^[0-9a-f]{64}$"`
	BuildID               string            `json:"build_id" pattern:"^[0-9a-f]{64}$"`
	RenditionSHA256       string            `json:"rendition_sha256" pattern:"^[0-9a-f]{64}$"`
	Quote                 string            `json:"quote" minLength:"1" maxLength:"2000"`
	Match                 string            `json:"match,omitzero" enum:"exact,normalized"`
	Within                *TextSectionRange `json:"within,omitempty"`
}

// Anchor supplies the identity to the retained citation reader.
func (r TextQuoteRequest) Anchor() TextCitation {
	return TextCitation{Version: 1, VaultUID: r.VaultUID, NodeID: r.NodeID, ContentVersionID: r.ContentVersionID,
		ContentSHA256: r.ContentSHA256, RenditionAttachmentID: r.RenditionAttachmentID,
		BuildID: r.BuildID, RenditionSHA256: r.RenditionSHA256, End: 1}
}

// TextQuoteMatch cites only the stored span. Lines count from the first body line.
type TextQuoteMatch struct {
	Citation  TextCitation `json:"citation"`
	Text      string       `json:"text" minLength:"1" maxLength:"16000"`
	Before    string       `json:"before" maxLength:"80"`
	After     string       `json:"after" maxLength:"80"`
	LineStart int          `json:"line_start" minimum:"1"`
	LineEnd   int          `json:"line_end" minimum:"1"`
}

// TextQuoteResult counts overlapping occurrences even beyond the returned candidates.
type TextQuoteResult struct {
	Status       string           `json:"status" enum:"unique,ambiguous,not_found"`
	Match        string           `json:"match" enum:"exact,normalized"`
	TotalMatches int              `json:"total_matches" minimum:"0"`
	Truncated    bool             `json:"truncated"`
	Matches      []TextQuoteMatch `json:"matches" maxItems:"20"`
}

func TextQuoteStatus(total int) string {
	switch total {
	case 0:
		return TextQuoteNotFound
	case 1:
		return TextQuoteUnique
	default:
		return TextQuoteAmbiguous
	}
}

// ValidateTextQuote checks the selector before a CLI needs to discover the rendition.
func ValidateTextQuote(quote, match string) error {
	if len(quote) > MaxTextQuoteChars*utf8.UTFMax || !utf8.ValidString(quote) ||
		utf8.RuneCountInString(quote) > MaxTextQuoteChars || strings.TrimSpace(quote) == "" ||
		(match != "" && match != TextQuoteExact && match != TextQuoteNormalized) {
		return ErrInvalidTextQuote
	}
	return nil
}

func ValidateTextQuoteRequest(r TextQuoteRequest) error {
	if err := ValidateTextCitation(r.Anchor()); err != nil {
		return err
	}
	if w := r.Within; w != nil && (w.Start < 0 || w.End <= w.Start || w.End > 2147483647) {
		return ErrInvalidTextQuote
	}
	return ValidateTextQuote(r.Quote, r.Match)
}

// MarkdownPunctuationEscape reports whether text starts with an escaped ASCII punctuation mark.
func MarkdownPunctuationEscape(text string) bool {
	return len(text) >= 2 && text[0] == '\\' && util.IsPunct(text[1])
}
