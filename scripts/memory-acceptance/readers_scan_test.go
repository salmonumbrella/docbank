//go:build memory_acceptance

package acceptance

import (
	"context"
	"fmt"
	"os"
	"time"
)

// One directory rename can generate several native wakes, each followed
// by a full reconciliation. Cross the notification budget in one move,
// then take the inert padding back out before exercising the tiny inventory.
// Only the configured periodic scans can now observe the disappearance.
func (r *rig) readerPolling(ctx context.Context) {
	r.t.Helper()
	padding, mounted := r.path("writer/padding"), r.path("source/padding")
	check(r.t, os.Mkdir(padding, 0700))
	for i := range 32768 {
		check(r.t, ctx.Err())
		check(r.t, os.WriteFile(fmt.Sprintf("%s/%d.txt", padding, i), nil, 0600))
	}
	check(r.t, os.Rename(padding, mounted))
	r.readerWatchState(ctx, "polling", "running")
	check(r.t, os.Rename(mounted, padding))
}

func (r *rig) readerWatchState(ctx context.Context, mode, status string) {
	r.t.Helper()
	check(r.t, await(ctx, func(ctx context.Context) bool {
		watches, err := r.readerClient(ctx).ListWatchedInboxes(ctx)
		if err != nil || watches == nil || len(watches.Items) != 1 || watches.Items[0].CollectionID != r.collection {
			r.t.Fatal("lost the enrolled watch")
		}
		watch := watches.Items[0]
		return watch.CaptureMode == mode && watch.Job != nil && watch.Job.Status == status
	}))
}

// Inspect the first publication after the change. Waiting for the desired
// rows instead would hide an incorrect intervening inventory.
func (r *rig) readerNextScan(ctx context.Context, after time.Time, want ...receipt) readerList {
	r.t.Helper()
	var page readerList
	check(r.t, await(ctx, func(ctx context.Context) bool {
		var ok bool
		page, ok = r.readerListPage(ctx, "", "", 100)
		return ok && page.Scan.After(after)
	}))
	if page.Total != len(want) || len(page.Items) != len(want) || page.Next != "" {
		r.t.Fatal("unexpected population on first published scan")
	}
	for _, a := range want {
		if !page.contains(a, false) {
			r.t.Fatal("scan changed an unrelated binding")
		}
	}
	return page
}

func (r *rig) readerUnknown(ctx context.Context, previous time.Time, notes ...receipt) {
	r.t.Helper()
	check(r.t, await(ctx, func(ctx context.Context) bool {
		page, ok := r.readerListPage(ctx, "", "", 100)
		if ok && !page.Scan.Equal(previous) {
			r.t.Fatal("published a new inventory before observing uncertainty")
		}
		return !ok
	}))
	for _, a := range notes {
		r.readerDenied(ctx, "read", readerCurrent(a), 503, "memory_pending")
	}
	if _, ok := r.readerListPage(ctx, "A", "", 100); ok {
		r.t.Fatal("search disclosed a result or count during uncertainty")
	}
}

func (r *rig) readerRetirement(ctx context.Context, total, remove int, reuse bool) {
	r.readerPolling(ctx)
	var notes []receipt
	for i := range total {
		folder := "gone"
		if i >= remove {
			folder = "kept"
		}
		notes = append(notes, r.checkpointPath(ctx, fmt.Sprintf("%s/n%d.md", folder, i), contentA))
	}
	r.readerReady(ctx, notes...)
	// Synchronize with a completed pass, then remove the whole subset in
	// one filesystem operation. No intervening partial population exists.
	before := r.readerNextScan(ctx, time.Now(), notes...)
	if before.Mode != "polling" {
		r.t.Fatal("native notifications could race the two inventories")
	}
	a := notes[0]
	gone := r.path("source/gone")
	away := r.path("writer/away")
	check(r.t, os.Rename(gone, away))
	// While the previous inventory is still authoritative, the confined
	// current open itself must detect ENOENT and return no saved text.
	for _, old := range notes[:remove] {
		r.readerDenied(ctx, "read", readerCurrent(old), 410, "memory_missing")
	}
	if page, ok := r.readerListPage(ctx, "", "", 100); !ok || !page.Scan.Equal(before.Scan) {
		r.t.Fatal("missed the read between unlink and reconciliation")
	}
	// complete_as_of is the start of a published walk. The very next
	// publication must come from a walk begun after the pending reads,
	// even if they raced the start of the first full inventory.
	after := time.Now()
	if remove > total/2 {
		// The initial complete inventory withdraws discovery. No count,
		// snippet or "confirmed missing" may escape before confirmation.
		r.readerUnknown(ctx, before.Scan, notes[:remove]...)
		after = time.Now()
		if reuse {
			check(r.t, os.Rename(away, gone))
			b, _ := r.waitPath(ctx, a.Path, contentA)
			if b.LineageID == a.LineageID || b.NodeID != a.NodeID || b.ContentVersionID != a.ContentVersionID {
				r.t.Fatal("uncertain reuse must break lineage before archive retirement")
			}
			if page := r.readerNextScan(ctx, before.Scan, b); !page.Scan.After(after) {
				r.t.Fatal("reappearance published without a fresh inventory")
			}
			r.readerDenied(ctx, "read", readerCurrent(a), 409, "memory_stale")
			r.readerCurrentBytes(ctx, b, contentA)
			r.readerOriginal(ctx, a, contentA)
			page := r.readerHistory(ctx, a.Path, a, b)
			for _, item := range page.Items {
				if item.Candidate != nil {
					r.t.Fatal("continuation crossed uncertain disappearance")
				}
			}
			return
		}
	}
	if page := r.readerNextScan(ctx, before.Scan, notes[remove:]...); !page.Scan.After(after) {
		r.t.Fatal("retired without an independent scan after the current reads")
	}
	for _, old := range notes[:remove] {
		r.readerDenied(ctx, "read", readerCurrent(old), 410, "memory_missing")
		r.readerOriginal(ctx, old, contentA)
	}
}

