//go:build memory_acceptance

package acceptance

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json/v2"
	"errors"
	"flag"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

var upstreamBin = flag.String("upstream-bin", "", "absolute path to the approved upstream Docbank executable")

func TestFullCompatibility(t *testing.T) {
	ctx := t.Context()
	if *upstreamBin == "" {
		t.Fatal("supply -upstream-bin for the compatibility gate")
	}
	upstream := newRigWithBinary(ctx, t, *upstreamBin)
	fork := start(ctx, t)
	p, err := fork.handoff(ctx, "")
	check(t, err)
	snapshot := fork.compatibilityBackup(ctx, upstream, p)
	fork.stop(ctx)

	// Restore must reach the importer on a healthy upstream daemon, independent
	// of whether the same binary can start on the fork's catalog.
	upstream.checkRestoreRefusal(ctx, snapshot)
	upstream.checkOpenRefusal(ctx, fork.home, p)
}

func (r *rig) compatibilityBackup(ctx context.Context, upstream *rig, p result) string {
	repo := r.path("backup")
	_, err := r.doc(ctx, "backup", "init", "--repo", repo)
	check(r.t, err)
	var snapshot struct {
		ID string `json:"id"`
	}
	check(r.t, readJSON(ctx, r.doc, &snapshot, "backup", "create", "--repo", repo))
	if !filepath.IsLocal(snapshot.ID) || filepath.Base(snapshot.ID) != snapshot.ID {
		r.t.Fatal("invalid snapshot")
	}

	// Prove that this exact copy restores the held fork version before asking
	// upstream to reject it. Neither daemon claims the copied repository.
	copied := upstream.path("backup")
	check(r.t, os.CopyFS(copied, os.DirFS(repo)))
	_, err = r.doc(ctx, "backup", "verify", snapshot.ID, "--repo", copied)
	check(r.t, err)
	control := r.path("control")
	_, err = r.doc(ctx, "backup", "restore", snapshot.ID, "--repo", copied, "--target", control)
	check(r.t, err)
	inspectCatalog(ctx, r.t, control, &p)
	return snapshot.ID
}

func (r *rig) checkRestoreRefusal(ctx context.Context, snapshot string) {
	check(r.t, r.launchDoc(ctx))
	target := r.path("restore")
	if !r.ownsDoc(ctx) {
		r.t.Fatal("upstream restore daemon unavailable")
	}
	stderr := r.refusal(ctx, "backup", "restore", snapshot, "--repo", r.path("backup"), "--target", target, "--json")
	r.stop(ctx)
	var reply struct {
		Error struct {
			Message string `json:"message"`
			Exit    int    `json:"exit"`
		} `json:"error"`
	}
	if json.Unmarshal(stderr, &reply) == nil && reply.Error.Exit == 1 &&
		strings.Contains(reply.Error.Message, `unknown record type "memory_collection"`) {
		r.t.Log("upstream refused the memory_collection record")
	} else if stderr != nil {
		r.t.Error("upstream did not reject the Memory metadata schema")
	}
	// Target coordination can leave a lock, even when import failed.
	entries, err := os.ReadDir(target)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		r.t.Error("cannot inspect restore target")
		return
	}
	for _, entry := range entries {
		if entry.Name() != "vault.lock" || !entry.Type().IsRegular() {
			r.t.Error("upstream published restore payload")
			return
		}
	}
	r.t.Log("no restore payload published")
}

func (r *rig) checkOpenRefusal(ctx context.Context, home string, p result) {
	upstream := inspectCatalog(ctx, r.t, r.home, nil)
	r.home = r.path("fork-copy")
	check(r.t, os.CopyFS(r.home, os.DirFS(home)))
	// A fork-only watch setting could mask the actual schema check.
	check(r.t, os.WriteFile(filepath.Join(r.home, "config.toml"), nil, 0600))
	before := inspectCatalog(ctx, r.t, r.home, &p)
	r.t.Logf("fork schema %d, upstream schema %d", before.schema, upstream.schema)
	stderr := r.refusal(ctx, "daemon", "run")
	want := fmt.Sprintf("opening database: schema version %d is newer than binary schema %d;", before.schema, upstream.schema)
	if before.schema > upstream.schema && bytes.Contains(stderr, []byte(want)) {
		r.t.Log("upstream refused the newer fork catalog schema")
	} else if stderr != nil {
		r.t.Error("upstream did not refuse the newer fork catalog schema")
	}
	if after := inspectCatalog(ctx, r.t, r.home, &p); after != before {
		r.t.Fatal("upstream changed the fork catalog")
	}
	r.t.Log("fork database contents unchanged")
}

