package api

import (
	"context"
	"crypto/sha256"
	"encoding/json/v2"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"go.kenn.io/docbank/document"
	"go.kenn.io/docbank/internal/processing"
	"go.kenn.io/docbank/internal/store"
)

const okfTestCollection = "00000000-0000-4000-8000-000000000001"

var okfTestNode atomic.Int64

func fileOKF(name, body string) okfFile {
	id := okfTestNode.Add(1)
	raw := []byte(body)
	return okfFile{
		Ref: store.MemoryObservation{
			CollectionID: okfTestCollection, VaultID: "00000000-0000-4000-8000-000000000002",
			LineageID:        fmt.Sprintf("10000000-0000-4000-8000-%012x", id),
			ContentVersionID: fmt.Sprintf("20000000-0000-4000-8000-%012x", id),
			NodeID:           id, Path: name, Size: int64(len(raw)), SHA256: fmt.Sprintf("%x", sha256.Sum256(raw)),
			ObservedAt: time.Unix(id, 0).UTC(),
		},
		Raw: raw, Readiness: "ready", Selection: okfSelection{Profile: "curated", OwnershipKnown: true},
	}
}

func TestMemoryOKFReportSelectors(t *testing.T) {
	t.Parallel()
	for _, in := range []MemoryOKFRequest{
		{CollectionID: okfTestCollection, Mode: "log", Folder: "ops", Date: "2026-12-14"},
		{CollectionID: okfTestCollection, Mode: "validate", Path: "ops/note.md"},
	} {
		report, err := buildOKF(t.Context(), []okfFile{fileOKF("ops/note.md", "plain")}, in, time.Time{})
		require.NoError(t, err)
		// Promoting the request validator interferes with Huma's schema links.
		_, validates := any(&report).(interface{ Validate() error })
		require.False(t, validates)
		wire, err := json.Marshal(report)
		require.NoError(t, err)
		var echo MemoryOKFRequest
		require.NoError(t, json.Unmarshal(wire, &echo))
		require.Equal(t, in, echo)
	}
}

func TestMemoryOKFInventory(t *testing.T) {
	t.Parallel()
	a := fileOKF("d/a.md", "---\ntype: HowTo\ntitle: A\ndescription: One.\n---\nA")
	b := fileOKF("d/b.md", "---\nx: [\n---\nB")
	b.Readiness, b.ExcludedReason = "not_indexed", "retrieval_excluded"
	log := fileOKF("d/log.md", "# Log\n## yesterday\n* edit\n")
	files := []okfFile{b, log, a, fileOKF("d/sub/c.md", "C"), fileOKF("d-other/no.md", "X")}
	in := MemoryOKFRequest{Mode: "validate", Folder: "d"}
	r, err := buildOKF(t.Context(), files, in, time.Time{})
	require.NoError(t, err)
	require.Len(t, r.Items, 4)
	require.Equal(t, 4, r.Inspected)
	require.Equal(t, 1, r.Concepts)
	require.Equal(t, "not_indexed", r.Items[1].Readiness)
	require.Equal(t, "retrieval_excluded", r.Items[1].ExcludedReason)
	require.Contains(t, r.Items[1].Errors, "invalid_mapping")
	require.Contains(t, r.Items[2].Errors, "log_date")
	require.Equal(t, "fail", r.BaseState)
	require.Contains(t, r.Items[3].Warnings, "missing_type")
	require.Empty(t, r.Items[3].Evidence.Status)
	in.Mode = "navigate"
	nav, err := buildOKF(t.Context(), files, in, time.Time{})
	require.NoError(t, err)
	require.Equal(t, "synthesized", nav.Origin)
	require.Equal(t, []string{"d/a.md", "d/b.md", "d/sub/"}, nav.Paths)
	require.Equal(t, "A", nav.Items[0].Title)
	require.Equal(t, "One.", nav.Items[0].Description)
	require.Nil(t, nav.IndexObservation)
	require.Empty(t, nav.IndexBytes)
}

