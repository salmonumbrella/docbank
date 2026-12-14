package daemonconn

import (
	"context"
	"encoding/json/v2"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/doordash-oss/oapi-codegen-dd/v3/pkg/runtime"

	"go.kenn.io/docbank/internal/api"
	"go.kenn.io/docbank/internal/apiclient"
	"go.kenn.io/docbank/internal/canonical"
	"go.kenn.io/docbank/internal/store"
)

func decodeWatchWait(body io.Reader, vault, watch string, q api.WatchedSourceWaitRequest) (api.WatchedSourceWait, error) {
	var empty api.WatchedSourceWait
	const limit = 64 << 10
	data, err := io.ReadAll(io.LimitReader(body, limit+1))
	if err != nil {
		return empty, err
	}
	if len(data) > limit {
		return empty, errors.New("oversized watch wait receipt")
	}
	var wire struct {
		api.WatchedSourceWait

		Schema string `json:"$schema,omitzero"`
	}
	if err := json.Unmarshal(data, &wire, json.RejectUnknownMembers(true)); err != nil {
		return empty, &responseDecodeError{err: err}
	}
	r := wire.WatchedSourceWait
	if r.Watch != watch || r.Path != q.Path || r.ExpectedSHA256 != q.SHA256 {
		return empty, errors.New("daemon returned mismatched watch wait receipt")
	}
	if r.Outcome == "accepted" {
		at, err := time.Parse(time.RFC3339Nano, r.ObservedAt)
		if err != nil || at.IsZero() || at.UTC().Format(time.RFC3339Nano) != r.ObservedAt ||
			r.VaultID != vault || r.CollectionID != q.CollectionID || !validUUIDv4(r.LineageID) ||
			r.NodeID <= 0 || !validUUIDv4(r.ContentVersionID) || r.SHA256 != q.SHA256 ||
			r.Size == nil || *r.Size < 0 || r.IsCurrent == nil || r.Indexing == nil || r.ObservedSHA256 != "" || r.ObservedSize != nil {
			return empty, errors.New("daemon returned invalid watch acceptance")
		}
		switch r.Indexing.Lexical {
		case "ready", "pending", "partial", "not_indexed", "not_current":
		default:
			return empty, errors.New("daemon returned invalid lexical readiness")
		}
		if *r.IsCurrent == (r.Indexing.Lexical == "not_current") {
			return empty, errors.New("daemon returned inconsistent lexical readiness")
		}
		return r, nil
	}
	// A failure can contain only the echoed request and, for a stable
	// mismatch, both observed fields. Never forward a stray version.
	allowed := api.WatchedSourceWait{Outcome: r.Outcome, Watch: watch, Path: q.Path, ExpectedSHA256: q.SHA256}
	switch r.Outcome {
	case "source_changed":
		if r.ObservedSHA256 != "" || r.ObservedSize != nil {
			if !canonical.IsSHA256Hex(r.ObservedSHA256) || r.ObservedSHA256 == q.SHA256 || r.ObservedSize == nil || *r.ObservedSize < 0 {
				return empty, errors.New("daemon returned invalid observed bytes")
			}
			allowed.ObservedSHA256, allowed.ObservedSize = r.ObservedSHA256, r.ObservedSize
		}
	case "unobserved", "source_missing", "source_retired", "inaccessible", "unavailable", "timeout":
	default:
		return empty, errors.New("daemon returned unknown watch outcome")
	}
	if r != allowed {
		return empty, errors.New("daemon returned evidence on watch failure")
	}
	return r, nil
}

// PreviewMemoryWatch obtains a proposal without editing the watch configuration.
func (c *Connection) PreviewMemoryWatch(ctx context.Context, watch string) (api.MemoryWatchPreview, error) {
	result, err := c.API().PreviewMemoryWatch(ctx, &apiclient.PreviewMemoryWatchRequestOptions{
		PathParams: &apiclient.PreviewMemoryWatchPath{Name: watch},
	})
	if err != nil {
		return api.MemoryWatchPreview{}, err
	}
	id, generation, ok := strings.Cut(result.Activation, ":")
	switch result.Action {
	case "enroll", "resume", "narrow", "reattach":
	default:
		return api.MemoryWatchPreview{}, errors.New("daemon returned an invalid Memory preview action")
	}
	if !ok || !validUUIDv4(id) || result.CollectionID != id || result.Destination == "" || !canonical.IsSHA256Hex(generation) || result.Retention == "" ||
		result.EntryLimit <= 0 || result.EntryUnits < 1 || result.PollingExpected != (result.EntryUnits > result.EntryLimit) {
		return api.MemoryWatchPreview{}, errors.New("daemon returned an invalid Memory preview")
	}
	return *result, nil
}

// WaitWatchedSource pins the watch alias before the mutating request and
// rejects evidence that does not identify the selected vault and exact save.
func (c *Connection) WaitWatchedSource(ctx context.Context, watch, ref, hash string, timeoutSeconds int64) (api.WatchedSourceWait, error) {
	var empty api.WatchedSourceWait
	if watch == "" || !api.ValidMemorySourceRef(ref) || !canonical.IsSHA256Hex(hash) || timeoutSeconds < 0 || timeoutSeconds > 50 {
		return empty, errors.New("invalid watch wait arguments")
	}
	identity, err := c.API().VaultIdentity(ctx)
	if err != nil {
		return empty, err
	}
	if !validUUIDv4(identity.VaultID) {
		return empty, errors.New("invalid watch vault identity")
	}
	watches, err := c.API().ListWatchedInboxes(ctx)
	if err != nil {
		return empty, err
	}
	var collectionID string
	for _, item := range watches.Items {
		if item.Name != watch {
			continue
		}
		if item.CollectionID == "" || item.CaptureMode == "preview" || item.CaptureMode == "suspended" {
			return empty, store.ErrNotFound
		}
		if collectionID != "" || !validUUIDv4(item.CollectionID) {
			return empty, errors.New("watch does not identify one enrolled Memory collection")
		}
		collectionID = item.CollectionID
	}
	if collectionID == "" {
		return empty, store.ErrNotFound
	}
	q := api.WatchedSourceWaitRequest{CollectionID: collectionID, Path: ref, SHA256: hash, TimeoutSeconds: &timeoutSeconds}
	var resp *http.Response
	_, err = c.apiWithResponse(&resp).WaitWatchedSource(runtime.WithStreamingResponse(ctx), &apiclient.WaitWatchedSourceRequestOptions{
		PathParams: &apiclient.WaitWatchedSourcePath{Name: watch}, Body: &q,
	})
	if err != nil {
		return empty, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return empty, errors.New("unexpected watch wait status")
	}
	return decodeWatchWait(resp.Body, identity.VaultID, watch, q)
}
