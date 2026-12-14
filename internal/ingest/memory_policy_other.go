//go:build !linux

package ingest

import (
	"io/fs"
	"os"
)

// The native watcher uses the volume serial number on Windows and the
// filesystem device on Darwin. A volume boundary is a directory or a link,
// both checked separately by the pinned preview walk.
func memoryRootDevice(_ fs.FileInfo, mount watchMount) (uint64, error)   { return uint64(mount), nil }
func memoryLeafOnMount(_ *os.File, _ string, _ watchMount) (bool, error) { return true, nil }
