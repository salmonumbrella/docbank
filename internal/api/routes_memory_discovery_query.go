package api

import "context"

const discoveryQueryPath = "/api/v1/memory/query"

func (r memoryReader) queryMemory(ctx context.Context, q QueryMemoryRequest) (QueryMemoryReport, error) {
	q, err := normalizeMemoryQuery(q)
	if err != nil {
		return QueryMemoryReport{}, err
	}
	raw := q.Cursor
	q.Cursor = ""
	req := discoveryPageRequest{operation: discoveryQueryPath, collection: q.CollectionID, cursor: raw, query: q, limit: q.Limit, path: q.Path}
	var report QueryMemoryReport
	next, err := r.discoveryPage(ctx, req, func(notes []discoveryNote, p discoveryCursor) (bool, error) {
		result, err := queryNotesPage(ctx, notes, q, p.AsOf, p.Offset)
		report = result
		return result.Truncated, err
	})
	if err != nil {
		return QueryMemoryReport{}, err
	}
	report.NextCursor = next
	return report, nil
}
