//go:build !darwin || arm64

package api

import (
	"context"
	"encoding/json/v2"
	"strings"
	"testing"
	"time"

	"hegel.dev/go/hegel"

	"go.kenn.io/docbank/internal/store"
)

// A denied ancestor stops the lookup before that probe. A nearer authorized
// skill settles ownership without revealing the existence of a parent.
func TestMemoryOKFAncestorBound(t *testing.T) {
	t.Parallel()
	collection := store.MemoryCollection{CollectionID: "c", VaultID: "v"}
	scope := store.MemoryScope{MemoryCollection: collection}
	hegel.Test(t, func(ht *hegel.T) {
		depth := hegel.Draw(ht, hegel.Integers(0, 50))
		denied := hegel.Draw(ht, hegel.Integers(-1, depth))
		skill := hegel.Draw(ht, hegel.Integers(-1, depth))
		ref := store.MemoryObservation{CollectionID: "c", VaultID: "v", Path: strings.Repeat("a/", depth) + "note.md"}
		scope.Eligible = func(p string) bool { return strings.HasSuffix(p, "note.md") || strings.Count(p, "/") != denied }
		r := newOKFResolver(Deps{})
		r.remaining = maxOKFProbes
		calls := 0
		r.probe = func(_ context.Context, _ store.MemoryScope, name string) (bool, bool) {
			level := strings.Count(name, "/")
			if level == denied || level != depth-calls {
				ht.Fatalf("unexpected probe %q at call %d", name, calls)
			}
			calls++
			return level == skill, true
		}
		sel := r.resolveOKFSelection(t.Context(), scope, ref)
		known := skill > denied && depth-skill < 32 || skill < 0 && denied < 0 && depth < 32
		if calls > 32 || sel.OwnershipKnown != known || sel.SkillResource != (known && skill >= 0) {
			ht.Fatalf("depth %d, denied %d, skill %d: %d calls, %+v", depth, denied, skill, calls, sel)
		}
		a := annotateMemoryOKFForSelection(ref, []byte("---\ntype: Guide\nstatus: paused\nstale_after: broken\nverified: invalid\nsources: {id: s}\naliases: [1]\ntags: [1]\n---\n"), sel, time.Time{})
		data, err := json.Marshal(a)
		if err != nil || len(data) > 1024 || len(a.Findings) > 8 || !known && a.ProfileState != "unknown" || a.Status != "unknown" || a.Expiry != "malformed" {
			ht.Fatalf("unexpected annotation %s, %v", data, err)
		}
	}, hegel.WithDatabase(t.TempDir()))
}
