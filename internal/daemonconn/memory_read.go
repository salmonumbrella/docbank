package daemonconn

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"net/http"
	"path"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/doordash-oss/oapi-codegen-dd/v3/pkg/runtime"
	"go.kenn.io/docbank/document"
	"go.kenn.io/docbank/internal/api"
	"go.kenn.io/docbank/internal/apiclient"
	"go.kenn.io/docbank/internal/canonical"
	"go.kenn.io/docbank/internal/store"
)

const maxMemoryResponseBytes = 256 << 10

func (c *Connection) memoryAPI(response **http.Response) *apiclient.Client {
	return apiclient.NewClient(apiTransport{connection: c, response: response, errorLimit: maxMemoryResponseBytes})
}

func decodeMemoryResponse(response *http.Response, err error, out any) error {
	if err != nil {
		// Older daemons return an unstructured 404 for the operation itself.
		// Only an explicit Memory problem can describe the requested evidence.
		if status, _ := ResponseStatus(err); status == http.StatusNotFound {
			if code, _ := ProblemCode(err); code != "memory_unavailable" {
				return &responseError{status: status, err: &problemError{
					code: "memory_unsupported", err: errors.New("daemon does not support Memory reads"),
				}}
			}
		}
		return err
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		return invalidMemoryResponse()
	}
	if err := decodeCitationResponse(response, out, maxMemoryResponseBytes); err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return err
		}
		return invalidMemoryResponse()
	}
	return nil
}

func invalidMemoryResponse() error {
	return &responseDecodeError{err: errors.New("invalid or mismatched Memory response")}
}

// ReadMemory checks the selected observation and exact byte window before
// returning any data. Only a complete file can be verified against its SHA.
func (c *Connection) ReadMemory(ctx context.Context, q api.MemoryReadRequest) (api.MemoryReadPage, error) {
	if err := q.Validate(); err != nil {
		return api.MemoryReadPage{}, err
	}
	var response *http.Response
	_, err := c.memoryAPI(&response).ReadMemory(runtime.WithStreamingResponse(ctx), &apiclient.ReadMemoryRequestOptions{Body: &q})
	var wire struct {
		api.MemoryReadPage

		Schema string `json:"$schema,omitzero"`
	}
	if err := decodeMemoryResponse(response, err, &wire); err != nil {
		return api.MemoryReadPage{}, err
	}
	p := wire.MemoryReadPage
	if !validMemoryWindow(q, p) {
		return api.MemoryReadPage{}, invalidMemoryResponse()
	}
	return p, nil
}

func validMemoryWindow(q api.MemoryReadRequest, p api.MemoryReadPage) bool {
	if !validMemoryPage(q.MemorySelection, q.Offset, p.MemoryPage) ||
		p.SectionStart < 0 || p.SectionEnd < p.SectionStart || int64(p.SectionEnd) > p.Observation.Size ||
		q.Offset > p.SectionEnd-p.SectionStart {
		return false
	}
	if q.Heading == nil && q.HeadingStart == nil {
		if p.SectionStart != 0 || int64(p.SectionEnd) != p.Observation.Size {
			return false
		}
	} else if p.SectionStart == p.SectionEnd || q.HeadingStart != nil && *q.HeadingStart != p.SectionStart {
		return false
	}
	start := p.SectionStart + q.Offset
	length := min(q.MaxBytes, p.SectionEnd-start)
	if p.Start != start || p.End != start+length || !validMemoryProgress(p.MemoryPage, p.End-p.SectionStart, p.SectionEnd-p.SectionStart) ||
		len(p.DataBase64) != base64.StdEncoding.EncodedLen(length) {
		return false
	}
	raw, err := base64.StdEncoding.Strict().DecodeString(p.DataBase64)
	if err != nil || len(raw) != length {
		return false
	}
	if start == 0 && int64(p.End) == p.Observation.Size {
		digest := sha256.Sum256(raw)
		return hex.EncodeToString(digest[:]) == p.Observation.SHA256
	}
	return true
}

// GetMemoryOutline validates heading order, section containment and index paging.
func (c *Connection) GetMemoryOutline(ctx context.Context, q api.MemoryOutlineRequest) (api.MemoryOutlinePage, error) {
	if err := q.Validate(); err != nil {
		return api.MemoryOutlinePage{}, err
	}
	var response *http.Response
	_, err := c.memoryAPI(&response).GetMemoryOutline(runtime.WithStreamingResponse(ctx), &apiclient.GetMemoryOutlineRequestOptions{Body: &q})
	var wire struct {
		api.MemoryOutlinePage

		Schema string `json:"$schema,omitzero"`
	}
	if err := decodeMemoryResponse(response, err, &wire); err != nil {
		return api.MemoryOutlinePage{}, err
	}
	p := wire.MemoryOutlinePage
	if !validMemoryPage(q.MemorySelection, q.Offset, p.MemoryPage) || p.Total < q.Offset || p.Total > document.MaxTextNavigationHeadings ||
		p.Headings == nil || len(p.Headings) != min(document.TextOutlinePageSize, p.Total-q.Offset) ||
		!validMemoryProgress(p.MemoryPage, q.Offset+len(p.Headings), p.Total) || !validMemoryHeadings(p) {
		return api.MemoryOutlinePage{}, invalidMemoryResponse()
	}
	return p, nil
}

