package migration

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/gofrs/flock"
	"gorm.io/gorm"

	applogger "qingqiu-world-server/internal/logger"
)

const (
	upgradeLockName   = ".upgrade.lock"
	upgradeStageName  = ".upgrade"
	upgradeBackupName = "data.bak"
	upgradeStateName  = ".upgrade-state.json"
	releaseFilesKey   = "release-files"
)

var upgradeBusinessPaths = [...]string{"db", "kb", "aos", "aosmeta", "jinshu", "avatars", "settings", "speech", "cognitive", "tz.txt"}

// ErrDataInUse means another server already holds the data directory lock.
var ErrDataInUse = errors.New("data directory is in use")

// UpgradePathIssue identifies a path restriction that a user can resolve.
type UpgradePathIssue int

const (
	UpgradePathConflict UpgradePathIssue = iota + 1
	UpgradeSymbolicLink
	UpgradeIndependentMount
)

// UpgradePathError carries the paths needed to explain a failed upgrade preflight.
type UpgradePathError struct {
	Issue       UpgradePathIssue
	Path        string
	RelatedPath string
	Variable    string
}

func (e UpgradePathError) Error() string {
	switch e.Issue {
	case UpgradePathConflict:
		return fmt.Sprintf("%s path %s overlaps %s", e.Variable, e.Path, e.RelatedPath)
	case UpgradeSymbolicLink:
		return fmt.Sprintf("symbolic link %s points to %s; replace the link before upgrading", e.Path, e.RelatedPath)
	case UpgradeIndependentMount:
		return fmt.Sprintf("independent mount at %s", e.Path)
	default:
		return fmt.Sprintf("invalid upgrade path %s", e.Path)
	}
}

// LockData holds one ordinary server per data directory through shutdown.
func LockData(root string) (func(), error) {
	if err := os.MkdirAll(root, 0755); err != nil {
		return nil, err
	}
	if info, err := os.Lstat(root); err != nil {
		return nil, err
	} else if !info.IsDir() {
		return nil, fmt.Errorf("data root is not a directory entry: %s", root)
	}
	path := filepath.Join(root, upgradeLockName)
	if info, err := os.Lstat(path); err == nil && !info.Mode().IsRegular() {
		return nil, fmt.Errorf("upgrade lock is not a regular file: %s", path)
	} else if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	lock := flock.New(path)
	ok, err := lock.TryLock()
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrDataInUse, root)
	}
	return func() { _ = lock.Close() }, nil
}

type releaseRoot struct{ key, name, source string }

// ReleaseFiles holds the original and staged paths for one release chain.
type ReleaseFiles struct {
	root                string
	old                 []releaseRoot
	workspace, private  string
	installFingerprints map[string]string
	kbUploads           []kbUpgradeReference
}

func filesForRelease(tx *gorm.DB) *ReleaseFiles {
	value, _ := tx.Get(releaseFilesKey)
	files, _ := value.(*ReleaseFiles)
	return files
}

func (f *ReleaseFiles) stage(name string) string {
	return filepath.Join(f.root, upgradeStageName, name)
}

// GetOldAOSRoot resolves the old runtime path using the historical environment.
func GetOldAOSRoot(root string) string { return legacyRoot("AOS_ROOT", filepath.Join(root, "aos")) }

func GetTmpAOSRoot(root string) string { return filepath.Join(root, upgradeStageName, "aos") }

func NewReleaseFiles(root, source string) (*ReleaseFiles, error) {
	root, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	f := &ReleaseFiles{root: root}
	f.old = []releaseRoot{
		{"AOS_ROOT", "aos", GetOldAOSRoot(root)},
		{"AOS_META_ROOT", "aosmeta", legacyRoot("AOS_META_ROOT", filepath.Join(root, "aosmeta"))},
		{"JINSHU_ROOT", "jinshu", legacyRoot("JINSHU_ROOT", filepath.Join(root, "jinshu"))},
	}
	version, err := parseVersion(source)
	if err != nil {
		return nil, err
	}
	if versionLess(version, [3]int{0, 1, 13}) {
		f.workspace = legacyRoot("WORKSPACE_ROOT", filepath.Join(root, "workspace"))
		f.private = legacyRoot("PRIVATE_SPACE_ROOT", filepath.Join(root, "private_space"))
	}
	return f, nil
}

