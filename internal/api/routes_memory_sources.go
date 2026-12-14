package api

import (
	"context"
	"crypto/sha256"
	"encoding/json/v2"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/danielgtaylor/huma/v2"

	"go.kenn.io/docbank/internal/store"
)

// MemoryCollectionRef identifies an enrolled collection without exposing the
// watch name, local root, or archive destination.
type MemoryCollectionRef struct {
	VaultID      string `json:"vault_id"`
	CollectionID string `json:"collection_id"`
}

type MemoryCollectionPage struct {
	Items []MemoryCollectionRef `json:"items"`
}

type MemorySource struct {
	store.MemoryObservation

	OKF       *MemoryOKFAnnotation `json:"okf,omitempty"`
	Readiness string               `json:"readiness" enum:"ready,partial,pending,not_indexed"`
	Snippet   string               `json:"snippet,omitzero"`
}

// MemorySourcePage separates the last complete scan from the time each
// individual source was observed. Neither timestamp promises writer sync.
type MemorySourcePage struct {
	Items        []MemorySource `json:"items"`
	CompleteAsOf time.Time      `json:"complete_as_of"`
	CaptureMode  string         `json:"capture_mode"`
	Total        int            `json:"total"`
	Next         string         `json:"next,omitzero"`
}

type memoryCollectionsInput struct{}

func (*memoryCollectionsInput) Resolve(ctx huma.Context) []error {
	if ctx.URL().RawQuery != "" {
		return []error{NewError(http.StatusUnprocessableEntity, "validation", "Memory collection discovery takes no query parameters")}
	}
	return nil
}

type memorySourcesInput struct {
	CollectionID string `path:"collection_id" format:"uuid"`
	Q            string `query:"q" maxLength:"8192" doc:"Search accepted text. Omit to list all current sources."`
	Folder       string `query:"folder" maxLength:"16384" doc:"With q, search below this case-sensitive collection-relative folder. One trailing slash is optional."`
	Limit        int    `query:"limit" default:"20" minimum:"1" maximum:"100"`
	Cursor       string `query:"cursor" maxLength:"32768" doc:"Next from a page with the same collection, query, folder and limit."`
}

// NormalizeMemorySearchFolder validates an explicitly supplied search folder.
// Only omission selects the whole collection.
func NormalizeMemorySearchFolder(raw string) (string, bool) {
	folder := strings.TrimSuffix(raw, "/")
	if utf8.RuneCountInString(raw) > 16<<10 || strings.TrimSpace(folder) == "" || !ValidMemorySourceRef(folder) ||
		strings.HasPrefix(folder, ".") || strings.Contains(folder, "/.") {
		return "", false
	}
	return folder, true
}

// Resolve distinguishes an omitted search from an empty one. Huma takes a
// single value per scalar, so check the original query before using defaults.
func (in *memorySourcesInput) Resolve(ctx huma.Context) []error {
	values, err := url.ParseQuery(ctx.URL().RawQuery)
	invalid := func() []error {
		return []error{NewError(http.StatusUnprocessableEntity, "validation", "Invalid Memory source query")}
	}
	if err != nil {
		return invalid()
	}
	for name, v := range values {
		if len(v) != 1 || strings.TrimSpace(v[0]) == "" {
			return invalid()
		}
		switch name {
		case "q":
			if !utf8.ValidString(in.Q) || strings.ContainsRune(in.Q, 0) {
				return invalid()
			}
		case "folder":
			folder, ok := NormalizeMemorySearchFolder(v[0])
			if !ok || in.Q == "" {
				return invalid()
			}
			in.Folder = folder
		case packageLimitParameter:
			if n, err := strconv.Atoi(v[0]); err != nil || n != in.Limit {
				return invalid()
			}
		case "cursor":
			// The envelope is verified only after authorizing the collection.
		default:
			return invalid()
		}
	}
	return nil
}

func registerMemorySourceRoutes(api huma.API, d Deps, service *documentQueryService) {
	const collections = "/api/v1/memory/collections"
	type collectionOutput struct {
		CacheControl string `header:"Cache-Control"`
		Body         MemoryCollectionPage
	}
	huma.Register(api, huma.Operation{
		OperationID: "listMemoryCollections", Method: http.MethodGet, Path: collections,
		Summary: "List enrolled Memory collections in this vault", Errors: []int{401, 422},
	}, func(ctx context.Context, _ *memoryCollectionsInput) (*collectionOutput, error) {
		items := make([]MemoryCollectionRef, 0, len(d.MemoryWatches))
		for _, w := range d.MemoryWatches {
			if w == nil || w.MemoryCollectionID() == "" {
				continue
			}
			scope, err := resolveMemoryScope(ctx, d, w.MemoryCollectionID())
			if errors.Is(err, errMemoryCollectionUnavailable) {
				continue
			}
			if err != nil {
				return nil, err
			}
			items = append(items, MemoryCollectionRef{VaultID: scope.VaultID, CollectionID: scope.CollectionID})
		}
		slices.SortFunc(items, func(a, b MemoryCollectionRef) int {
			return strings.Compare(a.CollectionID, b.CollectionID)
		})
		return &collectionOutput{CacheControl: missLogCacheControlNoStore, Body: MemoryCollectionPage{Items: items}}, nil
	})

	type sourceOutput struct {
		CacheControl string `header:"Cache-Control"`
		Body         MemorySourcePage
	}
	huma.Register(api, huma.Operation{
		OperationID: "listMemorySources", Method: http.MethodGet, Path: collections + "/{collection_id}/sources",
		Summary: "List or search current accepted sources in one Memory collection",
		Errors:  []int{401, 404, 409, 422, 503},
	}, func(ctx context.Context, in *memorySourcesInput) (*sourceOutput, error) {
		page, err := service.memorySources(ctx, d, in)
		if err != nil {
			return nil, err
		}
		return &sourceOutput{CacheControl: missLogCacheControlNoStore, Body: page}, nil
	})
}

