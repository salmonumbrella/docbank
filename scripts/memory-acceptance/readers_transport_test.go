//go:build memory_acceptance

package acceptance

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"go.kenn.io/docbank/internal/apiclient"
	"go.kenn.io/docbank/internal/daemonconn"
)

const readerBase = "/api/v1/memory/"

// Discover only inside this fixture. Ensure could start a daemon in the
// test runner's own home. Recheck the process after every daemon restart.
func (r *rig) readerEndpoint(ctx context.Context) (string, string) {
	r.t.Helper()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	rec, _, ok, err := daemonconn.Find(ctx, r.home)
	addr, parseErr := netip.ParseAddrPort(rec.Address)
	if err != nil || !ok || r.docbank == nil || rec.PID != r.docbank.Process.Pid ||
		parseErr != nil || !addr.Addr().IsLoopback() || addr.Port() == 0 || rec.Metadata["api_key"] == "" {
		if ctx.Err() != nil {
			r.t.Fatalf("fixture daemon lookup deadline: %v", ctx.Err())
		}
		r.t.Fatal("missing authenticated fixture daemon")
	}
	return "http://" + addr.String(), rec.Metadata["api_key"]
}

func (r *rig) readerClient(ctx context.Context) *apiclient.Client {
	r.t.Helper()
	return r.readerConnection(ctx).API()
}

func (r *rig) readerConnection(ctx context.Context) *daemonconn.Connection {
	r.t.Helper()
	base, key := r.readerEndpoint(ctx)
	return daemonconn.New(base, key)
}

// Inspect wire responses independently of the generated clients used by
// the CLI and MCP, including fields clients would discard on errors.
func (r *rig) readerHTTP(ctx context.Context, method, path string, body any) (int, []byte) {
	r.t.Helper()
	base, key := r.readerEndpoint(ctx)
	return r.readerRequest(ctx, base, key, method, path, body)
}

func (r *rig) readerRequest(ctx context.Context, base, key, method, path string, body any) (int, []byte) {
	r.t.Helper()
	if !strings.HasPrefix(path, "/api/") {
		r.t.Fatal("non-API request")
	}
	var raw []byte
	var err error
	if body != nil {
		raw, err = json.Marshal(body)
		check(r.t, err)
	}
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, base+path, bytes.NewReader(raw))
	check(r.t, err)
	req.Header.Set("X-Api-Key", key)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	transport := &http.Transport{DisableKeepAlives: true}
	resp, err := transport.RoundTrip(req) // No proxy or redirects.
	if err != nil {
		r.t.Fatal("fixture HTTP request failed")
	}
	defer resp.Body.Close()
	const limit = 8 << 20
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	check(r.t, err)
	if len(data) > limit {
		r.t.Fatal("oversize fixture response")
	}
	return resp.StatusCode, data
}

func (r *rig) readerPost(ctx context.Context, op string, body, out any) {
	r.t.Helper()
	status, data := r.readerHTTP(ctx, http.MethodPost, readerBase+op, body)
	if status != http.StatusOK || json.Unmarshal(data, out) != nil {
		r.t.Fatalf("invalid %s response (HTTP %d)", op, status)
	}
}

func (r *rig) readerDenied(ctx context.Context, op string, body any, status int, code string) {
	r.t.Helper()
	got, raw := r.readerHTTP(ctx, http.MethodPost, readerBase+op, body)
	if got != status || !readerProblem(raw, code) {
		r.t.Fatalf("%s expected %d %s without evidence, got HTTP %d", op, status, code, got)
	}
}

func readerProblem(raw []byte, code string) bool {
	var p struct {
		Code string `json:"code"`
	}
	return json.Unmarshal(raw, &p) == nil && p.Code == code && readerNoEvidence(raw)
}

func readerNoEvidence(raw []byte) bool {
	for _, key := range []string{"observation", "data_base64", "items", "snippet", "same_path_unproven", "headings", "next_cursor", "total"} {
		if bytes.Contains(raw, []byte(`"`+key+`"`)) {
			return false
		}
	}
	return true
}

