//go:build memory_acceptance

package acceptance

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

func TestProofFallback(t *testing.T) {
	ctx := t.Context()
	r := newRig(ctx, t)
	degraded, overlap, accepted := r.fallback(ctx)
	if !degraded || !overlap || !accepted {
		t.Fatal("scan blocked checkpoint")
	}
}

// os/exec serializes stderr writes. Publish only fixture milestones, never
// retain daemon diagnostics or assume a write ends at a record boundary.
type scanLog struct {
	pending             []byte
	budget, first, last chan struct{}
}

const budgetError = "filesystem notification budget exceeds 32768 entry units"

func (l *scanLog) Write(p []byte) (int, error) {
	l.pending = append(l.pending, p...)
	for {
		line, rest, ok := bytes.Cut(l.pending, []byte{'\n'})
		if !ok {
			break
		}
		l.pending = rest
		var event chan struct{}
		switch {
		case bytes.Contains(line, []byte(budgetError)):
			event = l.budget
		case bytes.Contains(line, []byte("watched inbox file processed")):
			switch {
			case bytes.Contains(line, []byte("000.md")):
				event = l.first
			case bytes.Contains(line, []byte("zzz.md")):
				event = l.last
			}
		}
		if event != nil {
			select {
			case <-event:
			default:
				close(event)
			}
		}
	}
	return len(p), nil
}

func (r *rig) requireMode(ctx context.Context, mode string) {
	r.t.Helper()
	err := await(ctx, func(ctx context.Context) bool {
		var page struct {
			Items []struct {
				ID       string `json:"collection_id"`
				Mode     string `json:"capture_mode"`
				Interval string `json:"scan_interval"`
				Job      *struct {
					Status string `json:"status"`
					Error  string `json:"error"`
				} `json:"job"`
			} `json:"items"`
		}
		if readJSON(ctx, r.doc, &page, "watch", "list") != nil || len(page.Items) != 1 {
			return false
		}
		w := page.Items[0]
		interval, err := time.ParseDuration(w.Interval)
		return err == nil && interval == 15*time.Minute && w.ID == r.collection && w.Mode == mode && w.Job != nil && w.Job.Status == "running" && strings.Contains(w.Job.Error, budgetError) == (mode == "polling")
	})
	if err != nil {
		r.t.Fatalf("watch did not reach %s with expected job diagnostic: %v", mode, err)
	}
}

func (r *rig) fallback(ctx context.Context) (degraded, overlap, accepted bool) {
	t := r.t
	r.enroll(ctx)
	r.stop(ctx)
	root := r.path("source")
	aged := time.Now().Add(-time.Minute)
	write := func(name, data string) {
		f := r.path("source/" + name)
		check(t, os.WriteFile(f, []byte(data), 0600))
		check(t, os.Chtimes(f, aged, aged))
	}
	write("000.md", contentA)
	const middle = 512
	body := strings.Repeat("synthetic scan load\n", 512)
	for i := range middle {
		write(fmt.Sprintf("m%03d-note.md", i), fmt.Sprintf("# Note %d\n%s", i, body))
	}
	write("zzz.md", "# End\n")
	entries, err := os.ReadDir(root)
	check(t, err)
	count := 32768 - len(entries)
	padding := func(i int) string { return r.path(fmt.Sprintf("source/pad-%05d.txt", i)) }
	for i := range count {
		check(t, os.WriteFile(padding(i), nil, 0600))
	}
	entries, err = os.ReadDir(root)
	check(t, err)
	if len(entries) != 32768 {
		t.Fatal("incorrect notification budget fixture")
	}

	log := &scanLog{budget: make(chan struct{}), first: make(chan struct{}), last: make(chan struct{})}
	r.docLog = log
	scan, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	check(t, r.launchDoc(scan))
	// Cold start still requires two stable reads. Wait for publication itself.
	select {
	case <-log.first:
	case <-log.last:
		t.Fatal("scan reached zzz.md before 000.md")
	case <-scan.Done():
		t.Fatal("no initial 000.md import")
	}
	// Prove that notification enrollment had already failed before the
	// overlapping checkpoint. Waiting for the diagnostic later would
	// allow an earlier native-mode checkpoint to satisfy this test.
	select {
	case <-log.budget:
	default:
		t.Fatal("missing notification budget diagnostic")
	}
	var first struct {
		ID      int64  `json:"id"`
		Version string `json:"current_version_id"`
		Hash    string `json:"blob_hash"`
	}
	check(t, readJSON(scan, r.doc, &first, "document", "stat", "/kata/notes/000.md"))
	if !validID(first.Version) || first.Hash != digest(contentA) {
		t.Fatal("wrong first import")
	}
	checkpoint := func(data string) receipt {
		check(t, os.WriteFile(r.path("source/000.md"), []byte(data), 0600))
		deadline, end := context.WithTimeout(scan, 30*time.Second)
		defer end()
		a, _ := r.waitPath(deadline, "000.md", data)
		check(t, deadline.Err())
		if a.NodeID != first.ID || a.ContentVersionID == first.Version {
			t.Fatal("checkpoint did not advance first import")
		}
		return a
	}
	select {
	case <-log.last:
		t.Fatal("no scan overlap at request start")
	default:
	}
	b := checkpoint(contentB)
	select {
	case <-log.last:
		t.Fatal("checkpoint queued behind scan")
	default:
	}
	select {
	case <-log.last:
	case <-scan.Done():
		t.Fatal("scan did not reach zzz.md")
	}
	r.requireMode(scan, "polling")
	// Matured paths need not be committed in directory order. Let the
	// full cold import use its scan deadline. The checkpoint must still
	// beat the final marker within its separate 30-second deadline.
	check(t, awaitUntil(scan, func(ctx context.Context) bool {
		var info struct {
			Files    int `json:"live_files"`
			Versions int `json:"content_versions"`
		}
		return readJSON(ctx, r.doc, &info, "vault", "info") == nil && info.Files == middle+2 && info.Versions == middle+3
	}))
	c := checkpoint("# C\r\n")
	if c.ContentVersionID == b.ContentVersionID || c.LineageID != b.LineageID {
		t.Fatal("second polling checkpoint did not advance same lineage")
	}
	r.requireMode(scan, "polling")
	r.stop(ctx)
	r.docLog = nil
	for i := range count {
		check(t, os.Remove(padding(i)))
	}
	check(t, r.launchDoc(ctx))
	r.requireMode(ctx, "native")
	return true, true, true
}
