/** Case-owned SQLite/checkpoint time conversion; the caller has stopped its isolated process. */
import {
  existsSync, lstatSync, mkdirSync, readFileSync, readdirSync, realpathSync, writeFileSync,
} from "node:fs";
import path from "node:path";
import sqlite3 from "sqlite3";
import { inside, sha256 } from "../../../tools.ts";
import type { DateChange, ShiftManifest } from "./shift_history.ts";

const SECONDS_PER_DAY = 86400;
const MILLISECONDS_PER_DAY = 86400_000;
const EVENT_SOURCE_KIND = 1; // Event source versions are hashes, not timestamps.
const TIMESTAMP_SOURCE_KINDS = new Set([2, 3, 4]); // Action, Work, Focus handoff.
const SECRET_COLUMN = /api_key|password|secret|token|base_url/i;
const MEMORY_TABLES = new Set(["daily_memories", "cognitive_memories", "cognitive_memory_versions",
  "entity_profiles", "memos", "memory_terms", "agent_biographies"]);
const DATE = /(?<!\d)(?:(?<year>\d{4})(?<sep>[-/年])(?<month>\d{1,2})(?<msep>[-/月])(?<day>\d{1,2})(?<suffix>日)?(?!\d)|(?<!年)(?<bare_month>\d{1,2})月(?<bare_day>\d{1,2})日)/gu;
type Value = string | number | Buffer | null;
type Row = Record<string, Value>;
type Column = { name: string; type: string };
type StagedFile = { file: string; original: string; shifted: string };

/** Only discovered identifiers are interpolated; all values remain bound parameters. */
const quote = (name: string) => '"' + name.replaceAll('"', '""') + '"';
function all<T>(db: sqlite3.Database, sql: string, params: unknown[] = []): Promise<T[]> {
  return new Promise((resolve, reject) => db.all(sql, params, (err, rows) => err ? reject(err) : resolve(rows as T[])));
}
function run(db: sqlite3.Database, sql: string, params: unknown[] = []): Promise<void> {
  return new Promise((resolve, reject) => db.run(sql, params, err => err ? reject(err) : resolve()));
}
function exec(db: sqlite3.Database, sql: string): Promise<void> {
  return new Promise((resolve, reject) => db.exec(sql, err => err ? reject(err) : resolve()));
}

/** Replace dates once, preserving clock times, fractional seconds, offsets and relative language. */
export function shiftText(text: string, days: number, anchorYear: number): string {
  return text.replace(DATE, (...args: unknown[]) => {
    const g = args.at(-1) as Record<string, string | undefined>;
    const year = g.year ? Number(g.year) : anchorYear;
    if (year <= 1) return String(args[0]); // Go's zero-time sentinel.
    const month = g.month ?? g.bare_month!, day = g.day ?? g.bare_day!;
    const date = new Date(Date.UTC(year, Number(month) - 1, Number(day)));
    if (date.getUTCFullYear() !== year || date.getUTCMonth() + 1 !== Number(month) || date.getUTCDate() !== Number(day))
      throw new Error("invalid calendar date in fixture");
    date.setUTCDate(date.getUTCDate() - days);
    const y = date.getUTCFullYear(), m = date.getUTCMonth() + 1, d = date.getUTCDate();
    if (!g.year) return `${m}月${d}日`;
    if (g.sep === "年") return `${y}年${m}月${d}日`;
    return `${String(y).padStart(4, "0")}${g.sep}${String(m).padStart(month.length, "0")}${g.msep}${String(d).padStart(day.length, "0")}`;
  });
}
function textChange(before: string, after: string) {
  return { kind: "text_dates" as const, before_dates: [...before.matchAll(DATE)].map(m => m[0]),
    after_dates: [...after.matchAll(DATE)].map(m => m[0]), before_sha256: sha256(before), after_sha256: sha256(after) };
}
function shiftJson(value: unknown, days: number, year: number, key = ""): unknown {
  if (SECRET_COLUMN.test(key)) return value;
  if (typeof value === "string") return shiftText(value, days, year);
  if (Array.isArray(value)) return value.map(v => shiftJson(v, days, year));
  if (value !== null && typeof value === "object")
    return Object.fromEntries(Object.entries(value).map(([k, v]) => [k, shiftJson(v, days, year, k)]));
  return value;
}

