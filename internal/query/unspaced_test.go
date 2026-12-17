package query

import (
	"crypto/sha256"
	"encoding/hex"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/require"
)

func TestUnspacedPairs(t *testing.T) {
	for text, want := range map[string]string{
		"abc北。京123": "",
		"北京拍":       "0531704eac 04eac062cd",
		"人人人":       "04eba04eba 04eba04eba",
		"𠀀京\x00カー":  "2000004eac 030ab030fc",
		"서울 ไทย":    "0c11c0c6b8 00e4400e17 00e1700e22",
	} {
		require.Equal(t, want, UnspacedPairs(text), text)
	}
}

// Persisted projections depend on this exact script membership. A change
// requires a versioned projection and a rebuild, not just a new digest.
func TestUnspacedRuneMembership(t *testing.T) {
	h := sha256.New()
	for r := rune(0); r <= utf8.MaxRune; r++ {
		var b byte
		if UnspacedRune(r) {
			b = 1
		}
		_, _ = h.Write([]byte{b})
	}
	require.Equal(t, "6b96b5c25ec9eb133329a963a58b40029e66a4f3c6e18223f4cc4ce3ad42e47a", hex.EncodeToString(h.Sum(nil)))
}
