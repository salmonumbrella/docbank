package kataevidence

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/doordash-oss/oapi-codegen-dd/v3/pkg/runtime"
	"go.kenn.io/docbank/internal/config"
	wire "go.kenn.io/kata/pkg/client/generated"
)

const (
	CursorRejectedMessage    = "The cursor no longer matches Kata's visible projects or filters. Restart without a cursor."
	LookupUnsupportedMessage = "Listing citing issues requires Kata API 0.43.0 or newer. Cite and context still work."
	operationTimeout         = 10 * time.Second
	maxRequestBytes          = 1 << 20
	maxResponseBytes         = 2 << 20
)

type Issue struct {
	UID          string                    `json:"uid"`
	ShortID      string                    `json:"short_id"`
	Title        string                    `json:"title"`
	Body         string                    `json:"body"`
	Metadata     map[string]jsontext.Value `json:"metadata"`
	QualifiedRef string                    `json:"qualified_ref"`
}

// ClientError exposes only an HTTP status and a recognized machine code. Remote
// error messages and transport details can contain credentials or issue data.
type ClientError struct {
	Status int
	Code   string
	cause  error
}

// SupportedSchemaRange describes the Kata API schemas accepted by this client.
func SupportedSchemaRange() string {
	return ">=0.21.0, <1.0.0"
}

func (e *ClientError) Error() string {
	switch e.Code {
	case "lookup_unsupported":
		return LookupUnsupportedMessage
	case "cursor_rejected":
		return CursorRejectedMessage
	case "incompatible_api":
		return "unsupported Kata API schema: require " + SupportedSchemaRange()
	}
	return fmt.Sprintf("Kata request failed (status %d, code %s)", e.Status, e.Code)
}

func (e *ClientError) Unwrap() error { return e.cause }

func IsGuardConflict(err error) bool {
	var target *ClientError
	return errors.As(err, &target) && target.Status == http.StatusConflict && target.Code == "metadata_guard_failed"
}

// Client uses only the explicitly resolved Docbank connection.
type Client struct {
	project         string
	allowedProjects []string
	api             *wire.Client
	http            *http.Client
	projects        map[string]int64
	schema          schemaVersion
}

