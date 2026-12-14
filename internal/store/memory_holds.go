package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

var (
	ErrMemoryHoldConflict = errors.New("memory hold key already used for a different request")
	ErrInvalidMemoryHold  = errors.New("invalid Memory hold")
	memoryHoldKey         = regexp.MustCompile(`^[A-Za-z0-9._:#-]{1,128}$`)
)

// MemoryHoldScope is resolved by the server for each operation. ArchiveAdmin
// permits inspection and release after a root is detached or policy narrows.
// It never permits creation, nor does it change the owner or vault boundary.
type MemoryHoldScope struct {
	VaultID, CollectionID, Owner string
	Eligible                     func(string) bool
	ArchiveAdmin                 bool
}

// MemoryHoldRequest identifies one checkpoint and the caller's retention intent.
type MemoryHoldRequest struct {
	Observation MemoryObservation `json:"observation"`
	Key         string            `json:"idempotency_key"`
	Reason      string            `json:"reason"`
}

// MemoryHold keeps the original request available for replay even after
// release, when its version may have been reclaimed independently.
type MemoryHold struct {
	ID          string            `json:"hold_id"`
	Owner       string            `json:"owner"`
	Observation MemoryObservation `json:"observation"`
	Key         string            `json:"idempotency_key"`
	Reason      string            `json:"reason"`
	CreatedAt   string            `json:"created_at"`
	ReleasedAt  *string           `json:"released_at,omitempty"`
}

// Equal compares every receipt field at nanosecond precision. A wire
// timestamp may represent the same observation with a different UTC offset.
func (o MemoryObservation) Equal(other MemoryObservation) bool {
	return o.VaultID == other.VaultID && o.CollectionID == other.CollectionID &&
		o.LineageID == other.LineageID && o.Path == other.Path && o.NodeID == other.NodeID &&
		o.ContentVersionID == other.ContentVersionID && o.SHA256 == other.SHA256 &&
		o.Size == other.Size && o.ObservedAt.Equal(other.ObservedAt)
}

// ValidateMemoryHoldRequest checks wire values without granting access or
// asserting that the checkpoint exists.
func ValidateMemoryHoldRequest(req MemoryHoldRequest) error {
	if !memoryHoldKey.MatchString(req.Key) {
		return fmt.Errorf("%w: invalid idempotency key", ErrInvalidMemoryHold)
	}
	if len(req.Reason) == 0 || len(req.Reason) > 256 || !utf8.ValidString(req.Reason) ||
		strings.TrimSpace(req.Reason) != req.Reason || strings.ContainsAny(req.Reason, "/\\") ||
		strings.ContainsFunc(req.Reason, unicode.IsControl) {
		return fmt.Errorf("%w: invalid reason", ErrInvalidMemoryHold)
	}
	if validateMemoryObservation(req.Observation) != nil {
		return fmt.Errorf("%w: invalid observation", ErrInvalidMemoryHold)
	}
	return nil
}

// ValidateMemoryHold checks a hold returned to a client. Storage and restore
// also verify the separate active reference and its underlying authority.
func ValidateMemoryHold(h MemoryHold) error {
	if validateUUIDv4(h.ID) != nil || !memoryHoldKey.MatchString(h.Owner) {
		return fmt.Errorf("%w: invalid identity", ErrInvalidMemoryHold)
	}
	if _, err := memoryMetadataTime(h.CreatedAt); err != nil {
		return fmt.Errorf("%w: invalid creation timestamp", ErrInvalidMemoryHold)
	}
	if h.ReleasedAt != nil {
		if _, err := memoryMetadataTime(*h.ReleasedAt); err != nil || *h.ReleasedAt < h.CreatedAt {
			return fmt.Errorf("%w: invalid release timestamp", ErrInvalidMemoryHold)
		}
	}
	return ValidateMemoryHoldRequest(MemoryHoldRequest{Observation: h.Observation, Key: h.Key, Reason: h.Reason})
}

func validateMemoryHold(h MemoryHold, active *string) error {
	if (h.ReleasedAt == nil) != (active != nil) || (active != nil && *active != h.Observation.ContentVersionID) {
		return fmt.Errorf("%w: inconsistent active reference", ErrInvalidMemoryHold)
	}
	return ValidateMemoryHold(h)
}

func (s *Store) authorizedMemoryHoldScope(scope MemoryHoldScope, collectionID string) bool {
	return scope.VaultID == s.VaultID() && scope.VaultID != "" && scope.CollectionID == collectionID &&
		validateUUIDv4(collectionID) == nil && memoryHoldKey.MatchString(scope.Owner) &&
		(scope.ArchiveAdmin || scope.Eligible != nil)
}

