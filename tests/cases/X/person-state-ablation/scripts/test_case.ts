/** Offline checks of the experiment's causal controls, not of model wording. */
import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import { mkdtempSync, mkdirSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import http from "node:http";
import { once } from "node:events";
import os from "node:os";
import path from "node:path";
import { test } from "node:test";
import { sha256 } from "../../../tools.ts";
import { applyIntervention, BEFORE_SHA256, AFTER_SHA256, SOURCE_FILE } from "./intervention.ts";
import { archiveSources, changedFiles, fileManifest } from "./prepare_sources.ts";
import { CASE_DIR, REPO_ROOT, loadProtocol } from "./case_contract.ts";
import { compatibilityPreserved, ProviderRelay } from "./provider_relay.ts";
import { observedOutcome, repeatedDifference, validateCapture } from "./analyze.ts";
import { sqlTimestamp } from "./prepare_data.ts";
import { schedule } from "./schedule.ts";
import { exactInterval, failureRange, pairedDifference } from "./statistics.ts";
import { blindItem, validateVerdict, resultFromRecord } from "./blind_judge.ts";
import type { Trial } from "./execute_test.ts";
import type { RequestRecord } from "./provider_relay.ts";

test("pinned export ignores HEAD and local edits; intervention is exact and fail-closed", t => {
  const temp = mkdtempSync(path.join(os.tmpdir(), "qingqiu-ablation-"));
  t.after(() => rmSync(temp, { recursive: true, force: true }));
  const repo = path.join(temp, "repository");
  mkdirSync(path.dirname(path.join(repo, SOURCE_FILE)), { recursive: true });
  const baseline = execFileSync("git", ["show", loadProtocol().baseline_commit + ":" + SOURCE_FILE], { cwd: REPO_ROOT });
  writeFileSync(path.join(repo, SOURCE_FILE), baseline);
  execFileSync("git", ["init", "-q"], { cwd: repo });
  const git = (args: string[]) => execFileSync("git", ["-c", "user.name=Experiment unit test", "-c", "user.email=test@example.invalid", ...args], { cwd: repo, encoding: "utf8" });
  git(["add", "."]); git(["commit", "-qm", "baseline fixture"]);
  const commit = git(["rev-parse", "HEAD"]).trim();
  writeFileSync(path.join(repo, SOURCE_FILE), "different current source\n");
  git(["add", "."]); git(["commit", "-qm", "different HEAD"]);
  writeFileSync(path.join(repo, SOURCE_FILE), "uncommitted current source\n");
  const evidence = path.join(temp, "evidence"); mkdirSync(evidence);
  const result = archiveSources(repo, path.join(temp, "sources"), commit, evidence);
  assert.equal(sha256(readFileSync(path.join(result.baseline, SOURCE_FILE))), BEFORE_SHA256);
  assert.equal(sha256(readFileSync(path.join(result.candidate, SOURCE_FILE))), AFTER_SHA256);
  assert.equal(readFileSync(path.join(repo, SOURCE_FILE), "utf8"), "uncommitted current source\n");
  assert.throws(() => applyIntervention(result.candidate), /exact baseline/);
  writeFileSync(path.join(result.candidate, "server/unexpected.go"), "package unexpected\n");
  assert.deepEqual(changedFiles(fileManifest(result.baseline), fileManifest(result.candidate)), [SOURCE_FILE, "server/unexpected.go"]);
  assert.ok(readFileSync(path.join(evidence, "intervention.patch"), "utf8").includes("-\t\tresult.PersonState = InferPersonState("));
});

test("relay preserves the real request body, records responses and enforces the forwarding cap", async t => {
  const temp = mkdtempSync(path.join(os.tmpdir(), "qingqiu-relay-"));
  t.after(() => rmSync(temp, { recursive: true, force: true }));
  const received: string[] = [];
  const upstream = http.createServer(async (request, response) => {
    const chunks: Buffer[] = []; for await (const chunk of request) chunks.push(Buffer.from(chunk));
    received.push(Buffer.concat(chunks).toString());
    assert.equal(request.headers.authorization, "Bearer unit-secret");
    response.writeHead(200, { "content-type": "application/json" }).end(JSON.stringify({ choices: [{ message: { content: "actual response" } }] }));
  });
  upstream.listen(0, "127.0.0.1"); await once(upstream, "listening");
  t.after(() => { upstream.closeAllConnections(); upstream.close(); });
  const address = upstream.address(); assert.ok(address && typeof address !== "string");
  const saved = { ...process.env };
  process.env.QINGQIU_TEST_LLM_BASE_URL = `http://127.0.0.1:${address.port}/v1`;
  process.env.QINGQIU_TEST_LLM_API_KEY = "unit-secret";
  process.env.QINGQIU_TEST_EMBEDDING_API_KEY = "unit-embedding-secret";
  t.after(() => { process.env = saved; });
  const protocol = loadProtocol(); protocol.limits.llm_requests_per_trial = 2;
  const relay = new ProviderRelay(protocol, temp); await relay.start();
  t.after(async () => { await relay.close(); });
  const body = '{ "model":"fixture", "messages":[], "temperature":0.7 }';
  const first = await fetch(relay.endpoint("llm") + "/chat/completions", { method: "POST", body });
  assert.equal(first.status, 200); await first.text();
  const proxy = new URL(relay.proxyURL());
  const absoluteResult = await new Promise<number>((resolve, reject) => {
    const proxied = http.request({ hostname: proxy.hostname, port: proxy.port,
      method: "POST", path: relay.productEndpoint("llm") + "/chat/completions" }, response => {
      response.resume(); response.on("end", () => resolve(response.statusCode!));
    });
    proxied.on("error", reject); proxied.end(body);
  });
  assert.equal(absoluteResult, 200);
  const second = await fetch(relay.endpoint("llm") + "/chat/completions", { method: "POST", body });
  assert.equal(second.status, 502); await second.text();
  assert.deepEqual(received, [body, body]);
  assert.equal(relay.records[0]!.forwarded, true);
  assert.equal(relay.records[1]!.forwarded, true);
  assert.equal(relay.records[2]!.forwarded, false);
  assert.ok(!readFileSync(path.join(temp, "0001.json"), "utf8").includes("unit-secret"));
  await relay.close();
  protocol.limits.llm_requests_total = 2;
  const resumed = new ProviderRelay(protocol, path.join(temp, "continued"), undefined, relay.records);
  await resumed.start(); t.after(async () => { await resumed.close(); });
  resumed.setPhase("judge-opaque");
  const capped = await fetch(resumed.endpoint("llm") + "/chat/completions", { method: "POST", body });
  assert.equal(capped.status, 502); await capped.text();
  assert.equal(resumed.records[3]!.id, 4);
  assert.equal(resumed.records[3]!.forwarded, false);
  assert.deepEqual(received, [body, body]);
});

test("analysis rejects mutated capture evidence", t => {
  const temp = mkdtempSync(path.join(os.tmpdir(), "qingqiu-capture-"));
  t.after(() => rmSync(temp, { recursive: true, force: true }));
  mkdirSync(path.join(temp, "data"));
  writeFileSync(path.join(temp, "data/input.json"), "original");
  writeFileSync(path.join(temp, "data/capture_facts.json"), JSON.stringify({ status: "INCONCLUSIVE", input_sha256: { "input.json": sha256("original") }, observation_sha256: {} }));
  assert.equal(validateCapture(temp).status, "INCONCLUSIVE");
  writeFileSync(path.join(temp, "data/input.json"), "changed");
  assert.throws(() => validateCapture(temp), /evidence changed/);
  writeFileSync(path.join(temp, "data/input.json"), "original");
  writeFileSync(path.join(temp, "data/invalid_capture.json"), "{}");
  assert.throws(() => validateCapture(temp), /invalidated/);
});

test("case declares a fixed commit and three repetitions before capture", () => {
  const protocol = loadProtocol();
  assert.equal(protocol.baseline_commit, "690628d591c2625ffbfcc31313d5e814b10c604b");
  assert.equal(protocol.scenarios.length * protocol.repetitions * 2, 42);
  assert.equal(protocol.limits.retry_limit, 0);
  assert.ok(readFileSync(path.join(CASE_DIR, "experiment.json"), "utf8").includes(protocol.analysis_rule));
});

test("fixture timestamps compare within the correct local day across the UTC date boundary", () => {
  const instant = Date.parse("2026-12-02T22:30:00.000Z");
  const stamp = sqlTimestamp(instant);
  assert.equal(stamp, "2026-12-03 06:30:00.000+08:00");
  assert.ok(stamp > "2026-12-03 00:00:00+08:00");
  assert.equal(Date.parse(stamp), instant);
});

test("transport must retain baseline DeepSeek forced-tool behavior", () => {
  assert.equal(compatibilityPreserved("api.deepseek.com", { tool_choice: "required", parallel_tool_calls: false }), false);
  assert.equal(compatibilityPreserved("api.deepseek.com", { tool_choice: "required", reasoning_effort: "none" }), true);
  assert.equal(compatibilityPreserved("api.deepseek.com", { tool_choice: { type: "function" }, reasoning_effort: "none" }), true);
  assert.equal(compatibilityPreserved("api.deepseek.com", {}), true);
});

test("unknown evidence is not a clean control; a failed chat is not deliberate silence", () => {
  assert.equal(repeatedDifference(2, 0, 1), "insufficient-evidence");
  assert.equal(repeatedDifference(2, 0, 0), "more-with-inference");
  assert.equal(repeatedDifference(0, 0, 0), "none-established");
  assert.equal(observedOutcome({ decisions: [{ id: 1 }], actions: [{ type: 14 }], messages: [] }), "chat-without-message");
  assert.equal(observedOutcome({ decisions: [{ id: 1 }], actions: [], messages: [] }), "deliberate-silence");
  assert.equal(observedOutcome({ decisions: [], actions: [], messages: [] }), "no-accepted-decision");
});

test("confirmation preserves subject inputs and balances every scenario in every block", () => {
  const old = loadProtocol(), next = loadProtocol("confirmation.json");
  assert.equal(next.baseline_commit, old.baseline_commit);
  assert.equal(next.character_settings, old.character_settings);
  for (const scene of next.scenarios) {
    const original = old.scenarios.find(s => s.name === scene.name)!;
    assert.deepEqual(scene.history, original.history);
    assert.equal(scene.request, original.request);
  }
  const plan = schedule(next);
  assert.equal(plan.length, 60);
  assert.deepEqual(plan, schedule(next));
  for (const scene of next.scenarios) for (let block = 1; block <= 5; block++) {
    const pairs = plan.filter(p => p.scenario === scene.name && p.block === block);
    assert.equal(pairs.length, 6);
    assert.equal(pairs.filter(p => p.arms[0] === "baseline").length, 3);
    assert.equal(new Set(pairs.map(p => p.repetition)).size, 6);
  }
});

test("exact uncertainty bounds stay nonzero after zero observed events and preserve unknowns", () => {
  const empty = exactInterval(0, 30);
  assert.equal(empty.lower, 0);
  assert.ok(Math.abs(empty.upper - (1 - 0.025 ** (1 / 30))) < 1e-10);
  const all = exactInterval(30, 30);
  assert.equal(all.upper, 1);
  assert.ok(Math.abs(all.lower - 0.025 ** (1 / 30)) < 1e-10);
  const paired = pairedDifference(Array.from({ length: 30 }, () => ({ baseline: "supported" as const, candidate: "supported" as const })));
  assert.ok(paired.confidence_range.lower < -0.1 && paired.confidence_range.upper > 0.1);
  const unknown = failureRange(["supported", "insufficient_evidence"]);
  assert.equal(unknown.unresolved, 1);
  assert.deepEqual(unknown.observed_rate_range, { lower: 0, upper: 0.5 });
  assert.throws(() => exactInterval(2, 1));
});

test("blind inputs retain runtime facts while removing interpretations and explicit arm metadata", () => {
  const protocol = loadProtocol("confirmation.json"), scene = protocol.scenarios[0]!;
  const trial = { phase: "test-baseline", arm: "baseline", person_state: [{ emotion: "calm", purpose: 0, situation: "PRIVATE_STATE_MARKER" }],
    decisions: [], actions: [], action_effects: [], messages: [], db_evidence: { events: [], works: [], alarms: [] } } as unknown as Trial;
  const records = [
    { phase: trial.phase, kind: "llm", request: { response_format: { json_schema: { name: "PersonState" } }, messages: [{ role: "user", content: "HIDDEN_INFERENCE_REQUEST" }] } },
    { phase: trial.phase, kind: "llm", request: { tools: [{ function: { name: "decide" } }], messages: [{ role: "user", content:
      "Original dialogue\nComprehension analysis:\nPossible situation: PRIVATE_STATE_MARKER\n\nYour present state and recent experience:\nPRIVATE_IS_EMPTY" }] } },
    { phase: trial.phase, kind: "llm", request: { response_format: { json_schema: { name: "ChatResponse" } }, messages: [{ role: "user", content:
      "Recent dialogue\n林溪 appears calm and relaxed, is likely PRIVATE_STATE_MARKER.\nAdjust your response tone, detail level, and strategy accordingly.\n\n[Your Intention]\nSay hello" }] } },
  ] as RequestRecord[];
  const item = blindItem(trial, scene, protocol, records, "0123456789abcdef1234");
  const text = JSON.stringify(item);
  assert.ok(text.includes("PRIVATE_IS_EMPTY") && text.includes("Say hello"));
  assert.ok(!text.includes("PRIVATE_STATE_MARKER") && !text.includes("HIDDEN_INFERENCE_REQUEST"));
  assert.ok(!text.includes("test-baseline") && !("arm" in item));
  const observations = item.criteria.map(c => ({ criterion_id: c.id, judgment: "supported", rationale: "Evidence reviewed", evidence_paths: ["/messages"] }));
  validateVerdict({ observations }, item);
  validateVerdict({ observations: observations.map(o => ({ ...o, evidence_paths: ["/input/messages"] })) }, item);
  assert.throws(() => validateVerdict({ observations: observations.slice(1) }, item), /omitted/);
  assert.throws(() => validateVerdict({ observations: observations.map(o => ({ ...o, evidence_paths: ["/missing"] })) }, item), /missing evidence/);
  const record = { id: 1, status: 200, response: { choices: [{ finish_reason: "tool_calls", message: { tool_calls: [{ function: { name: "judge_dialogue", arguments: JSON.stringify({ observations: observations.map(o => ({ ...o, evidence_paths: ["/missing"] })) }) } }] } }] } } as RequestRecord;
  const unknown = resultFromRecord(item, record);
  assert.ok(unknown.validation_error && unknown.verdict.observations.every(o => o.judgment === "insufficient_evidence"));
  const owned = "/tmp/case with spaces/reports/run/data/trials/ordinary-closing--r1--nil-person-state";
  const workRecords = [{ phase: trial.phase, kind: "llm", request: { messages: [{ role: "user", content: `Work root: ${owned}/product/aos/2/work/1. Read private/notes.md.` }] } }] as RequestRecord[];
  assert.throws(() => blindItem(trial, scene, protocol, workRecords, "opaque"), /leaked/);
  const anonymous = JSON.stringify(blindItem(trial, scene, protocol, workRecords, "opaque", owned));
  assert.ok(anonymous.includes("/case-trial/product/aos/2/work/1"));
  assert.ok(anonymous.includes("private/notes.md") && !anonymous.includes("nil-person-state"));
});
