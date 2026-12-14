package api

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/stretchr/testify/require"

	"go.kenn.io/docbank/document"
	"go.kenn.io/docbank/internal/processing"
	"go.kenn.io/docbank/internal/store"
)

func sample(t *testing.T, path, raw string) discoveryNote {
	t.Helper()
	n, err := parseDiscoveryNote(t.Context(), fileOKF(path, raw), false)
	require.NoError(t, err)
	require.False(t, n.Unavailable)
	return n
}

func TestMemoryDiscoveryQuery(t *testing.T) {
	t.Parallel()
	a := sample(t, "a.md", "---\ntags: [ops, ops, db]\n---\nrestore restore")
	b := sample(t, "b.md", "---\ntags: ops\n---\nrestore")
	q := QueryMemoryRequest{Mode: "note", Text: "restore", Limit: 1, Filters: map[string]string{"tags": "ops"}}
	notes := []discoveryNote{b, a, sample(t, "c.md", "restore"), a}
	at := time.Unix(0, 0)
	r, err := queryNotes(notes, q, at)
	require.NoError(t, err)
	require.Equal(t, 2, r.Total)
	require.Len(t, r.Items, 1)
	require.Equal(t, "a.md", r.Items[0].Path)
	require.True(t, r.Truncated)
	q.Mode, q.By = "aggregate", "tags"
	r, err = queryNotes(notes, q, at)
	require.NoError(t, err)
	require.Equal(t, 2, r.Total)
	require.Equal(t, "ops", r.Buckets[0].Key)
	require.Equal(t, 2, r.Buckets[0].Count)
	require.True(t, r.Truncated)
	q.Filters = nil
	q.Limit = 20
	r, err = queryNotes(notes, q, at)
	require.NoError(t, err)
	require.Equal(t, 1, r.Missing)
	require.Len(t, r.Buckets, 2)
	require.Equal(t, "db", r.Buckets[1].Key)
}

func TestMemoryDiscoveryQueryOKF(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)
	notes := []discoveryNote{
		sample(t, "a.md", "---\ntype: Procedure\nstatus: draft\nstale_after: 2026-12-14\nverified: {by: 'human:a', at: 2026-12-13}\n---\nEdited"),
		sample(t, "b.md", "---\ntype: Custom\nstatus: deprecated\nsuperseded_by: a.md\n---\n"),
		sample(t, "c.md", "Plain"),
		sample(t, "d.md", "---\ntype: Note\nstale_after: later\n---\n"),
		sample(t, "e.md", "---\nx: [\n---\nReadable"),
		sample(t, "index.md", "---\ntype: Note\n---\n# Authored"),
		sample(t, "sub/log.md", "---\ntype: Note\n---\n# Log"),
	}
	q := QueryMemoryRequest{Mode: "metadata", Limit: 1}
	r, err := queryNotes(notes, q, at)
	require.NoError(t, err)
	require.Equal(t, 7, r.Total)
	require.Equal(t, 3, r.Concepts)
	require.Len(t, r.Items, 1)
	require.NotNil(t, r.Items[0].OKF)
	require.Equal(t, "fail", r.Items[0].OKF.ProfileState)
	require.Equal(t, "unknown", r.Items[0].OKF.ReviewApplicability)
	q.Mode = "count"
	for _, tc := range []struct {
		key, value string
		want       int
	}{
		{"expiry", "stale", 1}, {"expiry", "expired", 1}, {"expiry", "missing", 1}, {"expiry", "malformed", 1},
		{"status", "draft", 1}, {"status", "stable", 1}, {"superseded", "true", 1}, {"superseded", "false", 2},
		{"reviewer", "human:a", 1}, {"reviewer", "human:A", 0}, {"recorded_tier", "human-reviewed", 1},
		{"findings", "profile.missing_title", 3}, {"findings", "missing_title", 0}, {"kind", "concept", 3},
		{"kind", "malformed", 1}, {"review_applicability", "unknown", 3},
	} {
		q.OKFFilters = map[string]string{tc.key: tc.value}
		got, err := queryNotes(notes, q, at)
		require.NoError(t, err)
		require.Equal(t, tc.want, got.Total, tc.key+"="+tc.value)
		require.Empty(t, got.Items)
	}
}

