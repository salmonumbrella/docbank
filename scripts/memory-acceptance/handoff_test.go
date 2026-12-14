//go:build memory_acceptance

package acceptance

import (
	"context"
	"crypto/sha256"
	"encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"uuid"
)

func TestProofHandoff(t *testing.T) {
	for _, fault := range []string{"", "wrong-vault", "wrong-node", "wrong-version", "missing-hash", "wrong-size", "wrong-digest", "open-pr"} {
		name := fault
		switch fault {
		case "":
			name = "exact-version"
		case "open-pr":
			name = "local-policy-" + fault
		case "wrong-version", "wrong-size", "wrong-digest", "missing-hash":
			name = "decoded-response-" + fault
		}
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			r := start(ctx, t)
			p, err := r.handoff(ctx, fault)
			if fault == "" {
				check(t, err)
				if p.Links != 1 || p.Closes != 1 || p.A.ContentVersionID == p.B.ContentVersionID || p.ClosedVersion != p.A.ContentVersionID || string(p.Downloaded) != contentA {
					t.Fatal("historical bytes lost")
				}
				return
			}
			if !errors.Is(err, errRejected) || r.state(ctx).Status != "open" || p.Closes != 0 || (fault == "wrong-vault" || fault == "wrong-node") && p.Links != 0 {
				t.Fatalf("unsafe handoff %s: %v", fault, err)
			}
			check(t, r.active(ctx, p))
		})
	}
}

func TestReceiptValidation(t *testing.T) {
	raw := []byte(`{"collection_id":"22222222-2222-4222-8222-222222222222","vault_id":"33333333-3333-4333-8333-333333333333","lineage_id":"44444444-4444-4444-8444-444444444444","node_id":1,"path":"runbooks/restore.md","content_version_id":"55555555-5555-4555-8555-555555555555","sha256":"abc","size":5,"observed_at":"2026-12-14T12:10:09.123456789Z"}`)
	var valid receipt
	check(t, json.Unmarshal(raw, &valid))
	valid.SHA256 = digest(contentA)
	if !valid.matches(valid.VaultID, valid.CollectionID, contentA) || valid.ObservedAt != "2026-12-14T12:10:09.123456789Z" {
		t.Fatal("invalid fixture")
	}
	for _, key := range []string{"vault_id", "collection_id", "lineage_id", "node_id", "content_version_id", "observed_at", "sha256", "size", "path"} {
		var fields map[string]any
		check(t, json.Unmarshal(raw, &fields))
		fields["sha256"] = valid.SHA256
		delete(fields, key)
		data, err := json.Marshal(fields)
		check(t, err)
		var got receipt
		check(t, json.Unmarshal(data, &got))
		if got.matches(valid.VaultID, valid.CollectionID, contentA) {
			t.Fatal("accepted missing " + key)
		}
	}
}

const (
	note         = "runbooks/restore.md"
	contentA     = "# A\r\n"
	contentB     = "# B\r\n"
	reason       = "restore proof"
	closeMessage = "Verified the retained restore runbook against its original bytes."
)

var errRejected = errors.New("refused unsafe handoff")

type receipt struct {
	VaultID          string `json:"vault_id"`
	CollectionID     string `json:"collection_id"`
	LineageID        string `json:"lineage_id"`
	Path             string `json:"path"`
	NodeID           int64  `json:"node_id"`
	ContentVersionID string `json:"content_version_id"`
	SHA256           string `json:"sha256"`
	Size             int64  `json:"size"`
	ObservedAt       string `json:"observed_at"`
}

func digest(data string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(data))) }
func validID(id string) bool {
	u, err := uuid.Parse(id)
	return err == nil && u.String() == id && id[14] == '4'
}
func (a receipt) matches(vault, collection, data string) bool {
	return a.matchesPath(vault, collection, note, data)
}
func (a receipt) matchesPath(vault, collection, path, data string) bool {
	_, err := time.Parse(time.RFC3339Nano, a.ObservedAt)
	return err == nil && strings.HasSuffix(a.ObservedAt, "Z") && a.Path == path && a.NodeID > 0 &&
		validID(a.VaultID) && a.VaultID == vault && validID(a.CollectionID) && a.CollectionID == collection &&
		validID(a.LineageID) && validID(a.ContentVersionID) && a.SHA256 == digest(data) && a.Size == int64(len(data))
}
func (a receipt) node() string { return strconv.FormatInt(a.NodeID, 10) }

