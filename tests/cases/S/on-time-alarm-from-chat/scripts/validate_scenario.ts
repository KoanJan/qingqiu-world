/** Validate this case's definition and resolved-request evidence. */
import { fileURLToPath } from "node:url";
import path from "node:path";
import { scenarioCli } from "../../semantic_contract.ts";
import { Scenario } from "./case_contract.ts";
process.exitCode = scenarioCli(path.resolve(path.dirname(fileURLToPath(import.meta.url)), ".."), Scenario);
