package api

import (
	"context"
	"encoding/json/v2"
	"errors"
	"io/fs"
	"net/http"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"go.kenn.io/docbank/internal/canonical"
	"go.kenn.io/docbank/internal/ingest"
	"go.kenn.io/docbank/internal/store"
)

func activeMemoryWatch(d Deps, name, collectionID string) *ingest.Watcher {
	w := d.MemoryWatches[name]
	if w == nil || w.MemorySuspended() || collectionID == "" || w.MemoryCollectionID() != collectionID || w.MemoryVaultID() != d.Store.VaultID() {
		return nil
	}
	for _, cfg := range d.Cfg.Watches {
		if cfg.Name == name && strings.HasPrefix(cfg.Memory, collectionID+":") && cfg.ValidateMemory() == nil {
			return w
		}
	}
	return nil
}

func memoryWatchNotFound() error {
	return NewError(http.StatusNotFound, "memory_watch_unavailable", "Memory watch unavailable")
}

func registerMemoryWatchRoutes(api huma.API, d Deps) {
	type previewOutput struct {
		CacheControl string `header:"Cache-Control"`
		Body         MemoryWatchPreview
	}
	huma.Register(api, huma.Operation{
		OperationID: "previewMemoryWatch", Method: http.MethodGet, Path: "/api/v1/memory/watches/{name}/preview",
		Summary: "Preview a local Markdown watch before enrollment",
		Errors:  []int{401, 403, 404, 409},
	}, func(ctx context.Context, in *struct {
		Name string `path:"name"`
	}) (*previewOutput, error) {
		if err := requireLoopbackPeer(ctx, "Preview a Memory watch on the computer running Docbank"); err != nil {
			return nil, err
		}
		w := d.MemoryWatches[in.Name]
		if w == nil || (!w.MemorySuspended() && w.CaptureMode() != "preview") || w.MemoryVaultID() != d.Store.VaultID() {
			return nil, memoryWatchNotFound()
		}
		preview, err := w.PreviewMemory(ctx)
		if err != nil {
			return nil, NewError(http.StatusConflict, "memory_preview_failed", "Cannot safely preview this watch. Check the source and watch configuration.")
		}
		return &previewOutput{CacheControl: missLogCacheControlNoStore, Body: MemoryWatchPreview(preview)}, nil
	})

	type waitOutput struct {
		CacheControl string `header:"Cache-Control"`
		Body         WatchedSourceWait
	}
	huma.Register(api, huma.Operation{
		OperationID: "waitWatchedSource", Method: http.MethodPost, Path: "/api/v1/memory/watches/{name}/wait",
		Summary: "Check one Memory source and capture the expected bytes", MaxBodyBytes: 32 << 10,
		Errors: []int{401, 403, 404, 413, 422, 503},
	}, func(ctx context.Context, in *struct {
		Name    string `path:"name"`
		Body    WatchedSourceWaitRequest
		RawBody []byte
	}) (*waitOutput, error) {
		var q WatchedSourceWaitRequest
		if err := json.Unmarshal(in.RawBody, &q, json.RejectUnknownMembers(true)); err != nil ||
			canonical.ValidateUUIDv4(q.CollectionID) != nil || !canonical.IsSHA256Hex(q.SHA256) ||
			!ValidMemorySourceRef(q.Path) || q.TimeoutSeconds != nil && (*q.TimeoutSeconds < 0 || *q.TimeoutSeconds > 50) {
			return nil, NewError(422, "invalid_watch_wait", "Invalid Memory watch wait request")
		}
		w := activeMemoryWatch(d, in.Name, q.CollectionID)
		if w == nil || !w.MemoryEligible(q.Path, false) {
			return nil, memoryWatchNotFound()
		}
		// The live runner owns serialization and its mutation gate. Do not hold a
		// second gate while queued behind a scan or waiting for the writer.
		bounded, cancel := context.WithTimeout(ctx, watchWaitBudget(q.TimeoutSeconds))
		defer cancel()
		r, obs, err := waitMemoryCheckpoint(bounded, in.Name, q, w.Checkpoint, w.MemoryCheckpointChanged)
		if errors.Is(err, ingest.ErrMemoryStopped) {
			return nil, NewError(http.StatusServiceUnavailable, "memory_watch_stopped", "Memory watch stopped. Retry when the runner is available.")
		}
		if err != nil {
			d.Logger.ErrorContext(ctx, "Memory checkpoint failed", "watch", in.Name, "error", err)
			return nil, NewError(http.StatusInternalServerError, "internal", "Cannot checkpoint this Memory source.")
		}
		if r.Outcome == "accepted" {
			if obs.CollectionID != q.CollectionID || obs.VaultID != d.Store.VaultID() || obs.Path != q.Path || obs.SHA256 != q.SHA256 {
				return nil, memoryWatchNotFound()
			}
			current, lexical, err := d.Store.MemoryReadiness(bounded, obs)
			deadline, _ := bounded.Deadline()
			if bounded.Err() != nil || !time.Now().Before(deadline) {
				r.Outcome = "timeout"
			} else if errors.Is(err, store.ErrMemoryUnavailable) {
				r.Outcome = "unavailable"
			} else if err != nil {
				d.Logger.ErrorContext(ctx, "Memory readiness lookup failed", "watch", in.Name, "error", err)
				return nil, NewError(http.StatusServiceUnavailable, "memory_readiness_failed", "Cannot verify indexing status. Retry with the same digest.")
			} else {
				r.CollectionID, r.VaultID, r.LineageID = obs.CollectionID, obs.VaultID, obs.LineageID
				r.NodeID, r.ContentVersionID, r.SHA256 = obs.NodeID, obs.ContentVersionID, obs.SHA256
				r.Size, r.IsCurrent = &obs.Size, &current
				r.ObservedAt = obs.ObservedAt.UTC().Format(time.RFC3339Nano)
				r.Indexing = &WatchedSourceIndexing{Lexical: lexical}
			}
		}
		return &waitOutput{CacheControl: missLogCacheControlNoStore, Body: r}, nil
	})
}

