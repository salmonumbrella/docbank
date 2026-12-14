package store

import (
	"context"
	"database/sql"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"time"

	"go.kenn.io/docbank/internal/canonical"
)

// Host witnesses deliberately have no wire or db tags here. Import uses the
// empty column defaults: a restore has to establish local identity again.
type metadataMemoryCollection struct {
	Type               string         `json:"type"`
	CollectionID       string         `json:"collection_id" db:"collection_id"`
	VaultID            string         `json:"vault_id" db:"vault_id"`
	WatchName          string         `json:"watch_name" db:"watch_name,bytes"`
	Generation         string         `json:"generation" db:"generation"`
	PreviousGeneration string         `json:"previous_generation" db:"previous_generation"`
	BaseFingerprint    string         `json:"base_fingerprint" db:"base_fingerprint"`
	Exclude            jsontext.Value `json:"exclude" db:"exclude_json,json"`
	ExcludePatterns    jsontext.Value `json:"exclude_patterns" db:"exclude_patterns_json,json"`
}

type metadataMemorySource struct {
	Type             string `json:"type"`
	WatchName        string `json:"watch_name" db:"watch_name,bytes"`
	SourceRef        string `json:"source_ref" db:"source_ref,bytes"`
	CollectionID     string `json:"collection_id" db:"collection_id"`
	LineageID        string `json:"lineage_id" db:"lineage_id"`
	ContentVersionID string `json:"content_version_id" db:"content_version_id"`
	ObservedAt       string `json:"observed_at" db:"observed_at"`
}

// An ordinary watch's absence is local scan state. For Memory it also
// prevents a recreated path from inheriting the retired node after restore.
type metadataMemoryAbsence struct {
	Type        string `json:"type"`
	WatchName   string `json:"watch_name" db:"watch_name,bytes"`
	SourceRef   string `json:"source_ref" db:"source_ref,bytes"`
	AbsentSince string `json:"absent_since" db:"absent_since"`
}

// History keeps first observation time. A checkpoint of those same bytes can
// occur later, multiple times, and must remain a separately addressable fact.
type metadataMemoryObservation struct {
	Type             string `json:"type"`
	CollectionID     string `json:"collection_id" db:"collection_id"`
	LineageID        string `json:"lineage_id" db:"lineage_id"`
	VaultID          string `json:"vault_id" db:"vault_id"`
	Path             string `json:"path" db:"path,bytes"`
	NodeID           int64  `json:"node_id" db:"node_id"`
	ContentVersionID string `json:"content_version_id" db:"content_version_id"`
	SHA256           string `json:"sha256" db:"sha256"`
	Size             int64  `json:"size" db:"size"`
	ObservedAt       string `json:"observed_at" db:"observed_at"`
}

var memorySourceMetadataTables = []metadataRecordCodec{
	newMetadataTable(metadataTable[metadataMemoryCollection]{
		record: metadataMemoryCollection{Type: "memory_collection"}, table: "memory_collections",
		suffix: "ORDER BY collection_id", validate: validateMemoryCollectionMetadata,
	}),
	newMetadataTable(metadataTable[metadataMemorySource]{
		record: metadataMemorySource{Type: "memory_source"}, table: "memory_sources",
		suffix: "ORDER BY watch_name, source_ref", validate: validateMemorySourceMetadata,
	}),
	newMetadataTable(metadataTable[metadataMemoryAbsence]{
		record: metadataMemoryAbsence{Type: "memory_absence"}, table: "watch_source_absences",
		suffix:   "JOIN memory_sources USING (watch_name, source_ref) ORDER BY watch_name, source_ref",
		validate: validateMemoryAbsenceMetadata, insert: insertMemoryAbsenceMetadata,
	}),
	newMetadataTable(metadataTable[metadataMemoryObservation]{
		record: metadataMemoryObservation{Type: "memory_history"}, table: "memory_history",
		suffix: "ORDER BY collection_id, lineage_id, path, content_version_id", validate: validateMemoryObservationMetadata,
	}),
	newMetadataTable(metadataTable[metadataMemoryObservation]{
		record: metadataMemoryObservation{Type: "memory_receipt"}, table: "memory_receipts",
		suffix: "ORDER BY collection_id, lineage_id, path, content_version_id, observed_at", validate: validateMemoryObservationMetadata,
	}),
}

