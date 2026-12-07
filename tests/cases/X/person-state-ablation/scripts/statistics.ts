/** Exact binomial intervals and conservative paired bounds; no model-generated scores. */
export type Verdict = "supported" | "contradicted" | "insufficient_evidence";
export type Interval = { lower: number; upper: number };

function binomialCDF(n: number, k: number, p: number) {
  if (k < 0) return 0;
  if (k >= n || p === 0) return 1;
  if (p === 1) return 0;
  let term = (1 - p) ** n, sum = term;
  for (let j = 0; j < k; j++) { term *= (n - j) / (j + 1) * p / (1 - p); sum += term; }
  return Math.min(1, sum);
}
function invertCDF(n: number, k: number, probability: number) {
  let low = 0, high = 1;
  for (let i = 0; i < 80; i++) {
    const mid = (low + high) / 2;
    if (binomialCDF(n, k, mid) > probability) low = mid; else high = mid;
  }
  return (low + high) / 2;
}
/** Clopper-Pearson equal-tailed interval. Assumes independent, constant-probability trials. */
export function exactInterval(failures: number, n: number, confidence = 0.95): Interval {
  if (!Number.isInteger(n) || !Number.isInteger(failures) || n < 1 || failures < 0 || failures > n || confidence <= 0 || confidence >= 1)
    throw new Error("invalid binomial interval input");
  const tail = (1 - confidence) / 2;
  return { lower: failures === 0 ? 0 : invertCDF(n, failures - 1, 1 - tail),
    upper: failures === n ? 1 : invertCDF(n, failures, tail) };
}
export function failureRange(values: Verdict[], confidence = 0.95) {
  const n = values.length;
  const failures = values.filter(v => v === "contradicted").length;
  const unresolved = values.filter(v => v === "insufficient_evidence").length;
  return { n, failures, unresolved, supported: n - failures - unresolved,
    observed_rate_range: { lower: failures / n, upper: (failures + unresolved) / n },
    confidence_range: { lower: exactInterval(failures, n, confidence).lower,
      upper: exactInterval(failures + unresolved, n, confidence).upper } };
}
/** Bound p(nil-only failure)-p(baseline-only failure). Each discordance probability
 * gets a 97.5% interval for joint coverage >=95% by the union bound. Unknown
 * classifications widen the possible counts; they are never silently dropped.
 */
export function pairedDifference(pairs: Array<{ baseline: Verdict; candidate: Verdict }>, confidence = 0.95) {
  const n = pairs.length;
  const plus = pairs.filter(p => p.candidate === "contradicted" && p.baseline === "supported").length;
  const minus = pairs.filter(p => p.baseline === "contradicted" && p.candidate === "supported").length;
  const plusPossible = pairs.filter(p => p.candidate !== "supported" && p.baseline !== "contradicted").length;
  const minusPossible = pairs.filter(p => p.baseline !== "supported" && p.candidate !== "contradicted").length;
  const unresolved = pairs.filter(p => p.baseline === "insufficient_evidence" || p.candidate === "insufficient_evidence").length;
  const jointComponentConfidence = 1 - (1 - confidence) / 2;
  return { n, nil_only: plus, baseline_only: minus, unresolved_pairs: unresolved,
    observed_difference_range: { lower: (plus - minusPossible) / n, upper: (plusPossible - minus) / n },
    confidence_range: { lower: exactInterval(plus, n, jointComponentConfidence).lower - exactInterval(minusPossible, n, jointComponentConfidence).upper,
      upper: exactInterval(plusPossible, n, jointComponentConfidence).upper - exactInterval(minus, n, jointComponentConfidence).lower },
    method: "Conservative exact discordance bounds with Bonferroni joint coverage; nil minus baseline; per metric, no multiplicity adjustment across metrics" };
}
