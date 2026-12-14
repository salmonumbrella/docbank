//go:build memory_acceptance

package acceptance

import (
	"context"
	"encoding/json/v2"
	"errors"
	"os/exec"
	"reflect"
	"time"

	"go.kenn.io/docbank/internal/apiclient"
)

// Compare the entire wire report before projecting the fields used by the
// fixture. Only MCP adds the private cache envelope. Never print the bodies.
func okfAcross[T any](ctx context.Context, r *rig, tool string, q, report any, err error, args ...string) T {
	r.t.Helper()
	if err != nil {
		r.t.Fatalf("%s generated request failed", tool)
	}
	raw, err := json.Marshal(report)
	check(r.t, err)
	var http, cli, mcp map[string]any
	check(r.t, json.Unmarshal(raw, &http))
	check(r.t, readJSON(ctx, r.doc, &cli, append(args, "--collection", r.collection)...))
	check(r.t, r.readerMCP(ctx, tool, q, &mcp))
	if mcp["ttlMs"] != float64(0) || mcp["cacheScope"] != "private" {
		r.t.Fatalf("%s missing private MCP cache policy", tool)
	}
	delete(mcp, "ttlMs")
	delete(mcp, "cacheScope")
	if http == nil || !reflect.DeepEqual(http, cli) || !reflect.DeepEqual(http, mcp) {
		r.t.Fatalf("%s disagrees across HTTP, CLI and MCP", tool)
	}
	var out T
	check(r.t, json.Unmarshal(raw, &out))
	return out
}

func (r *rig) okfQueryPage(ctx context.Context, cursor string) okfPage {
	r.t.Helper()
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	q := apiclient.QueryMemoryBody{CollectionID: r.collection, Mode: "note", Folder: "probe", Limit: 1, Cursor: cursor}
	report, err := r.readerClient(ctx).QueryMemory(ctx, &apiclient.QueryMemoryRequestOptions{Body: &q})
	if err != nil || report == nil {
		r.t.Fatal("generated Memory query failed")
	}
	raw, err := json.Marshal(report)
	check(r.t, err)
	var p okfPage
	check(r.t, json.Unmarshal(raw, &p))
	if p.Coverage != "indexed" {
		r.t.Fatal("query did not count the indexed population")
	}
	return p
}

func (r *rig) okfQuery(ctx context.Context, mode string, flags ...string) okfPage {
	r.t.Helper()
	args := append([]string{"memory", "query", "--collection", r.collection, "--mode", mode}, flags...)
	page := okfPage{Total: -1, Concepts: -1}
	check(r.t, readJSON(ctx, r.doc, &page, args...))
	if page.Total < 0 || page.Concepts < 0 || page.Coverage != "indexed" || page.Truncated || page.Next != "" || mode != "count" && page.Total != len(page.Items) {
		r.t.Fatal("unexpected discovery coverage or truncation")
	}
	return page
}

type okfReport struct {
	wire            map[string]any
	DeclaredVersion string   `json:"declared_version"`
	Profile         string   `json:"profile"`
	BaseState       string   `json:"base_state"`
	ProfileState    string   `json:"profile_state"`
	Coverage        string   `json:"coverage"`
	Concepts        int      `json:"concepts"`
	Inspected       int      `json:"inspected"`
	Reserved        int      `json:"reserved"`
	Plain           int      `json:"plain"`
	Items           []okfRow `json:"items"`
	Origin          string   `json:"origin"`
	Paths           []string `json:"paths"`
	Index           *receipt `json:"index_observation"`
	Bytes           []byte   `json:"index_bytes"`
	Date            string   `json:"date"`
	MatchedLogs     int      `json:"matched_logs"`
	EntryCount      int      `json:"entry_count"`
	Logs            []struct {
		receipt
		Entries []struct {
			okfSpan
			Date string `json:"date"`
			Text string `json:"text"`
		} `json:"entries"`
	} `json:"logs"`
}

