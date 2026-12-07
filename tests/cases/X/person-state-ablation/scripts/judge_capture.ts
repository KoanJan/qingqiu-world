/** Continue judgment of a sealed capture; never execute or replace subject runs. */
import { cpSync, existsSync, mkdirSync, readFileSync, renameSync } from "node:fs";
import path from "node:path";
import { providerEndpoint, sha256, utcNow, writeJson } from "../../../tools.ts";
import { validateCapture } from "./analyze.ts";
import { CASE_DIR, parseProtocol } from "./case_contract.ts";
import { judgeBlind } from "./blind_judge.ts";
import { fileManifest } from "./prepare_sources.ts";
import { ProviderRelay } from "./provider_relay.ts";
import type { RequestRecord } from "./provider_relay.ts";
import type { Trial } from "./execute_test.ts";

if (!process.argv[2]) throw new Error("Usage: judge_capture.ts <sealed-run-directory>");
const root = path.resolve(process.argv[2]), data = path.join(root, "data");
const facts = validateCapture(root);
if (facts.status !== "INCONCLUSIVE") throw new Error("expected a complete capture awaiting judgment");
const protocol = parseProtocol(JSON.parse(readFileSync(path.join(data, "experiment.json"), "utf8")));
if (!protocol.confirmation) throw new Error("confirmation capture required");
const { trials } = JSON.parse(readFileSync(path.join(data, "capture_index.json"), "utf8")) as { trials: Trial[] };
if (trials.length !== 120) throw new Error("all subject runs must already be sealed");
const calibration = JSON.parse(readFileSync(path.join(data, "calibration.json"), "utf8"));
if (!calibration.passed) throw new Error("original calibration did not pass");
const oldJudgments = JSON.parse(readFileSync(path.join(data, "judgment_provider_trace.json"), "utf8")) as RequestRecord[];
if (existsSync(path.join(data, "judgment_provenance.json"))) throw new Error("completed blind judgments cannot be repeated");
const metadata = JSON.parse(readFileSync(path.join(data, "metadata.json"), "utf8"));
for (const kind of ["LLM", "EMBEDDING"]) {
  for (const field of ["BASE_URL", "MODEL_ID", "API_KEY"])
    if (!process.env[`QINGQIU_TEST_${kind}_${field}`]?.trim()) throw new Error("missing provider environment");
  const original = metadata.providers[kind.toLowerCase()];
  const current = providerEndpoint(process.env[`QINGQIU_TEST_${kind}_BASE_URL`]!);
  if (original.sha256 !== current.sha256 || original.model_id !== process.env[`QINGQIU_TEST_${kind}_MODEL_ID`])
    throw new Error("judgment continuation changed provider configuration");
}
const deadline = Date.parse(metadata.started_at_utc) + protocol.limits.total_seconds * 1000;
if (Date.now() >= deadline) throw new Error("original experiment deadline expired");
const trace = JSON.parse(readFileSync(path.join(data, "provider_trace.json"), "utf8")) as RequestRecord[];
const diagnostic = path.join(data, "diagnostics", "blind-path-leak");
mkdirSync(diagnostic, { recursive: true });
if (!oldJudgments.length) {
  if (existsSync(path.join(data, "blind"))) renameSync(path.join(data, "blind"), path.join(diagnostic, "blind"));
  for (const file of ["result.json", "report.md"]) cpSync(path.join(root, file), path.join(diagnostic, file));
}
const suffix = String(Date.now());
const harness = path.join(data, "judgment_harness--" + suffix);
cpSync(path.join(CASE_DIR, "scripts"), harness, { recursive: true });
writeJson(path.join(data, "judgment_continuation--" + suffix + ".json"), {
  started_at_utc: utcNow(), reason: oldJudgments.length ? "Reuse every existing raw judge response without repeating calls; accept input-root JSON pointers and preserve unusable answers as unresolved. Judge instructions and criteria unchanged."
    : "Before any main judge request, the path-leak guard stopped blind material generation. Replace exact owned trial prefixes in judgment copies only.",
  original_capture_facts_sha256: sha256(readFileSync(path.join(data, "capture_facts.json"))),
  original_forwarded: Object.fromEntries(["llm", "embedding"].map(kind => [kind, trace.filter(r => r.kind === kind && r.forwarded).length])),
  deadline_utc: new Date(deadline).toISOString(), harness_manifest: fileManifest(harness),
  subject_runs_repeated: 0, judge_requests_repeated: 0, original_judge_responses_reused: oldJudgments.length,
});
const relay = new ProviderRelay(protocol, path.join(data, "requests"), deadline, [...trace, ...oldJudgments]);
try {
  await relay.start();
  await judgeBlind(trials, protocol, relay, data);
} finally {
  await relay.close();
  writeJson(path.join(data, "judgment_provider_trace.json"), relay.records.filter(r => r.phase.startsWith("judge-")));
}
validateCapture(root);
console.log("Blind judgments complete; capture unchanged: " + root);