func validateMemoryCollectionMetadata(r metadataMemoryCollection) error {
	if err := validateMemoryCollection(MemoryCollection{
		CollectionID: r.CollectionID, VaultID: r.VaultID, WatchName: r.WatchName, Generation: r.Generation,
	}); err != nil {
		return err
	}
	p := MemoryPolicy{BaseFingerprint: r.BaseFingerprint, PreviousGeneration: r.PreviousGeneration}
	if p.PreviousGeneration == r.Generation ||
		len(r.Exclude) > maxMemoryPolicyBytes || len(r.ExcludePatterns) > maxMemoryPolicyBytes ||
		json.Unmarshal(r.Exclude, &p.Exclude) != nil || p.Exclude == nil ||
		json.Unmarshal(r.ExcludePatterns, &p.ExcludePatterns) != nil || p.ExcludePatterns == nil {
		return ErrMemoryBinding
	}
	return validateMemoryPolicy(p)
}

func validateMemorySourceMetadata(r metadataMemorySource) error {
	if ValidatePushName(r.WatchName) != nil || validateMemoryPath(r.SourceRef) != nil ||
		validateUUIDv4(r.CollectionID) != nil || validateUUIDv4(r.LineageID) != nil ||
		validateUUIDv4(r.ContentVersionID) != nil {
		return ErrMemoryBinding
	}
	_, err := memoryMetadataTime(r.ObservedAt)
	return err
}

func validateMemoryAbsenceMetadata(r metadataMemoryAbsence) error {
	if ValidatePushName(r.WatchName) != nil || validateMemoryPath(r.SourceRef) != nil {
		return ErrMemoryBinding
	}
	_, err := memoryAbsenceTime(r.AbsentSince)
	return err
}

func memoryAbsenceTime(since string) (time.Time, error) {
	// ReconcileWatchSourcePresence persists whole UTC seconds.
	stamp, err := time.Parse(time.RFC3339, since)
	if err != nil || stamp.IsZero() || stamp.Year() < 1 || stamp.UTC().Format(time.RFC3339) != since {
		return time.Time{}, errors.New("invalid Memory absence timestamp")
	}
	return stamp, nil
}

// The underlying foreign key accepts any watch. Only restore a mark against
// an exact Memory cursor already imported from the same stream.
func insertMemoryAbsenceMetadata(ctx context.Context, tx *sql.Tx, r metadataMemoryAbsence, postgres bool) error {
	result, err := tx.ExecContext(ctx, `INSERT INTO watch_source_absences(watch_name,source_ref,absent_since)
		SELECT watch_name,source_ref,$1 FROM memory_sources WHERE watch_name=$2 AND source_ref=$3`,
		r.AbsentSince, storedString(postgres, r.WatchName), storedString(postgres, r.SourceRef))
	if err != nil {
		return fmt.Errorf("restoring Memory absence: %w", err)
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return ErrMemoryBinding
	}
	return nil
}

func memoryMetadataTime(stamp string) (time.Time, error) {
	observed, err := time.Parse(timestampLayout, stamp)
	if err != nil || observed.IsZero() || observed.Year() < 1 || observed.UTC().Format(timestampLayout) != stamp {
		return time.Time{}, errors.New("invalid Memory observation timestamp")
	}
	return observed, nil
}

func validateMemoryObservationMetadata(r metadataMemoryObservation) error {
	observed, err := memoryMetadataTime(r.ObservedAt)
	if err != nil {
		return err
	}
	return validateMemoryObservation(MemoryObservation{
		CollectionID: r.CollectionID, LineageID: r.LineageID, VaultID: r.VaultID, Path: r.Path,
		NodeID: r.NodeID, ContentVersionID: r.ContentVersionID, SHA256: r.SHA256, Size: r.Size, ObservedAt: observed,
	})
}

