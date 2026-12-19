package store

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"go.kenn.io/docbank/document"
)

// HasEmbeddingHeads reports retained vectors for a binding, including trashed documents.
func (s *Store) HasEmbeddingHeads(ctx context.Context, profile, binding string) (bool, error) {
	var exists bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM embedding_heads WHERE profile_fingerprint=$1 AND binding_id=$2)`, profile, binding).Scan(&exists)
	return exists, err
}

// liveNodesBelow lists the live roots that the clause selects and their live
// descendants. Nested roots list a node once per root.
func liveNodesBelow(roots string) string {
	return `WITH RECURSIVE live(id) AS (
 SELECT id FROM nodes WHERE ` + roots + ` AND trashed_at IS NULL
 UNION ALL SELECT n.id FROM nodes n JOIN live l ON n.parent_id=l.id WHERE n.trashed_at IS NULL
 ) `
}

var (
	liveNodesSQL             = liveNodesBelow("parent_id IS NULL")
	liveProcessingTargetsSQL = liveNodesSQL + `SELECT n.id,v.version_id,n.name FROM nodes n JOIN live l ON l.id=n.id
 JOIN content_versions v ON v.version_id=n.current_version_id
`
)

// MissingProcessingTargetsAfter excludes published work at the selected
// profile, including after daemon restart. Failed text jobs remain eligible.
func (s *Store) MissingProcessingTargetsAfter(ctx context.Context, profile, after string, bindings, limit int) ([]DocumentSummary, error) {
	if bindings < 1 || limit < 1 || limit > 1000 {
		return nil, errors.New("invalid processing backfill bounds")
	}
	return s.documentSummaries(ctx, liveProcessingTargetsSQL+s.missingTargetsFilter(false, "", 0), after, profile, bindings, limit)
}

// MissingFolderProcessingTargetsAfter pages like MissingProcessingTargetsAfter
// but only below the given live folders. Nested folders list a version once.
func (s *Store) MissingFolderProcessingTargetsAfter(ctx context.Context, profile, after string, bindings, limit int, folders []int64) ([]DocumentSummary, error) {
	if bindings < 1 || limit < 1 || limit > 1000 {
		return nil, errors.New("invalid processing backfill bounds")
	}
	if len(folders) == 0 {
		return nil, nil
	}
	// Node IDs are integers, so inlining them keeps the shared filter's
	// placeholder numbering intact.
	ids := make([]string, len(folders))
	for i, id := range folders {
		ids[i] = strconv.FormatInt(id, 10)
	}
	query := liveNodesBelow(`id IN (`+strings.Join(ids, ",")+`)`) + `SELECT n.id,v.version_id,n.name FROM nodes n
 JOIN (SELECT DISTINCT id FROM live) l ON l.id=n.id
 JOIN content_versions v ON v.version_id=n.current_version_id
