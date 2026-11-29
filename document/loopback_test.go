package document_test

import (
	"net/netip"
	"testing"

	"go.kenn.io/docbank/document"
)

func TestLiteralLoopbackOrigin(t *testing.T) {
	for _, tc := range []struct {
		origin, cidr string
		want         bool
	}{
		{"http://127.0.0.1:30006", "127.0.0.1/32", true},
		{"http://[::1]:30006", "::1/128", true},
		{"http://localhost:30006", "127.0.0.1/32", false},
		{"http://0.0.0.0:30006", "0.0.0.0/32", false},
		{"http://127.0.0.1", "127.0.0.1/32", false},
		{"http://127.0.0.1:0", "127.0.0.1/32", false},
		{"https://127.0.0.1:30006", "127.0.0.1/32", false},
		{"http://user@127.0.0.1:30006", "127.0.0.1/32", false},
		{"http://127.0.0.1:30006/", "127.0.0.1/32", false},
		{"http://127.0.0.1:30006?x", "127.0.0.1/32", false},
		{"http://127.0.0.1:30006#x", "127.0.0.1/32", false},
		{"http://127.0.0.1:30006#", "127.0.0.1/32", false},
		{"http://[::ffff:127.0.0.1]:30006", "127.0.0.1/32", false},
		{"http://[::1%25lo0]:30006", "::1/128", false},
		{"http://10.0.0.1:30006", "10.0.0.1/32", false},
		{"http://127.0.0.1:30006", "127.0.0.0/8", false},
		{"http://127.0.0.1:30006", "127.0.0.2/32", false},
	} {
		t.Run(tc.origin+"/"+tc.cidr, func(t *testing.T) {
			_, _, ok := document.LiteralLoopbackOrigin(tc.origin)
			got := ok && document.LoopbackEgressMatches(tc.origin, []netip.Prefix{netip.MustParsePrefix(tc.cidr)})
			if got != tc.want {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
}