func TestMemoryDiscoveryQueryClaims(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)
	notes := []discoveryNote{
		sample(t, "a.md", "---\ntype: Guide\nrecorded_tier: human-reviewed\nstatus: strange\nverified: [{by: 'human:a', at: 2026-11-01}, {by: 'human:b', at: bad}]\ngenerated: {by: 'bot:x', at: 2026-12-01T00:00:00Z}\n---\nchanged"),
		sample(t, "b.md", "---\nstatus: stable\nverified: {by: 'human:a', at: 2026-11-01}\n---\n"),
		sample(t, "c.md", "---\ntype: Guide\nstatus: deprecated\nsuperseded_by: 'bad target'\n---\n"),
	}
	q := QueryMemoryRequest{Mode: "note", OKFFilters: map[string]string{"reviewer": "human:a", "recorded_tier": "unverified"}}
	got, err := queryNotes(notes, q, at)
	require.NoError(t, err)
	require.Equal(t, 1, got.Total)
	require.Equal(t, "unknown", got.Items[0].OKF.ReviewApplicability)
	require.Equal(t, "unknown", got.Items[0].OKF.Status)
	for k, v := range map[string]string{"status": "stable", "superseded": "true", "reviewer": "human:b", "recorded_tier": "human-reviewed"} {
		q.OKFFilters = map[string]string{k: v}
		got, err = queryNotes(notes, q, at)
		require.NoError(t, err)
		require.Zero(t, got.Total, k)
	}
	q.Filters = map[string]string{"status": "stable"}
	q.OKFFilters = nil
	got, err = queryNotes(notes, q, at)
	require.NoError(t, err)
	require.Equal(t, 1, got.Total)
	require.Empty(t, got.Items[0].OKF.Expiry)
	require.Empty(t, got.Items[0].OKF.Status)
	require.Empty(t, got.Items[0].OKF.RecordedTier)
}

func TestMemoryDiscoveryQueryLocalCore(t *testing.T) {
	t.Parallel()
	notes := []discoveryNote{
		sample(t, "ops/a.md", "---\nprivate_key: HEADER_CANARY\ntitle: Restore\ndescription: Procedure\n---\n# Steps\n"+strings.Repeat("é", 350)+"body-only"+strings.Repeat("水", 350)),
		sample(t, "ops/b.md", "---\nprivate_key: HEADER_CANARY\n# Steps\nbody-only"),
	}
	for _, mode := range []string{"metadata", "body", "note", "count", "aggregate", "path"} {
		q := QueryMemoryRequest{Mode: mode}
		if mode == "aggregate" {
			q.By = "folder"
		}
		for _, text := range []string{"", "HEADER_CANARY", "Steps", "Procedure", "Restore", "body-only", "a.md"} {
			q.Text = text
			got, err := queryNotes(notes, q, time.Unix(0, 0))
			require.NoError(t, err)
			b, err := json.Marshal(got)
			require.NoError(t, err)
			require.NotContains(t, string(b), "HEADER_CANARY")
			want := 1
			switch {
			case text == "":
				want = 2
			case text == "HEADER_CANARY", mode == "path" && text != "a.md", mode == "metadata" && text == "body-only",
				mode == "body" && text != "Steps" && text != "body-only":
				want = 0
			}
			require.Equal(t, want, got.Total, mode+" "+text)
			for _, row := range got.Items {
				if mode != "body" && mode != "note" || row.Path == "ops/b.md" {
					require.Empty(t, row.Excerpt)
				}
				require.LessOrEqual(t, utf8.RuneCountInString(row.Excerpt), 256)
				if text == "body-only" {
					require.Contains(t, row.Excerpt, text)
				}
			}
		}
	}
}

