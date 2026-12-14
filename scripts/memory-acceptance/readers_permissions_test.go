//go:build memory_acceptance

package acceptance

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json/v2"
	"fmt"
	"os"
	"reflect"
	"time"
)

const readerForeign = "cobaltwarbler"

// Compare the whole visible response, including annotations and navigation
// suggestions. Strip only opaque continuations and advancing scan timestamps.
func (r *rig) readerVisible(ctx context.Context, p result, companion receipt) []any {
	r.t.Helper()
	var snapshot []any
	collect := func(method, route string, body any) map[string]any {
		status, raw := r.readerHTTP(ctx, method, route, body)
		var obj map[string]any
		if status != 200 || json.Unmarshal(raw, &obj) != nil || bytes.Contains(raw, []byte(readerForeign)) {
			r.t.Fatalf("unexpected scoped response (HTTP %d)", status)
		}
		delete(obj, "complete_as_of")
		snapshot = append(snapshot, obj)
		return obj
	}
	first := collect("GET", readerSourcesPath(r.collection, "", "", 1), nil)
	cursor, _ := first["next"].(string)
	delete(first, "next")
	if cursor == "" {
		r.t.Fatal("missing source continuation")
	}
	second := collect("GET", readerSourcesPath(r.collection, "", cursor, 1), nil)
	if first["total"] != float64(2) || second["total"] != float64(2) || second["next"] != nil {
		r.t.Fatal("incorrect scoped total or pagination")
	}
	for i, obj := range []map[string]any{first, second} {
		data, err := json.Marshal(obj)
		check(r.t, err)
		var page readerList
		check(r.t, json.Unmarshal(data, &page))
		if len(page.Items) != 1 || !page.contains([]receipt{companion, p.B}[i], true) {
			r.t.Fatal("source cursor skipped or duplicated a visible row")
		}
	}
	collect("GET", readerSourcesPath(r.collection, "restore", "", 10), nil)
	collect("POST", readerBase+"history", readerArgs{"collection_id": r.collection, "path": note, "limit": 10})
	links := collect("POST", readerBase+"links", readerArgs{"collection_id": r.collection, "lineage_id": p.B.LineageID, "direction": "to", "limit": 10})
	if links["occurrences"] != float64(1) || links["referring_notes"] != float64(1) {
		r.t.Fatal("scoped backlink count includes unrelated notes")
	}
	collect("POST", readerBase+"read", readerExact(p.A))
	status, data := r.readerHTTP(ctx, "GET", "/api/v1/versions/"+p.A.ContentVersionID+"/content", nil)
	if status != 200 || string(data) != contentA || !bytes.Equal(data, r.download(ctx, p)) {
		r.t.Fatal("scoped export did not return held original")
	}
	return append(snapshot, data)
}

