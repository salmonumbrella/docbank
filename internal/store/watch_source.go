package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

// RebindWatchedSource changes the operational cursor without changing archived content or placement.
func (s *Store) RebindWatchedSource(ctx context.Context, watchName, oldRef, newRef string, expectedNodeID int64) (Node, error) {
	for _, ref := range []string{oldRef, newRef} {
		if err := validateWatchSourceRecord(metadataWatchSource{
			Type: metadataWatchSourceType, WatchName: watchName, SourceRef: ref,
			NodeID: expectedNodeID, BlobHash: strings.Repeat("0", 64), Size: 0,
		}); err != nil {
			return Node{}, err
		}
	}
	if oldRef == newRef {
		return Node{}, errors.New("watched source destination is unchanged")
	}
	var node Node
	err := s.withStorageTx(ctx, func(tx *sql.Tx) error {
		var owned, occupied bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM push_sources WHERE node_id=$1)`, expectedNodeID).Scan(&owned); err != nil {
			return err
		}
		if owned {
			return fmt.Errorf("watched node %d is already owned by push", expectedNodeID)
		}
		if ValidatePushName(watchName) == nil && ValidatePushRef(newRef) == nil {
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM push_sources WHERE push_name=$1 AND source_ref=$2)`, watchName, newRef).Scan(&occupied); err != nil {
				return err
			}
		}
		if occupied {
			return fmt.Errorf("watched destination %q/%q is owned by push", watchName, newRef)
		}
		old, err := watchSourceTx(ctx, tx, watchName, oldRef, s.postgresSchema != "")
		retry := errors.Is(err, ErrNotFound)
		if err != nil && !retry {
			return err
		}
		if !retry && old.nodeID != expectedNodeID {
			return fmt.Errorf("watched source %q/%q has another node", watchName, oldRef)
		}
		destination, err := watchSourceTx(ctx, tx, watchName, newRef, s.postgresSchema != "")
		switch {
		case err == nil && (!retry || destination.nodeID != expectedNodeID):
			return fmt.Errorf("watched destination %q/%q is occupied", watchName, newRef)
		case err != nil && !errors.Is(err, ErrNotFound):
			return err
		case retry && errors.Is(err, ErrNotFound):
			return fmt.Errorf("watched source %q/%q: %w", watchName, oldRef, ErrNotFound)
		}
		node, err = nodeByIDTx(ctx, tx, expectedNodeID)
		if err != nil {
			return err
		}
		if node.TrashedAt != nil {
			return fmt.Errorf("watched node %d is trashed", expectedNodeID)
		}
		if node.IsDir() {
			return fmt.Errorf("watched node %d: %w", node.ID, ErrNotFile)
		}
		if retry {
			_, err := tx.ExecContext(ctx, `DELETE FROM watch_source_absences WHERE watch_name=$1 AND source_ref=$2`, storedString(s.postgresSchema != "", watchName), storedString(s.postgresSchema != "", newRef))
			return err
		}
		result, err := tx.ExecContext(ctx, `UPDATE watch_sources SET source_ref=$1 WHERE watch_name=$2 AND source_ref=$3 AND node_id=$4`, storedString(s.postgresSchema != "", newRef), storedString(s.postgresSchema != "", watchName), storedString(s.postgresSchema != "", oldRef), expectedNodeID)
		if err != nil {
			return fmt.Errorf("rebinding watched source: %w", err)
		}
		count, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if count != 1 {
			return fmt.Errorf("rebinding watched source: %w", ErrNotFound)
		}
		_, err = tx.ExecContext(ctx, `DELETE FROM watch_source_absences WHERE watch_name=$1 AND source_ref=$2`, storedString(s.postgresSchema != "", watchName), storedString(s.postgresSchema != "", newRef))
		return err
	})
	if err != nil {
		return Node{}, err
	}
	return node, nil
}

