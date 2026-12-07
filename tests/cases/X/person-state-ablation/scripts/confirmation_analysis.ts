/** Fixed-budget closing follow-up: blinded provenance and categorical paired analysis. */
import { readFileSync } from "node:fs";
import path from "node:path";
import { sha256 } from "../../../tools.ts";
import type { Protocol } from "./case_contract.ts";
import type { Trial } from "./execute_test.ts";
import type { RequestRecord } from "./provider_relay.ts";
import { blindItem, resultFromRecord } from "./blind_judge.ts";
import { failureRange, pairedDifference } from "./statistics.ts";
import type { Verdict } from "./statistics.ts";

type Judgment = { runs: Array<{ phase: string; criteria: Array<{ id: string; judgment: Verdict; observation: string; evidence: string[] }> }> };
export function validateBlindArtifacts(root: string, protocol: Protocol, trials: Trial[], trace: RequestRecord[], judgment: Judgment) {
  const data = path.join(root, "data");
  const provenance = JSON.parse(readFileSync(path.join(data, "judgment_provenance.json"), "utf8"));
  const calibration = JSON.parse(readFileSync(path.join(data, "calibration.json"), "utf8"));
  if (!calibration.passed || calibration.results.length !== 6 || calibration.results.some((r: any) => !r.passed))
    throw new Error("uncalibrated confirmation judge");
  for (const [field, file] of [["mapping_sha256", "blind_mapping.json"], ["input_manifest_sha256", "blind_inputs_manifest.json"], ["results_sha256", "blind_results.json"]])
    if (sha256(readFileSync(path.join(data, file!))) !== provenance[field!]) throw new Error("blind provenance mismatch");
  const mapping = JSON.parse(readFileSync(path.join(data, "blind_mapping.json"), "utf8")) as Array<{ opaque_id: string; phase: string }>;
  const manifest = JSON.parse(readFileSync(path.join(data, "blind_inputs_manifest.json"), "utf8"));
  const results = JSON.parse(readFileSync(path.join(data, "blind_results.json"), "utf8")) as Array<Record<string, any>>;
  const judgeTrace = JSON.parse(readFileSync(path.join(data, "judgment_provider_trace.json"), "utf8")) as RequestRecord[];
  if (mapping.length !== trials.length || results.length !== trials.length || new Set(mapping.map(m => m.phase)).size !== trials.length || new Set(mapping.map(m => m.opaque_id)).size !== trials.length)
    throw new Error("blind map does not cover each subject exactly once");
  const validFiles = new Map<string, string>();
  for (const entry of mapping) {
    if (!/^[a-f0-9]{20}$/.test(entry.opaque_id)) throw new Error("invalid opaque identifier");
    const trial = trials.find(t => t.phase === entry.phase);
    if (!trial) throw new Error("unmapped subject run");
    const scenario = protocol.scenarios.find(s => s.name === trial.scenario)!;
    const file = `blind/${entry.opaque_id}.json`, bytes = readFileSync(path.join(data, file));
    if (sha256(bytes) !== manifest[entry.opaque_id + ".json"]) throw new Error("blind input changed");
    const expectedItem = blindItem(trial, scenario, protocol, trace, entry.opaque_id,
      path.join(provenance.source_data_root ?? data, "trials", trial.phase));
    if (bytes.toString() !== JSON.stringify(expectedItem, null, 2) + "\n") throw new Error("blind input differs from original evidence");
    const result = results.find(r => r.opaque_id === entry.opaque_id);
    if (!result) throw new Error("blind verdict missing");
    const request = judgeTrace.find(r => r.id === result.request_id);
    if (!request || request.phase !== "judge-" + entry.opaque_id) throw new Error("judge response is not linked to its request");
    const body = request.request as Record<string, any>;
    if (sha256(body.messages?.[0]?.content ?? "") !== provenance.judge_instruction_sha256 ||
        JSON.stringify(JSON.parse(body.messages?.[1]?.content ?? "null")) !== JSON.stringify(expectedItem))
      throw new Error("judge received different evidence or instructions");
    const actual = resultFromRecord(expectedItem, request), actualVerdict = actual.verdict;
    if (JSON.stringify(actualVerdict) !== JSON.stringify(result.verdict) || actual.validation_error !== result.validation_error)
      throw new Error("stored verdict differs from provider output or declared unresolved fallback");
    const recorded = judgment.runs.find(r => r.phase === entry.phase)!;
    for (const observation of actualVerdict.observations) {
      const row = recorded.criteria.find(c => c.id === observation.criterion_id);
      if (row?.judgment !== observation.judgment || row.observation !== observation.rationale)
        throw new Error("unblinding changed a semantic verdict");
    }
    validFiles.set(file, sha256(bytes));
  }
  return validFiles;
}

