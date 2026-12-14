package daemonconn

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"uuid"

	"go.kenn.io/docbank/internal/api"
	"go.kenn.io/docbank/internal/apiclient"
	"go.kenn.io/docbank/internal/store"
)

// ErrMemoryHoldReleased accompanies the validated original claim when a create
// retry finds that retention has already ended.
var ErrMemoryHoldReleased = errors.New("the Memory hold was already released")

// Older daemons answer an unknown route with a plain 404. A scoped refusal
// from a daemon that knows about holds has a structured problem code.
func memoryHoldRequestError(err error) error {
	if status, _ := ResponseStatus(err); status == http.StatusNotFound {
		if _, ok := ProblemCode(err); !ok {
			return fmt.Errorf("daemon does not support Memory holds: %w", err)
		}
	}
	return err
}

func parseMemoryCollectionID(value string) (uuid.UUID, error) {
	id, err := uuid.Parse(value)
	if err != nil {
		return uuid.UUID{}, fmt.Errorf("parsing Memory collection ID: %w", err)
	}
	return id, nil
}

func validMemoryHoldReceipt(h *store.MemoryHold, collectionID string) bool {
	return h != nil && h.Owner == "vault-operator" && h.Observation.CollectionID == collectionID &&
		store.ValidateMemoryHold(*h) == nil
}

func (c *Connection) CreateMemoryHold(ctx context.Context, req store.MemoryHoldRequest) (store.MemoryHold, error) {
	req.Observation.ObservedAt = req.Observation.ObservedAt.UTC()
	if err := store.ValidateMemoryHoldRequest(req); err != nil {
		return store.MemoryHold{}, err
	}
	collection, err := parseMemoryCollectionID(req.Observation.CollectionID)
	if err != nil {
		return store.MemoryHold{}, err
	}
	out, err := c.API().CreateMemoryHold(ctx, &apiclient.CreateMemoryHoldRequestOptions{
		PathParams: &apiclient.CreateMemoryHoldPath{CollectionID: collection}, Body: &req,
	})
	if err != nil {
		if status, _ := ResponseStatus(err); status == http.StatusConflict {
			switch code, _ := ProblemCode(err); code {
			case "memory_receipt_unavailable":
				return store.MemoryHold{}, fmt.Errorf("%w: %w", store.ErrMemoryUnavailable, err)
			case "memory_hold_conflict":
				return store.MemoryHold{}, fmt.Errorf("%w: %w", store.ErrMemoryHoldConflict, err)
			}
		}
		return store.MemoryHold{}, memoryHoldRequestError(err)
	}
	if !validMemoryHoldReceipt(out, req.Observation.CollectionID) || out.Key != req.Key ||
		out.Reason != req.Reason || !out.Observation.Equal(req.Observation) {
		return store.MemoryHold{}, &responseDecodeError{err: errors.New("invalid Memory hold creation receipt")}
	}
	if out.ReleasedAt != nil {
		return *out, ErrMemoryHoldReleased
	}
	return *out, nil
}

func (c *Connection) ListMemoryHolds(ctx context.Context, collectionID, after string, limit int) (api.MemoryHoldPage, error) {
	return c.listMemoryHolds(ctx, collectionID, after, limit, false)
}

// ListArchiveMemoryHolds explicitly requests archive administration, including
// detached or excluded claims. Ordinary list requests never escalate to it.
func (c *Connection) ListArchiveMemoryHolds(ctx context.Context, collectionID, after string, limit int) (api.MemoryHoldPage, error) {
	return c.listMemoryHolds(ctx, collectionID, after, limit, true)
}