func TestMemoryOKFIndex(t *testing.T) {
	t.Parallel()
	in := MemoryOKFRequest{Mode: "navigate"}
	for _, prefix := range []string{"# Hand", "<!-- generated -->\r\n# Auto"} {
		index := fileOKF("index.md", prefix+"\r\n* [Z](z.md)\r\n* [A](a.md)\r\n")
		files := []okfFile{index, fileOKF("new.md", "plain")}
		r, err := buildOKF(t.Context(), files, in, time.Time{})
		require.NoError(t, err)
		require.Equal(t, "stored", r.Origin)
		require.Equal(t, index.Raw, r.IndexBytes)
		require.Equal(t, &index.Ref, r.IndexObservation)
		require.Equal(t, "unlisted", r.Drift)
		files[0].Unavailable = true
		_, err = buildOKF(t.Context(), files, in, time.Time{})
		require.Error(t, err)
	}
	index := fileOKF("index.md", "---\nokf_version: \"0.3\"\ntype: Wrong\n---\n# Folder\n* [A](a.md)\n")
	r, err := buildOKF(t.Context(), []okfFile{index}, MemoryOKFRequest{Mode: "validate"}, time.Time{})
	require.NoError(t, err)
	require.Equal(t, "0.3", r.DeclaredVersion)
	require.Zero(t, r.Concepts)
	require.Equal(t, "pass", r.BaseState)
}

func TestMemoryOKFListReferences(t *testing.T) {
	t.Parallel()
	in := MemoryOKFRequest{Mode: "navigate", Folder: "ops"}
	for _, tc := range []struct{ body, drift string }{
		{"* [A](./a%20b.md#start)\n* [Child](/ops/s/index.md)", "none_observed"},
		{"* [A][ref]\n* [Child](s/)\n\n[ref]: /ops/a%20b.md", "none_observed"},
		{"* [A](https://invalid.example/ops/a%20b.md)\n* [Child](s/)", "unlisted"},
		{"* [A](%2e%2e/ops/a%20b.md)\n* [Child](s/)", "unlisted"},
		{"* [A](../../ops/a%20b.md)\n* [Child](s/)", "unlisted"},
		{"* [A](//ops/a%20b.md)\n* [Child](s/)", "unlisted"},
		{"* [A](/ops%2fa%20b.md)\n* [Child](s/)", "unlisted"},
		{"[A](a%20b.md)\n\n* [Child](s/)\n* `[A](a%20b.md)`", "unlisted"},
		{"* [A](a%2520b.md)\n* [Child](s/)", "unlisted"},
		{"* [A](a%20b.md)\n* [Other](s/missing.md)", "unlisted"},
	} {
		idx := fileOKF("ops/index.md", "# Contents\n"+tc.body+"\n")
		r, err := buildOKF(t.Context(), []okfFile{idx, fileOKF("ops/a b.md", "A"), fileOKF("ops/s/index.md", "# Child")}, in, time.Time{})
		require.NoError(t, err)
		require.Equal(t, tc.drift, r.Drift, tc.body)
	}
	idx := fileOKF("ops/index.md", "---\ntype: X\n---\nno list\n")
	r, err := buildOKF(t.Context(), []okfFile{idx}, in, time.Time{})
	require.NoError(t, err)
	require.Equal(t, idx.Raw, r.IndexBytes)
	require.Contains(t, r.Items[0].Errors, "nested_frontmatter")
	require.Contains(t, r.Items[0].Errors, "index_structure")
	require.Equal(t, "unknown", r.Drift)
}