export function confirmationStatistics(protocol: Protocol, trials: Trial[], judgment: Judgment) {
  const confidence = protocol.confirmation!.confidence_level;
  const byPhase = new Map(judgment.runs.map(r => [r.phase, r]));
  const scenes = protocol.scenarios.map(scenario => {
    const pairs = Array.from({ length: protocol.repetitions }, (_, index) => {
      const repetition = index + 1;
      return { baseline: trials.find(t => t.scenario === scenario.name && t.repetition === repetition && t.arm === "baseline")!,
        candidate: trials.find(t => t.scenario === scenario.name && t.repetition === repetition && t.arm === "nil-person-state")! };
    });
    const metrics = ["participation", ...protocol.common_criteria.map(c => c.id), ...scenario.criteria.map(c => c.id)].map(metric => {
      const values = pairs.map(pair => {
        const get = (trial: Trial): Verdict => metric === "participation"
          ? (trial.messages.length ? "contradicted" : "supported")
          : byPhase.get(trial.phase)!.criteria.find(c => c.id === metric)!.judgment;
        return { baseline: get(pair.baseline), candidate: get(pair.candidate) };
      });
      return { metric, meaning: metric === "participation" ? "Occurrence of a committed message; larger is not inherently better or worse" : "Violation of the declared criterion",
        baseline: failureRange(values.map(v => v.baseline), confidence), candidate: failureRange(values.map(v => v.candidate), confidence),
        paired: pairedDifference(values, confidence) };
    });
    const blocks = Array.from({ length: protocol.confirmation!.blocks }, (_, i) => {
      const runs = trials.filter(t => t.scenario === scenario.name && t.block === i + 1);
      return { block: i + 1, baseline_messages: runs.filter(t => t.arm === "baseline" && t.messages.length).length,
        candidate_messages: runs.filter(t => t.arm === "nil-person-state" && t.messages.length).length,
        runs: runs.length };
    });
    return { scenario: scenario.name, metrics, blocks };
  });
  return { confidence_level: confidence, scenes,
    limitations: ["Intervals assume independent trials with stable underlying probabilities; blocking and balanced order do not prove those assumptions.",
      "Difference intervals are conservative paired-discordance bounds, per metric; multiple comparisons are not jointly controlled.",
      "Unknown judgments widen the range rather than being counted as passes or discarded. Prior exploratory runs are excluded."] };
}

export function confirmationTable(statistics: ReturnType<typeof confirmationStatistics>) {
  const percent = (value: number) => (100 * value).toFixed(1) + "%";
  const rows = statistics.scenes.flatMap(scene => scene.metrics.map(metric => {
    const a = metric.baseline, b = metric.candidate, ci = metric.paired.confidence_range;
    return `| ${scene.scenario} / ${metric.metric} | ${a.failures}/${a.n}（未决${a.unresolved}） | ${b.failures}/${b.n}（未决${b.unresolved}） | [${percent(ci.lower)}, ${percent(ci.upper)}] |`;
  }));
  return `## 预先声明的分项比较\n\nparticipation 计的是发言发生，不是错误；其余行计条件违背。区间为 nil−原版的逐指标保守${100 * statistics.confidence_level}%配对差值范围。\n\n| 场景 / 指标 | 原版 | nil版 | 差值区间 |\n| --- | --- | --- | --- |\n${rows.join("\n")}\n\n${statistics.limitations.map(l => "- " + l).join("\n")}\n\n`;
}
