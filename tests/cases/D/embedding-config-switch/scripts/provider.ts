import { createServer } from "node:http";
import { CheckFailure, SetupError, providerEndpoint } from "../../../tools.ts";

type Side = "a" | "b";
type Provider = { url: URL; model: string; key: string; dimension: number; batchSize: number };
type Call = {
  side: Side;
  phase: string;
  inputs: number;
  sentDimensions: number;
  receivedDimensions?: Array<number | null>;
  status?: number;
  providerError?: string;
};

export const CALL_LIMIT = 12;
const MAX_FIXTURE_INPUTS = 2;
const PROVIDER_FIELDS = ["BASE_URL", "MODEL_ID", "API_KEY", "DIMENSION"] as const;
const CONFIG_SUFFIXES = ["", "_2"] as const;
type ProviderField = (typeof PROVIDER_FIELDS)[number] | "BATCH";
type ConfigSuffix = (typeof CONFIG_SUFFIXES)[number];

function providerEnvName(field: ProviderField, suffix: ConfigSuffix) {
  return "QINGQIU_TEST_EMBEDDING_" + field + suffix;
}

function positiveInteger(value: string, name: string) {
  const number = Number(value);
  if (!/^\d+$/.test(value) || !Number.isSafeInteger(number) || number <= 0) {
    throw new SetupError(name + " must be a positive integer");
  }
  return number;
}

function loadProvider(suffix: ConfigSuffix): Provider {
  function value(field: ProviderField) {
    return process.env[providerEnvName(field, suffix)]!.trim();
  }

  const url = URL.parse(value("BASE_URL").replace(/\/+$/, ""));
  if (!url || url.protocol !== "https:" || url.username || url.password || url.search || url.hash) {
    throw new SetupError("QINGQIU_TEST_EMBEDDING_BASE_URL" + suffix + " must be an HTTPS API base URL");
  }
  if (/\/embeddings(?:\/multimodal)?$/.test(url.pathname)) {
    throw new SetupError("QINGQIU_TEST_EMBEDDING_BASE_URL" + suffix + " must end before /embeddings");
  }
  url.pathname = url.pathname.replace(/\/$/, "") + "/embeddings";
  const model = value("MODEL_ID");
  const key = value("API_KEY");
  const dimension = positiveInteger(value("DIMENSION"), providerEnvName("DIMENSION", suffix));
  const batchName = providerEnvName("BATCH", suffix);
  const batchSize = positiveInteger(process.env[batchName]?.trim() || "1", batchName);
  return { url, model, key, dimension, batchSize };
}

export function loadProviders(): Record<Side, Provider> {
  const missing = CONFIG_SUFFIXES
    .flatMap((suffix) => PROVIDER_FIELDS.map((field) => providerEnvName(field, suffix)))
    .filter((name) => !process.env[name]?.trim());
  if (missing.length) throw new SetupError("Missing required environment variables: " + missing.join(", "));
  return { a: loadProvider(""), b: loadProvider("_2") };
}

export async function startRelay(providers: Record<Side, Provider>) {
  const calls: Call[] = [];
  let phase = "probe";
  let failure: Error | undefined;
  let gate: Promise<void> | undefined;
  let releaseGate: (() => void) | undefined;

  const server = createServer(async (req, res) => {
    const side = req.url === "/a/embeddings" ? "a" : req.url === "/b/embeddings" ? "b" : null;
    if (req.method !== "POST" || side === null) {
      res.writeHead(404).end();
      return;
    }
    const provider = providers[side];
    try {
      const chunks: Buffer[] = [];
      for await (const chunk of req) chunks.push(chunk);
      const body = Buffer.concat(chunks);
      const input = JSON.parse(body.toString());
      const maxInputs = phase === "probe" ? 1 : Math.min(provider.batchSize, MAX_FIXTURE_INPUTS);
      if (input.model !== provider.model || !Array.isArray(input.input) ||
          input.input.some((text: unknown) => typeof text !== "string" || text.length > 512) ||
          input.dimensions !== provider.dimension) {
        throw new CheckFailure("Unexpected embedding request shape or dimensions for config " + side.toUpperCase());
      }
      if (input.input.length < 1 || input.input.length > maxInputs) {
        throw new CheckFailure("Config " + side.toUpperCase() + " sent " + input.input.length +
          " embedding inputs in " + phase + "; expected 1 to " + maxInputs);
      }
      if (calls.length >= CALL_LIMIT) throw new SetupError("Live embedding request limit exceeded");

      const call: Call = { side, phase, inputs: input.input.length, sentDimensions: input.dimensions };
      calls.push(call);
      if (side === "b" && gate) {
        const held = gate;
        gate = undefined;
        await held;
      }

      const response = await fetch(provider.url, {
        method: "POST",
        headers: { "Content-Type": "application/json", Authorization: "Bearer " + provider.key },
        body,
        redirect: "error",
        signal: AbortSignal.timeout(15_000),
      });
      call.status = response.status;
      const raw = await response.text();
      const decoded = tryParse(raw);
      if (!response.ok) {
        const code = decoded?.error?.code;
        if (typeof code === "string" && /^[a-zA-Z_.0-9-]{1,80}$/.test(code) && !code.includes(provider.key)) {
          call.providerError = code;
        }
        throw new LiveProviderError("Provider returned HTTP " + response.status + " for config " + side.toUpperCase() +
          (call.providerError ? " (" + call.providerError + ")" : ""));
      }
      const rows = decoded?.data;
      if (!Array.isArray(rows)) {
        throw new LiveProviderError("Provider response omitted the embedding data array for config " + side.toUpperCase());
      }
      call.receivedDimensions = rows.map((row) => Array.isArray(row?.embedding) ? row.embedding.length : null);
      res.writeHead(response.status, { "Content-Type": "application/json" }).end(raw);
    } catch (error) {
      failure ??= error instanceof CheckFailure || error instanceof SetupError || error instanceof LiveProviderError
        ? error
        : new LiveProviderError("Provider could not complete the request");
      // Do not copy provider error bodies into product logs or databases.
      res.writeHead(502).end("Live embedding relay failed; see the case result");
    }
  });

  const base = await new Promise<string>((resolve, reject) => {
    server.once("error", reject);
    server.listen(0, "127.0.0.1", () => {
      const address = server.address();
      if (address === null || typeof address === "string") {
        reject(new SetupError("Loopback embedding relay has no TCP address"));
        return;
      }
      resolve("http://127.0.0.1:" + address.port);
    });
  });

  function release() {
    gate = undefined;
    releaseGate?.();
    releaseGate = undefined;
  }

  return {
    calls,
    endpoints: { a: providerEndpoint(providers.a.url.href), b: providerEndpoint(providers.b.url.href) },
    configuration(side: Side) {
      const provider = providers[side];
      return {
        base_url: base + "/" + side, model_id: provider.model,
        requested_dimensions: provider.dimension, batch_size: provider.batchSize,
      };
    },
    setPhase: (value: string) => { phase = value; },
    checkHealth: () => { if (failure) throw failure; },
    holdNextB() {
      gate = new Promise<void>((resolve) => { releaseGate = resolve; });
    },
    release,
    async close() {
      release();
      await new Promise<void>((resolve, reject) => {
        server.close((error) => error ? reject(error) : resolve());
        server.closeAllConnections();
      });
    },
  };
}

function tryParse(text: string) {
  try { return JSON.parse(text); }
  catch { return null; }
}

export class LiveProviderError extends Error {}
export type Relay = Awaited<ReturnType<typeof startRelay>>;
