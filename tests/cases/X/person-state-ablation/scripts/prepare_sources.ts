/** Build inputs come exclusively from git archive of the declared commit. */
import { execFileSync, spawnSync } from "node:child_process";
import { cpSync, lstatSync, mkdirSync, readFileSync, readdirSync, rmSync, writeFileSync } from "node:fs";
import path from "node:path";
import { sha256, writeJson } from "../../../tools.ts";
import { applyIntervention, SOURCE_FILE, BEFORE_SHA256, AFTER_SHA256 } from "./intervention.ts";
import { CASE_DIR } from "./case_contract.ts";

export function fileManifest(root: string): Record<string, string> {
  const entries: Record<string, string> = {};
  function visit(directory: string) {
    for (const name of readdirSync(directory).sort()) {
      const file = path.join(directory, name);
      const stat = lstatSync(file);
      if (stat.isDirectory()) visit(file);
      else if (stat.isFile()) entries[path.relative(root, file).split(path.sep).join("/")] = sha256(readFileSync(file));
      else throw new Error("source archive contains a nonregular file");
    }
  }
  visit(root);
  return entries;
}

export function changedFiles(before: Record<string, string>, after: Record<string, string>): string[] {
  return [...new Set([...Object.keys(before), ...Object.keys(after)])].sort().filter(p => before[p] !== after[p]);
}

/** The destination must be new. No git checkout, worktree mutation or HEAD fallback is permitted. */
export function prepareSources(repo: string, destination: string, commit: string) {
  mkdirSync(destination);
  const resolved = execFileSync("git", ["rev-parse", "--verify", commit + "^{commit}"], { cwd: repo, encoding: "utf8" }).trim();
  if (resolved !== commit) throw new Error("baseline must resolve to its full declared commit");
  const tar = path.join(destination, "baseline.tar");
  execFileSync("git", ["archive", "--format=tar", "-o", tar, commit, "--", "server"], { cwd: repo });
  const baseline = path.join(destination, "baseline");
  const candidate = path.join(destination, "nil-person-state");
  mkdirSync(baseline);
  execFileSync("tar", ["-xf", tar, "-C", baseline]);
  rmSync(tar);
  cpSync(baseline, candidate, { recursive: true });
  const original = fileManifest(baseline);
  if (original[SOURCE_FILE] !== BEFORE_SHA256) throw new Error("declared baseline does not match intervention");
  applyIntervention(candidate);
  const modified = fileManifest(candidate);
  const changed = changedFiles(original, modified);
  if (JSON.stringify(changed) !== JSON.stringify([SOURCE_FILE]) || modified[SOURCE_FILE] !== AFTER_SHA256)
    throw new Error("source difference exceeds the sole permitted intervention");
  // Stable labels make this generated patch independent of temporary directory names.
  const diff = spawnSync("git", ["diff", "--no-index", "--no-prefix", "--", path.join(baseline, SOURCE_FILE), path.join(candidate, SOURCE_FILE)],
    { encoding: "utf8" });
  if (diff.status !== 1 || diff.error) throw new Error("could not generate intervention diff");
  return { baseline, candidate, original, modified, changed, diff: diff.stdout };
}

/** Preserve source identity and the generated patch outside the disposable build trees. */
export function archiveSources(repo: string, destination: string, commit: string, evidenceDir: string) {
  const result = prepareSources(repo, destination, commit);
  const diffLines = result.diff.split("\n");
  const hunk = diffLines.findIndex(l => l.startsWith("@@"));
  if (hunk < 0) throw new Error("missing intervention diff");
  const patch = `--- a/${SOURCE_FILE}\n+++ b/${SOURCE_FILE}\n` + diffLines.slice(hunk).join("\n");
  writeFileSync(path.join(evidenceDir, "intervention.patch"), patch);
  const script = readFileSync(path.join(CASE_DIR, "scripts/intervention.ts"));
  writeFileSync(path.join(evidenceDir, "intervention.ts"), script);
  writeJson(path.join(evidenceDir, "source_manifest.json"), {
    baseline_commit: commit, scope: "all tracked server files exported by git archive", changed_files: result.changed,
    baseline: result.original, intervention: result.modified, patch_sha256: sha256(patch), intervention_script_sha256: sha256(script),
  });
  return { baseline: result.baseline, candidate: result.candidate };
}
