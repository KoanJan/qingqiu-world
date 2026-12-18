import { existsSync } from "node:fs";
import { readFile } from "node:fs/promises";
import path from "node:path";
import { check, readSqlite } from "../../../tools.ts";
import type { IsolatedServer } from "../../../tools.ts";
import { BUILDING, activate, api, switchStatus, uploadDocument, waitFor, waitForActive } from "./prepare_data.ts";
import type { CaseState, Prepared } from "./prepare_data.ts";

export async function executeTest(server: IsolatedServer, dataDir: string, state: CaseState, setup: Prepared) {
  const { relay, checks, observations } = state;
  const { base } = server;
  const { a, b, kb, first, orphan, missingEventId } = setup;
  const product = path.join(dataDir, "product");
  const database = path.join(product, "db", "database.db");
  const kbDir = path.join(product, "kb", String(kb));
  const vectorDb = path.join(kbDir, "vectors.db");
  const graphFile = (id: number) => "index." + id + ".bin";
  const readKB = () => api(base, state, "GET", "/api/kb/" + kb);

  async function waitForGraph(phase: string, config: typeof a) {
    const detail = await waitFor(state, phase + " HNSW graph", readKB,
      (row) => row.index_type === 2 && path.basename(row.index_file_path) === graphFile(config.id));
    observations.push({ phase, indexType: detail.index_type, graph: path.basename(detail.index_file_path) });
    check(checks, phase + " has the active configuration's graph file",
      existsSync(path.join(kbDir, graphFile(config.id))), true);
  }

  async function checkVectors(phase: string, documents: number[], config: typeof a) {
    const [chunks = []] = await readSqlite(database, [{
      sql: `SELECT c.id AS chunk_id, c.document_id FROM document_chunks c
        JOIN documents d ON d.id = c.document_id AND c.revision_id = d.active_revision_id
        WHERE c.knowledge_base_id = ? AND c.deleted = 0 ORDER BY c.id`,
      params: [kb],
    }]);
    const [vectors = []] = await readSqlite(vectorDb, [{
      sql: `SELECT chunk_id, embedding_config_id, length(embedding) AS bytes
        FROM vectors ORDER BY chunk_id, embedding_config_id`,
    }]);
    observations.push({ phase, chunks, vectors });
    check(checks, phase + " has active chunks for every expected document",
      [...new Set(chunks.map((chunk) => chunk.document_id))].sort((x, y) => x - y), documents);
    check(checks, phase + " has exactly one correctly sized vector per active chunk",
      vectors.map((vector) => [vector.chunk_id, vector.embedding_config_id, vector.bytes]),
      chunks.map((chunk) => [chunk.chunk_id, config.id, config.dimension * 4]));
  }

  await checkVectors("before switch", [first], a);
  await waitForGraph("before switch", a);
  const eventIds = [orphan.event_id, missingEventId];
  const [oldOrphanVectors] = await readSqlite(database, [{
    sql: `SELECT v.event_id, v.embedding_config_id, length(v.embedding) AS bytes,
        e.id AS linked_event_id, m.id AS linked_message_id
      FROM event_vectors v LEFT JOIN events e ON e.id = v.event_id LEFT JOIN messages m ON m.id = e.ref_id
      WHERE v.event_id IN (?, ?) ORDER BY v.event_id`,
    params: eventIds,
  }]);
  check(checks, "A has vectors with a missing message and a missing event", oldOrphanVectors, [
    { event_id: orphan.event_id, embedding_config_id: a.id, bytes: a.dimension * 4, linked_event_id: orphan.event_id, linked_message_id: null },
    { event_id: missingEventId, embedding_config_id: a.id, bytes: a.dimension * 4, linked_event_id: null, linked_message_id: null },
  ]);

  relay.setPhase("rebuild-held");
  relay.holdNextB();
  const before = relay.calls.length;
  let second: number;
  try {
    await activate(base, state, b.id);
    const building = await waitFor(state, "B's first rebuild request", () => switchStatus(base, state),
      () => relay.calls.slice(before).some((call) => call.side === "b"));
    observations.push({ phase: "held-rebuild", status: building });
    check(checks, "B rebuild starts with A still active",
      [building.active_config_id, building.target_config_id, building.phase], [a.id, b.id, BUILDING]);

    second = await uploadDocument(base, state, kb, "during-switch", "The orchard keeps seed samples in a blue cabinet.");
    const afterWrite = await switchStatus(base, state);
    observations.push({ phase: "held-rebuild-after-write", status: afterWrite });
    check(checks, "A remains active after the in-flight write", afterWrite.active_config_id, a.id);
    check(checks, "new write calls A while B is held",
      relay.calls.slice(before).map((call) => call.side), ["b", "a"]);
    await checkVectors("while B rebuild is held", [first, second], a);
    const index = await readKB();
    check(checks, "A keeps its graph until publication",
      [index.index_type, path.basename(index.index_file_path)], [2, graphFile(a.id)]);
  } finally {
    relay.setPhase("rebuild-released");
    relay.release();
  }

  await waitForActive(base, state, b.id);
  const [events, orphanVectors] = await readSqlite(database, [{
    sql: `SELECT e.id AS event_id, e.event_type, e.ref_id, m.id AS message_id
      FROM events e LEFT JOIN messages m ON m.id = e.ref_id WHERE e.id IN (?, ?)`,
    params: eventIds,
  }, {
    sql: "SELECT event_id, embedding_config_id FROM event_vectors WHERE event_id IN (?, ?)",
    params: eventIds,
  }]);
  check(checks, "rebuild preserves the event with its missing source", events, [{ ...orphan, message_id: null }]);
  check(checks, "cleanup retires A's orphan vectors and B creates no replacements", orphanVectors, []);

  const warningMessage = "Skipping embedding rebuild for event with missing source";
  const log = await readFile(path.join(dataDir, "server-1.log"), "utf8");
  const warnings = log.split("\n")
    .filter((line) => line.startsWith("{") && line.includes(warningMessage))
    .map((line) => JSON.parse(line))
    .filter((entry) => entry.msg === warningMessage && entry.event_id === orphan.event_id);
  observations.push({ phase: "missing-event-source-warnings", warnings });
  check(checks, "rebuild warns with the missing source's event and reference IDs", warnings.some((entry) =>
    entry.level === "WARN" && entry.event_type === orphan.event_type && entry.ref_id === orphan.ref_id), true);

  check(checks, "rebuild uses B's batch size for existing and concurrent chunks",
    relay.calls.slice(before).filter((call) => call.side === "b").map((call) => call.inputs),
    b.batchSize === 1 ? [1, 1, 1] : [2, 1]);
  await checkVectors("after publication and cleanup", [first, second], b);
  await waitForGraph("after publication and cleanup", b);
  check(checks, "retired graph is removed", existsSync(path.join(kbDir, graphFile(a.id))), false);
  const [plan = []] = await readSqlite(vectorDb, [{
    sql: "EXPLAIN QUERY PLAN SELECT chunk_id, embedding FROM vectors WHERE embedding_config_id = ?", params: [b.id],
  }]);
  observations.push({ phase: "KB retrieval query plan", plan });
  check(checks, "per-KB vector query uses the configuration index",
    plan.some((row) => /SEARCH vectors USING INDEX .*\(embedding_config_id=\?\)/.test(row.detail)), true);

  check(checks, "first server stops cleanly", await server.stop(), 0);
  await server.start("server-2.log");
  await waitForActive(base, state, b.id);
  await checkVectors("after restart", [first, second], b);
  await waitForGraph("after restart", b);

  relay.setPhase("post-restart-write");
  const postRestart = relay.calls.length;
  const third = await uploadDocument(base, state, kb, "after-restart", "The west trail crosses a wooden footbridge.");
  await checkVectors("after restart and new write", [first, second, third], b);
  check(checks, "post-restart write calls B", relay.calls.slice(postRestart).map((call) => call.side), ["b"]);
}
