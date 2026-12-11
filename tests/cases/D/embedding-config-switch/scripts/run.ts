import { rmSync } from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";
import {
  CheckFailure, EXIT_CODE, HttpShapeError, HttpStatusError, IsolatedServer, RunRecord,
  caseCommand, check, errorMessage, utcNow,
} from "../../../tools.ts";
import type { CheckRecord, Status } from "../../../tools.ts";
import { executeTest } from "./execute_test.ts";
import { prepareData } from "./prepare_data.ts";
import { CALL_LIMIT, LiveProviderError, loadProviders, startRelay } from "./provider.ts";
import type { Relay } from "./provider.ts";

const SCRIPT = fileURLToPath(import.meta.url);
const CASE_DIR = path.resolve(path.dirname(SCRIPT), "..");
const ROOT = path.resolve(CASE_DIR, "../../../..");
const EXECUTION_BUDGET_MS = 5 * 60_000;

async function main() {
  const startedAtUtc = utcNow();
  const record = new RunRecord(CASE_DIR);
  console.log("Evidence directory: " + record.root);
  const checks: CheckRecord[] = [];
  const observations: unknown[] = [];
  let server: IsolatedServer | undefined;
  let relay: Relay | undefined;
  let signal: AbortSignal | undefined;
  let status: Status = "ERROR";
  let detail = "Case did not start";
  try {
    const providers = loadProviders();
    // The relay is the sole consumer of the live credentials.
    delete process.env.QINGQIU_TEST_EMBEDDING_API_KEY;
    delete process.env.QINGQIU_TEST_EMBEDDING_API_KEY_2;
    relay = await startRelay(providers);
    server = await IsolatedServer.prepare(ROOT, record.dataDir, {
      KB_FLAT_THRESHOLD: "1",
      KB_RETRIEVAL_MIN_TOKENS: "16",
      KB_RETRIEVAL_MAX_TOKENS: "64",
      KB_CHUNK_OVERLAP_TOKENS: "0",
    });
    await server.start("server-1.log");
    signal = AbortSignal.timeout(EXECUTION_BUDGET_MS);
    const state = { relay, checks, observations, signal };
    const setup = await prepareData(server.base, record.dataDir, state);
    await executeTest(server, record.dataDir, state, setup);
    check(checks, "second server stops cleanly", await server.stop(), 0);
    signal.throwIfAborted();
    relay.checkHealth();
    status = "PASS";
    detail = "B published despite orphan vectors, covered KB writes before and during rebuild, removed A's vectors, and survived restart.";
  } catch (caught) {
    let error = caught;
    try { relay?.checkHealth(); }
    catch (relayError) { error = relayError; }
    const exhausted = signal?.aborted && error === signal.reason;
    status = exhausted || error instanceof LiveProviderError ? "INCONCLUSIVE"
      : error instanceof CheckFailure || error instanceof HttpStatusError || error instanceof HttpShapeError ? "FAIL"
      : "ERROR";
    detail = exhausted ? "The case execution budget expired before all checks completed." : errorMessage(error);
  } finally {
    relay?.release();
    try {
      try {
        if (server?.hasProcess) await server.stop();
      } finally {
        await relay?.close();
      }
      if (status === "PASS") rmSync(path.join(record.dataDir, "bin"), { recursive: true, force: true });
    } catch (error) {
      status = "ERROR";
      detail += " Cleanup failed: " + errorMessage(error);
    }
    record.writeDataJson("provider_calls.json", {
      endpoints: relay?.endpoints,
      requestLimit: CALL_LIMIT,
      calls: relay?.calls ?? [],
    });
    record.writeDataJson("product_observations.json", observations);
    record.writeCase({
      track: "deterministic",
      status,
      detail,
      executionCommand: caseCommand(ROOT, SCRIPT),
      startedAtUtc,
      checks,
      limitations: ["Synthetic KB documents and legacy orphan vector fixtures in isolated data. Exact Flat handoff, retrieval and crash recovery have separate checks."],
      notes: "See data/provider_calls.json for live request shapes, data/product_observations.json for API and SQLite observations, and data/server-*.log for owned process logs.",
    });
  }
  console.log(record.caseName + ": " + status + ": " + detail);
  return EXIT_CODE[status];
}

process.exitCode = await main();