func validMemoryHeadings(page api.MemoryOutlinePage) bool {
	var ancestors []api.MemoryHeading
	for i, h := range page.Headings {
		chars := utf8.RuneCountInString(h.TitleMarkdown)
		if h.Start < 0 || h.End <= h.Start || int64(h.End) > page.Observation.Size ||
			h.Level < 1 || h.Level > 6 || chars > document.MaxTextOutlineTitleChars ||
			h.TitleTruncated && chars != document.MaxTextOutlineTitleChars ||
			i > 0 && h.Start <= page.Headings[i-1].Start {
			return false
		}
		for len(ancestors) > 0 {
			parent := ancestors[len(ancestors)-1]
			if parent.Level < h.Level {
				if h.End > parent.End {
					return false
				}
				break
			}
			if parent.End != h.Start {
				return false
			}
			ancestors = ancestors[:len(ancestors)-1]
		}
		ancestors = append(ancestors, h)
	}
	if page.Complete {
		for _, h := range ancestors {
			if int64(h.End) != page.Observation.Size {
				return false
			}
		}
	}
	return true
}

func validMemoryObservation(o store.MemoryObservation, collection string) bool {
	if o.CollectionID != collection || !validUUIDv4(o.VaultID) || !validUUIDv4(o.LineageID) || !validUUIDv4(o.ContentVersionID) ||
		!canonical.IsSHA256Hex(o.SHA256) || o.NodeID <= 0 || o.Size < 0 || o.ObservedAt.IsZero() || o.ObservedAt.Location() != time.UTC ||
		!api.ValidMemorySourceRef(o.Path) || !strings.EqualFold(path.Ext(o.Path), ".md") {
		return false
	}
	for part := range strings.SplitSeq(o.Path, "/") {
		if strings.HasPrefix(part, ".") {
			return false
		}
	}
	return true
}

func validMemoryPage(q api.MemorySelection, offset int, p api.MemoryPage) bool {
	o := p.Observation
	if !validMemoryObservation(o, q.CollectionID) || o.Size > document.MaxTextNavigationBytes || p.Offset != offset ||
		q.Path != "" && o.Path != q.Path || q.LineageID != "" && o.LineageID != q.LineageID ||
		q.ObservedAt != "" && o.ObservedAt.Format(time.RFC3339Nano) != q.ObservedAt {
		return false
	}
	if q.ContentVersionID == "" {
		if p.Selection != "current" || !p.IsCurrent {
			return false
		}
	} else if p.Selection != "historical" || o.ContentVersionID != q.ContentVersionID {
		return false
	}
	switch p.Indexing.Lexical {
	case "ready", "partial", "pending", "not_indexed":
		return p.IsCurrent
	case "not_current":
		return !p.IsCurrent
	default:
		return false
	}
}

func validMemoryProgress(p api.MemoryPage, end, total int) bool {
	if end == total {
		return p.Complete && p.NextOffset == nil
	}
	return !p.Complete && p.NextOffset != nil && *p.NextOffset == end && end > p.Offset
}

// ListMemoryHistory returns surviving observations without promoting a
// same-path suggestion to an accepted successor.
func (c *Connection) ListMemoryHistory(ctx context.Context, q api.MemoryHistoryRequest) (api.MemoryHistoryPage, error) {
	if err := q.Validate(); err != nil {
		return api.MemoryHistoryPage{}, err
	}
	var response *http.Response
	_, err := c.memoryAPI(&response).ListMemoryHistory(runtime.WithStreamingResponse(ctx), &apiclient.ListMemoryHistoryRequestOptions{Body: &q})
	var wire struct {
		api.MemoryHistoryPage

		Schema string `json:"$schema,omitzero"`
	}
	if err := decodeMemoryResponse(response, err, &wire); err != nil {
		return api.MemoryHistoryPage{}, err
	}
	if !validMemoryHistory(q, wire.MemoryHistoryPage) {
		return api.MemoryHistoryPage{}, invalidMemoryResponse()
	}
	return wire.MemoryHistoryPage, nil
}

func validMemoryHistory(q api.MemoryHistoryRequest, p api.MemoryHistoryPage) bool {
	if p.Items == nil || len(p.Items) > q.Limit || len(p.NextCursor) > 16<<10 ||
		p.NextCursor != "" && (len(p.Items) != q.Limit || p.NextCursor == q.Cursor || !memoryCursorEnvelope.MatchString(p.NextCursor)) {
		return false
	}
	for i, item := range p.Items {
		o := item.Observation
		if !validMemoryObservation(o, q.CollectionID) || q.Path != "" && o.Path != q.Path ||
			q.LineageID != "" && o.LineageID != q.LineageID || item.CheckpointTimes == nil ||
			len(item.CheckpointTimes) > store.MemoryCheckpointTimeLimit ||
			item.CheckpointTimesTruncated && len(item.CheckpointTimes) != store.MemoryCheckpointTimeLimit {
			return false
		}
		if i > 0 {
			prev := p.Items[i-1].Observation
			if prev.VaultID != o.VaultID || cmp.Or(prev.ObservedAt.Compare(o.ObservedAt), cmp.Compare(prev.ContentVersionID, o.ContentVersionID),
				cmp.Compare(prev.LineageID, o.LineageID), cmp.Compare(prev.Path, o.Path)) <= 0 {
				return false
			}
		}
		for j, at := range item.CheckpointTimes {
			if at.IsZero() || at.Location() != time.UTC || j > 0 && !at.After(item.CheckpointTimes[j-1]) {
				return false
			}
		}
		if c := item.SamePathUnproven; c != nil && (!validMemoryObservation(*c, q.CollectionID) || c.VaultID != o.VaultID ||
			c.Path != o.Path || c.NodeID != o.NodeID || c.LineageID == o.LineageID) {
			return false
		}
	}
	return true
}
