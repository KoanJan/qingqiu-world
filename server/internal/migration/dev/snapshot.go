package dev

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// verifySnapshotFiles only permits sidecars when excluding them reproduces the
// original digest exactly. All database files and business files stay covered.
func verifySnapshotFiles(root, expected string) (map[string]bool, error) {
	digest, err := treeDigest(root)
	if err != nil || digest == expected {
		return nil, err
	}
	omitted, err := emptySQLiteSidecars(root)
	if err != nil {
		return nil, err
	}
	if len(omitted) != 0 {
		digest, err = treeDigestExcept(root, omitted)
		if err != nil || digest == expected {
			return omitted, err
		}
	}
	return nil, errors.New("data digest mismatch")
}

// A read-only SQLite connection in WAL mode can leave a zero-byte WAL and
// its shared-memory index. Neither contains a database change in that case.
func emptySQLiteSidecars(root string) (map[string]bool, error) {
	omitted := make(map[string]bool)
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !entry.Type().IsRegular() || !strings.HasSuffix(path, "-wal") {
			return nil
		}
		wal, err := entry.Info()
		if err != nil || wal.Size() != 0 {
			return err
		}
		main := strings.TrimSuffix(path, "-wal")
		ok, err := isSQLiteFile(main)
		if err != nil || !ok {
			return err
		}
		rel, err := filepath.Rel(root, main)
		if err != nil {
			return err
		}
		omitted[rel+"-wal"] = true
		if shm, err := os.Lstat(main + "-shm"); err == nil {
			if shm.Mode().IsRegular() {
				omitted[rel+"-shm"] = true
			}
		} else if !os.IsNotExist(err) {
			return err
		}
		return nil
	})
	return omitted, err
}

func isSQLiteFile(path string) (bool, error) {
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil || !info.Mode().IsRegular() {
		return false, err
	}
	f, err := os.Open(path)
	if err != nil {
		return false, err
	}
	defer f.Close()
	const magic = "SQLite format 3\x00"
	var header [len(magic)]byte
	_, err = io.ReadFull(f, header[:])
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return false, nil
	}
	return string(header[:]) == magic, err
}

// copySnapshot handles only frozen baselines and checkpoints. Active and
// imported data still use copyTree so that any uncheckpointed WAL is copied.
func copySnapshot(source, target, digest string) error {
	omitted, err := verifySnapshotFiles(source, digest)
	if err != nil {
		return fmt.Errorf("verify snapshot %s: %w", source, err)
	}
	if err := copyTreeExcept(source, target, omitted); err != nil {
		return err
	}
	// A snapshot with auxiliary files may still have a reader. Recheck the
	// source before consuming the copy so a newly nonempty WAL is rejected.
	if len(omitted) != 0 {
		if _, err := verifySnapshotFiles(source, digest); err != nil {
			return fmt.Errorf("snapshot changed while copying %s: %w", source, err)
		}
	}
	return nil
}