` + s.missingTargetsFilter(false, "", 0)
	return s.documentSummaries(ctx, query, after, profile, bindings, limit)
}

// FolderProcessingStageCounts is a bounded, read-only view of work below a
// folder. Pending means queued or running, blocked means waiting on a retry or
// operator action, and failed means a terminal job failure. Completed counts
// current retained output for that stage.
type FolderProcessingStageCounts struct {
	Pending   int
	Blocked   int
	Failed    int
	Completed int
}

// FolderProcessingReport counts the two durable folder-processing stages for
// current live files. mediaTypes and bindings are the profile's accepted
// rendition formats and rendition-chunk bindings; an empty mediaTypes slice
// means no media-type filter.
type FolderProcessingReport struct {
	Documents            int
	PendingDocuments     int
	UninspectedDocuments int
	Rendition            FolderProcessingStageCounts
	Embedding            FolderProcessingStageCounts
}

// FolderProcessingReport reads durable stage state without changing worker
// queues. It deliberately returns aggregate counts, never source paths or
// provider payloads.
func (s *Store) FolderProcessingReport(ctx context.Context, profile string, roots []int64, mediaTypes, bindings []string) (FolderProcessingReport, error) {
	var report FolderProcessingReport
	if len(roots) == 0 {
		return report, nil
	}
	if len(bindings) == 0 {
		return report, errors.New("folder processing report requires an embedding binding")
	}
	rootIDs := make([]string, len(roots))
	for i, id := range roots {
		if id <= 0 {
			return report, errors.New("folder processing report contains an invalid root")
		}
		rootIDs[i] = strconv.FormatInt(id, 10)
	}
	bindingsJSON, err := json.Marshal(bindings)
	if err != nil {
		return report, err
	}
	mediaJSON, err := json.Marshal(mediaTypes)
	if err != nil {
		return report, err
	}
	d := metadataJSONDialect{s.postgresSchema != ""}
	rootScope := liveNodesBelow("id IN (" + strings.Join(rootIDs, ",") + ")")
	mediaFilter := ""
	args := []any{profile, string(bindingsJSON), len(bindings)}
	if len(mediaTypes) > 0 {
		mediaFilter = ` AND ` + mimeBaseSQL(s.postgresSchema != "", "v.mime_type") +
			` IN (SELECT lower(trim(value)) FROM ` + d.arrayValues("$4") + `)`
		args = append(args, string(mediaJSON))
	}
	query := rootScope + `SELECT v.version_id,
        EXISTS(SELECT 1 FROM rendition_job_waiters rw WHERE rw.content_version_id=v.version_id AND rw.profile_fingerprint=$1 AND rw.state IN ('waiting','rejected')) AS rendition_admitted,
		EXISTS(SELECT 1 FROM rendition_heads rh
			WHERE rh.content_version_id=v.version_id AND rh.profile_fingerprint=$1) AS rendition_complete,
		EXISTS(SELECT 1 FROM rendition_job_waiters rw JOIN rendition_jobs rj ON rj.job_id=rw.job_id
			WHERE rw.content_version_id=v.version_id AND rw.profile_fingerprint=$1
			AND ((rw.state='waiting' AND rj.state IN ('retry_wait','operator_required'))
			 OR (rw.state='rejected' AND NOT EXISTS (SELECT 1 FROM rendition_job_waiters newer
			   WHERE newer.content_version_id=rw.content_version_id AND newer.profile_fingerprint=rw.profile_fingerprint
			     AND newer.state='waiting' AND newer.updated_at > rw.updated_at)))) AS rendition_blocked,
		EXISTS(SELECT 1 FROM rendition_job_waiters rw JOIN rendition_jobs rj ON rj.job_id=rw.job_id
			WHERE rw.content_version_id=v.version_id AND rw.profile_fingerprint=$1 AND rw.state='waiting'
			AND rj.state='failed') AS rendition_failed,
		(
			SELECT COUNT(DISTINCT eh.binding_id) FROM embedding_heads eh
			WHERE eh.content_version_id=v.version_id AND eh.profile_fingerprint=$1
			  AND eh.input_kind='rendition_chunk'
			  AND eh.binding_id IN (SELECT value FROM ` + d.arrayValues("$2") + `)
		) >= $3 AS embedding_complete,
		EXISTS(SELECT 1 FROM embedding_jobs ej
			WHERE ej.content_version_id=v.version_id AND ej.profile_fingerprint=$1
			  AND ej.input_kind='rendition_chunk' AND ej.binding_id IN (SELECT value FROM ` + d.arrayValues("$2") + `)
			  AND ej.state IN ('retry_wait','operator_required')) AS embedding_blocked,
		EXISTS(SELECT 1 FROM embedding_jobs ej
			WHERE ej.content_version_id=v.version_id AND ej.profile_fingerprint=$1
			  AND ej.input_kind='rendition_chunk' AND ej.binding_id IN (SELECT value FROM ` + d.arrayValues("$2") + `)
			  AND ej.state='failed') AS embedding_failed,
		` + emptyRenditionChunkSQL("v.version_id", "$1") + ` AS rendition_omission
		FROM nodes n JOIN live l ON l.id=n.id
		JOIN content_versions v ON v.version_id=n.current_version_id
		WHERE n.kind='file' AND n.trashed_at IS NULL` + mediaFilter
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return report, err
	}
	defer func() { _ = rows.Close() }()
	type folderProcessingRow struct {
		versionID                                                               string
		renditionAdmitted, renditionComplete, renditionBlocked, renditionFailed bool
		embeddingComplete, embeddingBlocked, embeddingFailed, renditionOmission bool
	}
	var sourceRows []folderProcessingRow
	for rows.Next() {
		var item folderProcessingRow
		if err := rows.Scan(&item.versionID, &item.renditionAdmitted, &item.renditionComplete, &item.renditionBlocked, &item.renditionFailed,
			&item.embeddingComplete, &item.embeddingBlocked, &item.embeddingFailed, &item.renditionOmission); err != nil {
			return report, err
		}
		sourceRows = append(sourceRows, item)
	}
	if err := rows.Err(); err != nil {
		return report, err
	}
	keys := make([]EmbeddingHeadKey, 0, len(sourceRows)*len(bindings))
	for _, item := range sourceRows {
		for _, binding := range bindings {
			keys = append(keys, EmbeddingHeadKey{ContentVersionID: item.versionID, BindingID: binding, InputKind: document.EmbeddingInputRenditionChunk})
		}
	}
	suppressed := make(map[string]bool)
	for start := 0; start < len(keys); start += 1000 {
		end := min(start+1000, len(keys))
		batch, suppressionErr := s.EmbeddingPurgeSuppressedVersions(ctx, profile, keys[start:end])
		if suppressionErr != nil {
			return report, suppressionErr
		}
		for versionID := range batch {
			suppressed[versionID] = true
		}
	}
	for _, item := range sourceRows {
		if suppressed[item.versionID] {
			continue
		}
		report.Documents++
		if !item.renditionAdmitted && !item.renditionComplete {
			report.UninspectedDocuments++
			continue
		}
		switch {
		case item.renditionComplete:
			report.Rendition.Completed++
		case item.renditionFailed:
			report.Rendition.Failed++
		case item.renditionBlocked:
			report.Rendition.Blocked++
		default:
			// A file with no waiter is pending admission as soon as consent is
			// available. The service adjusts this bucket for missing consent.
			report.Rendition.Pending++
		}
		switch {
		case item.embeddingComplete:
			report.Embedding.Completed++
		case item.renditionOmission:
			// No vectors exist and no embedding work remains.
		case item.embeddingFailed:
			report.Embedding.Failed++
		case item.embeddingBlocked || item.renditionFailed || item.renditionBlocked:
			report.Embedding.Blocked++
		default:
			report.Embedding.Pending++
		}
		if !item.renditionComplete || (!item.embeddingComplete && !item.renditionOmission) {
			report.PendingDocuments++
		}
	}
	return report, nil
}

func (s *Store) documentSummaries(ctx context.Context, query string, args ...any) ([]DocumentSummary, error) {
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []DocumentSummary
	for rows.Next() {
		var item DocumentSummary
		if err := rows.Scan(&item.NodeID, &item.ContentVersionID, &item.Name); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

// WatchedRenditionTarget is a current version that still holds the bytes a
// watch last recorded for its source. MediaType and SourceRef let the caller
// resolve the watch's route the same way import admission does.
type WatchedRenditionTarget struct {
	DocumentSummary

	WatchName string
	SourceRef string
	MediaType string
}

// MissingWatchedRenditionTargetsAfter pages current versions with a rendition
// head for the profile whose node has a watch_sources row from one of the
// named watches with the version's hash and size. Only rendition chunk
// bindings settle a target. A rendition head does not record whether a watch
// or an operator built it.
func (s *Store) MissingWatchedRenditionTargetsAfter(ctx context.Context, profile, after string, bindings, limit int, watches []string) ([]WatchedRenditionTarget, error) {
	if bindings < 1 || limit < 1 || limit > 1000 {
		return nil, errors.New("invalid processing backfill bounds")
	}
	if len(watches) == 0 {
		return nil, nil
	}
	query := liveNodesSQL + `SELECT n.id,v.version_id,n.name,ws.watch_name,ws.source_ref,COALESCE(v.mime_type,'') FROM nodes n JOIN live l ON l.id=n.id
 JOIN content_versions v ON v.version_id=n.current_version_id
 JOIN watch_sources ws ON ws.node_id=n.id AND ws.blob_hash=v.blob_hash AND ws.size=v.size
