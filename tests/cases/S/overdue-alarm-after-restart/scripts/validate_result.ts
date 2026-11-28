/** Validate immutable capture facts and the final semantic judgment. */
import { fileURLToPath } from "node:url";
import path from "node:path";
import { chatResultCli } from "../../chat_contract.ts";
import { Result, Scenario } from "./case_contract.ts";
process.exitCode = chatResultCli(path.resolve(path.dirname(fileURLToPath(import.meta.url)), ".."), Scenario, Result);
