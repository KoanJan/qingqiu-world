// Code generated from protocol/startup-errors.json. DO NOT EDIT.

export const startupMessagePrefix = "QINGQIU_STARTUP ";
export const startupReadyCode = "ready";

export const StartupErrorCode = {
  StartupFailed: "startup_failed",
  PortConflict: "port_conflict",
  DataInUse: "data_in_use",
  OldBackendUnverified: "old_backend_unverified",
  TimezoneUnavailable: "timezone_unavailable",
  UpgradePrepareFailed: "upgrade_prepare_failed",
  UpgradePathPreflightFailed: "upgrade_path_preflight_failed",
  UpgradeBackupFailed: "upgrade_backup_failed",
  UpgradeFailed: "upgrade_failed",
  UpgradeVerificationFailed: "upgrade_verification_failed",
  DatabaseTooNew: "database_too_new",
  UpgradePathConflict: "upgrade_path_conflict",
  UpgradeSymbolicLink: "upgrade_symbolic_link",
  UpgradeIndependentMount: "upgrade_independent_mount",
} as const;

export type StartupErrorCode = typeof StartupErrorCode[keyof typeof StartupErrorCode];

export const startupErrorParameters = {
  [StartupErrorCode.StartupFailed]: { required: [], optional: [] },
  [StartupErrorCode.PortConflict]: { required: [], optional: [] },
  [StartupErrorCode.DataInUse]: { required: [], optional: [] },
  [StartupErrorCode.OldBackendUnverified]: { required: [], optional: [] },
  [StartupErrorCode.TimezoneUnavailable]: { required: [], optional: [] },
  [StartupErrorCode.UpgradePrepareFailed]: { required: [], optional: [] },
  [StartupErrorCode.UpgradePathPreflightFailed]: { required: [], optional: [] },
  [StartupErrorCode.UpgradeBackupFailed]: { required: [], optional: [] },
  [StartupErrorCode.UpgradeFailed]: { required: [], optional: [] },
  [StartupErrorCode.UpgradeVerificationFailed]: { required: [], optional: [] },
  [StartupErrorCode.DatabaseTooNew]: { required: ["applicationVersion","databaseVersion"], optional: [] },
  [StartupErrorCode.UpgradePathConflict]: { required: ["path","relatedPath","variable"], optional: [] },
  [StartupErrorCode.UpgradeSymbolicLink]: { required: ["path"], optional: ["relatedPath"] },
  [StartupErrorCode.UpgradeIndependentMount]: { required: ["path"], optional: [] },
} as const;

type ParametersByCode = typeof startupErrorParameters;

export type StartupFailure = {
  [Code in StartupErrorCode]: {
    code: Code;
    diagnostic: string;
    params: Record<ParametersByCode[Code]['required'][number], string>
      & Partial<Record<ParametersByCode[Code]['optional'][number], string>>;
  };
}[StartupErrorCode];