// insidePath uses the stored spelling after normalization, including on hosts
// where filepath.Rel treats case as equivalent.
func insidePath(parent, child string) bool {
	return child == parent || strings.HasPrefix(child, strings.TrimRight(parent, string(filepath.Separator))+string(filepath.Separator))
}

func overlapPaths(a, b string) bool { return insidePath(a, b) || insidePath(b, a) }

// ValidateUpgradePaths checks the source roots and the entries that can be
// removed or replaced by this upgrade.
func (f *ReleaseFiles) ValidateUpgradePaths() error {
	for _, source := range f.old {
		path := source.source
		if insidePath(path, f.root) {
			return UpgradePathError{Issue: UpgradePathConflict, Path: path, RelatedPath: f.root, Variable: source.key}
		}
		for _, name := range []string{upgradeStageName, upgradeBackupName, upgradeStateName, upgradeLockName} {
			target := filepath.Join(f.root, name)
			if overlapPaths(path, target) {
				return UpgradePathError{Issue: UpgradePathConflict, Path: path, RelatedPath: target, Variable: source.key}
			}
		}
		for _, name := range upgradeBusinessPaths {
			target := filepath.Join(f.root, name)
			if source.name != name && overlapPaths(path, target) {
				return UpgradePathError{Issue: UpgradePathConflict, Path: path, RelatedPath: target, Variable: source.key}
			}
		}
		if err := f.checkSourceTree(path); err != nil {
			return fmt.Errorf("%s: %w", source.key, err)
		}
	}
	for _, path := range []string{f.workspace, f.private} {
		if path != "" {
			if err := f.checkSourceTree(path); err != nil {
				return fmt.Errorf("legacy import: %w", err)
			}
		}
	}
	return checkBusinessPaths(f.root)
}

func checkBusinessPaths(root string) error {
	for _, name := range upgradeBusinessPaths {
		if err := checkMigrationTree(filepath.Join(root, name)); err != nil {
			return err
		}
	}
	return nil
}

func checkMigrationTree(root string) error {
	return inspectMigrationTree(root, false)
}

func (f *ReleaseFiles) checkSourceTree(source string) error {
	// The data and source roots may share a system path such as /var. Inspect
	// the configured source below that common prefix, including intermediate
	// entries that WalkDir would otherwise cross before reaching the root.
	common := filepath.Dir(source)
	for !insidePath(common, f.root) && common != filepath.Dir(common) {
		common = filepath.Dir(common)
	}
	for path := source; path != common; path = filepath.Dir(path) {
		info, err := os.Lstat(path)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return upgradeSymlink(path)
		}
	}
	// External roots are read-only. Their own mount can be the user's disk.
	return inspectMigrationTree(source, !insidePath(f.root, source))
}

func upgradeSymlink(path string) error {
	target, _ := os.Readlink(path)
	return UpgradePathError{Issue: UpgradeSymbolicLink, Path: path, RelatedPath: target}
}

func inspectMigrationTree(root string, allowRootMount bool) error {
	if _, err := os.Lstat(root); os.IsNotExist(err) {
		return nil
	} else if err != nil {
		return err
	}
	return filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.Type()&os.ModeSymlink != 0 {
			return upgradeSymlink(path)
		}
		if entry.IsDir() {
			mounted, err := isDirectoryMount(path)
			if err != nil {
				return err
			}
			if mounted && (path != root || !allowRootMount) {
				return UpgradePathError{Issue: UpgradeIndependentMount, Path: path}
			}
			return nil
		}
		if !entry.Type().IsRegular() {
			return fmt.Errorf("unsupported data entry %s", path)
		}
		return nil
	})
}

