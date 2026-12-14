package api

import (
	"context"
	"crypto/sha256"
	"encoding/json/v2"
	"errors"
	"slices"
	"time"

	"go.kenn.io/docbank/document"
	"go.kenn.io/docbank/internal/processing"
	"go.kenn.io/docbank/internal/store"
)

const discoveryReady = "ready"

// discoveryNote is request-local. Only the original receipt and explicit
// projections of its parsed facts belong in discovery responses.
type discoveryNote struct {
	Ref                                            store.MemoryObservation
	Markdown                                       processing.MemoryMarkdown
	Metadata                                       document.OKFNote
	Evidence                                       document.OKFEvidence
	Selection                                      okfSelection
	Selected, SkillResource, Eligible, Unavailable bool
	Reason, Readiness                              string
	// Snapshot binds even non-searchable ancestor identities and the policy
	// which selected the profile. It is for the cursor signer only.
	Snapshot [sha256.Size]byte
}

type discoveryInventory struct {
	hits []store.MemoryHit
}

type discoveryPageReader func(context.Context, store.MemoryScope, store.MemoryQuery) (store.MemoryResult, error)

// Enumerate the empty-text keyset to completion, irrespective of the client
// limit. Even a page containing only skipped notes advances the keyset.
func enumerateDiscovery(ctx context.Context, scope store.MemoryScope, read discoveryPageReader) (discoveryInventory, error) {
	var result discoveryInventory
	if scope.Eligible == nil {
		return discoveryInventory{}, store.ErrMemoryUnavailable
	}
	seen := make(map[string]int)
	q := store.MemoryQuery{Limit: 100}
	// One traversal must see a single healthy scan. A later traversal can
	// see a new scan of the same receipts, so keep scan markers local.
	var epoch string
	var complete time.Time
	var total int
	for {
		if err := ctx.Err(); err != nil {
			return discoveryInventory{}, err
		}
		page, err := read(ctx, scope, q)
		if err != nil {
			return discoveryInventory{}, err
		}
		if page.Epoch == "" || page.CompleteAsOf.IsZero() || page.More && len(page.Items) == 0 {
			return discoveryInventory{}, store.ErrMemoryUnknown
		}
		if epoch == "" {
			epoch, complete, total = page.Epoch, page.CompleteAsOf, page.Total
		} else if epoch != page.Epoch || !complete.Equal(page.CompleteAsOf) || total != page.Total {
			return discoveryInventory{}, store.ErrMemoryStale
		}
		start := len(result.hits)
		for _, hit := range page.Items {
			if hit.CollectionID != scope.CollectionID || hit.VaultID != scope.VaultID || !scope.Eligible(hit.Path) {
				return discoveryInventory{}, store.ErrMemoryUnavailable
			}
			switch hit.Readiness {
			case discoveryReady, "pending", "partial", "not_indexed", "retrieval_excluded":
			default:
				return discoveryInventory{}, store.ErrMemoryUnknown
			}
			if hit.LineageID == "" || hit.ContentVersionID == "" || hit.Path == "" || hit.Size < 0 {
				return discoveryInventory{}, store.ErrMemoryUnknown
			}
			if idx, ok := seen[hit.LineageID]; ok {
				prior := result.hits[idx]
				if !prior.Equal(hit.MemoryObservation) || prior.Readiness != hit.Readiness {
					return discoveryInventory{}, store.ErrMemoryStale
				}
				continue
			}
			if hit.Path <= q.AfterPath {
				return discoveryInventory{}, store.ErrMemoryStale
			}
			seen[hit.LineageID] = len(result.hits)
			result.hits = append(result.hits, hit)
			q.AfterPath, q.AfterLineage = hit.Path, hit.LineageID
		}
		if !page.More {
			if len(result.hits) != total {
				return discoveryInventory{}, store.ErrMemoryUnknown
			}
			return result, nil
		}
		if len(result.hits) == start || len(result.hits) >= total || page.Items[len(page.Items)-1].Path != q.AfterPath {
			return discoveryInventory{}, store.ErrMemoryStale
		}
	}
}

func chargeDiscoveryRead(remaining *int64, size int64) error {
	if size < 0 || size > document.MaxTextNavigationBytes || size > *remaining {
		return processing.ErrMemoryLimit
	}
	*remaining -= size
	return nil
}

