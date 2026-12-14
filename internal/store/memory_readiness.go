package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// MemoryReadiness reports lexical coverage separately from the saved receipt.
// Use the accepted UUID even if another revision contains identical bytes.
func (s *Store) MemoryReadiness(ctx context.Context, o MemoryObservation) (bool, string, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return false, "", err
	}
	defer func() { _ = tx.Rollback() }()
	receipt, err := s.memoryReceiptTx(ctx, tx, o)
	if err != nil {
		return false, "", err
	}
	node, err := nodeByIDTx(ctx, tx, receipt.NodeID)
	if err != nil {
		return false, "", err
	}
	if node.TrashedAt != nil {
		return false, "", ErrMemoryUnavailable
	}
	current := node.CurrentVersionID == receipt.ContentVersionID
	lexical := "not_current"
	if current {
		lexical, err = s.memoryLexicalStateTx(ctx, tx, receipt)
		if err != nil {
			return false, "", err
		}
	}
	if err := tx.Commit(); err != nil {
		return false, "", err
	}
	return current, lexical, nil
}

func (s *Store) memoryLexicalStateTx(ctx context.Context, tx metadataQuerier, o MemoryObservation) (string, error) {
	generation, err := collectionGenerationTx(ctx, tx)
	if err != nil {
		return "", err
	}
	state, err := s.versionCoverageStateTx(ctx, tx, generation, o.ContentVersionID, o.SHA256)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	switch state {
	case processingCoverageComplete:
		return "ready", nil
	case "partial":
		return "partial", nil
	}
	var pending bool
	d := metadataJSONDialect{s.postgresSchema != ""}
	err = tx.QueryRowContext(ctx, `SELECT
  (EXISTS(SELECT 1 FROM text_extraction_queue WHERE blob_hash=$1)
   AND EXISTS(SELECT 1 FROM text_searchable_versions WHERE version_id=$2))
  OR EXISTS(SELECT 1 FROM rendition_job_waiters w JOIN rendition_jobs j ON j.job_id=w.job_id
   WHERE w.content_version_id=$2 AND `+d.originalFileWaiter()+`
   AND w.state='waiting' AND j.state IN ('queued','running','retry_wait'))`, o.SHA256, o.ContentVersionID).Scan(&pending)
	if err != nil {
		return "", fmt.Errorf("reading watched lexical evidence: %w", err)
	}
	if pending {
		return "pending", nil
	}
	return "not_indexed", nil
}
