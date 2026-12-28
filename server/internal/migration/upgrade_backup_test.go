package migration

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestUpgradeBackupRestoresExistingAndNewPaths(t *testing.T) {
	root := t.TempDir()
	put := func(name, value string) {
		t.Helper()
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
	}
	put("db/database.db", "original")
	put("db/database.db-wal", "committed changes")
	put("kb/1/files/note.txt", "upload")
	put("personal.txt", "outside backup scope")
	backup, err := BeginUpgradeBackup(root, "0.1.21")
	if err != nil {
		t.Fatal(err)
	}
	put("db/database.db", "migrated")
	put("db/database.db-shm", "new sidecar")
	put("kb/1/vectors.db", "new store")
	put("aos/new.txt", "new root")
	put(".upgrade/staged", "interrupted")
	backup, err = ReadUpgradeBackup(root)
	if err != nil {
		t.Fatal(err)
	}
	source, err := backup.Resume()
	if err != nil || source != "0.1.21" {
		t.Fatalf("restore source = %s, %v", source, err)
	}
	for _, path := range []string{"db/database.db-shm", "kb/1/vectors.db", "aos", ".upgrade", "data.bak/personal.txt"} {
		if _, err := os.Lstat(filepath.Join(root, path)); !os.IsNotExist(err) {
			t.Fatalf("%s remains: %v", path, err)
		}
	}
	for path, expected := range map[string]string{"db/database.db": "original", "db/database.db-wal": "committed changes", "kb/1/files/note.txt": "upload", "personal.txt": "outside backup scope"} {
		data, err := os.ReadFile(filepath.Join(root, path))
		if err != nil || string(data) != expected {
			t.Fatalf("%s: %q %v", path, data, err)
		}
	}
	if err := backup.Complete(); err != nil {
		t.Fatal(err)
	}
	if record, err := ReadUpgradeBackup(root); err != nil || record != nil {
		t.Fatalf("complete record = %+v %v", record, err)
	}
}

func TestUpgradeDoesNotUseUnverifiedBackup(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "tz.txt")
	if err := os.WriteFile(path, []byte("UTC"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := BeginUpgradeBackup(root, "0.1.0"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, upgradeBackupName, "tz.txt"), []byte("wrong"), 0600); err != nil {
		t.Fatal(err)
	}
	backup, err := ReadUpgradeBackup(root)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := backup.Resume(); err == nil {
		t.Fatal("restore accepted tampered backup")
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != "UTC" {
		t.Fatalf("original data = %q %v", data, err)
	}
}

// An intermediate link must not make an external-looking source alias the
// destination or the upgrade staging tree.
func TestUpgradeRejectsLinkedSourceAncestor(t *testing.T) {
	parent := t.TempDir()
	root := filepath.Join(parent, "data")
	source := filepath.Join(parent, "external", "old")
	if err := os.MkdirAll(root, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(source, 0700); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(parent, "linked")
	if err := os.Symlink(filepath.Dir(source), alias); err != nil {
		t.Skipf("cannot create directory symlink: %v", err)
	}
	t.Setenv("AOS_ROOT", filepath.Join(alias, "old"))
	t.Setenv("AOS_META_ROOT", "")
	t.Setenv("JINSHU_ROOT", "")
	files, err := NewReleaseFiles(root, "0.1.21")
	if err != nil {
		t.Fatal(err)
	}
	err = files.ValidateUpgradePaths()
	var link UpgradePathError
	if !errors.As(err, &link) || link.Issue != UpgradeSymbolicLink || link.Path != alias || link.RelatedPath != filepath.Dir(source) {
		t.Fatalf("expected structured diagnostic for linked ancestor %s, got %v", alias, err)
	}
}
