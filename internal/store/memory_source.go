package store

import (
	"context"
	"database/sql"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strings"
	"time"

	"go.kenn.io/docbank/internal/canonical"
)

var (
	ErrMemoryBinding     = errors.New("invalid Memory collection binding")
	ErrMemoryUnavailable = errors.New("accepted Memory source evidence unavailable")
)

// MemoryCollection identifies one watch in one vault. Generation binds the
// effective configuration and enrollment, independently of the archive head.
type MemoryCollection struct {
	CollectionID string `json:"collection_id"`
	VaultID      string `json:"vault_id"`
	WatchName    string `json:"watch_name"`
	Generation   string `json:"generation"`
}

// MemoryPolicy records the portable inputs needed to compare a preview to
// the installed policy. RootWitness is local evidence and never travels.
type MemoryPolicy struct {
	BaseFingerprint          string
	Exclude, ExcludePatterns []string
	RootWitness              string `json:"-"`
	PreviousGeneration       string
}

// MemoryObservation identifies the source bytes the watcher accepted.
// It conveys neither permission, continued presence, nor retention.
type MemoryObservation struct {
	CollectionID     string    `json:"collection_id"`
	LineageID        string    `json:"lineage_id"`
	VaultID          string    `json:"vault_id"`
	Path             string    `json:"path"`
	ContentVersionID string    `json:"content_version_id"`
	SHA256           string    `json:"sha256"`
	NodeID           int64     `json:"node_id"`
	Size             int64     `json:"size"`
	ObservedAt       time.Time `json:"observed_at"`
}

func validateMemoryCollection(c MemoryCollection) error {
	if validateUUIDv4(c.CollectionID) != nil || validateUUIDv4(c.VaultID) != nil ||
		ValidatePushName(c.WatchName) != nil || !canonical.IsSHA256Hex(c.Generation) {
		return ErrMemoryBinding
	}
	return nil
}

// Match the original slash path byte-for-byte, even on a normalizing host.
func validateMemoryPath(ref string) error {
	if !validMemoryRelative(ref) || !strings.EqualFold(path.Ext(ref), ".md") {
		return ErrMemoryBinding
	}
	for part := range strings.SplitSeq(ref, "/") {
		if strings.HasPrefix(part, ".") {
			return ErrMemoryBinding
		}
	}
	return nil
}

func validMemoryRelative(ref string) bool {
	return ref != "." && fs.ValidPath(ref) && !strings.ContainsAny(ref, "\\:\x00")
}

func validateMemoryObservation(o MemoryObservation) error {
	if validateUUIDv4(o.CollectionID) != nil || validateUUIDv4(o.LineageID) != nil ||
		validateUUIDv4(o.VaultID) != nil || validateUUIDv4(o.ContentVersionID) != nil ||
		o.NodeID <= 0 || o.Size < 0 || !canonical.IsSHA256Hex(o.SHA256) ||
		o.ObservedAt.IsZero() || o.ObservedAt.Year() < 1 || o.ObservedAt.Year() > 9999 {
		return ErrMemoryUnavailable
	}
	return validateMemoryPath(o.Path)
}

