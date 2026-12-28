package dev

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"qingqiu-world-server/internal/database"
)

func TestSnapshotAcceptsEmptySQLiteReadSidecars(t *testing.T) {
	store := t.TempDir()
	active := filepath.Join(t.TempDir(), "active")
	snapshot := filepath.Join(store, "baseline", "0.2.0")
	root := filepath.Join(snapshot, "data")
	db, err := openDataDB(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "tz.txt"), []byte("UTC"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := database.InitializeFreshAt(db, "0.2.0"); err != nil {
		t.Fatal(err)
	}
	if err := closeDataDB(db); err != nil {
		t.Fatal(err)
	}
	manifest, err := createManifest(snapshot, Manifest{
		Kind: kindBaseline, Release: "0.2.0", ReleaseCommit: "fixture", Database: "0.2.0", DataRoots: []string{active},
	})
	if err != nil {
		t.Fatal(err)
	}

	wal := filepath.Join(root, "db", "database.db-wal")
	shm := filepath.Join(root, "db", "database.db-shm")
	if err := os.WriteFile(wal, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(shm, make([]byte, 32768), 0600); err != nil {
		t.Fatal(err)
	}

	checked, err := validateManifest(snapshot, kindBaseline)
	if err != nil || checked.ID != manifest.ID || checked.Digest != manifest.Digest {
		t.Fatalf("read sidecars invalidated the frozen manifest: %v", err)
	}
	copied := filepath.Join(t.TempDir(), "copied")
	if err := copySnapshot(root, copied, checked.Digest); err != nil {
		t.Fatalf("copy with read sidecars: %v", err)
	}
	for _, file := range []string{wal, shm} {
		if _, err := os.Stat(file); err != nil {
			t.Fatalf("startup modified the source snapshot: %v", err)
		}
		if _, err := os.Stat(filepath.Join(copied, "db", filepath.Base(file))); !os.IsNotExist(err) {
			t.Fatalf("copied transient %s: %v", filepath.Base(file), err)
		}
	}
	m := manager{active: active, store: store}
	if err := m.seedActive(checked); err != nil {
		t.Fatalf("seed with read sidecars: %v", err)
	}
	if version, err := inspectDataDB(active); err != nil || version != manifest.Release {
		t.Fatalf("copied database version = %q, err = %v", version, err)
	}

	t.Run("real changes still fail verification", func(t *testing.T) {
		assertRejected := func() {
			t.Helper()
			if _, err := validateManifest(snapshot, kindBaseline); err == nil || !strings.Contains(err.Error(), "data digest mismatch") {
				t.Fatalf("invalid snapshot accepted: %v", err)
			}
		}
		if err := os.WriteFile(wal, []byte{1}, 0600); err != nil {
			t.Fatal(err)
		}
		assertRejected()
		if err := os.Truncate(wal, 0); err != nil {
			t.Fatal(err)
		}
		// A file with a similar name isn't a sidecar of a SQLite database.
		if err := os.WriteFile(filepath.Join(root, "notes-wal"), nil, 0600); err != nil {
			t.Fatal(err)
		}
		assertRejected()
		if err := os.Remove(filepath.Join(root, "notes-wal")); err != nil {
			t.Fatal(err)
		}
		f, err := os.OpenFile(filepath.Join(root, "db", "database.db"), os.O_APPEND|os.O_WRONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.Write([]byte{1}); err != nil {
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
		assertRejected()
	})
}
