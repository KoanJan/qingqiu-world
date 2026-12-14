import type { MessageBoxOptions } from 'electron';
import { APP_NAME } from './config';
import { ServerStartupError } from './server-manager';
import { StartupErrorCode } from './startup-protocol.generated';

const messages = {
  en: {
    startupFailed: 'Unable to start the application',
    dataPreparationFailed: 'Unable to prepare application data',
    upgradeFailed: 'Unable to upgrade application data',
    backupFailed: 'Unable to complete the upgrade backup operation',
    verificationFailed: 'Unable to verify the upgraded data',
    timezoneUnavailable: 'Unable to read a valid world time zone file',
    dataInUse: 'The application data is already in use',
    oldBackendUnverified: 'Unable to confirm that the previous application has closed',
    pathConflict: 'The upgrade data paths overlap',
    symbolicLink: 'A symbolic link is blocking the upgrade',
    independentMount: 'A separately mounted directory is blocking the upgrade',
    dataTooNew: 'This data requires a newer version of the application',
    installCompatible: (appVersion: string, minimum: string) =>
      `You have version ${appVersion} installed. Install version ${minimum} or later to open this data.`,
    closeOtherInstance: 'Close any other application using this data, then reopen the application.',
    confirmPreviousExit: 'Close any previous instance of the application and try again. If the problem persists, please report it.',
    moveLegacySource: (variable: string, path: string, relatedPath: string) =>
      `Directory configured by ${variable}\n${path}\n\nOverlapping path\n${relatedPath}\n\nPlace the files for this setting in a separate directory, update ${variable}, and try again.`,
    replaceLink: (path: string, target?: string) => [
      `Link location\n${path}`,
      target ? `Link target\n${target}` : '',
      'Keep the original contents and put them in place of the link, then try again.',
    ].filter(Boolean).join('\n\n'),
    moveMountedData: (path: string) =>
      `${path}\n\nKeep the files and make this a regular directory containing those files, then try again.`,
    reportTimezone: 'The application has stopped. Keep your existing data and report this issue.',
    reportUpgrade: 'The upgrade has stopped. Keep your data and any existing backups, then report this issue.',
    reportDataPreparation: 'Keep your existing data and report this issue.',
    retryStartup: 'Close and reopen the application. If it still fails to start, please report the issue.',
    exit: 'Quit Application',
  },
  zh: {
    startupFailed: '无法启动应用',
    dataPreparationFailed: '无法准备应用数据',
    upgradeFailed: '无法升级应用数据',
    backupFailed: '无法完成升级备份处理',
    verificationFailed: '无法验证升级后的数据',
    timezoneUnavailable: '无法读取有效的世界时区文件',
    dataInUse: '应用数据正在使用中',
    oldBackendUnverified: '无法确认先前运行的应用已退出',
    pathConflict: '升级涉及的目录相互重叠',
    symbolicLink: '符号链接阻止了升级',
    independentMount: '独立挂载的目录阻止了升级',
    dataTooNew: '打开此数据需要更高版本的应用',
    installCompatible: (appVersion: string, minimum: string) =>
      `当前应用版本为 ${appVersion}。请安装 ${minimum} 或更高版本后再打开此数据。`,
    closeOtherInstance: '请退出正在使用这些数据的其他应用，再重新打开本应用。',
    confirmPreviousExit: '请关闭先前运行的应用后重试。如果问题仍然存在，请反馈。',
    moveLegacySource: (variable: string, path: string, relatedPath: string) =>
      `${variable} 指向的目录\n${path}\n\n与此路径重叠\n${relatedPath}\n\n请将该配置对应的旧数据放在独立目录中，更新 ${variable} 后重试。`,
    replaceLink: (path: string, target?: string) => [
      `链接位置\n${path}`,
      target ? `链接目标\n${target}` : '',
      '请保留原有内容，用实际文件或目录替换该链接后重试。',
    ].filter(Boolean).join('\n\n'),
    moveMountedData: (path: string) =>
      `${path}\n\n请保留原有文件，将该位置改为包含这些文件的普通目录后重试。`,
    reportTimezone: '应用已停止启动。请保留现有数据并反馈此问题。',
    reportUpgrade: '升级已停止。请保留现有数据和已有备份，并反馈此问题。',
    reportDataPreparation: '请保留现有数据并反馈此问题。',
    retryStartup: '请退出并重新打开应用。如果仍无法启动，请反馈此问题。',
    exit: '退出应用',
  },
};

type StartupMessages = typeof messages.en;

function describeFailure(error: unknown, copy: StartupMessages): { message: string; detail: string } {
  const fallback = { message: copy.startupFailed, detail: copy.retryStartup };
  if (!(error instanceof ServerStartupError)) return fallback;

  const failure = error.failure;
  switch (failure.code) {
    case StartupErrorCode.DatabaseTooNew: {
      const { applicationVersion, databaseVersion } = failure.params;
      return { message: copy.dataTooNew, detail: copy.installCompatible(applicationVersion, databaseVersion) };
    }
    case StartupErrorCode.DataInUse:
      return { message: copy.dataInUse, detail: copy.closeOtherInstance };
    case StartupErrorCode.OldBackendUnverified:
      return { message: copy.oldBackendUnverified, detail: copy.confirmPreviousExit };
    case StartupErrorCode.UpgradePathConflict: {
      const { path, relatedPath, variable } = failure.params;
      return { message: copy.pathConflict, detail: copy.moveLegacySource(variable, path, relatedPath) };
    }
    case StartupErrorCode.UpgradeSymbolicLink:
      return { message: copy.symbolicLink, detail: copy.replaceLink(failure.params.path, failure.params.relatedPath) };
    case StartupErrorCode.UpgradeIndependentMount:
      return { message: copy.independentMount, detail: copy.moveMountedData(failure.params.path) };
    case StartupErrorCode.TimezoneUnavailable:
      return { message: copy.timezoneUnavailable, detail: copy.reportTimezone };
    case StartupErrorCode.UpgradeBackupFailed:
      return { message: copy.backupFailed, detail: copy.reportUpgrade };
    case StartupErrorCode.UpgradeVerificationFailed:
      return { message: copy.verificationFailed, detail: copy.reportUpgrade };
    case StartupErrorCode.UpgradeFailed:
      return { message: copy.upgradeFailed, detail: copy.reportUpgrade };
    case StartupErrorCode.UpgradePrepareFailed:
    case StartupErrorCode.UpgradePathPreflightFailed:
      return { message: copy.dataPreparationFailed, detail: copy.reportDataPreparation };
    case StartupErrorCode.StartupFailed:
    case StartupErrorCode.PortConflict:
      return fallback;
  }
}

export function getStartupDialogOptions(error: unknown, systemLanguages: readonly string[]): MessageBoxOptions {
  const preferredLanguage = systemLanguages
    .map(locale => locale.split(/[-_.@]/, 1)[0].toLowerCase())
    .find(language => language === 'en' || language === 'zh');
  const copy = messages[preferredLanguage ?? 'en'];
  return {
    type: 'error',
    title: APP_NAME,
    ...describeFailure(error, copy),
    buttons: [copy.exit],
    cancelId: 0,
  };
}
