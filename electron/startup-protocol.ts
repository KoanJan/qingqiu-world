import {
  StartupErrorCode, startupErrorParameters, startupMessagePrefix, startupReadyCode, type StartupFailure,
} from './startup-protocol.generated';

type StartupRecord = { code: typeof startupReadyCode } | StartupFailure;

function isObject(value: unknown): value is Record<string, unknown> {
  return typeof value === 'object' && value !== null && !Array.isArray(value);
}

function isErrorCode(code: string): code is StartupErrorCode {
  return Object.hasOwn(startupErrorParameters, code);
}

/** Decode one complete stderr line before the launcher acts on it. */
export function parseStartupRecord(line: string): StartupRecord | undefined {
  if (!line.startsWith(startupMessagePrefix)) return;
  let record: unknown;
  try {
    record = JSON.parse(line.slice(startupMessagePrefix.length));
  } catch {
    return;
  }
  if (!isObject(record) || typeof record.code !== 'string') return;

  const { code, diagnostic } = record;
  if (code === startupReadyCode) {
    if (record.params === undefined && diagnostic === undefined) return { code };
    return;
  }
  if (!isErrorCode(code) || typeof diagnostic !== 'string' || !diagnostic) return;
  const input = record.params === undefined ? {} : record.params;
  if (!isObject(input)) return;

  const { required, optional } = startupErrorParameters[code];
  const params: Record<string, string> = {};
  for (const field of required) {
    const value = input[field];
    if (typeof value !== 'string' || !value) return;
    params[field] = value;
  }
  for (const field of optional) {
    const value = input[field];
    if (value === undefined) continue;
    if (typeof value !== 'string' || !value) return;
    params[field] = value;
  }
  // The generated parameter rules establish the union member selected by code.
  return { code, diagnostic, params } as StartupFailure;
}