func NewClient(cfg config.KataConnection) *Client {
	c := &Client{project: cfg.Project, allowedProjects: cfg.AllowedProjects, projects: make(map[string]int64),
		http: &http.Client{Timeout: operationTimeout, Transport: boundedTransport{base: http.DefaultTransport},
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
	// NewDefaultClient fails only when an option fails; both options are infallible.
	c.api, _ = wire.NewDefaultClient(cfg.Endpoint, runtime.WithHTTPClient(httpDoer{c.http}), runtime.WithRequestEditorFn(func(_ context.Context, req *http.Request) error {
		req.Header.Set("Authorization", "Bearer "+cfg.APIKey)
		// Unknown write outcomes belong to evidence reconciliation, not HTTP retries.
		req.GetBody = nil
		return nil
	}))
	return c
}

type httpDoer struct{ *http.Client }

func (d httpDoer) Do(ctx context.Context, req *http.Request) (*http.Response, error) {
	return d.Client.Do(req.WithContext(ctx)) // #nosec G704 -- Generated Kata routes use the operator-configured endpoint.
}

func requestError(ctx context.Context, err error) error {
	if own, ok := errors.AsType[*ClientError](err); ok {
		return own
	}
	failure := &ClientError{Code: "request_failed", cause: safeCause(ctx, err)}
	if status, ok := errors.AsType[*runtime.ClientAPIError](err); ok {
		failure.Status = status.StatusCode()
	}
	if envelope, ok := errors.AsType[wire.ErrorEnvelope](err); ok {
		switch envelope.ErrorData.Code {
		case "metadata_guard_failed", "token_invalid", "idempotency_deleted":
			failure.Code = envelope.ErrorData.Code
		}
	}
	return failure
}

// CheckProject applies the configured write scope before replay reconciliation.
func (c *Client) CheckProject(ref string) error {
	_, _, err := c.splitRef(ref, true)
	return err
}

func (c *Client) ensureSchema(ctx context.Context) error {
	if c.schema.supports(21) {
		return nil
	}
	var response wire.HealthResponseBody
	raw, err := c.api.HealthWithResponse(ctx)
	if err != nil {
		return requestError(ctx, err)
	}
	if err := decodeResponseNumbers(raw.Body, &response); err != nil {
		return err
	}
	if response.APISchemaVersion != nil {
		c.schema = parseSchema(*response.APISchemaVersion)
	}
	if !c.schema.supports(21) {
		return &ClientError{Code: "incompatible_api"}
	}
	return nil
}

func (c *Client) projectID(ctx context.Context, project string) (int64, error) {
	if err := c.ensureSchema(ctx); err != nil {
		return 0, err
	}
	if id := c.projects[project]; id != 0 {
		return id, nil
	}
	projects, err := c.visibleProjects(ctx)
	if err != nil {
		return 0, err
	}
	for _, p := range projects {
		if p.Name == project && p.Active && p.ID > 0 && p.DeletedAt == nil {
			c.projects[project] = p.ID
			return p.ID, nil
		}
	}
	return 0, &ClientError{Code: "project_unavailable"}
}

func (c *Client) Get(ctx context.Context, ref string) (Issue, error) {
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	project, id, err := c.splitRef(ref, false)
	if err != nil {
		return Issue{}, err
	}
	return c.get(ctx, project, id)
}

func (c *Client) get(ctx context.Context, project, id string) (Issue, error) {
	if !validID(id) {
		return Issue{}, &ClientError{Code: "invalid_response"}
	}
	projectID, err := c.projectID(ctx, project)
	if err != nil {
		return Issue{}, err
	}
	// Depth zero returns only the source issue, without its discussion or neighbors.
	var response wire.ReachableGraphResponseBody
	raw, err := c.api.ReachableIssueGraphWithResponse(ctx, &wire.ReachableIssueGraphRequestOptions{PathParams: &wire.ReachableIssueGraphPath{ProjectID: projectID, Ref: id}, Query: &wire.ReachableIssueGraphQuery{Depth: new("0")}})
	if err != nil {
		return Issue{}, requestError(ctx, err)
	}
	if err := decodeResponseNumbers(raw.Body, &response); err != nil {
		return Issue{}, err
	}
	if len(response.Nodes) != 1 || response.Nodes[0].UID != response.SourceUID {
		return Issue{}, &ClientError{Code: "invalid_response"}
	}
	node := response.Nodes[0]
	return fromIssue(wire.ShowIssueOut{UID: node.UID, ShortID: node.ShortID, Title: node.Title, Body: node.Body, Metadata: node.Metadata}, project)
}

func fromIssue(source wire.ShowIssueOut, project string) (Issue, error) {
	issue := Issue{UID: source.UID, ShortID: source.ShortID, Title: source.Title, Body: source.Body, Metadata: make(map[string]jsontext.Value, len(source.Metadata))}
	if !validID(issue.UID) || !validID(issue.ShortID) {
		return Issue{}, &ClientError{Code: "invalid_response"}
	}
	for key, value := range source.Metadata {
		data, err := json.Marshal(value)
		if err != nil {
			return Issue{}, &ClientError{Code: "invalid_response"}
		}
		issue.Metadata[key] = data
	}
	issue.QualifiedRef = project + "#" + issue.ShortID
	return issue, nil
}

func validKey(key string) bool {
	return strings.TrimSpace(key) != "" && len(key) <= 4096 && !strings.ContainsAny(key, "\r\n")
}

func (c *Client) Create(ctx context.Context, key, title, body string, metadata map[string]jsontext.Value) (Issue, error) {
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	if !validKey(key) || strings.TrimSpace(title) == "" {
		return Issue{}, &ClientError{Code: "invalid_request"}
	}
	projectID, err := c.projectID(ctx, c.project)
	if err != nil {
		return Issue{}, err
	}
	values := make(map[string]any, len(metadata))
	for key, value := range metadata {
		values[key] = value
	}
	var response wire.MutationResponseBody
	raw, err := c.api.CreateIssueWithResponse(ctx, &wire.CreateIssueRequestOptions{PathParams: &wire.CreateIssuePath{ProjectID: strconv.FormatInt(projectID, 10)}, Header: &wire.CreateIssueHeaders{IdempotencyKey: &key}, Body: &wire.CreateIssueBody{Actor: new("docbank"), ForceNew: new(true), Title: title, Body: &body, Metadata: values}})
	if err != nil {
		return Issue{}, requestError(ctx, err)
	}
	if err := decodeResponseNumbers(raw.Body, &response); err != nil {
		return Issue{}, err
	}
	return c.get(ctx, c.project, response.Issue.UID)
}

// FindMarker includes closed issues and follows issues moved to another project.
func (c *Client) FindMarker(ctx context.Context, marker string) (*Issue, error) {
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	if marker == "" || len(marker) > maxRequestBytes {
		return nil, &ClientError{Code: "invalid_request"}
	}
	if err := c.ensureSchema(ctx); err != nil {
		return nil, err
	}
	query := &wire.ListAllIssuesQuery{Meta: []string{"docbank.action=" + marker}, Sort: new(wire.ListAllIssuesQuerySort("oldest")), Limit: new(int64(1))}
	raw, err := c.api.ListAllIssuesWithResponse(ctx, &wire.ListAllIssuesRequestOptions{Query: query})
	if globalSearchDenied(err) {
		// Search every visible project before creating a new issue.
		projects, listErr := c.visibleProjects(ctx)
		if listErr != nil {
			return nil, listErr
		}
		for _, project := range projects {
			query.ProjectID = &project.ID
			raw, err = c.api.ListAllIssuesWithResponse(ctx, &wire.ListAllIssuesRequestOptions{Query: query})
			if err != nil {
				return nil, requestError(ctx, err)
			}
			var matches wire.ListAllIssuesResponseBody
			if decodeErr := decodeResponseNumbers(raw.Body, &matches); decodeErr != nil {
				return nil, decodeErr
			}
			if len(matches.Issues) > 0 {
				break
			}
		}
		if len(projects) == 0 {
			return nil, nil //nolint:nilnil // No visible projects means no visible marker.
		}
	}
	if err != nil {
		return nil, requestError(ctx, err)
	}
	var response wire.ListAllIssuesResponseBody
	if err := decodeResponseNumbers(raw.Body, &response); err != nil {
		return nil, err
	}
	if len(response.Issues) == 0 {
		return nil, nil //nolint:nilnil // A missing marker is a successful lookup.
	}
	issue, err := listedIssue(response.Issues[0])
	return &issue, err
}

func listedIssue(found wire.ListGlobalIssueOut) (Issue, error) {
	if !config.ValidKataProject(found.ProjectName) {
		return Issue{}, &ClientError{Code: "invalid_response"}
	}
	return fromIssue(wire.ShowIssueOut{UID: found.UID, ShortID: found.ShortID, Title: found.Title, Body: found.Body, Metadata: found.Metadata}, found.ProjectName)
}

func globalSearchDenied(err error) bool {
	failure, ok := errors.AsType[*runtime.ClientAPIError](err)
	return ok && (failure.StatusCode() == 401 || failure.StatusCode() == 403 || failure.StatusCode() == 404)
}

func (c *Client) visibleProjects(ctx context.Context) ([]wire.ProjectOut, error) {
	var response wire.ListProjectsResponseBody
	raw, err := c.api.ListProjectsWithResponse(ctx, &wire.ListProjectsRequestOptions{})
	if err != nil {
		return nil, requestError(ctx, err)
	}
	if err := decodeResponseNumbers(raw.Body, &response); err != nil {
		return nil, err
	}
	return response.Projects, nil
}

// ListEvidence reads one stable-order page, including closed issues.
func (c *Client) ListEvidence(ctx context.Context, cursor string) ([]Issue, string, error) {
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	if err := c.ensureSchema(ctx); err != nil {
		return nil, "", err
	}
	if !c.schema.supports(43) {
		return nil, "", &ClientError{Code: "lookup_unsupported"}
	}
	query := &wire.ListAllIssuesQuery{Meta: []string{MetadataKey}, Compact: new(true),
		Sort: new(wire.ListAllIssuesQuerySort("oldest")), Limit: new(int64(CitingPageSize))}
	if cursor != "" {
		query.Cursor = &cursor
	}
	options := &wire.ListAllIssuesRequestOptions{Query: query}
	raw, err := c.api.ListAllIssuesWithResponse(ctx, options)
	if globalSearchDenied(err) {
		// Keep the complete visible catalog in one cursor-bound query.
		projects, listErr := c.visibleProjects(ctx)
		if listErr != nil || len(projects) == 0 {
			return nil, "", listErr
		}
		for _, project := range projects {
			query.ProjectIds = append(query.ProjectIds, project.ID)
		}
		raw, err = c.api.ListAllIssuesWithResponse(ctx, options)
	}
	if err != nil {
		if failure, ok := errors.AsType[*runtime.ClientAPIError](err); ok && cursor != "" && failure.StatusCode() == http.StatusBadRequest {
			return nil, "", &ClientError{Status: http.StatusBadRequest, Code: "cursor_rejected"}
		}
		return nil, "", requestError(ctx, err)
	}
	var page wire.ListAllIssuesResponseBody
	if err := decodeResponseNumbers(raw.Body, &page); err != nil {
		return nil, "", err
	}
	next := ""
	if page.NextCursor != nil {
		next = *page.NextCursor
	}
	if page.Issues == nil || len(page.Issues) > CitingPageSize || len(next) > MaxCursorBytes ||
		page.Truncated && next == "" || next != "" && next == cursor {
		return nil, "", &ClientError{Code: "invalid_response"}
	}
	issues := make([]Issue, 0, len(page.Issues))
	for _, row := range page.Issues {
		issue, err := listedIssue(row)
		if err != nil {
			return nil, "", err
		}
		if row.Oversized != nil && *row.Oversized {
			// Kata drops the metadata of compact rows larger than 64 KiB.
			issue, err = c.Get(ctx, issue.QualifiedRef)
			if err != nil {
				return nil, "", err
			}
			if issue.UID != row.UID {
				return nil, "", &ClientError{Code: "invalid_response"}
			}
		}
		issues = append(issues, issue)
	}
	return issues, next, nil
}

func (c *Client) Patch(ctx context.Context, ref, key string, previous, value jsontext.Value) (Issue, error) {
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	project, id, err := c.splitRef(ref, true)
	if err != nil {
		return Issue{}, err
	}
	if key == "" || !value.IsValid() || previous != nil && (!previous.IsValid() || string(bytes.TrimSpace(previous)) == "null") {
		return Issue{}, &ClientError{Code: "invalid_request"}
	}
	guard := &wire.MetadataPatchGuard_OneOf{}
	if previous == nil {
		guard.N, guard.B = 2, wire.MetadataPatchGuard_OneOf_1{Key: key, IfAbsent: wire.True}
	} else {
		guard.N, guard.A = 1, wire.MetadataPatchGuard_OneOf_0{Key: key, IfValue: string(previous)}
	}
	projectID, err := c.projectID(ctx, project)
	if err != nil {
		return Issue{}, err
	}
	var response wire.PatchIssueMetadataResponseBody
	raw, err := c.api.PatchIssueMetadataWithResponse(ctx, &wire.PatchIssueMetadataRequestOptions{PathParams: &wire.PatchIssueMetadataPath{ProjectID: projectID, Ref: id}, Body: &wire.PatchIssueMetadataBody{Actor: new("docbank"), Patch: map[string]any{key: value}, Guard: &wire.MetadataPatchGuard{MetadataPatchGuard_OneOf: guard}}})
	if err != nil {
		return Issue{}, requestError(ctx, err)
	}
	if err := decodeResponseNumbers(raw.Body, &response); err != nil {
		return Issue{}, err
	}
	saved := response.Issue
	return fromIssue(wire.ShowIssueOut{UID: saved.UID, ShortID: saved.ShortID, Title: saved.Title, Body: saved.Body, Metadata: saved.Metadata}, project)
}

func (c *Client) Comment(ctx context.Context, ref, key, body string) error {
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	project, id, err := c.splitRef(ref, true)
	if err != nil {
		return err
	}
	if !validKey(key) {
		return &ClientError{Code: "invalid_request"}
	}
	projectID, err := c.projectID(ctx, project)
	if err != nil {
		return err
	}
	_, err = c.api.CreateCommentWithResponse(ctx, &wire.CreateCommentRequestOptions{PathParams: &wire.CreateCommentPath{ProjectID: strconv.FormatInt(projectID, 10), Ref: id}, Header: &wire.CreateCommentHeaders{IdempotencyKey: &key}, Body: &wire.CreateCommentBody{Actor: new("docbank"), Body: body}})
	if err != nil {
		return requestError(ctx, err)
	}
	return nil
}

// GetComments reads the issue discussion once, within the response limit.
func (c *Client) GetComments(ctx context.Context, ref string) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	project, id, err := c.splitRef(ref, true)
	if err != nil {
		return nil, err
	}
	projectID, err := c.projectID(ctx, project)
	if err != nil {
		return nil, err
	}
	raw, err := c.api.ShowIssueWithResponse(ctx, &wire.ShowIssueRequestOptions{PathParams: &wire.ShowIssuePath{ProjectID: projectID, Ref: id}})
	if err != nil {
		return nil, requestError(ctx, err)
	}
	var response wire.ShowIssueResponseBody
	if err := decodeResponseNumbers(raw.Body, &response); err != nil {
		return nil, err
	}
	comments := make([]string, 0, len(response.Comments))
	for _, comment := range response.Comments {
		comments = append(comments, comment.Body)
	}
	return comments, nil
}

// boundedTransport enforces Docbank's limits without owning Kata wire types.
type boundedTransport struct{ base http.RoundTripper }

func (b boundedTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Body != nil {
		data, err := io.ReadAll(io.LimitReader(req.Body, maxRequestBytes+1))
		_ = req.Body.Close()
		if err != nil || len(data) > maxRequestBytes {
			return nil, &ClientError{Code: "request_too_large"}
		}
		req.Body = io.NopCloser(bytes.NewReader(data))
	}
	response, err := b.base.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, maxResponseBytes+1))
	_ = response.Body.Close()
	if err != nil {
		return nil, &ClientError{Status: response.StatusCode, Code: "response_read_failed", cause: safeCause(req.Context(), err)}
	}
	if len(data) > maxResponseBytes {
		return nil, &ClientError{Status: response.StatusCode, Code: "response_too_large"}
	}
	response.Body = io.NopCloser(bytes.NewReader(data))
	return response, nil
}

