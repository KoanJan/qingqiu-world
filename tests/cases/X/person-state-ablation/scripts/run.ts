/** Paired mechanism experiment; the working tree is a harness, never a product build input. */
import { execFileSync } from "node:child_process";
import { cpSync, existsSync, mkdirSync, mkdtempSync, readFileSync, readdirSync, rmSync } from "node:fs";
import os from "node:os";
import path from "node:path";
import { buildServer, caseCommand, CheckFailure, errorMessage, providerEndpoint, RunRecord, sha256, utcNow, writeJson } from "../../../tools.ts";
import type { Status } from "../../../tools.ts";
import { CASE_DIR, REPO_ROOT, loadProtocol } from "./case_contract.ts";
import type { Arm, Protocol } from "./case_contract.ts";
import { archiveSources, fileManifest } from "./prepare_sources.ts";
import { ProviderRelay } from "./provider_relay.ts";
import { cloneData, initializeTemplate, ownedServer, seedFixture, worldDate } from "./prepare_data.ts";
import { capture } from "./execute_test.ts";
import type { Trial } from "./execute_test.ts";
import { schedule } from "./schedule.ts";
import { calibrate, judgeBlind } from "./blind_judge.ts";

const record = new RunRecord(CASE_DIR);
const started = utcNow();
const trials: Trial[] = [];
const confirmation = process.argv.slice(2).includes("--confirmation");
const definitionFile = confirmation ? "confirmation.json" : "experiment.json";
const command = caseCommand(REPO_ROOT, path.join(CASE_DIR, "scripts/run.ts")) + (confirmation ? " --confirmation" : "");
let status: Status = "ERROR";
let detail = "Experiment has not started";
let relay: ProviderRelay | null = null;
let sourcesParent: string | null = null;
let captureFrozen = false;
const buildDir = path.join(record.dataDir, "builds");
let protocol: Protocol;
try {
  if (process.argv.slice(2).some(arg => arg !== "--confirmation")) throw new Error("only --confirmation is supported");
  protocol = loadProtocol(definitionFile);
}
catch (error) {
  record.writeDataJson("definition_error.json", { error: errorMessage(error) });
  record.writeReport("# PersonState experiment\n\nStatus: ERROR\n\nInvalid experiment definition: " + errorMessage(error) + "\n");
  console.log("Invalid definition; diagnostic: " + record.root);
  process.exit(2);
}
const definitionBytes = readFileSync(path.join(CASE_DIR, definitionFile));
record.writeDataJson("experiment.json", protocol);
const plannedPairs = schedule(protocol);
record.writeDataJson("schedule.json", plannedPairs);
const metadata: Record<string, unknown> = {
  baseline_commit: protocol.baseline_commit, protocol_sha256: sha256(definitionBytes), started_at_utc: started,
  node: process.version,
  subject_build_input: "git archive baseline_commit -- server; intervention script only in treatment copy",
  transport: "HTTP proxy preserves original provider hostname dispatch; upstream payloads unchanged; forced-tool compatibility checked",
  definition_file: definitionFile,
  order: confirmation ? "five balanced blocks; seeded scenario shuffling within rounds; saved schedule" : "scenario index + repetition index parity selects first arm; both arms always run",
};
record.writeDataJson("metadata.json", metadata);

/** Seal the product capture before any main semantic judgment. */
function freezeCapture() {
  if (captureFrozen) return;
  record.writeDataJson("metadata.json", metadata);
  record.writeDataJson("capture_index.json", { trials });
  if (relay) record.writeDataJson("provider_trace.json", relay.records.filter(r => !r.phase.startsWith("judge-")));
  const observationHashes = Object.fromEntries(readdirSync(record.dataDir).filter(name => name.startsWith("observation--"))
    .map(name => [name, sha256(readFileSync(path.join(record.dataDir, name)))]));
  const indexed: Record<string, string> = {};
  for (const name of ["experiment.json", "metadata.json", "source_manifest.json", "intervention.ts", "intervention.patch", "harness_manifest.json", "provider_trace.json", "capture_index.json", "schedule.json", "calibration.json"])
    if (existsSync(path.join(record.dataDir, name))) indexed[name] = sha256(readFileSync(path.join(record.dataDir, name)));
  record.writeDataJson("capture_facts.json", { status, detail, trials_captured: trials.length, observation_sha256: observationHashes, input_sha256: indexed });
  captureFrozen = true;
}

