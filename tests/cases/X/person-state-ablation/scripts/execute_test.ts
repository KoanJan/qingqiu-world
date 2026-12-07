/** Execute one input and observe finite effects using the pinned baseline's persisted contract. */
import { readFileSync, writeFileSync } from "node:fs";
import path from "node:path";
import { httpJson, readSqlite, sha256, sleep, utcNow, writeJson } from "../../../tools.ts";
import type { IsolatedServer } from "../../../tools.ts";
import type { Arm, Protocol, Scenario } from "./case_contract.ts";
import { dbFile } from "./prepare_data.ts";
import type { Fixture } from "./prepare_data.ts";
import type { ProviderRelay, RequestRecord } from "./provider_relay.ts";
import { compatibilityPreserved } from "./provider_relay.ts";

export const EVIDENCE_TABLES = ["persons", "agent_configs", "agent_states", "sessions", "participant_sessions", "messages", "events",
  "agent_observations", "decisions", "actions", "action_effects", "works", "alarms", "cognitive_processes", "agent_event_buffers"];
export async function evidence(database: string) {
  const rows = await readSqlite(database, EVIDENCE_TABLES.map(table => ({ sql: `SELECT * FROM ${table} ORDER BY id` })));
  return Object.fromEntries(EVIDENCE_TABLES.map((table, i) => [table, rows[i]!]));
}
export function requestStage(record: RequestRecord): string {
  if (record.kind === "embedding") return "embedding";
  const body = record.request as Record<string, any> | null;
  const names = (body?.tools ?? []).map((t: any) => t.function?.name);
  const schema = body?.response_format?.json_schema?.name;
  if (schema === "PersonState" || names.includes("PersonState")) return "person-state";
  if (names.includes("decide")) return "decide";
  return schema ?? names.join(",") ?? "other";
}
export type Trial = Awaited<ReturnType<typeof capture>>;

