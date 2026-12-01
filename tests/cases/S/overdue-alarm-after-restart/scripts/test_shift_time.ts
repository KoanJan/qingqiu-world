/** Real SQLite fixtures cover precision, checkpoint conversion and rollback without a second runtime. */
import assert from "node:assert/strict";
import { existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import os from "node:os";
import path from "node:path";
import { test } from "node:test";
import type { TestContext } from "node:test";
import sqlite3 from "sqlite3";
import { readSqlite } from "../../../tools.ts";
import { shiftProductHistory, shiftText } from "./shift_time.ts";

async function sql(file: string, command: string): Promise<void> {
  const db = await new Promise<sqlite3.Database>((resolve, reject) => {
    const instance = new sqlite3.Database(file, error => error ? reject(error) : resolve(instance));
  });
  try { await new Promise<void>((resolve, reject) => db.exec(command, error => error ? reject(error) : resolve())); }
  finally { await new Promise<void>((resolve, reject) => db.close(error => error ? reject(error) : resolve())); }
}
async function fixture(t: TestContext) {
  const data = mkdtempSync(path.join(os.tmpdir(), "qingqiu-shift-unit-"));
  t.after(() => rmSync(data, { recursive: true, force: true }));
  const product = path.join(data, "product"), db = path.join(product, "db/database.db");
  mkdirSync(path.dirname(db), { recursive: true });
  writeFileSync(path.join(data, "metadata.json"), "{}"); writeFileSync(path.join(data, "test-migrations.json"), "{}");
  await sql(db, `
    CREATE TABLE history(id INTEGER PRIMARY KEY, created_at DATETIME, content TEXT, api_key TEXT, empty_at DATETIME);
    INSERT INTO history VALUES(1,'2026-01-03 22:10:11.123456+08:00',
      '{"trigger_at":"2026-01-03T14:15:00Z","text":"2026年1月3日；1月3日；5分钟后"}',
      'secret-2026-01-03','0001-01-01T00:00:00Z');
    CREATE TABLE llm_configs(id INTEGER PRIMARY KEY, probe_checked_at INTEGER);
    INSERT INTO llm_configs VALUES(1,1795967101123);
    CREATE TABLE cognitive_processes(id INTEGER PRIMARY KEY, retry_at INTEGER);
    INSERT INTO cognitive_processes VALUES(1,1795967101),(2,0);
    CREATE TABLE memory_terms(id INTEGER PRIMARY KEY, source_kind INTEGER, source_version INTEGER);
    INSERT INTO memory_terms VALUES(1,2,1795967101123456789),(2,1,7895967101123456789);
  `);
  const checkpoint = path.join(product, "cognitive/2/1.json");
  mkdirSync(path.dirname(checkpoint), { recursive: true });
  const original = { messages: ["2026-01-03T22:10:11+08:00"], api_key: "secret-2026-01-03" };
  writeFileSync(checkpoint, JSON.stringify(original));
  return { data, product, db, checkpoint, original };
}

test("time shift: exact SQLite int64, timestamps, checkpoint dates, credentials and sentinels", async t => {
  const f = await fixture(t);
  const result = await shiftProductHistory(f.product, 5, 2026);
  const [history, llm, retries, terms] = await readSqlite(f.db, [
    { sql: "SELECT * FROM history" }, { sql: "SELECT probe_checked_at FROM llm_configs" },
    { sql: "SELECT retry_at FROM cognitive_processes ORDER BY id" },
    { sql: "SELECT CAST(source_version AS TEXT) AS version FROM memory_terms ORDER BY id" },
  ]);
  const row = history![0]!;
  assert.equal(row.id, 1);
  assert.equal(row.created_at, "2025-12-29 22:10:11.123456+08:00");
  assert.deepEqual(JSON.parse(row.content), { trigger_at: "2025-12-29T14:15:00Z", text: "2025年12月29日；12月29日；5分钟后" });
  assert.equal(row.api_key, "secret-2026-01-03"); assert.equal(row.empty_at, "0001-01-01T00:00:00Z");
  assert.equal(llm![0]!.probe_checked_at, 1795967101123 - 432000000);
  assert.deepEqual(retries!.map(r => r.retry_at), [1795967101 - 432000, 0]);
  assert.deepEqual(terms!.map(r => r.version), [(1795967101123456789n - 432000000000000n).toString(), "7895967101123456789"]);
  assert.deepEqual(JSON.parse(readFileSync(f.checkpoint, "utf8")), {
    messages: ["2025-12-29T22:10:11+08:00"], api_key: "secret-2026-01-03",
  });
  assert.ok(result.verified); assert.equal(JSON.stringify(result).includes("secret-"), false);
  await assert.rejects(shiftProductHistory(f.product, 5, 2026), /already used/);
});

test("time shift: unknown numeric timestamp rolls back earlier rows and leaves checkpoints intact", async t => {
  const f = await fixture(t);
  await sql(f.db, "CREATE TABLE z_unknown(id INTEGER PRIMARY KEY, unexpected_at INTEGER); INSERT INTO z_unknown VALUES(1,1795967101)");
  await assert.rejects(shiftProductHistory(f.product, 5, 2026), /unknown numeric timestamp/);
  const [rows] = await readSqlite(f.db, [{ sql: "SELECT created_at FROM history" }]);
  assert.equal(rows![0]!.created_at, "2026-01-03 22:10:11.123456+08:00");
  assert.deepEqual(JSON.parse(readFileSync(f.checkpoint, "utf8")), f.original);
  assert.equal(existsSync(path.join(f.data, "time_shift.json")), false);
});

test("time shift: unknown datetime is rejected without a partial conversion", async t => {
  const f = await fixture(t); await sql(f.db, "UPDATE history SET created_at='unparseable time'");
  await assert.rejects(shiftProductHistory(f.product, 5, 2026), /unrecognized datetime/);
  assert.deepEqual(JSON.parse(readFileSync(f.checkpoint, "utf8")), f.original);
});

test("time shift: checkpoint integers cannot be silently rounded by JSON parsing", async t => {
  const f = await fixture(t); writeFileSync(f.checkpoint, '{"date":"2026-01-03","id":1795967101123456789}');
  await assert.rejects(shiftProductHistory(f.product, 5, 2026), /unsafe JSON integer/);
  assert.match(readFileSync(f.checkpoint, "utf8"), /1795967101123456789/);
  const [rows] = await readSqlite(f.db, [{ sql: "SELECT created_at FROM history" }]);
  assert.equal(rows![0]!.created_at, "2026-01-03 22:10:11.123456+08:00");
});

test("time shift: calendar rollover preserves relative language and rejects invalid dates", () => {
  assert.equal(shiftText("2024/03/01 09:00Z；明天；5分钟；2024年3月1日", 5, 2024),
    "2024/02/25 09:00Z；明天；5分钟；2024年2月25日");
  assert.equal(shiftText("1月3日", 5, 2026), "12月29日");
  assert.throws(() => shiftText("2026-02-30", 5, 2026), /invalid calendar date/);
});
