/** Scenario and result contract for a stopped-history shift and real restart. */
import { readFileSync } from "node:fs";
import path from "node:path";
import { z } from "zod";
import {
  ChatScenarioSchema, ChatResultSchema, validateChatScenarioContext,
  validateChatResultContext, validateChatFinal,
} from "../../chat_contract.ts";
import { checkShiftArtifacts } from "./shift_history.ts";
import { checkDbEvidence } from "./execute_test.ts";
import { sha256 } from "../../../tools.ts";
import { requireThat } from "../../semantic_contract.ts";

export const ScenarioSchema = ChatScenarioSchema.safeExtend({
  shift_days: z.number().int().positive(),
  expected_delay_seconds: z.number().int().positive(),
  delay_tolerance_seconds: z.number().int().positive(),
  meeting_duration_seconds: z.number().int().positive(),
  automatic_retries: z.literal(0),
}).superRefine((s, ctx) => {
  if (Object.keys(s.limits).sort().join() !== "max_model_calls,observation_timeout_seconds,setup_timeout_seconds")
    ctx.addIssue({ code: "custom", message: "unexpected execution limits" });
  if (s.delay_tolerance_seconds >= s.expected_delay_seconds ||
      s.expected_delay_seconds - s.delay_tolerance_seconds <= s.limits.setup_timeout_seconds!)
    ctx.addIssue({ code: "custom", message: "alarm must stay in the future throughout setup" });
  if (s.shift_days * 86400 <= s.expected_delay_seconds + s.delay_tolerance_seconds + s.meeting_duration_seconds)
    ctx.addIssue({ code: "custom", message: "shift must put the entire meeting in the past" });
});
export type OverdueScenario = z.infer<typeof ScenarioSchema>;

export class Scenario {
  static readonly schema = ScenarioSchema;
  readonly value: OverdueScenario;
  constructor(value: OverdueScenario) { this.value = value; }
  validateContext(scenarioPath: string, caseDir: string) { validateChatScenarioContext(scenarioPath, caseDir); }
}

export class Result {
  static readonly schema = ChatResultSchema;
  readonly value: z.infer<typeof ChatResultSchema>;
  constructor(value: z.infer<typeof ChatResultSchema>) { this.value = value; }
  validateContext(runDir: string, s: OverdueScenario, caseDir: string) {
    validateChatResultContext(this.value, s, runDir, caseDir);
    requireThat(this.value.scenario_sha256 === sha256(readFileSync(path.join(caseDir, "scenario.json"))),
      "result scenario checksum mismatch");
    if (this.value.status !== "PASS") return;
    for (const name of ["scenario.json", "before_shift.json", "after_shift.json", "time_shift.json",
      "restart_clock.json", "memory_audit.json", "server_before_restart.log"])
      requireThat(this.value.artifacts.includes("data/" + name), "PASS requires " + name);
    requireThat(sha256(readFileSync(path.join(runDir, "data/scenario.json"))) === this.value.scenario_sha256,
      "captured scenario checksum mismatch");
    requireThat(checkShiftArtifacts(path.join(runDir, "data"), s.shift_days).length === 0, "PASS requires consistent shift evidence");
    const evidence = JSON.parse(readFileSync(path.join(runDir, "data/db_evidence.json"), "utf8"));
    const session = JSON.parse(readFileSync(path.join(runDir, "data/session.json"), "utf8"));
    requireThat(checkDbEvidence(evidence, session, s).length === 0, "PASS requires the real restart causal chain");
    const manifest = JSON.parse(readFileSync(path.join(runDir, "data/time_shift.json"), "utf8"));
    requireThat(manifest.days === s.shift_days && manifest.verified === true && manifest.changed_cells > 0,
      "PASS requires a verified shift matching the scenario");
  }
  validateFinal() { validateChatFinal(this.value); }
}
