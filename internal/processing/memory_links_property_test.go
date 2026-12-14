//go:build !darwin || arm64

package processing

import (
	"strings"
	"testing"

	"hegel.dev/go/hegel"
)

// Changing ignored syntax, the length of a Unicode prefix, or the line
// ending may move an occurrence but must never change what its bytes prove.
func TestMemoryDiscoveryLinkOffsetsProperty(t *testing.T) {
	t.Parallel()
	hegel.Test(t, func(ht *hegel.T) {
		eol := []string{"\n", "\r\n"}[hegel.Draw(ht, hegel.Integers(0, 1))]
		pad := strings.Repeat("文", hegel.Draw(ht, hegel.Integers(0, 256)))
		ticks := strings.Repeat("`", hegel.Draw(ht, hegel.Integers(1, 10)))
		prefix := "\ufeff---" + eol + "title: '[[hidden]]'" + eol + "---" + eol + "é " + pad +
			ticks + "[example](fake.md)" + ticks + " "
		token := []string{"[visible](real.md)", "[visible][ref]", "[[real.md|visible]]"}[hegel.Draw(ht, hegel.Integers(0, 2))]
		raw := prefix + token + eol + eol + "[ref]: real.md" + eol
		m, err := ParseMemoryMarkdown(t.Context(), []byte(raw))
		if err != nil {
			ht.Fatal(err)
		}
		got, err := MemoryLinks(t.Context(), m)
		if err != nil || len(got) != 1 || got[0].Start != len(prefix) || got[0].End != len(prefix)+len(token) ||
			got[0].Destination != "real.md" || string(m.Raw) != raw {
			ht.Fatalf("prefix length %d, token %q: got %v, error %v", len(prefix), token, got, err)
		}
	}, hegel.WithDatabase(t.TempDir()))
}
