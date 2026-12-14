package main

import (
	"fmt"
	"os"
	"path/filepath"

	"qingqiu-world-server/cmd/internal/startupprotocol"
	"qingqiu-world-server/internal/database"
	"qingqiu-world-server/internal/migration"
	"qingqiu-world-server/internal/service/embedding"
	"qingqiu-world-server/internal/service/world"
)

type startupRelease struct {
	source string
	files  *migration.ReleaseFiles
	backup *migration.UpgradeBackup
}

func prepareRelease(root string, ordinary bool) (*startupRelease, error) {
	state := &startupRelease{}
	if ordinary {
		if _, err := os.Lstat(filepath.Join(root, ".dev-data-version.json")); err == nil {
			return nil, fmt.Errorf("developer data requires restoring or rebuilding its release baseline: %s", root)
		} else if !os.IsNotExist(err) {
			return nil, err
		}
		backup, err := migration.ReadUpgradeBackup(root)
		if err != nil {
			return nil, startupFailure{startupprotocol.UpgradeBackupFailed, err}
		}
		if backup != nil {
			if err := checkOldBackend(root); err != nil {
				return nil, withStartupCode(startupprotocol.OldBackendUnverified, err)
			}
			source, err := backup.Resume()
			if err != nil {
				return nil, startupFailure{startupprotocol.UpgradeBackupFailed, err}
			}
			if source != "" {
				state.source, state.backup = source, backup
			}
		}
	}
	if state.source == "" {
		source, err := migration.ReadSourceVersion(root)
		if err != nil {
			return nil, err
		}
		state.source = source
	}
	if !migration.RequiresMigration_0_2_0(state.source) {
		return state, nil
	}
	if ordinary && state.backup == nil {
		if err := checkOldBackend(root); err != nil {
			return nil, withStartupCode(startupprotocol.OldBackendUnverified, err)
		}
	}
	files, err := migration.NewReleaseFiles(root, state.source)
	if err != nil {
		return nil, err
	}
	if err := files.ValidateUpgradePaths(); err != nil {
		return nil, startupFailure{startupprotocol.UpgradePathPreflightFailed, err}
	}
	if ordinary && state.backup == nil {
		backup, err := migration.BeginUpgradeBackup(root, state.source)
		if err != nil {
			return nil, startupFailure{startupprotocol.UpgradeBackupFailed, err}
		}
		state.backup = backup
	}
	if err := files.MakeTmpAOSRoot(); err != nil {
		return nil, err
	}
	state.files = files
	return state, nil
}

func (s *startupRelease) apply(root string, allowBlankBaseline bool) (err error) {
	// Older release callbacks report failure with panic. Keep the transaction's
	// rollback and return its diagnostic through the same startup error path.
	defer func() {
		if cause := recover(); cause != nil {
			err = fmt.Errorf("release migration: %v", cause)
		}
	}()
	policy := world.KeepTimezone
	switch {
	case s.source == "" || migration.IsResetSource(s.source):
		policy = world.InitializeTimezone
	case s.source == "0.1.0" || (allowBlankBaseline && s.files != nil):
		policy = world.FillMissingTimezone
	}
	if err := world.InitReleaseTime(root, policy); err != nil {
		return startupFailure{startupprotocol.TimezoneUnavailable, err}
	}
	migration.RunFrom(s.source, s.files)
	if s.files == nil {
		return nil
	}
	if err := migration.ValidateReleaseResult(database.DB, s.files); err != nil {
		return startupFailure{startupprotocol.UpgradeVerificationFailed, err}
	}
	if err := embedding.ValidateServingConfiguration(); err != nil {
		return startupFailure{startupprotocol.UpgradeVerificationFailed, fmt.Errorf("verify embedding configuration: %w", err)}
	}
	if s.backup != nil {
		return s.backup.Complete()
	}
	return s.files.CleanStage()
}