func TestMemoryDiscoveryQueryFilters(t *testing.T) {
	t.Parallel()
	notes := []discoveryNote{
		sample(t, "ops/a.md", "---\nflag: true\n---\n"),
		sample(t, "ops/sub/b.md", "---\nflag: 'true'\n---\n"),
		sample(t, "ops/sub/c.md", "---\nflag: ['true', 1]\n---\n"),
		sample(t, "ops2/b.md", "---\nflag: 'true'\n---\n"),
		sample(t, "ops/d.md", "---\nflag: 'true'\nflag: 'true'\n---\n"),
	}
	q := QueryMemoryRequest{Mode: "aggregate", By: "flag", Folder: "ops/"}
	got, err := queryNotes(notes, q, time.Unix(0, 0))
	require.NoError(t, err)
	require.Equal(t, 4, got.Total)
	require.Equal(t, 3, got.Missing)
	require.Len(t, got.Buckets, 1)
	require.Equal(t, "true", got.Buckets[0].Key)
	q.By = "folder"
	got, err = queryNotes(notes, q, time.Unix(0, 0))
	require.NoError(t, err)
	require.Len(t, got.Buckets, 2)
	require.Equal(t, "ops", got.Buckets[0].Key)
	require.Equal(t, "ops/sub", got.Buckets[1].Key)
	q.Filters = map[string]string{"flag": "true"}
	q.Mode, q.By = "note", ""
	got, err = queryNotes(notes, q, time.Unix(0, 0))
	require.NoError(t, err)
	require.Equal(t, 1, got.Total)
	require.Equal(t, "ops/sub/b.md", got.Items[0].Path)
	q.Path = "ops/sub/B.md"
	got, err = queryNotes(notes, q, time.Unix(0, 0))
	require.NoError(t, err)
	require.Zero(t, got.Total)
}

func TestMemoryDiscoveryQueryPath(t *testing.T) {
	t.Parallel()
	notes := []discoveryNote{
		sample(t, "a/run.md", ""), sample(t, "run.md", ""), sample(t, "run.md.md", ""), sample(t, "rin.md", ""), sample(t, "fun.md", "---\ntype: Other\n---\n"),
	}
	q := QueryMemoryRequest{Mode: "path", Text: "run.md", Fuzzy: true, OKFFilters: map[string]string{"kind": "untyped"}}
	got, err := queryNotes(notes, q, time.Unix(0, 0))
	require.NoError(t, err)
	require.Equal(t, 3, got.Total)
	require.Equal(t, 1, got.ExactTotal)
	require.Len(t, got.Items, 3)
	require.Equal(t, "run.md", got.Items[0].Path)
	require.Equal(t, "run.md.md", got.Items[1].Path)
	require.Equal(t, "a/run.md", got.Items[2].Path)
	require.Len(t, got.Suggestions, 1)
	require.Equal(t, "rin.md", got.Suggestions[0].Path)
	q.Text = "rún.md"
	q.Filters = map[string]string{"type": "Other"}
	got, err = queryNotes(notes, q, time.Unix(0, 0))
	require.NoError(t, err)
	require.Empty(t, got.Suggestions)
	q.Filters = nil
	got, err = queryNotes(notes, q, time.Unix(0, 0))
	require.NoError(t, err)
	require.Zero(t, got.Total)
	require.Zero(t, got.ExactTotal)
	require.Empty(t, got.Items)
	require.Len(t, got.Suggestions, 3)
}

func TestMemoryDiscoveryQueryInvalid(t *testing.T) {
	t.Parallel()
	for _, q := range []QueryMemoryRequest{
		{Mode: "note", Cursor: "unverified"}, {Mode: "sql"}, {Mode: "note", By: "tags"}, {Mode: "aggregate"}, {Mode: "note", Fuzzy: true},
		{Mode: "body", Limit: -1}, {Mode: "count", Limit: 101}, {Mode: "path", Folder: "ops/../d"}, {Mode: "body", Path: "/a.md"},
		{Mode: "count", Filters: map[string]string{"": "x"}}, {Mode: "count", Filters: map[string]string{"a": " "}},
		{Mode: "count", OKFFilters: map[string]string{"unknown": "x"}}, {Mode: "count", OKFFilters: map[string]string{"superseded": "1"}},
	} {
		_, err := queryNotes(nil, q, time.Unix(0, 0))
		require.Error(t, err, "%+v", q)
	}
}

