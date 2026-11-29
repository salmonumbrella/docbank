package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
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

type photoTestUpload struct {
	*bytes.Reader

	metadata document.AuthorizedUploadMetadata
}

func (u *photoTestUpload) Metadata() document.AuthorizedUploadMetadata { return u.metadata }
func (*photoTestUpload) Close() error                                  { return nil }