/** Inspect every checkpoint before changing either storage boundary. */
function stageCheckpoints(product: string, days: number, year: number): StagedFile[] {
  const staged: StagedFile[] = [];
  const visit = (directory: string) => {
    if (lstatSync(directory).isSymbolicLink()) throw new Error("checkpoint directory must not be a symlink");
    for (const entry of readdirSync(directory, { withFileTypes: true })) {
      const file = path.join(directory, entry.name);
      if (entry.isSymbolicLink() || !inside(realpathSync(file), product)) throw new Error("checkpoint escapes isolated product");
      if (entry.isDirectory()) visit(file);
      else if (entry.isFile() && entry.name.endsWith(".json")) {
        const original = readFileSync(file, "utf8");
        const parsed: unknown = JSON.parse(original, (_key, value: unknown) => {
          if (typeof value === "number" && Number.isInteger(value) && !Number.isSafeInteger(value))
            throw new Error("unsafe JSON integer in checkpoint; refusing lossy rewrite");
          return value;
        });
        const shifted = shiftJson(parsed, days, year);
        if (JSON.stringify(parsed) !== JSON.stringify(shifted))
          staged.push({ file, original, shifted: JSON.stringify(shifted, null, 2) + "\n" });
      }
    }
  };
  const cognitive = path.join(product, "cognitive");
  if (existsSync(cognitive)) visit(cognitive);
  return staged;
}

/** Decode INTEGER cells as decimal text so the sqlite3 driver never rounds int64 values. */
function projection(columns: Column[]): string {
  return ['CAST(rowid AS TEXT) AS fixture_rowid', ...columns.flatMap((c, i) => [
    `typeof(${quote(c.name)}) AS type_${i}`,
    `CASE WHEN typeof(${quote(c.name)})='integer' THEN CAST(${quote(c.name)} AS TEXT) ELSE ${quote(c.name)} END AS value_${i}`,
  ])].join(",");
}
function integerScale(table: string, column: string, row: Row, columns: Column[]): bigint | null {
  if (table === "llm_configs" && column === "probe_checked_at") return 1000n;
  if (table === "cognitive_processes" && column === "retry_at") return 1n;
  if (table === "memory_terms" && column === "source_version") {
    const kind = Number(row[`value_${columns.findIndex(c => c.name === "source_kind")}`]);
    if (TIMESTAMP_SOURCE_KINDS.has(kind)) return 1_000_000_000n;
    if (kind !== EVENT_SOURCE_KIND) throw new Error("unknown memory term source kind");
  }
  return null;
}

