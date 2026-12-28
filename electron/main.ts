/**
 * Electron main process entry point.
 *
 * Manages the application lifecycle:
 * 1. Shows splash screen on app ready
 * 2. Spawns the Go backend server in background
 * 3. Loads the main window after the backend passes its health check
 * 4. Handles IPC from renderer (preload bridge)
 * 5. Graceful shutdown of server on quit
 */

import { app, BrowserWindow, ipcMain, globalShortcut, shell, dialog } from 'electron';
import path from 'path';
import { logStartupFailure, startServer, stopServer } from './server-manager';
import { isDev, getWebDistPath, getServerPort, APP_NAME, checkPreReleaseDataReset } from './config';
import { getStartupDialogOptions } from './startup-dialog';

let mainWindow: BrowserWindow | null = null;
let splashWindow: BrowserWindow | null = null;

function createSplashWindow(): BrowserWindow {
  splashWindow = new BrowserWindow({
    width: 400,
    height: 280,
    frame: false,
    resizable: false,
    transparent: true,
    center: true,
    show: false,
    webPreferences: {
      nodeIntegration: false,
      contextIsolation: true,
    },
  });

  const splashPath = path.join(__dirname, 'splash.html');
  splashWindow.loadFile(splashPath);

  splashWindow.once('ready-to-show', () => {
    splashWindow?.show();
  });

  splashWindow.on('closed', () => {
    splashWindow = null;
  });

  return splashWindow;
}

function createMainWindow(): void {
  const isMac = process.platform === 'darwin';

  const window = new BrowserWindow({
    width: 1200,
    height: 800,
    minWidth: 800,
    minHeight: 600,
    title: APP_NAME,
    titleBarStyle: 'hidden',
    titleBarOverlay: {
      height: 38,
      color: '#f9fafb',
      symbolColor: '#6b7280',
    },
    show: false,
    webPreferences: {
      nodeIntegration: false,
      contextIsolation: true,
      preload: path.join(__dirname, 'preload.js'),
    },
  });
  mainWindow = window;

  window.webContents.once('did-finish-load', () => {
    if (quitting || window.isDestroyed()) return;
    window.webContents.send('backend-status', 'ready');
    if (splashWindow && !splashWindow.isDestroyed()) splashWindow.close();
    window.show();
  });

  window.on('closed', () => {
    mainWindow = null;
  });

  const webPath = getWebDistPath();
  console.log('[Main] Loading web from path:', webPath, 'isDev:', isDev());
  if (isDev()) {
    window.loadURL(webPath);
  } else {
    window.loadFile(webPath);
  }

  globalShortcut.register('CommandOrControl+Shift+I', () => {
    mainWindow?.webContents.toggleDevTools();
  });
}

let serverReady = false;
let quitting = false;

const ownsInstance = app.requestSingleInstanceLock();
if (!ownsInstance) app.quit();
app.on('second-instance', () => {
  (splashWindow ?? mainWindow)?.focus();
});

app.on('ready', () => {
  if (!ownsInstance) return;
  // For 0.0.x pre-release versions, wipe data on version change
  checkPreReleaseDataReset();

  ipcMain.handle('get-server-port', () => {
    const port = getServerPort();
    console.log('[IPC] get-server-port called, returning:', port);
    return port;
  });
  ipcMain.handle('get-app-version', () => app.getVersion());
  ipcMain.handle('is-packaged', () => app.isPackaged);
  ipcMain.handle('get-platform', () => process.platform);
  ipcMain.handle('open-path', async (_event, filePath: string) => {
    return await shell.openPath(filePath);
  });

  createSplashWindow();

  startServer()
    .then(() => {
      if (quitting) return;
      console.log('Server started successfully');
      serverReady = true;
      createMainWindow();
    })
    .catch(async (err: unknown) => {
      logStartupFailure(err);
      const options = getStartupDialogOptions(err, app.getPreferredSystemLanguages());
      if (splashWindow && !splashWindow.isDestroyed()) {
        await dialog.showMessageBox(splashWindow, options);
      } else {
        await dialog.showMessageBox(options);
      }
      app.quit();
    });
});

app.on('window-all-closed', () => app.quit());

app.on('before-quit', (event) => {
  globalShortcut.unregisterAll();
  if (quitting) return;
  event.preventDefault();
  quitting = true;
  void stopServer().finally(() => app.quit());
});

app.on('activate', () => {
  if (serverReady && !quitting && mainWindow === null) createMainWindow();
});