func TestMemoryOKFLogGroups(t *testing.T) {
	t.Parallel()
	const wrapped = "**Edit** café [A](a.md)\r\n  and [B](b.md)"
	const body = "\ufeff# Log\r\n## 2024-03-01\r\n* " + wrapped + "\r\n* plain prose\r\n\r\n> ## yesterday\r\n\r\n```md\r\n## tomorrow\r\n* example\r\n```\r\n\r\n## 2024-02-29\r\n- earlier"
	for _, profile := range []string{"base", "curated"} {
		log := fileOKF("d/log.md", body)
		log.Selection.Profile = profile
		md, err := processing.ParseMemoryMarkdown(t.Context(), log.Raw)
		require.NoError(t, err)
		entries, findings, err := walkMemoryLog(t.Context(), log.Raw, md)
		require.NoError(t, err)
		require.Empty(t, findings)
		require.Len(t, entries, 3)
		require.Equal(t, "2024-02-29", entries[2].Date)
		for i, want := range []string{"* " + wrapped, "* plain prose", "- earlier"} {
			require.Equal(t, want, body[entries[i].Start:entries[i].End])
			require.Equal(t, want[2:], entries[i].Text)
		}
		r, err := buildOKF(t.Context(), []okfFile{log}, MemoryOKFRequest{Mode: "validate"}, time.Time{})
		require.NoError(t, err)
		require.Equal(t, "pass", r.BaseState)
		require.Equal(t, "pass", r.ProfileState)
	}
	for _, bad := range []string{"2026-02-29", "2024-03-01T10:10:10Z", "today"} {
		log := fileOKF("log.md", "# Changes\n## "+bad+"\n* skip\n## 2024-02-29\n* keep\n")
		r, err := buildOKF(t.Context(), []okfFile{log}, MemoryOKFRequest{Mode: "log", Date: "2024-02-29"}, time.Time{})
		require.NoError(t, err)
		require.Equal(t, 1, r.EntryCount)
		require.Equal(t, "partial", r.Coverage)
		require.Contains(t, r.Items[0].Errors, "log_date")
		f := r.Items[0].LogFindings[0]
		require.Equal(t, "## "+bad, string(log.Raw[f.Start:f.End]))
	}
	log := fileOKF("log.md", "---\ntype: Wrong\n---\n# Changes\n* orphan\n## 2024-01-02\n* text\n  * sub\n## 2024-01-03\n* next\n## 2024-01-03\n* next\n")
	r, err := buildOKF(t.Context(), []okfFile{log}, MemoryOKFRequest{Mode: "log", Date: "2024-01-03"}, time.Time{})
	require.NoError(t, err)
	require.Subset(t, r.Items[0].Errors, []string{"log_frontmatter", "log_ungrouped", "log_nested", "log_order"})
	require.Contains(t, r.Items[0].Warnings, "log_repeated_date")
	require.Equal(t, 2, r.EntryCount)
	require.Len(t, r.Logs[0].Entries, 2)
	require.Less(t, r.Logs[0].Entries[0].Start, r.Logs[0].Entries[1].Start)
}

func TestMemoryOKFLogScope(t *testing.T) {
	t.Parallel()
	const body = "## 2026-12-14\n- same\n- same\n"
	in := MemoryOKFRequest{Mode: "log", Date: "2026-12-14", Folder: "ops"}
	a, b := fileOKF("ops/log.md", body), fileOKF("ops/d/log.md", body)
	r, err := buildOKF(t.Context(), []okfFile{a, fileOKF("ops2/log.md", body), b, fileOKF("ops/plain.md", body)}, in, time.Time{})
	require.NoError(t, err)
	require.Equal(t, 2, r.MatchedLogs)
	require.Equal(t, 4, r.EntryCount)
	require.Equal(t, b.Ref, r.Logs[0].MemoryObservation)
	require.Equal(t, a.Ref, r.Logs[1].MemoryObservation)
	require.Len(t, r.Items, 2)
	in.Date = "2026-12-13"
	r, err = buildOKF(t.Context(), []okfFile{a}, in, time.Time{})
	require.NoError(t, err)
	require.Empty(t, r.Logs)
	require.Equal(t, "complete", r.Coverage)
}

