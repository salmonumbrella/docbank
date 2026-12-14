package api

import (
	"context"
	"errors"
	"strings"
	"time"

	"go.kenn.io/docbank/internal/canonical"
	"go.kenn.io/docbank/internal/ingest"
	"go.kenn.io/docbank/internal/processing"
	"go.kenn.io/docbank/internal/store"
)

// MemorySelection addresses a live path or lineage, or one archived UUID.
// A positive offset always continues a pinned version and lineage.
type MemorySelection struct {
	CollectionID     string `json:"collection_id"`
	Path             string `json:"path,omitzero"`
	ContentVersionID string `json:"content_version_id,omitzero"`
	LineageID        string `json:"lineage_id,omitzero"`
	ObservedAt       string `json:"observed_at,omitzero"`
}

func (q MemorySelection) Validate(offset int) error {
	_, err := q.validate(offset)
	return err
}

func (q MemorySelection) validate(offset int) (time.Time, error) {
	if canonical.ValidateUUIDv4(q.CollectionID) != nil ||
		q.LineageID != "" && canonical.ValidateUUIDv4(q.LineageID) != nil ||
		q.ContentVersionID != "" && canonical.ValidateUUIDv4(q.ContentVersionID) != nil ||
		q.Path != "" && (!ValidMemorySourceRef(q.Path) || q.ContentVersionID != "") ||
		q.Path == "" && q.LineageID == "" && q.ContentVersionID == "" ||
		offset < 0 || offset > 0 && (q.ContentVersionID == "" || q.LineageID == "") {
		return time.Time{}, processing.ErrMemoryInvalid
	}
	if q.ObservedAt == "" {
		return time.Time{}, nil
	}
	// time.Parse accepts extra fractional digits by truncating them. Never
	// round an inexact pin into the timestamp of an existing receipt.
	if q.ContentVersionID == "" || len(q.ObservedAt) > len("2006-01-02T15:04:05.999999999Z") || !strings.HasSuffix(q.ObservedAt, "Z") {
		return time.Time{}, processing.ErrMemoryInvalid
	}
	at, err := time.Parse(time.RFC3339Nano, q.ObservedAt)
	if err != nil || at.IsZero() || at.Year() < 1 || at.Format(time.RFC3339Nano) != q.ObservedAt {
		return time.Time{}, processing.ErrMemoryInvalid
	}
	return at, nil
}

// Archive reads use the currently configured collection and exclusions. A
// suspended runner (for example, an offline mount or permanent audit) may
// still authorize saved evidence. A missing binding or preview never does.
func resolveMemoryArchiveScope(ctx context.Context, d Deps, collectionID string) (store.MemoryScope, error) {
	if err := ctx.Err(); err != nil {
		return store.MemoryScope{}, err
	}
	for _, cfg := range d.Cfg.Watches {
		if !strings.HasPrefix(cfg.Memory, collectionID+":") || cfg.ValidateMemory() != nil {
			continue
		}
		w := d.MemoryWatches[cfg.Name]
		if w == nil || w.MemoryCollectionID() != collectionID || w.MemoryVaultID() != d.Store.VaultID() {
			continue
		}
		c, policy, err := d.Store.MemoryCollectionByWatch(ctx, cfg.Name)
		if errors.Is(err, store.ErrMemoryBinding) {
			return store.MemoryScope{}, store.ErrNotFound
		}
		if err != nil {
			return store.MemoryScope{}, err
		}
		if c.CollectionID != collectionID || c.VaultID != d.Store.VaultID() || cfg.Memory != c.CollectionID+":"+c.Generation ||
			!sameMemoryRules(cfg.Exclude, policy.Exclude) || !sameMemoryRules(cfg.EffectiveExcludePatterns(), policy.ExcludePatterns) {
			return store.MemoryScope{}, store.ErrNotFound
		}
		return store.MemoryScope{MemoryCollection: c, Eligible: func(path string) bool { return w.MemoryEligible(path, false) }}, nil
	}
	return store.MemoryScope{}, store.ErrNotFound
}

