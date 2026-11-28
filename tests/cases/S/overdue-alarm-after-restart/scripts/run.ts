/** Repeatable entry point; the shared runner owns provider setup, cleanup and result assembly. */
import { fileURLToPath } from "node:url";
import path from "node:path";
import { chatWorkflow } from "../../chat_workflow.ts";
import { runSemanticCase } from "../../semantic_runner.ts";
import { Result, Scenario } from "./case_contract.ts";
import { prepareData } from "./prepare_data.ts";
import { executeTest, checkDbEvidence, EVIDENCE_TABLES } from "./execute_test.ts";
import { checkShiftArtifacts } from "./shift_history.ts";

const CASE_DIR = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "..");
export async function run(): Promise<number> {
  const workflow = chatWorkflow({
    caseDir: CASE_DIR, scenarioModel: Scenario, resultModel: Result,
    subjectEntry: "POST /api/chat/new; owned process stop; isolated-history time shift; same-binary restart; real alarm Event continuation",
    evidenceTables: EVIDENCE_TABLES,
    failurePrefixes: "`record` (causal identity), `state` (alarm lifecycle), `time` (actual instants), `shift` (fixture transformation)",
    evidenceExplanation: "Compare before_shift.json, after_shift.json and time_shift.json, then trace the trigger Event through Observation, Decision and every resulting message in db_evidence.json. Review actual inputs and outputs in server_pre_stop.log, including memory_audit.json boundaries.",
    prepareData, executeTest, checkEvidence: checkDbEvidence,
  });
  return runSemanticCase({ ...workflow,
    async captureEvidence(context) {
      const capture = await workflow.captureEvidence(context);
      if (capture.checksPerformed)
        capture.failures.push(...checkShiftArtifacts(context.record.dataDir, context.scenario.shift_days));
      return capture;
    },
  });
}
if (process.argv[1] && path.resolve(process.argv[1]) === fileURLToPath(import.meta.url))
  process.exitCode = await run();
