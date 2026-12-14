package store

import (
	"context"
	"database/sql"
	"fmt"
)

// MemorySourceRetired reports a blocked legacy cursor. A durable retirement
// removes that cursor, so a new file can be ingested under a fresh identity.
func (s *Store) MemorySourceRetired(ctx context.Context, watch, ref string) (bool, error) {
	var absent bool
	pg := s.postgresSchema != ""
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM watch_source_absences WHERE watch_name=$1 AND source_ref=$2)`, storedString(pg, watch), storedString(pg, ref)).Scan(&absent)
	if err != nil {
		return false, fmt.Errorf("checking Memory source retirement: %w", err)
	}
	return absent, nil
}

// Previous watch scans confirmed these disappearances. Convert only that watch's
// marked cursors during verified activation, before a point capture or scan
// can encounter a new occupant. The portable history and receipts survive.
func (s *Store) retireLegacyMemoryAbsencesTx(ctx context.Context, tx *sql.Tx, c MemoryCollection) error {
	watch := storedString(s.postgresSchema != "", c.WatchName)
	rows, err := tx.QueryContext(ctx, `SELECT a.source_ref,a.absent_since,m.lineage_id,m.content_version_id,
  m.observed_at,w.node_id,w.blob_hash,w.size
  FROM watch_source_absences a
  JOIN watch_sources w USING(watch_name,source_ref)
  JOIN memory_sources m USING(watch_name,source_ref)
  WHERE a.watch_name=$1 AND m.collection_id=$2`, watch, c.CollectionID)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	var retired []metadataMemoryRetirement
	for rows.Next() {
		r := metadataMemoryRetirement{CollectionID: c.CollectionID, WatchName: c.WatchName, Generation: c.Generation, Reason: "missing"}
		var since string
		if err := rows.Scan(&r.SourceRef, &since, &r.LineageID, &r.ContentVersionID, &r.ObservedAt, &r.NodeID, &r.SHA256, &r.Size); err != nil {
			return err
		}
		stamp, err := memoryAbsenceTime(since)
		if err != nil {
			return err
		}
		r.RetiredAt = stamp.UTC().Format(timestampLayout)
		retired = append(retired, r)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, r := range retired {
		if err := s.insertMemoryRetirementTx(ctx, tx, r); err != nil {
			return err
		}
		if err := s.deleteRetiredCursorTx(ctx, tx, r.WatchName, r.SourceRef, r.NodeID); err != nil {
			return err
		}
	}
	return nil
}
