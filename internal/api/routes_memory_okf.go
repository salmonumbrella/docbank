package api

import (
	"context"
	"encoding/json/v2"
	"errors"
	"mime"
	"net/http"
	"reflect"

	"github.com/danielgtaylor/huma/v2"

	"go.kenn.io/docbank/internal/processing"
)

type memoryOKFInput struct {
	RawBody []byte `contentType:"application/json"`
}

func (in *memoryOKFInput) Resolve(ctx huma.Context) []error {
	if header := ctx.Header("Content-Type"); header != "" {
		if media, _, err := mime.ParseMediaType(header); err != nil || media != jsonMediaType {
			return []error{memoryReadProblem(processing.ErrMemoryInvalid)}
		}
	}
	u := ctx.URL()
	if u.EscapedPath() != "/api/v1/memory/okf" || u.RawQuery != "" || u.ForceQuery {
		return []error{memoryReadProblem(processing.ErrMemoryInvalid)}
	}
	return nil
}

func registerMemoryOKFRoutes(api huma.API, d Deps) {
	type output struct{ Body MemoryOKFReport }
	// A full inventory can hold 64 MiB of originals in addition to the parsed
	// report. Bound concurrent inspections independently of the short read pool.
	slots := make(chan struct{}, 2)
	requestBody := &huma.RequestBody{}
	huma.Register(api, huma.Operation{
		OperationID: "inspectMemoryBundle", Method: http.MethodPost, Path: "/api/v1/memory/okf",
		Summary:      "Validate current Memory Markdown, navigate a folder or read an editorial day",
		MaxBodyBytes: 16 << 10, Errors: []int{400, 401, 403, 404, 408, 409, 410, 413, 422, 500, 503, 504},
		// Decode strictly below. Framework validation can echo the offending
		// selector or an unknown field's value into an error response.
		RequestBody: requestBody, SkipValidateBody: true,
		Middlewares: huma.Middlewares{func(ctx huma.Context, next func(huma.Context)) {
			ctx.SetHeader("Cache-Control", "no-store")
			next(ctx)
		}},
	}, func(ctx context.Context, in *memoryOKFInput) (*output, error) {
		var q MemoryOKFRequest
		if err := json.Unmarshal(in.RawBody, &q, json.RejectUnknownMembers(true)); err != nil || q.Validate() != nil {
			return nil, memoryReadProblem(processing.ErrMemoryInvalid)
		}
		// An explicitly empty or null file selector must never widen to a scan.
		var fields map[string]*string
		if err := json.Unmarshal(in.RawBody, &fields); err != nil || !validOKFFields(fields, q) {
			return nil, memoryReadProblem(processing.ErrMemoryInvalid)
		}
		select {
		case <-ctx.Done():
			return nil, memoryReadProblem(ctx.Err())
		case slots <- struct{}{}:
		}
		defer func() { <-slots }()
		report, err := inspectOKF(ctx, d, q)
		if err != nil {
			if problem, ok := errors.AsType[*Error](err); ok {
				return nil, problem
			}
			return nil, memoryReadProblem(err)
		}
		return &output{Body: report}, nil
	})
	// Huma documents RawBody as binary. Publish the typed contract without
	// letting its automatic decoder include a malformed body in an error.
	requestBody.Content[jsonMediaType].Schema = api.OpenAPI().Components.Schemas.Schema(reflect.TypeFor[MemoryOKFRequest](), true, "")
}

func validOKFFields(fields map[string]*string, q MemoryOKFRequest) bool {
	for _, value := range fields {
		if value == nil {
			return false
		}
	}
	_, path := fields["path"]
	_, folder := fields["folder"]
	_, date := fields["date"]
	return (!path || q.Path != "" && !folder) && date == (q.Mode == okfLog)
}
