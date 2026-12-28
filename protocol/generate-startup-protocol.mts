import { readFileSync, writeFileSync } from 'node:fs';

interface ErrorDefinition {
  name: string;
  code: string;
  required: string[];
  optional: string[];
}

// TypeScript emits the generator into protocol/dist.
const protocolDirectory = new URL('../', import.meta.url);
const codePattern = /^[a-z][a-z0-9_]*$/;
const quote = (value: string | string[]): string => JSON.stringify(value);
const banner = '// Code generated from protocol/startup-errors.json. DO NOT EDIT.';

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === 'object' && value !== null && !Array.isArray(value);
}

function isParameterList(value: unknown): value is string[] {
  return Array.isArray(value) && value.every(
    field => typeof field === 'string' && /^[a-z][A-Za-z0-9]*$/.test(field),
  );
}

function readCatalog(): { prefix: string; ready: string; entries: ErrorDefinition[] } {
  const source = new URL('startup-errors.json', protocolDirectory);
  const catalog: unknown = JSON.parse(readFileSync(source, 'utf8'));
  if (!isRecord(catalog) || !isRecord(catalog.errors)) {
    throw new Error('Invalid startup error catalog');
  }
  const { prefix, ready, errors } = catalog;
  if (typeof prefix !== 'string' || !prefix.endsWith(' ') || typeof ready !== 'string' || !codePattern.test(ready)) {
    throw new Error('Invalid startup message prefix or ready code');
  }
  const codes = new Set([ready]);
  const entries = Object.entries(errors).map(([name, entry]) => {
    if (!isRecord(entry) || !/^[A-Z][A-Za-z0-9]*$/.test(name) || name === 'Ready') {
      throw new Error(`Invalid startup error definition for ${name}`);
    }
    const { code, required = [], optional = [] } = entry;
    if (typeof code !== 'string' || !codePattern.test(code) || codes.has(code)) {
      throw new Error(`Invalid or duplicate startup error code for ${name}`);
    }
    if (!isParameterList(required) || !isParameterList(optional) ||
        new Set([...required, ...optional]).size !== required.length + optional.length) {
      throw new Error(`Invalid or duplicate startup error parameter for ${name}`);
    }
    codes.add(code);
    return { name, code, required, optional };
  });
  return { prefix, ready, entries };
}

const { prefix, ready, entries } = readCatalog();

function goField(field: string): string {
  return field[0].toUpperCase() + field.slice(1);
}

function goTypedRecord({ name, required, optional }: ErrorDefinition): string {
  const fields = [...required, ...optional];
  const width = Math.max(...fields.map(field => field.length)) + 1;
  const declaration = fields.map(field => `\t${goField(field).padEnd(width)}string`).join('\n');
  const requiredWidth = Math.max(0, ...required.map(field => quote(field).length)) + 2;
  const initialValues = required.map(field =>
    `\t\t${(quote(field) + ':').padEnd(requiredWidth)}params.${goField(field)},\n`
  ).join('');
  const optionalValues = optional.map(field => (
    `\tif params.${goField(field)} != "" {\n\t\tvalues[${quote(field)}] = params.${goField(field)}\n\t}\n`
  )).join('');
  return `type ${name}Params struct {
${declaration}
}

func ${name}(diagnostic string, params ${name}Params) Record {
\tvalues := map[string]string{${initialValues ? `\n${initialValues}\t` : ''}}
${optionalValues}\treturn failure(name${name}, diagnostic, values)
}
`;
}

function renderGo(): string {
  const hasParams = ({ required, optional }: ErrorDefinition) => required.length > 0 || optional.length > 0;
  const simple = entries.filter(entry => !hasParams(entry));
  const typed = entries.filter(hasParams);
  const errorCodes = simple.map(({ name }, index) => (
    `\t${name}${index === 0 ? ' ErrorCode = iota' : ''}`
  )).join('\n');
  const width = Math.max(...entries.map(({ name }) => `name${name}`.length), 'nameReady'.length) + 1;
  const names = [{ name: 'Ready', code: ready }, ...entries].map(({ name, code }) => (
    `\t${`name${name}`.padEnd(width)}= ${quote(code)}`
  )).join('\n');
  const cases = simple.filter(({ name }) => name !== 'StartupFailed').map(({ name }) => (
    `\tcase ${name}:\n\t\treturn name${name}\n`
  )).join('');
  return `${banner}

package startupprotocol

const messagePrefix = ${quote(prefix)}

// ErrorCode covers failures that only need a diagnostic.
type ErrorCode int

const (
${errorCodes}
)

const (
${names}
)

func (code ErrorCode) wireName() string {
\tswitch code {
${cases}\tdefault:
\t\treturn nameStartupFailed
\t}
}

${typed.map(goTypedRecord).join('\n')}`;
}

function renderTypeScript(): string {
  const constants = entries.map(({ name, code }) => `  ${name}: ${quote(code)},`).join('\n');
  const rules = entries.map(({ name, required, optional }) => (
    `  [StartupErrorCode.${name}]: { required: ${quote(required)}, optional: ${quote(optional)} },`
  )).join('\n');
  return `${banner}

export const startupMessagePrefix = ${quote(prefix)};
export const startupReadyCode = ${quote(ready)};

export const StartupErrorCode = {
${constants}
} as const;

export type StartupErrorCode = typeof StartupErrorCode[keyof typeof StartupErrorCode];

export const startupErrorParameters = {
${rules}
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
`;
}

const check = process.argv.includes('--check');
for (const [file, expected] of [
  ['../server/cmd/internal/startupprotocol/records_generated.go', renderGo()],
  ['../electron/startup-protocol.generated.ts', renderTypeScript()],
]) {
  const target = new URL(file, protocolDirectory);
  if (!check) {
    writeFileSync(target, expected);
  } else if (readFileSync(target, 'utf8').replaceAll('\r\n', '\n') !== expected) {
    console.error(`${file} is out of date. Run npm run generate:startup-protocol.`);
    process.exitCode = 1;
  }
}