// MemoryObservation returns the last accepted version at this path. A missing
// version leaves a cursor but cannot be recovered by searching for equal bytes.
func (s *Store) MemoryObservation(ctx context.Context, collectionID, ref string) (MemoryObservation, error) {
	if validateUUIDv4(collectionID) != nil || validateMemoryPath(ref) != nil {
		return MemoryObservation{}, ErrMemoryBinding
	}
	var o MemoryObservation
	var observed string
	var retained bool
	err := s.db.QueryRowContext(ctx, `
        SELECT c.collection_id, m.lineage_id, c.vault_id, m.source_ref,
               m.content_version_id, w.blob_hash, w.node_id, w.size, m.observed_at,
               v.version_id IS NOT NULL AND EXISTS (
                   SELECT 1 FROM memory_history h
                   WHERE h.collection_id=c.collection_id AND h.lineage_id=m.lineage_id
                     AND h.path=m.source_ref AND h.content_version_id=m.content_version_id
                     AND h.vault_id=c.vault_id AND h.node_id=w.node_id
                     AND h.sha256=w.blob_hash AND h.size=w.size)
        FROM memory_collections c
        JOIN memory_sources m ON m.collection_id=c.collection_id AND m.watch_name=c.watch_name
        JOIN watch_sources w ON w.watch_name=m.watch_name AND w.source_ref=m.source_ref
        LEFT JOIN content_versions v ON v.version_id=m.content_version_id
            AND v.node_id=w.node_id AND v.blob_hash=w.blob_hash AND v.size=w.size
        WHERE c.collection_id=$1 AND c.vault_id=$2 AND m.source_ref=$3`,
		collectionID, s.VaultID(), storedString(s.postgresSchema != "", ref)).Scan(
		&o.CollectionID, &o.LineageID, &o.VaultID, &o.Path, &o.ContentVersionID, &o.SHA256,
		&o.NodeID, &o.Size, &observed, &retained)
	if errors.Is(err, sql.ErrNoRows) {
		return MemoryObservation{}, ErrNotFound
	}
	if err != nil {
		return MemoryObservation{}, fmt.Errorf("reading Memory observation: %w", err)
	}
	o.ObservedAt = parseStoredTime(observed)
	if !retained || observed != o.ObservedAt.UTC().Format(timestampLayout) || validateMemoryObservation(o) != nil {
		return MemoryObservation{}, ErrMemoryUnavailable
	}
	return o, nil
}

const maxMemoryPolicyBytes = 1 << 20

func validateMemoryPolicy(p MemoryPolicy) error {
	if !canonical.IsSHA256Hex(p.BaseFingerprint) ||
		p.RootWitness != "" && !canonical.IsSHA256Hex(p.RootWitness) ||
		p.PreviousGeneration != "" && !canonical.IsSHA256Hex(p.PreviousGeneration) {
		return ErrMemoryBinding
	}
	for _, rules := range [][]string{p.Exclude, p.ExcludePatterns} {
		total := 0
		for _, rule := range rules {
			total += len(rule) + 3
			if total > maxMemoryPolicyBytes || !validMemoryRelative(rule) {
				return ErrMemoryBinding
			}
		}
	}
	for _, pattern := range p.ExcludePatterns {
		if _, err := path.Match(pattern, ""); err != nil {
			return ErrMemoryBinding
		}
	}
	return nil
}

// MemoryCollectionByWatch includes disabled and restored bindings. Callers
// must establish the local root witness separately before enabling a runner.
func (s *Store) MemoryCollectionByWatch(ctx context.Context, name string) (MemoryCollection, MemoryPolicy, error) {
	return s.memoryCollectionByWatch(ctx, s.db, name)
}

func (s *Store) memoryCollectionByWatch(ctx context.Context, q rowQuerier, name string) (MemoryCollection, MemoryPolicy, error) {
	if ValidatePushName(name) != nil {
		return MemoryCollection{}, MemoryPolicy{}, ErrMemoryBinding
	}
	var c MemoryCollection
	var p MemoryPolicy
	var literals, patterns string
	err := q.QueryRowContext(ctx, `
        SELECT collection_id,vault_id,watch_name,generation,previous_generation,
               base_fingerprint,exclude_json,exclude_patterns_json,root_witness
        FROM memory_collections WHERE watch_name=$1`, storedString(s.postgresSchema != "", name)).Scan(
		&c.CollectionID, &c.VaultID, &c.WatchName, &c.Generation, &p.PreviousGeneration,
		&p.BaseFingerprint, &literals, &patterns, &p.RootWitness)
	if errors.Is(err, sql.ErrNoRows) {
		return MemoryCollection{}, MemoryPolicy{}, ErrNotFound
	}
	if err != nil {
		return MemoryCollection{}, MemoryPolicy{}, fmt.Errorf("reading Memory collection: %w", err)
	}
	if c.VaultID != s.VaultID() || validateMemoryCollection(c) != nil ||
		len(literals) > maxMemoryPolicyBytes || len(patterns) > maxMemoryPolicyBytes ||
		json.Unmarshal([]byte(literals), &p.Exclude) != nil || p.Exclude == nil ||
		json.Unmarshal([]byte(patterns), &p.ExcludePatterns) != nil || p.ExcludePatterns == nil ||
		validateMemoryPolicy(p) != nil || p.PreviousGeneration == c.Generation {
		return MemoryCollection{}, MemoryPolicy{}, ErrMemoryBinding
	}
	return c, p, nil
}

