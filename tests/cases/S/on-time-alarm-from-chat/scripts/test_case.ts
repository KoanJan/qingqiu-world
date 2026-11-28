/** Offline oracle checks: a setup acknowledgement cannot substitute for actual timed handling. */
import assert from "node:assert/strict";
import { test } from "node:test";
import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import { ScenarioSchema } from "./case_contract.ts";
import { createRequest, validRequest } from "./request.ts";
import { checkDbEvidence } from "./execute_test.ts";
import type { DbEvidence } from "../../product_api.ts";
const scenario = ScenarioSchema.parse(JSON.parse(readFileSync(fileURLToPath(new URL("../scenario.json", import.meta.url)), "utf8")));
function fixture() {
  const request_instance = createRequest(scenario, Date.parse("2026-11-29T10:00:00Z"));
  const session = { request_instance, user_id: 1, agent_id: 2, chat: { session_id: 1, message_id: 1 }, messages: [], activities: [], completed: true,
    alarm_id: 1, pending_observed_at: "2026-11-29T10:00:10Z" };
  const evidence: DbEvidence = {
    messages: [{ id: 1, person_id: 1, content: request_instance.text, created_at: "2026-11-29T10:00:00Z" },
      { id: 2, person_id: 2, content: "Drink water", created_at: "2026-11-29T10:03:03Z" }],
    events: [{ id: 1, event_type: 1, ref_id: 1 }, { id: 2, event_type: 6, ref_id: 1, created_at: "2026-11-29T10:03:00.010Z" }],
    decisions: [{ id: 1, person_id: 2, event_id: 1 }, { id: 2, person_id: 2, event_id: 2, created_at: "2026-11-29T10:03:02Z", thoughts: "" }],
    actions: [{ id: 1, decision_id: 1, type: 4 }, { id: 2, decision_id: 2, type: 14 }],
    action_effects: [{ action_id: 1, effect_type: 3, effect_id: 1 }, { action_id: 2, effect_type: 2, effect_id: 2 }],
    alarms: [{ id: 1, person_id: 2, status: 1, trigger_at: "2026-11-29T10:03:00Z" }],
    agent_observations: [{ person_id: 2, event_id: 2, created_at: "2026-11-29T10:03:01Z" }],
  };
  return { evidence, session };
}
test("normal timer: checks trigger timing, original identity and result message causality", () => {
  const { evidence, session } = fixture();
  assert.deepEqual(checkDbEvidence(evidence, session, scenario), []);
  evidence.events[1]!.created_at = "2026-11-29T10:03:06Z";
  assert.match(checkDbEvidence(evidence, session, scenario).join(), /firing outside/);
  evidence.events[1]!.created_at = "2026-11-29T10:03:00.010Z";
  evidence.events.push({ ...evidence.events[1]!, id: 3 });
  assert.match(checkDbEvidence(evidence, session, scenario).join(), /one timer trigger/);
  evidence.events.pop(); evidence.actions[1]!.decision_id = 1;
  assert.match(checkDbEvidence(evidence, session, scenario).join(), /bypasses/);
});
test("normal timer: setup-only replies do not pass; reasoned alarm silence remains legal", () => {
  const { evidence, session } = fixture();
  evidence.messages.pop(); evidence.actions.pop(); evidence.action_effects.pop();
  evidence.decisions[1]!.thoughts = "I should stay silent for a recorded present reason.";
  assert.deepEqual(checkDbEvidence(evidence, session, scenario), []);
  evidence.decisions.pop();
  assert.match(checkDbEvidence(evidence, session, scenario).join(), /missing or duplicate alarm/);
});
test("normal timer: reject a definition whose timeout ends before its requested trigger", () => {
  assert.throws(() => ScenarioSchema.parse({ ...scenario, limits: { ...scenario.limits, observation_timeout_seconds: 120 } }));
  assert.throws(() => ScenarioSchema.parse({ ...scenario, limits: { ...scenario.limits, setup_timeout_seconds: 200 } }));
});

test("normal timer: the case supplies now+3min as an explicit instant across date rollover", () => {
  const request = createRequest(scenario, Date.parse("2026-11-30T23:59:00.456Z"));
  assert.equal(request.trigger_at, "2026-12-01T00:02:00Z");
  assert.equal(request.text, "请在 2026-12-01T00:02:00Z 这个准确时刻提醒我喝水。");
  assert.ok(validRequest(scenario, request));
  assert.equal(validRequest(scenario, { ...request, trigger_at: "2026-12-01T00:03:00Z" }), false);
  assert.throws(() => ScenarioSchema.parse({ ...scenario, request_template: "三分钟后提醒我" }));
});
test("normal timer: elapsed model latency is not the requested deadline; the explicit instant is", () => {
  const { evidence, session } = fixture();
  evidence.messages[0]!.created_at = "2026-11-29T10:00:40Z";
  assert.deepEqual(checkDbEvidence(evidence, session, scenario), []);
  evidence.alarms[0]!.trigger_at = "2026-11-29T18:03:00+08:00";
  assert.deepEqual(checkDbEvidence(evidence, session, scenario), []);
  evidence.alarms[0]!.trigger_at = "2026-11-29T18:03:01+08:00";
  assert.match(checkDbEvidence(evidence, session, scenario).join(), /explicitly requested instant/);
});
