package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"qingqiu-world-server/cmd/internal/startupprotocol"
	"qingqiu-world-server/internal/config"
	"qingqiu-world-server/internal/migration"
)

// buildCommit is set by the development build helper.
var buildCommit string

type startupFailure struct {
	code startupprotocol.ErrorCode
	err  error
}

func (e startupFailure) Error() string { return e.err.Error() }
func (e startupFailure) Unwrap() error { return e.err }

// withStartupCode supplies a stage-level code when the cause has no more specific code.
func withStartupCode(code startupprotocol.ErrorCode, err error) error {
	var failure startupFailure
	if errors.As(err, &failure) {
		return err
	}
	return startupFailure{code, err}
}

func main() {
	if err := run(); err != nil {
		_ = startupprotocol.Write(os.Stderr, startupErrorRecord(err))
		os.Exit(1)
	}
}

func startupErrorRecord(err error) startupprotocol.Record {
	diagnostic := err.Error()
	var newer migration.NewerDatabaseError
	var path migration.UpgradePathError
	var failure startupFailure
	switch {
	case errors.As(err, &newer):
		return startupprotocol.DatabaseTooNew(diagnostic, startupprotocol.DatabaseTooNewParams{
			ApplicationVersion: newer.Application,
			DatabaseVersion:    newer.Source,
		})
	case errors.Is(err, migration.ErrDataInUse):
		return startupprotocol.Failure(startupprotocol.DataInUse, diagnostic)
	case errors.As(err, &failure):
		// Paths inside a failed backup stay diagnostic so the user keeps the snapshot intact.
		if failure.code == startupprotocol.UpgradePathPreflightFailed && errors.As(err, &path) {
			switch path.Issue {
			case migration.UpgradePathConflict:
				return startupprotocol.UpgradePathConflict(diagnostic, startupprotocol.UpgradePathConflictParams{
					Path: path.Path, RelatedPath: path.RelatedPath, Variable: path.Variable,
				})
			case migration.UpgradeSymbolicLink:
				return startupprotocol.UpgradeSymbolicLink(diagnostic, startupprotocol.UpgradeSymbolicLinkParams{
					Path: path.Path, RelatedPath: path.RelatedPath,
				})
			case migration.UpgradeIndependentMount:
				return startupprotocol.UpgradeIndependentMount(diagnostic, startupprotocol.UpgradeIndependentMountParams{Path: path.Path})
			}
		}
		return startupprotocol.Failure(failure.code, diagnostic)
	default:
		return startupprotocol.Failure(startupprotocol.StartupFailed, diagnostic)
	}
}

func run() (err error) {
	defer func() {
		if cause := recover(); cause != nil {
			err = fmt.Errorf("server startup: %v", cause)
		}
	}()
	envWarnings := loadEnvironment()
	config.Init()
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	releaseOnly, cleanup, err := prepareData(envWarnings)
	if err != nil {
		return err
	}
	defer cleanup()
	if releaseOnly || ctx.Err() != nil {
		return nil
	}
	return runApplication(ctx)
}