func TestMemoryDiscoveryQueryPageTime(t *testing.T) {
	t.Parallel()
	const raw = "---\ntype: Guide\nstale_after: 2026-12-14\n---\n"
	notes := []discoveryNote{sample(t, "b.md", raw), sample(t, "a.md", raw)}
	midnight := time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)
	q := QueryMemoryRequest{Mode: "metadata", Limit: 1, OKFFilters: map[string]string{"expiry": "fresh"}}
	r, err := queryNotes(notes, q, midnight.Add(-time.Second))
	require.NoError(t, err)
	require.Equal(t, 2, r.Total)
	require.True(t, r.Truncated)
	next, err := queryNotesPage(t.Context(), notes, q, r.AsOf, 1)
	require.NoError(t, err)
	require.Equal(t, 2, next.Total)
	require.Equal(t, r.AsOf, next.AsOf)
	require.Equal(t, "b.md", next.Items[0].Path)
	require.False(t, next.Truncated)
	fresh, err := queryNotes(notes, q, midnight)
	require.NoError(t, err)
	require.Zero(t, fresh.Total)
	_, err = queryNotesPage(t.Context(), notes, q, r.AsOf, 2)
	require.Error(t, err)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err = queryNotesPage(ctx, notes, q, r.AsOf, 0)
	require.ErrorIs(t, err, context.Canceled)
}

func TestMemoryDiscoveryQueryOwnership(t *testing.T) {
	t.Parallel()
	a := sample(t, "a.md", "---\ntype: Guide\n---\n")
	b := sample(t, "b.md", "---\ntype: Guide\n---\n")
	a.Selection.Profile = "base"
	b.Selection.OwnershipKnown = false
	q := QueryMemoryRequest{Mode: "metadata"}
	notes := []discoveryNote{a, b}
	r, err := queryNotes(notes, q, time.Unix(0, 0))
	require.NoError(t, err)
	require.Equal(t, "ordinary", r.Items[0].OKF.ProfileState)
	require.Equal(t, "unknown", r.Items[1].OKF.ProfileState)
	q.OKFFilters = map[string]string{"findings": "profile.missing_title"}
	r, err = queryNotes(notes, q, time.Unix(0, 0))
	require.NoError(t, err)
	require.Zero(t, r.Total)
}

func TestMemoryDiscoveryQueryScope(t *testing.T) {
	t.Parallel()
	a := sample(t, "a.md", "ok")
	b := sample(t, "b.md", "secret")
	b.Eligible, b.Reason = false, "retrieval_excluded"
	q := QueryMemoryRequest{Mode: "note", CollectionID: a.Ref.CollectionID}
	r, err := queryNotes([]discoveryNote{a, b}, q, time.Unix(0, 0))
	require.NoError(t, err)
	require.Equal(t, 1, r.Total)
	require.Len(t, r.Items, 1)
	other := a
	other.Ref.ContentVersionID = b.Ref.ContentVersionID
	_, err = queryNotes([]discoveryNote{a, other}, q, time.Unix(0, 0))
	require.Error(t, err)
	a.Unavailable = true
	_, err = queryNotes([]discoveryNote{a}, q, time.Unix(0, 0))
	require.Error(t, err)
}

