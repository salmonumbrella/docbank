//go:build memory_acceptance

package acceptance

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"testing"
	"time"
	_ "time/tzdata"
	"uuid"

	"go.kenn.io/docbank/document"
	"go.kenn.io/docbank/internal/api"
	"go.kenn.io/docbank/internal/apiclient"
)

func TestFullDateClaims(t *testing.T) {
	ctx := t.Context()
	got, err := start(ctx, t).dateClaims(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got.Day != "2026-12-14" || got.At != "" || got.Before != "fresh" ||
		got.AtBoundary != "stale" || got.LinkedPeople != 0 {
		t.Fatal("date precision or identity changed")
	}
}

type claims struct {
	Day, At, Before, AtBoundary string
	LinkedPeople                int
}

func (r *rig) dateClaims(ctx context.Context) (claims, error) {
	var got claims
	r.enroll(ctx)
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()

	client := r.readerClient(ctx)
	info, err := client.VaultInfo(ctx)
	if err != nil || info == nil || info.VaultID != r.vaultID || info.VaultPath != r.home {
		return got, errors.New("facts client reached a different vault")
	}

	started, err := r.factsCalendar(ctx, client)
	if err != nil {
		return got, err
	}
	got.Day, got.At = started.Date, started.At
	la, err := time.LoadLocation("America/Los_Angeles")
	if err != nil {
		return got, err
	}
	boundary := time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)
	if boundary.In(la).Format(time.DateOnly) != "2026-12-13" || got.Day != "2026-12-14" {
		return got, errors.New("UTC expiry moved the calendar day")
	}

	person, err := client.CreatePerson(ctx, &apiclient.CreatePersonRequestOptions{
		Body: &apiclient.CreatePersonBody{DisplayName: "fixture"},
	})
	if err != nil || person == nil || !validID(person.PersonID) || person.DisplayName != "fixture" {
		return got, errors.New("cannot seed the matching display name")
	}
	if err := factsIdentity(ctx, client, *person); err != nil {
		return got, err
	}
	created, err := r.factsIssueCreated(ctx)
	if err != nil {
		return got, err
	}
	// The past and future deadlines exercise both daemon outcomes on every
	// run. Only the native and quoted cases change at the injected boundary.
	for _, tc := range []struct {
		name, day, before, at string
	}{
		{"future", "9999-12-31", "fresh", "fresh"},
		{"past", "2001-01-01", "stale", "stale"},
		{"native", "2026-12-14", "fresh", "stale"},
		{"quoted", "2026-12-14", "fresh", "stale"},
		{"missing", "", "missing", "missing"},
		{"malformed", "2026-02-29", "malformed", "malformed"},
	} {
		var field string
		if tc.name == "quoted" {
			field = fmt.Sprintf("stale_after: %q\n", tc.day)
		} else if tc.day != "" {
			field = "stale_after: " + tc.day + "\n"
		}
		body := factsHeader + field + "---\n# Calendar review\n"
		// Each path is new. Its observation must come from this save, even
		// though every note declares the same generation and review times.
		save := time.Now().UTC()
		a := r.checkpointPath(ctx, "dates/"+tc.name+".md", body)
		observed, err := time.Parse(time.RFC3339Nano, a.ObservedAt)
		if err != nil || observed.Before(save) || observed.After(time.Now().UTC()) {
			return got, errors.New("checkpoint observation outside the save interval")
		}
		before, err := r.factsPeople(ctx, client, a.ContentVersionID)
		if err != nil {
			return got, err
		}
		raw, err := r.factsOriginal(ctx, a, body, boundary, tc.before, tc.at)
		if err != nil {
			return got, fmt.Errorf("%s deadline: %w", tc.name, err)
		}
		n := document.ParseOKF(a.Path, raw)
		early := document.AssessOKF(n, boundary.Add(-time.Nanosecond).In(la))
		due := document.AssessOKF(n, boundary.In(la))
		if early.Expiry != tc.before || due.Expiry != tc.at {
			return got, fmt.Errorf("%s deadline changed at the wrong instant", tc.name)
		}
		if tc.name == "native" {
			got.Before, got.AtBoundary = early.Expiry, due.Expiry
		}
		if err := factsEvidence(due, tc.day, tc.at); err != nil {
			return got, fmt.Errorf("%s deadline: %w", tc.name, err)
		}
		after, err := r.factsPeople(ctx, client, a.ContentVersionID)
		if err != nil {
			return got, err
		}
		if before != (factsLinks{}) || after != before {
			return got, errors.New("a reviewer label created a person edge or assertion")
		}
		got.LinkedPeople += after.edges
	}
	if err := factsIdentity(ctx, client, *person); err != nil {
		return got, err
	}
	again, err := r.factsIssueCreated(ctx)
	if err != nil || !created.Equal(again) || len(r.attachments(ctx)) != 0 {
		return got, errors.New("inspection changed independent issue evidence")
	}
	return got, nil
}

