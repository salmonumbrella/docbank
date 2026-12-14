package daemonconn

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"path"
	"strings"

	"github.com/doordash-oss/oapi-codegen-dd/v3/pkg/runtime"

	"go.kenn.io/docbank/document"
	"go.kenn.io/docbank/internal/api"
	"go.kenn.io/docbank/internal/apiclient"
	"go.kenn.io/docbank/internal/store"
)

const okfUnknown = "unknown"

// InspectMemoryBundle keeps the whole report private until the daemon has
// echoed the selection and all receipts belong to the requested scope.
func (c *Connection) InspectMemoryBundle(ctx context.Context, in api.MemoryOKFRequest) (api.MemoryOKFReport, error) {
	var empty api.MemoryOKFReport
	if err := in.Validate(); err != nil {
		return empty, err
	}
	vault, err := c.memoryVaultID(ctx)
	if err != nil {
		return empty, err
	}
	var response *http.Response
	_, err = c.memoryAPI(&response).InspectMemoryBundle(runtime.WithStreamingResponse(ctx), &apiclient.InspectMemoryBundleRequestOptions{Body: &in})
	if err != nil {
		return empty, memoryOKFError(err)
	}
	defer func() { _ = response.Body.Close() }()
	var wire struct {
		api.MemoryOKFReport

		Schema string `json:"$schema,omitzero"`
	}
	// The report may carry a complete base64 index or many authorized rows.
	// The short read page budget is too small for either.
	const maxReportBytes = 64 << 20
	if response.StatusCode != http.StatusOK {
		return empty, invalidMemoryResponse()
	}
	if err := decodeCitationResponse(response, &wire, maxReportBytes); err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return empty, err
		}
		return empty, invalidMemoryResponse()
	}
	if !validOKFReport(in, vault, wire.MemoryOKFReport) {
		return empty, invalidMemoryResponse()
	}
	return wire.MemoryOKFReport, nil
}

// Preserve problem codes and status for CLI/MCP, never a daemon's free text.
func memoryOKFError(err error) error {
	status, ok := ResponseStatus(err)
	if !ok {
		return err
	}
	code, _ := ProblemCode(err)
	var cause error
	switch {
	case status == 404 && code == "memory_unavailable":
		cause = store.ErrMemoryUnavailable
	case status == 404:
		code = "memory_unsupported"
		cause = errors.New("daemon does not support Memory OKF inspection")
	case status == 410 && code == "memory_missing":
		cause = store.ErrMemoryMissing
	case status == 409 && code == "memory_stale":
		cause = store.ErrMemoryStale
	case status == 503 && (code == "memory_pending" || code == "memory_unknown"):
		cause = store.ErrMemoryUnknown
	case status == 413:
		code = "memory_okf_limit"
		cause = errors.New("memory report exceeds the limit. Narrow the folder or select one file")
	case status == 422 && (code == "memory_invalid" || code == "validation"):
		cause = errors.New("invalid Memory inspection selector")
	case status == 408 && code == "memory_canceled":
		cause = context.Canceled
	case status == 504 && code == "memory_timeout":
		cause = context.DeadlineExceeded
	case status == 500 && code == "memory_integrity":
		cause = errors.New("could not verify the Memory source")
	default:
		return &responseError{status: status, err: errors.New("Memory inspection failed: " + http.StatusText(status))}
	}
	return &responseError{status: status, err: &problemError{code: code, err: cause}}
}

