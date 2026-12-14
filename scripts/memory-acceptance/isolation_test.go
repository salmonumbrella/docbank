//go:build memory_acceptance

package acceptance

import (
	"context"
	"crypto/sha256"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestProofIsolation(t *testing.T) {
	t.Setenv("KATA_SERVER", "https://invalid.invalid")
	t.Setenv("DOCBANK_HOME", "forbidden")
	t.Setenv("KATA_DSN", "forbidden")
	t.Setenv("KATA_DOCBANK_URL", "forbidden")
	ctx := t.Context()
	r := start(ctx, t)
	if !filepath.IsAbs(r.root) || r.vaultID == "" || r.issue == "" {
		t.Fatal("missing isolated identities")
	}
	for _, name := range []string{"docbank", "kata"} {
		f, err := os.Open(r.tool(name))
		check(t, err)
		h := sha256.New()
		_, err = io.Copy(h, f)
		check(t, f.Close())
		check(t, err)
		t.Logf("%s SHA-256 %x", name, h.Sum(nil))
		cmd := r.command(ctx, name)
		if len(cmd.Env) == 0 {
			t.Fatal("missing private environment")
		}
		for _, s := range cmd.Env {
			if strings.Contains(s, "forbidden") || strings.Contains(s, "invalid.invalid") ||
				strings.HasPrefix(s, "KATA_SERVER=") || strings.HasPrefix(s, "KATA_DSN=") || strings.HasPrefix(s, "KATA_DOCBANK_URL=") {
				t.Fatal("inherited credentials or settings")
			}
		}
	}
	if _, err := os.Stat(filepath.Join(r.root, "kata", "kata.db")); err != nil {
		t.Fatal("missing private database")
	}
	r.stop(ctx)
	check(t, r.launch(ctx))
	if r.state(ctx).Status != "open" || r.closes(ctx, result{}) != 0 || len(r.attachments(ctx)) != 0 {
		t.Fatal("unexpected state after private restart")
	}
	r.stop(ctx)
	if _, err := r.doc(ctx, "vault", "info", "--json"); err == nil || !strings.Contains(err.Error(), "private Docbank daemon unavailable") {
		t.Fatal("unguarded data command after shutdown")
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if err := r.launch(cancelled); err == nil {
		t.Fatal("started services after cancellation")
	}
}
