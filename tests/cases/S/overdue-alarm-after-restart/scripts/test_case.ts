/** Offline tests distinguish valid recovery from duplicates, bypass and broken fixture data. */
import assert from "node:assert/strict";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { readFileSync, mkdtempSync, mkdirSync, writeFileSync, rmSync } from "node:fs";
import os from "node:os";
import { test } from "node:test";
import { Result, ScenarioSchema } from "./case_contract.ts";
import { checkDbEvidence } from "./execute_test.ts";
import { shiftStoppedHistory, checkShiftManifest } from "./shift_history.ts";
import type { ShiftManifest } from "./shift_history.ts";
import type { DbEvidence } from "../../product_api.ts";
import { sha256 } from "../../../tools.ts";
import { validateChatResult } from "../../chat_contract.ts";
import { checkShiftArtifacts } from "./shift_history.ts";
import type { RunRecord } from "../../../tools.ts";

import "./test_shift_time.ts";

const DIR = path.dirname(fileURLToPath(import.meta.url));
const scenario = ScenarioSchema.parse(JSON.parse(readFileSync(path.join(DIR, "../scenario.json"), "utf8")));
function fixture() {
  const session = { user_id: 1, agent_id: 2, chat: { session_id: 1, message_id: 10 },
    messages: [], activities: [], completed: true, alarm_id: 1,
    original_message_time: "2026-11-29T09:00:00Z", original_alarm_time: "2026-11-29T09:05:00Z",
    restart_started_at: "2026-11-29T09:10:00Z" };
  const evidence: DbEvidence = {
    messages: [{ id: 10, person_id: 1, content: scenario.request, created_at: "2026-11-24T09:00:00Z" },
      { id: 20, person_id: 2, content: "The old meeting is over.", created_at: "2026-11-29T09:10:04Z" }],
    events: [{ id: 1, event_type: 1, ref_id: 10 }, { id: 2, event_type: 6, ref_id: 1, created_at: "2026-11-29T09:10:01Z" }],
    decisions: [{ id: 1, person_id: 2, event_id: 1 }, { id: 2, person_id: 2, event_id: 2, created_at: "2026-11-29T09:10:03Z", thoughts: "" }],
    actions: [{ id: 1, type: 4, decision_id: 1 }, { id: 2, type: 14, decision_id: 2 }],
    action_effects: [{ action_id: 1, effect_type: 3, effect_id: 1 }, { action_id: 2, effect_type: 2, effect_id: 20 }],
    alarms: [{ id: 1, person_id: 2, status: 1, trigger_at: "2026-11-24T09:05:00Z" }],
    agent_observations: [{ person_id: 2, event_id: 2, created_at: "2026-11-29T09:10:02Z" }],
  };
  return { session, evidence };
}

test("overdue recovery: valid chain and reasoned silence pass; duplicate or bypass cannot hide behind a valid reply", () => {
  const { session, evidence } = fixture();
  assert.deepEqual(checkDbEvidence(evidence, session, scenario), []);
  evidence.events.push({ ...evidence.events[1]!, id: 3 });
  assert.match(checkDbEvidence(evidence, session, scenario).join(), /exactly one trigger/);
  evidence.events.pop();
  evidence.messages.push({ id: 21, person_id: 2, created_at: "2026-11-29T09:10:05Z" });
  assert.match(checkDbEvidence(evidence, session, scenario).join(), /bypasses/);
  evidence.messages.pop(); evidence.messages.pop(); evidence.actions.pop(); evidence.action_effects.pop();
  evidence.decisions[1]!.thoughts = "The meeting is long over; stay silent.";
  assert.deepEqual(checkDbEvidence(evidence, session, scenario), []);
  evidence.decisions[1]!.thoughts = "";
  assert.match(checkDbEvidence(evidence, session, scenario).join(), /no recorded reasoning/);
});

test("overdue recovery: wrong shifts and decision identities are rejected", () => {
  const { session, evidence } = fixture();
  session.original_message_time = "2026-11-28T09:00:00Z";
  assert.match(checkDbEvidence(evidence, session, scenario).join(), /did not shift/);
  evidence.decisions[1]!.event_id = 1;
  assert.match(checkDbEvidence(evidence, session, scenario).join(), /accepted alarm Decision/);
});

test("overdue recovery: scenario cannot hide unused budgets or allow an alarm to fire during setup", () => {
  assert.throws(() => ScenarioSchema.parse({ ...scenario, limits: { ...scenario.limits, unused: 1 } }));
  assert.throws(() => ScenarioSchema.parse({ ...scenario, automatic_retries: 1 }));
  assert.throws(() => ScenarioSchema.parse({ ...scenario, expected_delay_seconds: 120 }));
});

test("overdue recovery: mutation refuses a live process before reading or writing fixture data", async () => {
  await assert.rejects(shiftStoppedHistory({ hasProcess: true }, {} as RunRecord, 5), /fully stopped/);
});

