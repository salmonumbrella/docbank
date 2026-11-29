package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"go.kenn.io/docbank/document"
	"go.kenn.io/docbank/internal/config"
)

func TestLocalPhotoRecipe(t *testing.T) {
	data, err := os.ReadFile("../../deploy/litert-embedding/docbank-photos.toml")
	require.NoError(t, err)
	root := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(root, "config.toml"), data, 0600))
	cfg, err := config.Load(root)
	require.NoError(t, err)
	require.NoError(t, cfg.Validate())
	bundle, err := configureEmbeddingRuntimeBundle(cfg)
	require.NoError(t, err)
	profiles, err := executableProcessingProfiles(cfg, bundle)
	require.NoError(t, err)
	require.Contains(t, profiles, "photos")
	input, err := cfg.EmbeddingModelInput("images")
	require.NoError(t, err)
	require.Equal(t, "task: search result | query: x", input.EncodeQuery("x"))
	pinBytes, err := os.ReadFile("../../deploy/litert-embedding/pin.json")
	require.NoError(t, err)
	var pin struct {
		Revision string `json:"revision"`
	}
	require.NoError(t, json.Unmarshal(pinBytes, &pin))
	require.Equal(t, pin.Revision, cfg.EmbeddingProfiles["images"].Runtime.ModelRevision)
	require.Nil(t, cfg.EmbeddingProfiles["images"].Runtime.MinQuerySimilarity)
	for _, value := range []string{"127.0.0.0/8", "0.0.0.0/0"} {
		changed := cfg
		changed.EmbeddingProfiles = map[string]config.EmbeddingProfileConfig{"images": cfg.EmbeddingProfiles["images"]}
		profile := changed.EmbeddingProfiles["images"]
		runtime := *profile.Runtime
		runtime.AllowedCIDRs = []string{value}
		profile.Runtime = &runtime
		changed.EmbeddingProfiles["images"] = profile
		require.Error(t, changed.Validate())
	}
}

func TestLocalPhotoLiveQuery(t *testing.T) {
	if os.Getenv("DOCBANK_TEST_LITERT_LIVE") != "1" {
		t.Skip("requires the pinned local sidecar")
	}
	data, err := os.ReadFile("../../deploy/litert-embedding/docbank-photos.toml")
	require.NoError(t, err)
	root := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(root, "config.toml"), data, 0600))
	t.Setenv("DOCBANK_PHOTO_LOCAL_TOKEN", "synthetic-token")
	cfg, err := config.Load(root)
	require.NoError(t, err)
	bundle, err := configureEmbeddingRuntimeBundle(cfg)
	require.NoError(t, err)
	provider := bundle.providers["images"]
	descriptor := provider.Descriptor()
	result, err := provider.Embed(t.Context(), []document.EmbeddingInput{{Key: "synthetic-query", Role: document.EmbeddingRoleQuery, Kind: document.EmbeddingInputQueryText, Text: "a red apple"}}, document.EmbeddingAuthorization{ProviderID: descriptor.ID, DescriptorFingerprint: descriptor.Fingerprint, PolicyFingerprint: descriptor.PolicyFingerprint, MaxBatchItems: 1, MaxInputBytes: 2097152, MaxResponseBytes: 65536})
	require.NoError(t, err)
	require.Len(t, result.Vectors, 1)
	require.Len(t, result.Vectors[0].Values, 768)
	img := image.NewRGBA(image.Rect(0, 0, 128, 128))
	for y := range 128 {
		for x := range 128 {
			img.Set(x, y, color.RGBA{R: 220, G: 20, B: 20, A: 255})
		}
	}
	var encoded bytes.Buffer
	require.NoError(t, jpeg.Encode(&encoded, img, nil))
	payload := encoded.Bytes()
	hash := fmt.Sprintf("%x", sha256.Sum256(payload))
	upload := &photoTestUpload{Reader: bytes.NewReader(payload), metadata: document.AuthorizedUploadMetadata{MediaFamily: "image", MediaType: "image/jpeg", ByteLength: int64(len(payload)), SHA256: hash, CapabilityRecordChecksum: strings.Repeat("a", 64), ProviderMetadataChecksum: strings.Repeat("b", 64), InputKind: document.RenditionInputDerivedUpload}}
	imageResult, err := provider.Embed(t.Context(), []document.EmbeddingInput{{Key: "synthetic-image", Role: document.EmbeddingRoleDocument, Kind: document.EmbeddingInputImage, Source: upload}}, document.EmbeddingAuthorization{ProviderID: descriptor.ID, DescriptorFingerprint: descriptor.Fingerprint, PolicyFingerprint: descriptor.PolicyFingerprint, MaxBatchItems: 1, MaxInputBytes: 2097152, MaxResponseBytes: 65536})
	require.NoError(t, err)
	require.Len(t, imageResult.Vectors, 1)
	require.Len(t, imageResult.Vectors[0].Values, 768)
}

type photoTestUpload struct {
	*bytes.Reader

	metadata document.AuthorizedUploadMetadata
}

func (u *photoTestUpload) Metadata() document.AuthorizedUploadMetadata { return u.metadata }
func (*photoTestUpload) Close() error                                  { return nil }