func (c *Connection) listMemoryHolds(ctx context.Context, collectionID, after string, limit int, archiveAdmin bool) (api.MemoryHoldPage, error) {
	if limit == 0 {
		limit = 100
	}
	if !validUUIDv4(collectionID) || limit < 1 || limit > 250 || after != "" && !validUUIDv4(after) {
		return api.MemoryHoldPage{}, errors.New("invalid Memory hold page request")
	}
	collection, err := parseMemoryCollectionID(collectionID)
	if err != nil {
		return api.MemoryHoldPage{}, err
	}
	var cursorID *uuid.UUID
	if after != "" {
		cursor, err := uuid.Parse(after)
		if err != nil {
			return api.MemoryHoldPage{}, fmt.Errorf("parsing Memory hold cursor: %w", err)
		}
		cursorID = &cursor
	}
	var out *api.MemoryHoldPage
	if archiveAdmin {
		out, err = c.API().ListArchiveMemoryHolds(ctx, &apiclient.ListArchiveMemoryHoldsRequestOptions{
			PathParams: &apiclient.ListArchiveMemoryHoldsPath{CollectionID: collection},
			Query:      &apiclient.ListArchiveMemoryHoldsQuery{After: cursorID, Limit: new(int64(limit))},
		})
	} else {
		out, err = c.API().ListMemoryHolds(ctx, &apiclient.ListMemoryHoldsRequestOptions{
			PathParams: &apiclient.ListMemoryHoldsPath{CollectionID: collection},
			Query:      &apiclient.ListMemoryHoldsQuery{After: cursorID, Limit: new(int64(limit))},
		})
	}
	if err != nil {
		return api.MemoryHoldPage{}, memoryHoldRequestError(err)
	}
	if out == nil || out.Items == nil || len(out.Items) > limit {
		return api.MemoryHoldPage{}, errors.New("invalid Memory hold page")
	}
	previous := after
	for i := range out.Items {
		h := &out.Items[i]
		if !validMemoryHoldReceipt(h, collectionID) || h.ID <= previous ||
			h.Observation.VaultID != out.Items[0].Observation.VaultID {
			return api.MemoryHoldPage{}, errors.New("invalid Memory hold list entry")
		}
		previous = h.ID
	}
	if len(out.Items) == limit && out.NextAfter != previous || len(out.Items) < limit && out.NextAfter != "" {
		return api.MemoryHoldPage{}, errors.New("invalid Memory hold continuation")
	}
	return *out, nil
}

func (c *Connection) ReleaseMemoryHold(ctx context.Context, collectionID, id string) (store.MemoryHold, error) {
	return c.releaseMemoryHold(ctx, collectionID, id, false)
}

// ReleaseArchiveMemoryHold requires an explicit archive administrator request.
func (c *Connection) ReleaseArchiveMemoryHold(ctx context.Context, collectionID, id string) (store.MemoryHold, error) {
	return c.releaseMemoryHold(ctx, collectionID, id, true)
}

func (c *Connection) releaseMemoryHold(ctx context.Context, collectionID, id string, archiveAdmin bool) (store.MemoryHold, error) {
	if !validUUIDv4(collectionID) || !validUUIDv4(id) {
		return store.MemoryHold{}, errors.New("invalid Memory hold release identity")
	}
	collection, err := parseMemoryCollectionID(collectionID)
	if err != nil {
		return store.MemoryHold{}, err
	}
	hold, err := uuid.Parse(id)
	if err != nil {
		return store.MemoryHold{}, fmt.Errorf("parsing Memory hold ID: %w", err)
	}
	var out *store.MemoryHold
	if archiveAdmin {
		out, err = c.API().ReleaseArchiveMemoryHold(ctx, &apiclient.ReleaseArchiveMemoryHoldRequestOptions{
			PathParams: &apiclient.ReleaseArchiveMemoryHoldPath{CollectionID: collection, HoldID: hold},
		})
	} else {
		out, err = c.API().ReleaseMemoryHold(ctx, &apiclient.ReleaseMemoryHoldRequestOptions{
			PathParams: &apiclient.ReleaseMemoryHoldPath{CollectionID: collection, HoldID: hold},
		})
	}
	if err != nil {
		return store.MemoryHold{}, memoryHoldRequestError(err)
	}
	if !validMemoryHoldReceipt(out, collectionID) || out.ID != id || out.ReleasedAt == nil {
		return store.MemoryHold{}, &responseDecodeError{err: errors.New("invalid Memory hold release receipt")}
	}
	return *out, nil
}
