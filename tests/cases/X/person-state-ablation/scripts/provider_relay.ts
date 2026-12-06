/** Test-only transparent HTTP relay: real providers, byte-preserved payloads, bounded spending. */
import http from "node:http";
import { once } from "node:events";
import { mkdirSync } from "node:fs";
import path from "node:path";
import { sleep, writeJson, utcNow } from "../../../tools.ts";
import type { Protocol } from "./case_contract.ts";

type Kind = "llm" | "embedding";
/** Match the fixed baseline's hostname-sensitive forced-tool compatibility rule. */
export function compatibilityPreserved(provider: string, request: Record<string, any>): boolean {
  const choice = request.tool_choice;
  return provider !== "api.deepseek.com" || choice == null || choice === "auto" || choice === "none" || request.reasoning_effort === "none";
}
export type RequestRecord = {
  id: number; phase: string; kind: Kind; started_at_utc: string; finished_at_utc?: string;
  forwarded: boolean; status?: number; latency_ms?: number; request: unknown; response?: unknown; error?: string;
};
export class ProviderRelay {
  readonly records: RequestRecord[] = [];
  private phase = "setup";
  private phaseCounts = { llm: 0, embedding: 0 };
  private totalCounts = { llm: 0, embedding: 0 };
  private active = 0;
  private controllers = new Set<AbortController>();
  private origin = "";
  private server: http.Server;
  private readonly keys: string[];
  private readonly deadline: number;
  private readonly protocol: Protocol;
  private readonly directory: string;

