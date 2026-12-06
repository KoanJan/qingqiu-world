/** Exact, fail-closed intervention on the archived baseline, never on the workspace. */
import { readFileSync, writeFileSync } from "node:fs";
import path from "node:path";
import { sha256 } from "../../../tools.ts";

export const SOURCE_FILE = "server/internal/service/comprehend/chat/chat.go";
export const BEFORE_SHA256 = "5f101ce49024ac73ac001c6dd17eac5c8765a0f2b1216d96da30e7e7442f9911";
export const AFTER_SHA256 = "b7cece55529b71d79ffb68a65c70a85375c602efa809766eef7e80b58853d04d";

/** Removing the sole writer leaves the existing nil-tolerant downstream paths intact. */
export function nilPersonState(source: string): string {
  if (sha256(source) !== BEFORE_SHA256) throw new Error("intervention requires the exact baseline source");
  const start = source.indexOf("\t// Step 2: Person state inference (always runs — same as before)\n");
  const end = source.indexOf("\n\t// waiting for 3 steps finish", start);
  if (start < 0 || end < 0) throw new Error("inference block not found");
  const changed = (source.slice(0, start) + source.slice(end)).replace(
    "\tlocalMessages := contextMessages[max(0, len(contextMessages)-comprehensionLocalContextLimit):]\n", "",
  );
  if (sha256(changed) !== AFTER_SHA256) throw new Error("unexpected intervention result");
  return changed;
}

export function applyIntervention(archiveRoot: string): void {
  const file = path.join(archiveRoot, SOURCE_FILE);
  writeFileSync(file, nilPersonState(readFileSync(file, "utf8")));
}