` + s.missingTargetsFilter(true, ` AND ws.watch_name IN (`+numberedPlaceholders(len(watches), 2)+`)`, len(watches))
	args := []any{after, profile}
	for _, watch := range watches {
		args = append(args, storedString(s.postgresSchema != "", watch))
	}
	args = append(args, bindings, limit)
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []WatchedRenditionTarget
	for rows.Next() {
		var item WatchedRenditionTarget
		if err := rows.Scan(&item.NodeID, &item.ContentVersionID, &item.Name, &item.WatchName, &item.SourceRef, &item.MediaType); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

// missingTargetsFilter uses $1 after and $2 profile, then the scope's own
// scopeArgs placeholders from $3, then bindings and limit. SQLite numbers $N
// parameters by first appearance, so they appear in numeric order.
// Rendered targets must have a rendition head for the profile and are
// settled only by its chunk bindings.
func (s *Store) missingTargetsFilter(rendered bool, scope string, scopeArgs int) string {
	d := metadataJSONDialect{s.postgresSchema != ""}
	bindingRows := d.arrayValues(d.text("p.canonical_profile", "embeddings"))
	if d.postgres {
		bindingRows = d.arrayValues("p.embedding_bindings_json")
	}
	bindings, limit := fmt.Sprintf("$%d", 3+scopeArgs), fmt.Sprintf("$%d", 4+scopeArgs)
	headKind := "h.input_kind<>'image'"
	renderedFilter := ""
	if rendered {
		headKind = "h.input_kind='rendition_chunk'"
		renderedFilter = ` AND EXISTS(SELECT 1 FROM rendition_heads rh WHERE rh.content_version_id=v.version_id AND rh.profile_fingerprint=$2)`
	}
	return ` WHERE n.trashed_at IS NULL AND v.version_id>$1` + renderedFilter + scope + `
 AND (SELECT COUNT(DISTINCT binding_id) FROM (
 SELECT h.binding_id FROM embedding_heads h
 WHERE h.content_version_id=v.version_id AND h.profile_fingerprint=$2 AND ` + headKind + `
 UNION SELECT ` + d.text("value", "name") + ` FROM processing_profiles p CROSS JOIN ` + bindingRows + `
 WHERE p.profile_fingerprint=$2 AND ` + d.text("value", "input_kind") + `='rendition_chunk'
 AND ` + emptyRenditionChunkSQL("v.version_id", "$2") + `
 ) settled) < ` + bindings + `
 ORDER BY v.version_id LIMIT ` + limit
}

// An active omission-only build is the durable outcome for chunk bindings
// that have no text to send. Publication validates its empty evidence authority.
func emptyRenditionChunkSQL(version, profile string) string {
	return `EXISTS(SELECT 1 FROM rendition_heads rh
 JOIN rendition_attachments ra ON ra.attachment_id=rh.attachment_id
 JOIN rendition_builds rb ON rb.build_id=ra.build_id
 WHERE rh.content_version_id=` + version + ` AND rh.profile_fingerprint=` + profile + `
 AND rb.unit_count=0 AND rb.lexical_segment_count=0 AND rb.completeness='partial')`
}
