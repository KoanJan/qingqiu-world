package migration

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"

	"golang.org/x/sys/unix"
)

func isDirectoryMount(path string) (bool, error) {
	parent := filepath.Dir(path)
	var info, parentInfo unix.Statx_t
	err := unix.Statx(unix.AT_FDCWD, path, unix.AT_SYMLINK_NOFOLLOW, unix.STATX_MNT_ID, &info)
	if err == nil && info.Mask&unix.STATX_MNT_ID != 0 {
		if err := unix.Statx(unix.AT_FDCWD, parent, unix.AT_SYMLINK_NOFOLLOW, unix.STATX_MNT_ID, &parentInfo); err != nil {
			return false, err
		}
		if parentInfo.Mask&unix.STATX_MNT_ID != 0 {
			return info.Mnt_id != parentInfo.Mnt_id, nil
		}
	} else if err != nil && !errors.Is(err, unix.ENOSYS) && !errors.Is(err, unix.EINVAL) && !errors.Is(err, unix.EPERM) {
		return false, err
	}
	entry, err := os.Stat(path)
	if err != nil {
		return false, err
	}
	upper, err := os.Stat(parent)
	if err != nil {
		return false, err
	}
	return entry.Sys().(*syscall.Stat_t).Dev != upper.Sys().(*syscall.Stat_t).Dev, nil
}