func (r *rig) readerOutage(ctx context.Context) {
	const ref = "sub/guide.md"
	r.readerPolling(ctx)
	a := r.checkpointPath(ctx, ref, contentA)
	b := r.checkpointPath(ctx, "other.md", contentB)
	r.readerReady(ctx, a, b)
	before := r.readerNextScan(ctx, time.Now(), a, b)
	// A symlink in place of a known subtree blocks the inventory. The
	// same runner must reconcile both original bindings once restored.
	dir, away := r.path("source/sub"), r.path("writer/sub")
	check(r.t, os.Rename(dir, away))
	check(r.t, os.Symlink(away, dir))
	r.readerUnknown(ctx, before.Scan, a, b)
	r.readerOriginal(ctx, a, contentA)
	check(r.t, os.Remove(dir))
	check(r.t, os.Rename(away, dir))
	before = r.readerNextScan(ctx, time.Now(), a, b)
	r.readerCurrentBytes(ctx, a, contentA)

	// An unreadable subtree prevents a complete inventory. Restore its
	// permissions even on failure so fixture cleanup can remove it.
	r.t.Cleanup(func() { _ = os.Chmod(dir, 0700) })
	check(r.t, os.Chmod(dir, 0))
	r.readerDenied(ctx, "read", readerCurrent(a), 404, "memory_unavailable")
	r.readerFailure(ctx, ref, contentA, "inaccessible")
	r.readerUnknown(ctx, before.Scan, a, b)
	// The failed point checkpoint withdraws discovery immediately. A
	// subsequent directory walk with EACCES stops the watch job.
	r.readerWatchState(ctx, "stopped", "failed")
	r.readerDenied(ctx, "watches/notes/wait", readerArgs{
		"collection_id": r.collection, "path": ref, "sha256": a.SHA256, "timeout_seconds": 0,
	}, 503, "memory_watch_stopped")
	r.readerUnknown(ctx, before.Scan, a, b)
	r.readerOriginal(ctx, a, contentA)
	check(r.t, os.Chmod(dir, 0700))
	r.stop(ctx)
	check(r.t, r.launchDoc(ctx))
	recovered := r.readerNextScan(ctx, before.Scan, a, b)
	src := r.path("source")
	check(r.t, os.Rename(src, r.path("detached")))
	r.readerUnknown(ctx, recovered.Scan, a, b)
	r.readerOriginal(ctx, a, contentA)
	// Reusing the absolute pathname is not reauthorization of the root.
	check(r.t, os.MkdirAll(dir, 0700))
	check(r.t, os.WriteFile(r.path("source/"+ref), []byte(contentA), 0600))
	r.stop(ctx)
	check(r.t, r.launchDoc(ctx))
	status, raw := r.readerHTTP(ctx, "GET", readerSourcesPath(r.collection, "", "", 100), nil)
	if status != 404 || !readerProblem(raw, "memory_unavailable") {
		r.t.Fatal("remount trusted without reattachment")
	}
	r.readerDenied(ctx, "read", readerCurrent(a), 404, "memory_unavailable")
	r.readerOriginal(ctx, a, contentA)
	r.readerEnroll(ctx, "reattach")
	again, _ := r.waitPath(ctx, ref, contentA)
	r.readerScan(ctx, again)
	if again.LineageID == a.LineageID || again.NodeID != a.NodeID || again.ContentVersionID != a.ContentVersionID {
		r.t.Fatal("reattachment failed to separate identity from archive version")
	}
	r.readerOriginal(ctx, a, contentA)
	for _, row := range r.readerHistory(ctx, ref, a, again).Items {
		if row.Candidate != nil {
			r.t.Fatal("suggested continuity across a different root")
		}
	}
}

func (r *rig) readerExclusion(ctx context.Context) {
	a := r.checkpointPath(ctx, "sealed/secret.md", "hiddenwren\n")
	b := r.checkpointPath(ctx, "visible.md", "publicwren\n")
	r.readerReady(ctx, a, b)
	r.readerSearch(ctx, "hiddenwren", a)
	r.readerOriginal(ctx, a, "hiddenwren\n")
	page, ok := r.readerListPage(ctx, "", "", 1)
	if !ok || page.Next == "" {
		r.t.Fatal("missing pre-exclusion cursor")
	}
	r.readerEnroll(ctx, "narrow")
	r.readerReady(ctx, b)
	r.readerSearch(ctx, "", b)
	r.readerSearch(ctx, "hiddenwren")
	r.readerDenied(ctx, "read", readerCurrent(a), 404, "memory_unavailable")
	r.readerDenied(ctx, "history", readerArgs{"collection_id": r.collection, "path": a.Path, "limit": 1}, 404, "memory_unavailable")
	r.readerGap(ctx, a)
	code, raw := r.readerHTTP(ctx, "GET", readerSourcesPath(r.collection, "", page.Next, 1), nil)
	if !(code == 422 && readerProblem(raw, "validation") || code == 409 && readerProblem(raw, "memory_stale")) {
		r.t.Fatal("pre-exclusion cursor was not invalidated")
	}
	// Archive administration remains separately authorized.
	r.readerVersions(ctx, a)
}
