package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"go.kenn.io/docbank/internal/canonical"
)

var (
	ErrMemoryRetired  = errors.New("memory source was confirmed absent")
	ErrMemoryDiverged = errors.New("memory source and archive head changed independently")
	ErrMemoryTrashed  = errors.New("watched document is in trash")
)

// MemoryCapture is the daemon's evidence from one confined file observation.
// Generation identifies the verified local policy. IdentityDigest binds the native file.
type MemoryCapture struct {
	CollectionID, Generation, IdentityDigest string
	ObservedAt                               time.Time
	Checkpoint                               bool
	// Discontinuous breaks lineage without a same-path candidate after a gap.
	Discontinuous bool
}

// memoryCaptureWrite carries the result out of the existing ingest transaction.
// Only the caller that observes a successful commit can publish it.
type memoryCaptureWrite struct {
	MemoryCapture

	observation MemoryObservation
}

// IngestMemoryFileExactTagged publishes the initial version and its Memory
// observation in the same transaction as the watch cursor and tag assignment.
func (s *Store) IngestMemoryFileExactTagged(ctx context.Context, run IngestRun, parentID int64,
	name, blobHash string, size int64, mimeType, originalPath, originalMtime string,
	tags []string, capture MemoryCapture, physical ...BlobPhysical) (Node, MemoryObservation, error) {
	if !run.operationalWatch || validateMemoryPath(originalPath) != nil {
		return Node{}, MemoryObservation{}, ErrMemoryBinding
	}
	write := memoryCaptureWrite{MemoryCapture: capture}
	receipt, _, _, err := s.ingestFile(ctx, run, parentID, name, blobHash, size, mimeType, originalPath, originalMtime,
		ingestFileOptions{exact: true, tags: tags, memory: &write}, physical...)
	if err != nil {
		return Node{}, MemoryObservation{}, err
	}
	s.advanceMemoryEpoch(capture.CollectionID, capture.Generation)
	return receipt.Node, write.observation, nil
}

// SyncMemoryContent returns the accepted source UUID, which can differ from
// the head after an independent edit. Only a new version reports changed.
func (s *Store) SyncMemoryContent(ctx context.Context, watchName, sourceRef, blobHash string,
	size int64, mimeType string, capture MemoryCapture, physical ...BlobPhysical) (Node, ContentVersion, bool, MemoryObservation, error) {
	if err := validateMemoryPath(sourceRef); err != nil {
		return Node{}, ContentVersion{}, false, MemoryObservation{}, err
	}
	write := memoryCaptureWrite{MemoryCapture: capture}
	n, v, changed, err := s.syncWatchedContent(ctx, watchName, sourceRef, blobHash, size, mimeType, &write, physical...)
	if err != nil {
		return Node{}, ContentVersion{}, false, MemoryObservation{}, err
	}
	s.advanceMemoryEpoch(capture.CollectionID, capture.Generation)
	return n, v, changed, write.observation, nil
}

// Check the active enrollment under the same writer lock as publication.
// A restored binding reserves its name but cannot authorize local writes.
func (s *Store) checkMemoryCaptureTx(ctx context.Context, tx *sql.Tx, watch string, write *memoryCaptureWrite) error {
	if write == nil {
		return s.checkMemoryGenerationTx(ctx, tx, watch, "", "")
	}
	if !canonical.IsSHA256Hex(write.IdentityDigest) || write.ObservedAt.IsZero() || write.CollectionID == "" {
		return ErrMemoryBinding
	}
	return s.checkMemoryGenerationTx(ctx, tx, watch, write.CollectionID, write.Generation)
}

