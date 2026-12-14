//go:build memory_acceptance

package acceptance

import (
	"context"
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
	for _, s := range r.env() {
		if strings.Contains(s, "forbidden") || strings.Contains(s, "invalid.invalid") {
			t.Fatal("inherited credentials or settings")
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
