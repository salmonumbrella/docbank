//go:build !darwin || arm64

package processing

import (
	"math"
	"testing"

	"hegel.dev/go/hegel"
)

// Exercise absolute starts close to MaxInt as well as ordinary file offsets.
func TestMemoryPageWindowBounds(t *testing.T) {
	t.Parallel()
	hegel.Test(t, func(ht *hegel.T) {
		length := hegel.Draw(ht, hegel.Integers(0, 4<<20))
		start := hegel.Draw(ht, hegel.Integers(0, math.MaxInt-length))
		offset := hegel.Draw(ht, hegel.Integers(0, length))
		limit := hegel.Draw(ht, hegel.Integers(1, 65536))
		span := MemorySpan{start, start + length}
		page, err := MemoryWindow(span, offset, limit)
		if err != nil || page.Start != start+offset || page.End < page.Start ||
			page.End > span.End || page.End-page.Start > limit ||
			(page.End != span.End && page.End-page.Start != limit) {
			ht.Fatalf("MemoryWindow(%v, %d, %d) = %v, %v", span, offset, limit, page, err)
		}
	}, hegel.WithDatabase(t.TempDir()))
}
