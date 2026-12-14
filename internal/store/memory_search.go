package store

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// MemoryQuery lists a collection when Text is empty. Folder optionally scopes
// searches to a relative directory without a trailing slash. The exclusive
// keyset is the last returned relative path and lineage, in byte order.
type MemoryQuery struct {
	Text, Folder, AfterPath, AfterLineage string
	Limit                                 int
}

func (q MemoryQuery) valid() bool {
	const maxTextRunes = 8192
	if q.Limit < 1 || q.Limit > 100 || len(q.Text) > maxTextRunes*utf8.UTFMax {
		return false
	}
	if q.Folder != "" && (q.Text == "" || strings.TrimSpace(q.Folder) == "" || !validMemoryRelative(q.Folder) ||
		strings.HasPrefix(q.Folder, ".") || strings.Contains(q.Folder, "/.")) {
		return false
	}
	if q.AfterPath != "" || q.AfterLineage != "" {
		if validateMemoryPath(q.AfterPath) != nil || validateUUIDv4(q.AfterLineage) != nil ||
			q.Folder != "" && !strings.HasPrefix(q.AfterPath, q.Folder+"/") {
			return false
		}
	}
	return q.Text == "" || utf8.ValidString(q.Text) && utf8.RuneCountInString(q.Text) <= maxTextRunes &&
		!strings.ContainsRune(q.Text, 0) && strings.TrimSpace(q.Text) != ""
}

// MemoryHit describes the accepted version, independently of indexing progress.
type MemoryHit struct {
	MemoryObservation

	Readiness, Snippet string
}

// MemoryResult counts the authorized matches before applying the keyset.
// CompleteAsOf dates the full scan. Point captures can change Epoch alone.
type MemoryResult struct {
	Items        []MemoryHit
	Total        int
	More         bool
	CompleteAsOf time.Time
	Epoch        string
}

// MemoryPage binds live membership, lexical evidence and readiness to one
// database snapshot. A concurrent change of scan authority voids the page.
func (s *Store) MemoryPage(ctx context.Context, scope MemoryScope, q MemoryQuery) (MemoryResult, error) {
	epoch, complete, err := s.memoryHealthSnapshot(scope)
	if err != nil {
		return MemoryResult{}, err
	}
	if q.Limit == 0 {
		q.Limit = 20
	}
	if !q.valid() {
		return MemoryResult{}, ErrInvalidDocumentQuery
	}
	page := MemoryResult{Items: make([]MemoryHit, 0, q.Limit+1), Epoch: epoch, CompleteAsOf: complete}
	err = s.withLexicalGenerationRead(ctx, func(tx metadataQuerier, gen LexicalGeneration) error {
		current, err := s.memoryCurrentRows(ctx, tx, scope)
		if err != nil || len(current) == 0 {
			return err
		}
		if q.Folder != "" {
			prefix := q.Folder + "/"
			current = slices.DeleteFunc(current, func(o MemoryObservation) bool {
				return !strings.HasPrefix(o.Path, prefix)
			})
		}
		return s.memoryPageTx(ctx, tx, gen.ID, current, q, &page)
	})
	if end, _, healthErr := s.memoryHealthSnapshot(scope); healthErr != nil {
		return MemoryResult{}, healthErr
	} else if end != epoch {
		return MemoryResult{}, ErrMemoryStale
	}
	if err != nil {
		return MemoryResult{}, err
	}
	return page, nil
}

func (s *Store) memoryPageTx(ctx context.Context, tx metadataQuerier, generation string,
	current []MemoryObservation, q MemoryQuery, page *MemoryResult) error {
	var match string
	if q.Text != "" {
		match, _, _ = prepareSearch(q.Text)
		if match == "" {
			return nil
		}
	}

	// memoryCurrentRows returns byte-ordered refs, unique within the watch.
	// Contiguous batches therefore merge in order, regardless of which
	// index rows matched. Keep counting beyond the page and across batches.
	seen := make(map[string]bool, len(current))
	rowIDs := make([]int64, 0, q.Limit)
	for batch := range slices.Chunk(current, s.searchSourceFenceLimit()) {
		var matches map[string]int64
		if match != "" {
			var err error
			matches, err = s.memoryMatchesTx(ctx, tx, generation, q.Text, match, batch)
			if err != nil {
				return err
			}
		}
		for _, o := range batch {
			id, ok := matches[o.ContentVersionID]
			if match != "" && !ok || seen[o.LineageID] {
				continue
			}
			seen[o.LineageID] = true
			page.Total++
			if len(page.Items) > q.Limit || o.Path < q.AfterPath || o.Path == q.AfterPath && o.LineageID <= q.AfterLineage {
				continue
			}
			page.Items = append(page.Items, MemoryHit{MemoryObservation: o})
			if match != "" && len(page.Items) <= q.Limit {
				rowIDs = append(rowIDs, id)
			}
		}
	}
	if len(page.Items) > q.Limit {
		page.More = true
		page.Items = page.Items[:q.Limit]
	}
	for i, hit := range page.Items {
		state, err := s.memoryLexicalStateTx(ctx, tx, hit.MemoryObservation)
		if err != nil {
			return err
		}
		page.Items[i].Readiness = state
	}
	if len(rowIDs) == 0 {
		return nil
	}
	var excerpts []string
	var err error
	if s.postgresSchema != "" {
		excerpts, err = postgresContentExcerpts(ctx, tx, q.Text, generation, rowIDs)
	} else {
		excerpts, err = memorySQLiteExcerpts(ctx, tx, match, generation, rowIDs)
	}
	if err != nil {
		return err
	}
	for i, excerpt := range excerpts {
		page.Items[i].Snippet = boundedExplainedSearchExcerpt(excerpt, 240)
	}
	return nil
}

