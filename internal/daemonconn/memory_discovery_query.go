package daemonconn

import (
	"context"
	"strings"
	"time"
	"unicode/utf8"

	"go.kenn.io/docbank/internal/api"
	"go.kenn.io/docbank/internal/apiclient"
)

// QueryMemory counts indexed lineages before paging. Fuzzy suggestions
// never contribute to a count.
func (c *Connection) QueryMemory(ctx context.Context, q api.QueryMemoryRequest) (api.QueryMemoryReport, error) {
	var wire struct {
		api.QueryMemoryReport

		Schema string `json:"$schema,omitzero"`
	}
	vault, err := c.readDiscovery(ctx, q, &wire, func(ctx context.Context, client *apiclient.Client) error {
		_, err := client.QueryMemory(ctx, &apiclient.QueryMemoryRequestOptions{Body: &q})
		return err
	})
	if err != nil {
		return api.QueryMemoryReport{}, err
	}
	if !validQueryMemory(q, vault, wire.QueryMemoryReport) {
		return api.QueryMemoryReport{}, invalidMemoryResponse()
	}
	return wire.QueryMemoryReport, nil
}

func validQueryMemory(q api.QueryMemoryRequest, vault string, r api.QueryMemoryReport) bool {
	rows := len(r.Items) + len(r.Suggestions) + len(r.Buckets)
	if r.CollectionID != q.CollectionID || r.Mode != q.Mode || r.Coverage != "indexed" || r.AsOf.IsZero() || r.AsOf.Location() != time.UTC ||
		r.Total < len(r.Items) || r.Concepts < 0 || r.Concepts > r.Total || r.ExactTotal < 0 || r.ExactTotal > r.Total || r.Missing < 0 || r.Missing > r.Total ||
		!validDiscoveryPage(q.Limit, rows, q.Cursor, r.NextCursor, r.Truncated) {
		return false
	}
	if q.Mode != "path" && r.ExactTotal != 0 || !q.Fuzzy && len(r.Suggestions) != 0 ||
		q.Mode != "aggregate" && (len(r.Buckets) != 0 || r.Missing != 0) ||
		q.Mode == "aggregate" && len(r.Items) != 0 || q.Mode == "count" && rows != 0 {
		return false
	}
	for _, b := range r.Buckets {
		if b.Count < 1 || b.Count > r.Total {
			return false
		}
	}
	prefix := ""
	if q.Folder != "" {
		prefix = strings.TrimSuffix(q.Folder, "/") + "/"
	}
	text := q.Text
	if strings.TrimSpace(text) == "" {
		text = ""
	}
	seen := make(map[string]bool)
	for i, group := range [][]api.MemoryQueryItem{r.Items, r.Suggestions} {
		for _, item := range group {
			if item.VaultID != vault || !validMemoryObservation(item.MemoryObservation, q.CollectionID) ||
				!indexedDiscoveryReadiness(item.Readiness) || !matchesDiscoveryAnnotation(item.OKF, q.OKFFilters) ||
				q.Mode == "path" && strings.Contains(item.Path, text) != (i == 0) ||
				q.Path != "" && item.Path != q.Path || !strings.HasPrefix(item.Path, prefix) || seen[item.LineageID] ||
				item.Excerpt != "" && (q.Mode != "note" && q.Mode != "body" || utf8.RuneCountInString(item.Excerpt) > 256) {
				return false
			}
			seen[item.LineageID] = true
		}
	}
	return true
}

// Only the daemon sees raw fields, individual reviewer events and the full
// findings list. Bind the visible annotation fields to their exact selectors.
func matchesDiscoveryAnnotation(a *api.MemoryOKFAnnotation, filters map[string]string) bool {
	if !validMemoryOKF(a) || a == nil && len(filters) != 0 {
		return false
	}
	for key, want := range filters {
		var got string
		switch key {
		case "kind":
			got = a.Kind
		case "profile_state":
			got = a.ProfileState
		case "status":
			got = a.Status
		case "recorded_tier":
			got = a.RecordedTier
		case "review_applicability":
			got = a.ReviewApplicability
		case "expiry":
			got = a.Expiry
			if want == "expired" {
				want = "stale"
			}
		case "reviewer", "superseded":
			if a.Kind != "concept" || key == "superseded" && want == "true" && a.Status != "deprecated" {
				return false
			}
			continue
		default:
			continue
		}
		if got != want {
			return false
		}
	}
	return true
}
