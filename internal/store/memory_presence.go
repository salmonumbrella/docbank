package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"time"
)

const memorySuperseded = "superseded"

var (
	ErrMemoryMissing = errors.New("memory source confirmed missing")
	ErrMemoryStale   = errors.New("memory source is no longer current")
	ErrMemoryUnknown = errors.New("memory scan health unknown")
)

// MemoryScope is assembled by the server from an active enrolled watcher.
// MoveProof carries the native witness and move time for a proven rename.
type MemoryScope struct {
	MemoryCollection

	Eligible  func(string) bool
	MoveProof *MemoryCapture
}

type memoryScanHealth struct {
	collection   MemoryCollection
	epoch        string
	completeAsOf time.Time
}

// SetMemoryHealth publishes a completed full scan or withdraws discovery.
// Point captures advance the epoch automatically without certifying a scan.
func (s *Store) SetMemoryHealth(c MemoryCollection, healthy bool) {
	if healthy {
		s.PublishMemoryScan(c, time.Now())
		return
	}
	s.memoryHealthMu.Lock()
	defer s.memoryHealthMu.Unlock()
	if s.memoryHealth[c.CollectionID].collection == c {
		delete(s.memoryHealth, c.CollectionID)
	}
}

// PublishMemoryScan dates a complete inventory at the start of traversal.
// Finishing late does not make the earliest directory observations fresher.
func (s *Store) PublishMemoryScan(c MemoryCollection, started time.Time) {
	s.memoryHealthMu.Lock()
	defer s.memoryHealthMu.Unlock()
	if started.IsZero() {
		if s.memoryHealth[c.CollectionID].collection == c {
			delete(s.memoryHealth, c.CollectionID)
		}
		return
	}
	if s.memoryHealth == nil {
		s.memoryHealth = make(map[string]memoryScanHealth)
	}
	s.memoryHealth[c.CollectionID] = memoryScanHealth{c, rand.Text(), started.UTC()}
}

func (s *Store) advanceMemoryEpoch(id, generation string) {
	s.memoryHealthMu.Lock()
	defer s.memoryHealthMu.Unlock()
	if h, ok := s.memoryHealth[id]; ok && h.collection.Generation == generation {
		h.epoch = rand.Text()
		s.memoryHealth[id] = h
	}
}

// MemoryEpoch checks scan authority without enumerating the collection again.
func (s *Store) MemoryEpoch(scope MemoryScope) (string, error) {
	epoch, _, err := s.memoryHealthSnapshot(scope)
	return epoch, err
}

func (s *Store) memoryHealthSnapshot(scope MemoryScope) (string, time.Time, error) {
	if scope.Eligible == nil || scope.VaultID != s.VaultID() || validateMemoryCollection(scope.MemoryCollection) != nil {
		return "", time.Time{}, ErrNotFound
	}
	s.memoryHealthMu.Lock()
	defer s.memoryHealthMu.Unlock()
	h, ok := s.memoryHealth[scope.CollectionID]
	if !ok || h.collection != scope.MemoryCollection {
		return "", time.Time{}, ErrMemoryUnknown
	}
	return h.epoch, h.completeAsOf, nil
}

func (s *Store) checkMemoryScope(ctx context.Context, q metadataQuerier, scope MemoryScope) error {
	if scope.Eligible == nil || scope.VaultID != s.VaultID() || validateMemoryCollection(scope.MemoryCollection) != nil {
		return ErrMemoryBinding
	}
	return s.checkMemoryGenerationTx(ctx, q, scope.WatchName, scope.CollectionID, scope.Generation)
}

// MemoryBindings is a runner inventory, including pruned and divergent rows.
// It cannot establish current presence or authorize a content read.
func (s *Store) MemoryBindings(ctx context.Context, scope MemoryScope) ([]MemoryObservation, error) {
	var bindings []MemoryObservation
	err := s.withReadTx(ctx, func(tx *sql.Tx) error {
		if err := s.checkMemoryScope(ctx, tx, scope); err != nil {
			return err
		}
		var err error
		bindings, err = s.memoryRows(ctx, tx, scope, "", false)
		return err
	})
	return bindings, err
}

func (s *Store) memoryCurrentRows(ctx context.Context, q metadataQuerier, scope MemoryScope) ([]MemoryObservation, error) {
	if err := s.checkMemoryReadScope(ctx, q, scope); err != nil {
		return nil, err
	}
	return s.memoryRows(ctx, q, scope, "", true)
}

func (s *Store) checkMemoryReadScope(ctx context.Context, q metadataQuerier, scope MemoryScope) error {
	err := s.checkMemoryScope(ctx, q, scope)
	if errors.Is(err, ErrMemoryBinding) || errors.Is(err, ErrAuditMutationUnsupported) {
		return ErrNotFound
	}
	return err
}