func (s *Store) checkMemoryGenerationTx(ctx context.Context, tx metadataQuerier, watch, collectionID, expected string) error {
	var id, vault, generation, witness string
	err := tx.QueryRowContext(ctx, `SELECT collection_id,vault_id,generation,root_witness
		FROM memory_collections WHERE watch_name=$1`, storedString(s.postgresSchema != "", watch)).
		Scan(&id, &vault, &generation, &witness)
	if errors.Is(err, sql.ErrNoRows) {
		if collectionID != "" || expected != "" {
			return ErrMemoryBinding
		}
		return nil
	}
	if err != nil {
		return fmt.Errorf("reading Memory watch binding: %w", err)
	}
	if vault != s.VaultID() || id != collectionID || validateUUIDv4(id) != nil ||
		generation != expected || !canonical.IsSHA256Hex(generation) || !canonical.IsSHA256Hex(witness) {
		return ErrMemoryBinding
	}
	return requireLogicalMutationSupported(ctx, tx)
}

type memoryFileWitness struct {
	digest        string
	gapGeneration string
}

// memoryCaptureCursorTx verifies the previously accepted version itself.
// Missing authority is terminal for this binding, even if the head happens
// to contain identical bytes. Only an absent watch cursor permits first ingest.
func (s *Store) memoryCaptureCursorTx(ctx context.Context, tx *sql.Tx, watch, ref, id string, cursor watchSourceState) (MemoryObservation, memoryFileWitness, error) {
	var o MemoryObservation
	var witness memoryFileWitness
	var observed string
	var retired, retained bool
	pg := s.postgresSchema != ""
	err := tx.QueryRowContext(ctx, `
		SELECT m.lineage_id, m.identity_digest, m.gap_generation, m.content_version_id, m.observed_at,
		       a.source_ref IS NOT NULL, h.content_version_id IS NOT NULL
		FROM memory_sources m
		LEFT JOIN watch_source_absences a ON a.watch_name=m.watch_name AND a.source_ref=m.source_ref
		LEFT JOIN content_versions v ON v.version_id=m.content_version_id
		LEFT JOIN memory_history h ON h.collection_id=m.collection_id AND h.lineage_id=m.lineage_id
			AND h.path=m.source_ref AND h.content_version_id=m.content_version_id
			AND h.node_id=v.node_id AND h.sha256=v.blob_hash AND h.size=v.size
			AND h.node_id=$1 AND h.sha256=$2 AND h.size=$3 AND h.vault_id=$4
		WHERE m.watch_name=$5 AND m.source_ref=$6 AND m.collection_id=$7`,
		cursor.nodeID, cursor.blobHash, cursor.size, s.VaultID(), storedString(pg, watch), storedString(pg, ref), id).
		Scan(&o.LineageID, &witness.digest, &witness.gapGeneration, &o.ContentVersionID, &observed, &retired, &retained)
	if errors.Is(err, sql.ErrNoRows) {
		return MemoryObservation{}, memoryFileWitness{}, ErrMemoryUnavailable
	}
	if err != nil {
		return MemoryObservation{}, memoryFileWitness{}, fmt.Errorf("checking prior Memory observation: %w", err)
	}
	if retired {
		return MemoryObservation{}, memoryFileWitness{}, ErrMemoryRetired
	}
	o.CollectionID, o.VaultID, o.Path = id, s.VaultID(), ref
	o.NodeID, o.SHA256, o.Size = cursor.nodeID, cursor.blobHash, cursor.size
	o.ObservedAt = parseStoredTime(observed)
	if !retained || observed != o.ObservedAt.UTC().Format(timestampLayout) || validateMemoryObservation(o) != nil {
		return MemoryObservation{}, memoryFileWitness{}, ErrMemoryUnavailable
	}
	return o, witness, nil
}