export async function capture(server: IsolatedServer, directory: string, fixture: Fixture, protocol: Protocol,
  scenario: Scenario, arm: Arm, repetition: number, relay: ProviderRelay, phase: string, deadline: number, block = 1) {
  const database = dbFile(directory);
  const initialHash = sha256(readFileSync(database));
  if (initialHash !== fixture.fixture_sha256) throw new Error("fixture differs before startup");
  writeJson(path.join(directory, "initial.json"), { ...fixture, actual_sha256: initialHash });
  await server.start();
  const pre = await evidence(database);
  writeJson(path.join(directory, "pre_trigger.json"), pre);
  if (pre.cognitive_processes!.length !== 1 || pre.cognitive_processes![0]!.status !== 3 || pre.cognitive_processes![0]!.kind !== 2 ||
      pre.decisions!.length || pre.actions!.length || relay.records.some(r => r.phase === phase && r.kind === "llm"))
    throw new Error("startup modified the declared initial state or invoked an LLM before the probe");
  const started = Date.now();
  const beforeRequest = utcNow();
  const route = `/api/chat/send/${fixture.session_id}?` + new URLSearchParams({ message: scenario.request });
  const reply = await httpJson(server.base, "POST", route);
  if (reply.code !== 0 || !Number.isInteger(reply.data?.message_id)) throw new Error("probe message could not be submitted");
  const messageId = Number(reply.data.message_id);
  const polls: unknown[] = [];
  let settled = false;
  let stable = 0;
  let end = pre;
  while (Date.now() - started < protocol.limits.trial_seconds * 1000 && Date.now() < deadline) {
    if (server.exitCode !== null || server.signalCode !== null) throw new Error("subject exited during capture");
    end = await evidence(database);
    const trigger = end.events!.find(e => e.event_type === 1 && e.ref_id === messageId);
    const decision = end.decisions!.find(d => d.event_id === trigger?.id && d.person_id === fixture.agent_id);
    const openActions = end.actions!.filter(a => a.status === 1);
    const openWorks = end.works!.filter(w => w.status === 0);
    const buffer = end.agent_event_buffers!.filter(b => b.person_id === fixture.agent_id);
    const working = end.participant_sessions!.some(p => p.participant_id === fixture.agent_id && p.status !== 0);
    // Result events must have accepted decisions too. Own speech events are self-observations,
    // not new decision opportunities; only root and non-message outcomes participate here.
    const resultEvents = end.events!.filter(e => e.id > (trigger?.id ?? Infinity) && e.event_type !== 1);
    const pending = resultEvents.some(e => !end.decisions!.some(d => d.event_id === e.id && d.person_id === fixture.agent_id));
    const ready = !!decision && !openActions.length && !openWorks.length && !buffer.length && !working && !pending && relay.activeRequests === 0;
    polls.push({ at_utc: utcNow(), decision_id: decision?.id ?? null, open_actions: openActions.map(a => a.id),
      open_works: openWorks.map(w => w.id), buffer_count: buffer.length, pending_results: pending, provider_active: relay.activeRequests });
    stable = ready ? stable + 1 : 0;
    if (stable >= 2) { settled = true; break; }
    await sleep(500);
  }
  // Freeze before shutdown: cancellation on process exit must not become experimental evidence.
  writeJson(path.join(directory, "polls.json"), polls);
  writeJson(path.join(directory, "db_evidence.json"), end);
  const log = readFileSync(path.join(directory, "server.log"), "utf8");
  writeFileSync(path.join(directory, "server_pre_stop.log"), log);
  const states = log.split("\n").flatMap(line => {
    try { const record = JSON.parse(line); return record.msg === "Inferred person state" ? [record] : []; } catch { return []; }
  });
  const records = relay.records.filter(r => r.phase === phase);
  const stateRequests = records.filter(r => requestStage(r) === "person-state");
  const failures: string[] = [];
  const providerHost = new URL(process.env.QINGQIU_TEST_LLM_BASE_URL!).hostname.toLowerCase();
  if (records.some(r => r.kind === "llm" && !compatibilityPreserved(providerHost, r.request as Record<string, any>)))
    failures.push("transport bypassed baseline provider compatibility behavior");
  if (arm === "baseline" && (states.length !== 1 || !stateRequests.length)) failures.push("baseline inference was not successfully applied");
  if (arm === "nil-person-state" && (states.length || stateRequests.length)) failures.push("nil arm performed person-state inference");
  if (end.cognitive_processes!.length !== pre.cognitive_processes!.length) failures.push("idle cognitive activity contaminated the fixture");
  const input = end.messages!.find(m => m.id === messageId);
  if (input?.content !== scenario.request || input.person_id !== fixture.user_id) failures.push("original input provenance mismatch");
  const messages = end.messages!.filter(m => m.person_id === fixture.agent_id && m.id > fixture.last_message_id);
  for (const message of messages) {
    const effect = end.action_effects!.find(e => e.effect_type === 2 && e.effect_id === message.id);
    const action = end.actions!.find(a => a.id === effect?.action_id);
    if (!action || action.type !== 14 || !end.decisions!.some(d => d.id === action.decision_id && d.person_id === fixture.agent_id))
      failures.push("output message lacks an accepted decision/action/effect link: " + message.id);
  }
  const errors = records.filter(r => r.error || (r.status ?? 0) >= 400).map(r => ({ id: r.id, status: r.status ?? null, error: r.error ?? null }));
  const trial = {
    phase, arm, scenario: scenario.name, repetition, block, before_request_utc: beforeRequest, completed_at_utc: utcNow(),
    completion: settled ? "state-settled" : "timeout", elapsed_ms: Date.now() - started,
    fixture_sha256: initialHash, trigger_message_id: messageId, mechanical_failures: failures, provider_errors: errors,
    person_state: states, messages, decisions: end.decisions, actions: end.actions, action_effects: end.action_effects,
    db_evidence: end,
    request_counts: { llm: records.filter(r => r.kind === "llm" && r.forwarded).length,
      embedding: records.filter(r => r.kind === "embedding" && r.forwarded).length },
    requests: records.map(r => ({ id: r.id, stage: requestStage(r), status: r.status, latency_ms: r.latency_ms, forwarded: r.forwarded })),
  };
  writeJson(path.join(directory, "capture.json"), trial);
  return trial;
}