// ValidMemorySourceRef checks a slash-separated relative path on every platform.
// Memory also disallows volume and UNC syntax.
func ValidMemorySourceRef(ref string) bool {
	return fs.ValidPath(ref) && ref != "." && !strings.ContainsAny(ref, "\\:\x00")
}

func watchWaitBudget(seconds *int64) time.Duration {
	if seconds == nil {
		return 30 * time.Second
	}
	if *seconds == 0 {
		return 50 * time.Second
	}
	return time.Duration(*seconds) * time.Second
}

type memoryCheckpoint func(context.Context, string, string) (store.MemoryObservation, error)

func waitMemoryCheckpoint(ctx context.Context, watch string, q WatchedSourceWaitRequest, checkpoint memoryCheckpoint, changed func(context.Context, string) bool) (WatchedSourceWait, store.MemoryObservation, error) {
	ctx, cancel := context.WithTimeout(ctx, watchWaitBudget(q.TimeoutSeconds))
	defer cancel()
	deadline, _ := ctx.Deadline()
	// Leave room for a final forced read. A metadata match never attests bytes.
	finalAt := deadline.Add(-min(time.Second/4, time.Until(deadline)/4))
	once := q.TimeoutSeconds != nil && *q.TimeoutSeconds == 0
	base := WatchedSourceWait{Watch: watch, Path: q.Path, ExpectedSHA256: q.SHA256, Outcome: "timeout"}
	var empty store.MemoryObservation
	delay := 250 * time.Millisecond
	for ctx.Err() == nil && time.Now().Before(deadline) {
		final := once || !time.Now().Before(finalAt)
		obs, err := checkpoint(ctx, q.Path, q.SHA256)
		if ctx.Err() != nil || !time.Now().Before(deadline) {
			break
		}
		r := base
		switch {
		case err == nil:
			r.Outcome = "accepted"
			return r, obs, nil
		case errors.Is(err, ingest.ErrMemoryDifferent):
			r.Outcome = "source_changed"
			if mismatch, ok := errors.AsType[*ingest.MemoryMismatchError](err); ok && mismatch.SHA256 != q.SHA256 && canonical.IsSHA256Hex(mismatch.SHA256) && mismatch.Size >= 0 {
				r.ObservedSHA256, r.ObservedSize = mismatch.SHA256, &mismatch.Size
			}
		case errors.Is(err, ingest.ErrMemoryMissing):
			r.Outcome = "source_missing"
		case errors.Is(err, ingest.ErrMemoryUnobserved):
			r.Outcome = "unobserved"
		case errors.Is(err, ingest.ErrMemoryRetired):
			r.Outcome = "source_retired"
			return r, empty, nil
		case errors.Is(err, ingest.ErrMemoryUnavailable):
			r.Outcome = "unavailable"
			return r, empty, nil
		case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
			return base, empty, nil
		case errors.Is(err, ingest.ErrMemoryInaccessible):
			r.Outcome = "inaccessible"
			return r, empty, nil
		default:
			return WatchedSourceWait{}, empty, err
		}
		if final || !time.Now().Before(finalAt) {
			return r, empty, nil
		}
		rehashAt := time.Now().Add(2 * time.Second)
		for {
			select {
			case <-ctx.Done():
				return base, empty, nil
			case <-time.After(min(delay, time.Until(finalAt), time.Until(rehashAt))):
			}
			delay = min(delay*2, time.Second)
			if !time.Now().Before(finalAt) || !time.Now().Before(rehashAt) || changed(ctx, q.Path) {
				break
			}
		}
	}
	return base, empty, nil
}
