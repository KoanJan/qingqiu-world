/** Observe the real timer without process restarts, clock changes or direct fixture writes. */
import { copyFileSync, readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import path from "node:path";
import { sha256, sleep, utcNow } from "../../../tools.ts";
import type { RunRecord, ServerStatus } from "../../../tools.ts";
import { ActionEffectType, ActionStatus, ActionType, AlarmStatus, EventType, PersonType, WorkStatus } from "../../../product_model.ts";
import { request, personIdByName, readRows, readTables } from "../../product_api.ts";
import type { DbEvidence, DbRow } from "../../product_api.ts";
import type { ChatSession } from "../../chat_workflow.ts";
import { monitorSemanticCase, readBaseline } from "../../capture_monitor.ts";
import { semanticUserName } from "../../semantic_environment.ts";
import { ChatRoute } from "../../product_routes.ts";
import { createRequest, validRequest } from "./request.ts";
import type { RequestInstance } from "./request.ts";
import { AGENT_NAME } from "./prepare_data.ts";
import type { OnTimeScenario } from "./case_contract.ts";

const POLL_MS = 500;
export const EVIDENCE_TABLES = ["messages", "events", "decisions", "actions", "action_effects", "alarms", "agent_observations"];
type TimerSession = ChatSession & { request_instance?: RequestInstance; alarm_id?: number; pending_observed_at?: string; observation_started_at?: string };
function instant(value: unknown): number {
  const time = Date.parse(String(value).replace(" ", "T"));
  if (!Number.isFinite(time)) throw new Error("invalid time in normal timer evidence");
  return time;
}

/** Check every mechanical outcome; semantic correctness remains a judge's responsibility. */
export function checkDbEvidence(e: DbEvidence, raw: ChatSession, s: OnTimeScenario): string[] {
  const session = raw as TimerSession, failures: string[] = [];
  const request = session.request_instance;
  if (!request || !validRequest(s, request)) return ["record: invalid materialized request"];
  const message = e.messages.find(m => m.id === session.chat.message_id && m.person_id === session.user_id && m.content === request.text);
  const origin = e.events.find(v => v.event_type === EventType.MESSAGE && v.ref_id === message?.id);
  const creates = e.actions.filter(a => a.type === ActionType.CREATE_ALARM &&
    e.decisions.some(d => d.id === a.decision_id && d.person_id === session.agent_id && d.event_id === origin?.id));
  const alarm = e.alarms.find(a => a.id === session.alarm_id && a.person_id === session.agent_id);
  if (!message || !origin || creates.length !== 1 || e.alarms.length !== 1 || !alarm)
    return ["record: expected one alarm created by this request"];
  if (!e.action_effects.some(f => f.action_id === creates[0]!.id && f.effect_type === ActionEffectType.ALARM && f.effect_id === alarm.id))
    failures.push("record: missing creation effect");
  if (instant(alarm.trigger_at) !== instant(request.trigger_at))
    failures.push("time: stored trigger does not match the explicitly requested instant");
  if (!session.pending_observed_at || instant(session.pending_observed_at) >= instant(alarm.trigger_at))
    failures.push("time: pending alarm was not observed before its deadline");
  if (alarm.status !== AlarmStatus.TRIGGERED) failures.push("state: alarm did not trigger");
  const triggers = e.events.filter(v => v.event_type === EventType.ALARM && v.ref_id === alarm.id);
  if (triggers.length !== 1) return [...failures, "record: expected one timer trigger Event"];
  const trigger = triggers[0]!, lateness = (instant(trigger.created_at) - instant(alarm.trigger_at)) / 1000;
  if (lateness < 0 || lateness > s.trigger_tolerance_seconds)
    failures.push("time: firing outside the declared timer tolerance");
  const decisions = e.decisions.filter(d => d.person_id === session.agent_id && d.event_id === trigger.id);
  const observed = e.agent_observations.filter(o => o.person_id === session.agent_id && o.event_id === trigger.id);
  if (decisions.length !== 1 || observed.length !== 1) return [...failures, "record: missing or duplicate alarm observation/Decision"];
  const decision = decisions[0]!;
  if (instant(observed[0]!.created_at) < instant(trigger.created_at) || instant(decision.created_at) < instant(observed[0]!.created_at))
    failures.push("time: invalid observation/decision order");
  const actions = e.actions.filter(a => a.decision_id === decision.id);
  if (!actions.length && !String(decision.thoughts ?? "").trim()) failures.push("record: silence lacks reasoning");
  for (const chat of actions.filter(a => a.type === ActionType.CHAT))
    if (!e.action_effects.some(f => f.action_id === chat.id && f.effect_type === ActionEffectType.MESSAGE &&
        e.messages.some(m => m.id === f.effect_id && m.person_id === session.agent_id)))
      failures.push("record: alarm Chat has no message effect");
  for (const reply of e.messages.filter(m => m.person_id === session.agent_id && instant(m.created_at) >= instant(trigger.created_at)))
    if (!e.action_effects.some(f => f.effect_type === ActionEffectType.MESSAGE && f.effect_id === reply.id && actions.some(a => a.id === f.action_id)))
      failures.push("record: reminder message bypasses alarm Decision");
  return failures;
}

/** Allow phase completion to be decided from durable records, never acknowledgement keywords. */
async function poll(server: ServerStatus, deadline: number, ready: () => Promise<boolean>): Promise<boolean> {
  while (Date.now() < deadline) {
    if (server.exitCode !== null || server.signalCode !== null) throw new Error("owned server exited during timer capture");
    if (await ready()) return true;
    await sleep(POLL_MS);
  }
  return false;
}

export async function executeTest(base: string, s: OnTimeScenario, record: RunRecord, server: ServerStatus): Promise<void> {
  const definition = fileURLToPath(new URL("../scenario.json", import.meta.url));
  const metadata = JSON.parse(readFileSync(path.join(record.dataDir, "metadata.json"), "utf8"));
  if (sha256(readFileSync(definition)) !== metadata.scenario_sha256) throw new Error("definition changed after preflight");
  copyFileSync(definition, path.join(record.dataDir, "scenario.json"));
  const db = path.join(record.dataDir, "product/db/database.db");
  const [userId, agentId] = await Promise.all([
    personIdByName(db, semanticUserName(record.caseName), PersonType.HUMAN),
    personIdByName(db, AGENT_NAME, PersonType.AI),
  ]);
  const materialized = createRequest(s);
  record.writeDataJson("request.json", materialized);
  const chat = await request<ChatSession["chat"]>(base, "POST", ChatRoute.CREATE + "?" +
    new URLSearchParams({ agent_id: String(agentId), message: materialized.text }));
  const session: TimerSession = { request_instance: materialized, user_id: userId, agent_id: agentId, chat, messages: [], activities: [], completed: false, stop_reason: "timeout" };
  record.writeDataJson("session.json", session);
  const created = await poll(server, Date.now() + s.limits.setup_timeout_seconds! * 1000, async () => {
    const alarms = await readRows(db, "SELECT id FROM alarms WHERE person_id=?", [agentId]);
    const running = await readRows(db, "SELECT id FROM actions WHERE status=?", [ActionStatus.IN_PROGRESS]);
    const works = await readRows(db, "SELECT id FROM works WHERE person_id=? AND status=?", [agentId, WorkStatus.RUNNING]);
    return alarms.length > 0 && !running.length && !works.length;
  });
  if (!created) throw new Error("setup timeout: a settled reminder was not created");
  const before = await readTables(db, EVIDENCE_TABLES);
  record.writeDataJson("before_trigger.json", before);
  const alarm = before.alarms[0], origin = before.events.find(v => v.event_type === EventType.MESSAGE && v.ref_id === chat.message_id);
  if (before.alarms.length !== 1 || alarm?.status !== AlarmStatus.PENDING || !origin || instant(alarm.trigger_at) <= Date.now())
    throw new Error("setup requires one future pending alarm; no fixture repair or retry");
  session.alarm_id = alarm.id; session.pending_observed_at = utcNow(); session.observation_started_at = utcNow();
  record.writeDataJson("session.json", session);
  const baseline = await readBaseline(db);
  // Keep the completed source Event as the monitor's anchor while excluding old
  // replies/actions. Do not run the monitor until the real Alarm Event exists,
  // or setup acknowledgements could end capture before the timer fires.
  baseline.event_id = origin.id - 1;
  record.writeDataJson("observation_start.json", { at_utc: session.observation_started_at, baseline, alarm_id: alarm.id });
  const deadline = Date.now() + s.limits.observation_timeout_seconds! * 1000;
  const fired = await poll(server, deadline, async () =>
    (await readRows(db, "SELECT id FROM events WHERE event_type=? AND ref_id=?", [EventType.ALARM, alarm.id])).length > 0);
  if (fired) {
    const stopped = await monitorSemanticCase({ sink: record, dbPath: db, logPath: path.join(record.dataDir, "server.log"), child: server,
      agentId, triggerMessageId: chat.message_id, requestText: materialized.text, baseline,
      timeoutSeconds: Math.max(1, (deadline - Date.now()) / 1000),
    });
    session.stop_reason = stopped.reason; session.agent_messages = stopped.messages;
  } else record.writeDataJson("stop_monitor.json", { reason: "timeout", phase: "waiting_for_timer" });
  session.messages = await request<DbRow[]>(base, "GET", ChatRoute.messages(chat.session_id));
  session.activities = await request<DbRow[]>(base, "GET", ChatRoute.activities(chat.session_id));
  session.completed = true; record.writeDataJson("session.json", session);
}