// MakeTmpAOSRoot preserves source directories, even if an earlier published
// migration must run and write new files into the old layout.
func (f *ReleaseFiles) MakeTmpAOSRoot() error {
	if err := os.Mkdir(filepath.Join(f.root, upgradeStageName), 0700); err != nil {
		return err
	}
	for _, old := range f.old {
		if old.name == "jinshu" && old.source == filepath.Join(f.root, old.name) {
			continue
		}
		info, err := os.Lstat(old.source)
		if os.IsNotExist(err) {
			applogger.Warn("Legacy upgrade directory is absent", "variable", old.key, "path", old.source)
			continue
		}
		if err != nil {
			return err
		}
		if !info.IsDir() {
			return fmt.Errorf("%s is not a directory: %s", old.key, old.source)
		}
		if err := copyUpgradeTree(old.source, f.stage(old.name), !insidePath(f.root, old.source)); err != nil {
			return fmt.Errorf("copy %s: %w", old.key, err)
		}
	}
	return nil
}

func (f *ReleaseFiles) install() error {
	f.installFingerprints = make(map[string]string)
	for _, old := range f.old {
		source, target := f.stage(old.name), filepath.Join(f.root, old.name)
		if _, err := os.Lstat(source); os.IsNotExist(err) {
			continue
		} else if err != nil {
			return err
		}
		if err := checkMigrationTree(source); err != nil {
			return err
		}
		if err := checkMigrationTree(target); err != nil {
			return err
		}
		digest, err := fingerprintPaths(filepath.Dir(source), []string{filepath.Base(source)})
		if err != nil {
			return err
		}
		if err := os.RemoveAll(target); err != nil {
			return err
		}
		if err := os.Rename(source, target); err != nil {
			return err
		}
		f.installFingerprints[old.name] = digest
	}
	return nil
}

func copyUpgradeEntry(source, target string) error {
	return copyUpgradeTree(source, target, false)
}

func copyUpgradeTree(source, target string, allowRootMount bool) error {
	if overlapPaths(filepath.Clean(source), filepath.Clean(target)) {
		return fmt.Errorf("copy source and destination overlap: %s, %s", source, target)
	}
	info, err := os.Lstat(source)
	if err != nil {
		return err
	}
	if info.IsDir() {
		mounted, err := isDirectoryMount(source)
		if err != nil {
			return err
		}
		if mounted && !allowRootMount {
			return UpgradePathError{Issue: UpgradeIndependentMount, Path: source}
		}
		if err := os.Mkdir(target, 0700); err != nil {
			return err
		}
		entries, err := os.ReadDir(source)
		if err != nil {
			return err
		}
		for _, entry := range entries {
			if err := copyUpgradeEntry(filepath.Join(source, entry.Name()), filepath.Join(target, entry.Name())); err != nil {
				return err
			}
		}
		return os.Chmod(target, info.Mode().Perm())
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("not a regular file: %s", source)
	}
	in, err := os.Open(source)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(out, in)
	return errors.Join(copyErr, out.Chmod(info.Mode().Perm()), out.Sync(), out.Close())
}

func fingerprintPaths(root string, paths []string) (string, error) {
	sum := sha256.New()
	for _, name := range paths {
		err := filepath.WalkDir(filepath.Join(root, name), func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			rel, err := filepath.Rel(root, path)
			if err != nil {
				return err
			}
			info, err := entry.Info()
			if err != nil {
				return err
			}
			if !info.IsDir() && !info.Mode().IsRegular() {
				return fmt.Errorf("unsupported backup entry: %s", path)
			}
			fmt.Fprintf(sum, "%q %o %t\n", rel, info.Mode().Perm(), info.IsDir())
			if info.IsDir() {
				return nil
			}
			file, err := os.Open(path)
			if err != nil {
				return err
			}
			contents := sha256.New()
			_, copyErr := io.Copy(contents, file)
			if err := errors.Join(copyErr, file.Close()); err != nil {
				return err
			}
			sum.Write(contents.Sum(nil))
			return nil
		})
		if err != nil {
			return "", err
		}
	}
	return hex.EncodeToString(sum.Sum(nil)), nil
}
