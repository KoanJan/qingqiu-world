package migration

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"qingqiu-world-server/internal/config"
)

type upgradePhase int

const (
	backupInProgress upgradePhase = iota + 1
	backupReady
	upgradeDone
)

type UpgradeBackup struct {
	root    string
	Phase   upgradePhase
	Source  string
	Target  string
	Present []string
	Digest  string
}

func ReadUpgradeBackup(root string) (*UpgradeBackup, error) {
	path := filepath.Join(root, upgradeStateName)
	if info, err := os.Lstat(path); os.IsNotExist(err) {
		return nil, nil
	} else if err != nil {
		return nil, err
	} else if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("upgrade record is not a regular file: %s", path)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	record := &UpgradeBackup{root: root}
	if err := json.Unmarshal(raw, record); err != nil {
		return nil, fmt.Errorf("read upgrade record %s: %w", path, err)
	}
	source, err := parseVersion(record.Source)
	if err != nil || versionLess(source, [3]int{0, 1, 0}) || !versionLess(source, [3]int{0, 2, 0}) || record.Target != config.AppVersion || record.Phase < backupInProgress || record.Phase > upgradeDone {
		return nil, fmt.Errorf("unrecognized upgrade record %s", path)
	}
	seen := make(map[string]bool)
	for _, name := range record.Present {
		if seen[name] || !slices.Contains(upgradeBusinessPaths[:], name) {
			return nil, fmt.Errorf("invalid backup entry %q in %s", name, path)
		}
		seen[name] = true
	}
	return record, nil
}

func (r *UpgradeBackup) save() error {
	path := filepath.Join(r.root, upgradeStateName)
	raw, err := json.Marshal(r)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(r.root, ".upgrade-record-")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, writeErr := tmp.Write(raw)
	if err := errors.Join(writeErr, tmp.Sync(), tmp.Close()); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

func BeginUpgradeBackup(root, source string) (*UpgradeBackup, error) {
	record := &UpgradeBackup{root: root, Phase: backupInProgress, Source: source, Target: config.AppVersion}
	for _, name := range []string{upgradeBackupName, upgradeStageName, upgradeStateName} {
		path := filepath.Join(root, name)
		if _, err := os.Lstat(path); err == nil {
			return nil, fmt.Errorf("unrecognized upgrade artifact: %s", path)
		} else if !os.IsNotExist(err) {
			return nil, err
		}
	}
	for _, name := range upgradeBusinessPaths {
		if _, err := os.Lstat(filepath.Join(root, name)); err == nil {
			record.Present = append(record.Present, name)
		} else if !os.IsNotExist(err) {
			return nil, err
		}
	}
	before, err := fingerprintPaths(root, record.Present)
	if err != nil {
		return nil, err
	}
	if err := record.save(); err != nil {
		return nil, err
	}
	target := filepath.Join(root, upgradeBackupName)
	if err := os.Mkdir(target, 0700); err != nil {
		return nil, err
	}
	for _, name := range record.Present {
		if err := copyUpgradeEntry(filepath.Join(root, name), filepath.Join(target, name)); err != nil {
			return nil, err
		}
	}
	after, err := fingerprintPaths(target, record.Present)
	if err != nil {
		return nil, err
	}
	if before != after {
		return nil, fmt.Errorf("backup verification failed: %s", target)
	}
	record.Digest = after
	record.Phase = backupReady
	return record, record.save()
}

// Resume restores the original snapshot or finishes the interrupted cleanup.
func (r *UpgradeBackup) Resume() (string, error) {
	switch r.Phase {
	case backupInProgress, upgradeDone:
		return "", r.cleanup()
	case backupReady:
		backup := filepath.Join(r.root, upgradeBackupName)
		if err := checkMigrationTree(backup); err != nil {
			return "", err
		}
		digest, err := fingerprintPaths(backup, r.Present)
		if err != nil {
			return "", err
		}
		if r.Digest == "" || digest != r.Digest {
			return "", fmt.Errorf("backup fingerprint mismatch: %s", backup)
		}
		if err := checkBusinessPaths(r.root); err != nil {
			return "", err
		}
		for _, name := range upgradeBusinessPaths {
			target := filepath.Join(r.root, name)
			if err := os.RemoveAll(target); err != nil {
				return "", err
			}
			if slices.Contains(r.Present, name) {
				if err := copyUpgradeEntry(filepath.Join(backup, name), target); err != nil {
					return "", err
				}
			}
		}
		actual, err := fingerprintPaths(r.root, r.Present)
		if err != nil || actual != r.Digest {
			return "", errors.Join(err, fmt.Errorf("restored data failed backup verification: %s", r.root))
		}
		if err := removeUpgradeDirectory(filepath.Join(r.root, upgradeStageName)); err != nil {
			return "", err
		}
		return r.Source, nil
	}
	return "", fmt.Errorf("unknown upgrade phase: %d", r.Phase)
}

func (r *UpgradeBackup) Complete() error {
	r.Phase = upgradeDone
	if err := r.save(); err != nil {
		return err
	}
	return r.cleanup()
}

func (r *UpgradeBackup) cleanup() error {
	for _, name := range []string{upgradeBackupName, upgradeStageName} {
		if err := removeUpgradeDirectory(filepath.Join(r.root, name)); err != nil {
			return err
		}
	}
	return os.Remove(filepath.Join(r.root, upgradeStateName))
}

func removeUpgradeDirectory(path string) error {
	if err := checkMigrationTree(path); err != nil {
		return err
	}
	return os.RemoveAll(path)
}