// Validate the same snapshot before emitting the header and before committing
// a restore. The Store opening a restore still has its bootstrap vault ID.
func validateMemorySourceMetadataState(ctx context.Context, q metadataQuerier, vaultID string, postgres bool) error {
	for _, codec := range memorySourceMetadataTables {
		if err := codec.validateRows(ctx, q); err != nil {
			return err
		}
	}
	var mismatch bool
	if err := q.QueryRowContext(ctx, `SELECT EXISTS(
        SELECT 1 FROM memory_collections WHERE vault_id<>$1
    )`, vaultID).Scan(&mismatch); err != nil {
		return fmt.Errorf("checking Memory collection vault: %w", err)
	}
	if mismatch {
		return errors.New("memory collection belongs to another vault")
	}

	checks := []struct{ name, query string }{
		{"Memory watch is also owned by push", `
            SELECT 1 FROM memory_collections c JOIN push_sources p
            ON c.watch_name=` + storedStringSQL(postgres, "p.push_name")},
		{"Memory watch cursor lacks a source", `
            SELECT 1 FROM memory_collections c JOIN watch_sources w ON w.watch_name=c.watch_name
            LEFT JOIN memory_sources m ON m.watch_name=w.watch_name AND m.source_ref=w.source_ref
            WHERE m.collection_id IS NULL OR m.collection_id<>c.collection_id`},
		// A pruned accepted version leaves a deliberately unavailable cursor.
		// A surviving UUID must match the exact cursor and a history row.
		{"Memory source does not match its accepted version", `
            SELECT 1 FROM memory_sources m
            LEFT JOIN memory_collections c ON c.collection_id=m.collection_id AND c.watch_name=m.watch_name
            LEFT JOIN watch_sources w ON w.watch_name=m.watch_name AND w.source_ref=m.source_ref
            LEFT JOIN content_versions v ON v.version_id=m.content_version_id
            LEFT JOIN memory_history h ON h.collection_id=m.collection_id AND h.lineage_id=m.lineage_id
                AND h.path=m.source_ref AND h.content_version_id=m.content_version_id
            WHERE c.collection_id IS NULL OR w.node_id IS NULL OR
                (v.version_id IS NOT NULL AND (v.node_id<>w.node_id OR v.blob_hash<>w.blob_hash
                    OR v.size<>w.size OR h.node_id IS NULL))`},
		// Path and current lineage may have changed. Original watch provenance
		// binds the archived node to its collection independently of its name.
		{"Memory history does not match its vault, watch or content version", `
            SELECT 1 FROM memory_history h
            LEFT JOIN memory_collections c ON c.collection_id=h.collection_id
            LEFT JOIN content_versions v ON v.version_id=h.content_version_id
            WHERE c.collection_id IS NULL OR h.vault_id<>c.vault_id OR v.version_id IS NULL
                OR h.node_id<>v.node_id OR h.sha256<>v.blob_hash OR h.size<>v.size
                OR NOT EXISTS (SELECT 1 FROM provenance p JOIN ingests i ON i.id=p.ingest_id
                    WHERE p.node_id=h.node_id AND i.source_kind='watch' AND i.source_desc=c.watch_name)`},
		{"Memory receipt does not match its history", `
            SELECT 1 FROM memory_receipts r LEFT JOIN memory_history h
                ON h.collection_id=r.collection_id AND h.lineage_id=r.lineage_id
                AND h.path=r.path AND h.content_version_id=r.content_version_id
            WHERE h.node_id IS NULL OR r.vault_id<>h.vault_id OR r.node_id<>h.node_id
                OR r.sha256<>h.sha256 OR r.size<>h.size`},
		{"Memory lineage spans multiple nodes", `
            SELECT 1 FROM (
                SELECT collection_id,lineage_id,node_id FROM memory_history
                UNION ALL
                SELECT m.collection_id,m.lineage_id,w.node_id FROM memory_sources m
                JOIN watch_sources w ON w.watch_name=m.watch_name AND w.source_ref=m.source_ref
            ) members GROUP BY collection_id,lineage_id HAVING MIN(node_id)<>MAX(node_id)`},
	}
	for _, check := range checks {
		if err := q.QueryRowContext(ctx, "SELECT EXISTS("+check.query+")").Scan(&mismatch); err != nil {
			return fmt.Errorf("checking metadata (%s): %w", check.name, err)
		}
		if mismatch {
			return errors.New(check.name)
		}
	}
	return nil
}

type metadataMemoryRetirement struct {
	Type             string `json:"type"`
	CollectionID     string `json:"collection_id" db:"collection_id"`
	LineageID        string `json:"lineage_id" db:"lineage_id"`
	WatchName        string `json:"watch_name" db:"watch_name,bytes"`
	Generation       string `json:"generation" db:"generation"`
	SourceRef        string `json:"source_ref" db:"source_ref,bytes"`
	NodeID           int64  `json:"node_id" db:"node_id"`
	ContentVersionID string `json:"content_version_id" db:"content_version_id"`
	SHA256           string `json:"sha256" db:"sha256"`
	Size             int64  `json:"size" db:"size"`
	ObservedAt       string `json:"observed_at" db:"observed_at"`
	Reason           string `json:"reason" db:"reason"`
	NextLineageID    string `json:"next_lineage_id" db:"next_lineage_id"`
	RetiredAt        string `json:"retired_at" db:"retired_at"`
}