test("overdue recovery: manifest checks exact nanoseconds and year rollover", () => {
  const manifest = { days: 5, delta_seconds: 432000, verified: true, changed_cells: 2, changes: [
    { kind: "unix_timestamp", before: "1795967101123456789", after: "1795535101123456789", units_per_second: "1000000000" },
    { kind: "text_dates", before_dates: ["2026-01-03", "1月3日"], after_dates: ["2025-12-29", "12月29日"] },
  ] } as ShiftManifest;
  assert.deepEqual(checkShiftManifest(manifest, 5, 2026), []);
  manifest.changes[0]!.after = "1795535101123456788";
  assert.match(checkShiftManifest(manifest, 5, 2026).join(), /integer timestamp/);
});

test("overdue recovery: final PASS binds shift artifacts and rejects overwritten history", () => {
  const { session, evidence } = fixture();
  const caseDir = path.resolve(DIR, "..");
  const run = mkdtempSync(path.join(os.tmpdir(), "qingqiu-overdue-contract-"));
  const data = path.join(run, "data"); mkdirSync(data);
  const write = (name: string, value: unknown) => writeFileSync(path.join(data, name), JSON.stringify(value));
  try {
    const old = session.original_message_time, next = evidence.messages[0]!.created_at;
    const manifest = { anchor_year: 2026, days: 5, delta_seconds: 432000, verified: true,
      changed_cells: 1, changes: [{ table: "messages", rowid: 10, column: "created_at", kind: "text_dates",
        before_dates: ["2026-11-29"], after_dates: ["2026-11-24"],
        before_sha256: sha256(old), after_sha256: sha256(next) }] };
    const before = { messages: [{ id: 10, person_id: 1, created_at: old }] };
    const after = { messages: [{ id: 10, person_id: 1, created_at: next }] };
    write("before_shift.json", before); write("after_shift.json", after); write("time_shift.json", manifest);
    write("db_evidence.json", evidence); write("session.json", session);
    write("capture.json", { status: "INCONCLUSIVE", mechanical_failures: [], mechanical_checks_performed: true, observed_model_calls: null });
    write("stop_monitor.json", { reason: "state_settled" });
    for (const name of ["metadata.json", "restart_clock.json", "memory_audit.json"]) write(name, {});
    writeFileSync(path.join(data, "scenario.json"), readFileSync(path.join(caseDir, "scenario.json")));
    for (const name of ["server_pre_stop.log", "server_before_restart.log"]) writeFileSync(path.join(data, name), "test evidence");
    writeFileSync(path.join(run, "report.md"), "Status: PASS\n");
    const files = ["metadata.json", "scenario.json", "restart_clock.json", "memory_audit.json", "before_shift.json", "after_shift.json",
      "time_shift.json", "db_evidence.json", "session.json", "capture.json", "stop_monitor.json", "server_pre_stop.log", "server_before_restart.log"];
    const result = { schema_version: 1, run_id: path.basename(run), case_name: path.basename(caseDir), scenario_sha256: sha256(readFileSync(path.join(caseDir, "scenario.json"))),
      track: "semantic", status: "PASS", detail: "checked", execution_command: "test", started_at_utc: old, ended_at_utc: old,
      subject_entry: "restart", model: {}, environment: { os: "test", arch: "test", node: "test", isolated_data_root: true },
      request: scenario.request, limits: scenario.limits, observed_model_calls: null, mechanical_failures: [], mechanical_checks_performed: true,
      judge: { kind: "same_session_agent", model: "test", judgement: "supported", rationale: "fixture" },
      criteria: [...scenario.required, ...scenario.forbidden].map(c => ({ id: c.id, status: "PASS", observed: "fixture checked",
        evidence: [{ artifact: "data/db_evidence.json", location: "fixture" }] })),
      artifacts: ["report.md", ...files.map(n => "data/" + n)], limitations: [] };
    assert.doesNotThrow(() => validateChatResult(result, run, scenario, caseDir, Result));
    write("scenario.json", {});
    assert.throws(() => validateChatResult(result, run, scenario, caseDir, Result), /captured scenario checksum/);
    writeFileSync(path.join(data, "scenario.json"), readFileSync(path.join(caseDir, "scenario.json")));
    after.messages[0]!.person_id = 99; write("after_shift.json", after);
    assert.match(checkShiftArtifacts(data, 5).join(), /outside the transformation/);
    assert.throws(() => validateChatResult(result, run, scenario, caseDir, Result), /consistent shift evidence/);
    after.messages[0]!.person_id = 1; write("after_shift.json", after);
    write("capture.json", { status: "FAIL", mechanical_failures: ["bad fixture"], mechanical_checks_performed: true, observed_model_calls: null });
    assert.throws(() => validateChatResult(result, run, scenario, caseDir, Result), /judge changed captured field/);
  } finally { rmSync(run, { recursive: true, force: true }); }
});