func TestMemoryDiscoveryPopulationPages(t *testing.T) {
	t.Parallel()
	const total = 4097
	hits := make([]store.MemoryHit, total)
	for i := range hits {
		f := fileOKF(fmt.Sprintf("ops/%04d.md", i), "same bytes")
		hits[i] = store.MemoryHit{MemoryObservation: f.Ref, Readiness: "ready"}
	}
	scope := store.MemoryScope{
		CollectionID: hits[0].CollectionID, VaultID: hits[0].VaultID, Generation: "generation",
		Eligible: func(string) bool { return true },
	}
	var pos int
	page := func(ctx context.Context, _ store.MemoryScope, q store.MemoryQuery) (store.MemoryResult, error) {
		require.Empty(t, q.Text)
		require.Equal(t, 100, q.Limit)
		if pos > 0 {
			require.Equal(t, hits[pos-1].Path, q.AfterPath)
			require.Equal(t, hits[pos-1].LineageID, q.AfterLineage)
		}
		end := min(pos+q.Limit, total)
		p := store.MemoryResult{Epoch: "healthy", CompleteAsOf: time.Unix(1, 0), Items: hits[pos:end], More: end < total, Total: total}
		pos = end
		return p, ctx.Err()
	}
	snapshot, err := enumerateDiscovery(t.Context(), scope, page)
	require.NoError(t, err)
	require.Len(t, snapshot.hits, total)
	require.Equal(t, hits[total-1].LineageID, snapshot.hits[total-1].LineageID)
	notes := make([]discoveryNote, total)
	for i, hit := range snapshot.hits {
		notes[i] = discoveryNote{Ref: hit.MemoryObservation, Readiness: hit.Readiness, Eligible: true, Metadata: document.OKFNote{Kind: "untyped"}}
	}
	q := QueryMemoryRequest{Mode: "metadata", Limit: 100}
	r, err := queryNotesPage(t.Context(), notes, q, time.Unix(1, 0), 4000)
	require.NoError(t, err)
	require.Equal(t, "indexed", r.Coverage)
	require.Equal(t, total, r.Total)
	require.Len(t, r.Items, 97)
	require.False(t, r.Truncated)
	require.Equal(t, "ops/4096.md", r.Items[96].Path)
	for _, failure := range []string{"epoch", "scan_time", "incomplete", "conflict", "readiness", "empty", "denied"} {
		t.Run(failure, func(t *testing.T) {
			pos = 0
			changed := func(ctx context.Context, s store.MemoryScope, q store.MemoryQuery) (store.MemoryResult, error) {
				p, err := page(ctx, s, q)
				if q.AfterPath != "" {
					p.Items = append([]store.MemoryHit(nil), p.Items...)
					switch failure {
					case "epoch":
						p.Epoch = "new"
					case "scan_time":
						p.CompleteAsOf = p.CompleteAsOf.Add(time.Minute)
					case "incomplete":
						p.More = false
					case "conflict":
						p.Items[0].LineageID = hits[0].LineageID
					case "readiness":
						p.Items[0].Readiness = "unknown"
					case "empty":
						p.Items = nil
					case "denied":
						p.Items[0].CollectionID = "foreign"
					}
				}
				return p, err
			}
			_, err := enumerateDiscovery(t.Context(), scope, changed)
			require.Error(t, err)
		})
	}
}

func TestMemoryDiscoveryPopulationBounds(t *testing.T) {
	t.Parallel()
	hit := store.MemoryHit{MemoryObservation: fileOKF("ops/read.md", "x").Ref, Readiness: "ready"}
	hit.Size = document.MaxTextNavigationBytes
	remaining := int64(64 << 20)
	for range 16 {
		require.NoError(t, chargeDiscoveryRead(&remaining, hit.Size))
	}
	require.Zero(t, remaining)
	for _, size := range []int64{-1, 1, 1 << 62} {
		require.Error(t, chargeDiscoveryRead(&remaining, size))
	}
	remaining = 64 << 20
	require.Error(t, chargeDiscoveryRead(&remaining, document.MaxTextNavigationBytes+1))
}

func TestMemoryDiscoveryQueryFullFindings(t *testing.T) {
	t.Parallel()
	n := sample(t, "a.md", "---\ntype: Note\ntags: [1]\naliases: [2]\nusage_window: bad\nsources: [3]\ngenerated: bad\nverified: bad\nstatus: unusual\nstale_after: later\n---\n")
	q := QueryMemoryRequest{Mode: "metadata", OKFFilters: map[string]string{"findings": "base.invalid_stale_after"}}
	r, err := queryNotes([]discoveryNote{n}, q, time.Unix(0, 0))
	require.NoError(t, err)
	require.Equal(t, 1, r.Total)
	require.NotContains(t, r.Items[0].OKF.Findings, "base.invalid_stale_after")
	require.LessOrEqual(t, len(r.Items[0].OKF.Findings), 8)
}

func TestMemoryDiscoveryQueryNormalization(t *testing.T) {
	t.Parallel()
	q := QueryMemoryRequest{Mode: "note", OKFFilters: map[string]string{"expiry": "expired"}}
	require.Error(t, q.Validate())
	q.CollectionID = fileOKF("a.md", "").Ref.CollectionID
	require.NoError(t, q.Validate())
	norm, err := normalizeMemoryQuery(q)
	require.NoError(t, err)
	require.Equal(t, 20, norm.Limit)
	require.Equal(t, "stale", norm.OKFFilters["expiry"])
	require.Equal(t, "expired", q.OKFFilters["expiry"])
	for _, key := range []string{"filters", "okf_filters"} {
		raw := fmt.Sprintf(`{"mode":"count","%s":{"status":"draft","status":"stable"}}`, key)
		var in QueryMemoryRequest
		require.Error(t, json.Unmarshal([]byte(raw), &in))
	}
}

