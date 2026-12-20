package kataevidence

import (
	"context"
	"unicode/utf8"
)

func (r CitingRequest) Valid() bool {
	return r.NodeID > 0 && len(r.Cursor) <= MaxCursorBytes && utf8.ValidString(r.Cursor)
}

// IssueTitle bounds an untrusted Kata title for display without splitting a code point.
func IssueTitle(title string) string {
	if utf8.RuneCountInString(title) <= MaxTitleChars {
		return title
	}
	return string([]rune(title)[:MaxTitleChars-1]) + "…"
}

// Citing filters one Kata page by vault and node, regardless of the current
// content version or whether the node still exists. Empty pages can continue.
func (s Service) Citing(ctx context.Context, r CitingRequest) (Citing, error) {
	if !r.Valid() || s.Archive == nil {
		return Citing{}, ErrInvalid
	}
	issues, next, err := s.Kata.ListEvidence(ctx, r.Cursor)
	if err != nil {
		return Citing{}, err
	}
	page := Citing{Issues: []CitingIssue{}, NextCursor: next}
	vault := s.Archive.VaultUID()
	for _, issue := range issues {
		env, err := parseEnvelope(issue.Metadata[MetadataKey])
		if err != nil {
			continue
		}
		var entries []CitingEntry
		for _, raw := range env.entries {
			if entry, ok := parseNative(raw); ok && citesNode(entry.Reference, vault, r.NodeID) {
				entries = append(entries, CitingEntry{ID: entry.ID, Reference: entry.Reference})
			}
		}
		if len(entries) > 0 {
			page.Issues = append(page.Issues, CitingIssue{QualifiedRef: issue.QualifiedRef, UID: issue.UID,
				Title: IssueTitle(issue.Title), Entries: entries})
		}
	}
	return page, nil
}
