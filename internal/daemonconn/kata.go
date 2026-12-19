package daemonconn

import (
	"context"
	"errors"
	"net/http"
	"unicode/utf8"

	"github.com/doordash-oss/oapi-codegen-dd/v3/pkg/runtime"
	"go.kenn.io/docbank/internal/apiclient"
	"go.kenn.io/docbank/internal/kataevidence"
)

func (c *Connection) CiteKataEvidence(ctx context.Context, request kataevidence.CiteRequest) (kataevidence.Issue, error) {
	var response *http.Response
	_, err := c.apiWithResponse(&response).CiteKataEvidence(runtime.WithStreamingResponse(ctx), &apiclient.CiteKataEvidenceRequestOptions{Body: &request})
	if err != nil {
		return kataevidence.Issue{}, err
	}
	defer func() { _ = response.Body.Close() }()
	var transport struct {
		kataevidence.Issue

		Schema string `json:"$schema,omitzero"`
	}
	if err := decodeCitationResponse(response, &transport, 3<<20); err != nil {
		return kataevidence.Issue{}, &responseDecodeError{err: err}
	}
	if transport.UID == "" || transport.QualifiedRef == "" {
		return kataevidence.Issue{}, &responseDecodeError{err: errors.New("kata issue response is missing its identity; retry creates with the same key")}
	}
	return transport.Issue, nil
}

func (c *Connection) KataContext(ctx context.Context, request kataevidence.ContextRequest) (kataevidence.Context, error) {
	if request.Issue == "" || len(request.Issue) > 256 || request.Offset < 0 || request.Offset > kataevidence.MaxContextOffset {
		return kataevidence.Context{}, kataevidence.ErrInvalid
	}
	var response *http.Response
	_, err := c.apiWithResponse(&response).GetKataContext(runtime.WithStreamingResponse(ctx), &apiclient.GetKataContextRequestOptions{Body: &request})
	if err != nil {
		return kataevidence.Context{}, err
	}
	defer func() { _ = response.Body.Close() }()
	var transport struct {
		kataevidence.Context

		Schema string `json:"$schema,omitzero"`
	}
	if err := decodeCitationResponse(response, &transport, 3<<20); err != nil {
		return kataevidence.Context{}, &responseDecodeError{err: err}
	}
	if transport.Issue.UID == "" || len(transport.Passages) > kataevidence.ContextPageSize || transport.NextOffset != 0 &&
		(transport.NextOffset != request.Offset+len(transport.Passages) || transport.NextOffset > kataevidence.MaxContextOffset) {
		return kataevidence.Context{}, &responseDecodeError{err: errors.New("kata context response is invalid")}
	}
	return transport.Context, nil
}

func (c *Connection) KataIssues(ctx context.Context, request kataevidence.CitingRequest) (kataevidence.Citing, error) {
	if !request.Valid() {
		return kataevidence.Citing{}, kataevidence.ErrInvalid
	}
	var response *http.Response
	_, err := c.apiWithResponse(&response).ListKataIssues(runtime.WithStreamingResponse(ctx), &apiclient.ListKataIssuesRequestOptions{Body: &request})
	if err != nil {
		return kataevidence.Citing{}, err
	}
	defer func() { _ = response.Body.Close() }()
	var transport struct {
		kataevidence.Citing

		Schema string `json:"$schema,omitzero"`
	}
	if err := decodeCitationResponse(response, &transport, 3<<20); err != nil {
		return kataevidence.Citing{}, &responseDecodeError{err: err}
	}
	if transport.Issues == nil || len(transport.Issues) > kataevidence.CitingPageSize || len(transport.NextCursor) > kataevidence.MaxCursorBytes {
		return kataevidence.Citing{}, &responseDecodeError{err: errors.New("invalid Kata issues page")}
	}
	for _, issue := range transport.Issues {
		if issue.UID == "" || issue.QualifiedRef == "" || utf8.RuneCountInString(issue.Title) > kataevidence.MaxTitleChars ||
			len(issue.Entries) == 0 || len(issue.Entries) > kataevidence.MaxEntries {
			return kataevidence.Citing{}, &responseDecodeError{err: errors.New("invalid citing Kata issue")}
		}
	}
	return transport.Citing, nil
}
