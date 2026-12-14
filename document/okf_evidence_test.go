package document

import (
	"bytes"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

func assessClaims(t *testing.T, fields string, now time.Time) OKFEvidence {
	t.Helper()
	n := ParseOKF("d/a.md", []byte("---\ntype: Note\n"+fields+"\n---\nBody"))
	require.Empty(t, n.Errors, fields)
	return AssessOKF(n, now)
}

func TestOKFClaims(t *testing.T) {
	now := time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)
	for _, body := range []string{"A", "B"} {
		n := ParseOKF("d/a.md", []byte("---\ntype: Note\nverified: {by: 'human:a', at: '2026-12-14'}\n---\n"+body))
		e := AssessOKF(n, now)
		require.Equal(t, "human-reviewed", e.RecordedTier)
		require.Equal(t, "unknown", e.ReviewApplicability)
	}

	e := assessClaims(t, `generated: {by: tool/v1, at: 2026-12-14}
verified: [{by: 'human:a', at: 2026-12-13}, {by: 'lab:q', at: '2026-12-13T16:00:00-08:00'}]
sources: {resource: ../ref.md, id: s}
status: deprecated
superseded_by: new.md
stale_after: 2026-12-14`, now)
	require.Equal(t, &OKFEvent{By: "tool/v1", At: now}, e.Generated)
	require.Equal(t, []OKFEvent{{By: "human:a", At: now.Add(-24 * time.Hour)}, {By: "lab:q", At: now}}, e.Verified)
	require.Equal(t, "machine-confirmed", e.RecordedTier)
	require.Equal(t, "stale", e.Expiry)
	require.Equal(t, []OKFSource{{Resource: "../ref.md", ID: "s"}}, e.Sources)
	require.Equal(t, "deprecated", e.Status)
	require.Equal(t, "new.md", e.SupersededBy)
	require.Empty(t, e.Warnings)

	bad := assessClaims(t, `stale_after: later
status: paused
superseded_by: new.md
verified: {by: 'human:a'}
sources: {id: x}
recorded_tier: human-reviewed
review_applicability: current`, now)
	require.Equal(t, "malformed", bad.Expiry)
	require.Equal(t, "paused", bad.Status)
	require.Empty(t, bad.SupersededBy)
	require.Equal(t, "unverified", bad.RecordedTier)
	require.Equal(t, "unknown", bad.ReviewApplicability)
	require.Empty(t, bad.Sources)
	require.Empty(t, bad.Verified)
	require.Subset(t, bad.Warnings, []string{"invalid_review", "invalid_source", "unknown_status", "invalid_stale_after"})
}

func TestOKFClaimsReviewCurrency(t *testing.T) {
	now := time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)
	const generation = "generated: {by: process:build, at: 2026-12-14T01:00:00.001+01:00}\n"
	for _, actor := range []string{"team:editors", "process:job", "other:account/a:b", "reference_agent/model-2.5", "Human:a", "human/v1"} {
		e := assessClaims(t, generation+"verified: {by: '"+actor+"', at: '2026-12-14T00:00:00.001Z'}", now)
		require.Equal(t, "machine-confirmed", e.RecordedTier, actor)
		require.Empty(t, e.Warnings, actor)
	}
	e := assessClaims(t, generation+`verified:
  - {by: human:a, at: 2026-12-14T00:00:00.000999999Z}
  - {by: human:b, at: '2026-12-14T00:00:00.001Z'}
  - {by: process:c, at: 2026-12-15}`, now)
	require.Equal(t, "human-reviewed", e.RecordedTier)
	require.Len(t, e.Verified, 3)
	old := assessClaims(t, generation+"verified: {by: human:a, at: 2026-12-14}", now)
	require.Equal(t, "unverified", old.RecordedTier)
	require.Len(t, old.Verified, 1)

	for _, bad := range []string{"{}", "yesterday", "{by: tool/v1}", "{by: tool/v1, at: later}", "{by: tool/v1, at: 2026-02-29}", "{at: 2026-12-14}", "{by: tool, at: 2026-12-14}"} {
		e := assessClaims(t, "generated: "+bad+"\nverified: {by: human:a, at: 2026-12-15}", now)
		require.Nil(t, e.Generated, bad)
		require.Len(t, e.Verified, 1)
		require.Equal(t, "unverified", e.RecordedTier, bad)
		require.Contains(t, e.Warnings, "invalid_generated")
	}
	invalid := assessClaims(t, `verified:
  - {by: 'human:', at: 2026-12-14}
  - {by: 'human: ', at: 2026-12-14}
  - {by: '/v1', at: 2026-12-14}
  - {by: 'bot/', at: 2026-12-14}
  - {by: ':id', at: 2026-12-14}
  - {by: human, at: 2026-12-14}
  - {by: human:a, at: '2026-12-14T01:00:00'}
  - {by: human:b, at: 2026-02-29}
  - {at: 2026-12-14}
  - false
  - {by: team:ops, at: 2026-12-14}`, now)
	require.Equal(t, []OKFEvent{{By: "team:ops", At: now}}, invalid.Verified)
	require.Equal(t, "machine-confirmed", invalid.RecordedTier)
	require.Equal(t, []string{"invalid_review"}, invalid.Warnings)
}

