package api

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"mime"
	"net/http"
	"reflect"

	"github.com/danielgtaylor/huma/v2"

	"go.kenn.io/docbank/internal/processing"
	"go.kenn.io/docbank/internal/store"
)

const (
	discoveryRequestBytes  = 16 << 10
	discoveryResponseBytes = 1 << 20
	discoveryDefaultLimit  = 20
)

func registerMemoryDiscoveryRoutes(api huma.API, d Deps, cursors *documentQueryService) {
	// Bound concurrent full-population parses separately from short reads.
	reader := memoryReader{deps: d, cursors: cursors, slots: make(chan struct{}, 2)}
	registerDiscoveryPost(api, discoveryQueryPath, "queryMemory", "Query and count current indexed Memory notes", reader.queryMemory)
	registerDiscoveryPost(api, discoveryLinksPath, "listMemoryLinks", "Follow authored links between current indexed Memory notes", reader.listMemoryLinks)
	// Document the optional schema link up front. Huma otherwise tries to
	// wrap the embedded request (which has a Validate method) with StructOf,
	// even though discovery writes the checked JSON bytes directly.
	inspection := api.OpenAPI().Components.Schemas.Schema(reflect.TypeFor[InspectMemoryCitationsReport](), false, "")
	inspection.Properties["$schema"] = &huma.Schema{
		Type: huma.TypeString, Format: "uri", ReadOnly: true,
		Description: "A URL to the JSON Schema for this object.",
		Examples:    []any{"https://example.com/schemas/InspectMemoryCitationsReport.json"},
	}
	registerDiscoveryPost(api, discoveryInspectPath, "inspectMemoryCitations", "Inspect literal footnote attribution in one current Memory source", reader.inspectCitations)
	registerDiscoveryPost(api, discoveryFindPath, "findMemoryCitations", "Find current Memory notes citing an exact resource", reader.findMemoryCitations)
}

func isMemoryDiscoveryPath(path string) bool {
	switch path {
	case discoveryQueryPath, discoveryLinksPath, discoveryInspectPath, discoveryFindPath:
		return true
	}
	return false
}

// Cover authorization and Content-Length failures too, both of which run
// before Huma's operation middleware.
func memoryDiscoveryNoStore(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isMemoryDiscoveryPath(r.URL.Path) {
			w.Header().Set("Cache-Control", "no-store")
		}
		next.ServeHTTP(w, r)
	})
}

type discoveryInput struct {
	RawBody []byte `contentType:"application/json"`
	invalid bool
}

func (in *discoveryInput) Resolve(ctx huma.Context) []error {
	u := ctx.URL()
	mediaType, _, err := mime.ParseMediaType(ctx.Header("Content-Type"))
	in.invalid = err != nil || mediaType != jsonMediaType || u.RawQuery != "" || u.ForceQuery || u.EscapedPath() != u.Path
	return nil
}

type discoveryOutput struct {
	ContentType string `header:"Content-Type" hidden:"true"`
	Body        []byte
}

// Decode only the bounded raw JSON. Framework validation can echo a rejected
// field, or the entire private request, in its error details. Send exactly
// the bytes checked below, with no later response transformation.
func registerDiscoveryPost[Q interface{ Validate() error }, R any](api huma.API, path, id, summary string, read func(context.Context, Q) (R, error)) {
	schemas := api.OpenAPI().Components.Schemas
	request := &huma.RequestBody{}
	response := schemas.Schema(reflect.TypeFor[R](), true, "")
	huma.Register(api, huma.Operation{
		Method: http.MethodPost, Path: path, OperationID: id, Summary: summary,
		MaxBodyBytes: discoveryRequestBytes, SkipValidateBody: true, RequestBody: request,
		Errors: []int{400, 401, 403, 404, 408, 409, 413, 422, 500, 503, 504},
		Responses: map[string]*huma.Response{"200": {Description: summary, Content: map[string]*huma.MediaType{
			jsonMediaType: {Schema: response},
		}}},
	}, func(ctx context.Context, in *discoveryInput) (*discoveryOutput, error) {
		var q Q
		if in.invalid || json.Unmarshal(in.RawBody, &q, json.RejectUnknownMembers(true)) != nil || !validDiscoveryFields(in.RawBody) || q.Validate() != nil {
			return nil, discoveryProblem(processing.ErrMemoryInvalid)
		}
		report, err := read(ctx, q)
		if err != nil {
			return nil, discoveryProblem(err)
		}
		var body discoveryBody
		if err := json.MarshalWrite(&body, report); err != nil {
			return nil, discoveryProblem(err)
		}
		if err := ctx.Err(); err != nil {
			return nil, discoveryProblem(err)
		}
		return &discoveryOutput{ContentType: jsonMediaType, Body: body}, nil
	})
	// Huma describes RawBody as binary at registration. The public wire
	// contract remains the same typed request used by the generated client.
	request.Content[jsonMediaType].Schema = schemas.Schema(reflect.TypeFor[Q](), true, "")
}

// JSON null decodes to the zero value of scalar fields. Never let an explicit
// null, zero page size, or empty selector broaden a request to a default.
func validDiscoveryFields(raw []byte) bool {
	var fields map[string]jsontext.Value
	if json.Unmarshal(raw, &fields) != nil {
		return false
	}
	for name, v := range fields {
		if v.Kind() == 'n' {
			return false
		}
		switch name {
		case discoveryLimit:
			if string(v) == "0" || string(v) == "-0" {
				return false
			}
		case "cursor", memoryQueryPath, "folder", "by", "lineage_id", "status", "source_kind":
			if string(v) == `""` {
				return false
			}
		}
	}
	return true
}

type discoveryBody []byte

func (b *discoveryBody) Write(p []byte) (int, error) {
	if len(p) > discoveryResponseBytes-len(*b) {
		return 0, processing.ErrMemoryLimit
	}
	*b = append(*b, p...)
	return len(p), nil
}

func discoveryProblem(err error) *Error {
	switch {
	case errors.Is(err, processing.ErrMemoryLimit):
		return NewError(http.StatusRequestEntityTooLarge, "memory_limit", "Memory discovery exceeds the size limit")
	case errors.Is(err, store.ErrMemoryMissing), errors.Is(err, store.ErrAuditMutationUnsupported):
		err = store.ErrMemoryUnavailable
	}
	return memoryReadProblem(err)
}