// The authenticated cursor covers the entire authorized set, including
// skipped SKILL.md files that can change ownership of searchable notes.
func (in discoveryInventory) fingerprint(d Deps, scope store.MemoryScope, notes []discoveryNote) ([sha256.Size]byte, error) {
	hash := sha256.New()
	id := scope.CollectionID
	parts := []any{scope.MemoryCollection, d.Cfg.EffectiveMemoryOKFProfile(id), d.Cfg.MemoryCuratedPaths[id], in.hits}
	if err := json.MarshalWrite(hash, parts, json.Deterministic(true)); err != nil {
		return [sha256.Size]byte{}, err
	}
	// An inaccessible ancestor can change a profile decision without
	// replacing a source. The audit can also gain or lose a readable row.
	for i := range notes {
		n := &notes[i]
		decision := []any{n.Ref.LineageID, n.Selection, n.Eligible, n.Reason, n.Unavailable}
		if err := json.MarshalWrite(hash, decision, json.Deterministic(true)); err != nil {
			return [sha256.Size]byte{}, err
		}
	}
	return [sha256.Size]byte(hash.Sum(nil)), nil
}

func discoveryPopulation(ctx context.Context, d Deps, collectionID string, inventory bool) ([]discoveryNote, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	scope, err := resolveMemoryScope(ctx, d, collectionID)
	if err != nil {
		return nil, err
	}
	before, err := enumerateDiscovery(ctx, scope, d.Store.MemoryPage)
	if err != nil {
		return nil, err
	}
	// Share the current-file loader and its ancestor cache across this
	// request only. Each loaded observation gets exactly one selection.
	resolver := newOKFResolver(d)
	notes, err := loadDiscoveryNotes(ctx, before.hits, inventory, func(ctx context.Context, hit store.MemoryHit) (okfFile, error) {
		return resolver.loadOKFFile(ctx, scope, hit)
	})
	if err != nil {
		return nil, err
	}
	fingerprint, err := before.fingerprint(d, scope, notes)
	if err != nil {
		return nil, err
	}
	for i := range notes {
		notes[i].Snapshot = fingerprint
	}
	// Resolving only the old lineages would miss newly authorized additions.
	current, err := resolveMemoryScope(ctx, d, collectionID)
	if err != nil {
		return nil, err
	}
	if current.MemoryCollection != scope.MemoryCollection {
		return nil, store.ErrMemoryStale
	}
	if err := before.recheck(ctx, current, d.Store.MemoryPage); err != nil {
		return nil, err
	}
	return notes, nil
}

func (in discoveryInventory) recheck(ctx context.Context, scope store.MemoryScope, read discoveryPageReader) error {
	after, err := enumerateDiscovery(ctx, scope, read)
	if err != nil {
		return err
	}
	if !slices.Equal(in.hits, after.hits) {
		return store.ErrMemoryStale
	}
	return ctx.Err()
}

func loadDiscoveryNotes(ctx context.Context, hits []store.MemoryHit, inventory bool, load func(context.Context, store.MemoryHit) (okfFile, error)) ([]discoveryNote, error) {
	notes := make([]discoveryNote, 0, len(hits))
	remaining := int64(64 << 20)
	for _, hit := range hits {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		reason := okfExclusionReason(hit)
		if reason != "" && !inventory {
			continue
		}
		// Audit records an unavailable oversized note without opening it.
		if !inventory || hit.Size <= document.MaxTextNavigationBytes {
			if err := chargeDiscoveryRead(&remaining, hit.Size); err != nil {
				return nil, err
			}
		}
		f, err := load(ctx, hit)
		if err != nil {
			return nil, err
		}
		if !f.Ref.Equal(hit.MemoryObservation) || f.Readiness != hit.Readiness {
			return nil, store.ErrMemoryStale
		}
		if f.ExcludedReason == "" {
			f.ExcludedReason = reason
		}
		n, err := parseDiscoveryNote(ctx, f, inventory)
		if err != nil {
			return nil, err
		}
		if !inventory && n.Unavailable {
			return nil, store.ErrMemoryUnknown
		}
		notes = append(notes, n)
	}
	return notes, nil
}

func parseDiscoveryNote(ctx context.Context, f okfFile, inventory bool) (discoveryNote, error) {
	n := discoveryNote{
		Ref: f.Ref, Readiness: f.Readiness, Reason: f.ExcludedReason, Eligible: f.ExcludedReason == "", Unavailable: f.Unavailable,
		Selection: f.Selection, Selected: f.Selection.Selected, SkillResource: f.Selection.SkillResource,
	}
	if err := ctx.Err(); err != nil {
		return discoveryNote{}, err
	}
	if f.Unavailable {
		return n, nil
	}
	markdown, err := processing.ParseMemoryMarkdown(ctx, f.Raw)
	if err != nil {
		if errors.Is(err, processing.ErrMemoryInvalid) || (inventory && errors.Is(err, processing.ErrMemoryLimit)) {
			n.Unavailable = true
			return n, nil
		}
		return discoveryNote{}, err
	}
	n.Markdown = markdown
	n.Metadata = document.ParseOKF(f.Ref.Path, f.Raw)
	// Links and citations use only time-independent evidence. Query expiry
	// is assessed separately at the signed first page time.
	n.Evidence = document.AssessOKF(n.Metadata, time.Time{})
	return n, nil
}