func (r *rig) factsCalendar(ctx context.Context, client *apiclient.Client) (api.WhenV1, error) {
	const calendar = "BEGIN:VCALENDAR\r\nBEGIN:VEVENT\r\nDTSTART;VALUE=DATE:20261214\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n"
	var start api.WhenV1
	file := r.path("writer/day.ics")
	if err := os.WriteFile(file, []byte(calendar), 0600); err != nil {
		return start, errors.New("cannot write calendar fixture")
	}
	var report api.IngestReport
	if err := readJSON(ctx, r.doc, &report, "document", "add", file, "--dest", "/facts"); err != nil || report.Added != 1 {
		return start, errors.New("calendar import failed")
	}
	var node api.Node
	if err := readJSON(ctx, r.doc, &node, "document", "stat", "/facts/day.ics"); err != nil ||
		node.ID <= 0 || node.Path != "/facts/day.ics" || node.BlobHash != digest(calendar) || !validID(node.CurrentVersionID) {
		return start, errors.New("calendar import has the wrong identity or bytes")
	}
	id, err := uuid.Parse(node.CurrentVersionID)
	if err != nil {
		return start, err
	}
	q := &apiclient.GetVersionDatesRequestOptions{
		PathParams: &apiclient.GetVersionDatesPath{VersionID: id},
		Query:      &apiclient.GetVersionDatesQuery{Disclosure: new(apiclient.GetVersionDatesQueryDisclosure("safe"))},
	}
	// Metadata extraction can follow the first publication of operational
	// dates. Only the authored DTSTART can satisfy this check.
	err = await(ctx, func(ctx context.Context) bool {
		dates, err := client.GetVersionDates(ctx, q)
		if err != nil || dates == nil || dates.ContentVersionID != node.CurrentVersionID || dates.NodeID != node.ID {
			r.t.Fatal("missing or mismatched calendar facts")
		}
		switch dates.State {
		case "none", "pending":
			return false
		case "published":
		default:
			r.t.Fatal("calendar facts failed to publish")
		}
		for _, claim := range dates.Claims {
			if claim.DateKind != "started" {
				continue
			}
			if start.State != "" || claim.EvidenceKind != "source_metadata" || claim.ClaimBasis != "source_asserted" ||
				claim.RawValue != "20261214" || claim.When.Date != claim.DateValue ||
				claim.Precision != "date" || claim.DateValue != "2026-12-14" || claim.UTCKey != "" ||
				claim.When.State != "date" || claim.When.Precision != "date" || claim.When.At != "" || claim.When.Local != "" {
				r.t.Fatal("ambiguous calendar start or invented time")
			}
			start = claim.When
		}
		return start.State != ""
	})
	if err != nil {
		return start, fmt.Errorf("awaiting published calendar start: %w", err)
	}
	return start, nil
}

const factsHeader = `---
type: Guide
title: Calendar review
description: Check the date of the appointment.
generated: {by: fixture/writer, at: "2026-03-08T12:00:00Z"}
verified: {by: "human:fixture", at: "2026-03-09T15:00:00Z"}
`

func (r *rig) factsOriginal(ctx context.Context, a receipt, body string, boundary time.Time, before, at string) ([]byte, error) {
	for range 2 {
		var page struct {
			Observation receipt                 `json:"observation"`
			Selection   string                  `json:"selection"`
			Complete    bool                    `json:"complete"`
			Data        []byte                  `json:"data_base64"`
			OKF         api.MemoryOKFAnnotation `json:"okf"`
		}
		begin := time.Now().UTC()
		err := readJSON(ctx, r.doc, &page, "memory", "read", "--collection", a.CollectionID,
			"--version", a.ContentVersionID, "--lineage-id", a.LineageID, "--observed-at", a.ObservedAt)
		end := time.Now().UTC()
		if err != nil {
			return nil, errors.New("cannot read the pinned original")
		}
		if string(page.Data) != body || page.Observation != a || page.Selection != "historical" || !page.Complete {
			return nil, errors.New("original bytes or checkpoint observation changed")
		}
		want := before
		if before != at {
			if begin.Format(time.DateOnly) != end.Format(time.DateOnly) {
				continue
			}
			if !begin.Before(boundary) {
				want = at
			}
		}
		if page.OKF.Expiry != want {
			return nil, fmt.Errorf("daemon expiry should be %s", want)
		}
		if page.OKF.Kind != "concept" ||
			slices.Contains(page.OKF.Findings, "base.invalid_stale_after") != (want == "malformed") ||
			page.OKF.RecordedTier != "human-reviewed" || page.OKF.ReviewApplicability != "unknown" {
			return nil, errors.New("incorrect daemon kind, warning or review label")
		}
		return page.Data, nil
	}
	return nil, errors.New("could not bracket the daemon read within one UTC day")
}