func (scope MemoryHoldScope) permits(path string) bool {
	return scope.ArchiveAdmin || (scope.Eligible != nil && scope.Eligible(path))
}

const memoryHoldCols = `hold_id,vault_id,collection_id,owner,idempotency_key,reason,
 lineage_id,path,node_id,content_version_id,sha256,size,observed_at,created_at,released_at,active_version_id`

const scopedMemoryHolds = `SELECT ` + memoryHoldCols + ` FROM memory_version_holds
 WHERE vault_id=$1 AND collection_id=$2 AND owner=$3`

func scanMemoryHold(row scanner) (MemoryHold, error) {
	var h MemoryHold
	var observed string
	var active *string
	o := &h.Observation
	err := row.Scan(&h.ID, &o.VaultID, &o.CollectionID, &h.Owner, &h.Key, &h.Reason,
		&o.LineageID, &o.Path, &o.NodeID, &o.ContentVersionID, &o.SHA256, &o.Size, &observed, &h.CreatedAt, &h.ReleasedAt, &active)
	if errors.Is(err, sql.ErrNoRows) {
		return MemoryHold{}, ErrNotFound
	}
	if err != nil {
		return MemoryHold{}, fmt.Errorf("reading Memory hold: %w", err)
	}
	o.ObservedAt, err = memoryMetadataTime(observed)
	if err != nil {
		return MemoryHold{}, fmt.Errorf("%w: invalid observation timestamp", ErrInvalidMemoryHold)
	}
	if err := validateMemoryHold(h, active); err != nil {
		return MemoryHold{}, err
	}
	return h, nil
}

// CreateMemoryHold serializes replay and verification with pruning and audit
// enrollment. Never reconstruct provenance from a digest or the current head.
func (s *Store) CreateMemoryHold(ctx context.Context, scope MemoryHoldScope, req MemoryHoldRequest) (MemoryHold, error) {
	if scope.ArchiveAdmin || !s.authorizedMemoryHoldScope(scope, req.Observation.CollectionID) || req.Observation.VaultID != scope.VaultID {
		return MemoryHold{}, ErrNotFound
	}
	req.Observation.ObservedAt = req.Observation.ObservedAt.UTC()
	if err := ValidateMemoryHoldRequest(req); err != nil {
		return MemoryHold{}, err
	}
	var result MemoryHold
	err := s.withStorageTx(ctx, func(tx *sql.Tx) error {
		if !scope.permits(req.Observation.Path) {
			return ErrNotFound
		}
		existing, err := scanMemoryHold(tx.QueryRowContext(ctx, scopedMemoryHolds+` AND idempotency_key=$4`,
			scope.VaultID, scope.CollectionID, scope.Owner, req.Key))
		if err == nil {
			// A key may refer to a newly excluded path. Check the stored path
			// before disclosing even the existence of a conflicting request.
			if !scope.permits(existing.Observation.Path) {
				return ErrNotFound
			}
			if !existing.Observation.Equal(req.Observation) || existing.Reason != req.Reason {
				return ErrMemoryHoldConflict
			}
			result = existing
			return nil
		}
		if !errors.Is(err, ErrNotFound) {
			return err
		}
		// Replay above is an authorized historical read. Check audit only for
		// a new claim, under the same writer lock as enrollment and pruning.
		if err := requireLogicalMutationSupported(ctx, tx); err != nil {
			return err
		}
		o, err := s.memoryReceiptTx(ctx, tx, req.Observation)
		if err != nil {
			return err
		}
		version, err := scanContentVersion(tx.QueryRowContext(ctx, `SELECT `+contentVersionCols+` FROM content_versions WHERE version_id=$1`, o.ContentVersionID))
		if errors.Is(err, ErrNotFound) {
			return ErrMemoryUnavailable
		}
		if err != nil {
			return err
		}
		if !o.Equal(req.Observation) || version.NodeID != o.NodeID || version.BlobHash != o.SHA256 || version.Size != o.Size {
			return ErrMemoryUnavailable
		}
		id, err := newUUIDv4()
		if err != nil {
			return err
		}
		result = MemoryHold{ID: id, Owner: scope.Owner, Observation: o, Key: req.Key, Reason: req.Reason, CreatedAt: nowRFC3339()}
		_, err = tx.ExecContext(ctx, `INSERT INTO memory_version_holds(`+memoryHoldCols+`)
			VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,NULL,$10)`,
			id, o.VaultID, o.CollectionID, scope.Owner, req.Key, req.Reason, o.LineageID, storedString(s.postgresSchema != "", o.Path),
			o.NodeID, o.ContentVersionID, o.SHA256, o.Size, o.ObservedAt.Format(timestampLayout), result.CreatedAt)
		if err != nil {
			return fmt.Errorf("recording Memory hold: %w", err)
		}
		return nil
	})
	if err != nil {
		return MemoryHold{}, err
	}
	return result, nil
}