func TestOKFClaimsDeadline(t *testing.T) {
	midnight := time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)
	local := midnight.In(time.FixedZone("west", -8*3600))
	for _, value := range []string{"2026-12-14", "'2026-12-14'", "2026-12-14T00:00:00Z", "'2026-12-13T16:00:00-08:00'", "2026-12-14t05:30:00+05:30", "'2026-12-14t00:00:00z'"} {
		fields := "status: draft\nstale_after: " + value
		before := assessClaims(t, fields, local.Add(-time.Nanosecond))
		require.Equal(t, "fresh", before.Expiry, value)
		at := assessClaims(t, fields, local)
		require.Equal(t, "stale", at.Expiry, value)
		require.Equal(t, "draft", at.Status)
		require.Equal(t, strings.Trim(value, "'"), at.StaleAfter)
		require.Equal(t, &midnight, at.StaleAfterUTC)
		require.Empty(t, at.Warnings)
	}
	require.Equal(t, "fresh", assessClaims(t, "stale_after: 2028-02-29", midnight).Expiry)
	for _, value := range []string{"2026-02-29", "2026-1-01", "20261214", "true", "2026-12-14 00:00:00Z", "2026-12-14T00:00:00", "2026-12-14T1:00:00Z", "'2026-12-14T00:00:00,5Z'", "2026-12-14T00:00:00+24:00", "2026-12-14T00:00:00-04:60", "2026-12-14T00:00:00Zx", "[2026-12-14]", "{}"} {
		e := assessClaims(t, "stale_after: "+value, midnight)
		require.Equal(t, "malformed", e.Expiry, value)
		require.Nil(t, e.StaleAfterUTC)
		require.Contains(t, e.Warnings, "invalid_stale_after")
	}
}

func TestOKFClaimsFractionalBoundaries(t *testing.T) {
	now := time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)
	const fields = `stale_after: 2026-12-14T00:00:00.0000000001Z
generated: {by: tool/v1, at: 2026-12-14T00:00:00.0000000002Z}
verified:
  - {by: human:a, at: 2026-12-14T00:00:00.0000000001Z}
  - {by: team:b, at: 2026-12-14T00:00:00.00000000020Z}`
	e := assessClaims(t, fields, now)
	require.Equal(t, "fresh", e.Expiry)
	require.Equal(t, "machine-confirmed", e.RecordedTier)
	require.Equal(t, "stale", assessClaims(t, fields, now.Add(time.Nanosecond)).Expiry)
}

func TestOKFClaimsOptionalFields(t *testing.T) {
	now := time.Time{}
	for _, empty := range []string{"", "null", "~", "''", "[]"} {
		e := assessClaims(t, "status: "+empty+"\nstale_after: "+empty+"\ngenerated: "+empty+"\nsources: "+empty+"\ntags: "+empty+"\naliases: "+empty+"\nverified: {by: human:a, at: 2026-12-14}", now)
		require.Equal(t, "stable", e.Status)
		require.Equal(t, "missing", e.Expiry)
		require.Equal(t, "human-reviewed", e.RecordedTier)
		require.Empty(t, e.Warnings)
		require.Empty(t, e.Sources)
		require.Empty(t, e.Tags)
		require.Empty(t, e.Aliases)
	}
	e := assessClaims(t, "tags: 'a,b'\naliases: [First, '02', First]\nsuperseded_by: new.md", now)
	require.Equal(t, []string{"a,b"}, e.Tags)
	require.Equal(t, []string{"First", "02", "First"}, e.Aliases)
	require.Equal(t, "stable", e.Status)
	require.Empty(t, e.SupersededBy)
	e = assessClaims(t, "tags: [first, 1, {k: v}, last]\naliases: other\nstatus: false", now)
	require.Equal(t, []string{"first", "last"}, e.Tags)
	require.Equal(t, []string{"other"}, e.Aliases)
	require.NotEqual(t, "stable", e.Status)
	require.Contains(t, e.Warnings, "unknown_status")
	for _, bad := range []string{"[a.md]", "true", "'a b.md'", "'%xx.md'"} {
		e := assessClaims(t, "status: deprecated\nsuperseded_by: "+bad, now)
		require.Empty(t, e.SupersededBy)
		require.Contains(t, e.Warnings, "invalid_superseded_by")
	}
}

