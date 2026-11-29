//go:build !windows

package config

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"
)

func TestSecretRejectsFIFOWithoutOpeningAStream(t *testing.T) {
	clearServerEnvironment(t)
	path := filepath.Join(t.TempDir(), "fifo")
	require.NoError(t, unix.Mkfifo(path, 0o600))
	t.Setenv("DOCBANK_API_KEY_FILE", path)
	_, err := Load(t.TempDir())
	require.Error(t, err)
}

func TestSecretFileOwnershipModesAndSymlinks(t *testing.T) {
	for _, mode := range []os.FileMode{0o400, 0o600, 0o644, 0o640, 0o440, 0o700} {
		t.Run(mode.String(), func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "key")
			require.NoError(t, os.WriteFile(path, []byte("synthetic-key"), 0o600))
			require.NoError(t, os.Chmod(path, mode))
			file, err := openSecret(path)
			if mode == 0o400 || mode == 0o600 {
				require.NoError(t, err)
				require.NoError(t, file.Close())
			} else {
				require.Error(t, err)
			}
		})
	}
	path := filepath.Join(t.TempDir(), "key")
	require.NoError(t, os.WriteFile(path, []byte("synthetic-key"), 0o600))
	link := filepath.Join(t.TempDir(), "link")
	require.NoError(t, os.Symlink(path, link))
	_, err := openSecret(link)
	require.Error(t, err)
}

func TestCredentialBindingTrustedPath(t *testing.T) {
	dir := trustedBindingDir(t)
	path := filepath.Join(dir, "key")
	writePrivateSecret(t, path, "synthetic-key")
	binding := CredentialBindingConfig{File: path}
	_, err := binding.Secret(t.Context())
	require.NoError(t, err)
	binding.File = dir + "/missing/../key"
	_, err = binding.Secret(t.Context())
	require.Error(t, err)
	link := filepath.Join(dir, "link")
	require.NoError(t, os.Symlink(path, link))
	binding.File = link
	value, err := binding.Secret(t.Context())
	require.NoError(t, err)
	require.Equal(t, "synthetic-key", value)
	require.NoError(t, os.Chmod(path, 0o644))
	_, err = binding.Secret(t.Context())
	require.Error(t, err)
	binding.File = path
	_, err = binding.Secret(t.Context())
	require.Error(t, err)
	require.NoError(t, os.Chmod(path, 0o600))
	unsafe := filepath.Join(dir, "unsafe")
	require.NoError(t, os.Mkdir(unsafe, 0o700))
	writePrivateSecret(t, filepath.Join(unsafe, "key"), "synthetic-key")
	require.NoError(t, os.Chmod(unsafe, 0o777))
	binding.File = filepath.Join(unsafe, "key")
	_, err = binding.Secret(t.Context())
	require.Error(t, err)
}
