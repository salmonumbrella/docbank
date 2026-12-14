package daemonconn

import (
	"context"
	"errors"
	"net/http"
	"path"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"go.kenn.io/docbank/internal/api"
	"go.kenn.io/docbank/internal/apiclient"
	"go.kenn.io/docbank/internal/canonical"
	"go.kenn.io/docbank/internal/store"
)

// Memory discovery never echoes daemon details, which may contain names
// outside the caller's scope. Keep the code and status for CLI and MCP.
func memoryDiscoveryError(err error) error {
	status, ok := ResponseStatus(err)
	if !ok {
		if IsResponseDecodeError(err) {
			return &responseDecodeError{err: errors.New("invalid Memory discovery response")}
		}
		return err
	}
	code, _ := ProblemCode(err)
	var cause error
	var detail string
	switch {
	case status == http.StatusNotFound && code == "memory_unavailable":
		cause = store.ErrMemoryUnavailable
		detail = "Memory collection unavailable"
	case status == http.StatusConflict && code == "memory_stale":
		cause = store.ErrMemoryStale
		detail = "stale Memory cursor, restart from the first page"
	case status == http.StatusServiceUnavailable && code == "memory_unknown":
		cause = store.ErrMemoryUnknown
	case status == http.StatusUnprocessableEntity && code == "validation":
		cause = errors.New("invalid Memory request or cursor")
	case status == http.StatusNotFound && code == "":
		code = "memory_unsupported"
		cause = errors.New("daemon does not support Memory discovery")
	default:
		return &responseError{status: status, err: errors.New("Memory discovery failed: " + http.StatusText(status))}
	}
	return &responseError{status: status, err: &problemError{code: code, detail: detail, err: cause}}
}

func (c *Connection) memoryVaultID(ctx context.Context) (string, error) {
	identity, err := c.API().VaultIdentity(ctx)
	if err != nil {
		return "", memoryDiscoveryError(err)
	}
	if identity == nil || !validUUIDv4(identity.VaultID) {
		return "", &responseDecodeError{err: errors.New("invalid Memory vault identity")}
	}
	return identity.VaultID, nil
}

// MemoryCollections lists only the opaque collection and vault identities.
func (c *Connection) MemoryCollections(ctx context.Context) (api.MemoryCollectionPage, error) {
	var empty api.MemoryCollectionPage
	vault, err := c.memoryVaultID(ctx)
	if err != nil {
		return empty, err
	}
	page, err := c.API().ListMemoryCollections(ctx)
	if err != nil {
		return empty, memoryDiscoveryError(err)
	}
	if page == nil || page.Items == nil {
		return empty, &responseDecodeError{err: errors.New("invalid Memory collection page")}
	}
	seen := make(map[string]bool, len(page.Items))
	for _, ref := range page.Items {
		if ref.VaultID != vault || !validUUIDv4(ref.CollectionID) || seen[ref.CollectionID] {
			return empty, &responseDecodeError{err: errors.New("invalid Memory collection identity")}
		}
		seen[ref.CollectionID] = true
	}
	return *page, nil
}

// MemorySources requests a single authorized page. An empty query lists
// observations even when the corresponding text is still being indexed.
func (c *Connection) MemorySources(ctx context.Context, collectionID, q, cursor string, limit int) (api.MemorySourcePage, error) {
	return c.memorySources(ctx, collectionID, q, "", cursor, limit)
}

// SearchMemoryFolder searches a collection-relative folder and its descendants.
func (c *Connection) SearchMemoryFolder(ctx context.Context, collectionID, q, folder, cursor string, limit int) (api.MemorySourcePage, error) {
	folder, ok := api.NormalizeMemorySearchFolder(folder)
	if !ok || q == "" || !utf8.ValidString(q) || strings.ContainsRune(q, 0) || utf8.RuneCountInString(q) > 8192 {
		return api.MemorySourcePage{}, errors.New("invalid Memory folder search")
	}
	return c.memorySources(ctx, collectionID, q, folder, cursor, limit)
}

func (c *Connection) memorySources(ctx context.Context, collectionID, q, folder, cursor string, limit int) (api.MemorySourcePage, error) {
	var empty api.MemorySourcePage
	if limit == 0 {
		limit = 20
	}
	if !validUUIDv4(collectionID) || limit < 1 || limit > 100 ||
		q != "" && strings.TrimSpace(q) == "" || len(cursor) > api.MaxDocumentCursorBytes {
		return empty, errors.New("invalid Memory source request")
	}
	id, err := parseMemoryCollectionID(collectionID)
	if err != nil {
		return empty, err
	}
	vault, err := c.memoryVaultID(ctx)
	if err != nil {
		return empty, err
	}
	query := &apiclient.ListMemorySourcesQuery{Limit: new(int64(limit))}
	if q != "" {
		query.Q = &q
	}
	if folder != "" {
		query.Folder = &folder
	}
	if cursor != "" {
		query.Cursor = &cursor
	}
	page, err := c.API().ListMemorySources(ctx, &apiclient.ListMemorySourcesRequestOptions{
		PathParams: &apiclient.ListMemorySourcesPath{CollectionID: id},
		Query:      query,
	})
	if err != nil {
		return empty, memoryDiscoveryError(err)
	}
	if !validMemorySourcePage(page, vault, collectionID, folder, cursor, limit, q != "") {
		return empty, &responseDecodeError{err: errors.New("invalid Memory source page")}
	}
	return *page, nil
}

var memoryCursorEnvelope = regexp.MustCompile(`^[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+$`)

func validMemorySourcePage(page *api.MemorySourcePage, vault, collection, folder, cursor string, limit int, search bool) bool {
	if page == nil || page.Items == nil || len(page.Items) > limit || page.Total < len(page.Items) ||
		page.CompleteAsOf.IsZero() || page.CompleteAsOf.Location() != time.UTC {
		return false
	}
	switch page.CaptureMode {
	case "native", "polling", "starting":
	default:
		return false
	}
	if page.Next != "" {
		if page.Next == cursor || len(page.Next) > api.MaxDocumentCursorBytes || !memoryCursorEnvelope.MatchString(page.Next) ||
			len(page.Items) != limit || page.Total <= limit {
			return false
		}
	} else if cursor == "" && page.Total != len(page.Items) {
		return false
	}
	seen := make(map[string]bool, len(page.Items))
	for i, item := range page.Items {
		if !validMemoryOKF(item.OKF) || item.VaultID != vault || item.CollectionID != collection ||
			!validUUIDv4(item.LineageID) || seen[item.LineageID] || !validUUIDv4(item.ContentVersionID) ||
			item.NodeID <= 0 || item.Size < 0 || !canonical.IsSHA256Hex(item.SHA256) ||
			item.ObservedAt.IsZero() || item.ObservedAt.Location() != time.UTC ||
			!api.ValidMemorySourceRef(item.Path) || !strings.EqualFold(path.Ext(item.Path), ".md") ||
			strings.HasPrefix(item.Path, ".") || strings.Contains(item.Path, "/.") ||
			folder != "" && !strings.HasPrefix(item.Path, folder+"/") ||
			i > 0 && page.Items[i-1].Path >= item.Path {
			return false
		}
		seen[item.LineageID] = true
		switch item.Readiness {
		case "ready", "partial", "pending", "not_indexed":
		default:
			return false
		}
		if item.Snippet != "" && (!search || item.Readiness == "pending" || utf8.RuneCountInString(item.Snippet) > 240) {
			return false
		}
	}
	return true
}
