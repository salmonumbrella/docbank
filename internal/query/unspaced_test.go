package query

import (
	"testing"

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
