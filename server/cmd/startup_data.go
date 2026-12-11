package main

import (
	"fmt"
	"os"
	"path/filepath"

	"qingqiu-world-server/internal/config"
	"qingqiu-world-server/internal/database"
	applogger "qingqiu-world-server/internal/logger"
	"qingqiu-world-server/internal/migration"
	"qingqiu-world-server/internal/migration/dev"
	"qingqiu-world-server/internal/migration/dev/testrun"
	"qingqiu-world-server/internal/migration/dev/unreleased"
	"qingqiu-world-server/internal/service/world"

	"github.com/joho/godotenv"
)

func loadEnvironment() {
	exePath, _ := os.Executable()
	exeDir := filepath.Dir(exePath)
	envFile := filepath.Join(exeDir, ".env")
	if err := godotenv.Load(envFile); err != nil {
		fmt.Fprintf(os.Stderr, "Warning: could not load %s: %v\n", envFile, err)
	}
	if err := godotenv.Load(); err != nil {
		fmt.Fprintf(os.Stderr, "Warning: could not load .env from cwd: %v\n", err)
	}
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
func prepareData() (bool, func(), error) {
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
	if developerMode {
		unlock, err = dev.Start(buildCommit)
		if err != nil {
			return false, nil, fmt.Errorf("prepare developer data: %w", err)
		}
	}
	cleanup := unlock
	prepared := false
	defer func() {
		if !prepared {
			cleanup()
		}
	}()

	applogger.Init()
	if !releaseOnly {
		applogger.Info("Qingqiu World Server config initialized", "config", config.Get())
		applogger.Info("Starting Qingqiu World Server")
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
	if err := world.InitTime(database.DB, config.Get().DataRoot); err != nil {
		return false, nil, fmt.Errorf("initialize world time: %w", err)
	}
	migration.Run()
	if testMigrations != nil {
		if err := testMigrations.Apply(database.DB, config.Get().DataRoot); err != nil {
			return false, nil, fmt.Errorf("prepare test data: %w", err)
		}
	}
	prepared = true
	return releaseOnly, cleanup, nil
}
