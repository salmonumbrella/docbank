//go:build memory_acceptance

package acceptance

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const (
	okfDay          = "2026-12-14"
	okfShared       = "[Guide](/guide.md)"
	okfOther        = "[Plan](plan.md)"
	okfNotesEntry   = "- **Révisé** " + okfShared
	okfProjectEntry = "- Compared " + okfShared + " and " + okfOther
	okfNotesLog     = "# Changes\r\n\r\n## " + okfDay + "\r\n" + okfNotesEntry + "\r\n\r\n## 2026-12-12\r\n- Earlier entry\r\n\r\n~~~md\r\n## " + okfDay + "\r\n- [Fake](/guide.md)\r\n~~~\r\n"
	okfProjectLog   = "## " + okfDay + "\n" + okfProjectEntry + "\n"
	okfReferrer     = "See " + okfShared + ".\n"
)

type okfLog struct {
	ref         receipt
	body, entry string
}

func (r *rig) okfDayEntries(ctx context.Context, folder, day string, want ...okfLog) {
	r.t.Helper()
	got := r.okfBundle(ctx, "log", folder, "", day)
	inspected := 2
	if folder != "" {
		inspected = 1
	}
	if got.Inspected != inspected || len(got.Items) != inspected || got.Date != day || got.MatchedLogs != len(want) || len(got.Logs) != len(want) || got.EntryCount != len(want) ||
		got.Concepts != 0 || got.BaseState != "pass" || got.Reserved != got.Inspected {
		r.t.Fatal("editorial day lost scope or counted links as entries")
	}
	for i, log := range want {
		source := got.Logs[i]
		if !sameLoadVersion(source.receipt, log.ref) || len(source.Entries) != 1 {
			r.t.Fatal("wrong log source or repeated entry")
		}
		entry := source.Entries[0]
		start := strings.Index(log.body, log.entry)
		if start < 0 || entry.Date != day || entry.Text != strings.TrimPrefix(log.entry, "- ") || entry.Start != start || entry.End != start+len(log.entry) {
			r.t.Fatal("log entry changed the original prose or byte range")
		}
	}
}

// The shared target receives two editorial mentions and a single ordinary
// backlink. Only one log entry mentions the other target. Count by the day
// on the occurrence, never by the observation time or number of files.
func (r *rig) okfDayLinks(ctx context.Context, notes, project okfLog, guide, plan, ordinary receipt, notesDay string) {
	r.t.Helper()
	shared := r.okfLinks(ctx, "to", guide, "")
	if shared.Lineages != 3 || shared.Notes != 1 || shared.Occurrences != 3 ||
		!slices.Equal(shared.Counts, []okfLinkCount{{"note", 1, 1}, {"index", 0, 0}, {"log", 2, 2}}) {
		r.t.Fatal("ordinary and editorial backlinks were combined")
	}
	note := r.okfLinks(ctx, "to", guide, "note")
	if note.Lineages != 1 || note.Notes != 1 || len(note.Items) != 1 || !note.Items[0].matches(okfReferrer, okfShared, ordinary, guide, "note", "") {
		r.t.Fatal("ordinary backlink gained an editorial date or a hidden source")
	}
	mentions := r.okfLinks(ctx, "to", guide, "log")
	other := r.okfLinks(ctx, "to", plan, "log")
	if mentions.Notes != 0 || mentions.Lineages != 2 || len(mentions.Items) != 2 ||
		!mentions.Items[0].matches(notes.body, okfShared, notes.ref, guide, "log", notesDay) ||
		!mentions.Items[1].matches(project.body, okfShared, project.ref, guide, "log", okfDay) ||
		other.Notes != 0 || other.Lineages != 1 || len(other.Items) != 1 ||
		!other.Items[0].matches(project.body, okfOther, project.ref, plan, "log", okfDay) {
		r.t.Fatal("scoped log link lost its range, date or target")
	}
	for _, link := range append(mentions.Items, note.Items...) {
		if !slices.Contains(shared.Items, link) {
			r.t.Fatal("filtered and unfiltered backlinks disagree")
		}
	}
}

