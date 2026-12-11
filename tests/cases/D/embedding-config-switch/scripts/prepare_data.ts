import { setTimeout as sleep } from "node:timers/promises";
import { CheckFailure, check, httpJson } from "../../../tools.ts";
import type { CheckRecord } from "../../../tools.ts";
import { DocumentStatus } from "../../../product_model.ts";
import type { Relay } from "./provider.ts";

const CONFIGS = "/api/embedding-configs";
export const BUILDING = 1;
const FAILED = 2;
const POLL_MS = 100;

export type CaseState = {
  relay: Relay;
  checks: CheckRecord[];
  observations: unknown[];
  signal: AbortSignal;
};

export async function waitFor<T>(state: CaseState, label: string, read: () => Promise<T>, ready: (value: T) => boolean) {
  let lastObserved: T | undefined;
  try {
    for (;;) {
      state.signal.throwIfAborted();
      lastObserved = await read();
      if (ready(lastObserved)) return lastObserved;
      await sleep(POLL_MS, undefined, { signal: state.signal });
    }
  } catch (error) {
    state.observations.push({ waitingFor: label, lastObserved });
    if (error instanceof Error && error.name === "AbortError") state.signal.throwIfAborted();
    throw error;
  }
}

function id(value: unknown): number {
  if (typeof value !== "number" || !Number.isSafeInteger(value) || value <= 0) {
    throw new CheckFailure("Product did not return a positive integer ID");
  }
  return value;
}

export async function api(base: string, state: CaseState, method: string, route: string, payload?: unknown) {
  const envelope = await httpJson(base, method, route, payload, { timeout: 35_000, signal: state.signal });
  state.relay.checkHealth();
  if (envelope.code !== 0) throw new CheckFailure(method + " " + route + " did not succeed");
  return envelope.data;
}

export async function switchStatus(base: string, state: CaseState) {
  const data = await api(base, state, "GET", CONFIGS + "/status");
  if (data.phase === FAILED || data.error_status || data.error_message) {
    throw new CheckFailure("Product switch reported failure" + (data.error_message ? " (" + data.error_message + ")" : ""));
  }
  return data;
}

export async function activate(base: string, state: CaseState, config: number) {
  await api(base, state, "POST", CONFIGS + "/" + config + "/activate");
}

export async function waitForActive(base: string, state: CaseState, config: number) {
  const status = await waitFor(state, "Activation and cleanup for config " + config, () => switchStatus(base, state),
    (current) => current.active_config_id === config && current.task_id === undefined);
  state.observations.push({ phase: "active-and-idle", status });
}

export async function uploadDocument(base: string, state: CaseState, kb: number, name: string, text: string) {
  const route = "/api/kb/" + kb + "/documents";
  const form = new FormData();
  form.set("file", new Blob([text], { type: "text/plain" }), name + ".txt");
  const upload = await fetch(base + route, {
    method: "POST", body: form, signal: AbortSignal.any([state.signal, AbortSignal.timeout(5_000)]),
  });
  if (!upload.ok) throw new CheckFailure("KB upload returned HTTP " + upload.status);
  const result = await upload.json();
  if (result.code !== 0) throw new CheckFailure("KB upload did not succeed");
  const documentId = id(result.data?.id);
  state.observations.push({ route, documentId, name, text });
  const document = await waitFor(state, "Document " + documentId + " processing",
    () => api(base, state, "GET", route + "/" + documentId), (doc) => {
      if (doc.status === DocumentStatus.FAILED) throw new CheckFailure("Document processing failed (" + doc.error_message + ")");
      return doc.status === DocumentStatus.READY;
    });
  state.observations.push({ documentId, status: document.status, revisionId: document.active_revision_id });
  return documentId;
}

export async function prepareData(base: string, state: CaseState) {
  const configs = [];
  for (const side of ["a", "b"] as const) {
    const start = state.relay.calls.length;
    const fields = state.relay.configuration(side);
    const config = await api(base, state, "POST", CONFIGS, {
      name: side.toUpperCase(),
      ...fields,
    });
    const calls = state.relay.calls.slice(start);
    const dimension = id(config.embedding_dimension);
    const batchSize = id(config.batch_size);
    state.observations.push({
      phase: "probe", side, configId: config.id, status: config.probe_status,
      requested: config.requested_dimensions, dimension, batchSize,
    });
    check(state.checks, side + " reports a successful probe", config.probe_status, 2);
    check(state.checks, side + " probes with one input", calls.map((call) => call.inputs), [1]);
    check(state.checks, side + " probes use that configuration's relay route",
      calls.map((call) => call.side), [side]);
    check(state.checks, side + " sends the configured dimension",
      calls.map((call) => call.sentDimensions), [fields.requested_dimensions]);
    check(state.checks, side + " probe measures the vector", calls.map((call) => call.receivedDimensions), [[dimension]]);
    check(state.checks, side + " saves requested and measured dimensions",
      [config.requested_dimensions, dimension], [fields.requested_dimensions, fields.requested_dimensions]);
    check(state.checks, side + " saves the configured batch size", batchSize, fields.batch_size);
    configs.push({ id: id(config.id), dimension, batchSize });
  }
  const [a, b] = configs as [typeof configs[number], typeof configs[number]];
  check(state.checks, "A and B have distinct config IDs", a.id !== b.id, true);

  state.relay.setPhase("before-switch");
  await activate(base, state, a.id);
  await waitForActive(base, state, a.id);
  const kb = id((await api(base, state, "POST", "/api/kb", { name: "Embedding switch test" })).id);
  // Two paragraphs exceed the case's document token budget together and fit separately.
  const text = [
    "The observatory opens at dawn on Tuesdays. Visitors can pick up a map near the entrance and use the marked path to reach the main telescope.",
    "The evening group meets in the west hall. Staff keep spare coats beside the door and leave a written schedule on the notice board for arriving guests.",
  ].join("\n\n");
  const start = state.relay.calls.length;
  const first = await uploadDocument(base, state, kb, "before-switch", text);
  check(state.checks, "first upload uses A's batch size for two chunks",
    state.relay.calls.slice(start).map((call) => [call.side, call.inputs]),
    a.batchSize === 1 ? [["a", 1], ["a", 1]] : [["a", 2]]);
  return { a, b, kb, first };
}

export type Prepared = Awaited<ReturnType<typeof prepareData>>;
