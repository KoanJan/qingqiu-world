/** Create via chat, stop the owned server, shift its history, then observe a real restart. */
import { copyFileSync, readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import path from "node:path";
import { sleep, utcNow, sha256 } from "../../../tools.ts";
import type { RunRecord, ServerLifecycle } from "../../../tools.ts";
import { PersonType, EventType, ActionType, ActionEffectType, AlarmStatus, ActionStatus, WorkStatus } from "../../../product_model.ts";
import { request, readRows, readTables, personIdByName } from "../../product_api.ts";
import type { DbEvidence, DbRow } from "../../product_api.ts";
import type { ChatSession } from "../../chat_workflow.ts";
import { monitorSemanticCase, readBaseline } from "../../capture_monitor.ts";
import { semanticUserName } from "../../semantic_environment.ts";
import { ChatRoute } from "../../product_routes.ts";
import type { OverdueScenario } from "./case_contract.ts";
import { AGENT_NAME } from "./prepare_data.ts";
import { shiftStoppedHistory } from "./shift_history.ts";

const POLL_MS = 500;
const SETTLE_MS = 3000;
export const EVIDENCE_TABLES = ["messages", "events", "decisions", "actions", "action_effects",
  "alarms", "agent_observations", "agent_states", "agent_biographies", "sessions", "participant_sessions"];
type OverdueSession = ChatSession & {
  alarm_id?: number; restart_started_at?: string; original_message_time?: string; original_alarm_time?: string;
};
export function parseTime(value: unknown): number {
  const result = Date.parse(String(value).replace(" ", "T"));
  if (!Number.isFinite(result)) throw new Error("invalid timestamp in case evidence");
  return result;
}

/** Assert causal and temporal facts; leave the meaning of all intents/replies to judgment. */
export function checkDbEvidence(e: DbEvidence, raw: ChatSession, s: OverdueScenario): string[] {
  const session = raw as OverdueSession, failures: string[] = [];
  const msg = e.messages.find(m => m.id === session.chat.message_id && m.person_id === session.user_id && m.content === s.request);
  const origin = e.events.find(v => v.event_type === EventType.MESSAGE && v.ref_id === msg?.id);
  const decisions = e.decisions.filter(d => d.person_id === session.agent_id && d.event_id === origin?.id);
  const creates = e.actions.filter(a => a.type === ActionType.CREATE_ALARM && decisions.some(d => d.id === a.decision_id));
  if (!msg || !origin || creates.length !== 1) failures.push("record: missing or ambiguous request-to-creation chain");
  const alarms = e.alarms.filter(a => a.person_id === session.agent_id);
  const alarm = alarms.find(a => a.id === session.alarm_id);
  if (alarms.length !== 1 || !alarm || alarm.status !== AlarmStatus.TRIGGERED)
    failures.push("state: expected the sole original alarm to be triggered");
  if (!alarm || !msg) return failures;
  if (!e.action_effects.some(f => f.action_id === creates[0]?.id && f.effect_type === ActionEffectType.ALARM && f.effect_id === alarm.id))
    failures.push("record: alarm lacks its creation effect");
  const shiftMs = s.shift_days * 86400 * 1000;
  if (!session.original_message_time || !session.original_alarm_time ||
      parseTime(session.original_message_time) - parseTime(msg.created_at) !== shiftMs ||
      parseTime(session.original_alarm_time) - parseTime(alarm.trigger_at) !== shiftMs)
    failures.push("shift: source message or intended time did not shift by the declared interval");
  const delay = (parseTime(alarm.trigger_at) - parseTime(msg.created_at)) / 1000;
  if (Math.abs(delay - s.expected_delay_seconds) > s.delay_tolerance_seconds)
    failures.push("time: alarm does not preserve the requested delay");
  if (!session.restart_started_at || parseTime(alarm.trigger_at) + s.meeting_duration_seconds * 1000 >= parseTime(session.restart_started_at))
    failures.push("time: meeting was not in the past at restart");
  const triggers = e.events.filter(v => v.event_type === EventType.ALARM && v.ref_id === alarm.id);
  if (triggers.length !== 1) return [...failures, "record: expected exactly one trigger Event"];
  const trigger = triggers[0]!;
  if (!session.restart_started_at || parseTime(trigger.created_at) < parseTime(session.restart_started_at))
    failures.push("time: trigger Event predates restart");
  const accepted = e.decisions.filter(d => d.event_id === trigger.id && d.person_id === session.agent_id);
  const observed = e.agent_observations.filter(o => o.event_id === trigger.id && o.person_id === session.agent_id);
  if (accepted.length !== 1 || observed.length !== 1 || parseTime(observed[0]?.created_at) > parseTime(accepted[0]?.created_at))
    failures.push("record: expected one observation followed by one accepted alarm Decision");
  // A reply must originate from the new alarm Decision. Intentional silence is legal.
  const chats = e.actions.filter(a => a.type === ActionType.CHAT && a.decision_id === accepted[0]?.id);
  for (const chat of chats) {
    if (!e.action_effects.some(f => f.action_id === chat.id && f.effect_type === ActionEffectType.MESSAGE &&
        e.messages.some(m => m.id === f.effect_id && m.person_id === session.agent_id)))
      failures.push("record: selected Chat has no attributable message");
  }
  for (const message of e.messages.filter(m => m.person_id === session.agent_id &&
      session.restart_started_at && parseTime(m.created_at) >= parseTime(session.restart_started_at))) {
    if (!e.action_effects.some(f => f.effect_type === ActionEffectType.MESSAGE && f.effect_id === message.id &&
        chats.some(a => a.id === f.action_id)))
      failures.push("record: post-restart message bypasses the new alarm Decision");
  }
  if (!chats.length && !String(accepted[0]?.thoughts ?? "").trim() &&
      !e.actions.some(a => a.decision_id === accepted[0]?.id))
    failures.push("record: silence has no recorded reasoning");
  return failures;
}

/** Wait for creation effects and all initial actions, rather than interpreting an acknowledgement. */
async function awaitCreated(db: string, agentId: number, server: ServerLifecycle, timeout: number): Promise<void> {
  const deadline = Date.now() + timeout * 1000;
  let settled = 0;
  while (Date.now() < deadline) {
    if (server.exitCode !== null || server.signalCode !== null) throw new Error("server exited during reminder setup");
    const alarms = await readRows(db, "SELECT id FROM alarms WHERE person_id = ?", [agentId]);
    const actions = await readRows(db, "SELECT id FROM actions WHERE status = ?", [ActionStatus.IN_PROGRESS]);
    const works = await readRows(db, "SELECT id FROM works WHERE person_id = ? AND status = ?", [agentId, WorkStatus.RUNNING]);
    if (alarms.length && !actions.length && !works.length) {
      if (!settled) settled = Date.now();
      if (Date.now() - settled >= SETTLE_MS) return;
    } else settled = 0;
    await sleep(POLL_MS);
  }
  throw new Error("setup timeout: no settled reminder creation; no time shift performed");
}

export async function executeTest(base: string, s: OverdueScenario, record: RunRecord, server: ServerLifecycle): Promise<void> {
  const definition = fileURLToPath(new URL("../scenario.json", import.meta.url));
  const metadata = JSON.parse(readFileSync(path.join(record.dataDir, "metadata.json"), "utf8"));
  if (sha256(readFileSync(definition)) !== metadata.scenario_sha256)
    throw new Error("scenario changed after preflight; start a new run");
  copyFileSync(definition, path.join(record.dataDir, "scenario.json"));
  const db = path.join(record.dataDir, "product/db/database.db");
  const [agentId, userId] = await Promise.all([
    personIdByName(db, AGENT_NAME, PersonType.AI),
    personIdByName(db, semanticUserName(record.caseName), PersonType.HUMAN),
  ]);
  const chat = await request<ChatSession["chat"]>(base, "POST", ChatRoute.CREATE + "?" +
    new URLSearchParams({ agent_id: String(agentId), message: s.request }));
  const session: OverdueSession = { user_id: userId, agent_id: agentId, chat,
    messages: [], activities: [], completed: false, stop_reason: "timeout" };
  record.writeDataJson("session.json", session);
  await awaitCreated(db, agentId, server, s.limits.setup_timeout_seconds!);
  await server.stop();
  copyFileSync(path.join(record.dataDir, "server.log"), path.join(record.dataDir, "server_before_restart.log"));
  const before = await readTables(db, EVIDENCE_TABLES);
  record.writeDataJson("before_shift.json", before);
  const alarm = before.alarms[0], msg = before.messages.find(m => m.id === chat.message_id);
  if (before.alarms.length !== 1 || alarm?.person_id !== agentId || alarm.status !== AlarmStatus.PENDING || !msg)
    throw new Error("setup requires one pending alarm attributable to the chat; no fixture repair or retry");
  session.alarm_id = alarm.id;
  session.original_message_time = msg.created_at;
  session.original_alarm_time = alarm.trigger_at;
  const delay = (parseTime(alarm.trigger_at) - parseTime(msg.created_at)) / 1000;
  if (Math.abs(delay - s.expected_delay_seconds) > s.delay_tolerance_seconds || parseTime(alarm.trigger_at) <= Date.now())
    throw new Error("setup alarm must match the requested future time");
  const manifest = await shiftStoppedHistory(server, record, s.shift_days);
  record.writeDataJson("after_shift.json", await readTables(db, EVIDENCE_TABLES));
  const baseline = await readBaseline(db);
  session.restart_started_at = utcNow();
  record.writeDataJson("restart_clock.json", { started_at_utc: session.restart_started_at, alarm_id: alarm.id });
  record.writeDataJson("session.json", session);
  await server.start();
  const stopped = await monitorSemanticCase({ sink: record, dbPath: db,
    logPath: path.join(record.dataDir, "server.log"), child: server,
    agentId, triggerMessageId: chat.message_id, requestText: s.request,
    baseline, timeoutSeconds: s.limits.observation_timeout_seconds!,
  });
  session.messages = await request<DbRow[]>(base, "GET", ChatRoute.messages(chat.session_id));
  session.activities = await request<DbRow[]>(base, "GET", ChatRoute.activities(chat.session_id));
  session.agent_messages = stopped.messages;
  session.stop_reason = stopped.reason;
  session.completed = true;
  record.writeDataJson("session.json", session);
  const afterMemory = [];
  for (const row of manifest.memory_inventory_before_shift) {
    const count = await readRows(db, `SELECT count(*) AS count FROM "${row.table}"`);
    afterMemory.push({ table: row.table, count: count[0]!.count });
  }
  record.writeDataJson("memory_audit.json", { before: manifest.memory_inventory_before_shift,
    after: afterMemory, checkpoint_changes: manifest.checkpoint_changes,
    limitations: "Background memory remains enabled. Judge actual inputs and any recalled content; vectors and arbitrary natural-language dates are not universally rewritten." });
}
