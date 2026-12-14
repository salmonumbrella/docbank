package api

import (
	"context"

	"go.kenn.io/docbank/internal/store"
)

const discoveryLinksPath = "/api/v1/memory/links"

func (r memoryReader) listMemoryLinks(ctx context.Context, q ListMemoryLinksRequest) (ListMemoryLinksReport, error) {
	if q.Limit == 0 {
		q.Limit = discoveryDefaultLimit
	}
	raw := q.Cursor
	q.Cursor = ""
	req := discoveryPageRequest{operation: discoveryLinksPath, collection: q.CollectionID, cursor: raw, query: q, limit: q.Limit, lineage: q.LineageID}
	var report ListMemoryLinksReport
	next, err := r.discoveryPage(ctx, req, func(notes []discoveryNote, p discoveryCursor) (bool, error) {
		result, err := listLinks(ctx, notes, q)
		if err != nil {
			return false, err
		}
		if p.Offset > 0 && p.Offset >= len(result.Items) {
			return false, store.ErrMemoryStale
		}
		end := min(len(result.Items), p.Offset+q.Limit)
		result.Truncated = end < len(result.Items)
		result.Items = result.Items[p.Offset:end]
		report = result
		return result.Truncated, nil
	})
	if err != nil {
		return ListMemoryLinksReport{}, err
	}
	report.NextCursor = next
	return report, nil
}
