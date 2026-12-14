package migration

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestReleaseFiles_0_2_0_ReplacesAOSAndKeepsDefaultJinshu(t *testing.T) {
	root, legacy := t.TempDir(), t.TempDir()
	t.Setenv("AOS_ROOT", legacy)
	t.Setenv("AOS_META_ROOT", "")
	t.Setenv("JINSHU_ROOT", filepath.Join(root, "jinshu"))
	original := filepath.Join(legacy, "record.txt")
	destination := filepath.Join(root, "aos", "record.txt")
	obsolete := filepath.Join(root, "aos", "obsolete.txt")
	jinshu := filepath.Join(root, "jinshu", "delivery.txt")
	for path, content := range map[string]string{
		original: "legacy", destination: "old target",
		obsolete: "old target only", jinshu: "kept in place",
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0644); err != nil {
			t.Fatal(err)
		}
	}
	oldJinshu, err := os.Stat(jinshu)
	if err != nil {
		t.Fatal(err)
	}
	files, err := NewReleaseFiles(root, "0.1.21")
	if err != nil {
		t.Fatal(err)
	}
	if err := files.ValidateUpgradePaths(); err != nil {
		t.Fatal(err)
	}
	if err := files.MakeTmpAOSRoot(); err != nil {
		t.Fatal(err)
	}
	if err := files.install(); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{original, destination} {
		if data, err := os.ReadFile(path); err != nil || string(data) != "legacy" {
			t.Fatalf("AOS file %s: %q, %v", path, data, err)
		}
	}
	if _, err := os.Lstat(obsolete); !os.IsNotExist(err) {
		t.Fatalf("replacement left an old target-only file: %v", err)
	}
	newJinshu, err := os.Stat(jinshu)
	if err != nil || !os.SameFile(oldJinshu, newJinshu) {
		t.Fatalf("default Jinshu directory was replaced: %v", err)
	}
}

func TestReleaseFiles_0_2_0_RejectsDataRootAsAOSSource(t *testing.T) {
	root := t.TempDir()
	t.Setenv("AOS_ROOT", root)
	t.Setenv("AOS_META_ROOT", "")
	t.Setenv("JINSHU_ROOT", "")
	files, err := NewReleaseFiles(root, "0.1.21")
	if err != nil {
		t.Fatal(err)
	}
	err = files.ValidateUpgradePaths()
	var conflict UpgradePathError
	if !errors.As(err, &conflict) || conflict.Issue != UpgradePathConflict ||
		conflict.Path != root || conflict.RelatedPath != root || conflict.Variable != "AOS_ROOT" {
		t.Fatalf("expected overlapping source rejection, got %v", err)
	}
}
