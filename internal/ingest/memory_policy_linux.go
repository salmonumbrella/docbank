//go:build linux

package ingest

import (
	"errors"
	"io/fs"
	"os"
	"syscall"

	"golang.org/x/sys/unix"
)

// Linux mount IDs may be recycled or change after a remount. Include the
// filesystem device separately from the mount, inode and birth evidence.
func memoryRootDevice(info fs.FileInfo, _ watchMount) (uint64, error) {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, errors.New("missing Memory root device")
	}
	return uint64(st.Dev), nil
}

// A bind mount may cover a single file. Stat it relative to the pinned
// directory without opening any file contents during preview.
func memoryLeafOnMount(dir *os.File, name string, mount watchMount) (bool, error) {
	var st unix.Statx_t
	if err := unix.Statx(int(dir.Fd()), name, unix.AT_SYMLINK_NOFOLLOW|unix.AT_STATX_DONT_SYNC, unix.STATX_MNT_ID|unix.STATX_TYPE, &st); err != nil {
		return false, err
	}
	if st.Mask&unix.STATX_MNT_ID == 0 || st.Mask&unix.STATX_TYPE == 0 {
		return false, errors.New("missing Memory entry mount or type")
	}
	return mount.same(watchMount(st.Mnt_id)) && st.Mode&unix.S_IFMT == unix.S_IFREG, nil
}
