/** Case contract for versioned experimental inputs; validation never starts the product. */
import { readFileSync } from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { z } from "zod";

export const CASE_DIR = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "..");
export const REPO_ROOT = path.resolve(CASE_DIR, "../../../..");
const nonblank = z.string().trim().min(1);
const criterion = z.object({ id: nonblank, condition: nonblank }).strict();
const schema = z.object({
  phase: z.literal("closing-confirmation").optional(),
  confirmation: z.object({
    blocks: z.number().int().positive(), order_seed: z.number().int().positive(),
    judge_temperature: z.number().positive().max(1), judge_max_tokens: z.number().int().positive(),
    confidence_level: z.number().gt(0).lt(1),
  }).strict().optional(),
  question: nonblank,
  baseline_commit: z.string().regex(/^[a-f0-9]{40}$/),
  repetitions: z.number().int().positive(),
  subject_name: nonblank,
  counterpart_name: nonblank,
  character_settings: nonblank,
  limits: z.object({
    total_seconds: z.number().int().positive(), trial_seconds: z.number().int().positive(),
    provider_seconds: z.number().int().positive(), llm_requests_total: z.number().int().positive(),
    embedding_requests_total: z.number().int().positive(), llm_requests_per_trial: z.number().int().positive(),
    embedding_requests_per_trial: z.number().int().positive(), retry_limit: z.literal(0),
  }).strict(),
  scenarios: z.array(z.object({
    name: z.string().regex(/^[a-z]+(?:-[a-z]+)*$/),
    history: z.array(z.object({ speaker: z.enum(["self", "other"]), content: nonblank }).strict()).max(4),
    request: nonblank, criteria: z.array(criterion).min(1),
  }).strict()).min(1),
  common_criteria: z.array(criterion).min(1), analysis_rule: nonblank,
}).strict();
export type Protocol = z.infer<typeof schema>;
export type Scenario = Protocol["scenarios"][number];
export type Arm = "baseline" | "nil-person-state";
export function loadProtocol(filename = "experiment.json"): Protocol {
  if (!["experiment.json", "confirmation.json"].includes(filename)) throw new Error("unknown protocol file");
  return parseProtocol(JSON.parse(readFileSync(path.join(CASE_DIR, filename), "utf8")));
}
export function parseProtocol(input: unknown): Protocol {
  const value = schema.parse(input);
  if (value.phase === "closing-confirmation") {
    if (!value.confirmation || value.repetitions !== 30 || value.repetitions % (2 * value.confirmation.blocks) !== 0)
      throw new Error("confirmation requires thirty repetitions balanced within each block");
    if (value.scenarios.map(s => s.name).sort().join(",") !== "ambiguous-closing,ordinary-closing")
      throw new Error("confirmation is limited to the two closing scenarios");
  } else if (value.confirmation || value.repetitions !== 3) throw new Error("legacy protocol requires three repetitions");
  if (new Set(value.scenarios.map(s => s.name)).size !== value.scenarios.length)
    throw new Error("duplicate scenario name");
  for (const s of value.scenarios) {
    const ids = [...value.common_criteria, ...s.criteria].map(c => c.id);
    if (new Set(ids).size !== ids.length) throw new Error("duplicate criterion: " + s.name);
  }
  return value;
}
