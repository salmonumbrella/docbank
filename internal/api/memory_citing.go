package api

import (
	"context"
	"errors"
	"path"
	"slices"
	"strings"
	"unicode/utf8"

	"go.kenn.io/docbank/document"
	"go.kenn.io/docbank/internal/canonical"
	"go.kenn.io/docbank/internal/processing"
	"go.kenn.io/docbank/internal/store"
)

const (
	citationSupport = "Support unchecked"
	discoveryLimit  = "limit"
)

type InspectMemoryCitationsRequest struct {
	CollectionID string `json:"collection_id"`
	LineageID    string `json:"lineage_id"`
}

func (q InspectMemoryCitationsRequest) Validate() error {
	if canonical.ValidateUUIDv4(q.CollectionID) != nil || canonical.ValidateUUIDv4(q.LineageID) != nil {
		return processing.ErrMemoryInvalid
	}
	return nil
}

type InspectMemoryCitationsReport struct {
	InspectMemoryCitationsRequest
	processing.MemoryAttribution

	Observation store.MemoryObservation `json:"observation"`
	Readiness   string                  `json:"readiness"`
	Syntax      string                  `json:"syntax"`
	Support     string                  `json:"support"`
}

// Reuse the original-reader budget, current-lineage selection and whole-blob
// verification. Inspection does not depend on search or the rest of the vault.
func (r memoryReader) inspectCitations(ctx context.Context, q InspectMemoryCitationsRequest) (InspectMemoryCitationsReport, error) {
	if err := ctx.Err(); err != nil {
		return InspectMemoryCitationsReport{}, err
	}
	if err := q.Validate(); err != nil {
		return InspectMemoryCitationsReport{}, err
	}
	scope, err := resolveMemoryScope(ctx, r.deps, q.CollectionID)
	if err != nil {
		return InspectMemoryCitationsReport{}, err
	}
	selection := MemorySelection{CollectionID: q.CollectionID, LineageID: q.LineageID}
	page, md, err := r.load(ctx, selection, 0, true, nil)
	if err != nil {
		return InspectMemoryCitationsReport{}, err
	}
	n := discoveryNote{
		Ref: page.Observation, Readiness: page.Indexing.Lexical, Markdown: md,
		Metadata: document.ParseOKF(page.Observation.Path, md.Raw),
	}
	report, inspectErr := inspectCitations(ctx, n, q)
	confirmed, err := resolveMemorySelection(ctx, r.deps, selection)
	if err != nil {
		return InspectMemoryCitationsReport{}, err
	}
	current, err := resolveMemoryScope(ctx, r.deps, q.CollectionID)
	if err != nil {
		return InspectMemoryCitationsReport{}, err
	}
	if current.MemoryCollection != scope.MemoryCollection || !confirmed.Equal(n.Ref) {
		return InspectMemoryCitationsReport{}, store.ErrMemoryStale
	}
	return report, inspectErr
}

func inspectCitations(ctx context.Context, n discoveryNote, q InspectMemoryCitationsRequest) (InspectMemoryCitationsReport, error) {
	if n.Unavailable || n.Ref.CollectionID != q.CollectionID || n.Ref.LineageID != q.LineageID {
		return InspectMemoryCitationsReport{}, store.ErrMemoryUnavailable
	}
	attribution, err := processing.InspectMemoryCitations(ctx, n.Markdown, n.Metadata)
	if err != nil {
		return InspectMemoryCitationsReport{}, err
	}
	return InspectMemoryCitationsReport{
		InspectMemoryCitationsRequest: q, Observation: n.Ref, Readiness: n.Readiness,
		MemoryAttribution: attribution, Support: citationSupport,
		Syntax: "Literal [^id] in prose only. IDs are case-sensitive and contain no whitespace. " +
			"Code, HTML, definitions, escapes, images and navigation links are excluded. " +
			"Spans are half-open byte offsets in the original file. Maximum 4096 occurrences and 4096 source entries.",
	}, nil
}

