/** Shared semantic lifecycle with a case-owned, precise request instance. */
import { existsSync, readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import path from "node:path";
import { loadScenarioInstance, resultInstance } from "../../semantic_contract.ts";
import { runSemanticCase } from "../../semantic_runner.ts";
import { readTables } from "../../product_api.ts";
import type { ChatSession } from "../../chat_workflow.ts";
import { Result, Scenario } from "./case_contract.ts";
import { prepareData } from "./prepare_data.ts";
import { executeTest, checkDbEvidence, EVIDENCE_TABLES } from "./execute_test.ts";
const CASE_DIR = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "..");
export async function run(): Promise<number> {
  return runSemanticCase({ caseDir: CASE_DIR,
    subjectEntry: "POST /api/chat/new with a run-materialized absolute instant; real timer; Event/Decision and resulting messages",
    failurePrefixes: "record (causality), state (alarm lifecycle), time (explicit instants)",
    evidenceDescription: "read-only message, alarm, decision, action and event records",
    evidenceExplanation: "Compare request.json to the actual source message and stored trigger_at; inspect before_trigger.json, db_evidence.json and server_pre_stop.log.",
    async loadDefinition(caseDir) {
      const [instance, scenarioPath] = loadScenarioInstance(caseDir, Scenario);
      return { scenario: instance.value, scenarioPath,
        validateResult: (value, runDir, location) => { resultInstance(value, runDir, instance.value, location, false, Result); } };
    },
    prepareData: context => prepareData(context.base, context.llmId),
    executeTest: context => executeTest(context.base, context.scenario, context.record, context.server),
    capturedSession(record) {
      const file = path.join(record.dataDir, "session.json");
      if (!existsSync(file)) return null;
      const session = JSON.parse(readFileSync(file, "utf8")) as ChatSession;
      if (!session.stop_reason) throw new Error("capture has no stop reason");
      return { stopReason: session.stop_reason, evidence: session };
    },
    async captureEvidence(context) {
      const session = context.session as ChatSession, evidence = await readTables(context.dbPath, EVIDENCE_TABLES);
      session.pre_stop_messages = evidence.messages;
      context.record.writeDataJson("session.json", session);
      const checksPerformed = session.completed && context.status !== "ERROR";
      return { evidence, modelCalls: null, checksPerformed,
        failures: checksPerformed ? checkDbEvidence(evidence, session, context.scenario) : [] };
    },
    resultFields(_s, metadata) {
      const file = path.join(metadata.run_dir, "data/request.json");
      return { request_instance: existsSync(file) ? JSON.parse(readFileSync(file, "utf8")) : null };
    },
    limitations: () => ["Observed model-call total is unknown; max_model_calls limits per-process cognitive requests, not the whole run."],
    reportSections: s => `Request template: ${s.request_template}\n\nLead time for fixture preparation: ${s.lead_time_seconds}s. Actual submitted request is in data/request.json.\n\n`,
  });
}
if (process.argv[1] && path.resolve(process.argv[1]) === fileURLToPath(import.meta.url)) process.exitCode = await run();
