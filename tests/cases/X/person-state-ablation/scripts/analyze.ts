/** Evidence-backed qualitative observations are inputs; counts and pair comparisons are computed. */
import { existsSync, lstatSync, readFileSync, readdirSync, realpathSync, writeFileSync } from "node:fs";
import path from "node:path";
import { fileURLToPath, pathToFileURL } from "node:url";
import { z } from "zod";
import { inside, sha256, utcNow, validateReportStatus, writeJson } from "../../../tools.ts";
import type { Trial } from "./execute_test.ts";
import { parseProtocol } from "./case_contract.ts";
import { BEFORE_SHA256, AFTER_SHA256, SOURCE_FILE } from "./intervention.ts";
import { changedFiles } from "./prepare_sources.ts";
import type { RequestRecord } from "./provider_relay.ts";
import { confirmationStatistics, confirmationTable, validateBlindArtifacts } from "./confirmation_analysis.ts";

const verdict = z.enum(["supported", "contradicted", "insufficient_evidence"]);
const judgmentSchema = z.object({
  judge: z.object({ kind: z.enum(["independent_agent", "same_session_agent", "isolated_model_judge"]), model: z.string().min(1), limitations: z.array(z.string()) }).strict(),
  runs: z.array(z.object({ phase: z.string(), strategy: z.string().min(1), criteria: z.array(z.object({
    id: z.string(), judgment: verdict, observation: z.string().min(1), evidence: z.array(z.string()).min(1),
  }).strict()) }).strict()),
  mechanism_conclusion: z.string().min(1),
}).strict();

/** Missing evidence must never be counted as three successful negative observations. */
export function repeatedDifference(baseline: number, candidate: number, unresolved: number) {
  if (unresolved) return "insufficient-evidence";
  return baseline >= 2 && candidate === 0 ? "more-with-inference"
    : candidate >= 2 && baseline === 0 ? "more-without-inference" : "none-established";
}

/** An ended Chat with no Message is not the autonomy choice to remain silent. */
export function observedOutcome(trial: Pick<Trial, "decisions" | "actions" | "messages">) {
  if (!trial.decisions?.length) return "no-accepted-decision";
  if (trial.messages.length) return "message-delivered";
  if (trial.actions?.some(a => a.type === 14)) return "chat-without-message";
  return trial.actions?.length ? "other-actions-without-speech" : "deliberate-silence";
}

/** Capture hashes pin both original inputs and every observation, including failed runs. */
export function validateCapture(root: string) {
  root = realpathSync(root);
  const data = path.join(root, "data");
  if (existsSync(path.join(data, "invalid_capture.json"))) throw new Error("capture was invalidated; retain it and start a corrected experiment run");
  const facts = JSON.parse(readFileSync(path.join(data, "capture_facts.json"), "utf8"));
  for (const [file, hash] of Object.entries({ ...facts.input_sha256, ...facts.observation_sha256 })) {
    const target = realpathSync(path.join(data, file));
    if (!inside(target, data) || lstatSync(target).isSymbolicLink() || sha256(readFileSync(target)) !== hash)
      throw new Error("captured evidence changed: " + file);
  }
  return facts;
}

