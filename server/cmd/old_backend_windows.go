package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"qingqiu-world-server/cmd/internal/startupprotocol"

	"golang.org/x/sys/windows"
)

func checkOldBackend(root string) error {
	path := filepath.Join(root, "db", "database.db")
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	handle, err := windows.CreateFile(name, windows.GENERIC_READ, 0, nil, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if errors.Is(err, windows.ERROR_SHARING_VIOLATION) {
		return startupFailure{startupprotocol.DataInUse, fmt.Errorf("close the old backend using %s before upgrading", path)}
	}
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("cannot confirm old backend has stopped for %s: %w", path, err)
	}
	return windows.CloseHandle(handle)
}
