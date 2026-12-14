package api

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json/v2"
	"errors"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"go.kenn.io/docbank/document"
	"go.kenn.io/docbank/internal/canonical"
	"go.kenn.io/docbank/internal/processing"
	"go.kenn.io/docbank/internal/store"
)

type MemoryReadRequest struct {
	MemorySelection

	Heading      *string `json:"heading,omitzero" nullable:"false"`
	HeadingStart *int    `json:"heading_start,omitempty" minimum:"0"`
	Offset       int     `json:"offset" minimum:"0"`
	MaxBytes     int     `json:"max_bytes" minimum:"1" maximum:"65536"`
}

func (q MemoryReadRequest) Validate() error {
	if q.Heading != nil && q.HeadingStart != nil || q.HeadingStart != nil && (*q.HeadingStart < 0 || *q.HeadingStart >= document.MaxTextNavigationBytes) ||
		q.Offset > document.MaxTextNavigationBytes || q.MaxBytes < 1 || q.MaxBytes > 65536 {
		return processing.ErrMemoryInvalid
	}
	return q.MemorySelection.Validate(q.Offset)
}

type MemoryOutlineRequest struct {
	MemorySelection

	Offset int `json:"offset" minimum:"0" maximum:"4096"`
}

func (q MemoryOutlineRequest) Validate() error {
	if q.Offset > document.MaxTextNavigationHeadings {
		return processing.ErrMemoryInvalid
	}
	return q.MemorySelection.Validate(q.Offset)
}

type MemoryHistoryRequest struct {
	CollectionID string `json:"collection_id"`
	Path         string `json:"path,omitzero"`
	LineageID    string `json:"lineage_id,omitzero"`
	Cursor       string `json:"cursor,omitzero"`
	Limit        int    `json:"limit" minimum:"1" maximum:"100"`
}

func (q MemoryHistoryRequest) Validate() error {
	if q.Limit < 1 || q.Limit > 100 || (q.Path == "") == (q.LineageID == "") ||
		canonical.ValidateUUIDv4(q.CollectionID) != nil || q.LineageID != "" && canonical.ValidateUUIDv4(q.LineageID) != nil ||
		q.Path != "" && !ValidMemorySourceRef(q.Path) || len(q.Cursor) > 16<<10 {
		return processing.ErrMemoryInvalid
	}
	return nil
}

// MemoryPage reports archive readiness separately from how the source was selected.
type MemoryPage struct {
	Observation store.MemoryObservation `json:"observation"`
	Selection   string                  `json:"selection" enum:"current,historical"`
	IsCurrent   bool                    `json:"is_current"`
	Indexing    WatchedSourceIndexing   `json:"indexing"`
	Offset      int                     `json:"offset"`
	Complete    bool                    `json:"complete"`
	NextOffset  *int                    `json:"next_offset,omitempty"`
}

type MemoryReadPage struct {
	MemoryPage

	OKF          *MemoryOKFAnnotation `json:"okf,omitempty"`
	SectionStart int                  `json:"section_start"`
	SectionEnd   int                  `json:"section_end"`
	Start        int                  `json:"start"`
	End          int                  `json:"end"`
	DataBase64   string               `json:"data_base64"`
}

type MemoryHeading struct {
	Start          int    `json:"start"`
	End            int    `json:"end"`
	Level          int    `json:"level" minimum:"1" maximum:"6"`
	TitleMarkdown  string `json:"title_markdown" maxLength:"160"`
	TitleTruncated bool   `json:"title_truncated"`
}

type MemoryOutlinePage struct {
	MemoryPage

	Total    int             `json:"total"`
	Headings []MemoryHeading `json:"headings" maxItems:"50"`
}

type MemoryHistoryPage struct {
	Items      []store.MemoryHistoryItem `json:"items" maxItems:"100"`
	NextCursor string                    `json:"next_cursor,omitzero"`
}