/** Mutate only a prepared run-owned product; SQLite and checkpoint writes roll back together on error. */
export async function shiftProductHistory(productRoot: string, days: number, anchorYear = new Date().getFullYear()): Promise<ShiftManifest> {
  if (!Number.isSafeInteger(days) || days <= 0 || !Number.isSafeInteger(days * MILLISECONDS_PER_DAY))
    throw new Error("shift days must be a positive safe integer");
  if (lstatSync(productRoot).isSymbolicLink()) throw new Error("product must not be a symlink");
  const product = realpathSync(productRoot), data = path.dirname(product);
  const dbPath = path.join(product, "db/database.db"), manifestPath = path.join(data, "time_shift.json");
  if (path.basename(product) !== "product" || !existsSync(path.join(data, "metadata.json")) ||
      !existsSync(path.join(data, "test-migrations.json")) || lstatSync(dbPath).isSymbolicLink() || !inside(realpathSync(dbPath), product))
    throw new Error("time shift requires a prepared isolated test run");
  const backup = path.join(product, "fixture-snapshots/before-time-shift.db");
  if (existsSync(backup)) throw new Error("fixture was already used; start a new run");
  const staged = stageCheckpoints(product, days, anchorYear);
  mkdirSync(path.dirname(backup), { recursive: true });
  const db = await new Promise<sqlite3.Database>((resolve, reject) => {
    const connection = new sqlite3.Database(dbPath, sqlite3.OPEN_READWRITE, err => err ? reject(err) : resolve(connection));
  });
  const changes: DateChange[] = [], inventory: Array<{ table: string; count: number; columns: Column[] }> = [];
  const memory: Array<{ table: string; count: number }> = [];
  let transaction = false, filesStarted = false;
  try {
    await exec(db, "PRAGMA wal_checkpoint(TRUNCATE)");
    await run(db, "VACUUM INTO ?", [backup]);
    const tables = await all<{ name: string; sql: string }>(db,
      "SELECT name,sql FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%' ORDER BY name");
    await exec(db, "BEGIN IMMEDIATE"); transaction = true;
    for (const table of tables) {
      if (/VIRTUAL TABLE/i.test(table.sql ?? "")) throw new Error("virtual table needs explicit fixture handling: " + table.name);
      const columns = await all<Column>(db, `PRAGMA table_info(${quote(table.name)})`);
      const select = projection(columns), rows = await all<Row>(db, `SELECT ${select} FROM ${quote(table.name)}`);
      inventory.push({ table: table.name, count: rows.length, columns: columns.map(c => ({ name: c.name, type: c.type })) });
      if (MEMORY_TABLES.has(table.name)) memory.push({ table: table.name, count: rows.length });
      for (const row of rows) {
        const rowid = Number(row.fixture_rowid);
        if (!Number.isSafeInteger(rowid)) throw new Error("unsafe fixture row ID");
        const updates: Array<{ index: number; value: string; integer: boolean }> = [];
        for (const [i, column] of columns.entries()) {
          const old = row[`value_${i}`], storage = row[`type_${i}`];
          if (SECRET_COLUMN.test(column.name) || old === null) continue;
          let change: Omit<DateChange, "table" | "rowid" | "column"> | null = null, value = "", integer = false;
          if (storage === "text") {
            value = shiftText(String(old), days, anchorYear);
            if (value !== old) change = textChange(String(old), value);
            else if (old && column.type.toLowerCase() === "datetime" && !String(old).startsWith("0001-"))
              throw new Error(`unrecognized datetime: ${table.name}.${column.name}`);
          } else if (storage === "integer" && old !== "0") {
            const scale = integerScale(table.name, column.name, row, columns);
            if (scale !== null) {
              value = (BigInt(String(old)) - BigInt(days) * BigInt(SECONDS_PER_DAY) * scale).toString(); integer = true;
              change = { kind: "unix_timestamp", before: String(old), after: value, units_per_second: scale.toString() };
            } else if (column.name.endsWith("_at") || column.name.includes("timestamp"))
              throw new Error(`unknown numeric timestamp: ${table.name}.${column.name}`);
          } else if (old && storage !== "integer" && (column.name.endsWith("_at") || column.name.includes("timestamp")))
            throw new Error(`unsupported timestamp storage: ${table.name}.${column.name}`);
          if (change) {
            updates.push({ index: i, value, integer });
            changes.push({ table: table.name, rowid, column: column.name, ...change });
          }
        }
        if (updates.length) {
          await run(db, `UPDATE ${quote(table.name)} SET ` + updates.map(u =>
            `${quote(columns[u.index]!.name)}=${u.integer ? "CAST(? AS INTEGER)" : "?"}`).join(",") + " WHERE rowid=CAST(? AS INTEGER)",
          [...updates.map(u => u.value), row.fixture_rowid]);
          const [stored] = await all<Row>(db, `SELECT ${select} FROM ${quote(table.name)} WHERE rowid=CAST(? AS INTEGER)`, [row.fixture_rowid]);
          if (!stored || updates.some(u => stored[`value_${u.index}`] !== u.value ||
              stored[`type_${u.index}`] !== (u.integer ? "integer" : "text")))
            throw new Error("fixture write verification failed");
        }
      }
    }
    filesStarted = true;
    for (const f of staged) writeFileSync(f.file, f.shifted);
    await exec(db, "COMMIT"); transaction = false;
  } catch (error) {
    if (transaction) await exec(db, "ROLLBACK");
    if (filesStarted) for (const f of staged) writeFileSync(f.file, f.original);
    throw error;
  } finally {
    await new Promise<void>((resolve, reject) => db.close(err => err ? reject(err) : resolve()));
  }
  const manifest: ShiftManifest = { anchor_year: anchorYear, days, delta_seconds: days * SECONDS_PER_DAY,
    verified: true, changed_cells: changes.length, inventory, changes, memory_inventory_before_shift: memory,
    checkpoint_changes: staged.map(f => ({ path: path.relative(product, f.file), ...textChange(f.original, f.shifted) })),
    limitations: ["Relative language, clock times, IDs, counters, content hashes, durations, zero-time sentinels and binary vectors are retained.",
      "Recognizes ISO/slash/Chinese dates and yearless Chinese month/day; other natural-language dates require review."] };
  writeFileSync(manifestPath, JSON.stringify(manifest, null, 2) + "\n");
  return manifest;
}
