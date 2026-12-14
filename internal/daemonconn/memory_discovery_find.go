package daemonconn

import (
	"context"
	"path"

	"go.kenn.io/docbank/internal/api"
	"go.kenn.io/docbank/internal/apiclient"
	"go.kenn.io/docbank/internal/store"
)

// FindMemoryCitations preserves the literal resource, including whitespace.
// A partial audit must never acquire an exact count during decoding.
func (c *Connection) FindMemoryCitations(ctx context.Context, q api.FindMemoryCitationsRequest) (api.FindMemoryCitationsReport, error) {
	var wire struct {
		api.FindMemoryCitationsReport

		Schema string `json:"$schema,omitzero"`
	}
	vault, err := c.readDiscovery(ctx, q, &wire, func(ctx context.Context, client *apiclient.Client) error {
		_, err := client.FindMemoryCitations(ctx, &apiclient.FindMemoryCitationsRequestOptions{Body: &q})
		return err
	})
	if err != nil {
		return api.FindMemoryCitationsReport{}, err
	}
	if !validMemoryAudit(q, vault, wire.FindMemoryCitationsReport) {
		return api.FindMemoryCitationsReport{}, invalidMemoryResponse()
	}
	return wire.FindMemoryCitationsReport, nil
}

func validMemoryAudit(q api.FindMemoryCitationsRequest, vault string, r api.FindMemoryCitationsReport) bool {
	if r.CollectionID != q.CollectionID || r.Resource != q.Resource || r.Support != memorySupportUnchecked ||
		r.Complete != (r.Total != nil) || r.Complete != (len(r.Reasons) == 0) || r.Total != nil && *r.Total < len(r.Items) ||
		!validDiscoveryPage(q.Limit, len(r.Items)+len(r.Diagnostics), q.Cursor, r.NextCursor, r.Truncated) {
		return false
	}
	for _, reason := range r.Reasons {
		if reason != "unavailable" && reason != "limit" && reason != "malformed_frontmatter" {
			return false
		}
	}
	valid := func(o store.MemoryObservation, readiness, reason string) bool {
		base := path.Base(o.Path)
		return o.VaultID == vault && validMemoryObservation(o, q.CollectionID) && base != "index.md" && base != "log.md" &&
			(indexedDiscoveryReadiness(readiness) && reason == "" || (readiness == "not_indexed" || readiness == "retrieval_excluded") && reason == readiness)
	}
	seen := make(map[string]bool)
	for _, note := range r.Items {
		if !valid(note.MemoryObservation, note.Readiness, note.Reason) || seen[note.LineageID] || len(note.Labels) == 0 {
			return false
		}
		seen[note.LineageID] = true
		count := 0
		for _, label := range note.Labels {
			if label.Status != "matched" || label.Resource != q.Resource || !validCitationLabel(label, note.Size) {
				return false
			}
			count += label.Count
		}
		if count != note.Count {
			return false
		}
	}
	for _, d := range r.Diagnostics {
		if !valid(d.MemoryObservation, d.Readiness, d.Reason) || d.Status == "matched" || !validCitationLabel(d.MemoryCitationLabel, d.Size) {
			return false
		}
	}
	return true
}