func registerMemoryReadRoutes(api huma.API, d Deps) {
	// Share the budget across operations. A current selection also verifies
	// bytes on disk, so acquire a slot before resolving it.
	reads := memoryReader{deps: d, slots: make(chan struct{}, 2), cursors: newDocumentQueryService(d)}
	registerMemoryPost(api, "readMemory", "read", "Read original bytes of a Memory source or section", reads.read)
	registerMemoryPost(api, "getMemoryOutline", "outline", "List headings in the original Memory source", reads.outline)
	registerMemoryPost(api, "listMemoryHistory", "history", "List recoverable observations by historical path or lineage", reads.history)
}

func registerMemoryPost[Q interface{ Validate() error }, R any](api huma.API, id, path, summary string, run func(context.Context, Q) (R, error)) {
	type output struct{ Body R }
	huma.Register(api, huma.Operation{
		OperationID: id, Method: http.MethodPost, Path: "/api/v1/memory/" + path, Summary: summary,
		MaxBodyBytes: 16 << 10, Errors: []int{400, 401, 403, 404, 408, 409, 410, 413, 422, 500, 503, 504},
		Middlewares: huma.Middlewares{func(ctx huma.Context, next func(huma.Context)) {
			ctx.SetHeader("Cache-Control", "no-store")
			next(ctx)
		}},
	}, func(ctx context.Context, in *struct {
		Body    Q
		RawBody []byte
	}) (*output, error) {
		var q Q
		if err := json.Unmarshal(in.RawBody, &q, json.RejectUnknownMembers(true)); err != nil || q.Validate() != nil {
			return nil, memoryReadProblem(processing.ErrMemoryInvalid)
		}
		result, err := run(ctx, q)
		if err != nil {
			return nil, memoryReadProblem(err)
		}
		return &output{Body: result}, nil
	})
}

type memoryReader struct {
	deps    Deps
	slots   chan struct{}
	cursors *documentQueryService
}

// load keeps the entire result private until the complete blob is verified
// and the same authorized observation has been resolved a second time.
func (r memoryReader) load(ctx context.Context, q MemorySelection, offset int, parse bool, annotation *MemoryOKFAnnotation) (MemoryPage, processing.MemoryMarkdown, error) {
	select {
	case <-ctx.Done():
		return MemoryPage{}, processing.MemoryMarkdown{}, ctx.Err()
	case r.slots <- struct{}{}:
	}
	defer func() { <-r.slots }()
	var page MemoryPage
	var md processing.MemoryMarkdown
	obs, err := resolveMemorySelection(ctx, r.deps, q)
	if err != nil {
		return page, md, err
	}
	if r.deps.Processing == nil {
		return page, md, processingUnavailable()
	}
	raw, err := r.deps.Processing.ReadMemorySource(ctx, obs)
	if err != nil {
		return page, md, err
	}
	md.Raw = raw
	var parseErr error
	if parse {
		md, parseErr = processing.ParseMemoryMarkdown(ctx, raw)
	}
	if annotation != nil && parseErr == nil {
		*annotation, err = r.readOKF(ctx, obs, raw, q.ContentVersionID != "")
		if err != nil {
			return page, processing.MemoryMarkdown{}, err
		}
	}
	current, lexical, err := r.deps.Store.MemoryReadiness(ctx, obs)
	if err != nil {
		return page, processing.MemoryMarkdown{}, err
	}
	confirmed, err := resolveMemorySelection(ctx, r.deps, q)
	if err != nil {
		return page, processing.MemoryMarkdown{}, err
	}
	if !obs.Equal(confirmed) || q.ContentVersionID == "" && !current {
		return page, processing.MemoryMarkdown{}, store.ErrMemoryStale
	}
	if parseErr != nil {
		return page, processing.MemoryMarkdown{}, parseErr
	}
	page = MemoryPage{Observation: obs, Selection: "current", IsCurrent: current, Indexing: WatchedSourceIndexing{Lexical: lexical}, Offset: offset}
	if q.ContentVersionID != "" {
		page.Selection = "historical"
	}
	return page, md, nil
}

