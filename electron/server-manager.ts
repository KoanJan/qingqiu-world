/** Owns the packaged Go process and its startup messages. */
import { ChildProcess, execFile, spawn } from 'child_process';
import { promisify } from 'util';
import { StringDecoder } from 'node:string_decoder';
import { appendFileSync, mkdirSync } from 'node:fs';
import { join } from 'node:path';
import http from 'node:http';
import {
  getServerExecutable, getServerCwd, getProjectRoot, isDev, setServerPort,
  findFreePort, SERVER_HOST, getDataRoot, getLogRoot, getLogLevel,
} from './config';
import { parseStartupRecord } from './startup-protocol';
import { StartupErrorCode, startupReadyCode, type StartupFailure } from './startup-protocol.generated';

const execFileAsync = promisify(execFile);
const maxPortRetries = 3;
let serverProcess: ChildProcess | null = null;

export class ServerStartupError extends Error {
  constructor(readonly failure: StartupFailure) {
    super(failure.diagnostic);
  }
}

function logStderr(data: string): void {
  try {
    mkdirSync(getLogRoot(), { recursive: true });
    appendFileSync(join(getLogRoot(), 'server_stderr.log'), data);
  } catch (error) {
    console.error('[Server] Could not write startup log', error);
  }
}

export function logStartupFailure(error: unknown): void {
  const diagnostic = error instanceof Error ? error.stack ?? error.message : String(error);
  logStderr(`\n[Electron] Backend startup failed: ${diagnostic}\n`);
}

function verifyHTTP(port: number): Promise<void> {
  return new Promise((resolve, reject) => {
    const request = http.get({ host: SERVER_HOST, port, path: '/', timeout: 3000 }, response => {
      response.resume();
      if (response.statusCode === 200) resolve();
      else reject(new Error(`Backend health check returned HTTP ${response.statusCode ?? 'unknown'}`));
    });
    request.on('timeout', () => request.destroy(new Error('Backend health check timed out')));
    request.on('error', reject);
  });
}

function startProcess(port: number): Promise<void> {
  return new Promise((resolve, reject) => {
    const child = spawn(getServerExecutable(), [], {
      cwd: getServerCwd(),
      env: {
        ...process.env,
        PORT: String(port),
        DATA_ROOT: getDataRoot(),
        LOG_DIR: getLogRoot(),
        LOG_LEVEL: getLogLevel(),
        DEV_DATA_MODE: isDev() ? '1' : '0',
        DEV_REPO_ROOT: isDev() ? getProjectRoot() : '',
      },
      stdio: ['ignore', 'pipe', 'pipe'],
    });
    serverProcess = child;
    const decoder = new StringDecoder('utf8');
    let buffered = '';
    let failure: Error | undefined;
    let checking = false;
    let closed = false;
    let ready = false;

    const readLine = (line: string): void => {
      const record = parseStartupRecord(line);
      if (!record) return;
      if (record.code !== startupReadyCode) {
        failure = new ServerStartupError(record);
        return;
      }
      if (checking || closed) return;
      checking = true;
      void verifyHTTP(port).then(() => {
        if (closed) return;
        ready = true;
        resolve();
      }, (error: Error) => {
        failure = error;
        child.kill();
      });
    };

    child.stdout?.on('data', (data: Buffer) => console.log(`[Server] ${data.toString().trim()}`));
    child.stderr?.on('data', (data: Buffer) => {
      const text = decoder.write(data);
      logStderr(text);
      buffered += text;
      const lines = buffered.split('\n');
      buffered = lines.pop() ?? '';
      for (const line of lines) readLine(line);
    });
    child.once('error', (error: Error) => { failure = error; });
    child.once('close', (code, signal) => {
      closed = true;
      const tail = decoder.end();
      if (tail) logStderr(tail);
      readLine(buffered + tail);
      if (serverProcess === child) serverProcess = null;
      const detail = signal ? `Backend exited on signal ${signal}` : `Backend exited with code ${code ?? 'unknown'}`;
      logStderr(`\n[Server] ${detail}\n`);
      if (!ready) {
        reject(failure ?? new Error(detail));
      }
    });
  });
}

export async function startServer(): Promise<void> {
  if (isDev()) {
    await execFileAsync('go', [
      'run', './cmd/devbuild', '-repo', getProjectRoot(), '-output', getServerExecutable(),
    ], { cwd: getServerCwd() });
  }
  for (let attempt = 0; attempt < maxPortRetries; attempt++) {
    const port = await findFreePort();
    setServerPort(port);
    try {
      await startProcess(port);
      return;
    } catch (error) {
      if (!(error instanceof ServerStartupError) || error.failure.code !== StartupErrorCode.PortConflict
          || attempt === maxPortRetries - 1) throw error;
    }
  }
}

export function stopServer(): Promise<void> {
  const child = serverProcess;
  if (!child) return Promise.resolve();
  return new Promise((resolve) => {
    const timer = setTimeout(() => child.kill('SIGKILL'), 12000);
    child.once('close', () => {
      clearTimeout(timer);
      resolve();
    });
    child.kill(process.platform === 'win32' ? undefined : 'SIGTERM');
  });
}

export function isServerRunning(): boolean {
  return serverProcess !== null;
}
