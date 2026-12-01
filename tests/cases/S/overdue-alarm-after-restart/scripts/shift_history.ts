/** Case-owned fixture mutation, permitted only while its isolated server is stopped. */
import { readFileSync } from "node:fs";
import path from "node:path";
import { shiftProductHistory } from "./shift_time.ts";
import { sha256 } from "../../../tools.ts";
import type { DbEvidence } from "../../product_api.ts";
import type { RunRecord, ServerLifecycle } from "../../../tools.ts";

const SECONDS_PER_DAY = 86400;

export type DateChange = {
  table: string; rowid: number; column: string;
  kind: "text_dates" | "unix_timestamp";
  before_sha256?: string; after_sha256?: string;
  before_dates?: string[]; after_dates?: string[];
  units_per_second?: string; before?: string; after?: string;
};
export type ShiftManifest = {
  anchor_year: number; days: number; delta_seconds: number; verified: boolean; changed_cells: number;
  inventory: Array<{ table: string; count: number }>;
  changes: DateChange[];
  checkpoint_changes: Array<{ path: string }>;
  limitations?: string[];
  memory_inventory_before_shift: Array<{ table: string; count: number }>;
};

/** Normalize a calendar token without relying on locale-dependent Date.parse. */
function calendar(token: string, anchorYear: number): [number, number, number] {
  const full = /^(\d{4})[-/年](\d{1,2})[-/月](\d{1,2})/.exec(token);
  if (full) return [Number(full[1]), Number(full[2]), Number(full[3])];
  const short = /^(\d{1,2})月(\d{1,2})日$/.exec(token);
  if (short) return [anchorYear, Number(short[1]), Number(short[2])];
  throw new Error("unsupported date token in shift evidence");
}

/** Independently check the converter's date and exact integer arithmetic. */
export function checkShiftManifest(manifest: ShiftManifest, days: number, anchorYear: number): string[] {
  const failures: string[] = [];
  if (manifest.days !== days || manifest.delta_seconds !== days * SECONDS_PER_DAY ||
      !manifest.verified || manifest.changed_cells !== manifest.changes.length || !manifest.changed_cells)
    failures.push("shift: incomplete or mismatched conversion manifest");
  for (const c of manifest.changes) {
    if (c.kind === "unix_timestamp") {
      if (BigInt(c.before!) - BigInt(c.after!) !== BigInt(days * SECONDS_PER_DAY) * BigInt(c.units_per_second!))
        failures.push("shift: incorrect integer timestamp delta");
    } else if (c.kind === "text_dates") {
      if (!c.before_dates || !c.after_dates || c.before_dates.length !== c.after_dates.length) {
        failures.push("shift: inconsistent date token counts"); continue;
      }
      for (let i = 0; i < c.before_dates.length; i++) {
        const old = calendar(c.before_dates[i]!, anchorYear), next = calendar(c.after_dates[i]!, anchorYear);
        if (old[0] <= 1) continue;
        const date = new Date(Date.UTC(old[0], old[1] - 1, old[2] - days));
        const yearless = !/^\d{4}[-/年]/.test(c.before_dates[i]!);
        if ((!yearless && date.getUTCFullYear() !== next[0]) ||
            date.getUTCMonth() + 1 !== next[1] || date.getUTCDate() !== next[2])
          failures.push("shift: incorrect calendar delta");
      }
    } else failures.push("shift: unknown conversion kind");
  }
  return failures;
}

/** The shared runner retains process ownership; this helper cannot stop a live process. */
export async function shiftStoppedHistory(server: Pick<ServerLifecycle, "hasProcess">,
  record: RunRecord, days: number): Promise<ShiftManifest> {
  if (server.hasProcess) throw new Error("time shift requires a fully stopped owned server");
  const manifest = await shiftProductHistory(path.join(record.dataDir, "product"), days);
  const failures = checkShiftManifest(manifest, days, manifest.anchor_year);
  if (failures.length) throw new Error(failures.join("; "));
  return manifest;
}

/** Bind the manifest to the actual captured business records, including text and plans. */
export function checkShiftArtifacts(dataDir: string, days: number): string[] {
  const load = (name: string) => JSON.parse(readFileSync(path.join(dataDir, name), "utf8"));
  const manifest = load("time_shift.json") as ShiftManifest;
  const before = load("before_shift.json") as DbEvidence, after = load("after_shift.json") as DbEvidence;
  const failures = checkShiftManifest(manifest, days, manifest.anchor_year);
  const changes = new Map(manifest.changes.map(c => [`${c.table}:${c.rowid}:${c.column}`, c]));
  for (const [table, rows] of Object.entries(before)) {
    const shifted = after[table];
    if (!shifted || shifted.length !== rows.length) { failures.push("shift: historical rows changed"); continue; }
    for (let i = 0; i < rows.length; i++) {
      const old = rows[i]!, next = shifted[i]!;
      for (const [key, value] of Object.entries(old)) {
        const change = changes.get(`${table}:${old.id ?? old.person_id}:${key}`);
        if (change?.kind === "text_dates") {
          if (typeof value !== "string" || typeof next[key] !== "string" ||
              sha256(value) !== change.before_sha256 || sha256(next[key]) !== change.after_sha256)
            failures.push("shift: captured text disagrees with transformation manifest");
        } else if (JSON.stringify(value) !== JSON.stringify(next[key]))
          failures.push("shift: a field changed outside the transformation manifest");
      }
    }
  }
  return failures;
}