func (r *rig) readerTool(ctx context.Context, tool string, args any) (*mcp.CallToolResult, error) {
	r.t.Helper()
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if !r.ownsDoc(ctx) {
		return nil, errors.New("no fixture daemon for MCP")
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "reader-fixture", Version: "1"}, nil)
	session, err := client.Connect(ctx, &mcp.CommandTransport{Command: r.command(ctx, "docbank", "mcp")}, nil)
	if err != nil {
		return nil, errors.New("fixture MCP initialization failed")
	}
	result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: args})
	closeErr := session.Close()
	if err != nil || closeErr != nil || result == nil || result.StructuredContent == nil {
		return nil, fmt.Errorf("invalid MCP exchange for %s", tool)
	}
	return result, nil
}

func (r *rig) readerMCP(ctx context.Context, tool string, args, out any) error {
	result, err := r.readerTool(ctx, tool, args)
	if err != nil {
		return err
	}
	data, err := json.Marshal(result.StructuredContent)
	if result.IsError || err != nil || json.Unmarshal(data, out) != nil {
		return fmt.Errorf("MCP %s did not return the expected structured result", tool)
	}
	return nil
}

type readerSource struct {
	receipt
	Readiness string `json:"readiness"`
	Snippet   string `json:"snippet"`
}

type readerList struct {
	Items []readerSource `json:"items"`
	Total int            `json:"total"`
	Next  string         `json:"next"`
	Scan  time.Time      `json:"complete_as_of"`
	Mode  string         `json:"capture_mode"`
}

func readerSourcesPath(collection, q, cursor string, limit int) string {
	values := url.Values{"limit": {fmt.Sprint(limit)}}
	if q != "" {
		values.Set("q", q)
	}
	if cursor != "" {
		values.Set("cursor", cursor)
	}
	return readerBase + "collections/" + collection + "/sources?" + values.Encode()
}

func (r *rig) readerListPage(ctx context.Context, q, cursor string, limit int) (readerList, bool) {
	r.t.Helper()
	path := readerSourcesPath(r.collection, q, cursor, limit)
	status, raw := r.readerHTTP(ctx, http.MethodGet, path, nil)
	// A scan can complete between selection and the final authorization
	// check. Restart a stale first page as instructed by the API. Never
	// count a conflict as an unknown inventory or silently reuse a cursor.
	for attempt := 0; attempt < 2 && cursor == "" && status == http.StatusConflict && readerProblem(raw, "memory_stale"); attempt++ {
		status, raw = r.readerHTTP(ctx, http.MethodGet, path, nil)
	}
	if status == 503 && readerProblem(raw, "memory_unknown") {
		return readerList{}, false
	}
	var page readerList
	if status != 200 || json.Unmarshal(raw, &page) != nil || page.Items == nil ||
		page.Scan.IsZero() || page.Mode == "" || page.Total < len(page.Items) || len(page.Items) > limit {
		r.t.Fatalf("invalid Memory source page (HTTP %d)", status)
	}
	return page, true
}

// A refreshed scan timestamp isn't an acknowledgement. Compare every other
// field, reserving strict time equality for pinned historical observations.
func (page readerList) contains(want receipt, ready bool) bool {
	for _, item := range page.Items {
		if sameLoadVersion(item.receipt, want) && (!ready || item.Readiness == "ready") {
			return true
		}
	}
	return false
}

func (r *rig) readerReady(ctx context.Context, want ...receipt) {
	r.t.Helper()
	var last string
	err := await(ctx, func(ctx context.Context) bool {
		page, ok := r.readerListPage(ctx, "", "", 100)
		if !ok {
			last = "inventory not published"
			return false
		}
		for _, a := range want {
			if !page.contains(a, true) {
				last = fmt.Sprintf("total=%d items=%d accepted=%t", page.Total, len(page.Items), page.contains(a, false))
				return false
			}
		}
		return true
	})
	if err != nil {
		r.t.Fatalf("reader readiness: %s: %v", last, err)
	}
}