type hold struct {
	ID          string  `json:"hold_id"`
	Key         string  `json:"idempotency_key"`
	Owner       string  `json:"owner"`
	Reason      string  `json:"reason"`
	Observation receipt `json:"observation"`
	ReleasedAt  *string `json:"released_at"`
}
type attachment struct {
	Version string `json:"docbank_version"`
	Hash    string `json:"sha256"`
	Size    int64  `json:"size"`
	Origin  string `json:"origin"`
}
type link struct {
	ID   string     `json:"attachment_id"`
	File attachment `json:"attachment"`
}

type result struct {
	Issue                                  string
	A, B                                   receipt
	Hold, Owner, Key, Attachment, CloseKey string
	Revision, AuthorizedRevision           int64
	// Always reconstruct these from the two daemons.
	Links, Closes           int    `json:"-"`
	ClosedVersion, CloseUID string `json:"-"`
	Downloaded              []byte `json:"-"`
}

func (r *rig) enroll(ctx context.Context) {
	r.enrollWithInterval(ctx, "15m")
}

func (r *rig) enrollWithInterval(ctx context.Context, interval string) {
	r.stop(ctx)
	for _, name := range []string{".hidden.md", "edit.tmp.md", "not.txt", "private/draft.md"} {
		file := r.path("source/" + name)
		check(r.t, os.MkdirAll(filepath.Dir(file), 0700))
		check(r.t, os.WriteFile(file, []byte("excluded"), 0600))
	}
	check(r.t, os.Symlink(r.path("source/private/draft.md"), r.path("source/link.md")))
	config := func(mode string) {
		raw := fmt.Sprintf(`[[watch]]
name = "notes"
source = %q
destination = "/kata/notes"
memory = %q
exclude = ["private"]
capture_on_change = true
minimum_age = "5s"
scan_interval = %q
`, r.path("source"), mode, interval)
		check(r.t, os.WriteFile(r.path("docbank/config.toml"), []byte(raw), 0600))
	}
	config("preview")
	check(r.t, r.launchDoc(ctx))
	var preview struct {
		Included   []string `json:"included"`
		Excluded   []string `json:"excluded"`
		Activation string   `json:"activation"`
	}
	check(r.t, readJSON(ctx, r.doc, &preview, "watch", "preview", "notes"))
	if len(preview.Included) != 0 || preview.Activation == "" {
		r.t.Fatal("unsafe watch preview")
	}
	for _, name := range []string{".hidden.md", "edit.tmp.md", "not.txt", "private", "link.md"} {
		if !slices.ContainsFunc(preview.Excluded, func(s string) bool { return strings.TrimSuffix(s, "/") == name }) {
			r.t.Fatalf("preview did not exclude %s", name)
		}
	}
	var info struct {
		Versions *int `json:"content_versions"`
	}
	check(r.t, readJSON(ctx, r.doc, &info, "vault", "info"))
	if info.Versions == nil || *info.Versions != 0 {
		r.t.Fatal("preview imported content")
	}
	r.stop(ctx)
	config(preview.Activation)
	check(r.t, r.launchDoc(ctx))
	if r.issue != "" {
		check(r.t, r.launchKata(ctx))
	}
	var watches struct {
		Items []struct {
			Name        string `json:"name"`
			Collection  string `json:"collection_id"`
			Destination string `json:"destination"`
		} `json:"items"`
	}
	check(r.t, readJSON(ctx, r.doc, &watches, "watch", "list"))
	if len(watches.Items) != 1 || watches.Items[0].Name != "notes" || watches.Items[0].Destination != "/kata/notes" || !validID(watches.Items[0].Collection) {
		r.t.Fatal("wrong active watch")
	}
	r.collection = watches.Items[0].Collection
}

