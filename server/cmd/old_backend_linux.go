package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"

	"qingqiu-world-server/cmd/internal/startupprotocol"

	"golang.org/x/sys/unix"
)

func checkOldBackend(root string) error {
	path := filepath.Join(root, "db", "database.db")
	info, err := os.Stat(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	// The Unix SQLite WAL dead-man switch remains held while a database is
	// open. The kernel can report it even across Docker PID namespaces.
	shm, err := os.Open(path + "-shm")
	if err == nil {
		lock := unix.Flock_t{Type: unix.F_WRLCK, Whence: 0, Start: 128, Len: 1}
		lockErr := unix.FcntlFlock(shm.Fd(), unix.F_GETLK, &lock)
		shm.Close()
		if lockErr != nil {
			return fmt.Errorf("inspect SQLite WAL ownership: %w", lockErr)
		}
		if lock.Type != unix.F_UNLCK {
			return startupFailure{startupprotocol.DataInUse, fmt.Errorf("close the old backend using %s before upgrading", path)}
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	processes, err := os.ReadDir("/proc")
	if err != nil {
		return fmt.Errorf("cannot check the old backend for %s: %w", path, err)
	}
	for _, process := range processes {
		pid, err := strconv.Atoi(process.Name())
		if err != nil || pid == os.Getpid() {
			continue
		}
		dir := filepath.Join("/proc", process.Name(), "fd")
		files, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, file := range files {
			candidate, err := os.Stat(filepath.Join(dir, file.Name()))
			if err == nil && os.SameFile(info, candidate) {
				return startupFailure{startupprotocol.DataInUse, fmt.Errorf("close the old backend using %s (PID %d) before upgrading", path, pid)}
			}
		}
	}
	return nil
}