func resolveMemorySelection(ctx context.Context, d Deps, q MemorySelection) (store.MemoryObservation, error) {
	at, err := q.validate(0)
	if err != nil {
		return store.MemoryObservation{}, err
	}
	if err := ctx.Err(); err != nil {
		return store.MemoryObservation{}, err
	}
	if q.ContentVersionID == "" {
		o, err := resolveMemoryLiveSelection(ctx, d, q)
		if ctx.Err() != nil {
			return store.MemoryObservation{}, ctx.Err()
		}
		// Collection discovery also serves HTTP directly. Map its denied collection to
		// the same result as a missing path or an inaccessible version.
		if errors.Is(err, errMemoryCollectionUnavailable) || errors.Is(err, store.ErrMemoryBinding) {
			return store.MemoryObservation{}, store.ErrNotFound
		}
		return o, err
	}
	scope, err := resolveMemoryArchiveScope(ctx, d, q.CollectionID)
	if err != nil {
		return store.MemoryObservation{}, err
	}
	var pin *time.Time
	if !at.IsZero() {
		pin = &at
	}
	o, err := d.Store.MemoryVersionObservation(ctx, scope, q.ContentVersionID, q.LineageID, pin)
	if err != nil {
		return store.MemoryObservation{}, err
	}
	confirmed, err := resolveMemoryArchiveScope(ctx, d, q.CollectionID)
	if err != nil {
		return store.MemoryObservation{}, err
	}
	if confirmed.MemoryCollection != scope.MemoryCollection || !confirmed.Eligible(o.Path) {
		return store.MemoryObservation{}, store.ErrNotFound
	}
	return o, nil
}

func resolveMemoryLiveSelection(ctx context.Context, d Deps, q MemorySelection) (store.MemoryObservation, error) {
	var zero store.MemoryObservation
	scope, err := resolveMemoryScope(ctx, d, q.CollectionID)
	if err != nil {
		return zero, err
	}
	var cursor store.MemoryObservation
	if q.Path != "" {
		if !scope.Eligible(q.Path) {
			return zero, store.ErrNotFound
		}
		cursor, err = d.Store.MemoryObservation(ctx, q.CollectionID, q.Path)
		if err != nil {
			return zero, err
		}
		if q.LineageID != "" && q.LineageID != cursor.LineageID {
			return zero, store.ErrMemoryStale
		}
		q.LineageID = cursor.LineageID
	}
	live, err := d.Store.ResolveMemoryCurrent(ctx, scope, q.LineageID)
	if err != nil {
		return zero, err
	}
	if q.Path != "" && (live.Path != q.Path || !cursor.Equal(live)) {
		return zero, store.ErrMemoryStale
	}
	w := activeMemoryWatch(d, scope.WatchName, q.CollectionID)
	if w == nil || !scope.Eligible(live.Path) {
		return zero, store.ErrNotFound
	}
	verifyErr := w.VerifyMemorySource(ctx, live)
	if err := ctx.Err(); err != nil {
		return zero, err
	}
	confirmed, err := resolveMemoryScope(ctx, d, q.CollectionID)
	if err != nil {
		return zero, err
	}
	if confirmed.MemoryCollection != scope.MemoryCollection || !confirmed.Eligible(live.Path) || d.MemoryWatches[scope.WatchName] != w {
		return zero, store.ErrNotFound
	}
	if verifyErr != nil {
		return zero, memoryVerificationError(verifyErr)
	}
	// Only the durable history time is suitable for a copied link. The
	// current cursor can refresh without recording another observation.
	saved, err := d.Store.MemoryReadObservation(ctx, confirmed, live)
	if err != nil {
		return zero, err
	}
	again, err := d.Store.ResolveMemoryCurrent(ctx, confirmed, live.LineageID)
	if err != nil {
		return zero, err
	}
	if !again.Equal(live) {
		return zero, store.ErrMemoryStale
	}
	return saved, nil
}

func memoryVerificationError(err error) error {
	switch {
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return err
	case errors.Is(err, ingest.ErrMemoryMissing), errors.Is(err, store.ErrMemoryMissing):
		return store.ErrMemoryMissing
	case errors.Is(err, ingest.ErrMemoryDifferent), errors.Is(err, ingest.ErrSourceChanged), errors.Is(err, store.ErrMemoryStale):
		return store.ErrMemoryStale
	case errors.Is(err, ingest.ErrMemoryUnobserved), errors.Is(err, ingest.ErrMemoryStopped), errors.Is(err, store.ErrMemoryUnknown):
		return store.ErrMemoryUnknown
	default:
		return store.ErrNotFound
	}
}
