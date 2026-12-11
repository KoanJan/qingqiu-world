package main

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

// The child executes the actual server entry point against disposable product
// data. No Git operations or model/provider calls are required by this fixture.
func TestIsolatedServerChild(t *testing.T) {
	if os.Getenv("QINGQIU_ISOLATED_SERVER_CHILD") != "1" {
		return
	}
	main()
	os.Exit(0)
}

func isolatedServerRoot(t *testing.T, prefix string) string {
	t.Helper()
	root, err := os.MkdirTemp("", prefix)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("Retained isolated server data and logs: %s", root)
			return
		}
		if err := os.RemoveAll(root); err != nil {
			t.Errorf("remove isolated server root %s: %v", root, err)
		}
	})
	return root
}

func startIsolatedServer(t *testing.T, root, dataRoot, label string) (string, func()) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	listener.Close()
	logPath := filepath.Join(root, label+".log")
	log, err := os.Create(logPath)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestIsolatedServerChild$")
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "QINGQIU_ISOLATED_SERVER_CHILD=1", "TEST_DATA_MODE=1", "DEV_DATA_MODE=0", "RELEASE_MIGRATION_ONLY=0",
		"AOS_ROOT=", "AOS_META_ROOT=", "JINSHU_ROOT=", "WORKSPACE_ROOT=", "PRIVATE_SPACE_ROOT=",
		"DATA_ROOT="+dataRoot, "LOG_DIR="+filepath.Join(root, "logs"), "TEST_MIGRATION_STATE_PATH="+filepath.Join(root, "test-migrations.json"),
		fmt.Sprintf("PORT=%d", port), "GIN_MODE=release")
	cmd.Stdout = log
	cmd.Stderr = log
	if err := cmd.Start(); err != nil {
		log.Close()
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	stopped := false
	stop := func() {
		if stopped {
			return
		}
		stopped = true
		// Windows does not implement os.Process.Signal(os.Interrupt). The
		// assertions before stop observe only already-committed product data.
		forced := runtime.GOOS == "windows"
		var stopErr error
		if forced {
			stopErr = cmd.Process.Kill()
		} else {
			stopErr = cmd.Process.Signal(os.Interrupt)
		}
		if stopErr != nil && !errors.Is(stopErr, os.ErrProcessDone) {
			t.Errorf("%s stop server: %v", label, stopErr)
		}
		select {
		case err := <-done:
			if err != nil && (!forced || stopErr != nil) {
				t.Errorf("%s server exit: %v", label, err)
			}
		case <-time.After(15 * time.Second):
			cmd.Process.Kill()
			<-done
			t.Errorf("%s shutdown timed out", label)
		}
		log.Close()
	}
	t.Cleanup(stop)
	base := fmt.Sprintf("http://127.0.0.1:%d", port)
	client := &http.Client{Timeout: time.Second}
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		response, err := client.Get(base + "/api/version")
		if err == nil {
			response.Body.Close()
			if response.StatusCode == http.StatusOK {
				return base, stop
			}
		}
		select {
		case err := <-done:
			stopped = true
			log.Close()
			content, _ := os.ReadFile(logPath)
			t.Fatalf("%s startup: %v\n%s", label, err, content)
		case <-time.After(25 * time.Millisecond):
		}
	}
	content, _ := os.ReadFile(logPath)
	t.Fatalf("%s readiness timed out\n%s", label, content)
	return base, stop
}