var errMemoryCollectionUnavailable = NewError(http.StatusNotFound, "memory_unavailable", "Memory collection unavailable")

// resolveMemoryScope establishes permission independently of scan health.
// Neither a restored catalog binding nor a preview handle grants live access.
func resolveMemoryScope(ctx context.Context, d Deps, collectionID string) (store.MemoryScope, error) {
	for _, cfg := range d.Cfg.Watches {
		if !strings.HasPrefix(cfg.Memory, collectionID+":") {
			continue
		}
		w := activeMemoryWatch(d, cfg.Name, collectionID)
		if w == nil {
			continue
		}
		c, policy, err := d.Store.MemoryCollectionByWatch(ctx, cfg.Name)
		if err != nil {
			return store.MemoryScope{}, memorySourceError(err)
		}
		if c.CollectionID != collectionID || c.VaultID != d.Store.VaultID() ||
			cfg.Memory != c.CollectionID+":"+c.Generation || policy.RootWitness == "" ||
			!sameMemoryRules(cfg.Exclude, policy.Exclude) || !sameMemoryRules(cfg.EffectiveExcludePatterns(), policy.ExcludePatterns) {
			return store.MemoryScope{}, errMemoryCollectionUnavailable
		}
		// The store suspends Memory acceptance under permanent audit. Check
		// here too, including for collection discovery without a page query.
		status, err := d.Store.AuditStatus(ctx, nil)
		if err != nil {
			return store.MemoryScope{}, memorySourceError(err)
		}
		if status.Enabled {
			return store.MemoryScope{}, errMemoryCollectionUnavailable
		}
		return store.MemoryScope{MemoryCollection: c, Eligible: func(ref string) bool {
			return !w.MemorySuspended() && w.MemoryEligible(ref, false)
		}}, nil
	}
	return store.MemoryScope{}, errMemoryCollectionUnavailable
}

func sameMemoryRules(configured, enrolled []string) bool {
	rules := slices.Clone(configured)
	slices.Sort(rules)
	return slices.Equal(slices.Compact(rules), enrolled)
}

func memorySourceError(err error) error {
	switch {
	case errors.Is(err, store.ErrNotFound), errors.Is(err, store.ErrMemoryBinding),
		errors.Is(err, store.ErrMemoryUnavailable), errors.Is(err, store.ErrAuditMutationUnsupported):
		return errMemoryCollectionUnavailable
	case errors.Is(err, store.ErrMemoryUnknown):
		return NewError(http.StatusServiceUnavailable, "memory_unknown", "Memory scan status unknown")
	case errors.Is(err, store.ErrMemoryStale):
		return NewError(http.StatusConflict, "memory_stale", "Memory page is stale. Restart from the first page.")
	case errors.Is(err, store.ErrInvalidDocumentQuery):
		return NewError(http.StatusUnprocessableEntity, "validation", "Invalid Memory source query")
	default:
		return NewError(http.StatusInternalServerError, "internal", "Cannot read Memory sources")
	}
}