func (r *rig) readerAudience(ctx context.Context, p result, companion receipt) {
	r.t.Helper()
	before := r.readerVisible(ctx, p, companion)
	other := newRig(ctx, r.t)
	other.readerEnroll(ctx, "enroll")
	defer other.stop(ctx)
	if r.vaultID == other.vaultID || r.collection == other.collection {
		r.t.Fatal("fixture vaults not independent")
	}
	const hiddenBody = readerForeign + " restore\n"
	foreign := other.checkpointPath(ctx, note, hiddenBody)
	hiddenLink := other.checkpointPath(ctx, "companion.md", readerForeign+" [runbook](runbooks/restore.md)\n")
	other.readerReady(ctx, foreign, hiddenLink)
	other.readerSearch(ctx, readerForeign, hiddenLink, foreign)
	other.readerSearch(ctx, "ivorythrush")
	r.readerSearch(ctx, readerForeign)
	if !reflect.DeepEqual(before, r.readerVisible(ctx, p, companion)) {
		r.t.Fatal("adding forbidden rows changed the authorized reader view")
	}
	for _, pair := range []struct {
		dst, src *rig
		item     receipt
		body     string
	}{
		{r, other, foreign, hiddenBody}, {other, r, p.A, contentA},
	} {
		dst, src, item := pair.dst, pair.src, pair.item
		page, ok := src.readerListPage(ctx, "", "", 1)
		if !ok || page.Next == "" {
			r.t.Fatal("missing foreign cursor")
		}
		status, data := dst.readerHTTP(ctx, "GET", readerSourcesPath(dst.collection, "", page.Next, 1), nil)
		if status != 422 || !readerProblem(data, "validation") {
			r.t.Fatal("cross-vault cursor accepted")
		}
		status, data = dst.readerHTTP(ctx, "GET", readerSourcesPath(src.collection, "", "", 1), nil)
		if status != 404 || !readerProblem(data, "memory_unavailable") {
			r.t.Fatal("forged collection disclosed rows")
		}
		dst.readerDenied(ctx, "read", readerExact(item), 404, "memory_unavailable")
		dst.readerDenied(ctx, "history", readerArgs{"collection_id": src.collection, "path": item.Path, "limit": 10}, 404, "memory_unavailable")
		dst.readerDenied(ctx, "links", readerArgs{"collection_id": dst.collection, "lineage_id": item.LineageID, "direction": "from", "limit": 1}, 404, "memory_unavailable")
		forged := item
		forged.CollectionID = dst.collection
		dst.readerGap(ctx, forged)
		status, data = dst.readerHTTP(ctx, "GET", "/api/v1/versions/"+item.ContentVersionID+"/content", nil)
		if status != 404 || bytes.Contains(data, []byte(pair.body)) || bytes.Contains(data, []byte(item.SHA256)) {
			r.t.Fatal("foreign archive export disclosed evidence")
		}
		base, _ := dst.readerEndpoint(ctx)
		_, wrongKey := src.readerEndpoint(ctx)
		status, data = dst.readerRequest(ctx, base, wrongKey, "POST", readerBase+"read", readerExact(item))
		if status != 401 || !readerNoEvidence(data) {
			r.t.Fatal("foreign vault credential accepted")
		}
	}
	var h readerHistoryPage
	r.readerPost(ctx, "history", readerArgs{"collection_id": r.collection, "path": note, "limit": 1}, &h)
	if h.Next == "" {
		r.t.Fatal("missing history continuation")
	}
	other.readerDenied(ctx, "history", readerArgs{"collection_id": other.collection, "path": note, "cursor": h.Next, "limit": 1}, 422, "memory_invalid")
	for _, bad := range []string{"../writer/outside.md", "/outside.md", "..\\outside.md"} {
		q := readerArgs{"collection_id": r.collection, "path": bad, "offset": 0, "max_bytes": 65536}
		r.readerDenied(ctx, "read", q, 422, "memory_invalid")
	}
	// Replacing a regular file with a symlink must not expose either the
	// last archived text or the target, even before the next inventory.
	name := other.path("source/" + foreign.Path)
	target := other.path("writer/outside.md")
	check(r.t, os.WriteFile(target, []byte("outsidecanary"), 0600))
	check(r.t, os.Symlink(target, target+".link"))
	check(r.t, os.Rename(target+".link", name))
	status, data := other.readerHTTP(ctx, "POST", readerBase+"read", readerCurrent(foreign))
	if !(status == 404 && readerProblem(data, "memory_unavailable") || status == 503 && readerProblem(data, "memory_pending")) ||
		bytes.Contains(data, []byte("outsidecanary")) || bytes.Contains(data, []byte(base64.StdEncoding.EncodeToString([]byte(hiddenBody)))) {
		r.t.Fatal("symlink replacement returned private bytes")
	}
	other.readerFailure(ctx, note, "outsidecanary", "inaccessible")
}

// Rotate only the synthetic tracker's static credential. Exercise the exact
// attachment route before and after rotation while Docbank stays authorized.
func (r *rig) readerKataRevocation(ctx context.Context, p result) {
	r.t.Helper()
	tokenFile := r.path("kata/reader-token")
	rotate := func(token string) {
		r.stopChild(ctx, &r.tracker)
		check(r.t, os.WriteFile(tokenFile, []byte(token+"\n"), 0600))
		cfg := kataConfig + fmt.Sprintf("\n[auth]\ntoken_file = %q\n", tokenFile)
		check(r.t, os.WriteFile(r.path("kata/config.toml"), []byte(cfg), 0600))
		check(r.t, r.launchKata(ctx))
	}
	old := rand.Text()
	rotate(old)
	r.download(ctx, p)
	rotate(rand.Text())
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	dest := r.path("recovery/denied.md")
	cmd := r.command(ctx, "kata", "--workspace", r.path("workspace"), "docbank", "attachments", "get", r.issue, p.Attachment, "-o", dest)
	cmd.Env = append(cmd.Env, "KATA_AUTH_TOKEN="+old)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	data, err := cmd.Output()
	msg := bytes.ToLower(append(stderr.Bytes(), data...))
	if err == nil || ctx.Err() != nil || bytes.Contains(data, []byte(contentA)) ||
		!(bytes.Contains(msg, []byte("auth_invalid")) || bytes.Contains(msg, []byte("token mismatch")) || bytes.Contains(msg, []byte("403"))) {
		r.t.Fatal("revoked tracker credential did not give an authorization failure")
	}
	if _, err := os.Lstat(dest); !os.IsNotExist(err) {
		r.t.Fatal("denied attachment published an export")
	}
	r.download(ctx, p)
	r.readerOriginal(ctx, p.A, contentA)
}
