//go:build !linux

package ingest

import (
	"context"
	"io/fs"
)

// PathsOverlap compares resolved paths and filesystem identities along
// both ancestor chains, including case-insensitive and symlink aliases.
func previewRootsOverlap(ctx context.Context, source, protected string) (bool, error) {
	return PathsOverlap(ctx, source, protected)
}

// On Darwin and Windows the mount identity is the device or volume number.
func memoryRootDevice(_ fs.FileInfo, mount watchMount) (uint64, error) { return uint64(mount), nil }