func (service *documentQueryService) memorySources(ctx context.Context, d Deps, in *memorySourcesInput) (MemorySourcePage, error) {
	scope, err := resolveMemoryScope(ctx, d, in.CollectionID)
	if err != nil {
		return MemorySourcePage{}, err
	}
	q := store.MemoryQuery{Text: in.Q, Folder: in.Folder, Limit: in.Limit}
	var epoch string
	if in.Cursor != "" {
		cursor, err := service.decodeMemoryCursor(in, scope)
		if err != nil {
			return MemorySourcePage{}, err
		}
		q.AfterPath, q.AfterLineage, epoch = string(cursor.Path), cursor.Lineage, cursor.Epoch
	}
	result, err := d.Store.MemoryPage(ctx, scope, q)
	if err != nil {
		return MemorySourcePage{}, memorySourceError(err)
	}
	if result.Epoch == "" || result.CompleteAsOf.IsZero() {
		return MemorySourcePage{}, memorySourceError(store.ErrMemoryUnknown)
	}
	if epoch != "" && epoch != result.Epoch {
		return MemorySourcePage{}, memorySourceError(store.ErrMemoryStale)
	}
	page := MemorySourcePage{
		Items: make([]MemorySource, len(result.Items)), Total: result.Total,
		CompleteAsOf: result.CompleteAsOf.UTC(), CaptureMode: d.MemoryWatches[scope.WatchName].CaptureMode(),
	}
	for i, item := range result.Items {
		page.Items[i] = MemorySource{MemoryObservation: item.MemoryObservation, Readiness: item.Readiness, Snippet: item.Snippet}
	}
	if result.More {
		last := page.Items[len(page.Items)-1]
		page.Next, err = service.encodeMemoryCursor(in, scope, last, result.Epoch)
		if err != nil {
			return MemorySourcePage{}, err
		}
	}

	asOf := service.now()
	checkScope := func() error {
		current, err := resolveMemoryScope(ctx, d, in.CollectionID)
		if err != nil {
			return err
		}
		if current.MemoryCollection != scope.MemoryCollection {
			return errMemoryCollectionUnavailable
		}
		return nil
	}
	// A policy change invalidates the whole page, even its totals and cursor.
	if err := checkScope(); err != nil {
		return MemorySourcePage{}, err
	}
	annotationErr := annotateMemoryPage(ctx, d, scope, result.Epoch, page.Items, asOf)
	if err := checkScope(); err != nil {
		return MemorySourcePage{}, err
	}
	if annotationErr != nil {
		return MemorySourcePage{}, memorySourceError(annotationErr)
	}
	for _, item := range page.Items {
		if err := checkOKFCurrent(ctx, d, scope, item.MemoryObservation); err != nil {
			return MemorySourcePage{}, memorySourceError(err)
		}
	}
	if err := checkOKFEpoch(d, scope, result.Epoch); err != nil {
		return MemorySourcePage{}, memorySourceError(err)
	}
	return page, nil
}

func (in *memorySourcesInput) cursorBinding() (string, [sha256.Size]byte) {
	if in.Folder == "" {
		return "memory-sources/v1", sha256.Sum256([]byte(in.Q))
	}
	// The byte count fixes the boundary even when both strings contain slashes.
	key := strconv.Itoa(len(in.Folder)) + ":" + in.Folder + in.Q
	return "memory-sources-folder/v1", sha256.Sum256([]byte(key))
}

// The envelope authenticates but does not encrypt. Keep raw searches,
// watch names and host paths out of the payload.
type memorySourceCursor struct {
	Purpose    string            `json:"purpose"`
	IssuedAt   int64             `json:"iat"`
	Vault      string            `json:"vault"`
	Collection string            `json:"collection"`
	Generation string            `json:"generation"`
	QueryHash  [sha256.Size]byte `json:"query"`
	Limit      int               `json:"limit"`
	Epoch      string            `json:"epoch"`
	Path       []byte            `json:"path"`
	Lineage    string            `json:"lineage"`
}

func (service *documentQueryService) encodeMemoryCursor(in *memorySourcesInput, scope store.MemoryScope, last MemorySource, epoch string) (string, error) {
	purpose, hash := in.cursorBinding()
	payload, err := json.Marshal(memorySourceCursor{
		Purpose: purpose, IssuedAt: service.now().Unix(),
		Vault: scope.VaultID, Collection: scope.CollectionID, Generation: scope.Generation,
		QueryHash: hash, Limit: in.Limit, Epoch: epoch,
		Path: []byte(last.Path), Lineage: last.LineageID,
	})
	if err != nil {
		return "", memorySourceError(err)
	}
	raw := service.signCursorEnvelope(payload)
	if len(raw) > MaxDocumentCursorBytes {
		return "", NewError(http.StatusInternalServerError, "internal", "Memory cursor exceeds the size limit")
	}
	return raw, nil
}

func (service *documentQueryService) decodeMemoryCursor(in *memorySourcesInput, scope store.MemoryScope) (memorySourceCursor, error) {
	var cursor memorySourceCursor
	purpose, hash := in.cursorBinding()
	payload, err := service.verifyCursorEnvelope(in.Cursor)
	if err != nil || json.Unmarshal(payload, &cursor, json.RejectUnknownMembers(true)) != nil ||
		cursor.Purpose != purpose || cursor.Vault != scope.VaultID || cursor.Collection != scope.CollectionID ||
		cursor.QueryHash != hash || cursor.Limit != in.Limit ||
		cursor.Epoch == "" || cursor.Lineage == "" || !ValidMemorySourceRef(string(cursor.Path)) ||
		in.Folder != "" && !strings.HasPrefix(string(cursor.Path), in.Folder+"/") {
		return memorySourceCursor{}, NewError(http.StatusUnprocessableEntity, "validation", "Invalid Memory cursor")
	}
	now, issued := service.now(), time.Unix(cursor.IssuedAt, 0)
	if cursor.Generation != scope.Generation || now.Before(issued) || !now.Before(issued.Add(documentCursorTTL)) || !scope.Eligible(string(cursor.Path)) {
		return memorySourceCursor{}, memorySourceError(store.ErrMemoryStale)
	}
	return cursor, nil
}