func validOKFReport(q api.MemoryOKFRequest, vault string, r api.MemoryOKFReport) bool {
	if r.CollectionID != q.CollectionID || r.Mode != q.Mode || r.Folder != q.Folder || r.Path != q.Path || r.Date != q.Date ||
		r.Profile != "curated" && r.Profile != "base" ||
		!validOKFState(r.BaseState) || !validOKFState(r.ProfileState) ||
		r.Coverage != "complete" && r.Coverage != "partial" ||
		r.Items == nil || r.Logs == nil || len(r.Items) > 4096 || len(r.Logs) > len(r.Items) ||
		r.Inspected < 0 || r.Inspected > len(r.Items) {
		return false
	}
	total := 0
	for _, count := range []int{r.Concepts, r.Plain, r.Skills, r.Reserved, r.Malformed} {
		if count < 0 || count > r.Inspected-total {
			return false
		}
		total += count
	}
	if total != r.Inspected {
		return false
	}
	prefix := ""
	if q.Folder != "" {
		prefix = q.Folder + "/"
	}
	valid := func(o store.MemoryObservation) bool {
		return o.VaultID == vault && validMemoryObservation(o, q.CollectionID) &&
			strings.HasPrefix(o.Path, prefix) && (q.Path == "" || o.Path == q.Path) &&
			(q.Mode != "log" || path.Base(o.Path) == "log.md")
	}
	seen := make(map[string]bool, len(r.Items))
	for i, item := range r.Items {
		if !valid(item.MemoryObservation) || !validMemoryOKF(item.OKF) ||
			seen[item.LineageID] || i > 0 && r.Items[i-1].Path >= item.Path {
			return false
		}
		seen[item.LineageID] = true
	}
	if q.Path != "" && len(r.Items) != 1 {
		return false
	}
	if q.Mode != "log" && (len(r.Logs) != 0 || r.EntryCount != 0 || r.MatchedLogs != 0) {
		return false
	}
	if q.Mode != "navigate" && (r.Origin != "" || r.IndexObservation != nil || len(r.IndexBytes) != 0 || len(r.Paths) != 0 || r.Drift != "") {
		return false
	}
	switch q.Mode {
	case "validate":
		return true
	case "log":
		return validOKFLogs(r)
	case "navigate":
		return validOKFNavigation(r, prefix)
	}
	return false
}

// Sources with matching entries form an ordered subset of inspected logs.
// Compare the entire receipt, including the immutable version, at each match.
func validOKFLogs(r api.MemoryOKFReport) bool {
	count, next := 0, 0
	for _, log := range r.Logs {
		for next < len(r.Items) && r.Items[next].Path < log.Path {
			next++
		}
		if next == len(r.Items) || !log.Equal(r.Items[next].MemoryObservation) || len(log.Entries) == 0 {
			return false
		}
		next++
		last := 0
		for _, entry := range log.Entries {
			if entry.Date != r.Date || entry.Start < last || entry.End <= entry.Start || int64(entry.End) > log.Size {
				return false
			}
			last = entry.End
			count++
		}
	}
	return count == r.EntryCount && count <= 4096 && len(r.Logs) == r.MatchedLogs
}

func validOKFNavigation(r api.MemoryOKFReport, prefix string) bool {
	switch r.Origin {
	case "stored":
		o := r.IndexObservation
		if o == nil || o.Path != prefix+"index.md" || len(r.Paths) != 0 ||
			len(r.Items) != 1 || !o.Equal(r.Items[0].MemoryObservation) ||
			int64(len(r.IndexBytes)) != o.Size || len(r.IndexBytes) > document.MaxTextNavigationBytes ||
			r.Drift != okfUnknown && r.Drift != "none_observed" && r.Drift != "unlisted" {
			return false
		}
		digest := sha256.Sum256(r.IndexBytes)
		return hex.EncodeToString(digest[:]) == o.SHA256
	case "synthesized":
		if r.IndexObservation != nil || len(r.IndexBytes) != 0 || r.Drift != "" || len(r.Paths) > 4096 {
			return false
		}
		next := 0
		for i, name := range r.Paths {
			child, ok := strings.CutPrefix(name, prefix)
			leaf, folder := strings.CutSuffix(child, "/")
			if !ok || !api.ValidMemorySourceRef(leaf) || strings.Contains(leaf, "/") || strings.HasPrefix(leaf, ".") ||
				i > 0 && r.Paths[i-1] >= name {
				return false
			}
			if folder {
				continue
			}
			if leaf == "index.md" || leaf == "log.md" || next == len(r.Items) || r.Items[next].Path != name {
				return false
			}
			next++
		}
		return next == len(r.Items)
	}
	return false
}

func validOKFState(state string) bool {
	return state == "pass" || state == "fail" || state == okfUnknown
}
