/** Offline provenance checks for the reminder and relay product workflows. */
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { test } from "node:test";
import { checkDbEvidence as checkReminder } from "./schedule-reminder-from-chat/scripts/execute_test.ts";
import { checkDbEvidence as checkCancellation } from "./cancel-alarm-from-chat/scripts/execute_test.ts";
import { checkDbEvidence as checkRelay } from "./relay-message-to-person/scripts/execute_test.ts";
import {
  ActionEffectType, ActionType, EventType, AlarmStatus,
} from "../product_model.ts";

const root = path.dirname(fileURLToPath(import.meta.url));
const scenario = (name: string) => JSON.parse(readFileSync(path.join(root, name, "scenario.json"), "utf8"));

test("reminder provenance links the original request to a timely pending alarm", () => {
  const definition = scenario("schedule-reminder-from-chat");
  const session = { user_id: 1, agent_id: 2, chat: { session_id: 3, message_id: 4 },
    messages: [], activities: [], completed: true };
  const evidence = {
    messages: [{ id: 4, session_id: 3, person_id: 1, content: definition.request,
      created_at: "2026-11-05 10:00:00+08:00" }],
    events: [{ id: 5, event_type: EventType.MESSAGE, ref_id: 4 }],
    alarms: [{ id: 6, person_id: 2,
      status: AlarmStatus.PENDING, trigger_at: "2026-11-05 02:05:00+00:00", reminder: "喝水" }],
    action_effects: [{ id: 7, effect_type: ActionEffectType.ALARM, effect_id: 6, action_id: 8 }],
    actions: [{ id: 8, type: ActionType.CREATE_ALARM, decision_id: 9,
      plan_json: JSON.stringify({ trigger_at: "2026-11-05T10:05:00+08:00", reminder: "喝水" }) }],
    decisions: [{ id: 9, person_id: 2, event_id: 5 }],
  };
  assert.deepEqual(checkReminder(evidence, session, definition), []);
  evidence.alarms[0]!.trigger_at = "2026-11-05 02:20:00+00:00";
  assert.match(checkReminder(evidence, session, definition).join("; "), /time: trigger_at/);
});

test("relay provenance requires a target session and a matching chat action plan", () => {
  const definition = scenario("relay-message-to-person");
  const session = { user_id: 1, agent_id: 2, target_person_id: 3,
    chat: { session_id: 4, message_id: 5 }, messages: [], activities: [], completed: true };
  const evidence = {
    messages: [
      { id: 5, session_id: 4, person_id: 1, content: definition.request },
      { id: 6, session_id: 7, person_id: 2, content: "明天上午十点在图书馆门口见，带蓝色文件夹。" },
    ],
    events: [{ id: 8, event_type: EventType.MESSAGE, ref_id: 5 }],
    participant_sessions: [
      { id: 9, session_id: 7, participant_id: 2 },
      { id: 10, session_id: 7, participant_id: 3 },
    ],
    action_effects: [{ id: 11, effect_type: ActionEffectType.MESSAGE, effect_id: 6, action_id: 12 }],
    actions: [{ id: 12, type: ActionType.CHAT, decision_id: 13, plan_json: JSON.stringify({ session_id: 7 }) }],
    decisions: [{ id: 13, person_id: 2 }],
  };
  assert.deepEqual(checkRelay(evidence, session, definition), []);
  evidence.actions[0]!.plan_json = JSON.stringify({ session_id: 99 });
  assert.match(checkRelay(evidence, session, definition).join("; "), /state: chat action plan/);
});


test("cancellation requires the real result and a result-driven delivered Chat", () => {
  const definition = scenario("cancel-alarm-from-chat");
  const session = {user_id:1,agent_id:2,chat:{session_id:3,message_id:4},messages:[],activities:[],completed:true};
  const evidence = {
    messages:[{id:4,session_id:3,person_id:1,content:definition.request},
      {id:15,session_id:3,person_id:2,content:"已取消"}],
    alarms:[{id:6,person_id:2,status:AlarmStatus.CANCELLED,reminder:definition.initial_reminder}],
    events:[{id:5,event_type:EventType.MESSAGE,ref_id:4},
      {id:10,event_type:EventType.ALARM_CANCELLED,payload_json:JSON.stringify({AlarmID:6,Outcome:1})}],
    decisions:[{id:7,person_id:2,event_id:5},{id:12,person_id:2,event_id:10}],
    actions:[{id:8,decision_id:7,type:ActionType.CANCEL_ALARM,plan_json:JSON.stringify({alarm_id:6})},
      {id:13,decision_id:12,type:ActionType.CHAT,plan_json:JSON.stringify({session_id:3})}],
    action_effects:[{id:9,action_id:8,effect_type:ActionEffectType.ALARM_CANCELLATION,effect_id:6},
      {id:11,action_id:8,effect_type:ActionEffectType.SELF_HELD_EVENT,effect_id:10},
      {id:14,action_id:13,effect_type:ActionEffectType.MESSAGE,effect_id:15}],
    agent_observations:[{id:16,person_id:2,event_id:10}],
  };
  assert.deepEqual(checkCancellation(evidence,session,definition),[]);
  evidence.actions[1]!.decision_id=7;
  assert.match(checkCancellation(evidence,session,definition).join(";"),/no result-driven Chat/);
  evidence.actions[1]!.decision_id=12;
  evidence.events[1]!.payload_json=JSON.stringify({AlarmID:6,Outcome:3});
  assert.match(checkCancellation(evidence,session,definition).join(";"),/does not report newly cancelled/);
  evidence.events[1]!.payload_json=JSON.stringify({AlarmID:6,Outcome:1});
  evidence.agent_observations=[];
  assert.match(checkCancellation(evidence,session,definition).join(";"),/did not observe/);
});
