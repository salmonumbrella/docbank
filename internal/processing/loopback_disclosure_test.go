package processing

import (
	"testing"

	"go.kenn.io/docbank/document"
)

func TestLocalEmbeddingLoopbackDisclosure(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		endpoint        string
		embedding, want bool
	}{
		{"http://127.0.0.1:30006", true, true},
		{"http://127.0.0.1:30006", false, false},
		{"http://10.0.0.5:80", true, false},
		{"in-process", false, true},
	} {
		_, err := canonicalDisclosureEndpoint(tc.endpoint, string(document.EmbeddingTrustLocalProcess), tc.embedding)
		if (err == nil) != tc.want {
			t.Errorf("%s embedding=%v: %v", tc.endpoint, tc.embedding, err)
		}
	}
}