// BindMemoryCollection reserves an identity without attaching a local root.
// The daemon supplies its enrollment evidence through BindMemoryPolicy.
func (s *Store) BindMemoryCollection(ctx context.Context, c MemoryCollection) error {
	return s.bindMemoryCollection(ctx, c, MemoryPolicy{BaseFingerprint: c.Generation})
}

// BindMemoryPolicy installs a new policy or verifies an exact restart. A
// restored collection has no local witness and must first be reattached.
func (s *Store) BindMemoryPolicy(ctx context.Context, c MemoryCollection, p MemoryPolicy) error {
	if p.RootWitness == "" {
		return ErrMemoryBinding
	}
	return s.bindMemoryCollection(ctx, c, p)
}

func encodeMemoryPolicy(p MemoryPolicy) (string, string, error) {
	if err := validateMemoryPolicy(p); err != nil {
		return "", "", err
	}
	literals, err := json.Marshal(p.Exclude)
	if err != nil || len(literals) > maxMemoryPolicyBytes {
		return "", "", ErrMemoryBinding
	}
	patterns, err := json.Marshal(p.ExcludePatterns)
	if err != nil || len(patterns) > maxMemoryPolicyBytes {
		return "", "", ErrMemoryBinding
	}
	return string(literals), string(patterns), nil
}

func (s *Store) bindMemoryCollection(ctx context.Context, c MemoryCollection, p MemoryPolicy) error {
	if c.VaultID != s.VaultID() || validateMemoryCollection(c) != nil {
		return ErrMemoryBinding
	}
	literals, patterns, err := encodeMemoryPolicy(p)
	if err != nil {
		return err
	}
	return s.withLogicalTx(ctx, func(tx *sql.Tx) error {
		existing, prior, err := s.memoryCollectionByWatch(ctx, tx, c.WatchName)
		if err == nil {
			if existing != c || prior.BaseFingerprint != p.BaseFingerprint || prior.RootWitness != p.RootWitness ||
				prior.PreviousGeneration != p.PreviousGeneration || !slices.Equal(prior.Exclude, p.Exclude) ||
				!slices.Equal(prior.ExcludePatterns, p.ExcludePatterns) {
				return ErrMemoryBinding
			}
			if p.RootWitness != "" {
				return s.retireLegacyMemoryAbsencesTx(ctx, tx, existing)
			}
			return nil
		}
		if !errors.Is(err, ErrNotFound) {
			return err
		}
		if p.PreviousGeneration != "" {
			return ErrMemoryBinding
		}
		// The legacy watch cursor has no accepted UUID. Even a matching
		// digest cannot authorize adopting its namespace into this collection.
		name := storedString(s.postgresSchema != "", c.WatchName)
		var occupied bool
		err = tx.QueryRowContext(ctx, `
            SELECT EXISTS(SELECT 1 FROM memory_collections WHERE collection_id=$1)
                OR EXISTS(SELECT 1 FROM watch_sources WHERE watch_name=$2)
                OR EXISTS(SELECT 1 FROM push_sources WHERE push_name=$3)`,
			c.CollectionID, name, c.WatchName).Scan(&occupied)
		if err != nil {
			return fmt.Errorf("checking Memory namespace: %w", err)
		}
		if occupied {
			return ErrMemoryBinding
		}
		_, err = tx.ExecContext(ctx, `
            INSERT INTO memory_collections
                (collection_id,vault_id,watch_name,generation,base_fingerprint,
                 exclude_json,exclude_patterns_json,root_witness)
            VALUES ($1,$2,$3,$4,$5,$6,$7,$8)`,
			c.CollectionID, c.VaultID, name, c.Generation, p.BaseFingerprint, literals, patterns, p.RootWitness)
		if err != nil {
			return fmt.Errorf("binding Memory collection: %w", err)
		}
		return nil
	})
}

