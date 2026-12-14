package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"qingqiu-world-server/cmd/internal/startupprotocol"
)

func checkOldBackend(root string) error {
	path := filepath.Join(root, "db", "database.db")
	if _, err := os.Stat(path); os.IsNotExist(err) {
		return nil
	} else if err != nil {
		return err
	}
	output, err := exec.Command("/usr/sbin/lsof", "-t", path).CombinedOutput()
	if err == nil {
		return startupFailure{startupprotocol.DataInUse, fmt.Errorf("close the old backend using %s before upgrading", path)}
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 && strings.TrimSpace(string(output)) == "" {
		return nil
	}
	return fmt.Errorf("cannot confirm old backend has stopped for %s: %w %s", path, err, strings.TrimSpace(string(output)))
}
