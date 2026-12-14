//go:build !darwin || arm64

package store

import (
	"slices"
	"testing"

	"hegel.dev/go/hegel"
)

// Changing the authorized subset or page size must never change the byte
// order or expose a denied row, even when all versions share one index row.
func TestMemoryPageAuthorizedSubsets(t *testing.T) {
	t.Parallel()
	s := newTestStore(t)
	scope, a := seedMemory(t, s, "d.md", "recovery")
	add := memoryPageIngest(t, s, scope)
	paths := []string{"a.md", "b.md", "c.md", "d.md"}
	for _, ref := range paths[:3] {
		add(ref, "recovery")
	}
	recordMemoryText(t, s, a, "recovery", 1)
	hegel.Test(t, func(ht *hegel.T) {
		mask := hegel.Draw(ht, hegel.Integers(0, 15))
		q := MemoryQuery{Text: "recovery", Limit: hegel.Draw(ht, hegel.Integers(1, 4))}
		var want []string
		for i, ref := range paths {
			if mask&(1<<i) != 0 {
				want = append(want, ref)
			}
		}
		scope.Eligible = func(ref string) bool { return slices.Contains(want, ref) }
		for offset := 0; ; offset += q.Limit {
			page, err := s.MemoryPage(t.Context(), scope, q)
			end := min(offset+q.Limit, len(want))
			if err != nil || page.Total != len(want) || page.More != (end < len(want)) || len(page.Items) != end-offset {
				ht.Fatalf("page at %d for %v: %+v, %v", offset, want, page, err)
			}
			for i, item := range page.Items {
				if item.Path != want[offset+i] {
					ht.Fatalf("item %d for %v: %q", offset+i, want, item.Path)
				}
				q.AfterPath, q.AfterLineage = item.Path, item.LineageID
			}
			if !page.More {
				break
			}
		}
	}, hegel.WithDatabase(t.TempDir()))
}