func TestMemoryDiscoveryQueryPageKinds(t *testing.T) {
	t.Parallel()
	at := time.Unix(0, 0)
	notes := []discoveryNote{sample(t, "rin.md", "---\ntags: [c,b,a]\n---\n"), sample(t, "run.md", "---\ntags: [a,c]\n---\n")}
	pathQuery := QueryMemoryRequest{Mode: "path", Text: "run.md", Fuzzy: true, Limit: 1}
	first, err := queryNotes(notes, pathQuery, at)
	require.NoError(t, err)
	require.True(t, first.Truncated)
	require.Len(t, first.Items, 1)
	require.Empty(t, first.Suggestions)
	second, err := queryNotesPage(t.Context(), notes, pathQuery, at, 1)
	require.NoError(t, err)
	require.False(t, second.Truncated)
	require.Empty(t, second.Items)
	require.Equal(t, "rin.md", second.Suggestions[0].Path)
	require.Equal(t, 1, second.Total)
	require.Equal(t, 1, second.ExactTotal)
	aggregate := QueryMemoryRequest{Mode: "aggregate", By: "tags", Limit: 1}
	for i, want := range []string{"a", "c", "b"} {
		r, err := queryNotesPage(t.Context(), notes, aggregate, at, i)
		require.NoError(t, err)
		require.Equal(t, 2, r.Total)
		require.Equal(t, i < 2, r.Truncated)
		require.Len(t, r.Buckets, 1)
		require.Equal(t, want, r.Buckets[0].Key)
	}
}

func TestMemoryDiscoveryPopulationRescan(t *testing.T) {
	t.Parallel()
	n := sample(t, "ops/a.md", "unchanged")
	scope := store.MemoryScope{
		CollectionID: n.Ref.CollectionID, VaultID: n.Ref.VaultID, Generation: "generation",
		Eligible: func(string) bool { return true },
	}
	hit := store.MemoryHit{MemoryObservation: n.Ref, Readiness: n.Readiness}
	scan := func(epoch string, at time.Time, item store.MemoryHit) discoveryPageReader {
		return func(context.Context, store.MemoryScope, store.MemoryQuery) (store.MemoryResult, error) {
			return store.MemoryResult{Epoch: epoch, CompleteAsOf: at, Items: []store.MemoryHit{item}, Total: 1}, nil
		}
	}
	at := time.Unix(100, 0).UTC()
	before, err := enumerateDiscovery(t.Context(), scope, scan("first", at, hit))
	require.NoError(t, err)
	initial, err := before.fingerprint(Deps{}, scope, []discoveryNote{n})
	require.NoError(t, err)

	// Two complete scans can straddle an original read or a page boundary.
	fresh := scan("second", at.Add(time.Minute), hit)
	require.NoError(t, before.recheck(t.Context(), scope, fresh))
	after, err := enumerateDiscovery(t.Context(), scope, fresh)
	require.NoError(t, err)
	continued, err := after.fingerprint(Deps{}, scope, []discoveryNote{n})
	require.NoError(t, err)
	require.Equal(t, initial, continued)

	// Identical bytes at the same path do not establish lineage continuity.
	hit.LineageID = fileOKF(n.Ref.Path, "unchanged").Ref.LineageID
	replaced := scan("third", at.Add(2*time.Minute), hit)
	require.ErrorIs(t, before.recheck(t.Context(), scope, replaced), store.ErrMemoryStale)
	after, err = enumerateDiscovery(t.Context(), scope, replaced)
	require.NoError(t, err)
	changed, err := after.fingerprint(Deps{}, scope, []discoveryNote{n})
	require.NoError(t, err)
	require.NotEqual(t, initial, changed)
}