func factsEvidence(e document.OKFEvidence, day, want string) error {
	if e.Generated == nil || e.Generated.By != "fixture/writer" || e.Generated.At.Format(time.RFC3339Nano) != "2026-03-08T12:00:00Z" ||
		len(e.Verified) != 1 || e.Verified[0].By != "human:fixture" || e.Verified[0].At.Format(time.RFC3339Nano) != "2026-03-09T15:00:00Z" {
		return errors.New("authored generation or review event changed")
	}
	if slices.Contains(e.Warnings, "invalid_stale_after") != (want == "malformed") {
		return errors.New("incorrect deadline warning")
	}
	if want == "fresh" || want == "stale" {
		if e.StaleAfter != day || e.StaleAfterUTC == nil || e.StaleAfterUTC.Format(time.RFC3339Nano) != day+"T00:00:00Z" {
			return errors.New("written date or UTC comparison instant lost")
		}
	} else if e.StaleAfterUTC != nil {
		return errors.New("invented comparison instant")
	}
	return nil
}

type factsLinks struct{ edges, assertions int }

func (r *rig) factsPeople(ctx context.Context, client *apiclient.Client, version string) (factsLinks, error) {
	var links factsLinks
	id, err := uuid.Parse(version)
	if err != nil {
		return links, err
	}
	q := &apiclient.GetVersionPeopleRequestOptions{
		PathParams: &apiclient.GetVersionPeoplePath{VersionID: id},
		Query:      &apiclient.GetVersionPeopleQuery{Disclosure: new(apiclient.GetVersionPeopleQueryDisclosure("safe"))},
	}
	err = await(ctx, func(ctx context.Context) bool {
		people, err := client.GetVersionPeople(ctx, q)
		if err != nil || people == nil || people.ContentVersionID != version {
			r.t.Fatal("missing or mismatched version people")
		}
		switch people.State {
		case "none", "pending":
			return false
		case "published":
			if people.Edges == nil || people.Assertions == nil {
				r.t.Fatal("missing published people fields")
			}
			links = factsLinks{len(people.Edges), len(people.Assertions)}
			return true
		default:
			r.t.Fatal("people facts failed to publish")
			return false
		}
	})
	if err != nil {
		return links, fmt.Errorf("awaiting published people: %w", err)
	}
	return links, nil
}

// A new canonical person or an identity added to the original person can
// escape a version-only check even when its safe edges are empty.
func factsIdentity(ctx context.Context, client *apiclient.Client, person api.Person) error {
	page, err := client.ListPeople(ctx, &apiclient.ListPeopleRequestOptions{Query: &apiclient.ListPeopleQuery{Limit: new(2)}})
	if err != nil || page == nil || len(page.Items) != 1 || page.NextCursor != "" || page.Items[0].PersonID != person.PersonID {
		return errors.New("unexpected people in the synthetic vault")
	}
	id, err := uuid.Parse(person.PersonID)
	if err != nil {
		return err
	}
	detail, err := client.GetPerson(ctx, &apiclient.GetPersonRequestOptions{PathParams: &apiclient.GetPersonPath{PersonID: id}})
	if err != nil || detail == nil || detail.Person != person ||
		detail.Identities == nil || len(detail.Identities) != 0 ||
		detail.ExternalIdentities == nil || len(detail.ExternalIdentities) != 0 ||
		detail.Assertions == nil || len(detail.Assertions) != 0 || detail.AssertionsTruncated {
		return errors.New("seeded person changed or acquired an identity or assertion")
	}
	return nil
}

// This issue has no attachment or closure. Only its own event stream can
// establish who created it and when, irrespective of the note's dates.
func (r *rig) factsIssueCreated(ctx context.Context) (time.Time, error) {
	var page struct {
		Reset  bool `json:"reset_required"`
		Events []struct {
			Issue string    `json:"issue_uid"`
			Type  string    `json:"type"`
			Actor string    `json:"actor"`
			At    time.Time `json:"created_at"`
		} `json:"events"`
	}
	var created time.Time
	if err := readJSON(ctx, r.kata, &page, "events", "--after", "0", "--limit", "100"); err != nil || page.Reset || len(page.Events) >= 100 {
		return created, errors.New("incomplete synthetic issue history")
	}
	for _, event := range page.Events {
		if event.Issue != r.issue {
			continue
		}
		if event.Type == "issue.closed" {
			return created, errors.New("unexpected closure of the uncited issue")
		}
		if event.Type != "issue.created" {
			continue
		}
		if !created.IsZero() || event.Actor != "fixture" || event.At.IsZero() {
			return created, errors.New("unexpected synthetic issue actor or creation time")
		}
		created = event.At
	}
	if created.IsZero() {
		return created, errors.New("missing synthetic issue creation")
	}
	return created, nil
}