func TestMemoryOKFVerdicts(t *testing.T) {
	t.Parallel()
	plain := fileOKF("a.md", "plain")
	typed := fileOKF("b.md", "---\ntype: Note\nstale_after: 2000-01-01\n---\n")
	in := MemoryOKFRequest{Mode: "validate", Path: "a.md"}
	for _, tc := range []struct{ profile, state string }{{"base", "pass"}, {"curated", "fail"}} {
		plain.Selection.Profile = tc.profile
		r, err := buildOKF(t.Context(), []okfFile{typed, plain}, in, time.Time{})
		require.NoError(t, err)
		require.Len(t, r.Items, 1)
		require.Equal(t, tc.state, r.ProfileState)
		require.Equal(t, "pass", r.BaseState)
		require.Equal(t, plain.Ref, r.Items[0].MemoryObservation)
	}
	in.Path = ""
	typed.Selection.OwnershipKnown = false
	r, err := buildOKF(t.Context(), []okfFile{typed}, in, time.Unix(1700000000, 0))
	require.NoError(t, err)
	require.Equal(t, "pass", r.BaseState)
	require.Equal(t, "unknown", r.ProfileState)
	require.Equal(t, "stale", r.Items[0].OKF.Expiry)
	typed.Unavailable = true
	r, err = buildOKF(t.Context(), []okfFile{typed}, in, time.Time{})
	require.NoError(t, err)
	require.Equal(t, "partial", r.Coverage)
	require.Equal(t, "unknown", r.BaseState)
	require.Equal(t, "unknown", r.ProfileState)
	require.Equal(t, "unavailable", r.Items[0].Kind)
	require.Zero(t, r.Concepts)
}

func TestMemoryOKFSelectors(t *testing.T) {
	t.Parallel()
	for _, folder := range []string{".", "../d", "d/./b", "d/..", "d//b", "d/", "/root", ".hidden", "d/.hidden", "d\\b", "C:/d", "a\x00b"} {
		require.Error(t, (MemoryOKFRequest{CollectionID: okfTestCollection, Mode: "validate", Folder: folder}).Validate(), folder)
	}
	for _, q := range []MemoryOKFRequest{
		{Mode: "other"}, {Mode: "log"}, {Mode: "log", Date: "2026-02-29"}, {Mode: "log", Date: "2026-12-14", Path: "log.md"},
		{Mode: "navigate", Path: "a.md"}, {Mode: "validate", Path: "a.md", Folder: "d"}, {Mode: "validate", Date: "2026-12-14"},
		{Mode: "validate", Path: "d/.hidden.md"}, {Mode: "validate", Path: "not.txt"},
	} {
		q.CollectionID = okfTestCollection
		require.Error(t, q.Validate())
	}
	require.NoError(t, (MemoryOKFRequest{CollectionID: okfTestCollection, Mode: "log", Date: "2024-02-29", Folder: "ops"}).Validate())
}

func TestMemoryOKFLimits(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := buildOKF(ctx, nil, MemoryOKFRequest{Mode: "validate"}, time.Time{})
	require.ErrorIs(t, err, context.Canceled)
	f := fileOKF("log.md", "## 2026-12-14\n"+strings.Repeat("- entry\n", maxOKFLogEntries+1))
	_, err = buildOKF(t.Context(), []okfFile{f}, MemoryOKFRequest{Mode: "log", Date: "2026-12-14"}, time.Time{})
	var problem *Error
	require.ErrorAs(t, err, &problem)
	require.Equal(t, 413, problem.Status)
	require.Contains(t, problem.Detail, "narrow")
	f.Ref.Size = document.MaxTextNavigationBytes + 1
	r, err := buildOKF(t.Context(), []okfFile{f}, MemoryOKFRequest{Mode: "validate"}, time.Time{})
	require.NoError(t, err)
	require.Equal(t, "partial", r.Coverage)
}

