package store

import (
	"context"
	"fmt"
)

type metadataMemoryHold struct {
	Type             string  `json:"type"`
	ID               string  `json:"hold_id" db:"hold_id"`
	VaultID          string  `json:"vault_id" db:"vault_id"`
	CollectionID     string  `json:"collection_id" db:"collection_id"`
	Owner            string  `json:"owner" db:"owner"`
	Key              string  `json:"idempotency_key" db:"idempotency_key"`
	Reason           string  `json:"reason" db:"reason"`
	LineageID        string  `json:"lineage_id" db:"lineage_id"`
	Path             string  `json:"path" db:"path,bytes"`
	NodeID           int64   `json:"node_id" db:"node_id"`
	ContentVersionID string  `json:"content_version_id" db:"content_version_id"`
	SHA256           string  `json:"sha256" db:"sha256"`
	Size             int64   `json:"size" db:"size"`
	ObservedAt       string  `json:"observed_at" db:"observed_at"`
	CreatedAt        string  `json:"created_at" db:"created_at"`
	ReleasedAt       *string `json:"released_at" db:"released_at"`
	ActiveVersionID  *string `json:"active_version_id" db:"active_version_id"`
}

var memoryHoldMetadata = newMetadataTable(metadataTable[metadataMemoryHold]{
	record: metadataMemoryHold{Type: "memory_version_hold"},
	table:  "memory_version_holds", suffix: "ORDER BY hold_id",
	validate: validateMemoryHoldMetadata,
})

func validateMemoryHoldMetadata(row metadataMemoryHold) error {
	observed, err := memoryMetadataTime(row.ObservedAt)
	if err != nil {
		return fmt.Errorf("%w: invalid observed_at", ErrInvalidMemoryHold)
	}
	return validateMemoryHold(MemoryHold{
		ID: row.ID, Owner: row.Owner, Key: row.Key, Reason: row.Reason,
		CreatedAt: row.CreatedAt, ReleasedAt: row.ReleasedAt,
		Observation: MemoryObservation{
			CollectionID: row.CollectionID, LineageID: row.LineageID, VaultID: row.VaultID,
			Path: row.Path, NodeID: row.NodeID, ContentVersionID: row.ContentVersionID,
			SHA256: row.SHA256, Size: row.Size, ObservedAt: observed,
		},
	}, row.ActiveVersionID)
}

func validateMemoryHoldReferences(ctx context.Context, q metadataQuerier, vaultID string) error {
	if err := memoryHoldMetadata.validateRows(ctx, q); err != nil {
		return err
	}
	// A release keeps its original request even after pruning removes both
	// the version and its receipt. No live watch or current head is needed.
	var invalid bool
	err := q.QueryRowContext(ctx, `SELECT EXISTS (
		SELECT 1 FROM memory_version_holds h
		WHERE h.vault_id <> $1 OR (h.active_version_id IS NOT NULL AND NOT EXISTS (
			SELECT 1 FROM memory_receipts r
			JOIN content_versions v ON v.version_id = r.content_version_id
			WHERE r.collection_id = h.collection_id AND r.lineage_id = h.lineage_id
			  AND r.path = h.path AND r.content_version_id = h.content_version_id
			  AND r.observed_at = h.observed_at AND r.vault_id = h.vault_id
			  AND r.node_id = h.node_id AND r.sha256 = h.sha256 AND r.size = h.size
			  AND v.version_id = h.active_version_id AND v.node_id = h.node_id
			  AND v.blob_hash = h.sha256 AND v.size = h.size
		))
	)`, vaultID).Scan(&invalid)
	if err != nil {
		return fmt.Errorf("checking memory hold references: %w", err)
	}
	if invalid {
		return fmt.Errorf("%w: vault, receipt or version mismatch", ErrInvalidMemoryHold)
	}
	return nil
}