var memoryRetirementMetadata = newMetadataTable(metadataTable[metadataMemoryRetirement]{
	record: metadataMemoryRetirement{Type: "memory_retirement"}, table: "memory_retirements",
	suffix: "ORDER BY collection_id,lineage_id", validate: validateMemoryRetirement,
})

func validateMemoryRetirement(r metadataMemoryRetirement) error {
	if r.NodeID <= 0 || r.Size < 0 || !canonical.IsSHA256Hex(r.SHA256) || !canonical.IsSHA256Hex(r.Generation) ||
		r.Reason != "missing" && r.Reason != memorySuperseded ||
		r.NextLineageID != "" && (r.Reason != memorySuperseded || validateUUIDv4(r.NextLineageID) != nil || r.NextLineageID == r.LineageID) {
		return ErrMemoryBinding
	}
	if _, err := memoryMetadataTime(r.RetiredAt); err != nil {
		return err
	}
	return validateMemorySourceMetadata(metadataMemorySource{
		CollectionID: r.CollectionID, LineageID: r.LineageID, WatchName: r.WatchName, SourceRef: r.SourceRef,
		ContentVersionID: r.ContentVersionID, ObservedAt: r.ObservedAt,
	})
}

// Remove each final owner exactly once. Superseded lineages can share a
// node with its successor but cannot take the place of a final owner.
func validateMemoryRetirements(ctx context.Context, q metadataQuerier, owners map[int64]watchSourceKey) error {
	if err := memoryRetirementMetadata.validateRows(ctx, q); err != nil {
		return err
	}
	var invalid bool
	err := q.QueryRowContext(ctx, `SELECT EXISTS(
  SELECT 1 FROM memory_retirements r
  LEFT JOIN memory_collections c ON c.collection_id=r.collection_id AND c.watch_name=r.watch_name
  LEFT JOIN content_versions v ON v.version_id=r.content_version_id
  LEFT JOIN memory_history h ON h.collection_id=r.collection_id AND h.lineage_id=r.lineage_id
    AND h.path=r.source_ref AND h.content_version_id=r.content_version_id
  WHERE c.collection_id IS NULL OR
   (v.version_id IS NOT NULL AND (v.node_id<>r.node_id OR v.blob_hash<>r.sha256 OR v.size<>r.size OR h.node_id IS NULL))
   OR EXISTS(SELECT 1 FROM memory_sources m WHERE m.collection_id=r.collection_id AND m.lineage_id=r.lineage_id)
   OR EXISTS(SELECT 1 FROM memory_history x WHERE x.collection_id=r.collection_id AND x.lineage_id=r.lineage_id AND x.node_id<>r.node_id)
   OR (r.next_lineage_id<>'' AND NOT EXISTS(
    SELECT 1 FROM memory_sources m JOIN watch_sources w ON w.watch_name=m.watch_name AND w.source_ref=m.source_ref
    WHERE m.collection_id=r.collection_id AND m.lineage_id=r.next_lineage_id AND w.node_id=r.node_id AND m.source_ref=r.source_ref
    UNION ALL SELECT 1 FROM memory_retirements n WHERE n.collection_id=r.collection_id AND n.lineage_id=r.next_lineage_id
    AND n.node_id=r.node_id AND n.source_ref=r.source_ref))
 )`).Scan(&invalid)
	if err != nil {
		return err
	}
	if invalid {
		return ErrMemoryBinding
	}
	rows, err := q.QueryContext(ctx, `SELECT watch_name,node_id,SUM(CASE WHEN reason='missing' THEN 1 ELSE 0 END)
  FROM memory_retirements GROUP BY watch_name,node_id`)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var name string
		var id, finalOwners int64
		if err := rows.Scan(&name, &id, &finalOwners); err != nil {
			return err
		}
		if owner, ok := owners[id]; !ok || owner.watchName != name || finalOwners > 1 {
			return errors.New("memory retirement does not match provenance owner")
		}
		if finalOwners == 1 {
			delete(owners, id)
		}
	}
	return rows.Err()
}