func TestMemoryDiscoveryPopulationFingerprint(t *testing.T) {
	t.Parallel()
	n := sample(t, "ops/SKILL.md", "same")
	scope := store.MemoryScope{CollectionID: n.Ref.CollectionID, VaultID: n.Ref.VaultID, Generation: "generation"}
	d := Deps{}
	inv := discoveryInventory{hits: []store.MemoryHit{{MemoryObservation: n.Ref, Readiness: "not_indexed"}}}
	initial, err := inv.fingerprint(d, scope, []discoveryNote{n})
	require.NoError(t, err)
	uncertain := n
	uncertain.Selection.OwnershipKnown = false
	changed, err := inv.fingerprint(d, scope, []discoveryNote{uncertain})
	require.NoError(t, err)
	require.NotEqual(t, initial, changed)
	for _, change := range []string{"lineage", "readiness", "addition", "generation", "policy", "profile"} {
		next, sc, deps := inv, scope, d
		next.hits = append([]store.MemoryHit(nil), inv.hits...)
		switch change {
		case "lineage":
			next.hits[0].LineageID = fileOKF(n.Ref.Path, "same").Ref.LineageID
		case "readiness":
			next.hits[0].Readiness = "ready"
		case "addition":
			next.hits = append(next.hits, store.MemoryHit{MemoryObservation: fileOKF("ops/a.md", "same").Ref, Readiness: "ready"})
		case "generation":
			sc.Generation = "new"
		case "policy":
			deps.Cfg.MemoryCuratedPaths = map[string][]string{sc.CollectionID: {"ops/"}}
		case "profile":
			deps.Cfg.MemoryOKFProfile = map[string]string{sc.CollectionID: "base"}
		}
		got, err := next.fingerprint(deps, sc, []discoveryNote{n})
		require.NoError(t, err)
		require.NotEqual(t, initial, got, change)
	}
}

func TestMemoryDiscoveryPopulationReadPolicy(t *testing.T) {
	t.Parallel()
	var hits []store.MemoryHit
	var opened []string
	for _, state := range []string{"not_indexed", "retrieval_excluded", "ready", "pending", "partial"} {
		hits = append(hits, store.MemoryHit{MemoryObservation: fileOKF(state+".md", "x").Ref, Readiness: state})
	}
	load := func(_ context.Context, hit store.MemoryHit) (okfFile, error) {
		opened = append(opened, hit.Readiness)
		return okfFile{Ref: hit.MemoryObservation, Readiness: hit.Readiness, Raw: []byte("x")}, nil
	}
	notes, err := loadDiscoveryNotes(t.Context(), hits, false, load)
	require.NoError(t, err)
	require.Equal(t, []string{"ready", "pending", "partial"}, opened)
	require.Len(t, notes, 3)
	opened = nil
	notes, err = loadDiscoveryNotes(t.Context(), hits, true, load)
	require.NoError(t, err)
	require.Len(t, opened, 5)
	require.Len(t, notes, 5)
	for i, reason := range []string{"not_indexed", "retrieval_excluded"} {
		require.False(t, notes[i].Eligible)
		require.Equal(t, reason, notes[i].Reason)
	}
	unavailable := func(_ context.Context, hit store.MemoryHit) (okfFile, error) {
		return okfFile{Ref: hit.MemoryObservation, Readiness: hit.Readiness, Unavailable: true}, nil
	}
	_, err = loadDiscoveryNotes(t.Context(), hits, false, unavailable)
	require.ErrorIs(t, err, store.ErrMemoryUnknown)
	notes, err = loadDiscoveryNotes(t.Context(), hits, true, unavailable)
	require.NoError(t, err)
	require.Len(t, notes, 5)
	require.True(t, notes[2].Unavailable)
}

func TestMemoryDiscoveryPopulationParserLimit(t *testing.T) {
	t.Parallel()
	f := fileOKF("large.md", strings.Repeat("\n", document.MaxTextNavigationLineBreaks+1))
	_, err := parseDiscoveryNote(t.Context(), f, false)
	require.ErrorIs(t, err, processing.ErrMemoryLimit)
	n, err := parseDiscoveryNote(t.Context(), f, true)
	require.NoError(t, err)
	require.True(t, n.Unavailable)
	require.Equal(t, f.Ref, n.Ref)
	require.Empty(t, n.Markdown.Raw)
}
