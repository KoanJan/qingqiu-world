/** Validate this case's definition and resolved-request evidence. */
import { fileURLToPath } from "node:url";
import path from "node:path";
import { resultCli } from "../../semantic_contract.ts";
import { Scenario, Result } from "./case_contract.ts";
process.exitCode = resultCli(path.resolve(path.dirname(fileURLToPath(import.meta.url)), ".."), Scenario, Result);
