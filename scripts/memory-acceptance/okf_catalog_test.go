//go:build memory_acceptance

package acceptance

import (
	"maps"
	"slices"
	"strings"
	"testing"
)

// Six child indexes plus the root, nine concepts and two authored logs.
func okfCatalog(t *testing.T) {
	ctx := t.Context()
	r := start(ctx, t)
	r.enrollWithInterval(ctx, "3s")
	files := okfCatalogFiles()
	refs := map[string]receipt{}
	var notes []receipt
	for _, name := range slices.Sorted(maps.Keys(files)) {
		a := r.checkpointPath(ctx, name, files[name])
		refs[name] = a
		notes = append(notes, a)
	}
	r.readerReady(ctx, notes...)
	a := refs["index.md"]
	before := r.okfSnapshot(ctx)
	report := r.okfValidate(ctx, "", "", false)
	page := r.okfQuery(ctx, "note")
	if report.DeclaredVersion != "0.3" || report.Inspected != 18 || report.Reserved != 9 || report.Concepts != 9 ||
		len(report.Items) != 18 || page.Total != 18 || page.Concepts != 9 || len(page.Items) != 18 {
		t.Fatal("bundle declaration or authored catalog population changed")
	}
	for _, rows := range [][]okfRow{report.Items, page.Items} {
		seen := map[string]bool{}
		for _, row := range rows {
			kind, profile := "concept", "pass"
			switch {
			case row.Path == "log.md" || strings.HasSuffix(row.Path, "/log.md"):
				kind, profile = "log", "exempt"
			case row.Path == "index.md" || strings.HasSuffix(row.Path, "/index.md"):
				kind, profile = "index", "exempt"
			}
			if seen[row.Path] || !sameLoadVersion(row.receipt, refs[row.Path]) || row.OKF.Kind != kind || row.OKF.Profile != profile {
				t.Fatal("catalog membership or file kind changed")
			}
			seen[row.Path] = true
		}
	}
	nav := r.okfBundle(ctx, "navigate", "", "", "")
	if nav.Origin != "stored" || nav.Index == nil || !sameLoadVersion(*nav.Index, a) || string(nav.Bytes) != files["index.md"] || nav.DeclaredVersion != "0.3" {
		t.Fatal("root index metadata or extension bytes changed")
	}
	if r.okfQuery(ctx, "count", "--filter", "type=Log").Total != 0 {
		t.Fatal("catalog label created a Log concept")
	}
	for _, name := range []string{"index.md", "log.md", "metrics/log.md"} {
		if r.okfRead(ctx, refs[name], files[name], false).Profile != "exempt" {
			t.Fatal("reserved catalog file was not readable as authored")
		}
	}
	r.readerVersions(ctx, a)
	r.okfUnchanged(ctx, before)
}

func okfSignOff(t *testing.T) {
	ctx := t.Context()
	r := start(ctx, t)
	r.enrollWithInterval(ctx, "3s")
	root := r.checkpointPath(ctx, "index.md", "---\nokf_version: \"0.3\"\n---\n# Metrics\n- [Revenue](metrics/revenue.md)\n")
	r.readerReady(ctx, root)
	var previous receipt
	for _, tc := range okfMetricCases() {
		body := tc.body()
		a := r.checkpointPath(ctx, okfMetricName, body)
		if a.ContentVersionID == previous.ContentVersionID {
			t.Fatal("metric edit reused a UUID")
		}
		previous = a
		r.readerReady(ctx, a)
		before := r.okfSnapshot(ctx)
		got := r.okfRead(ctx, a, body, false)
		if got.Tier != tc.tier || got.Applicability != "unknown" || got.Profile != "pass" {
			t.Fatal("metric inherited a review or lost an equal-time event")
		}
		report := r.okfValidate(ctx, "--path", a.Path, false)
		if len(report.Items) != 1 || !sameLoadVersion(report.Items[0].receipt, a) || len(report.Items[0].Evidence.Verified) != 1 {
			t.Fatal("sole recorded review disappeared from the selected version")
		}
		event := report.Items[0].Evidence.Verified[0]
		if event.By != "human:sample" || event.At != okfSigned {
			t.Fatal("metric review event changed")
		}
		// Assess the acknowledged original at the two instants without
		// changing the process clock or treating prose as a deadline.
		raw := r.readerOriginal(ctx, a, body)
		tc.checkDeadline(t, raw)
		r.okfUnchanged(ctx, before)
	}
}
