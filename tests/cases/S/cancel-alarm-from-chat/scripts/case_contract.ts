/** Versioned contract for cancellation through ordinary chat and result Events. */
import { z } from "zod";
import {
  ChatScenarioSchema, ChatResultSchema, validateChatScenarioContext,
  validateChatResultContext, validateChatFinal,
} from "../../chat_contract.ts";
export const ScenarioSchema = ChatScenarioSchema.safeExtend({
  initial_reminder: z.string().trim().min(1),
  initial_delay_seconds: z.number().int().positive(),
}).superRefine((v, ctx) => {
  if (Object.keys(v.limits).sort().join() !== "cancellation_timeout_seconds,max_model_calls")
    ctx.addIssue({ code: "custom", message: "unexpected execution limits" });
  if (v.initial_delay_seconds <= v.limits.cancellation_timeout_seconds!)
    ctx.addIssue({ code: "custom", message: "alarm must remain in the future throughout capture" });
});
export type CancellationScenario = z.infer<typeof ScenarioSchema>;
export class Scenario {
  static readonly schema = ScenarioSchema;
  readonly value: CancellationScenario;
  constructor(value: CancellationScenario) { this.value = value; }
  validateContext(scenarioPath: string, caseDir: string) { validateChatScenarioContext(scenarioPath, caseDir); }
}
export class Result {
  static readonly schema = ChatResultSchema;
  readonly value: z.infer<typeof ChatResultSchema>;
  constructor(value: z.infer<typeof ChatResultSchema>) { this.value = value; }
  validateContext(runDir: string, scenario: CancellationScenario, caseDir: string) {
    validateChatResultContext(this.value, scenario, runDir, caseDir);
  }
  validateFinal() { validateChatFinal(this.value); }
}