func (r *rig) checkpoint(ctx context.Context, data string) receipt {
	writer := r.path("writer/" + note)
	check(r.t, os.WriteFile(writer, []byte(data), 0600))
	raw, err := os.ReadFile(writer)
	check(r.t, err)
	check(r.t, os.WriteFile(r.path("source/"+note), raw, 0600))
	return r.wait(ctx, string(raw))
}

func (r *rig) wait(ctx context.Context, data string) receipt {
	a, raw := r.waitPath(ctx, note, data)
	check(r.t, r.verifyVersion(ctx, a))
	check(r.t, os.WriteFile(r.path(a.ContentVersionID+".json"), raw, 0600))
	return a
}

func (r *rig) waitPath(ctx context.Context, path, data string) (receipt, []byte) {
	raw, err := r.doc(ctx, "watch", "wait", "notes", path, "--sha256", digest(data), "--timeout", "30s", "--json")
	check(r.t, err)
	var a receipt
	var ack struct {
		Outcome  string `json:"outcome"`
		Expected string `json:"expected_sha256"`
		Current  *bool  `json:"is_current"`
		Indexing struct {
			Lexical string `json:"lexical"`
		} `json:"indexing"`
	}
	check(r.t, json.Unmarshal(raw, &a))
	check(r.t, json.Unmarshal(raw, &ack))
	if ack.Outcome != "accepted" || ack.Expected != digest(data) || ack.Current == nil || !*ack.Current || ack.Indexing.Lexical == "" || !a.matchesPath(r.vaultID, r.collection, path, data) {
		r.t.Fatal("invalid checkpoint receipt")
	}
	return a, raw
}

func (r *rig) verifyVersion(ctx context.Context, a receipt) error {
	var info struct {
		ID   string `json:"vault_id"`
		Path string `json:"vault_path"`
	}
	if err := readJSON(ctx, r.doc, &info, "vault", "info"); err != nil {
		return err
	}
	if info.ID != a.VaultID || info.Path != r.home || a.CollectionID != r.collection || !r.ownsDoc(ctx) || !r.ownsKata(ctx) {
		return errRejected
	}
	var meta struct {
		ID   string `json:"id"`
		Node int64  `json:"node_id"`
		Hash string `json:"blob_hash"`
		Size int64  `json:"size"`
	}
	if err := readJSON(ctx, r.doc, &meta, "document", "versions", "show", a.ContentVersionID); err != nil {
		return err
	}
	if meta.ID != a.ContentVersionID || meta.Node != a.NodeID || meta.Hash != a.SHA256 || meta.Size != a.Size {
		return errRejected
	}
	var node struct {
		Path    string `json:"path"`
		ID      int64  `json:"id"`
		Trashed string `json:"trashed_at"`
	}
	if err := readJSON(ctx, r.doc, &node, "document", "stat", "id:"+a.node()); err != nil {
		return err
	}
	if node.ID != a.NodeID || node.Trashed != "" || !strings.HasPrefix(node.Path, "/kata/notes/") {
		return errRejected
	}
	return nil
}

type releasedReplay struct {
	row   hold
	cause error
}

func (e *releasedReplay) Error() string { return "replayed hold has already been released" }
func (e *releasedReplay) Unwrap() error { return e.cause }

func (r *rig) createHold(ctx context.Context, a receipt, key, why string) (hold, error) {
	var h hold
	raw, err := r.doc(ctx, "memory", "holds", "create", "--receipt", r.path(a.ContentVersionID+".json"), "--key", key, "--reason", why, "--json")
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) && exit.ExitCode() == 4 && json.Unmarshal(raw, &h) == nil && h.ReleasedAt != nil && *h.ReleasedAt != "" && h.Observation == a && h.Key == key && h.Reason == why {
			return hold{}, &releasedReplay{row: h, cause: err}
		}
		return hold{}, err
	}
	if err := json.Unmarshal(raw, &h); err != nil {
		return hold{}, err
	}
	return h, nil
}