func TestOKFClaimsSources(t *testing.T) {
	now := time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)
	e := assessClaims(t, `sources:
  - id: s
    resource: ../first.md
    title: Sample
    author: team:lab
    last_modified: '2026-12-13T16:00:00-08:00'
    usage_count: 25
  - resource: all reports for project A
    author: producer/v1
    last_modified: 2026-12-14
    usage_window: {from: 2024-02-29, to: '2024-03-01T00:00:00.5Z'}
usage_window: {from: '2026-12-13', to: 2026-12-14T02:00:00+02:00}`, now)
	require.Empty(t, e.Warnings)
	require.Equal(t, []OKFSource{
		{ID: "s", Resource: "../first.md", Title: "Sample", Author: "team:lab", LastModified: &now},
		{Resource: "all reports for project A", Author: "producer/v1", LastModified: &now},
	}, e.Sources)
	require.Equal(t, "unverified", e.RecordedTier)
	require.Equal(t, "missing", e.Expiry)

	e = assessClaims(t, `sources:
  - {id: no-resource}
  - {resource: "  "}
  - {resource: 7}
  - {resource: [a]}
  - just-a-string
  - {id: s, resource: good.md, author: somebody, last_modified: yesterday}
  - {resource: /second.md, author: 'human:a'}`, now)
	require.Equal(t, []OKFSource{{ID: "s", Resource: "good.md"}, {Resource: "/second.md", Author: "human:a"}}, e.Sources)
	require.Subset(t, e.Warnings, []string{"invalid_source", "invalid_author", "invalid_last_modified"})
	for _, window := range []string{"{from: yesterday, to: 2026-12-14}", "{from: 2026-12-14, to: '2026-12-14T00:00:00'}", "{from: 2026-12-14}", "{from: 2026-12-15, to: 2026-12-14}", "bad"} {
		for _, fields := range []string{"usage_window: " + window, "sources:\n  resource: a.md\n  usage_window: " + window} {
			e := assessClaims(t, fields, now)
			require.Contains(t, e.Warnings, "invalid_usage_window", fields)
			require.Equal(t, "missing", e.Expiry)
		}
	}
}

func TestOKFClaimsSourceIDs(t *testing.T) {
	// Use the written label for footnote joins, including leading zeros
	// and decimal identifiers outside machine integer precision.
	n := ParseOKF("a.md", []byte(`---
type: Note
sources: [{id: 1, resource: R}, {id: 001, resource: S}, {id: '001', resource: T},
  {id: 123456789012345678901234567890, resource: U}, {id: 0, resource: V},
  {id: !!int 09, resource: W}, {id: '1.5', resource: X}]
---
See [^1], [^001] and [^0].
`))
	require.Empty(t, n.Errors)
	e := AssessOKF(n, time.Time{})
	require.Equal(t, []OKFSource{
		{ID: "1", Resource: "R"}, {ID: "001", Resource: "S"}, {ID: "001", Resource: "T"},
		{ID: "123456789012345678901234567890", Resource: "U"}, {ID: "0", Resource: "V"},
		{ID: "09", Resource: "W"}, {ID: "1.5", Resource: "X"},
	}, e.Sources)
	require.Empty(t, e.Warnings)
	id := okfField(okfField(n.Fields, "sources").Content[0], "id")
	require.Equal(t, "!!int", id.Tag)
	require.Equal(t, "1", id.Value)

	for _, value := range []string{"false", "1.5", "1e3", "0x10", "!!float 2", "[1]", "{key: a}"} {
		e := assessClaims(t, "sources: {id: "+value+", resource: R}", time.Time{})
		require.Equal(t, []OKFSource{{Resource: "R"}}, e.Sources, value)
		require.Equal(t, []string{"invalid_source_id"}, e.Warnings, value)
	}
	for _, value := range []string{"null", "''", "[]"} {
		e := assessClaims(t, "sources: {id: "+value+", resource: R}", time.Time{})
		require.Equal(t, []OKFSource{{Resource: "R"}}, e.Sources)
		require.Empty(t, e.Warnings)
	}
}

