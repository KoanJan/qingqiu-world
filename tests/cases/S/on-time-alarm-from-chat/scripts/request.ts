/** Materialize a precise request immediately before chat; the model never computes a relative deadline. */
import type { OnTimeScenario } from "./case_contract.ts";
export type RequestInstance = { generated_at: string; trigger_at: string; text: string };

export function createRequest(s: OnTimeScenario, now = Date.now()): RequestInstance {
  const base = Math.floor(now / 1000) * 1000;
  const generated_at = new Date(base).toISOString().replace(".000Z", "Z");
  const trigger_at = new Date(base + s.lead_time_seconds * 1000).toISOString().replace(".000Z", "Z");
  return { generated_at, trigger_at, text: s.request_template.replace("{trigger_at}", trigger_at) };
}
export function validRequest(s: OnTimeScenario, request: RequestInstance): boolean {
  if (!Number.isFinite(Date.parse(request.generated_at))) return false;
  const expected = createRequest(s, Date.parse(request.generated_at));
  return request.generated_at === expected.generated_at && request.trigger_at === expected.trigger_at && request.text === expected.text;
}