func (r *rig) okfBundle(ctx context.Context, mode, folder, path, day string) okfReport {
	r.t.Helper()
	q := apiclient.InspectMemoryBundleBody{CollectionID: r.collection, Mode: mode, Folder: folder, Path: path, Date: day}
	args := []string{"memory", "okf", mode}
	if folder != "" {
		args = append(args, "--folder", folder)
	}
	if path != "" {
		args = append(args, "--path", path)
	}
	if day != "" {
		args = append(args, "--date", day)
	}
	request, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	resp, err := r.readerClient(request).InspectMemoryBundle(request, &apiclient.InspectMemoryBundleRequestOptions{Body: &q})
	var report okfReport
	report.wire = okfAcross[map[string]any](ctx, r, "inspect_memory_bundle", q, resp, err, args...)
	raw, err := json.Marshal(resp)
	check(r.t, err)
	check(r.t, json.Unmarshal(raw, &report))
	if report.Coverage != "complete" {
		r.t.Fatal("incomplete bundle inspection")
	}
	return report
}

func (r *rig) okfValidate(ctx context.Context, selector, value string, fail bool) okfReport {
	r.t.Helper()
	var folder, path string
	args := []string{"memory", "okf", "validate", "--collection", r.collection}
	if selector != "" {
		args = append(args, selector, value)
	}
	switch selector {
	case "--folder":
		folder = value
	case "--path":
		path = value
	case "":
	default:
		r.t.Fatal("invalid fixture selector")
	}
	report := r.okfBundle(ctx, "validate", folder, path, "")
	raw, err := r.doc(ctx, append(args, "--strict", "--json")...)
	var exit *exec.ExitError
	if fail {
		if !errors.As(err, &exit) || exit.ExitCode() != 1 {
			r.t.Fatal("strict validation did not return a validation failure")
		}
	} else {
		check(r.t, err)
	}
	var strict map[string]any
	check(r.t, json.Unmarshal(raw, &strict))
	if !reflect.DeepEqual(strict, report.wire) || (report.BaseState != "pass" || report.ProfileState != "pass") != fail {
		r.t.Fatal("strict mode changed the validation report or returned the wrong verdict")
	}
	return report
}

func (r *rig) okfLinks(ctx context.Context, direction string, ref receipt, kind string) okfLinkReport {
	r.t.Helper()
	q := apiclient.ListMemoryLinksBody{CollectionID: r.collection, Direction: direction, LineageID: ref.LineageID, SourceKind: kind}
	args := []string{"memory", "links", "--direction", direction, "--lineage-id", ref.LineageID}
	if kind != "" {
		args = append(args, "--source-kind", kind)
	}
	request, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	resp, err := r.readerClient(request).ListMemoryLinks(request, &apiclient.ListMemoryLinksRequestOptions{Body: &q})
	got := okfAcross[okfLinkReport](ctx, r, "list_memory_links", q, resp, err, args...)
	if got.Occurrences != len(got.Items) || got.Truncated {
		r.t.Fatal("incomplete link population")
	}
	return got
}

func (r *rig) okfInspect(ctx context.Context, a receipt) okfInspection {
	r.t.Helper()
	q := apiclient.InspectMemoryCitationsBody{CollectionID: r.collection, LineageID: a.LineageID}
	request, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	resp, err := r.readerClient(request).InspectMemoryCitations(request, &apiclient.InspectMemoryCitationsRequestOptions{Body: &q})
	return okfAcross[okfInspection](ctx, r, "inspect_memory_citations", q, resp, err, "memory", "citations", "inspect", "--lineage-id", a.LineageID)
}

func (r *rig) okfFind(ctx context.Context, resource string) okfAudit {
	r.t.Helper()
	q := apiclient.FindMemoryCitationsBody{CollectionID: r.collection, Resource: resource}
	request, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	resp, err := r.readerClient(request).FindMemoryCitations(request, &apiclient.FindMemoryCitationsRequestOptions{Body: &q})
	got := okfAcross[okfAudit](ctx, r, "find_memory_citations", q, resp, err, "memory", "citations", "find", "--resource", resource)
	if got.Support != "Support unchecked" || got.Resource != resource || got.Truncated {
		r.t.Fatal("citation audit changed the selector or claimed support")
	}
	return got
}
