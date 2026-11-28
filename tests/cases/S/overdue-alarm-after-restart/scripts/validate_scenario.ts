/** Validate the complete versioned scenario before starting a product process. */
import { fileURLToPath } from "node:url";
import path from "node:path";
import { chatScenarioCli } from "../../chat_contract.ts";
import { Scenario } from "./case_contract.ts";
process.exitCode = chatScenarioCli(path.resolve(path.dirname(fileURLToPath(import.meta.url)), ".."), Scenario);