// All current readers use the same exact accepted version and history predicate.
// Single-lineage reads also distinguish pruned authority from a divergent head.
func (s *Store) memoryRows(ctx context.Context, q metadataQuerier, scope MemoryScope, lineage string, current bool) ([]MemoryObservation, error) {
	query := `SELECT m.source_ref,m.lineage_id,m.content_version_id,m.observed_at,w.node_id,w.blob_hash,w.size,
 v.version_id IS NOT NULL AND h.node_id IS NOT NULL,
 n.kind='file' AND n.trashed_at IS NULL AND n.current_version_id=m.content_version_id
 AND a.source_ref IS NULL AND m.identity_digest<>''
 AND NOT EXISTS (SELECT 1 FROM memory_retirements r WHERE r.collection_id=m.collection_id AND r.lineage_id=m.lineage_id)
 FROM memory_collections c
 JOIN memory_sources m ON m.collection_id=c.collection_id AND m.watch_name=c.watch_name
 JOIN watch_sources w ON w.watch_name=m.watch_name AND w.source_ref=m.source_ref
 JOIN nodes n ON n.id=w.node_id
 LEFT JOIN watch_source_absences a ON a.watch_name=w.watch_name AND a.source_ref=w.source_ref
 LEFT JOIN content_versions v ON v.version_id=m.content_version_id AND v.node_id=w.node_id AND v.blob_hash=w.blob_hash AND v.size=w.size
 LEFT JOIN memory_history h ON h.collection_id=m.collection_id AND h.lineage_id=m.lineage_id
 AND h.path=m.source_ref AND h.content_version_id=m.content_version_id AND h.vault_id=c.vault_id
 AND h.node_id=w.node_id AND h.sha256=w.blob_hash AND h.size=w.size
 WHERE c.collection_id=$1 AND c.vault_id=$2 AND c.generation=$3`
	args := []any{scope.CollectionID, scope.VaultID, scope.Generation}
	if lineage != "" {
		query += " AND m.lineage_id=$4"
		args = append(args, lineage)
	}
	rows, err := q.QueryContext(ctx, query+" ORDER BY m.source_ref", args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var result []MemoryObservation
	for rows.Next() {
		o := MemoryObservation{CollectionID: scope.CollectionID, VaultID: scope.VaultID}
		var stamp string
		var retained, live bool
		if err := rows.Scan(&o.Path, &o.LineageID, &o.ContentVersionID, &stamp, &o.NodeID, &o.SHA256, &o.Size, &retained, &live); err != nil {
			return nil, err
		}
		if !scope.Eligible(o.Path) {
			continue
		}
		o.ObservedAt, err = memoryMetadataTime(stamp)
		if err != nil || validateMemoryObservation(o) != nil {
			return nil, ErrMemoryUnavailable
		}
		if current && (!retained || !live) {
			if lineage == "" {
				continue
			}
			if !retained {
				return nil, ErrMemoryUnavailable
			}
			return nil, ErrMemoryStale
		}
		result = append(result, o)
	}
	return result, rows.Err()
}

// ResolveMemoryCurrent never follows a supersession to a new identity.
func (s *Store) ResolveMemoryCurrent(ctx context.Context, scope MemoryScope, lineageID string) (MemoryObservation, error) {
	return s.resolveMemory(ctx, scope, lineageID, false)
}

// MemoryContinuation returns only a separately selectable same-path candidate.
// Disappearance, a policy boundary or an intervening move breaks the chain.
func (s *Store) MemoryContinuation(ctx context.Context, scope MemoryScope, lineageID string) (MemoryObservation, error) {
	return s.resolveMemory(ctx, scope, lineageID, true)
}

func (s *Store) resolveMemory(ctx context.Context, scope MemoryScope, lineage string, continuation bool) (MemoryObservation, error) {
	if validateUUIDv4(lineage) != nil {
		return MemoryObservation{}, ErrNotFound
	}
	epoch, _, err := s.memoryHealthSnapshot(scope)
	if err != nil {
		return MemoryObservation{}, err
	}
	var result MemoryObservation
	err = s.withReadTx(ctx, func(tx *sql.Tx) error {
		if err := s.checkMemoryReadScope(ctx, tx, scope); err != nil {
			return err
		}
		var path string
		var node int64
		visited := map[string]bool{}
		for {
			if visited[lineage] {
				return ErrNotFound
			}
			visited[lineage] = true
			var reason, ref, next, generation string
			var id int64
			err := tx.QueryRowContext(ctx, `SELECT reason,source_ref,node_id,next_lineage_id,generation
    FROM memory_retirements WHERE collection_id=$1 AND lineage_id=$2`, scope.CollectionID, lineage).Scan(&reason, &ref, &id, &next, &generation)
			if errors.Is(err, sql.ErrNoRows) {
				break
			}
			if err != nil {
				return err
			}
			if !scope.Eligible(ref) {
				return ErrNotFound
			}
			if !continuation {
				if reason == "missing" {
					return ErrMemoryMissing
				}
				return ErrMemoryStale
			}
			if len(visited) > 256 || reason != memorySuperseded || generation != scope.Generation || validateUUIDv4(next) != nil ||
				(path != "" && (ref != path || id != node)) {
				return ErrNotFound
			}
			path, node, lineage = ref, id, next
		}
		if continuation && path == "" {
			return ErrNotFound
		}
		rows, err := s.memoryRows(ctx, tx, scope, lineage, true)
		if err != nil {
			return err
		}
		if len(rows) != 1 || continuation && (rows[0].NodeID != node || rows[0].Path != path) {
			return ErrNotFound
		}
		result = rows[0]
		return nil
	})
	if end, _, healthErr := s.memoryHealthSnapshot(scope); healthErr != nil {
		return MemoryObservation{}, healthErr
	} else if end != epoch {
		return MemoryObservation{}, ErrMemoryStale
	}
	if err != nil {
		return MemoryObservation{}, err
	}
	return result, nil
}

// ReconcileMemoryPresence consumes only the runner's confirmed candidates.
// Recheck the entire observation in the writer transaction, even for pruned
// versions. A stale candidate rolls back the whole scan.
func (s *Store) ReconcileMemoryPresence(ctx context.Context, scope MemoryScope, scan WatchPresenceScan, expected []MemoryObservation, at time.Time) error {
	evidence := newWatchPresenceEvidence(scan)
	var confirmed bool
	err := s.withStorageTx(ctx, func(tx *sql.Tx) error {
		if err := s.checkMemoryScope(ctx, tx, scope); err != nil {
			return err
		}
		for _, prior := range expected {
			if prior.VaultID != scope.VaultID || prior.CollectionID != scope.CollectionID || validateMemoryObservation(prior) != nil || !scope.Eligible(prior.Path) {
				return ErrMemoryBinding
			}
			if _, gone := evidence.state(prior.Path); !gone {
				// The runner and the inventory disagree. Do not certify this scan.
				return ErrMemoryStale
			}
			confirmed = true
			if err := s.retireMissingTx(ctx, tx, scope, prior, at); err != nil {
				return err
			}
		}
		return nil
	})
	// Even rejected stale evidence means readers must restart pagination.
	if confirmed && (err == nil || errors.Is(err, ErrMemoryStale)) {
		s.advanceMemoryEpoch(scope.CollectionID, scope.Generation)
	}
	return err
}

func (s *Store) retireMissingTx(ctx context.Context, tx *sql.Tx, scope MemoryScope, prior MemoryObservation, at time.Time) error {
	rows, err := s.memoryRows(ctx, tx, scope, prior.LineageID, false)
	if err != nil {
		return err
	}
	pg := s.postgresSchema != ""
	ref := storedString(pg, prior.Path)
	watch := storedString(pg, scope.WatchName)
	if len(rows) == 0 {
		var replay bool
		err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM memory_retirements
   WHERE collection_id=$1 AND lineage_id=$2 AND watch_name=$3 AND source_ref=$4 AND node_id=$5
   AND content_version_id=$6 AND observed_at=$7 AND sha256=$8 AND size=$9 AND generation=$10 AND reason='missing'
   AND NOT EXISTS(SELECT 1 FROM watch_sources WHERE watch_name=$3 AND source_ref=$4))`,
			prior.CollectionID, prior.LineageID, watch, ref, prior.NodeID, prior.ContentVersionID, prior.ObservedAt.UTC().Format(timestampLayout), prior.SHA256, prior.Size, scope.Generation).Scan(&replay)
		if err != nil {
			return err
		}
		if !replay {
			return ErrMemoryStale
		}
		return nil
	}
	if len(rows) != 1 || !rows[0].Equal(prior) {
		return ErrMemoryStale
	}
	if err := s.recordMemoryRetirementTx(ctx, tx, scope.WatchName, scope.Generation, prior, "missing", "", at); err != nil {
		return err
	}
	return s.deleteRetiredCursorTx(ctx, tx, scope.WatchName, prior.Path, prior.NodeID)
}

func (s *Store) deleteRetiredCursorTx(ctx context.Context, tx *sql.Tx, watch, ref string, nodeID int64) error {
	pg := s.postgresSchema != ""
	result, err := tx.ExecContext(ctx, `DELETE FROM watch_sources WHERE watch_name=$1 AND source_ref=$2 AND node_id=$3`, storedString(pg, watch), storedString(pg, ref), nodeID)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return ErrMemoryStale
	}
	return nil
}

func (s *Store) recordMemoryRetirementTx(ctx context.Context, tx *sql.Tx, watch, generation string, prior MemoryObservation, reason, next string, at time.Time) error {
	r := metadataMemoryRetirement{
		CollectionID: prior.CollectionID, LineageID: prior.LineageID, WatchName: watch, Generation: generation,
		SourceRef: prior.Path, NodeID: prior.NodeID, ContentVersionID: prior.ContentVersionID, SHA256: prior.SHA256, Size: prior.Size,
		ObservedAt: prior.ObservedAt.UTC().Format(timestampLayout), Reason: reason, NextLineageID: next, RetiredAt: at.UTC().Format(timestampLayout),
	}
	return s.insertMemoryRetirementTx(ctx, tx, r)
}

func (s *Store) insertMemoryRetirementTx(ctx context.Context, tx *sql.Tx, r metadataMemoryRetirement) error {
	if err := validateMemoryRetirement(r); err != nil {
		return err
	}
	return insertMetadataRecord(ctx, tx, "memory_retirements", r, s.postgresSchema != "")
}
