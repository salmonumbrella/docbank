//go:build memory_acceptance

package acceptance

import (
	"context"
	"encoding/json/v2"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func TestProofReplay(t *testing.T) {
	for _, fault := range []string{"lost-hold", "lost-link", "lost-close", "stale-revision"} {
		t.Run(fault, func(t *testing.T) {
			ctx := t.Context()
			r := start(ctx, t)
			a, err := r.handoff(ctx, fault)
			if fault == "stale-revision" {
				if err == nil || !strings.Contains(err.Error(), "revision_conflict") || a.Links != 1 || a.Closes != 0 || r.state(ctx).Status != "open" {
					t.Fatalf("expected revision conflict with intact link: %v", err)
				}
				check(t, r.active(ctx, a))
				// Model an explicit decision to close at this revision, never a
				// blanket retry if another edit arrives during the restart.
				a.AuthorizedRevision = r.state(ctx).Revision
				r.save(ctx, a)
			} else if !errors.Is(err, errInterrupted) {
				t.Fatalf("unexpected failure before interruption: %v", err)
			}
			b, err := r.resume(ctx)
			check(t, err)
			if fault == "lost-hold" && (r.lostHoldID == "" || b.Hold != r.lostHoldID) {
				t.Fatal("lost hold retry returned a different claim")
			}
			if fault == "lost-link" && (r.lostLinkID == "" || b.Attachment != r.lostLinkID) {
				t.Fatal("lost link retry returned a different attachment")
			}
			if b.Links != 1 || b.Closes != 1 || b.ClosedVersion != a.A.ContentVersionID || (fault == "stale-revision" && b.CloseKey == a.CloseKey) {
				t.Fatal("retry changed evidence")
			}
		})
	}
}

var errInterrupted = errors.New("reply lost before recording result")

func (r *rig) save(ctx context.Context, p result) {
	check(r.t, ctx.Err())
	b, err := json.Marshal(p)
	check(r.t, err)
	tmp := r.path("journal.new")
	check(r.t, os.WriteFile(tmp, b, 0600))
	check(r.t, os.Rename(tmp, r.path("journal")))
}

func (r *rig) state(ctx context.Context) issueState {
	var response struct {
		Issue issueState `json:"issue"`
	}
	check(r.t, readJSON(ctx, r.kata, &response, "show", r.issue))
	s := response.Issue
	if s.UID != r.issue || s.ProjectID != r.project || s.Revision <= 0 {
		r.t.Fatal("issue identity changed")
	}
	return s
}

type evidencePayload struct {
	Reason   string `json:"reason"`
	Evidence []link `json:"evidence"`
}

func (e evidencePayload) matches(p result) bool {
	return e.Reason == "done" && len(e.Evidence) == 1 && e.Evidence[0].ID == p.Attachment && e.Evidence[0].File.Version == p.A.ContentVersionID
}
func (r *rig) closes(ctx context.Context, p result) int {
	var page struct {
		Reset  bool `json:"reset_required"`
		Events []struct {
			UID     string          `json:"event_uid"`
			Type    string          `json:"type"`
			Issue   string          `json:"issue_uid"`
			Payload evidencePayload `json:"payload"`
		} `json:"events"`
	}
	check(r.t, readJSON(ctx, r.kata, &page, "events", "--after", "0", "--limit", "100"))
	if page.Reset || len(page.Events) == 0 || len(page.Events) >= 100 {
		r.t.Fatal("incomplete synthetic event history")
	}
	n := 0
	for _, event := range page.Events {
		if event.Issue == r.issue && event.Type == "issue.closed" {
			if event.UID == "" || (p.CloseUID != "" && p.CloseUID != event.UID) || !event.Payload.matches(p) {
				r.t.Fatal("wrong frozen attachment")
			}
			n++
		}
	}
	return n
}

type closeEvent struct {
	UID     string `json:"uid"`
	Type    string `json:"type"`
	Payload string `json:"payload"`
}
type closeReply struct {
	Issue    issueState `json:"issue"`
	Event    closeEvent `json:"event"`
	Original closeEvent `json:"original_event"`
	Reused   bool       `json:"reused"`
}

func (r *rig) sendClose(ctx context.Context, p result, message string) (closeReply, error) {
	var reply closeReply
	err := readJSON(ctx, r.kata, &reply, "close", r.issue, "--done", "--evidence", "attachment:"+p.Attachment, "--if-match", strconv.FormatInt(p.Revision, 10), "--message", message, "--idempotency-key", p.CloseKey)
	return reply, err
}
func (r *rig) close(ctx context.Context, p result, fault string) (result, error) {
	reply, err := r.sendClose(ctx, p, closeMessage)
	if err != nil {
		return p, err
	}
	if fault == "lost-close" {
		return p, errInterrupted
	}
	event := reply.Event
	if fault == "replay-close" {
		if !reply.Reused {
			r.t.Fatal("close retry created a fresh event")
		}
		event = reply.Original
	} else if reply.Reused {
		r.t.Fatal("unexpected close replay")
	}
	var evidence evidencePayload
	check(r.t, json.Unmarshal([]byte(event.Payload), &evidence))
	if event.UID == "" || event.Type != "issue.closed" || !evidence.matches(p) || reply.Issue.UID != r.issue ||
		reply.Issue.Status != "closed" || reply.Issue.ClosedReason != "done" || r.state(ctx).Status != "closed" {
		r.t.Fatal("invalid close receipt")
	}
	p.CloseUID = event.UID
	p.ClosedVersion = evidence.Evidence[0].File.Version
	return p, nil
}
func (r *rig) resume(ctx context.Context) (result, error) {
	r.stop(ctx)
	check(r.t, r.launch(ctx))
	data, err := os.ReadFile(r.path("journal"))
	check(r.t, err)
	var p result
	check(r.t, json.Unmarshal(data, &p))
	if p.Issue != r.issue || p.Key != "kata:"+r.issue+":"+p.A.ContentVersionID || !p.A.matches(r.vaultID, r.collection, contentA) {
		return p, errRejected
	}
	check(r.t, r.verifyVersion(ctx, p.A))
	state := r.state(ctx)
	if p.Hold != "" {
		check(r.t, r.active(ctx, p))
	}
	if p.CloseKey != "" {
		if state.Status == "closed" {
			if r.closes(ctx, p) != 1 {
				r.t.Fatal("lost close event")
			}
			p, err = r.close(ctx, p, "replay-close")
			check(r.t, err)
			if _, err = r.sendClose(ctx, p, closeMessage+" Changed."); err == nil || !strings.Contains(err.Error(), "idempotency_mismatch") {
				r.t.Fatalf("unexpected changed-key result: %v", err)
			}
			p.Links, p.Closes = len(r.attachments(ctx)), r.closes(ctx, p)
			return p, nil
		}
		if state.Status != "open" || r.closes(ctx, p) != 0 || state.Revision <= p.Revision || state.Revision != p.AuthorizedRevision {
			return p, errRejected
		}
		// Explicitly authorize the new revision only after inspecting the conflict.
		p.CloseKey = ""
	} else if p.B.ContentVersionID != "" {
		again := r.checkpoint(ctx, contentA)
		if again.ContentVersionID == p.A.ContentVersionID || again.ContentVersionID == p.B.ContentVersionID || again.NodeID != p.A.NodeID {
			r.t.Fatal("A-B-A did not advance version")
		}
	}
	return r.advance(ctx, p, "")
}

func TestProofReopen(t *testing.T) {
	ctx := t.Context()
	r := start(ctx, t)
	p, err := r.handoff(ctx, "")
	check(t, err)
	_, err = r.kata(ctx, "reopen", r.issue, "--comment", "Recheck the synthetic restore before another decision.")
	check(t, err)
	_, err = r.kata(ctx, "docbank", "attachments", "rm", r.issue, p.Attachment)
	check(t, err)
	replay, err := r.sendClose(ctx, p, closeMessage)
	check(t, err)
	if !replay.Reused || replay.Original.UID != p.CloseUID || replay.Issue.Status != "open" || r.state(ctx).Status != "open" || r.closes(ctx, p) != 1 || len(r.attachments(ctx)) != 0 {
		t.Fatal("replay changed reopened issue")
	}
	check(t, r.active(ctx, p))
}

func TestProofMismatch(t *testing.T) {
	ctx := t.Context()
	r := start(ctx, t)
	r.enroll(ctx)
	a := r.checkpoint(ctx, contentA)
	b := r.checkpoint(ctx, contentB)
	check(t, os.WriteFile(r.path("writer/"+note), []byte(contentA), 0600))
	raw, err := r.doc(ctx, "watch", "wait", "notes", note, "--sha256", a.SHA256, "--timeout", "0s", "--json")
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 4 {
		t.Fatalf("expected mismatch: %v", err)
	}
	var mismatch struct {
		Outcome string `json:"outcome"`
		Hash    string `json:"observed_sha256"`
		Size    int64  `json:"observed_size"`
	}
	check(t, json.Unmarshal(raw, &mismatch))
	if mismatch.Outcome != "source_changed" || mismatch.Hash != b.SHA256 || mismatch.Size != b.Size || strings.Contains(string(raw), "content_version_id") || strings.Contains(string(raw), "node_id") {
		t.Fatal("misleading mismatch receipt")
	}
	dest := r.path("source/" + note)
	st, err := os.Stat(dest)
	check(t, err)
	tmp := filepath.Join(filepath.Dir(dest), "edit.tmp")
	check(t, os.WriteFile(tmp, []byte(contentA), 0600))
	check(t, os.Chtimes(tmp, st.ModTime(), st.ModTime()))
	check(t, os.Rename(tmp, dest))
	c := r.wait(ctx, contentA)
	if c.ContentVersionID == a.ContentVersionID || c.ContentVersionID == b.ContentVersionID {
		t.Fatal("matched a historical digest")
	}
	// Determine the directory's actual normalization on this filesystem.
	const nfc = "caf\u00e9.md"
	const nfd = "cafe\u0301.md"
	check(t, os.WriteFile(r.path("source/"+nfc), []byte(contentA), 0600))
	entries, err := os.ReadDir(r.path("source"))
	check(t, err)
	var actual, alias string
	for _, e := range entries {
		switch e.Name() {
		case nfc:
			actual, alias = nfc, nfd
		case nfd:
			actual, alias = nfd, nfc
		}
	}
	if actual == "" {
		t.Fatal("missing Unicode fixture")
	}
	deny := func(ref string, codes ...int) {
		t.Helper()
		data, err := r.doc(ctx, "watch", "wait", "notes", ref, "--sha256", a.SHA256, "--timeout", "0s", "--json")
		if !errors.As(err, &exit) || ctx.Err() != nil || !slices.Contains(codes, exit.ExitCode()) {
			t.Fatalf("missing refusal: %v", err)
		}
		if len(data) == 0 {
			return
		}
		var fields map[string]any
		check(t, json.Unmarshal(data, &fields))
		for _, key := range []string{"sha256", "observed_sha256", "observed_size", "content_version_id", "node_id", "lineage_id"} {
			if _, ok := fields[key]; ok {
				t.Fatalf("unsafe path disclosed %s", key)
			}
		}
	}
	deny("private/draft.md", 3)
	deny("link.md", 1)
	deny("../writer/"+note, 2)
	// A normalization-sensitive filesystem reports the other spelling as missing.
	deny(alias, 1, 3)
	r.waitPath(ctx, actual, contentA)

	// TestMemoryEarlyMountLoss in internal/ingest injects loss exactly at
	// mutation. Exercise the same identity guard through the running daemon.
	source := r.path("source")
	offline := r.path("disconnected")
	check(t, os.Rename(source, offline))
	check(t, os.MkdirAll(r.path("source/runbooks"), 0700))
	check(t, os.WriteFile(dest, []byte(contentA), 0600))
	deny(note, 1, 3)
	check(t, r.verifyVersion(ctx, c))
	r.stop(ctx)
	check(t, os.Rename(source, r.path("substitute")))
	check(t, os.Rename(offline, source))
	check(t, r.launch(ctx))
	resumed := r.wait(ctx, contentA)
	if resumed.LineageID != c.LineageID || resumed.ContentVersionID != c.ContentVersionID {
		t.Fatal("disconnected source was falsely retired")
	}
}

func TestProofLinkFailures(t *testing.T) {
	ctx := t.Context()
	r := start(ctx, t)
	// Lose the hold acknowledgement, then recover its identity by key.
	intent, err := r.handoff(ctx, "lost-hold")
	if !errors.Is(err, errInterrupted) {
		t.Fatalf("hold setup: %v", err)
	}
	h, err := r.createHold(ctx, intent.A, intent.Key, reason)
	check(t, err)
	intent.Hold, intent.Owner = h.ID, h.Owner
	check(t, r.active(ctx, intent))
	if _, err := r.createHold(ctx, intent.A, intent.Key, "changed reason"); err == nil || !strings.Contains(err.Error(), conflictMessage) {
		t.Fatalf("expected same-key conflict: %v", err)
	}
	unchanged := func() {
		t.Helper()
		if len(r.attachments(ctx)) != 0 || r.state(ctx).Status != "open" || r.closes(ctx, intent) != 0 {
			t.Fatal("failed link changed issue")
		}
		check(t, r.active(ctx, intent))
	}
	wrong := intent.A
	wrong.NodeID++
	if _, err = r.linkVersion(ctx, wrong); err == nil || !strings.Contains(err.Error(), "docbank_not_found") {
		t.Fatalf("mismatched node: %v", err)
	}
	unchanged()
	r.stopChild(ctx, &r.docbank)
	if _, err = r.linkVersion(ctx, intent.A); err == nil || (!strings.Contains(err.Error(), "docbank_unreachable") && !strings.Contains(err.Error(), "docbank_key_unavailable")) {
		t.Fatalf("expected unavailable origin: %v", err)
	}
	check(t, r.launchDoc(ctx))
	unchanged()
	id := "id:" + intent.A.node()
	_, err = r.doc(ctx, "document", "remove", id)
	check(t, err)
	if _, err = r.linkVersion(ctx, intent.A); err == nil || !strings.Contains(err.Error(), "attachment_content_missing") {
		t.Fatalf("trashed link: %v", err)
	}
	_, err = r.doc(ctx, "document", "restore", id)
	check(t, err)
	unchanged()
	l, err := r.linkVersion(ctx, intent.A)
	check(t, err)
	intent.Attachment = l.ID
	_, err = r.kata(ctx, "docbank", "attachments", "rm", r.issue, l.ID)
	check(t, err)
	intent.Revision = r.state(ctx).Revision
	intent.CloseKey = "removed:" + r.issue
	if _, err = r.sendClose(ctx, intent, closeMessage); err == nil || !strings.Contains(err.Error(), "invalid attachment evidence") {
		t.Fatalf("expected missing attachment rejection: %v", err)
	}
	unchanged()
	r.release(ctx, intent)
	// Exit 4 must carry the released row. Confirm independently that
	// the stored claim remains released, with no new active membership.
	var replay *releasedReplay
	if _, err = r.resume(ctx); !errors.As(err, &replay) || replay.row.ID != h.ID || replay.row.Owner != h.Owner {
		t.Fatalf("expected released hold refusal with original JSON: %v", err)
	}
	var page struct {
		Items []hold `json:"items"`
		Next  string `json:"next_after"`
	}
	check(t, readJSON(ctx, r.doc, &page, "memory", "holds", "list", "--collection", r.collection))
	if page.Next != "" || len(page.Items) != 1 || page.Items[0].ID != h.ID || page.Items[0].ReleasedAt == nil || page.Items[0].Observation != intent.A || page.Items[0].Key != h.Key || page.Items[0].Owner != h.Owner || *page.Items[0].ReleasedAt != *replay.row.ReleasedAt {
		t.Fatal("hold replay changed released history")
	}
	if len(r.attachments(ctx)) != 0 || r.state(ctx).Status != "open" {
		t.Fatal("released replay changed issue")
	}
}
