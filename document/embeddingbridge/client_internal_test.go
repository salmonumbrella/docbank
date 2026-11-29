package embeddingbridge

import (
	"bytes"
	"context"
	"net/netip"
	"os/exec"
	"strings"
	"testing"

	"go.kenn.io/docbank/document"
	"go.kenn.io/docbank/document/providerhttp"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCopyAuthorizedFileDoesNotTransmitOverflowProbe(t *testing.T) {
	var destination bytes.Buffer
	err := copyAuthorizedFile(t.Context(), &destination, strings.NewReader("abcd"), 3, sha256Hex([]byte("abc")))
	require.ErrorIs(t, err, errSourceChanged)
	assert.Equal(t, "abc", destination.String())
}

func TestCopyAuthorizedFileChecksCancellationBetweenReads(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	reads := 0
	source := uploadReadFunc(func([]byte) (int, error) {
		reads++
		cancel()
		return 0, nil
	})
	var destination bytes.Buffer
	err := copyAuthorizedFile(ctx, &destination, source, 1, sha256Hex([]byte("a")))
	require.ErrorIs(t, err, errSourceTransferFailed)
	assert.Equal(t, 1, reads)
	assert.Empty(t, destination.Bytes())
}

func TestCopyAuthorizedFileAllowsIntermittentEmptyReads(t *testing.T) {
	content := strings.NewReader("abc")
	reads := 0
	source := uploadReadFunc(func(value []byte) (int, error) {
		reads++
		if reads%100 != 0 {
			return 0, nil
		}
		return content.Read(value[:1])
	})
	var destination bytes.Buffer
	err := copyAuthorizedFile(t.Context(), &destination, source, 3, sha256Hex([]byte("abc")))
	require.NoError(t, err)
	assert.Equal(t, "abc", destination.String())
	assert.Greater(t, reads, 100, "progress resets the consecutive-empty-read limit")
}

type uploadReadFunc func([]byte) (int, error)

func (read uploadReadFunc) Read(value []byte) (int, error) { return read(value) }

func TestLocalProcessOriginAndEgress(t *testing.T) {
	for _, tc := range []struct {
		origin, host, cidr string
		wantOriginError    string
		wantEgressError    string
	}{
		{"http://127.0.0.1:30006", "127.0.0.1", "127.0.0.1/32", "", ""},
		{"http://localhost:30006", "localhost", "127.0.0.1/32", "literal loopback HTTP origin", ""},
		{"http://127.0.0.1:30006", "127.0.0.1", "127.0.0.0/8", "", "exact loopback egress"},
	} {
		t.Run(tc.origin+tc.cidr, func(t *testing.T) {
			origin, err := normalizeOrigin(tc.origin, document.EmbeddingTrustLocalProcess)
			if err != nil {
				if tc.wantOriginError == "" {
					t.Fatal(err)
				}
				assert.ErrorContains(t, err, tc.wantOriginError)
				return
			}
			require.Empty(t, tc.wantOriginError)
			profile := Profile{Origin: origin, Descriptor: document.EmbeddingDescriptor{TrustBoundary: document.EmbeddingTrustLocalProcess}, EgressPolicy: providerhttp.EgressPolicy{Scheme: "http", Host: tc.host, Port: 30006, AllowedCIDRs: []netip.Prefix{netip.MustParsePrefix(tc.cidr)}, ProxyMode: providerhttp.ProxyDisabled}}
			err = normalizeEgress(&profile)
			if tc.wantEgressError == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, tc.wantEgressError)
		})
	}
}

func TestLocalPhotoSidecarProtocol(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 unavailable")
	}
	version := exec.CommandContext(t.Context(), python, "-c", "import sys; sys.exit(sys.version_info < (3, 11))")
	if err := version.Run(); err != nil {
		t.Skip("python3 3.11 or newer unavailable")
	}
	command := exec.CommandContext(t.Context(), python, "-m", "unittest", "discover", "-s", "../../deploy/litert-embedding", "-p", "test_server.py")
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("sidecar protocol: %v\n%s", err, output)
	}
}