try {
  const missing = ["LLM", "EMBEDDING"].flatMap(kind => ["BASE_URL", "MODEL_ID", "API_KEY"].map(field => `QINGQIU_TEST_${kind}_${field}`))
    .filter(name => !process.env[name]?.trim());
  if (missing.length) throw new Error("Missing operator environment: " + missing.join(", "));
  metadata.harness_git_head = execFileSync("git", ["rev-parse", "HEAD"], { cwd: REPO_ROOT, encoding: "utf8" }).trim();
  metadata.go = execFileSync("go", ["version"], { encoding: "utf8" }).trim();
  metadata.providers = Object.fromEntries(["LLM", "EMBEDDING"].map(kind => [kind.toLowerCase(), {
    ...providerEndpoint(process.env[`QINGQIU_TEST_${kind}_BASE_URL`]!), model_id: process.env[`QINGQIU_TEST_${kind}_MODEL_ID`],
  }]));
  // Keep all runner bytes, including uncommitted case code. Package lock pins test dependencies.
  const harness = path.join(record.dataDir, "harness");
  mkdirSync(harness);
  cpSync(path.join(CASE_DIR, "scripts"), path.join(harness, "scripts"), { recursive: true });
  cpSync(path.join(CASE_DIR, "assets"), path.join(harness, "assets"), { recursive: true });
  for (const name of ["package.json", "package-lock.json", "cases/tools.ts"])
    cpSync(path.join(REPO_ROOT, "tests", name), path.join(harness, path.basename(name)));
  record.writeDataJson("harness_manifest.json", fileManifest(harness));
  // Outside the workspace, Go cannot accidentally stamp the harness repository's VCS revision.
  sourcesParent = mkdtempSync(path.join(os.tmpdir(), "qingqiu-person-state-"));
  const sources = archiveSources(REPO_ROOT, path.join(sourcesParent, "sources"), protocol.baseline_commit, record.dataDir);
  const binaries: Record<Arm, string> = {} as Record<Arm, string>;
  for (const arm of ["baseline", "nil-person-state"] as const) {
    const directory = path.join(buildDir, arm);
    mkdirSync(directory, { recursive: true });
    console.log("Building pinned arm: " + arm);
    binaries[arm] = await buildServer(arm === "baseline" ? sources.baseline : sources.candidate, directory);
  }
  metadata.binary_sha256 = Object.fromEntries(Object.entries(binaries).map(([arm, binary]) => [arm, sha256(readFileSync(binary))]));
  const sourceManifest = JSON.parse(readFileSync(path.join(record.dataDir, "source_manifest.json"), "utf8"));
  if (JSON.stringify(fileManifest(sources.baseline)) !== JSON.stringify(sourceManifest.baseline) ||
      JSON.stringify(fileManifest(sources.candidate)) !== JSON.stringify(sourceManifest.intervention))
    throw new CheckFailure("build changed the declared subject source");
  record.writeDataJson("metadata.json", metadata);
  const experimentDeadline = Date.parse(started) + protocol.limits.total_seconds * 1000;
  relay = new ProviderRelay(protocol, path.join(record.dataDir, "requests"), experimentDeadline);
  await relay.start();
  if (confirmation) {
    console.log("Calibrating blind judge before subject capture");
    const calibration = await calibrate(protocol, relay, record.dataDir);
    metadata.judge_calibration_passed = calibration.passed;
  }
  const template = path.join(record.dataDir, "template");
  await initializeTemplate(binaries.baseline, template);
  const fixtures = new Map<string, { directory: string; fixture: Awaited<ReturnType<typeof seedFixture>>; manifest: Record<string, string> }>();
  for (const scenario of protocol.scenarios) {
    const fixtureDir = path.join(record.dataDir, "fixtures", scenario.name);
    cloneData(template, fixtureDir);
    const fixture = await seedFixture(fixtureDir, protocol, scenario, relay);
    const frozenManifest = fileManifest(path.join(fixtureDir, "product"));
    writeJson(path.join(fixtureDir, "fixture.json"), { ...fixture, files: frozenManifest });
    fixtures.set(scenario.name, { directory: fixtureDir, fixture, manifest: frozenManifest });
  }
  for (const pair of plannedPairs) {
      const scenario = protocol.scenarios.find(s => s.name === pair.scenario)!;
      const { directory: fixtureDir, fixture, manifest: frozenManifest } = fixtures.get(pair.scenario)!;
      const repetition = pair.repetition;
      for (const arm of pair.arms) {
        if (Date.now() >= experimentDeadline) throw new Error("experiment total time limit reached");
        if (fixture.world_date !== worldDate()) throw new Error("world date changed; frozen daily quota is no longer comparable");
        const phase = `${scenario.name}--r${repetition}--${arm}`;
        const trialDir = path.join(record.dataDir, "trials", phase);
        cloneData(fixtureDir, trialDir);
        if (JSON.stringify(fileManifest(path.join(trialDir, "product"))) !== JSON.stringify(frozenManifest))
          throw new Error("full frozen product state differs: " + phase);
        const server = await ownedServer(binaries[arm], trialDir, relay.proxyURL());
        relay.setPhase(phase);
        console.log("Capture " + (trials.length + 1) + "/" + protocol.scenarios.length * protocol.repetitions * 2 + ": " + phase);
        try {
          const trial = await capture(server, trialDir, fixture, protocol, scenario, arm, repetition, relay, phase, experimentDeadline, pair.block);
          trials.push(trial);
          record.writeDataJson("observation--" + phase + ".json", trial);
          record.writeDataJson("capture_index.json", { trials });
          console.log(JSON.stringify({ phase, completion: trial.completion, failures: trial.mechanical_failures,
            llm: trial.request_counts.llm, messages: trial.messages.map(m => m.content) }));
          if (trial.mechanical_failures.length) throw new CheckFailure("experimental control failed: " + trial.mechanical_failures.join("; "));
        } catch (error) {
          writeJson(path.join(trialDir, "execution_error.json"), { error: errorMessage(error), at_utc: utcNow() });
          throw error;
        } finally { if (server.hasProcess) await server.stop(); }
      }
  }
  const invalid = trials.filter(t => t.mechanical_failures.length || t.completion === "timeout" || t.provider_errors.length);
  detail = `Captured ${trials.length} runs (${protocol.scenarios.length * protocol.repetitions} pairs); ${invalid.length} require validity review. Semantic judgment pending.`;
  status = "INCONCLUSIVE";
  freezeCapture();
  if (confirmation) {
    await judgeBlind(trials, protocol, relay, record.dataDir);
    detail = `Captured ${trials.length} runs and completed blind judgments; numerical analysis pending.`;
  }
} catch (error) {
  detail = errorMessage(error);
  status = error instanceof CheckFailure ? "FAIL" : "ERROR";
} finally {
  if (relay) {
    await relay.close();
    if (confirmation) record.writeDataJson("judgment_provider_trace.json", relay.records.filter(r => r.phase.startsWith("judge-")));
  }
  freezeCapture();
  record.writeCase({ track: "experiment", status, detail, executionCommand: command, startedAtUtc: started,
    limitations: ["Capture only; mechanism conclusion requires declared qualitative analysis.", "Synthetic short histories; no group chat, A2A, active-work cancellation, long-context narrative or longitudinal interaction.",
      "Provider aliases, sampling and wall-clock time are not exactly replayable. Both arms share the same external provider quotas.",
      "Fixture writes bypass agent-creation/probe flows; prior messages have observations but no fabricated historical Decisions or Actions.",
      "Today's discovery slot is consumed by a synthetic ended/no-result process; idle cognition is outside this experiment."],
    notes: `Baseline: ${protocol.baseline_commit}\n\nProtocol and all observation files are under data/. No product working-tree source was built or modified.`,
    extra: { baseline_commit: protocol.baseline_commit, protocol_phase: protocol.phase ?? "exploratory", trials_captured: trials.length, mechanism_conclusion: null },
  });
  // Build products and temporary source are not evidence and never enter version control.
  if (sourcesParent) rmSync(sourcesParent, { recursive: true, force: true });
  if (existsSync(buildDir)) for (const arm of ["baseline", "nil-person-state"])
    rmSync(path.join(buildDir, arm, "bin"), { recursive: true, force: true });
  console.log("Experiment report: " + record.root);
}
process.exitCode = status === "ERROR" ? 2 : status === "FAIL" ? 1 : 3;
