package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"qingqiu-world-server/cmd/internal/startupprotocol"
	"qingqiu-world-server/internal/config"
	"qingqiu-world-server/internal/database"
	applogger "qingqiu-world-server/internal/logger"
	"qingqiu-world-server/internal/migration"
	"qingqiu-world-server/internal/migration/dev"
	"qingqiu-world-server/internal/migration/dev/testrun"
	"qingqiu-world-server/internal/migration/dev/unreleased"

	"github.com/joho/godotenv"
)

func loadEnvironment() []error {
	envFiles := []string{".env"}
	if exePath, err := os.Executable(); err == nil {
		envFile := filepath.Join(filepath.Dir(exePath), ".env")
		envFiles[0] = envFile
		if cwdEnv, err := filepath.Abs(".env"); err != nil || cwdEnv != envFile {
			envFiles = append(envFiles, ".env")
		}
	}
	var warnings []error
	for _, envFile := range envFiles {
		err := godotenv.Load(envFile)
		if err == nil {
			continue
		}
		var pathErr *os.PathError
		if !errors.As(err, &pathErr) {
			// Parser errors may include the contents of the environment file.
			err = fmt.Errorf("invalid syntax in %s", envFile)
		}
		warnings = append(warnings, err)
	}
	return warnings
}

// releaseOnlyMode reports whether this process was launched by the release
// promoter to run release migrations on a staged copy. The switch is not a user
// feature: a build that still registers development steps is a development
// build, so it refuses to run release migrations directly on developer data
// even when RELEASE_MIGRATION_ONLY is present in the environment or .env.
func releaseOnlyMode() bool {
	if os.Getenv("RELEASE_MIGRATION_ONLY") != "1" {
		return false
	}
	if len(unreleased.Registered()) > 0 {
		panic("RELEASE_MIGRATION_ONLY is reserved for released builds; this build registers development steps")
	}
	return true
}

// prepareTestMigrations selects the isolated test path before either release
// execution or developer data management can write to the data directory.
func prepareTestMigrations() (*testrun.Runner, error) {
	if os.Getenv("TEST_DATA_MODE") != "1" {
		return nil, nil
	}
	if os.Getenv("DEV_DATA_MODE") == "1" || os.Getenv("RELEASE_MIGRATION_ONLY") == "1" {
		return nil, fmt.Errorf("TEST_DATA_MODE cannot be combined with DEV_DATA_MODE or RELEASE_MIGRATION_ONLY")
	}
	return testrun.Open(os.Getenv("TEST_MIGRATION_STATE_PATH"), config.Get().DataRoot)
}

// prepareData validates the startup mode before opening product data. The
// returned cleanup releases the database before relinquishing the dataset lock.
func prepareData(envWarnings []error) (bool, func(), error) {
	if err := migration.ValidateReleaseChain(); err != nil {
		return false, nil, fmt.Errorf("invalid release migration chain: %w", err)
	}
	testMigrations, err := prepareTestMigrations()
	if err != nil {
		return false, nil, fmt.Errorf("prepare test data: %w", err)
	}
	releaseOnly := releaseOnlyMode()
	developerMode := os.Getenv("DEV_DATA_MODE") == "1"
	if releaseOnly && developerMode {
		return false, nil, fmt.Errorf("RELEASE_MIGRATION_ONLY cannot be combined with DEV_DATA_MODE")
	}
	if !releaseOnly && testMigrations == nil && !developerMode && len(unreleased.Registered()) > 0 {
		return false, nil, fmt.Errorf("unreleased server build requires explicit developer data mode")
	}

	unlock := func() {}
	ordinary := !developerMode && !releaseOnly && testMigrations == nil
	root := config.Get().DataRoot
	if developerMode {
		unlock, err = dev.Start(buildCommit)
	} else if ordinary {
		unlock, err = migration.LockData(root)
	}
	if err != nil {
		return false, nil, fmt.Errorf("acquire data directory: %w", err)
	}
	cleanup := unlock
	prepared := false
	defer func() {
		if !prepared {
			cleanup()
		}
	}()

	applogger.Init()
	for _, warning := range envWarnings {
		applogger.Warn("Could not load .env", "error", warning)
	}
	release, err := prepareRelease(root, ordinary)
	if err != nil {
		return false, nil, withStartupCode(startupprotocol.UpgradePrepareFailed, fmt.Errorf("prepare release data: %w", err))
	}
	database.Init()
	sqlDB, err := database.DB.DB()
	if err != nil {
		return false, nil, fmt.Errorf("obtain product database connection: %w", err)
	}
	cleanup = func() {
		defer unlock()
		if err := sqlDB.Close(); err != nil {
			applogger.Error("Close product database", "error", err)
		}
	}
	if err := release.apply(root, releaseOnly && os.Getenv("RELEASE_BLANK_BASELINE") == "1"); err != nil {
		if release.files != nil {
			err = withStartupCode(startupprotocol.UpgradeFailed, err)
		}
		return false, nil, err
	}
	if testMigrations != nil {
		if err := testMigrations.Apply(database.DB, config.Get().DataRoot); err != nil {
			return false, nil, fmt.Errorf("prepare test data: %w", err)
		}
	}
	prepared = true
	return releaseOnly, cleanup, nil
}
