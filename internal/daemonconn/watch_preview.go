package daemonconn

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/doordash-oss/oapi-codegen-dd/v3/pkg/runtime"

	"go.kenn.io/docbank/internal/api"
	"go.kenn.io/docbank/internal/apiclient"
	"go.kenn.io/docbank/internal/canonical"
	"go.kenn.io/docbank/internal/ingest"
)

// PreviewMemoryWatch lists eligible Markdown paths without starting a watch.
func (c *Connection) PreviewMemoryWatch(ctx context.Context, watch string) (api.MemoryWatchPreview, error) {
	var response *http.Response
	_, err := c.apiWithResponse(&response).PreviewMemoryWatch(runtime.WithStreamingResponse(ctx), &apiclient.PreviewMemoryWatchRequestOptions{
		PathParams: &apiclient.PreviewMemoryWatchPath{Name: watch},
	})
	if err != nil {
		return api.MemoryWatchPreview{}, err
	}
	var wire struct {
		api.MemoryWatchPreview

		Schema string `json:"$schema,omitzero"`
	}
	if err := decodeLimitedJSON(response, &wire, ingest.MaxMemoryPreviewBytes, "watch preview"); err != nil {
		return api.MemoryWatchPreview{}, err
	}
	result := wire.MemoryWatchPreview
	id, generation, ok := strings.Cut(result.Activation, ":")
	switch result.Action {
	case "enroll", "resume", "narrow", "reattach":
	default:
		return api.MemoryWatchPreview{}, errors.New("daemon returned an invalid Markdown watch action")
	}
	if !ok || !validUUIDv4(id) || result.CollectionID != id || !canonical.IsSHA256Hex(generation) || result.Retention == "" ||
		result.Destination == "" || result.Included == nil || result.Excluded == nil ||
		result.EntryLimit <= 0 || result.EntryUnits < 1 || result.PollingExpected != (result.EntryUnits > result.EntryLimit) {
		return api.MemoryWatchPreview{}, errors.New("daemon returned an invalid Markdown watch preview")
	}
	return result, nil
}