// Only this daemon child changes TZ. The fixture still owns and reaps it,
// and discovery must point to the same authenticated vault after restart.
func (r *rig) okfZone(ctx context.Context, zone string) {
	r.t.Helper()
	r.stop(ctx)
	home, err := filepath.EvalSymlinks(r.home)
	if err != nil || home != r.home || filepath.Dir(home) != r.root {
		r.t.Fatal("unsafe fixture home")
	}
	cmd := r.command(r.life, "docbank", "daemon", "run")
	cmd.Env = append(cmd.Env, "TZ="+zone)
	check(r.t, cmd.Start())
	r.docbank = cmd
	check(r.t, await(ctx, r.ownsDoc))
	var info struct {
		ID   string `json:"vault_id"`
		Path string `json:"vault_path"`
	}
	check(r.t, readJSON(ctx, r.doc, &info, "vault", "info"))
	if info.ID != r.vaultID || info.Path != r.home {
		r.t.Fatal("timezone restart changed the selected vault")
	}
	check(r.t, r.launchKata(ctx))
}

func okfEditorialDay(t *testing.T) {
	ctx := t.Context()
	r := start(ctx, t)
	r.enrollWithInterval(ctx, "3s")
	hidden := r.path("source/.hidden/log.md")
	check(t, os.MkdirAll(filepath.Dir(hidden), 0700))
	check(t, os.WriteFile(hidden, []byte(okfNotesLog), 0600))
	guide := r.checkpointPath(ctx, "guide.md", okfGuide)
	plan := r.checkpointPath(ctx, "projects/example/plan.md", "# Plan\n")
	ordinary := r.checkpointPath(ctx, "reference.md", okfReferrer)
	notes := okfLog{r.checkpointPath(ctx, "notes/log.md", okfNotesLog), okfNotesLog, okfNotesEntry}
	project := okfLog{r.checkpointPath(ctx, "projects/example/log.md", okfProjectLog), okfProjectLog, okfProjectEntry}
	r.readerReady(ctx, notes.ref, project.ref, guide, plan, ordinary)
	before := r.okfSnapshot(ctx)
	for _, zone := range []string{"America/Los_Angeles", "Pacific/Kiritimati"} {
		r.okfZone(ctx, zone)
		r.readerReady(ctx, notes.ref, project.ref, guide, plan, ordinary)
		r.okfDayEntries(ctx, "", okfDay, notes, project)
		r.okfDayEntries(ctx, "projects/example", okfDay, project)
		r.okfDayEntries(ctx, "", "2026-12-12", okfLog{notes.ref, notes.body, "- Earlier entry"})
		r.okfDayLinks(ctx, notes, project, guide, plan, ordinary, okfDay)
		r.okfUnchanged(ctx, before)
	}
	p := r.okfHold(ctx, notes.ref)
	r.okfUnchanged(ctx, before)
	const moved = "2026-12-13"
	changed := strings.Replace(notes.body, okfDay, moved, 1)
	current := okfLog{r.checkpointPath(ctx, notes.ref.Path, changed), changed, notes.entry}
	if current.ref.ContentVersionID == notes.ref.ContentVersionID {
		t.Fatal("log edit reused the held UUID")
	}
	r.readerReady(ctx, current.ref)
	before = r.okfSnapshot(ctx)
	r.okfDayEntries(ctx, "", okfDay, project)
	r.okfDayEntries(ctx, "notes", okfDay)
	r.okfDayEntries(ctx, "", moved, current)
	r.okfDayLinks(ctx, current, project, guide, plan, ordinary, moved)
	r.readerOriginal(ctx, notes.ref, notes.body)
	r.readerVersions(ctx, notes.ref, current.ref)
	check(t, r.active(ctx, p))
	r.okfUnchanged(ctx, before)

	for _, tc := range []struct{ heading, code string }{
		{"2026-12-15", "log_order"},
		{"2026-02-29", "log_date"},
	} {
		body := strings.Replace(changed, "2026-12-12", tc.heading, 1)
		a := r.checkpointPath(ctx, notes.ref.Path, body)
		r.readerReady(ctx, a)
		before = r.okfSnapshot(ctx)
		v := r.okfValidate(ctx, "--path", a.Path, true)
		if v.BaseState != "fail" || len(v.Items) != 1 || !sameLoadVersion(v.Items[0].receipt, a) ||
			!slices.Contains(v.Items[0].Errors, tc.code) {
			t.Fatal("strict log validation missed invalid heading", tc.code)
		}
		start := strings.Index(body, "## "+tc.heading)
		found := false
		for _, finding := range v.Items[0].LogFindings {
			if finding.Code == tc.code && finding.Start == start && finding.End == start+len("## "+tc.heading) {
				found = true
			}
		}
		if !found || r.okfRead(ctx, a, body, false).Kind != "log" {
			t.Fatal("invalid date lost its original bytes or diagnostic range")
		}
		r.okfUnchanged(ctx, before)
	}
}