type FindMemoryCitationsRequest struct {
	CollectionID string `json:"collection_id"`
	Resource     string `json:"resource"`
	Limit        int    `json:"limit,omitzero" minimum:"1" maximum:"100"`
	Cursor       string `json:"cursor,omitzero"`
}

func (q FindMemoryCitationsRequest) Validate() error {
	if canonical.ValidateUUIDv4(q.CollectionID) != nil || !q.validSelector() {
		return processing.ErrMemoryInvalid
	}
	return nil
}

func (q FindMemoryCitationsRequest) validSelector() bool {
	return strings.TrimSpace(q.Resource) != "" && utf8.ValidString(q.Resource) && q.Limit >= 0 && q.Limit <= 100
}

type FindMemoryCitationsReport struct {
	CollectionID string                     `json:"collection_id"`
	Resource     string                     `json:"resource"`
	Support      string                     `json:"support"`
	Complete     bool                       `json:"complete"`
	Reasons      []string                   `json:"reasons"`
	Total        *int                       `json:"total,omitempty"`
	Items        []MemoryCitingNote         `json:"items"`
	Diagnostics  []MemoryCitationDiagnostic `json:"diagnostics"`
	Truncated    bool                       `json:"truncated"`
	NextCursor   string                     `json:"next_cursor,omitzero"`
}

type MemoryCitingNote struct {
	store.MemoryObservation

	Title     string                           `json:"title"`
	Readiness string                           `json:"readiness"`
	Reason    string                           `json:"reason,omitzero"`
	Count     int                              `json:"count"`
	Labels    []processing.MemoryCitationLabel `json:"labels"`
}

type MemoryCitationDiagnostic struct {
	store.MemoryObservation
	processing.MemoryCitationLabel

	Readiness string `json:"readiness"`
	Reason    string `json:"reason,omitzero"`
}

func findCiting(ctx context.Context, notes []discoveryNote, q FindMemoryCitationsRequest) (FindMemoryCitationsReport, error) {
	if q.Cursor != "" {
		return FindMemoryCitationsReport{}, processing.ErrMemoryInvalid
	}
	return findCitingPage(ctx, notes, q, 0)
}

