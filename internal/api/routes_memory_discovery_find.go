package api

import "context"

const discoveryFindPath = "/api/v1/memory/citations/find"

func (r memoryReader) findMemoryCitations(ctx context.Context, q FindMemoryCitationsRequest) (FindMemoryCitationsReport, error) {
	if q.Limit == 0 {
		q.Limit = discoveryDefaultLimit
	}
	raw := q.Cursor
	q.Cursor = ""
	req := discoveryPageRequest{operation: discoveryFindPath, collection: q.CollectionID, cursor: raw, query: q, limit: q.Limit, inventory: true}
	var report FindMemoryCitationsReport
	next, err := r.discoveryPage(ctx, req, func(notes []discoveryNote, p discoveryCursor) (bool, error) {
		result, err := findCitingPage(ctx, notes, q, p.Offset)
		report = result
		return result.Truncated, err
	})
	if err != nil {
		return FindMemoryCitationsReport{}, err
	}
	report.NextCursor = next
	return report, nil
}
