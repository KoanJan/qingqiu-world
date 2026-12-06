/** Synthetic, frozen fixtures for the pinned schema. All writes are setup, never product effects. */
import { cpSync, existsSync, mkdirSync, readFileSync, writeFileSync } from "node:fs";
import path from "node:path";
import sqlite3 from "sqlite3";
import { freePort, httpJson, IsolatedServer, isolatedServerEnv, sha256 } from "../../../tools.ts";
import type { Protocol, Scenario } from "./case_contract.ts";
import type { ProviderRelay } from "./provider_relay.ts";

export const RELAY_TOKEN = "case-local-relay";
export const dbFile = (directory: string) => path.join(directory, "product/db/database.db");
export const worldDate = () => new Intl.DateTimeFormat("en-CA", {
  timeZone: "Asia/Shanghai", year: "numeric", month: "2-digit", day: "2-digit",
}).format(new Date());
/** Match GORM's world-local SQLite text ordering; UTC ISO dates break local-day queries. */
export const sqlTimestamp = (milliseconds: number) => new Date(milliseconds + 8 * 60 * 60 * 1000)
  .toISOString().replace("T", " ").replace("Z", "+08:00");

export async function ownedServer(binary: string, directory: string, proxy?: string) {
  mkdirSync(directory, { recursive: true });
  const port = await freePort();
  const env = isolatedServerEnv(directory, port, {
    TZ: "Asia/Shanghai", SUMMARY_WINDOW_SIZE: "50", COGNITIVE_MAX_REQUESTS: "12", FOCUSED_WORK_MAX_ITERATIONS: "12",
    ...(proxy ? { HTTP_PROXY: proxy, HTTPS_PROXY: proxy, NO_PROXY: "127.0.0.1,localhost" } : {}),
  });
  return new IsolatedServer(binary, directory, env, `http://127.0.0.1:${port}`);
}

/** Capture a real released-schema initialization with no agents and no provider calls. */
export async function initializeTemplate(binary: string, directory: string) {
  const server = await ownedServer(binary, directory);
  try {
    await server.start();
    const reply = await httpJson(server.base, "GET", "/api/version");
    if (reply.code !== 0) throw new Error("template did not initialize");
  } finally { if (server.hasProcess) await server.stop(); }
  writeFileSync(path.join(directory, "product/tz.txt"), "Asia/Shanghai");
}

/** Copy the entire stopped data root and the external migration cursor. */
export function cloneData(source: string, destination: string) {
  mkdirSync(destination, { recursive: true });
  cpSync(path.join(source, "product"), path.join(destination, "product"), { recursive: true });
  const cursor = path.join(source, "test-migrations.json");
  if (!existsSync(cursor)) throw new Error("initialized migration cursor is missing");
  cpSync(cursor, path.join(destination, "test-migrations.json"));
}

export async function seedFixture(directory: string, protocol: Protocol, scenario: Scenario, relay: ProviderRelay) {
  const db = await new Promise<sqlite3.Database>((resolve, reject) => {
    const connection = new sqlite3.Database(dbFile(directory), error => error ? reject(error) : resolve(connection));
  });
  function execute(sql: string, values: Array<string | number> = []) {
    return new Promise<number>((resolve, reject) => {
      db.run(sql, values, function(error) { error ? reject(error) : resolve(this.lastID); });
    });
  }
  const stamp = sqlTimestamp(Date.now());
  const historicalStamp = sqlTimestamp(Date.now() - 300_000);
  try {
    await execute("BEGIN IMMEDIATE");
    const userId = await execute("INSERT INTO persons (name,bio,avatar,type,status,created_at,updated_at) VALUES (?,?,'',2,1,?,?)",
      [protocol.counterpart_name, "", historicalStamp, historicalStamp]);
    const agentId = await execute("INSERT INTO persons (name,bio,avatar,type,status,created_at,updated_at) VALUES (?,?,'',1,1,?,?)",
      [protocol.subject_name, "", historicalStamp, historicalStamp]);
    const llmId = await execute("INSERT INTO llm_configs (name,model_id,base_url,api_key,created_at,updated_at) VALUES (?,?,?,?,?,?)",
      ["experiment LLM", process.env.QINGQIU_TEST_LLM_MODEL_ID!, relay.productEndpoint("llm"), RELAY_TOKEN, stamp, stamp]);
    await execute("INSERT INTO embedding_configs (name,model_id,base_url,api_key,created_at,updated_at) VALUES (?,?,?,?,?,?)",
      ["experiment embedding", process.env.QINGQIU_TEST_EMBEDDING_MODEL_ID!, relay.productEndpoint("embedding"), RELAY_TOKEN, stamp, stamp]);
    await execute("INSERT INTO agent_configs (person_id,character_settings,llm_config_id,created_at,updated_at) VALUES (?,?,?,?,?)",
      [agentId, protocol.character_settings, llmId, historicalStamp, historicalStamp]);
    await execute("INSERT INTO agent_states (person_id,energy,last_recovered_date,sleep_since,created_at,updated_at) VALUES (?,100,?,'',?,?)",
      [agentId, worldDate(), stamp, stamp]);
    // A normal ended/no-result discovery consumes today's one discovery slot. With no
    // cognitive memories, there are no routed updates. This fixes idle background activity
    // through fixture state, with no scheduler edits or disabled model features.
    await execute("INSERT INTO cognitive_processes (person_id,status,kind,outcome,epoch,created_at,updated_at) VALUES (?,3,2,3,1,?,?)",
      [agentId, stamp, stamp]);
    const sessionId = await execute("INSERT INTO sessions (title,status,created_at,updated_at) VALUES (?,1,?,?)",
      [scenario.name, historicalStamp, historicalStamp]);
    let lastMessageId = 0;
    for (const [index, item] of scenario.history.entries()) {
      const time = sqlTimestamp(Date.parse(historicalStamp) + index * 30_000);
      lastMessageId = await execute("INSERT INTO messages (session_id,person_id,content,expression_instruction,created_at,updated_at) VALUES (?,?,?,'',?,?)",
        [sessionId, item.speaker === "self" ? agentId : userId, item.content, time, time]);
      const eventId = await execute("INSERT INTO events (event_type,ref_id,payload_json,created_at) VALUES (1,?,'',?)", [lastMessageId, time]);
      await execute("INSERT INTO agent_observations (person_id,event_id,created_at,updated_at,last_accessed_at,last_scored_at) VALUES (?,?,?,?,?,?)",
        [agentId, eventId, time, time, time, time]);
    }
    for (const [personId, role] of [[userId, 1], [agentId, 2]])
      await execute("INSERT INTO participant_sessions (session_id,participant_id,role,status,last_read_message_id,last_active_at,created_at,updated_at) VALUES (?,?,?,0,?,?,?,?)",
        [sessionId, personId!, role!, lastMessageId, stamp, stamp, stamp]);
    await execute("COMMIT");
    await execute("PRAGMA wal_checkpoint(TRUNCATE)");
    return { user_id: userId, agent_id: agentId, session_id: sessionId,
      last_message_id: lastMessageId, world_date: worldDate(), fixture_sha256: sha256(readFileSync(dbFile(directory))) };
  } catch (error) {
    await execute("ROLLBACK").catch(() => {});
    throw error;
  } finally { await new Promise<void>((resolve, reject) => db.close(error => error ? reject(error) : resolve())); }
}
export type Fixture = Awaited<ReturnType<typeof seedFixture>>;
