//go:build memory_acceptance

package acceptance

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"go.kenn.io/docbank/document"
)

const (
	okfPlain       = "probe/plain.md"
	okfMinimal     = "probe/minimal.md"
	okfRestore     = "probe/sub/restore.md"
	okfTypeOnly    = "---\ntype: Guide\n---\n"
	okfDescription = "Recover a copy without replacing the original."
	okfFields      = `---
type: Guide
title: Restore a copy
description: Recover a copy without replacing the original.
generated: { by: fixture/writer, at: "2026-03-08T12:00:00Z" }
`
	okfGuide = okfFields + "---\n"
)

func TestOKFCatalogProfile(t *testing.T) {
	counts := map[string]int{}
	for path, body := range okfCatalogFiles() {
		n := document.ParseOKF(path, []byte(body))
		counts[n.Kind]++
		state, _ := document.CheckCurated(path, n, false, false)
		if len(n.Errors) > 0 || n.Kind == "concept" && state != "pass" || n.Kind != "concept" && state != "exempt" {
			t.Fatal("catalog classification or profile changed")
		}
		if path == "index.md" {
			var ext struct {
				Fixture struct {
					Labels   []string
					Revision string
				} `yaml:"x-fixture"`
			}
			if n.Version != "0.3" || n.Fields == nil || n.Fields.Decode(&ext) != nil ||
				!slices.Equal(ext.Fixture.Labels, []string{"Log", "Metric"}) || ext.Fixture.Revision != "007" {
				t.Fatal("missing root declaration or nested extension")
			}
		}
	}
	if counts["concept"] != 9 || counts["index"] != 7 || counts["log"] != 2 || len(counts) != 3 {
		t.Fatal("unexpected catalog kinds")
	}
	for _, tc := range okfMetricCases() {
		tc.checkDeadline(t, []byte(tc.body()))
	}
}

func okfCatalogFiles() map[string]string {
	dirs := []string{"metrics", "policies", "tables", "reports", "owners", "terms"}
	root := "---\r\nokf_version: \"0.3\"\r\ntitle: Sample catalog\r\nlicense: MIT\r\nx-fixture: {labels: [Log, Metric], revision: '007'}\r\n---\r\n# Catalog\r\n"
	files := map[string]string{
		"log.md":         "## 2026-12-14\n- Added the [metrics](metrics/index.md).\n",
		"metrics/log.md": "## 2026-12-14\n- Defined [revenue](revenue.md).\n",
	}
	for i, dir := range dirs {
		root += fmt.Sprintf("- [%s](%s/index.md)\r\n", dir, dir)
		index := "# " + dir + "\n- [Revenue](revenue.md)\n"
		files[dir+"/revenue.md"] = strings.Replace(okfGuide, "Restore a copy", dir+" revenue", 1) + "Revenue in " + dir + ".\n"
		if i < 3 {
			index += "- [Costs](costs.md)\n"
			files[dir+"/costs.md"] = strings.Replace(okfGuide, "Restore a copy", dir+" costs", 1) + "Costs in " + dir + ".\n"
		}
		files[dir+"/index.md"] = index
	}

	files["index.md"] = root
	return files
}

const (
	okfSigned     = "2026-03-09T00:00:00Z"
	okfMetricName = "metrics/revenue.md"
)

type okfMetricCase struct{ generated, expiry, prose, tier string }

func okfMetricCases() []okfMetricCase {
	const deadline = "2026-12-31"
	return []okfMetricCase{
		{okfSigned, deadline, "Revenue.", "human-reviewed"},
		{okfSigned, deadline, "New definition.", "human-reviewed"},
		{"2026-03-09T00:00:01Z", deadline, "New definition.", "unverified"},
		{"2026-03-09T00:00:01Z", deadline + "T00:00:00Z", "New definition.", "unverified"},
	}
}

func (tc okfMetricCase) body() string {
	return fmt.Sprintf(`---
type: Metric
title: Revenue
description: Count recognized revenue.
generated: {by: fixture/writer, at: "%s"}
verified: {by: 'human:sample', at: "%s"}
stale_after: %s
---
%s Check again in January.
`, tc.generated, okfSigned, tc.expiry, tc.prose)
}

func (tc okfMetricCase) checkDeadline(t *testing.T, raw []byte) {
	t.Helper()
	boundary := time.Date(2026, 12, 31, 0, 0, 0, 0, time.UTC)
	n := document.ParseOKF(okfMetricName, raw)
	early := document.AssessOKF(n, boundary.Add(-time.Nanosecond))
	due := document.AssessOKF(n, boundary)
	if early.Expiry != "fresh" || due.Expiry != "stale" || due.StaleAfter != tc.expiry || due.StaleAfterUTC == nil ||
		!due.StaleAfterUTC.Equal(boundary) || due.RecordedTier != tc.tier || due.ReviewApplicability != "unknown" {
		t.Fatal("structured December deadline or recorded tier changed")
	}

	if len(due.Verified) != 1 || due.Verified[0].By != "human:sample" || due.Verified[0].At.Format(time.RFC3339) != okfSigned {
		t.Fatal("recorded review disappeared or changed")
	}
}