// ReleaseMemoryHold clears only this claim's restriction. The immutable
// request remains the answer to any subsequent create or release retry.
func (s *Store) ReleaseMemoryHold(ctx context.Context, scope MemoryHoldScope, collectionID, id string) (MemoryHold, error) {
	if !s.authorizedMemoryHoldScope(scope, collectionID) || validateUUIDv4(id) != nil {
		return MemoryHold{}, ErrNotFound
	}
	var result MemoryHold
	err := s.withStorageTx(ctx, func(tx *sql.Tx) error {
		h, err := scanMemoryHold(tx.QueryRowContext(ctx, scopedMemoryHolds+` AND hold_id=$4`, scope.VaultID, collectionID, scope.Owner, id))
		if err != nil {
			return err
		}
		if !scope.permits(h.Observation.Path) {
			return ErrNotFound
		}
		if h.ReleasedAt == nil {
			// A retry may read a past release even after audit enrollment.
			if err := requireLogicalMutationSupported(ctx, tx); err != nil {
				return err
			}
			released := max(h.CreatedAt, nowRFC3339())
			if _, err := tx.ExecContext(ctx, `UPDATE memory_version_holds SET released_at=$1,active_version_id=NULL WHERE hold_id=$2`, released, id); err != nil {
				return fmt.Errorf("releasing Memory hold: %w", err)
			}
			h.ReleasedAt = &released
		}
		result = h
		return nil
	})
	if err != nil {
		return MemoryHold{}, err
	}
	return result, nil
}

// ListMemoryHolds returns both active and released claims. Filter by current
// eligibility before a row can take a page slot or become a continuation.
func (s *Store) ListMemoryHolds(ctx context.Context, scope MemoryHoldScope, collectionID, after string, limit int) ([]MemoryHold, error) {
	if !s.authorizedMemoryHoldScope(scope, collectionID) {
		return nil, ErrNotFound
	}
	if limit == 0 {
		limit = 100
	}
	if limit < 1 || limit > 250 || (after != "" && validateUUIDv4(after) != nil) {
		return nil, ErrInvalidMemoryHold
	}
	result := make([]MemoryHold, 0, limit)
	err := s.withReadTx(ctx, func(tx *sql.Tx) error {
		var known bool
		err := tx.QueryRowContext(ctx, `SELECT EXISTS(
			SELECT 1 FROM memory_collections WHERE vault_id=$1 AND collection_id=$2
		) OR ($3 AND EXISTS(
			SELECT 1 FROM memory_version_holds WHERE vault_id=$1 AND collection_id=$2 AND owner=$4
		))`, scope.VaultID, collectionID, scope.ArchiveAdmin, scope.Owner).Scan(&known)
		if err != nil {
			return fmt.Errorf("resolving Memory hold collection: %w", err)
		}
		if !known {
			return ErrNotFound
		}
		// Keep database reads bounded even when the first paths are hidden.
		// The internal cursor advances past every row, including excluded ones.
		readBatch := func(batch int) (scanned int, retErr error) {
			rows, err := tx.QueryContext(ctx, scopedMemoryHolds+` AND hold_id>$4 ORDER BY hold_id LIMIT $5`,
				scope.VaultID, collectionID, scope.Owner, after, batch)
			if err != nil {
				return 0, err
			}
			defer func() { retErr = errors.Join(retErr, rows.Close()) }()
			for len(result) < limit && rows.Next() {
				h, err := scanMemoryHold(rows)
				if err != nil {
					return 0, err
				}
				scanned++
				after = h.ID
				if scope.permits(h.Observation.Path) {
					result = append(result, h)
				}
			}
			return scanned, rows.Err()
		}
		batch := limit
		for len(result) < limit {
			scanned, err := readBatch(batch)
			if err != nil {
				return fmt.Errorf("listing Memory holds: %w", err)
			}
			if scanned < batch {
				break
			}
			batch = max(limit, 100)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}