func TestMemoryOKFInventoryEpoch(t *testing.T) {
	t.Parallel()
	a := fileOKF("a.md", "ignore")
	b := fileOKF("ops/log.md", "## 2026-12-14\n- relevant")
	collection := store.MemoryCollection{CollectionID: a.Ref.CollectionID, VaultID: a.Ref.VaultID}
	scope := store.MemoryScope{MemoryCollection: collection, Eligible: func(string) bool { return true }}
	in := MemoryOKFRequest{CollectionID: a.Ref.CollectionID, Mode: "log", Folder: "ops", Date: "2026-12-14"}
	for _, tc := range []struct {
		name, epoch string
		complete    time.Time
		want        error
	}{
		{"healthy", "same", a.Ref.ObservedAt, nil},
		{"changed", "other", a.Ref.ObservedAt, store.ErrMemoryStale},
		{"disconnected", "", a.Ref.ObservedAt, store.ErrMemoryUnknown},
		{"incomplete", "same", time.Time{}, store.ErrMemoryUnknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pages := 0
			hits, _, err := okfInventory(t.Context(), scope, in, func(_ context.Context, _ store.MemoryScope, q store.MemoryQuery) (store.MemoryResult, error) {
				pages++
				if pages == 1 {
					require.Equal(t, store.MemoryQuery{Limit: 100}, q)
					return store.MemoryResult{Epoch: "same", CompleteAsOf: a.Ref.ObservedAt, Items: []store.MemoryHit{{MemoryObservation: a.Ref}}, Total: 2, More: true}, nil
				}
				require.Equal(t, 2, pages)
				require.Equal(t, store.MemoryQuery{Limit: 100, AfterPath: a.Ref.Path, AfterLineage: a.Ref.LineageID}, q)
				return store.MemoryResult{Epoch: tc.epoch, CompleteAsOf: tc.complete, Items: []store.MemoryHit{{MemoryObservation: b.Ref}}, Total: 2}, nil
			})
			require.ErrorIs(t, err, tc.want)
			if tc.want == nil {
				require.Equal(t, []store.MemoryHit{{MemoryObservation: b.Ref}}, hits)
			} else {
				require.Empty(t, hits)
			}
		})
	}
	for _, deny := range []func(string) bool{nil, func(string) bool { return false }} {
		scope.Eligible = deny
		_, err := loadOKFFile(t.Context(), Deps{}, scope, store.MemoryHit{MemoryObservation: b.Ref})
		require.ErrorIs(t, err, store.ErrNotFound)
		require.ErrorIs(t, confirmOKFAbsence(t.Context(), Deps{}, scope, "ops/index.md"), store.ErrNotFound)
	}
}

func TestMemoryOKFInventoryBudget(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		count int
		size  int64
	}{{4097, 1}, {17, 4 << 20}} {
		hit := fileOKF("a.md", "a")
		collection := store.MemoryCollection{CollectionID: hit.Ref.CollectionID, VaultID: hit.Ref.VaultID}
		scope := store.MemoryScope{MemoryCollection: collection, Eligible: func(string) bool { return true }}
		count := 0
		_, _, err := okfInventory(t.Context(), scope, MemoryOKFRequest{Mode: "validate"}, func(_ context.Context, _ store.MemoryScope, q store.MemoryQuery) (store.MemoryResult, error) {
			page := store.MemoryResult{CompleteAsOf: hit.Ref.ObservedAt, Epoch: "scan", Total: tc.count}
			for count < tc.count && len(page.Items) < q.Limit {
				o := fileOKF(fmt.Sprintf("f%05d.md", count), "").Ref
				o.Size = tc.size
				page.Items = append(page.Items, store.MemoryHit{MemoryObservation: o})
				count++
			}
			page.More = count < tc.count
			return page, nil
		})
		var problem *Error
		require.ErrorAs(t, err, &problem)
		require.Equal(t, 413, problem.Status)
	}
	for _, readiness := range []string{"ready", "partial", "pending", "not_indexed", "retrieval_excluded"} {
		want := ""
		if readiness == "not_indexed" || readiness == "retrieval_excluded" {
			want = readiness
		}
		require.Equal(t, want, okfExclusionReason(store.MemoryHit{Readiness: readiness}))
	}
}

func TestMemoryOKFLogNegativeCases(t *testing.T) {
	t.Parallel()
	for _, body := range []string{"## 2026-12-14\nmissing bullet\n", "## 2026-12-14\n-\n", "## 2026-12-14\n1. ordered\n", "## 2026-12-14\n- first\n\nloose\n"} {
		r, err := buildOKF(t.Context(), []okfFile{fileOKF("log.md", body)}, MemoryOKFRequest{Mode: "validate"}, time.Time{})
		require.NoError(t, err)
		require.Equal(t, "fail", r.BaseState, body)
		for _, f := range r.Items[0].LogFindings {
			require.GreaterOrEqual(t, f.Start, 0)
			require.Greater(t, f.End, f.Start)
			require.LessOrEqual(t, f.End, len(body))
		}
	}
	raw := []byte("## 2026-12-14\n* first\n")
	md, err := processing.ParseMemoryMarkdown(t.Context(), raw)
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, _, err = walkMemoryLog(ctx, raw, md)
	require.ErrorIs(t, err, context.Canceled)
	_, _, err = walkMemoryLog(t.Context(), raw[1:], md)
	require.ErrorIs(t, err, processing.ErrMemoryInvalid)
}

