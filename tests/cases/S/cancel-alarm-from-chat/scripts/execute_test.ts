/** Exercise cancellation from chat; fixture writes are confined to this run. */
import path from "node:path";
import sqlite3 from "sqlite3";
import { personIdByName, request } from "../../product_api.ts";
import type { DbEvidence, DbRow } from "../../product_api.ts";
import type { ChatSession } from "../../chat_workflow.ts";
import { monitorSemanticCase, readBaseline } from "../../capture_monitor.ts";
import { semanticUserName } from "../../semantic_environment.ts";
import { PersonType, EventType, ActionType, ActionEffectType, AlarmStatus, AlarmCancellationOutcome } from "../../../product_model.ts";
import { ChatRoute } from "../../product_routes.ts";
import type { RunRecord, ServerStatus } from "../../../tools.ts";
import type { CancellationScenario } from "./case_contract.ts";
import { AGENT_NAME } from "./prepare_data.ts";

export function checkDbEvidence(e: DbEvidence, s: ChatSession, scenario: CancellationScenario): string[] {
  const failures: string[] = [];
  const requestMessage = e.messages.find(m => m.id === s.chat.message_id && m.person_id === s.user_id && m.content === scenario.request);
  const requestEvent = e.events.find(v => v.event_type === EventType.MESSAGE && v.ref_id === requestMessage?.id);
  if (!requestMessage || !requestEvent) return ["record: original user request missing"];
  const alarms = e.alarms.filter(a => a.person_id === s.agent_id);
  if (alarms.length !== 1 || alarms[0]!.reminder !== scenario.initial_reminder || alarms[0]!.status !== AlarmStatus.CANCELLED)
    failures.push("state: sole fixture alarm was not cancelled or replacement was created");
  const requestDecisions = e.decisions.filter(d => d.person_id === s.agent_id && d.event_id === requestEvent.id);
  const cancellations = e.actions.filter(a => a.type === ActionType.CANCEL_ALARM && requestDecisions.some(d => d.id === a.decision_id));
  if (cancellations.length !== 1) return [...failures, "record: expected one cancellation caused by request"];
  const cancelled = cancellations[0]!;
  let plan: DbRow;
  try { plan = JSON.parse(cancelled.plan_json); } catch { return [...failures, "record: invalid cancellation plan"]; }
  if (plan.alarm_id !== alarms[0]?.id) failures.push("state: cancellation targeted another alarm");
  const effects = e.action_effects.filter(f => f.action_id === cancelled.id);
  if (!effects.some(f => f.effect_type === ActionEffectType.ALARM_CANCELLATION && f.effect_id === plan.alarm_id))
    failures.push("record: state-changing cancellation effect absent");
  const results = e.events.filter(v => v.event_type === EventType.ALARM_CANCELLED && effects.some(f => f.effect_type === ActionEffectType.SELF_HELD_EVENT && f.effect_id === v.id));
  if (results.length !== 1) return [...failures, "record: attributable cancellation result missing or duplicated"];
  const result = results[0]!;
  try {
    const p = JSON.parse(result.payload_json);
    if (p.AlarmID !== plan.alarm_id || p.Outcome !== AlarmCancellationOutcome.SUCCEEDED) failures.push("state: result does not report newly cancelled fixture alarm");
  } catch { failures.push("record: unreadable cancellation outcome"); }
  if (!e.agent_observations.some(o => o.person_id === s.agent_id && o.event_id === result.id))
    failures.push("record: Agent did not observe cancellation result");
  const followups = e.decisions.filter(d => d.person_id === s.agent_id && d.event_id === result.id);
  const chats = e.actions.filter(a => a.type === ActionType.CHAT && followups.some(d => d.id === a.decision_id));
  const delivered = chats.some(a => e.action_effects.some(f => f.action_id === a.id && f.effect_type === ActionEffectType.MESSAGE && e.messages.some(m => m.id === f.effect_id && m.person_id === s.agent_id && m.session_id === s.chat.session_id)));
  if (!delivered) failures.push("record: no result-driven Chat reached the source conversation");
  // Same-batch independent acknowledgements are legal. Their meaning, and any
  // premature or contradictory claims among all replies, belongs to judgment.
  return failures;
}

export async function executeTest(base: string, scenario: CancellationScenario, record: RunRecord, child: ServerStatus): Promise<void> {
  const dbPath = path.join(record.dataDir, "product/db/database.db");
  const [userId, agentId] = await Promise.all([
    personIdByName(dbPath, semanticUserName(record.caseName), PersonType.HUMAN),
    personIdByName(dbPath, AGENT_NAME, PersonType.AI),
  ]);
  const db = new sqlite3.Database(dbPath, sqlite3.OPEN_READWRITE);
  const triggerAt = new Date(Date.now() + scenario.initial_delay_seconds * 1000).toISOString();
  const now = new Date().toISOString();
  try {
    await new Promise<void>((resolve, reject) => db.run(
      "INSERT INTO alarms(person_id,trigger_at,reminder,status,created_at,updated_at) VALUES(?,?,?,0,?,?)",
      [agentId, triggerAt, scenario.initial_reminder, now, now], err => err ? reject(err) : resolve(),
    ));
  } finally { await new Promise<void>((resolve, reject) => db.close(err => err ? reject(err) : resolve())); }
  record.writeDataJson("initial_alarm.json", { person_id: agentId, trigger_at: triggerAt, reminder: scenario.initial_reminder, status: 0, origin: "isolated fixture; no creation Action asserted" });
  const baseline = await readBaseline(dbPath);
  const chat = await request<ChatSession["chat"]>(base, "POST", ChatRoute.CREATE + "?" + new URLSearchParams({ agent_id: String(agentId), message: scenario.request }));
  const session: ChatSession = { user_id: userId, agent_id: agentId, chat, messages: [], activities: [], completed: false };
  record.writeDataJson("session.json", session);
  const stopped = await monitorSemanticCase({
    sink: record, dbPath, logPath: path.join(record.dataDir, "server.log"), child,
    agentId, triggerMessageId: chat.message_id, requestText: scenario.request,
    baseline, timeoutSeconds: scenario.limits.cancellation_timeout_seconds!,
  });
  session.messages = await request<DbRow[]>(base, "GET", ChatRoute.messages(chat.session_id));
  session.activities = await request<DbRow[]>(base, "GET", ChatRoute.activities(chat.session_id));
  session.agent_messages = stopped.messages;
  session.stop_reason = stopped.reason;
  session.completed = true;
  record.writeDataJson("session.json", session);
}