func validID(id string) bool {
	if id == "" || len(id) > 128 {
		return false
	}
	for _, r := range id {
		if (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '-' && r != '_' {
			return false
		}
	}
	return true
}

func (c *Client) splitRef(ref string, write bool) (string, string, error) {
	project, id := c.project, ref
	if p, tail, ok := strings.Cut(ref, "#"); ok {
		project, id = p, tail
	}
	if !config.ValidKataProject(project) || !validID(id) {
		return "", "", &ClientError{Code: "invalid_reference"}
	}
	if write && project != c.project && !slices.Contains(c.allowedProjects, project) {
		return "", "", &ClientError{Code: "wrong_project"}
	}
	return project, id, nil
}

type schemaVersion struct {
	minor, patch int
	prerelease   bool
}

func (v schemaVersion) supports(minor int) bool {
	return v.minor > minor || v.minor == minor && (v.patch > 0 || !v.prerelease)
}

func parseSchema(version string) schemaVersion {
	version = strings.TrimPrefix(version, "v")
	core, _, _ := strings.Cut(version, "+")
	core, prerelease, _ := strings.Cut(core, "-")
	parts := strings.Split(core, ".")
	if len(parts) != 3 {
		return schemaVersion{}
	}
	var numbers [3]int
	for i, part := range parts {
		n, err := strconv.Atoi(part)
		if err != nil || n < 0 || strconv.Itoa(n) != part {
			return schemaVersion{}
		}
		numbers[i] = n
	}
	if numbers[0] != 0 {
		return schemaVersion{}
	}
	return schemaVersion{minor: numbers[1], patch: numbers[2], prerelease: prerelease != ""}
}

// Retain only standard cancellation causes, never transport errors containing URLs.
func safeCause(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return context.DeadlineExceeded
	}
	return nil
}

// Generated metadata maps use any. Keep opaque JSON integers exact when
// adapting them back into raw evidence for subsequent guarded writes.
func decodeResponseNumbers(data []byte, target any) error {
	rawValues := json.UnmarshalFunc(func(data []byte, value *any) error {
		*value = jsontext.Value(data).Clone()
		return nil
	})
	if err := json.Unmarshal(data, target, json.WithUnmarshalers(rawValues)); err != nil {
		return &ClientError{Code: "invalid_response"}
	}
	return nil
}
