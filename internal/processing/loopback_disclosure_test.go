package processing

import (
	"testing"

	"github.com/stretchr/testify/require"
	"go.kenn.io/docbank/document"
)

func TestLocalEmbeddingLoopbackDisclosure(t *testing.T) {
	t.Parallel()
	descriptor := embeddingWorkerDescriptor(t)
	supplied := RuntimeDisclosure{Endpoint: "http://127.0.0.1:30006"}
	for _, tc := range []struct {
		name      string
		inputKind document.EmbeddingInputKind
		wantErr   bool
	}{
		{"image input permits loopback", document.EmbeddingInputImage, false},
		{"text input rejects loopback", document.EmbeddingInputQueryText, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			binding := document.EmbeddingBindingV1{InputKind: tc.inputKind}
			value, err := embeddingRuntimeDisclosure(supplied, binding, descriptor, "synthetic-space")
			if tc.wantErr {
				require.Error(t, err)
				require.Empty(t, value)
				return
			}
			require.NoError(t, err)
			require.Equal(t, supplied.Endpoint, value.Endpoint)
			require.Equal(t, []string{"byte_length", "content_hash", "detected_media_type"}, value.MetadataClasses)
		})
	}
}
