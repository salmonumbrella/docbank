package api

import (
	"context"
	"encoding/json/v2"
	"errors"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"go.kenn.io/docbank/internal/store"
)

type MemoryHoldPage struct {
	Items     []store.MemoryHold `json:"items"`
	NextAfter string             `json:"next_after"`
}

func memoryHoldScope(ctx context.Context, d Deps, collectionID string, archiveAdmin bool) (store.MemoryHoldScope, error) {
	// Browser sessions act for the same operator on eligible collections only.
	// Detached archive administration still requires the loopback master key.
	if ctx.Value(authenticationContextKey{}) != "master" && (archiveAdmin || !browserSessionRequest(ctx)) {
		return store.MemoryHoldScope{}, FromStoreError(store.ErrNotFound)
	}
	scope := store.MemoryHoldScope{VaultID: d.Store.VaultID(), CollectionID: collectionID, Owner: "vault-operator"}
	if archiveAdmin {
		if !isLoopbackContext(ctx) {
			return store.MemoryHoldScope{}, FromStoreError(store.ErrNotFound)
		}
		scope.ArchiveAdmin = true
		return scope, nil
	}
	for name := range d.MemoryWatches {
		if w := activeMemoryWatch(d, name, collectionID); w != nil {
			scope.Eligible = func(ref string) bool {
				return !w.MemorySuspended() && w.MemoryEligible(ref, false)
			}
			return scope, nil
		}
	}
	return store.MemoryHoldScope{}, FromStoreError(store.ErrNotFound)
}

func memoryHoldError(err error) error {
	switch {
	case errors.Is(err, store.ErrNotFound), errors.Is(err, store.ErrMemoryUnavailable):
		return FromStoreError(store.ErrNotFound)
	case errors.Is(err, store.ErrInvalidMemoryHold):
		return NewError(http.StatusUnprocessableEntity, "validation", "invalid Memory hold request")
	case errors.Is(err, store.ErrMemoryHoldConflict):
		return NewError(http.StatusConflict, "memory_hold_conflict", "this key already identifies a different Memory hold request")
	default:
		return FromStoreError(err)
	}
}

func registerMemoryHoldRoutes(api huma.API, d Deps, g *gate) {
	const holds = "/api/v1/memory/collections/{collection_id}/holds"
	type holdOutput struct {
		CacheControl string `header:"Cache-Control"`
		Body         store.MemoryHold
	}
	type pageOutput struct {
		CacheControl string `header:"Cache-Control"`
		Body         MemoryHoldPage
	}
	huma.Register(api, huma.Operation{
		OperationID: "createMemoryHold", Method: http.MethodPost, Path: holds,
		Summary: "Retain the exact version of an accepted Memory checkpoint", MaxBodyBytes: 64 << 10,
		Errors: []int{401, 404, 409, 413, 422, 503},
	}, func(ctx context.Context, in *struct {
		CollectionID string `path:"collection_id" format:"uuid"`
		Body         store.MemoryHoldRequest
		RawBody      []byte
	}) (*holdOutput, error) {
		var req store.MemoryHoldRequest
		if err := json.Unmarshal(in.RawBody, &req, json.RejectUnknownMembers(true)); err != nil {
			return nil, NewError(http.StatusUnprocessableEntity, "validation", "invalid Memory hold request")
		}
		scope, err := memoryHoldScope(ctx, d, in.CollectionID, false)
		if err != nil {
			return nil, err
		}
		obs := req.Observation
		if obs.CollectionID != in.CollectionID || obs.VaultID != scope.VaultID {
			return nil, FromStoreError(store.ErrNotFound)
		}
		out := holdOutput{CacheControl: missLogCacheControlNoStore}
		err = g.mutate(ctx, func() error {
			hold, err := d.Store.CreateMemoryHold(ctx, scope, req)
			// Only create verifies path eligibility before checking the exact
			// receipt. Never disclose which part of the proof was unavailable.
			if errors.Is(err, store.ErrMemoryUnavailable) {
				return NewError(http.StatusConflict, "memory_receipt_unavailable", "the exact Memory checkpoint could not be verified")
			}
			if err != nil {
				return memoryHoldError(err)
			}
			out.Body = hold
			return nil
		})
		return &out, err
	})

	// Detached or excluded claims remain manageable through explicitly local
	// archive routes. A failed check on a regular route never falls back to them.
	for _, route := range []struct {
		path, listID, releaseID string
		archiveAdmin            bool
	}{
		{holds, "listMemoryHolds", "releaseMemoryHold", false},
		{"/api/v1/memory/archive/collections/{collection_id}/holds", "listArchiveMemoryHolds", "releaseArchiveMemoryHold", true},
	} {
		huma.Register(api, huma.Operation{
			OperationID: route.listID, Method: http.MethodGet, Path: route.path,
			Summary: "List active and released Memory holds in one collection",
			Errors:  []int{401, 404, 422},
		}, func(ctx context.Context, in *struct {
			CollectionID string `path:"collection_id" format:"uuid"`
			After        string `query:"after" format:"uuid"`
			Limit        int    `query:"limit" default:"100" minimum:"1" maximum:"250"`
		}) (*pageOutput, error) {
			scope, err := memoryHoldScope(ctx, d, in.CollectionID, route.archiveAdmin)
			if err != nil {
				return nil, err
			}
			items, err := d.Store.ListMemoryHolds(ctx, scope, in.CollectionID, in.After, in.Limit)
			if err != nil {
				return nil, memoryHoldError(err)
			}
			page := MemoryHoldPage{Items: items}
			if len(items) == in.Limit {
				page.NextAfter = items[len(items)-1].ID
			}
			return &pageOutput{CacheControl: missLogCacheControlNoStore, Body: page}, nil
		})

		huma.Register(api, huma.Operation{
			OperationID: route.releaseID, Method: http.MethodPost, Path: route.path + "/{hold_id}/release",
			Summary: "Release one Memory hold without deleting its version",
			Errors:  []int{401, 404, 409, 422, 503},
		}, func(ctx context.Context, in *struct {
			CollectionID string `path:"collection_id" format:"uuid"`
			HoldID       string `path:"hold_id" format:"uuid"`
		}) (*holdOutput, error) {
			scope, err := memoryHoldScope(ctx, d, in.CollectionID, route.archiveAdmin)
			if err != nil {
				return nil, err
			}
			out := holdOutput{CacheControl: missLogCacheControlNoStore}
			err = g.mutate(ctx, func() error {
				hold, err := d.Store.ReleaseMemoryHold(ctx, scope, in.CollectionID, in.HoldID)
				if err != nil {
					return memoryHoldError(err)
				}
				out.Body = hold
				return nil
			})
			return &out, err
		})
	}
}
