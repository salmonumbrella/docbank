//go:build darwin

package config

import (
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestCredentialBindingRejectsExtendedACL(t *testing.T) {
	path := filepath.Join(trustedBindingDir(t), "key")
	writePrivateSecret(t, path, "synthetic-key")
	output, err := exec.CommandContext(t.Context(), "/bin/chmod", "+a", "everyone allow read", path).CombinedOutput()
	require.NoError(t, err, "%s", output)
	_, err = (CredentialBindingConfig{File: path}).Secret(t.Context())
	require.Error(t, err)
}
