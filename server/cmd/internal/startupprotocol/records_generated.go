// Code generated from protocol/startup-errors.json. DO NOT EDIT.

package startupprotocol

const messagePrefix = "QINGQIU_STARTUP "

// ErrorCode covers failures that only need a diagnostic.
type ErrorCode int

const (
	StartupFailed ErrorCode = iota
	PortConflict
	DataInUse
	OldBackendUnverified
	TimezoneUnavailable
	UpgradePrepareFailed
	UpgradePathPreflightFailed
	UpgradeBackupFailed
	UpgradeFailed
	UpgradeVerificationFailed
)

const (
	nameReady                      = "ready"
	nameStartupFailed              = "startup_failed"
	namePortConflict               = "port_conflict"
	nameDataInUse                  = "data_in_use"
	nameOldBackendUnverified       = "old_backend_unverified"
	nameTimezoneUnavailable        = "timezone_unavailable"
	nameUpgradePrepareFailed       = "upgrade_prepare_failed"
	nameUpgradePathPreflightFailed = "upgrade_path_preflight_failed"
	nameUpgradeBackupFailed        = "upgrade_backup_failed"
	nameUpgradeFailed              = "upgrade_failed"
	nameUpgradeVerificationFailed  = "upgrade_verification_failed"
	nameDatabaseTooNew             = "database_too_new"
	nameUpgradePathConflict        = "upgrade_path_conflict"
	nameUpgradeSymbolicLink        = "upgrade_symbolic_link"
	nameUpgradeIndependentMount    = "upgrade_independent_mount"
)

func (code ErrorCode) wireName() string {
	switch code {
	case PortConflict:
		return namePortConflict
	case DataInUse:
		return nameDataInUse
	case OldBackendUnverified:
		return nameOldBackendUnverified
	case TimezoneUnavailable:
		return nameTimezoneUnavailable
	case UpgradePrepareFailed:
		return nameUpgradePrepareFailed
	case UpgradePathPreflightFailed:
		return nameUpgradePathPreflightFailed
	case UpgradeBackupFailed:
		return nameUpgradeBackupFailed
	case UpgradeFailed:
		return nameUpgradeFailed
	case UpgradeVerificationFailed:
		return nameUpgradeVerificationFailed
	default:
		return nameStartupFailed
	}
}

type DatabaseTooNewParams struct {
	ApplicationVersion string
	DatabaseVersion    string
}

func DatabaseTooNew(diagnostic string, params DatabaseTooNewParams) Record {
	values := map[string]string{
		"applicationVersion": params.ApplicationVersion,
		"databaseVersion":    params.DatabaseVersion,
	}
	return failure(nameDatabaseTooNew, diagnostic, values)
}

type UpgradePathConflictParams struct {
	Path        string
	RelatedPath string
	Variable    string
}

func UpgradePathConflict(diagnostic string, params UpgradePathConflictParams) Record {
	values := map[string]string{
		"path":        params.Path,
		"relatedPath": params.RelatedPath,
		"variable":    params.Variable,
	}
	return failure(nameUpgradePathConflict, diagnostic, values)
}

type UpgradeSymbolicLinkParams struct {
	Path        string
	RelatedPath string
}

func UpgradeSymbolicLink(diagnostic string, params UpgradeSymbolicLinkParams) Record {
	values := map[string]string{
		"path": params.Path,
	}
	if params.RelatedPath != "" {
		values["relatedPath"] = params.RelatedPath
	}
	return failure(nameUpgradeSymbolicLink, diagnostic, values)
}

type UpgradeIndependentMountParams struct {
	Path string
}

func UpgradeIndependentMount(diagnostic string, params UpgradeIndependentMountParams) Record {
	values := map[string]string{
		"path": params.Path,
	}
	return failure(nameUpgradeIndependentMount, diagnostic, values)
}
