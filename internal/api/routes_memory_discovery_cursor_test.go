//go:build !darwin || arm64

package api

import (
	"testing"
	"time"

	"hegel.dev/go/hegel"
)

func TestMemoryDiscoveryCursorProperty(t *testing.T) {
	t.Parallel()
	now := time.Unix(1800000000, 987654321).UTC()
	c := newDocumentQueryService(Deps{DocumentCursorNow: func() time.Time { return now }})
	q := QueryMemoryRequest{CollectionID: "11111111-1111-4111-8111-111111111111", Mode: "note", Text: "private text", Limit: 7}
	p, err := c.discoveryCursor(discoveryQueryPath, q, "")
	if err != nil {
		t.Fatal(err)
	}
	p.Snapshot[0] = 1
	raw, err := p.next(c, 7)
	if err != nil {
		t.Fatal(err)
	}
	got, err := c.discoveryCursor(discoveryQueryPath, q, raw)
	if err != nil || got.Offset != 7 || got.Snapshot != p.Snapshot || !got.AsOf.Equal(now) {
		t.Fatalf("cursor lost page state: %+v, %v", got, err)
	}
	hegel.Test(t, func(ht *hegel.T) {
		at := hegel.Draw(ht, hegel.Integers(0, len(raw)-1))
		mask := hegel.Draw(ht, hegel.Integers(1, 127))
		tampered := []byte(raw)
		tampered[at] ^= byte(mask)
		if _, err := c.discoveryCursor(discoveryQueryPath, q, string(tampered)); err == nil {
			ht.Fatalf("cursor accepted changed byte %d", at)
		}
	}, hegel.WithDatabase(t.TempDir()))
}