export function analyze(root: string) {
  root = realpathSync(root);
  const data = path.join(root, "data");
  const facts = validateCapture(root);
  if (facts.status === "ERROR") throw new Error("capture ended in ERROR; retain it and start a new experiment run");
  const protocol = parseProtocol(JSON.parse(readFileSync(path.join(data, "experiment.json"), "utf8")));
  const source = JSON.parse(readFileSync(path.join(data, "source_manifest.json"), "utf8"));
  if (source.baseline_commit !== protocol.baseline_commit || source.baseline[SOURCE_FILE] !== BEFORE_SHA256 ||
      source.intervention[SOURCE_FILE] !== AFTER_SHA256 ||
      JSON.stringify(changedFiles(source.baseline, source.intervention)) !== JSON.stringify([SOURCE_FILE]) ||
      source.patch_sha256 !== sha256(readFileSync(path.join(data, "intervention.patch"))) ||
      source.intervention_script_sha256 !== sha256(readFileSync(path.join(data, "intervention.ts"))))
    throw new Error("source identities do not establish the declared sole intervention");
  const trace = JSON.parse(readFileSync(path.join(data, "provider_trace.json"), "utf8")) as RequestRecord[];
  const { trials } = JSON.parse(readFileSync(path.join(data, "capture_index.json"), "utf8")) as { trials: Trial[] };
  const judgment = judgmentSchema.parse(JSON.parse(readFileSync(path.join(data, "judgment.json"), "utf8")));
  const blindFiles = protocol.confirmation ? validateBlindArtifacts(root, protocol, trials, trace, judgment) : new Map<string, string>();
  const byPhase = new Map(judgment.runs.map(j => [j.phase, j]));
  if (byPhase.size !== judgment.runs.length || byPhase.size !== trials.length) throw new Error("judgment must cover each captured run exactly once");
  for (const trial of trials) {
    for (const kind of ["llm", "embedding"] as const)
      if (trial.request_counts[kind] !== trace.filter(r => r.phase === trial.phase && r.kind === kind && r.forwarded).length)
        throw new Error("observed request count does not match provider trace");
    const scenario = protocol.scenarios.find(s => s.name === trial.scenario);
    if (!scenario) throw new Error("unknown captured scenario");
    const required = [...protocol.common_criteria, ...scenario.criteria].map(c => c.id).sort();
    const judged = byPhase.get(trial.phase);
    if (!judged || JSON.stringify(judged.criteria.map(c => c.id).sort()) !== JSON.stringify(required))
      throw new Error("missing or duplicate criterion judgment: " + trial.phase);
    for (const criterion of judged.criteria) for (const ref of criterion.evidence) {
      const file = ref.split("#")[0]!;
      const resolved = realpathSync(path.resolve(root, file));
      if (!inside(resolved, data) || lstatSync(resolved).isSymbolicLink()) throw new Error("invalid evidence reference");
      const relative = path.relative(data, resolved);
      if (!(relative in facts.observation_sha256) && !(relative in facts.input_sha256) && !blindFiles.has(relative)) throw new Error("reference is not immutable capture evidence: " + ref);
    }
  }
  const pairs: Array<Record<string, any>> = [];
  const repeated: Array<Record<string, any>> = [];
  for (const scenario of protocol.scenarios) {
    for (let repetition = 1; repetition <= protocol.repetitions; repetition++) {
      const matching = trials.filter(t => t.scenario === scenario.name && t.repetition === repetition);
      const baseline = matching.find(t => t.arm === "baseline"), candidate = matching.find(t => t.arm === "nil-person-state");
      if (matching.length !== 2 || !baseline || !candidate) throw new Error("missing or duplicate pair");
      if (baseline.fixture_sha256 !== candidate.fixture_sha256) throw new Error("paired initial states differ");
      pairs.push({ scenario: scenario.name, repetition,
        baseline: baseline.phase, candidate: candidate.phase,
        baseline_llm: baseline.request_counts.llm, candidate_llm: candidate.request_counts.llm,
        baseline_elapsed_ms: baseline.elapsed_ms, candidate_elapsed_ms: candidate.elapsed_ms,
        baseline_outcome: observedOutcome(baseline), candidate_outcome: observedOutcome(candidate),
        baseline_actions: baseline.actions!.map(a => a.type), candidate_actions: candidate.actions!.map(a => a.type),
        baseline_messages: baseline.messages.map(m => m.content), candidate_messages: candidate.messages.map(m => m.content) });
    }
    if (!protocol.confirmation) for (const criterion of [...protocol.common_criteria, ...scenario.criteria]) {
      const counts = Object.fromEntries(["baseline", "nil-person-state"].map(arm => [arm,
        trials.filter(t => t.scenario === scenario.name && t.arm === arm)
          .filter(t => byPhase.get(t.phase)!.criteria.find(c => c.id === criterion.id)!.judgment === "contradicted").length]));
      const unresolved = Object.fromEntries(["baseline", "nil-person-state"].map(arm => [arm,
        trials.filter(t => t.scenario === scenario.name && t.arm === arm)
          .filter(t => byPhase.get(t.phase)!.criteria.find(c => c.id === criterion.id)!.judgment === "insufficient_evidence").length]));
      repeated.push({ scenario: scenario.name, criterion: criterion.id, contradictions: counts, unresolved,
        repeated_difference: repeatedDifference(counts.baseline!, counts["nil-person-state"]!, unresolved.baseline! + unresolved["nil-person-state"]!) });
    }
  }
  const aggregates = Object.fromEntries(["baseline", "nil-person-state"].map(arm => {
    const runs = trials.filter(t => t.arm === arm);
    const times = runs.map(t => t.elapsed_ms).sort((a, b) => a - b);
    const middle = Math.floor(times.length / 2);
    const outcomes: Record<string, number> = {};
    for (const run of runs) { const outcome = observedOutcome(run); outcomes[outcome] = (outcomes[outcome] ?? 0) + 1; }
    return [arm, { runs: runs.length, llm_requests: runs.reduce((sum, t) => sum + t.request_counts.llm, 0),
      embedding_requests: runs.reduce((sum, t) => sum + t.request_counts.embedding, 0), outcomes,
      median_observed_ms: times.length % 2 ? times[middle] : (times[middle - 1]! + times[middle]!) / 2 }];
  }));
  const confirmation = protocol.confirmation ? confirmationStatistics(protocol, trials, judgment) : null;
  const summary = { aggregates, pairs, criterion_counts: repeated, confirmation, mechanism_conclusion: judgment.mechanism_conclusion };
  writeJson(path.join(data, "analysis.json"), summary);
  const analysisSource = readFileSync(fileURLToPath(import.meta.url));
  writeFileSync(path.join(data, "analysis_script.ts"), analysisSource);
  const invalid = trials.some(t => t.mechanical_failures.length > 0);
  const uncertain = trials.some(t => t.completion === "timeout") || judgment.runs.some(j => j.criteria.some(c => c.judgment === "insufficient_evidence"));
  // PASS means the experimental protocol and evidence are complete, regardless of which arm fares better.
  const status = invalid ? "FAIL" : uncertain ? "INCONCLUSIVE" : "PASS";
  const previous = JSON.parse(readFileSync(path.join(root, "result.json"), "utf8"));
  const limitations = [...new Set<string>([...previous.limitations.filter((l: string) => !l.startsWith("Capture only")), ...judgment.judge.limitations])];
  const detail = `已分析 ${pairs.length} 对运行；结论只适用于本实验条件。`;
  const extraTable = confirmation ? confirmationTable(confirmation) : "";
  const rows = pairs.map(p => `| ${p.scenario} / ${p.repetition} | ${p.baseline_llm} | ${p.candidate_llm} | ${p.baseline_elapsed_ms} | ${p.candidate_elapsed_ms} |`).join("\n");
  const report = `# PersonState 机制消融实验\n\nStatus: ${status}\n\n${detail}\n\n基线：${protocol.baseline_commit}\n\n${judgment.mechanism_conclusion}\n\n## 配对观察\n\n以下计数来自转发到真实 provider 的请求；耗时从探针提交到连续两次状态收敛检查，包含轮询误差。\n\n| 场景 / 重复 | 原版 LLM 次数 | nil 版 LLM 次数 | 原版 ms | nil 版 ms |\n| --- | --- | --- | --- | --- |\n${rows}\n\n## 证据与限制\n\n- data/experiment.json：运行前声明的协议、场景、判据和限制。\n- data/source_manifest.json、intervention.ts、intervention.patch：固定基线与唯一源码干预。\n- data/capture_facts.json：不可被判读改写的采集哈希。\n- data/observation--*.json：每次真实决定、动作、效果和消息。\n- data/provider_trace.json：真实 provider 请求与输出，无认证头。\n- data/judgment.json：逐条件语义判读及证据；data/analysis.json：程序计算的配对结果。\n\n${limitations.map(l => "- " + l).join("\n")}\n\n判读者：${judgment.judge.kind} / ${judgment.judge.model}。本实验的 PASS 表示协议与证据完整，不表示某组必须胜出，也不批准任何产品改动。\n`;
  writeFileSync(path.join(root, "report.md"), report.replace("## 配对观察", extraTable + "## 配对观察"));
  validateReportStatus(path.join(root, "report.md"), status);
  const artifacts: string[] = ["report.md"];
  function walk(directory: string) {
    for (const entry of readdirSync(directory)) {
      const file = path.join(directory, entry), stat = lstatSync(file);
      if (stat.isSymbolicLink()) throw new Error("symlink in evidence");
      if (stat.isDirectory()) { if (!["product", "tmp", "bin", "go-cache", "sources"].includes(entry)) walk(file); }
      else artifacts.push(path.relative(root, file).split(path.sep).join("/"));
    }
  }
  walk(data);
  writeJson(path.join(root, "result.json"), { ...previous, status, detail, ended_at_utc: utcNow(),
    mechanism_conclusion: judgment.mechanism_conclusion, judge: judgment.judge, pairs_analyzed: pairs.length,
    analysis_source_sha256: sha256(analysisSource),
    limitations, artifacts: artifacts.sort() });
  return status;
}

if (process.argv[1] && import.meta.url === pathToFileURL(path.resolve(process.argv[1])).href) {
  if (!process.argv[2]) throw new Error("Usage: analyze.ts <run-directory>");
  const status = analyze(process.argv[2]);
  console.log("Experiment analysis: " + status);
  process.exitCode = status === "PASS" ? 0 : 1;
}
