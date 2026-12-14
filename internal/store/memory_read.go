package store

import (
	"context"
	"database/sql"
	"encoding/json/v2"
	"errors"
	"slices"
	"time"
)

// Neither a watch cursor nor a hold proves that this exact version was
// accepted under this path. History survives retirement but not pruning.
const memoryArchiveRows = `
 FROM memory_history h
 JOIN memory_collections c ON c.collection_id=h.collection_id AND c.vault_id=h.vault_id
 JOIN content_versions v ON v.version_id=h.content_version_id
    AND v.node_id=h.node_id AND v.blob_hash=h.sha256 AND v.size=h.size
 JOIN nodes n ON n.id=h.node_id AND n.kind='file' AND n.trashed_at IS NULL`

const memoryArchiveColumns = `h.collection_id,h.lineage_id,h.vault_id,h.path,
 h.node_id,h.content_version_id,h.sha256,h.size,h.observed_at`

const memoryCheckpointMatch = `EXISTS (
 SELECT 1 FROM memory_receipts r
 WHERE r.collection_id=h.collection_id AND r.lineage_id=h.lineage_id
 AND r.vault_id=h.vault_id AND r.path=h.path AND r.node_id=h.node_id
 AND r.content_version_id=h.content_version_id AND r.sha256=h.sha256
 AND r.size=h.size AND r.observed_at=$1)`

func validMemoryArchiveScope(s *Store, scope MemoryScope) bool {
	return scope.Eligible != nil && scope.VaultID == s.VaultID() && validateMemoryCollection(scope.MemoryCollection) == nil
}

// MemoryVersionObservation resolves a surviving immutable observation under
// today's policy. Generation fences the caller's authorization, not the
// observation's age. No root witness, health check or current head is needed.
func (s *Store) MemoryVersionObservation(ctx context.Context, scope MemoryScope, versionID, lineageID string, observedAt *time.Time) (MemoryObservation, error) {
	if !validMemoryArchiveScope(s, scope) || validateUUIDv4(versionID) != nil || lineageID != "" && validateUUIDv4(lineageID) != nil {
		return MemoryObservation{}, ErrMemoryUnavailable
	}
	var stamp string
	if observedAt != nil {
		stamp = observedAt.UTC().Format(timestampLayout)
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+memoryArchiveColumns+`, `+memoryCheckpointMatch+memoryArchiveRows+`
 WHERE h.collection_id=$2 AND h.vault_id=$3
 AND h.content_version_id=$4 AND c.watch_name=$5 AND c.generation=$6
 AND ($7='' OR h.lineage_id=$7)`,
		stamp, scope.CollectionID, scope.VaultID, versionID, storedString(s.postgresSchema != "", scope.WatchName), scope.Generation, lineageID)
	if err != nil {
		return MemoryObservation{}, err
	}
	defer func() { _ = rows.Close() }()
	var selected MemoryObservation
	for rows.Next() {
		var checkpoint bool
		o, err := scanMemoryArchive(rows, &checkpoint)
		if err != nil {
			return MemoryObservation{}, err
		}
		if !scope.Eligible(o.Path) {
			continue
		}
		// A timestamp selects a path within a lineage. It must never
		// implicitly choose between two occupants of the same version.
		if lineageID != "" && lineageID != o.LineageID {
			return MemoryObservation{}, ErrMemoryUnavailable
		}
		lineageID = o.LineageID
		if observedAt != nil && !o.ObservedAt.Equal(*observedAt) {
			if !checkpoint {
				continue
			}
			o.ObservedAt = observedAt.UTC()
			if validateMemoryObservation(o) != nil {
				return MemoryObservation{}, ErrMemoryUnavailable
			}
		}
		if selected.NodeID != 0 {
			return MemoryObservation{}, ErrMemoryUnavailable
		}
		selected = o
	}
	if err := rows.Err(); err != nil {
		return MemoryObservation{}, err
	}
	if selected.NodeID == 0 || !scope.Eligible(selected.Path) {
		return MemoryObservation{}, ErrMemoryUnavailable
	}
	return selected, nil
}

// MemoryReadObservation pins a verified live cursor to its first durable
// observation. The cursor identifies the exact path even after a rename.
func (s *Store) MemoryReadObservation(ctx context.Context, scope MemoryScope, live MemoryObservation) (MemoryObservation, error) {
	eligible := scope.Eligible
	if eligible == nil || !eligible(live.Path) || live.CollectionID != scope.CollectionID || live.VaultID != scope.VaultID || validateMemoryObservation(live) != nil {
		return MemoryObservation{}, ErrMemoryUnavailable
	}
	scope.Eligible = func(path string) bool { return path == live.Path && eligible(path) }
	saved, err := s.MemoryVersionObservation(ctx, scope, live.ContentVersionID, live.LineageID, nil)
	if err != nil {
		return MemoryObservation{}, err
	}
	live.ObservedAt = saved.ObservedAt
	if !live.Equal(saved) {
		return MemoryObservation{}, ErrMemoryUnavailable
	}
	return saved, nil
}

