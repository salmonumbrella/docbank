package daemonconn

import (
	"context"

	"go.kenn.io/docbank/internal/api"
	"go.kenn.io/docbank/internal/apiclient"
)

// ListMemoryLinks checks both ends of each current, scoped occurrence.
func (c *Connection) ListMemoryLinks(ctx context.Context, q api.ListMemoryLinksRequest) (api.ListMemoryLinksReport, error) {
	var wire struct {
		api.ListMemoryLinksReport

		Schema string `json:"$schema,omitzero"`
	}
	vault, err := c.readDiscovery(ctx, q, &wire, func(ctx context.Context, client *apiclient.Client) error {
		_, err := client.ListMemoryLinks(ctx, &apiclient.ListMemoryLinksRequestOptions{Body: &q})
		return err
	})
	if err != nil {
		return api.ListMemoryLinksReport{}, err
	}
	if !validMemoryLinks(q, vault, wire.ListMemoryLinksReport) {
		return api.ListMemoryLinksReport{}, invalidMemoryResponse()
	}
	return wire.ListMemoryLinksReport, nil
}

func validMemoryLinks(q api.ListMemoryLinksRequest, vault string, r api.ListMemoryLinksReport) bool {
	if r.CollectionID != q.CollectionID || r.Direction != q.Direction || r.LineageID != q.LineageID || r.Status != q.Status ||
		r.SourceKind != q.SourceKind || r.Population != "indexed" || r.Occurrences < len(r.Items) ||
		!validDiscoveryPage(q.Limit, len(r.Items), q.Cursor, r.NextCursor, r.Truncated) {
		return false
	}
	remaining := map[string]int{}
	sources, occurrences := r.ReferringLineages, r.Occurrences
	for _, c := range r.BySourceKind {
		if _, exists := remaining[c.SourceKind]; exists || c.ReferringLineages < 0 || c.ReferringLineages > sources ||
			c.Occurrences < c.ReferringLineages || c.Occurrences > occurrences ||
			(c.Occurrences == 0) != (c.ReferringLineages == 0) || q.SourceKind != "" && c.SourceKind != q.SourceKind && c.Occurrences != 0 ||
			c.SourceKind == "note" && c.ReferringLineages != r.ReferringNotes {
			return false
		}
		remaining[c.SourceKind] = c.Occurrences
		sources -= c.ReferringLineages
		occurrences -= c.Occurrences
	}
	if sources != 0 || occurrences != 0 || len(remaining) != 3 {
		return false
	}
	for _, kind := range []string{"note", "index", "log"} {
		if _, ok := remaining[kind]; !ok {
			return false
		}
	}
	for _, item := range r.Items {
		if remaining[item.SourceKind] <= 0 || item.Source.VaultID != vault || !validMemoryObservation(item.Source, q.CollectionID) ||
			!indexedDiscoveryReadiness(item.SourceReadiness) || item.Start < 0 || item.End <= item.Start || int64(item.End) > item.Source.Size ||
			q.Direction == "from" && item.Source.LineageID != q.LineageID || q.Status != "" && item.Status != q.Status ||
			item.SourceKind != "log" && item.EditorialDate != "" {
			return false
		}
		remaining[item.SourceKind]--
		switch item.Status {
		case "resolved":
			if q.Direction == "broken" || item.Target == nil || item.Target.VaultID != vault ||
				!validMemoryObservation(*item.Target, q.CollectionID) || !indexedDiscoveryReadiness(item.TargetReadiness) ||
				q.Direction == "to" && item.Target.LineageID != q.LineageID || item.Resolution == "" ||
				item.OKFEdge && (item.Kind == "wikilink" || item.Resolution != "exact" || item.OKFKind != "concept") {
				return false
			}
		case "unresolved", "ambiguous":
			if q.Direction == "to" || item.Target != nil || item.TargetReadiness != "" || item.Resolution != "" || item.OKFEdge {
				return false
			}
		default:
			return false
		}
	}
	return true
}