func (r *rig) active(ctx context.Context, p result) error {
	var page struct {
		Items []hold `json:"items"`
		Next  string `json:"next_after"`
	}
	if err := readJSON(ctx, r.doc, &page, "memory", "holds", "list", "--collection", r.collection); err != nil {
		return err
	}
	// This fixture has at most two holds, only one active at each handoff.
	live := slices.DeleteFunc(page.Items, func(h hold) bool { return h.ReleasedAt != nil })
	if (r.lostHoldID != "" && len(page.Items) != 1) || len(live) != 1 || page.Next != "" || live[0] != (hold{ID: p.Hold, Key: p.Key, Owner: p.Owner, Reason: reason, Observation: p.A}) {
		return errRejected
	}
	return nil
}

func (r *rig) attachments(ctx context.Context) map[string]attachment {
	var page struct {
		Items map[string]attachment `json:"attachments"`
	}
	check(r.t, readJSON(ctx, r.kata, &page, "docbank", "attachments", "ls", r.issue))
	return page.Items
}

func (r *rig) download(ctx context.Context, p result) []byte {
	dir, err := os.MkdirTemp(r.root, "download-")
	check(r.t, err)
	dest := filepath.Join(dir, "evidence.md")
	_, err = r.kata(ctx, "docbank", "attachments", "get", r.issue, p.Attachment, "-o", dest)
	check(r.t, err)
	data, err := os.ReadFile(dest)
	check(r.t, err)
	if !p.A.matches(r.vaultID, r.collection, string(data)) || string(data) != contentA {
		r.t.Fatal("Kata returned different bytes")
	}
	return data
}

func (r *rig) linkVersion(ctx context.Context, a receipt) (link, error) {
	var l link
	err := readJSON(ctx, r.kata, &l, "docbank", "attachments", "link", r.issue, a.node(), "--version", a.ContentVersionID, "--reuse-existing")
	return l, err
}

func (r *rig) handoff(ctx context.Context, fault string) (result, error) {
	return r.handoffWithInterval(ctx, fault, "15m")
}

func (r *rig) handoffWithInterval(ctx context.Context, fault, interval string) (result, error) {
	r.enrollWithInterval(ctx, interval)
	a := r.checkpoint(ctx, contentA)
	p := result{A: a, Issue: r.issue, Key: "kata:" + r.issue + ":" + a.ContentVersionID}
	r.save(ctx, p)
	return r.advance(ctx, p, fault)
}