func scanMemoryArchive(row scanner, checkpoint *bool) (MemoryObservation, error) {
	var o MemoryObservation
	var stamp string
	fields := []any{&o.CollectionID, &o.LineageID, &o.VaultID, &o.Path, &o.NodeID, &o.ContentVersionID, &o.SHA256, &o.Size, &stamp}
	if checkpoint != nil {
		fields = append(fields, checkpoint)
	}
	if err := row.Scan(fields...); err != nil {
		return MemoryObservation{}, err
	}
	observed, err := memoryMetadataTime(stamp)
	o.ObservedAt = observed
	if err != nil || validateMemoryObservation(o) != nil {
		return MemoryObservation{}, ErrMemoryUnavailable
	}
	return o, nil
}

// memoryReadEvidenceTx accepts only a durable history time or a checkpoint
// for the exact tuple. Hold creation still requires an explicit receipt.
func (s *Store) memoryReadEvidenceTx(ctx context.Context, tx *sql.Tx, o MemoryObservation) error {
	if o.VaultID != s.VaultID() || validateMemoryObservation(o) != nil {
		return ErrMemoryUnavailable
	}
	var proven bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 `+memoryArchiveRows+`
 WHERE (h.observed_at=$1 OR `+memoryCheckpointMatch+`) AND h.collection_id=$2 AND h.vault_id=$3
 AND h.lineage_id=$4 AND h.path=$5 AND h.node_id=$6 AND h.content_version_id=$7
 AND h.sha256=$8 AND h.size=$9)`,
		o.ObservedAt.UTC().Format(timestampLayout), o.CollectionID, o.VaultID, o.LineageID, storedString(s.postgresSchema != "", o.Path), o.NodeID, o.ContentVersionID, o.SHA256, o.Size).Scan(&proven)
	if err != nil {
		return err
	}
	if !proven {
		return ErrMemoryUnavailable
	}
	return nil
}

// MemoryCheckpointTimeLimit bounds the most recent checkpoints shown per
// history item. Older receipts remain addressable by exact observation time.
const MemoryCheckpointTimeLimit = 16

// MemoryHistoryItem keeps automatic acceptance separate from acknowledgements.
// A same-path candidate is never a substitute for the historical observation.
type MemoryHistoryItem struct {
	Observation              MemoryObservation  `json:"observation"`
	CheckpointTimes          []time.Time        `json:"checkpoint_times" maxItems:"16"`
	CheckpointTimesTruncated bool               `json:"checkpoint_times_truncated,omitzero"`
	SamePathUnproven         *MemoryObservation `json:"same_path_unproven,omitzero"`
}

// The API signs this key and binds it to the authorized query. The key
// remains usable when the last returned version has since been pruned.
type memoryHistoryKey struct {
	ObservedAt string `json:"at"`
	Version    string `json:"version"`
	Lineage    string `json:"lineage"`
	Path       string `json:"path"`
}

func (k memoryHistoryKey) valid(path, lineage string) bool {
	_, err := memoryMetadataTime(k.ObservedAt)
	return err == nil && validateUUIDv4(k.Version) == nil && validateUUIDv4(k.Lineage) == nil &&
		validateMemoryPath(k.Path) == nil && (path == "" || path == k.Path) && (lineage == "" || lineage == k.Lineage)
}

// MemoryHistory pages surviving, authorized observations, newest first.
// A live lookup is optional and happens only after releasing the snapshot.
func (s *Store) MemoryHistory(ctx context.Context, scope MemoryScope, path, lineage, cursor string, limit int) ([]MemoryHistoryItem, string, error) {
	if (path == "") == (lineage == "") || limit < 1 || limit > 100 || lineage != "" && validateUUIDv4(lineage) != nil {
		return nil, "", ErrMemoryBinding
	}
	if !validMemoryArchiveScope(s, scope) || path != "" && (validateMemoryPath(path) != nil || !scope.Eligible(path)) {
		return nil, "", ErrMemoryUnavailable
	}
	var after memoryHistoryKey
	if cursor != "" && (len(cursor) > 16<<10 || json.Unmarshal([]byte(cursor), &after, json.RejectUnknownMembers(true)) != nil || !after.valid(path, lineage)) {
		return nil, "", ErrMemoryBinding
	}
	var items []MemoryHistoryItem
	var next string
	err := s.withReadTx(ctx, func(tx *sql.Tx) error {
		c, _, err := s.memoryCollectionByWatch(ctx, tx, scope.WatchName)
		if err != nil {
			return err
		}
		if c != scope.MemoryCollection {
			return ErrMemoryUnavailable
		}
		items, next, err = s.memoryHistoryPage(ctx, tx, scope, path, lineage, after, limit)
		if err != nil {
			return err
		}
		for i := range items {
			item := &items[i]
			item.CheckpointTimes, item.CheckpointTimesTruncated, err = s.memoryCheckpointTimes(ctx, tx, item.Observation)
			if err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, "", err
	}
	if len(items) == 0 && cursor == "" {
		return nil, "", ErrMemoryUnavailable
	}
	if err := s.memoryHistoryCandidates(ctx, scope, items); err != nil {
		return nil, "", err
	}
	return items, next, nil
}

func (s *Store) memoryHistoryPage(ctx context.Context, tx *sql.Tx, scope MemoryScope, path, lineage string, after memoryHistoryKey, limit int) ([]MemoryHistoryItem, string, error) {
	pg := s.postgresSchema != ""
	query := `SELECT ` + memoryArchiveColumns + memoryArchiveRows + ` WHERE h.collection_id=$1 AND h.vault_id=$2`
	args := []any{scope.CollectionID, scope.VaultID}
	if path != "" {
		query += " AND h.path=$3"
		args = append(args, storedString(pg, path))
	} else {
		query += " AND h.lineage_id=$3"
		args = append(args, lineage)
	}
	if after.Version != "" {
		query += ` AND (h.observed_at,h.content_version_id,h.lineage_id,h.path)<($4,$5,$6,$7)`
		args = append(args, after.ObservedAt, after.Version, after.Lineage, storedString(pg, after.Path))
	}
	rows, err := tx.QueryContext(ctx, query+` ORDER BY h.observed_at DESC,h.content_version_id DESC,h.lineage_id DESC,h.path DESC`, args...)
	if err != nil {
		return nil, "", err
	}
	defer func() { _ = rows.Close() }()
	items := make([]MemoryHistoryItem, 0, limit)
	for rows.Next() {
		o, err := scanMemoryArchive(rows, nil)
		if err != nil {
			return nil, "", err
		}
		if !scope.Eligible(o.Path) {
			continue
		}
		if len(items) == limit {
			last := items[limit-1].Observation
			key, err := json.Marshal(memoryHistoryKey{last.ObservedAt.Format(timestampLayout), last.ContentVersionID, last.LineageID, last.Path})
			return items, string(key), err
		}
		items = append(items, MemoryHistoryItem{Observation: o})
	}
	return items, "", rows.Err()
}

func (s *Store) memoryCheckpointTimes(ctx context.Context, tx *sql.Tx, o MemoryObservation) ([]time.Time, bool, error) {
	rows, err := tx.QueryContext(ctx, `SELECT observed_at FROM memory_receipts
 WHERE collection_id=$1 AND lineage_id=$2 AND path=$3 AND content_version_id=$4
 AND vault_id=$5 AND node_id=$6 AND sha256=$7 AND size=$8 ORDER BY observed_at DESC LIMIT $9`,
		o.CollectionID, o.LineageID, storedString(s.postgresSchema != "", o.Path), o.ContentVersionID, o.VaultID, o.NodeID, o.SHA256, o.Size, MemoryCheckpointTimeLimit+1)
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = rows.Close() }()
	times := []time.Time{}
	truncated := false
	for rows.Next() {
		if len(times) == MemoryCheckpointTimeLimit {
			truncated = true
			break
		}
		var stamp string
		if err := rows.Scan(&stamp); err != nil {
			return nil, false, err
		}
		at, err := memoryMetadataTime(stamp)
		if err != nil {
			return nil, false, ErrMemoryUnavailable
		}
		times = append(times, at)
	}
	slices.Reverse(times)
	return times, truncated, rows.Err()
}

func (s *Store) memoryHistoryCandidates(ctx context.Context, scope MemoryScope, items []MemoryHistoryItem) error {
	epoch, _, err := s.memoryHealthSnapshot(scope)
	if err != nil {
		return ctx.Err()
	}
	seen := make(map[string]*MemoryObservation)
	for i := range items {
		o := items[i].Observation
		if _, ok := seen[o.LineageID]; !ok {
			candidate, err := s.MemoryContinuation(ctx, scope, o.LineageID)
			if err == nil {
				candidate, err = s.MemoryReadObservation(ctx, scope, candidate)
			}
			switch {
			case err == nil:
				seen[o.LineageID] = &candidate
			case errors.Is(err, ErrNotFound), errors.Is(err, ErrMemoryStale), errors.Is(err, ErrMemoryMissing), errors.Is(err, ErrMemoryUnavailable), errors.Is(err, ErrMemoryUnknown), errors.Is(err, ErrMemoryBinding):
				seen[o.LineageID] = nil
			default:
				return err
			}
		}
	}
	if end, _, err := s.memoryHealthSnapshot(scope); err != nil || end != epoch {
		return ctx.Err()
	}
	for i := range items {
		o := items[i].Observation
		if candidate := seen[o.LineageID]; candidate != nil && candidate.Path == o.Path && candidate.NodeID == o.NodeID && scope.Eligible(candidate.Path) {
			items[i].SamePathUnproven = candidate
		}
	}
	return ctx.Err()
}