// NarrowMemoryCollection permits adding literal exclusions only. Glob
// containment is deliberately never inferred.
func (s *Store) NarrowMemoryCollection(ctx context.Context, previousGeneration string, c MemoryCollection, p MemoryPolicy) error {
	return s.changeMemoryPolicy(ctx, previousGeneration, c, p, false)
}

// ReattachMemoryCollection changes the local witness after explicit
// confirmation. Prior file identities cannot establish continuity on this root.
func (s *Store) ReattachMemoryCollection(ctx context.Context, previousGeneration string, c MemoryCollection, p MemoryPolicy) error {
	return s.changeMemoryPolicy(ctx, previousGeneration, c, p, true)
}

func (s *Store) changeMemoryPolicy(ctx context.Context, previous string, c MemoryCollection, p MemoryPolicy, reattach bool) error {
	if c.VaultID != s.VaultID() || validateMemoryCollection(c) != nil || p.RootWitness == "" ||
		previous == "" || previous != p.PreviousGeneration || previous == c.Generation {
		return ErrMemoryBinding
	}
	literals, _, err := encodeMemoryPolicy(p)
	if err != nil {
		return err
	}
	return s.withLogicalTx(ctx, func(tx *sql.Tx) error {
		current, prior, err := s.memoryCollectionByWatch(ctx, tx, c.WatchName)
		if errors.Is(err, ErrNotFound) {
			return ErrMemoryBinding
		}
		if err != nil {
			return err
		}
		if current.CollectionID != c.CollectionID || current.Generation != previous ||
			prior.BaseFingerprint != p.BaseFingerprint || !slices.Equal(prior.ExcludePatterns, p.ExcludePatterns) {
			return ErrMemoryBinding
		}
		if reattach {
			if prior.RootWitness == p.RootWitness || !slices.Equal(prior.Exclude, p.Exclude) {
				return ErrMemoryBinding
			}
		} else if prior.RootWitness != p.RootWitness || !strictMemoryExclusions(prior.Exclude, p.Exclude) {
			return ErrMemoryBinding
		}
		if err := s.retireLegacyMemoryAbsencesTx(ctx, tx, current); err != nil {
			return err
		}
		// Withdraw the old publication before changing authority. Even a
		// rolled-back transition requires a fresh scan to publish again.
		s.SetMemoryHealth(current, false)
		result, err := tx.ExecContext(ctx, `
            UPDATE memory_collections SET generation=$1,previous_generation=$2,root_witness=$3,exclude_json=$4
            WHERE collection_id=$5 AND generation=$6`,
			c.Generation, previous, p.RootWitness, literals, c.CollectionID, previous)
		if err != nil {
			return fmt.Errorf("updating Memory policy: %w", err)
		}
		n, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if n != 1 {
			return ErrMemoryBinding
		}
		if reattach {
			if _, err := tx.ExecContext(ctx, `UPDATE memory_sources SET identity_digest='',gap_generation='' WHERE collection_id=$1`, c.CollectionID); err != nil {
				return fmt.Errorf("clearing Memory file witnesses: %w", err)
			}
		}
		return nil
	})
}

func strictMemoryExclusions(previous, next []string) bool {
	// Repeated literals do not change the effective exclusion set.
	rules := make(map[string]bool, len(next))
	for _, rule := range next {
		rules[rule] = true
	}
	additions := len(rules)
	for _, rule := range previous {
		if added, ok := rules[rule]; !ok {
			return false
		} else if added {
			additions--
			rules[rule] = false
		}
	}
	return additions > 0
}