// WatchSourceAcceptance is one snapshot of a watch cursor and retained bytes.
// Version identifies matching bytes, not necessarily the write that advanced the cursor:
// SyncWatchedContent can reconcile a cursor with an already-current version.
type WatchSourceAcceptance struct {
	Recorded       bool
	AcceptedSHA256 string
	AbsentSince    string
	NodeID         int64
	Trashed        bool
	VersionID      string
	VersionSHA256  string
	VersionSize    int64
	IsCurrent      bool
	Lexical        string
}

// WatchedSourceAcceptance reads the cursor and a matching same-node version together.
func (s *Store) WatchedSourceAcceptance(ctx context.Context, watchName, sourceRef, sha256 string) (WatchSourceAcceptance, error) {
	var result WatchSourceAcceptance
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return result, err
	}
	defer func() { _ = tx.Rollback() }()
	postgres := s.postgresSchema != ""
	cursor, err := watchSourceTx(ctx, tx, watchName, sourceRef, postgres)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return result, err
	}
	if err == nil {
		result.Recorded = true
		result.AcceptedSHA256 = cursor.blobHash
		node, err := nodeByIDTx(ctx, tx, cursor.nodeID)
		if err != nil {
			return result, err
		}
		result.NodeID, result.Trashed = node.ID, node.TrashedAt != nil
		if cursor.blobHash == sha256 {
			version, versionErr := scanContentVersion(tx.QueryRowContext(ctx, `SELECT `+contentVersionCols+`
				FROM content_versions WHERE node_id=$1 AND blob_hash=$2 AND size=$3
				ORDER BY CASE WHEN version_id=$4 THEN 0 ELSE 1 END, node_revision DESC LIMIT 1`,
				cursor.nodeID, sha256, cursor.size, node.CurrentVersionID))
			if versionErr != nil && !errors.Is(versionErr, ErrNotFound) {
				return result, versionErr
			}
			if versionErr == nil {
				result.VersionID, result.VersionSHA256, result.VersionSize = version.ID, version.BlobHash, version.Size
				result.IsCurrent = node.CurrentVersionID == version.ID
			}
		}
	}
	if result.VersionID != "" {
		result.Lexical = "not_current"
		if result.IsCurrent && !result.Trashed {
			generation, err := collectionGenerationTx(ctx, tx)
			if err != nil {
				return result, err
			}
			state, err := s.versionCoverageStateTx(ctx, tx, generation, result.VersionID, result.VersionSHA256)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return result, err
			}
			result.Lexical = "not_indexed"
			switch state {
			case processingCoverageComplete:
				result.Lexical = "ready"
			case "partial":
				result.Lexical = "partial"
			default:
				var pending bool
				d := metadataJSONDialect{postgres}
				err = tx.QueryRowContext(ctx, `SELECT
				 (EXISTS(SELECT 1 FROM text_extraction_queue WHERE blob_hash=$1)
				  AND EXISTS(SELECT 1 FROM text_searchable_versions WHERE version_id=$2))
				 OR EXISTS(SELECT 1 FROM rendition_job_waiters w JOIN rendition_jobs j ON j.job_id=w.job_id
				  WHERE w.content_version_id=$2 AND `+d.originalFileWaiter()+`
				  AND w.state='waiting' AND j.state IN ('queued','running','retry_wait'))`, result.VersionSHA256, result.VersionID).Scan(&pending)
				if err != nil {
					return result, fmt.Errorf("reading watched lexical evidence: %w", err)
				}
				if pending {
					result.Lexical = "pending"
				}
			}
		}
	}
	err = tx.QueryRowContext(ctx, `SELECT absent_since FROM watch_source_absences WHERE watch_name=$1 AND source_ref=$2`, storedString(postgres, watchName), storedString(postgres, sourceRef)).Scan(&result.AbsentSince)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return result, err
	}
	if err := tx.Commit(); err != nil {
		return result, err
	}
	return result, nil
}
