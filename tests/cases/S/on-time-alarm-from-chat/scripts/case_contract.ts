/** Precise, run-materialized request plus actual timer behavior; no relative-language timing oracle. */
import { readFileSync } from "node:fs";
import path from "node:path";
import { z } from "zod";
import { sha256 } from "../../../tools.ts";
import { BaseScenarioSchema, BaseResultSchema, requireThat, validateScenarioLocation,
  validateSemanticResultContext, validateSemanticFinal } from "../../semantic_contract.ts";
import { checkDbEvidence } from "./execute_test.ts";
import { validRequest } from "./request.ts";
export const ScenarioSchema = BaseScenarioSchema.safeExtend({
  request_template: z.string().trim().min(1), lead_time_seconds: z.number().int().positive(),
  trigger_tolerance_seconds: z.number().positive(), automatic_retries: z.literal(0),
}).superRefine((s, ctx) => {
  if (Object.keys(s.limits).sort().join() !== "max_model_calls,observation_timeout_seconds,setup_timeout_seconds")
    ctx.addIssue({ code: "custom", message: "unexpected execution limits" });
  if (s.request_template.split("{trigger_at}").length !== 2)
    ctx.addIssue({ code: "custom", message: "request template must contain one {trigger_at}" });
  if (s.lead_time_seconds <= s.limits.setup_timeout_seconds!)
    ctx.addIssue({ code: "custom", message: "deadline must allow model setup time" });
  if (s.lead_time_seconds + s.trigger_tolerance_seconds >= s.limits.observation_timeout_seconds!)
    ctx.addIssue({ code: "custom", message: "observation must allow timer firing and handling" });
});
export type OnTimeScenario = z.infer<typeof ScenarioSchema>;
export const RequestSchema = z.strictObject({ generated_at: z.string().datetime(), trigger_at: z.string().datetime(), text: z.string().min(1) });
export const ResultSchema = BaseResultSchema.safeExtend({ request_instance: RequestSchema.nullable() });
export class Scenario {
  static readonly schema = ScenarioSchema;
  readonly value: OnTimeScenario;
  constructor(value: OnTimeScenario) { this.value = value; }
  validateContext(scenarioPath: string, caseDir: string) { validateScenarioLocation(scenarioPath, caseDir); }
}
export class Result {
  static readonly schema = ResultSchema;
  readonly value: z.infer<typeof ResultSchema>;
  constructor(value: z.infer<typeof ResultSchema>) { this.value = value; }
  validateContext(runDir: string, s: OnTimeScenario, caseDir: string) {
    validateSemanticResultContext(this.value, runDir, s, caseDir);
    requireThat(sha256(readFileSync(path.join(caseDir, "scenario.json"))) === this.value.scenario_sha256, "scenario checksum mismatch");
    const request = this.value.request_instance;
    if (request) requireThat(validRequest(s, request), "materialized request changed the declared time or text");
    if (this.value.status !== "PASS") return;
    for (const name of ["scenario.json", "request.json", "session.json", "db_evidence.json", "server_pre_stop.log", "before_trigger.json", "observation_start.json"])
      requireThat(this.value.artifacts.includes("data/" + name), "PASS requires " + name);
    requireThat(sha256(readFileSync(path.join(runDir, "data/scenario.json"))) === this.value.scenario_sha256, "captured scenario mismatch");
    requireThat(request && JSON.stringify(JSON.parse(readFileSync(path.join(runDir, "data/request.json"), "utf8"))) === JSON.stringify(request),
      "request evidence differs from result");
    requireThat(checkDbEvidence(JSON.parse(readFileSync(path.join(runDir, "data/db_evidence.json"), "utf8")),
      JSON.parse(readFileSync(path.join(runDir, "data/session.json"), "utf8")), s).length === 0, "PASS requires the precise request and normal timer causal chain");
  }
  validateFinal() { validateSemanticFinal(this.value); }
}