func TestOKFClaimsScalarAliases(t *testing.T) {
	now := time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)
	n := ParseOKF("a.md", []byte(`---
type: Note
x-id: &label 007
x-text: &text example
x-actor: &actor human:reader
x-when: &when 2026-12-14
x-null: &empty null
sources:
  - id: *label
    resource: *text
    author: *actor
    last_modified: *when
verified:
  - by: *actor
    at: *when
stale_after: *when
tags: [*text, *empty]
aliases: [*text]
---
`))
	require.Empty(t, n.Errors)
	e := AssessOKF(n, now)
	require.Equal(t, []OKFSource{{ID: "007", Resource: "example", Author: "human:reader", LastModified: &now}}, e.Sources)
	require.Equal(t, "human-reviewed", e.RecordedTier)
	require.Equal(t, "stale", e.Expiry)
	require.Equal(t, []string{"example"}, e.Tags)
	require.Equal(t, []string{"example"}, e.Aliases)
	require.Empty(t, e.Warnings)
	require.Equal(t, yaml.AliasNode, okfField(n.Fields, "sources").Content[0].Content[1].Kind)

	invalid := assessClaims(t, `x-review: &review {by: human:a, at: 2026-12-14}
x-source: &source {id: 1, resource: R}
x-loop: &loop [*loop]
verified: [*review]
sources: [*source, {id: *loop, resource: S}]
tags: *loop`, now)
	require.Equal(t, "unverified", invalid.RecordedTier)
	require.Empty(t, invalid.Verified)
	require.Equal(t, []OKFSource{{Resource: "S"}}, invalid.Sources)
	require.Empty(t, invalid.Tags)
	require.ElementsMatch(t, []string{"invalid_source", "invalid_source_id", "invalid_review", "invalid_tag"}, invalid.Warnings)
}

func TestOKFClaimsNonConcepts(t *testing.T) {
	raw := []byte("---\nsources: {id: a, resource: R}\nstatus: draft\nstale_after: 2000-01-01\nverified: {by: human:a, at: 2026-12-14}\n---\n")
	for _, path := range []string{"a.md", "index.md", "log.md"} {
		e := AssessOKF(ParseOKF(path, raw), time.Time{})
		require.Empty(t, e.Status)
		require.Empty(t, e.Expiry)
		require.Empty(t, e.RecordedTier)
		if path == "a.md" {
			require.Equal(t, []OKFSource{{ID: "a", Resource: "R"}}, e.Sources)
		} else {
			require.Empty(t, e.Sources)
		}
	}
}

// Use the D01 renderer's static expectation without importing or running it.
func TestOKFReference(t *testing.T) {
	const resource = "https://archive.example.invalid/api/v1/versions/22222222-2222-4222-8222-222222222222/content"
	const body = "# Quarterly statement\n\nRevenue was 120 units.\n"
	for _, name := range []string{"reference.md", "reference-sha256.md"} {
		raw, err := os.ReadFile("testdata/okf/" + name)
		require.NoError(t, err)
		before := bytes.Clone(raw)
		n := ParseOKF(name, raw)
		e := AssessOKF(n, time.Unix(0, 0).UTC())
		require.Empty(t, n.Errors)
		require.Equal(t, "concept", n.Kind)
		require.Equal(t, "Quarterly statement", n.Title)
		require.Equal(t, []OKFSource{{ID: "original", Resource: resource, Title: n.Title}}, e.Sources)
		require.Equal(t, "stable", e.Status)
		require.Nil(t, e.Generated)
		require.Equal(t, "unverified", e.RecordedTier)
		require.Empty(t, e.Warnings)
		require.Equal(t, body, string(raw[n.BodyStart:]))
		require.Equal(t, before, raw)
		source := okfField(n.Fields, "sources").Content[0]
		digest := okfField(source, "x-docbank-sha256")
		if name == "reference.md" {
			require.Nil(t, digest)
		} else {
			require.Equal(t, strings.Repeat("ab", 32), okfString(digest))
		}
	}
}