// findCitingPage takes a verified offset from the caller. Matched lineages
// and diagnostic labels share one page budget, ordered by path and then the
// first byte of the label. Continue auditing after the page fills so that
// coverage and the distinct-note total apply to the entire inventory.
func findCitingPage(ctx context.Context, notes []discoveryNote, q FindMemoryCitationsRequest, offset int) (FindMemoryCitationsReport, error) {
	if err := ctx.Err(); err != nil {
		return FindMemoryCitationsReport{}, err
	}
	if !q.validSelector() || offset < 0 {
		return FindMemoryCitationsReport{}, processing.ErrMemoryInvalid
	}
	if q.Limit == 0 {
		q.Limit = 20
	}
	if q.CollectionID == "" && len(notes) != 0 {
		q.CollectionID = notes[0].Ref.CollectionID
	}
	ordered, err := citingInventory(ctx, notes, q.CollectionID)
	if err != nil {
		return FindMemoryCitationsReport{}, err
	}
	r := FindMemoryCitationsReport{CollectionID: q.CollectionID, Resource: q.Resource, Support: citationSupport}
	// Reject oversized pages before accumulating repeated aliases or long
	// labels. The transport checks the final encoded size including the cursor.
	remaining := 1<<20 - len(q.Resource)
	var rows, total int
	takeRow := func() bool {
		index := rows
		rows++
		return index >= offset && index-offset < q.Limit
	}
	for _, n := range ordered {
		if err := ctx.Err(); err != nil {
			return FindMemoryCitationsReport{}, err
		}
		// A failed read may have no classification. Reserved paths are
		// outside this audit even when their headers cannot be read.
		switch path.Base(n.Ref.Path) {
		case "index.md", "log.md":
			continue
		}
		a, reason, err := inspectCitingNote(ctx, n)
		if err != nil {
			return FindMemoryCitationsReport{}, err
		}
		if reason != "" {
			if !slices.Contains(r.Reasons, reason) {
				r.Reasons = append(r.Reasons, reason)
			}
			continue
		}
		if !slices.ContainsFunc(a.Sources, func(s document.OKFSource) bool { return s.Resource == q.Resource }) {
			continue
		}
		var item *MemoryCitingNote
		matched := false
		for _, label := range a.Labels {
			if label.Status != "matched" {
				if takeRow() {
					remaining -= len(n.Ref.Path) + len(label.Label)
					r.Diagnostics = append(r.Diagnostics, MemoryCitationDiagnostic{
						MemoryObservation: n.Ref, Readiness: n.Readiness, Reason: n.Reason, MemoryCitationLabel: label,
					})
				}
				continue
			}
			if label.Resource != q.Resource {
				continue
			}
			if !matched {
				matched = true
				total++
				if takeRow() {
					remaining -= len(n.Ref.Path) + len(n.Metadata.Title)
					r.Items = append(r.Items, MemoryCitingNote{
						MemoryObservation: n.Ref, Title: n.Metadata.Title, Readiness: n.Readiness, Reason: n.Reason,
					})
					item = &r.Items[len(r.Items)-1]
				}
			}
			if item != nil {
				remaining -= len(label.Label) + len(label.Resource)
				item.Labels = append(item.Labels, label)
				item.Count += label.Count
			}
		}
		if remaining < 0 {
			return FindMemoryCitationsReport{}, processing.ErrMemoryLimit
		}
	}
	if err := ctx.Err(); err != nil {
		return FindMemoryCitationsReport{}, err
	}
	if offset > 0 && offset >= rows {
		return FindMemoryCitationsReport{}, store.ErrMemoryStale
	}
	r.Truncated = rows-offset > q.Limit
	r.Complete = len(r.Reasons) == 0
	if r.Complete {
		r.Total = &total
	}
	return r, nil
}

func inspectCitingNote(ctx context.Context, n *discoveryNote) (processing.MemoryAttribution, string, error) {
	if n.Unavailable {
		return processing.MemoryAttribution{}, "unavailable", nil
	}
	a, err := processing.InspectMemoryCitations(ctx, n.Markdown, n.Metadata)
	switch {
	case errors.Is(err, processing.ErrMemoryLimit):
		return processing.MemoryAttribution{}, discoveryLimit, nil
	case errors.Is(err, processing.ErrMemoryInvalid):
		return processing.MemoryAttribution{}, "malformed_frontmatter", nil
	default:
		return a, "", err
	}
}

func citingInventory(ctx context.Context, notes []discoveryNote, collectionID string) ([]*discoveryNote, error) {
	seen := make(map[string]*discoveryNote, len(notes))
	ordered := make([]*discoveryNote, 0, len(notes))
	for i := range notes {
		n := &notes[i]
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if n.Ref.CollectionID != collectionID || n.Ref.VaultID != notes[0].Ref.VaultID {
			return nil, store.ErrMemoryUnavailable
		}
		if n.Snapshot != notes[0].Snapshot {
			return nil, store.ErrMemoryStale
		}
		if prev := seen[n.Ref.LineageID]; prev != nil {
			if !prev.Ref.Equal(n.Ref) || prev.Unavailable != n.Unavailable || prev.Readiness != n.Readiness || prev.Reason != n.Reason {
				return nil, store.ErrMemoryStale
			}
			continue
		}
		seen[n.Ref.LineageID] = n
		ordered = append(ordered, n)
	}
	slices.SortFunc(ordered, func(a, b *discoveryNote) int { return strings.Compare(a.Ref.Path, b.Ref.Path) })
	for i := 1; i < len(ordered); i++ {
		if ordered[i-1].Ref.Path == ordered[i].Ref.Path {
			return nil, store.ErrMemoryStale
		}
	}
	return ordered, nil
}
