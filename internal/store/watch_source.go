package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"go.kenn.io/docbank/internal/canonical"
)

// RebindWatchedSource changes the operational cursor without changing archived content or placement.
func (s *Store) RebindWatchedSource(ctx context.Context, watchName, oldRef, newRef string, expectedNodeID int64) (Node, error) {
	return s.rebindWatchedSource(ctx, watchName, oldRef, newRef, expectedNodeID, nil)
}

// RebindMemorySource carries an accepted cursor across a proven native rename.
// The move time belongs to path history only. A move cannot issue a checkpoint.
func (s *Store) RebindMemorySource(ctx context.Context, scope MemoryScope, prior MemoryObservation, newRef string) (Node, error) {
	if scope.Eligible == nil || scope.VaultID != s.VaultID() || validateMemoryCollection(scope.MemoryCollection) != nil ||
		prior.CollectionID != scope.CollectionID || prior.VaultID != scope.VaultID || validateMemoryObservation(prior) != nil ||
		validateMemoryPath(newRef) != nil || !scope.Eligible(prior.Path) || !scope.Eligible(newRef) {
		return Node{}, ErrMemoryBinding
	}
	proof := scope.MoveProof
	if proof == nil || proof.Generation != scope.Generation || proof.CollectionID != scope.CollectionID ||
		proof.Discontinuous || proof.ObservedAt.IsZero() || !canonical.IsSHA256Hex(proof.IdentityDigest) {
		return Node{}, ErrMemoryBinding
	}
	node, err := s.rebindWatchedSource(ctx, scope.WatchName, prior.Path, newRef, prior.NodeID, &memoryMove{*proof, prior})
	if err == nil {
		s.advanceMemoryEpoch(scope.CollectionID, scope.Generation)
	}
	return node, err
}

type memoryMove struct {
	MemoryCapture

	prior MemoryObservation
}

func (s *Store) rebindWatchedSource(ctx context.Context, watchName, oldRef, newRef string,
	expectedNodeID int64, memory *memoryMove) (Node, error) {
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
		var id, generation string
		if memory != nil {
			id, generation = memory.CollectionID, memory.Generation
		}
		if err := s.checkMemoryGenerationTx(ctx, tx, watchName, id, generation); err != nil {
			return err
		}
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
			if memory != nil {
				return ErrMemoryStale
			}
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
			if memory != nil {
				return ErrMemoryTrashed
			}
			return fmt.Errorf("watched node %d is trashed", expectedNodeID)
		}
		if node.IsDir() {
			return fmt.Errorf("watched node %d: %w", node.ID, ErrNotFile)
		}
		var prior MemoryObservation
		if memory != nil {
			var witness memoryFileWitness
			ref, cursor := oldRef, old
			if retry {
				ref, cursor = newRef, destination
			}
			prior, witness, err = s.memoryCaptureCursorTx(ctx, tx, watchName, ref, memory.CollectionID, cursor)
			if err != nil {
				return err
			}
			expected := memory.prior
			expected.Path = ref
			if !prior.Equal(expected) {
				return ErrMemoryStale
			}
			if witness.digest != memory.IdentityDigest {
				return ErrMemoryBinding
			}
			if retry {
				// Check the old spelling too. The cursor retains its byte time,
				// while path history may record a later move or an earlier read.
				var known bool
				err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM memory_history
     WHERE collection_id=$1 AND lineage_id=$2 AND path=$3 AND content_version_id=$4
     AND node_id=$5 AND vault_id=$6 AND sha256=$7 AND size=$8)`,
					prior.CollectionID, prior.LineageID, storedString(s.postgresSchema != "", oldRef), prior.ContentVersionID,
					prior.NodeID, prior.VaultID, prior.SHA256, prior.Size).Scan(&known)
				if err != nil {
					return err
				}
				if !known {
					return ErrMemoryStale
				}
				return nil
			}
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
		if memory != nil {
			// The FK cascades the cursor key and retains its observation time.
			prior.Path, prior.ObservedAt = newRef, memory.ObservedAt.UTC()
			// The previous capture cannot be replayed at a different path.
			if _, err := tx.ExecContext(ctx, `UPDATE memory_sources SET gap_generation='' WHERE collection_id=$1 AND lineage_id=$2`, prior.CollectionID, prior.LineageID); err != nil {
				return err
			}
			// Moving away breaks even an eventual return to the old path.
			if _, err := tx.ExecContext(ctx, `UPDATE memory_retirements SET next_lineage_id='' WHERE node_id=$1 AND next_lineage_id=$2`, prior.NodeID, prior.LineageID); err != nil {
				return err
			}
			if err := validateMemoryObservation(prior); err != nil {
				return err
			}
			return s.recordMemoryEvidenceTx(ctx, tx, prior, false)
		}
		_, err = tx.ExecContext(ctx, `DELETE FROM watch_source_absences WHERE watch_name=$1 AND source_ref=$2`, storedString(s.postgresSchema != "", watchName), storedString(s.postgresSchema != "", newRef))
		return err
	})
	if err != nil {
		return Node{}, err
	}
	return node, nil
}