// memoryMatchesTx selects one matching index row per authorized version.
// A legacy blob can serve many versions. Published rendition evidence
// instead needs an attachment at that exact version's current profile head.
func (s *Store) memoryMatchesTx(ctx context.Context, tx metadataQuerier, generation, text, match string,
	batch []MemoryObservation) (map[string]int64, error) {
	ids := make([]string, len(batch))
	for i, o := range batch {
		ids[i] = o.ContentVersionID
	}
	opts := SearchOptions{ContentVersionIDs: ids}
	var statement string
	var args []any
	if s.postgresSchema != "" {
		expression := postgresSearchExpression(text, 0)
		args = expression.Args
		statement = `SELECT cv.version_id, MIN(i.id) FROM extracted_text i
 JOIN content_versions cv ON cv.blob_hash=i.blob_hash
 JOIN text_searchable_versions sv ON sv.version_id=cv.version_id
 WHERE i.status='ok'`
		if generation != "" {
			args = append(args, generation)
			statement = `SELECT cv.version_id, MIN(i.row_id) FROM rendition_lexical_index i
 JOIN rendition_lexical_generation_builds gb ON gb.build_id=i.build_id
 JOIN rendition_attachments a ON a.build_id=gb.build_id
 JOIN rendition_heads rh ON rh.content_version_id=a.content_version_id
  AND rh.profile_fingerprint=a.profile_fingerprint AND rh.attachment_id=a.attachment_id
 JOIN content_versions cv ON cv.version_id=a.content_version_id
 WHERE gb.generation_id=$` + strconv.Itoa(len(args))
		}
		filter, params := searchFilterSQL(opts, true, len(args))
		statement += " AND i.search_vector @@ (" + expression.SQL + ") " + filter + " GROUP BY cv.version_id"
		args = append(args, params...)
	} else {
		from, where, params := contentSearchSource(match, generation, nil, "CROSS JOIN")
		_, legacy, rendition, filterArgs := searchCandidateFiltersSQL(opts)
		if generation == "" {
			statement = `SELECT cv.version_id, MIN(content_fts.rowid) FROM ` + from + `
 CROSS JOIN content_versions cv ON cv.blob_hash=content_fts.blob_hash
 CROSS JOIN text_searchable_versions sv ON sv.version_id=cv.version_id
 WHERE ` + where + legacy + " GROUP BY cv.version_id"
		} else {
			statement = `SELECT a.content_version_id, MIN(rendition_lexical_fts.rowid) FROM ` + from +
				" WHERE " + where + rendition + " GROUP BY a.content_version_id"
		}
		args = slices.Concat(params, filterArgs)
	}
	rows, err := tx.QueryContext(ctx, statement, args...)
	if err != nil {
		return nil, fmt.Errorf("matching Memory versions: %w", err)
	}
	defer func() { _ = rows.Close() }()
	matches := make(map[string]int64)
	for rows.Next() {
		var version string
		var id int64
		if err := rows.Scan(&version, &id); err != nil {
			return nil, err
		}
		matches[version] = id
	}
	return matches, rows.Err()
}

func memorySQLiteExcerpts(ctx context.Context, tx metadataQuerier, match, generation string, ids []int64) ([]string, error) {
	table := "content_fts"
	if generation != "" {
		table = "rendition_lexical_fts"
	}
	stmt := "SELECT snippet(" + table + ",2,char(1),char(2),' … ',24) FROM " + table + " WHERE " + table + " MATCH ? AND rowid=?"
	excerpts := make([]string, len(ids))
	for i, id := range ids {
		if err := tx.QueryRowContext(ctx, stmt, match, id).Scan(&excerpts[i]); err != nil {
			return nil, fmt.Errorf("reading Memory match excerpt: %w", err)
		}
	}
	return excerpts, nil
}
