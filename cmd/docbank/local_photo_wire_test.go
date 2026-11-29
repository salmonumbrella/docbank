package main

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"go.kenn.io/docbank/document"
	"go.kenn.io/docbank/document/embeddingbridge"
	"go.kenn.io/docbank/internal/config"
)

func TestLocalPhotoFakeBridgeWire(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 unavailable")
	}
	if exec.CommandContext(t.Context(), python, "-c", "import sys; sys.exit(sys.version_info < (3, 11))").Run() != nil {
		t.Skip("python3 3.11 required")
	}
	cmd := exec.CommandContext(t.Context(), python, "../../deploy/litert-embedding/fake_bridge_test.py")
	stdout, err := cmd.StdoutPipe()
	require.NoError(t, err)
	stdin, err := cmd.StdinPipe()
	require.NoError(t, err)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	require.NoError(t, cmd.Start())
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	line, err := bufio.NewReader(stdout).ReadString('\n')
	require.NoError(t, err, stderr.String())
	port, err := strconv.Atoi(strings.TrimSpace(line))
	require.NoError(t, err)
	data, err := os.ReadFile("../../deploy/litert-embedding/docbank-photos.toml")
	require.NoError(t, err)
	root := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(root, "config.toml"), data, 0600))
	t.Setenv("DOCBANK_PHOTO_LOCAL_TOKEN", "synthetic-token")
	cfg, err := config.Load(root)
	require.NoError(t, err)
	p := cfg.EmbeddingProfiles["images"]
	p.Runtime.Endpoint = fmt.Sprintf("http://127.0.0.1:%d", port)
	input, err := cfg.EmbeddingModelInput("images")
	require.NoError(t, err)
	descriptor := config.EmbeddingDescriptor(p, input)
	profile := embeddingbridge.Profile{Origin: p.Runtime.Endpoint, Descriptor: descriptor, SecretBinding: p.CredentialBinding, EgressPolicy: providerEgressPolicy(p.Runtime.ProviderEgressConfig), RequestTimeout: p.Runtime.RequestTimeout.Std(), MaxBatchItems: p.MaxBatchItems, MaxInputBytes: p.MaxInputBytes, MaxRequestBytes: p.Runtime.MaxRequestBytes, MaxResponseBytes: p.MaxResponseBytes}
	descriptor.PolicyFingerprint, err = embeddingbridge.PolicyFingerprint(profile)
	require.NoError(t, err)
	descriptor, err = document.NewEmbeddingDescriptor(descriptor)
	require.NoError(t, err)
	p.DescriptorFingerprint = descriptor.Fingerprint
	cfg.EmbeddingProfiles["images"] = p
	bundle, err := configureEmbeddingRuntimeBundle(cfg)
	require.NoError(t, err)
	_, err = fmt.Fprintf(stdin, `{"descriptor_id":%q,"descriptor_fingerprint":%q,"max_input_bytes":2097152,"max_response_bytes":65536,"max_request_bytes":3145728}`+"\n", descriptor.ID, descriptor.Fingerprint)
	require.NoError(t, err)
	provider := bundle.providers["images"]
	auth := document.EmbeddingAuthorization{ProviderID: descriptor.ID, DescriptorFingerprint: descriptor.Fingerprint, PolicyFingerprint: descriptor.PolicyFingerprint, MaxBatchItems: 1, MaxInputBytes: 2097152, MaxResponseBytes: 65536}
	result, err := provider.Embed(t.Context(), []document.EmbeddingInput{{Key: "query", Role: document.EmbeddingRoleQuery, Kind: document.EmbeddingInputQueryText, Text: "synthetic query"}}, auth)
	require.NoError(t, err)
	require.Len(t, result.Vectors[0].Values, 768)
	payload := photoDrawing(0, 0)
	hash := fmt.Sprintf("%x", sha256.Sum256(payload))
	upload := &photoTestUpload{Reader: bytes.NewReader(payload), metadata: document.AuthorizedUploadMetadata{MediaFamily: "image", MediaType: "image/jpeg", ByteLength: int64(len(payload)), SHA256: hash, CapabilityRecordChecksum: strings.Repeat("a", 64), ProviderMetadataChecksum: strings.Repeat("b", 64), InputKind: document.RenditionInputDerivedUpload}}
	result, err = provider.Embed(t.Context(), []document.EmbeddingInput{{Key: "image", Role: document.EmbeddingRoleDocument, Kind: document.EmbeddingInputImage, Source: upload}}, auth)
	require.NoError(t, err)
	require.Len(t, result.Vectors[0].Values, 768)
}
