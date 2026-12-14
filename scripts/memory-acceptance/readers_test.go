//go:build memory_acceptance

package acceptance

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

func TestFullReaders(t *testing.T) {
	t.Run("handoff", func(t *testing.T) {
		ctx := t.Context()
		r := start(ctx, t)
		// A checkpoint confirms one save. Discovery also waits for a complete scan.
		p, err := r.handoffWithInterval(ctx, "", "3s")
		check(t, err)
		check(t, r.readers(ctx, p))
	})
	readerScenarios(t)
}

// checkpointPath models an in-place edit. Replacement tests explicitly rename
// a different inode into place. Save the original acknowledgement for holds.
func (r *rig) checkpointPath(ctx context.Context, ref, body string) receipt {
	r.t.Helper()
	check(r.t, ctx.Err())
	if !fs.ValidPath(ref) || ref == "." {
		r.t.Fatal("invalid fixture path")
	}
	root, err := os.OpenRoot(r.path("source"))
	check(r.t, err)
	defer root.Close()
	check(r.t, root.MkdirAll(filepath.Dir(ref), 0700))
	check(r.t, root.WriteFile(ref, []byte(body), 0600))
	a, raw := r.waitPath(ctx, ref, body)
	check(r.t, os.WriteFile(r.path(a.ContentVersionID+".json"), raw, 0600))
	return a
}

func (r *rig) readers(ctx context.Context, p result) error {
	r.stop(ctx)
	if err := r.launch(ctx); err != nil {
		return err
	}
	if err := r.active(ctx, p); err != nil {
		return err
	}
	r.readerReady(ctx, p.B)
	r.readerVersions(ctx, p.A, p.B)
	companion := r.checkpointPath(ctx, "companion.md", "restore ivorythrush [runbook](runbooks/restore.md)\n")
	r.readerReady(ctx, p.B, companion)
	r.readerSearch(ctx, "", companion, p.B)
	r.readerSearch(ctx, "restore", companion)
	r.readerOriginal(ctx, p.A, contentA)
	r.readerCurrentBytes(ctx, p.B, contentB)
	r.readerHistory(ctx, note, p.A, p.B)
	r.readerVersions(ctx, p.A, p.B)
	r.readerAudience(ctx, p, companion)
	r.readerKataRevocation(ctx, p)
	r.readerComparison(ctx, p)
	return nil
}

func readerScenarios(t *testing.T) {
	for _, tc := range []struct {
		name string
		run  func(*rig, context.Context)
	}{
		{"moves", (*rig).readerMoves},
		{"replacements", (*rig).readerReplacements},
		{"recovery", (*rig).readerRecovery},
		{"paging", (*rig).readerPaging},
		{"outage", (*rig).readerOutage},
		{"exclusion", (*rig).readerExclusion},
		{"divergence", (*rig).readerDivergence},
		{"burst", (*rig).readerBurst},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			s := newRig(ctx, t)
			s.readerEnroll(ctx, "enroll")
			tc.run(s, ctx)
		})
	}
	for _, tc := range []struct {
		name          string
		total, remove int
		reuse         bool
	}{
		{"one-of-three", 3, 1, false}, {"majority", 3, 2, false}, {"sole", 1, 1, false}, {"uncertain-reuse", 1, 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			s := newRig(ctx, t)
			s.readerEnroll(ctx, "enroll")
			s.readerRetirement(ctx, tc.total, tc.remove, tc.reuse)
		})
	}
}
