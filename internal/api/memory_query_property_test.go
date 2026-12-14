//go:build !darwin || arm64

package api

import (
	"fmt"
	"testing"
	"time"

	"hegel.dev/go/hegel"
)

func TestMemoryDiscoveryQueryDistinctProperty(t *testing.T) {
	t.Parallel()
	var notes []discoveryNote
	for i := range 23 {
		notes = append(notes, sample(t, fmt.Sprintf("%02d.md", i), "---\ntags: [db, db]\n---\nrestore restore"))
	}
	hegel.Test(t, func(ht *hegel.T) {
		size := hegel.Draw(ht, hegel.Integers(1, len(notes)))
		limit := hegel.Draw(ht, hegel.Integers(1, 100))
		offset := hegel.Draw(ht, hegel.Integers(0, size-1))
		// Repeat a full population in a different order. Every page must be a
		// slice of the same unique path order, regardless of the cursor position.
		input := append([]discoveryNote(nil), notes[:size]...)
		for i := size - 1; i >= 0; i-- {
			input = append(input, notes[i])
		}
		q := QueryMemoryRequest{Mode: "note", Text: "restore", Limit: limit, Filters: map[string]string{"tags": "db"}}
		got, err := queryNotesPage(t.Context(), input, q, time.Unix(0, 0), offset)
		if err != nil || got.Total != size || len(got.Items) != min(limit, size-offset) || got.Truncated != (size-offset > limit) {
			ht.Fatalf("size %d, offset %d, limit %d: total %d, page length %d, truncated %t, error %v", size, offset, limit, got.Total, len(got.Items), got.Truncated, err)
		}
		for i, item := range got.Items {
			if !item.Equal(notes[i+offset].Ref) {
				ht.Fatalf("unexpected note at position %d", offset+i)
			}
		}
	}, hegel.WithDatabase(t.TempDir()))
}