func (r *rig) advance(ctx context.Context, p result, fault string) (out result, err error) {
	defer func() { out.Links = len(r.attachments(ctx)); out.Closes = r.closes(ctx, out) }()
	if p.Issue != r.issue || !p.A.matches(r.vaultID, r.collection, contentA) {
		return p, errRejected
	}
	if p.Hold == "" {
		h, err := r.createHold(ctx, p.A, p.Key, reason)
		if err != nil {
			return p, err
		}
		if fault == "lost-hold" {
			r.lostHoldID = h.ID
			return p, errInterrupted
		}
		if !validID(h.ID) || h.Owner == "" || h.Observation != p.A || h.Key != p.Key || h.Reason != reason || h.ReleasedAt != nil {
			return p, errRejected
		}
		p.Hold, p.Owner = h.ID, h.Owner
		r.save(ctx, p)
	}
	if err := r.active(ctx, p); err != nil {
		return p, err
	}
	if p.B.ContentVersionID == "" {
		p.B = r.checkpoint(ctx, contentB)
		if p.B.NodeID != p.A.NodeID || p.B.ContentVersionID == p.A.ContentVersionID {
			r.t.Fatal("B did not advance A")
		}
		r.save(ctx, p)
	}
	if fault == "wrong-vault" {
		other := start(ctx, r.t)
		other.enroll(ctx)
		twin := other.checkpoint(ctx, contentA)
		if twin.NodeID != p.A.NodeID || twin.VaultID == p.A.VaultID {
			r.t.Fatal("invalid vault collision fixture")
		}
		// Present A unchanged to both other products. Equal node numbers,
		// names and bytes are insufficient authority in a different vault.
		original, err := os.ReadFile(r.path(p.A.ContentVersionID + ".json"))
		check(r.t, err)
		check(r.t, os.WriteFile(other.path(p.A.ContentVersionID+".json"), original, 0600))
		if _, err := other.createHold(ctx, p.A, p.Key, reason); err == nil || !strings.Contains(err.Error(), vaultMessage) {
			r.t.Fatalf("wrong-vault hold: %v", err)
		}
		if _, err := other.linkVersion(ctx, p.A); err == nil || !strings.Contains(err.Error(), "docbank_not_found") {
			r.t.Fatalf("wrong-vault link: %v", err)
		}
		var page struct {
			Items []hold `json:"items"`
		}
		check(r.t, readJSON(ctx, other.doc, &page, "memory", "holds", "list", "--collection", other.collection))
		if len(page.Items) != 0 || len(other.attachments(ctx)) != 0 || other.state(ctx).Status != "open" || other.closes(ctx, result{}) != 0 {
			r.t.Fatal("foreign receipt changed the second fixture")
		}
		// Prove the same Kata process can resolve its own vault's UUID.
		local, err := other.linkVersion(ctx, twin)
		check(r.t, err)
		if local.ID == "" || local.File.Version != twin.ContentVersionID {
			r.t.Fatal("second Kata resolved the wrong vault")
		}
		other.download(ctx, result{A: twin, Attachment: local.ID})
		return p, errRejected
	}
	if fault == "wrong-node" {
		// A real second file distinguishes a node/version mismatch from 404.
		check(r.t, os.WriteFile(r.path("source/second.md"), []byte(contentB), 0600))
		second, _ := r.waitPath(ctx, "second.md", contentB)
		wrong := p.A
		wrong.NodeID = second.NodeID
		if _, err := r.linkVersion(ctx, wrong); err == nil || !strings.Contains(err.Error(), "attachment_version_mismatch") {
			r.t.Fatalf("wrong-node link: %v", err)
		}
		return p, errRejected
	}
	if err := r.verifyVersion(ctx, p.A); err != nil {
		return p, err
	}
	raw, err := r.doc(ctx, "document", "versions", "cat", p.A.ContentVersionID)
	if err != nil || string(raw) != contentA {
		r.t.Fatal("archive lost original A")
	}
	before := r.state(ctx)
	if p.Attachment == "" {
		l, err := r.linkVersion(ctx, p.A)
		if err != nil {
			return p, err
		}
		if fault == "lost-link" {
			r.lostLinkID = l.ID
			return p, errInterrupted
		}
		switch fault {
		case "wrong-version":
			l.File.Version = p.B.ContentVersionID
		case "wrong-size":
			l.File.Size++
		case "wrong-digest":
			l.File.Hash = p.B.SHA256
		case "missing-hash":
			l.File.Hash = ""
		}
		if l.ID == "" || l.File != (attachment{Version: p.A.ContentVersionID, Hash: p.A.SHA256, Size: p.A.Size}) || r.attachments(ctx)[l.ID] != l.File {
			return p, errRejected
		}
		p.Attachment = l.ID
		r.save(ctx, p)
	}
	if r.attachments(ctx)[p.Attachment] != (attachment{Version: p.A.ContentVersionID, Hash: p.A.SHA256, Size: p.A.Size}) {
		return p, errRejected
	}
	p.Downloaded = r.download(ctx, p)
	if err := r.active(ctx, p); err != nil {
		return p, err
	}
	current := r.state(ctx)
	if current.Status != "open" || fault == "open-pr" || (p.AuthorizedRevision != 0 && current.Revision != p.AuthorizedRevision) {
		return p, errRejected
	}
	p.Revision = current.Revision
	if fault == "stale-revision" {
		if before.Revision >= current.Revision {
			r.t.Fatal("link didn't advance revision")
		}
		p.Revision = before.Revision
	}
	p.CloseKey = fmt.Sprintf("close:%s:%d", r.issue, p.Revision)
	r.save(ctx, p)
	return r.close(ctx, p, fault)
}