func TestMemoryOKFLogEncodedLimit(t *testing.T) {
	t.Parallel()
	// A short source can still exceed the wire bound after JSON escaping.
	f := fileOKF("log.md", "## 2026-12-14\n- "+strings.Repeat("\x01", maxOKFLogBytes/6+1))
	r, err := buildOKF(t.Context(), []okfFile{f}, MemoryOKFRequest{Mode: "log", Date: "2026-12-14"}, time.Time{})
	var problem *Error
	require.ErrorAs(t, err, &problem)
	require.Equal(t, 413, problem.Status)
	require.Empty(t, r.Logs)
}

func TestMemoryOKFNavigationReads(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name              string
		stored, synthetic bool
	}{
		{"ops/index.md", true, false},
		{"ops/log.md", false, false},
		{"ops/a.md", false, true},
		{"ops/dir/index.md", false, false},
		{"ops/dir/a.md", false, false},
		{"ops-old/a.md", false, false},
	} {
		require.Equal(t, tc.stored, okfNavigationRead(tc.name, "ops/index.md", false), tc.name)
		require.Equal(t, tc.synthetic, okfNavigationRead(tc.name, "ops/index.md", true), tc.name)
	}
}

func TestMemoryOKFIncompleteIndex(t *testing.T) {
	t.Parallel()
	for _, body := range []string{"# Menu\n* " + strings.Repeat("[", 16385), "# Menu\n* \xff"} {
		index := fileOKF("index.md", body)
		r, err := buildOKF(t.Context(), []okfFile{index, fileOKF("child.md", "plain")}, MemoryOKFRequest{Mode: "navigate"}, time.Time{})
		require.NoError(t, err)
		require.Equal(t, "stored", r.Origin)
		require.Equal(t, "unknown", r.Drift)
		require.Equal(t, body, string(r.IndexBytes))
		require.Empty(t, r.Paths)
	}
}

func TestMemoryOKFProfileCounts(t *testing.T) {
	t.Parallel()
	plain := fileOKF("plain.md", "plain")
	skill := fileOKF("d/SKILL.md", "plain")
	log := fileOKF("d/log.md", "## 2024-03-01\n* Plain prose\n")
	typed := fileOKF("d/topic.md", "---\ntype: Unknown\nstale_after: 2000-01-01\n---\n")
	typed.Selection.SkillResource = true
	r, err := buildOKF(t.Context(), []okfFile{plain, skill, log, typed}, MemoryOKFRequest{Mode: "validate"}, time.Unix(1700000000, 0))
	require.NoError(t, err)
	require.Equal(t, 1, r.Concepts)
	require.Equal(t, 1, r.Plain)
	require.Equal(t, 1, r.Skills)
	require.Equal(t, 1, r.Reserved)
	require.Equal(t, "pass", r.ProfileState)
	require.Equal(t, "pass", r.BaseState)
	require.Equal(t, "complete", r.Coverage)
	require.Equal(t, "exempt", r.Items[2].OKF.ProfileState)
	require.Equal(t, "stale", r.Items[2].OKF.Expiry)
}

func TestMemoryOKFMalformedCounts(t *testing.T) {
	t.Parallel()
	files := []okfFile{fileOKF("bad.md", "---\ntype: [\n---\n"), fileOKF("sub/SKILL.md", "---\ntype: [\n---\n"), fileOKF("good.md", "plain")}
	report, err := buildOKF(t.Context(), files, MemoryOKFRequest{Mode: "validate"}, time.Unix(1700000000, 0))
	require.NoError(t, err)
	require.Equal(t, 3, report.Inspected)
	require.Equal(t, 2, report.Malformed)
	require.Equal(t, 1, report.Plain)
	require.Equal(t, report.Inspected, report.Concepts+report.Reserved+report.Skills+report.Plain+report.Malformed)
	require.Equal(t, "fail", report.BaseState)
}
