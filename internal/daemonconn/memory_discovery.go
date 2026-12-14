package daemonconn

import (
	"context"
	"encoding/json/v2"
	"errors"
	"net/http"

	"github.com/doordash-oss/oapi-codegen-dd/v3/pkg/runtime"

	"go.kenn.io/docbank/internal/apiclient"
	"go.kenn.io/docbank/internal/store"
)

// Each generated operation streams into the same strict decoder as original
// reads, with a larger page budget. Check the vault before exposing any row.
func (c *Connection) readDiscovery(ctx context.Context, q interface{ Validate() error }, wire any, post func(context.Context, *apiclient.Client) error) (string, error) {
	if err := q.Validate(); err != nil {
		return "", err
	}
	body, err := json.Marshal(q)
	if err != nil || len(body) > 16<<10 {
		return "", errors.New("invalid or oversized Memory discovery request")
	}
	// Ensure already refuses redirects. Apply the same boundary to supplied
	// clients without changing the shared client or its pinned transport.
	local, hc := *c, *c.hc
	hc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	local.hc = &hc
	vault, err := local.memoryVaultID(ctx)
	if err != nil {
		return "", err
	}
	var response *http.Response
	if err := post(runtime.WithStreamingResponse(ctx), local.memoryAPI(&response)); err != nil {
		return "", discoveryProblem(err)
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		return "", invalidMemoryResponse()
	}
	if err := decodeCitationResponse(response, wire, 1<<20); err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", invalidMemoryResponse()
	}
	return vault, ctx.Err()
}

// Never repeat a daemon's free-form problem text, which can include paths.
func discoveryProblem(err error) error {
	status, ok := ResponseStatus(err)
	if !ok {
		return memoryDiscoveryError(err)
	}
	code, _ := ProblemCode(err)
	var cause error
	switch {
	case status == 404 && code != "memory_unavailable":
		code = "memory_unsupported"
		cause = errors.New("daemon does not support Memory discovery")
	case status == 503 && code == "memory_pending":
		cause = store.ErrMemoryUnknown
	case status == 410 && code == "memory_missing":
		cause = store.ErrMemoryMissing
	case status == 413 || status == 422 && code == "memory_limit":
		code = "memory_limit"
		cause = errors.New("memory discovery exceeds the size limit")
	case status == 422 && code == "memory_invalid":
		cause = errors.New("invalid Memory discovery selector")
	case status == 500 && code == "memory_integrity":
		cause = errors.New("could not verify the Memory source")
	case status == 408 && code == "memory_canceled":
		cause = context.Canceled
	case status == 504 && code == "memory_timeout":
		cause = context.DeadlineExceeded
	default:
		return memoryDiscoveryError(err)
	}
	return &responseError{status: status, err: &problemError{code: code, err: cause}}
}

func validDiscoveryPage(limit, rows int, cursor, next string, truncated bool) bool {
	if limit == 0 {
		limit = 20
	}
	return rows <= limit && truncated == (next != "") && (next == "" ||
		rows == limit && next != cursor && len(next) <= 16<<10 && memoryCursorEnvelope.MatchString(next))
}

func indexedDiscoveryReadiness(s string) bool {
	return s == "ready" || s == "pending" || s == "partial"
}
