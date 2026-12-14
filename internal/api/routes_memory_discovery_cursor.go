package api

import (
	"context"
	"crypto/sha256"
	"encoding/json/v2"
	"errors"
	"time"

	"go.kenn.io/docbank/internal/processing"
	"go.kenn.io/docbank/internal/store"
)

// The daemon signs but does not encrypt cursors. Only hashes of the
// authorized inventory and the normalized, cursor-free selector travel.
type discoveryCursor struct {
	Purpose      string            `json:"purpose"`
	Request      [sha256.Size]byte `json:"request"`
	Snapshot     [sha256.Size]byte `json:"snapshot"`
	AsOf         time.Time         `json:"as_of"`
	Offset       int               `json:"offset"`
	requestBytes int
}

func (c *documentQueryService) discoveryCursor(operation string, query any, raw string) (discoveryCursor, error) {
	data, err := json.Marshal(query, json.Deterministic(true))
	if err != nil {
		return discoveryCursor{}, err
	}
	now := c.now().UTC()
	purpose := "memory-discovery/v1" + operation
	request := sha256.Sum256(data)
	if raw == "" {
		return discoveryCursor{Purpose: purpose, Request: request, AsOf: now, requestBytes: len(data)}, nil
	}
	var p discoveryCursor
	payload, err := c.verifyCursorEnvelope(raw)
	if err != nil || json.Unmarshal(payload, &p, json.RejectUnknownMembers(true)) != nil ||
		p.Purpose != purpose || p.Request != request || p.Offset < 1 || p.AsOf.IsZero() || p.Snapshot == [sha256.Size]byte{} {
		return discoveryCursor{}, processing.ErrMemoryInvalid
	}
	if now.Before(p.AsOf) || !now.Before(p.AsOf.Add(documentCursorTTL)) {
		return discoveryCursor{}, store.ErrMemoryStale
	}
	p.requestBytes = len(data)
	return p, nil
}

func (p discoveryCursor) next(c *documentQueryService, limit int) (string, error) {
	p.Offset += limit
	payload, err := json.Marshal(p)
	if err != nil {
		return "", err
	}
	raw := c.signCursorEnvelope(payload)
	// The envelope is URL-safe base64. Its JSON representation needs no
	// escaping. Do not offer an unusable continuation at the request limit.
	if p.requestBytes+len(`,"cursor":""`)+len(raw) > discoveryRequestBytes {
		return "", processing.ErrMemoryLimit
	}
	return raw, nil
}

type discoveryPageRequest struct {
	operation, collection, cursor string
	query                         any
	limit                         int
	inventory                     bool
	lineage, path                 string
}

// Authorize single-note selectors before opening the population. A fresh
// link request must never follow a retired lineage to another occupant.
func (q discoveryPageRequest) selectNote(ctx context.Context, d Deps, scope store.MemoryScope) (store.MemoryObservation, error) {
	var pin store.MemoryObservation
	if q.path != "" {
		if !scope.Eligible(q.path) {
			return store.MemoryObservation{}, store.ErrMemoryUnavailable
		}
		ref, err := d.Store.MemoryObservation(ctx, q.collection, q.path)
		if err != nil {
			return store.MemoryObservation{}, err
		}
		pin, q.lineage = ref, ref.LineageID
	}
	if q.lineage == "" {
		return store.MemoryObservation{}, nil
	}
	selected, err := d.Store.ResolveMemoryCurrent(ctx, scope, q.lineage)
	if q.path == "" && q.cursor == "" && errors.Is(err, store.ErrMemoryStale) {
		return store.MemoryObservation{}, store.ErrMemoryUnavailable
	}
	if err == nil && q.path != "" && !selected.Equal(pin) {
		return store.MemoryObservation{}, store.ErrMemoryStale
	}
	return selected, err
}

func (r memoryReader) discoveryPage(ctx context.Context, q discoveryPageRequest, run func([]discoveryNote, discoveryCursor) (bool, error)) (string, error) {
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case r.slots <- struct{}{}:
	}
	defer func() { <-r.slots }()
	scope, err := resolveMemoryScope(ctx, r.deps, q.collection)
	if err != nil {
		return "", err
	}
	selected, err := q.selectNote(ctx, r.deps, scope)
	if err != nil {
		return "", err
	}
	page, err := r.cursors.discoveryCursor(q.operation, q.query, q.cursor)
	if err != nil {
		return "", err
	}
	notes, err := discoveryPopulation(ctx, r.deps, q.collection, q.inventory)
	if err != nil {
		return "", err
	}
	if len(notes) > 0 {
		snapshot := notes[0].Snapshot
		if page.Offset != 0 && snapshot != page.Snapshot {
			return "", store.ErrMemoryStale
		}
		page.Snapshot = snapshot
	} else if page.Offset != 0 {
		return "", store.ErrMemoryStale
	}
	found := selected.LineageID == ""
	for i := range notes {
		n := &notes[i]
		if n.Ref.VaultID != scope.VaultID || n.Ref.CollectionID != q.collection || !scope.Eligible(n.Ref.Path) {
			return "", store.ErrMemoryUnavailable
		}
		if n.Snapshot != page.Snapshot {
			return "", store.ErrMemoryStale
		}
		if n.Ref.LineageID == selected.LineageID {
			if !selected.Equal(n.Ref) {
				return "", store.ErrMemoryStale
			}
			found = true
		}
	}
	if !found {
		return "", store.ErrMemoryUnavailable
	}
	more, err := run(notes, page)
	if err != nil {
		return "", err
	}
	if err := r.recheckDiscovery(ctx, scope, q.inventory, notes); err != nil {
		return "", err
	}
	if !more {
		return "", nil
	}
	return page.next(r.cursors, q.limit)
}

func (r memoryReader) recheckDiscovery(ctx context.Context, scope store.MemoryScope, inventory bool, notes []discoveryNote) error {
	// Parsing links and attribution can outlive the initial load. Recheck
	// additions, removals and readiness changes before releasing any count.
	current, err := resolveMemoryScope(ctx, r.deps, scope.CollectionID)
	if err != nil {
		return err
	}
	if current.MemoryCollection != scope.MemoryCollection {
		return store.ErrMemoryStale
	}
	after, err := enumerateDiscovery(ctx, current, r.deps.Store.MemoryPage)
	if err != nil {
		return err
	}
	if len(notes) > 0 {
		snapshot, err := after.fingerprint(r.deps, current, notes)
		if err != nil {
			return err
		}
		if notes[0].Snapshot != snapshot {
			return store.ErrMemoryStale
		}
	} else {
		for _, hit := range after.hits {
			if inventory || okfExclusionReason(hit) == "" {
				return store.ErrMemoryStale
			}
		}
	}
	return ctx.Err()
}