func (p *MemoryPage) finish(end, total int) {
	p.Complete = end == total
	if !p.Complete {
		p.NextOffset = &end
	}
}

func (r memoryReader) read(ctx context.Context, q MemoryReadRequest) (MemoryReadPage, error) {
	var annotation MemoryOKFAnnotation
	page, md, err := r.load(ctx, q.MemorySelection, q.Offset, q.Heading != nil || q.HeadingStart != nil, &annotation)
	if err != nil {
		return MemoryReadPage{}, err
	}
	span, err := md.Section(q.Heading, q.HeadingStart)
	if err != nil {
		return MemoryReadPage{}, err
	}
	window, err := processing.MemoryWindow(span, q.Offset, q.MaxBytes)
	if err != nil {
		return MemoryReadPage{}, err
	}
	page.finish(window.End-span.Start, span.End-span.Start)
	return MemoryReadPage{MemoryPage: page, OKF: &annotation, SectionStart: span.Start, SectionEnd: span.End, Start: window.Start, End: window.End,
		DataBase64: base64.StdEncoding.EncodeToString(md.Raw[window.Start:window.End])}, nil
}

func (r memoryReader) outline(ctx context.Context, q MemoryOutlineRequest) (MemoryOutlinePage, error) {
	page, md, err := r.load(ctx, q.MemorySelection, q.Offset, true, nil)
	if err != nil {
		return MemoryOutlinePage{}, err
	}
	total := len(md.Headings)
	if q.Offset > total {
		return MemoryOutlinePage{}, processing.ErrMemoryInvalid
	}
	end := min(q.Offset+document.TextOutlinePageSize, total)
	page.finish(end, total)
	headings := make([]MemoryHeading, 0, end-q.Offset)
	for _, h := range md.Headings[q.Offset:end] {
		title := h.TitleMarkdown
		truncated := false
		count := 0
		for at := range title {
			if count == document.MaxTextOutlineTitleChars {
				title = title[:at]
				truncated = true
				break
			}
			count++
		}
		headings = append(headings, MemoryHeading{Start: h.Start, End: h.End, Level: h.Level, TitleMarkdown: title, TitleTruncated: truncated})
	}
	return MemoryOutlinePage{MemoryPage: page, Total: total, Headings: headings}, nil
}

func memoryReadProblem(err error) *Error {
	if problem, ok := errors.AsType[*Error](err); ok {
		switch problem.Status {
		case 401, 403:
			return problem
		case 404:
			err = store.ErrMemoryUnavailable
		case 503:
			if problem.Code != "memory_unknown" {
				return problem
			}
			err = store.ErrMemoryUnknown
		}
	}
	switch {
	case errors.Is(err, context.Canceled):
		return NewError(408, "memory_canceled", "Memory read canceled")
	case errors.Is(err, context.DeadlineExceeded):
		return NewError(504, "memory_timeout", "Memory read timed out")
	case errors.Is(err, store.ErrMemoryMissing):
		return NewError(410, "memory_missing", "Memory source is no longer present")
	case errors.Is(err, store.ErrMemoryUnavailable), errors.Is(err, store.ErrNotFound), errors.Is(err, store.ErrMemoryBinding):
		return NewError(404, "memory_unavailable", "Memory source unavailable")
	case errors.Is(err, store.ErrMemoryUnknown):
		return NewError(503, "memory_pending", "Memory scan status is unknown")
	case errors.Is(err, store.ErrMemoryStale):
		return NewError(409, "memory_stale", "Memory source has changed")
	case errors.Is(err, processing.ErrMemoryAmbiguous):
		return NewError(409, "memory_ambiguous_heading", "More than one heading matches. Select a heading by start byte.")
	case errors.Is(err, processing.ErrMemoryInvalid):
		return NewError(422, "memory_invalid", "Invalid Memory request")
	case errors.Is(err, processing.ErrMemoryHeadingMissing):
		return NewError(422, "memory_heading_missing", "No matching heading")
	case errors.Is(err, processing.ErrMemoryLimit):
		return NewError(422, "memory_limit", "Memory source exceeds the read limit")
	default:
		return NewError(500, "memory_integrity", "Could not verify the Memory source")
	}
}

