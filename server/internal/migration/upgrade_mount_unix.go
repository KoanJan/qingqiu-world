//go:build !windows && !linux

package migration

import (
	"os"
	"path/filepath"
	"syscall"
)

func isDirectoryMount(path string) (bool, error) {
	info, err := os.Stat(path)
	if err != nil {
		return false, err
	}
	parent, err := os.Stat(filepath.Dir(path))
	if err != nil {
		return false, err
	}
	device, ok := info.Sys().(*syscall.Stat_t)
	parentDevice, parentOK := parent.Sys().(*syscall.Stat_t)
	return ok && parentOK && device.Dev != parentDevice.Dev, nil
}