// Never echo raw diagnostics, which can include paths and credentials.
// A timeout, signal or unrelated CLI error cannot establish refusal.
func (r *rig) refusal(ctx context.Context, args ...string) []byte {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	cmd := r.command(ctx, "docbank", args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	check(r.t, cmd.Start())
	done := make(chan struct{})
	var err error
	go func() {
		err = cmd.Wait()
		close(done)
	}()
	opened := false
	if args[0] == "daemon" {
		// A compatible daemon stays in the foreground. Detect its actual
		// readiness and reap it before comparing the stopped catalog.
		r.docbank = cmd
		probeErr := await(ctx, func(ctx context.Context) bool {
			select {
			case <-done:
				return true
			default:
			}
			opened = r.ownsDoc(ctx)
			return opened
		})
		r.docbank = nil
		if probeErr != nil {
			cancel()
		} else if opened {
			_ = interruptChild(cmd)
		}
	}
	<-done
	exit, ok := errors.AsType[*exec.ExitError](err)
	switch {
	case opened:
		r.t.Error("upstream unexpectedly opened the fork catalog")
	case err == nil:
		r.t.Errorf("upstream unexpectedly accepted %s %s", args[0], args[1])
	case ctx.Err() != nil:
		r.t.Errorf("upstream %s %s did not exit before deadline", args[0], args[1])
	case !ok || exit.ExitCode() != 1 || stdout.Len() != 0 || stderr.Len() == 0:
		r.t.Errorf("unexpected upstream %s %s failure", args[0], args[1])
	default:
		return stderr.Bytes()
	}
	return nil
}

type catalogImage struct {
	schema int
	digest [sha256.Size]byte
}

// Inspect only stopped, synthetic catalogs. SQLite serialization includes
// committed WAL pages and ignores ephemeral shared memory and empty journals.
func inspectCatalog(ctx context.Context, t *testing.T, home string, p *result) catalogImage {
	t.Helper()
	path := filepath.ToSlash(filepath.Join(home, "docbank.db"))
	uri := url.URL{Scheme: "file", Path: path, RawQuery: "mode=ro"}
	db, err := sql.Open("sqlite", uri.String())
	check(t, err)
	defer db.Close()
	conn, err := db.Conn(ctx)
	check(t, err)
	defer conn.Close()

	var image catalogImage
	var id string
	check(t, conn.QueryRowContext(ctx, "SELECT schema_version, vault_uid FROM vault_metadata WHERE singleton = 1").Scan(&image.schema, &id))
	if image.schema < 1 || id == "" {
		t.Fatal("missing catalog identity")
	}
	if p != nil {
		var held bool
		check(t, conn.QueryRowContext(ctx, `SELECT EXISTS (
			SELECT 1 FROM memory_version_holds WHERE hold_id = ? AND active_version_id = ? AND vault_id = ?
		)`, p.Hold, p.A.ContentVersionID, id).Scan(&held))
		if id != p.A.VaultID || !held {
			t.Fatal("missing held fork version")
		}
	}
	check(t, conn.Raw(func(driver any) error {
		serializer, ok := driver.(interface{ Serialize() ([]byte, error) })
		if !ok {
			return errors.New("SQLite driver lacks serialization")
		}
		data, err := serializer.Serialize()
		if err != nil || len(data) == 0 {
			return errors.New("cannot serialize catalog")
		}
		image.digest = sha256.Sum256(data)
		return nil
	}))
	return image
}