func (s *Store) recordMemoryCaptureTx(ctx context.Context, tx *sql.Tx, watch string,
	o MemoryObservation, write *memoryCaptureWrite) error {
	if o.LineageID == "" {
		id, err := newUUIDv4()
		if err != nil {
			return err
		}
		o.LineageID = id
	}
	o.VaultID, o.CollectionID, o.ObservedAt = s.VaultID(), write.CollectionID, write.ObservedAt.UTC()
	if err := validateMemoryObservation(o); err != nil {
		return err
	}
	pg := s.postgresSchema != ""
	stamp := o.ObservedAt.Format(timestampLayout)
	var gapGeneration string
	if write.Discontinuous {
		gapGeneration = write.Generation
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO memory_sources(watch_name,source_ref,collection_id,lineage_id,identity_digest,content_version_id,observed_at,gap_generation)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8)
 ON CONFLICT(watch_name,source_ref) DO UPDATE SET lineage_id=excluded.lineage_id,
 identity_digest=excluded.identity_digest,gap_generation=excluded.gap_generation,content_version_id=excluded.content_version_id,observed_at=excluded.observed_at`,
		storedString(pg, watch), storedString(pg, o.Path), o.CollectionID, o.LineageID, write.IdentityDigest, o.ContentVersionID, stamp, gapGeneration)
	if err != nil {
		return fmt.Errorf("recording Memory cursor: %w", err)
	}
	if err := s.recordMemoryEvidenceTx(ctx, tx, o, write.Checkpoint); err != nil {
		return err
	}
	write.observation = o
	return nil
}

// A proven move adds a historical path without refreshing the byte observation.
func (s *Store) recordMemoryEvidenceTx(ctx context.Context, tx *sql.Tx, o MemoryObservation, checkpoint bool) error {
	const fields = `(collection_id,lineage_id,vault_id,path,node_id,content_version_id,sha256,size,observed_at)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9) ON CONFLICT DO NOTHING`
	args := []any{o.CollectionID, o.LineageID, o.VaultID, storedString(s.postgresSchema != "", o.Path), o.NodeID, o.ContentVersionID, o.SHA256, o.Size, o.ObservedAt.Format(timestampLayout)}
	if _, err := tx.ExecContext(ctx, "INSERT INTO memory_history"+fields, args...); err != nil {
		return fmt.Errorf("recording Memory history: %w", err)
	}
	if checkpoint {
		result, err := tx.ExecContext(ctx, "INSERT INTO memory_receipts"+fields, args...)
		if err != nil {
			return fmt.Errorf("recording Memory checkpoint: %w", err)
		}
		inserted, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if inserted == 0 {
			if _, err := s.memoryReceiptTx(ctx, tx, o); err != nil {
				return err
			}
		}
	}
	return nil
}

// memoryReceiptTx resolves only an exact, explicit checkpoint. Its original
// path and lineage remain authoritative after the live cursor advances.
func (s *Store) memoryReceiptTx(ctx context.Context, tx *sql.Tx, want MemoryObservation) (MemoryObservation, error) {
	if want.VaultID != s.VaultID() || validateMemoryObservation(want) != nil {
		return MemoryObservation{}, ErrMemoryUnavailable
	}
	var got MemoryObservation
	var observed string
	err := tx.QueryRowContext(ctx, `SELECT collection_id,lineage_id,vault_id,path,node_id,content_version_id,sha256,size,observed_at
 FROM memory_receipts WHERE collection_id=$1 AND lineage_id=$2 AND path=$3 AND content_version_id=$4 AND observed_at=$5`,
		want.CollectionID, want.LineageID, storedString(s.postgresSchema != "", want.Path), want.ContentVersionID, want.ObservedAt.UTC().Format(timestampLayout)).
		Scan(&got.CollectionID, &got.LineageID, &got.VaultID, &got.Path, &got.NodeID, &got.ContentVersionID, &got.SHA256, &got.Size, &observed)
	if errors.Is(err, sql.ErrNoRows) {
		return MemoryObservation{}, ErrMemoryUnavailable
	}
	if err != nil {
		return MemoryObservation{}, fmt.Errorf("reading Memory checkpoint: %w", err)
	}
	got.ObservedAt, err = time.Parse(timestampLayout, observed)
	if err != nil || got.VaultID != want.VaultID || got.NodeID != want.NodeID || got.SHA256 != want.SHA256 || got.Size != want.Size {
		return MemoryObservation{}, ErrMemoryUnavailable
	}
	return got, nil
}