// History remains available offline. Bind each keyset position to the
// archive authority and policy that allowed the preceding page.
type memoryHistoryCursor struct {
	Query    [sha256.Size]byte `json:"query"`
	Position string            `json:"position"`
	IssuedAt int64             `json:"iat"`
}

func (r memoryReader) history(ctx context.Context, q MemoryHistoryRequest) (MemoryHistoryPage, error) {
	var page MemoryHistoryPage
	scope, err := resolveMemoryArchiveScope(ctx, r.deps, q.CollectionID)
	if err != nil {
		return page, err
	}
	if q.Path != "" && !scope.Eligible(q.Path) {
		return page, store.ErrMemoryUnavailable
	}
	binding, err := json.Marshal([]any{"memory-history/v1", scope.VaultID, scope.CollectionID, scope.Generation, q.Path, q.LineageID, q.Limit})
	if err != nil {
		return page, err
	}
	hash := sha256.Sum256(binding)
	var after memoryHistoryCursor
	if q.Cursor != "" {
		payload, err := r.cursors.verifyCursorEnvelope(q.Cursor)
		if err != nil || json.Unmarshal(payload, &after, json.RejectUnknownMembers(true)) != nil ||
			after.Query != hash || after.Position == "" {
			return page, processing.ErrMemoryInvalid
		}
		if age := r.cursors.now().Sub(time.Unix(after.IssuedAt, 0)); age < 0 || age >= documentCursorTTL {
			return page, processing.ErrMemoryInvalid
		}
	}
	items, next, err := r.deps.Store.MemoryHistory(ctx, scope, q.Path, q.LineageID, after.Position, q.Limit)
	if errors.Is(err, store.ErrMemoryBinding) {
		return page, processing.ErrMemoryInvalid
	}
	if err != nil {
		return page, err
	}
	// A continuity suggestion is optional. Do not infer live authority from
	// archive access, or substitute a new occupant if verification fails.
	verified := make(map[store.MemoryObservation]bool)
	for i := range items {
		candidate := items[i].SamePathUnproven
		if candidate == nil {
			continue
		}
		if _, seen := verified[*candidate]; !seen {
			select {
			case <-ctx.Done():
				return page, ctx.Err()
			case r.slots <- struct{}{}:
			}
			live, err := resolveMemorySelection(ctx, r.deps, MemorySelection{CollectionID: q.CollectionID, LineageID: candidate.LineageID})
			<-r.slots
			verified[*candidate] = err == nil && live.Equal(*candidate)
			if ctx.Err() != nil {
				return page, ctx.Err()
			}
		}
		if !verified[*candidate] {
			items[i].SamePathUnproven = nil
		}
	}
	current, err := resolveMemoryArchiveScope(ctx, r.deps, q.CollectionID)
	if err != nil {
		return page, err
	}
	if current.MemoryCollection != scope.MemoryCollection {
		return page, store.ErrMemoryUnavailable
	}
	for _, item := range items {
		o := item.Observation
		if o.CollectionID != current.CollectionID || o.VaultID != current.VaultID || !current.Eligible(o.Path) ||
			q.Path != "" && o.Path != q.Path || q.LineageID != "" && o.LineageID != q.LineageID {
			return page, store.ErrMemoryUnavailable
		}
	}
	if next != "" {
		payload, err := json.Marshal(memoryHistoryCursor{Query: hash, Position: next, IssuedAt: r.cursors.now().Unix()})
		if err != nil {
			return page, err
		}
		page.NextCursor = r.cursors.signCursorEnvelope(payload)
		q.Cursor = page.NextCursor
		encoded, err := json.Marshal(q)
		if err != nil || len(encoded) > 16<<10 {
			return MemoryHistoryPage{}, processing.ErrMemoryLimit
		}
	}
	page.Items = items
	return page, nil
}