  constructor(protocol: Protocol, directory: string, deadline?: number, priorRecords: RequestRecord[] = []) {
    this.protocol = protocol;
    this.directory = directory;
    mkdirSync(directory, { recursive: true });
    this.keys = [process.env.QINGQIU_TEST_LLM_API_KEY!, process.env.QINGQIU_TEST_EMBEDDING_API_KEY!];
    this.deadline = deadline ?? Date.now() + protocol.limits.total_seconds * 1000;
    // Judgment-only continuation inherits the original call ledger and deadline.
    // Never reset a captured experiment's forwarding budget or overwrite IDs.
    if (priorRecords.some(r => !r.finished_at_utc)) throw new Error("cannot resume an unfinished provider ledger");
    this.records.push(...priorRecords);
    for (const kind of ["llm", "embedding"] as const)
      this.totalCounts[kind] = priorRecords.filter(r => r.kind === kind && r.forwarded).length;
    this.server = http.createServer((request, response) => { void this.forward(request, response); });
  }
  async start() {
    this.server.listen(0, "127.0.0.1");
    await once(this.server, "listening");
    const address = this.server.address();
    if (!address || typeof address === "string") throw new Error("relay has no address");
    this.origin = `http://127.0.0.1:${address.port}`;
  }
  endpoint(kind: Kind) { return this.origin + "/" + kind; }
  proxyURL() { return this.origin; }
  /** Keep provider hostname dispatch intact in the unmodified product client. The
   * child uses HTTP_PROXY for this local hop; the relay uses the original HTTPS URL.
   */
  productEndpoint(kind: Kind) {
    const prefix = kind === "llm" ? "QINGQIU_TEST_LLM" : "QINGQIU_TEST_EMBEDDING";
    const original = new URL(process.env[prefix + "_BASE_URL"]!);
    return `http://${original.host}/__qingqiu_${kind}`;
  }
  setPhase(phase: string) {
    if (this.active !== 0) throw new Error("provider requests still active before phase transition");
    this.phase = phase;
    this.phaseCounts = { llm: 0, embedding: 0 };
  }
  get activeRequests() { return this.active; }
  private clean(value: string) {
    for (const key of this.keys) if (key) value = value.split(key).join("[redacted]");
    return value;
  }
  private save(record: RequestRecord) {
    // No request headers or upstream URLs are persisted. Synthetic message bodies are case evidence.
    writeJson(path.join(this.directory, String(record.id).padStart(4, "0") + ".json"), record);
  }
  private decode(bytes: Buffer): unknown {
    const value = this.clean(bytes.toString("utf8"));
    try { return JSON.parse(value); } catch { return value; }
  }
  private async forward(request: http.IncomingMessage, response: http.ServerResponse) {
    const start = Date.now();
    let route = request.url ?? "";
    // Go's HTTP proxy sends an absolute target URL. Preserve the host-sensitive
    // client behavior rather than substituting localhost in its BaseURL.
    if (/^http:\/\//.test(route)) {
      const target = new URL(route);
      const kindMatch = /^\/__qingqiu_(llm|embedding)(\/[^?]*)$/.exec(target.pathname);
      if (kindMatch) {
        const prefix = kindMatch[1] === "llm" ? "QINGQIU_TEST_LLM" : "QINGQIU_TEST_EMBEDDING";
        const original = new URL(process.env[prefix + "_BASE_URL"]!);
        if (target.host !== original.host) { response.writeHead(403).end(); return; }
        route = "/" + kindMatch[1] + kindMatch[2];
      }
    }
    const match = /^\/(llm|embedding)(\/[^?]*)(?:\?.*)?$/.exec(route);
    if (!match || request.method !== "POST") { response.writeHead(404).end(); return; }
    const kind = match[1] as Kind;
    this.active++;
    const record: RequestRecord = { id: this.records.length + 1, phase: this.phase, kind,
      started_at_utc: utcNow(), forwarded: false, request: null };
    this.records.push(record);
    try {
      const chunks: Buffer[] = [];
      for await (const chunk of request) chunks.push(Buffer.from(chunk));
      const body = Buffer.concat(chunks);
      record.request = this.decode(body);
      if (kind === "llm" && !compatibilityPreserved(new URL(process.env.QINGQIU_TEST_LLM_BASE_URL!).hostname.toLowerCase(), record.request as Record<string, any>))
        throw new Error("transport bypassed the pinned provider compatibility branch");
      const l = this.protocol.limits;
      const totalMax = kind === "llm" ? l.llm_requests_total : l.embedding_requests_total;
      const phaseMax = kind === "llm" ? l.llm_requests_per_trial : l.embedding_requests_per_trial;
      if (Date.now() > this.deadline || this.totalCounts[kind] >= totalMax || this.phaseCounts[kind] >= phaseMax)
        throw new Error("experiment provider limit reached");
      this.totalCounts[kind]++;
      this.phaseCounts[kind]++;
      const prefix = kind === "llm" ? "QINGQIU_TEST_LLM" : "QINGQIU_TEST_EMBEDDING";
      const base = process.env[prefix + "_BASE_URL"]!.replace(/\/$/, "");
      // SDKs append resource paths to the configured base URL. Only the base and auth change here.
      const resource = match[2]!;
      const upstream = base + resource;
      const controller = new AbortController();
      this.controllers.add(controller);
      const timeout = setTimeout(() => controller.abort(), Math.min(l.provider_seconds * 1000, this.deadline - Date.now()));
      try {
        record.forwarded = true;
        const upstreamResponse = await fetch(upstream, { method: "POST", body,
          headers: { "content-type": request.headers["content-type"] ?? "application/json",
            authorization: "Bearer " + process.env[prefix + "_API_KEY"]! },
          signal: controller.signal, redirect: "error" });
        const bytes = Buffer.from(await upstreamResponse.arrayBuffer());
        record.status = upstreamResponse.status;
        record.response = this.decode(bytes);
        response.writeHead(upstreamResponse.status, { "content-type": upstreamResponse.headers.get("content-type") ?? "application/json" });
        response.end(bytes);
      } finally { clearTimeout(timeout); this.controllers.delete(controller); }
    } catch (error) {
      record.error = this.clean(error instanceof Error ? error.message : String(error));
      if (!response.headersSent) response.writeHead(502, { "content-type": "application/json" });
      response.end(JSON.stringify({ error: { message: record.error, type: "experiment_relay" } }));
    } finally {
      record.finished_at_utc = utcNow();
      record.latency_ms = Date.now() - start;
      this.save(record);
      this.active--;
    }
  }
  async close() {
    for (const controller of this.controllers) controller.abort();
    if (!this.server.listening) return;
    this.server.closeAllConnections();
    await new Promise<void>((resolve, reject) => this.server.close(error => error ? reject(error) : resolve()));
    while (this.active) await sleep(5);
  }
}
