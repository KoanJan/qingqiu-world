# Embedding configuration switch

This case checks that an A-to-B switch can publish with a missing legacy event source and includes KB documents written during the switch. It starts the real server with isolated data, creates two embedding configurations through the product API, and uses three short synthetic documents.

## Run

From the repository root, install the [test dependencies](../../../README.md) and export these variables in your shell:

| Field | A | B |
| --- | --- | --- |
| Base URL | `QINGQIU_TEST_EMBEDDING_BASE_URL` | `QINGQIU_TEST_EMBEDDING_BASE_URL_2` |
| Model ID | `QINGQIU_TEST_EMBEDDING_MODEL_ID` | `QINGQIU_TEST_EMBEDDING_MODEL_ID_2` |
| API key | `QINGQIU_TEST_EMBEDDING_API_KEY` | `QINGQIU_TEST_EMBEDDING_API_KEY_2` |
| Dimension | `QINGQIU_TEST_EMBEDDING_DIMENSION` | `QINGQIU_TEST_EMBEDDING_DIMENSION_2` |
| Batch size (optional) | `QINGQIU_TEST_EMBEDDING_BATCH` | `QINGQIU_TEST_EMBEDDING_BATCH_2` |

Use OpenAI-compatible HTTPS base URLs ending before `/embeddings` and positive dimensions supported by the configured models. The two sets can specify the same provider, model, and key. For example, DashScope `text-embedding-v3` at 1024 and 768 also exercises a change in vector length. If the exports are in `~/.bash_profile`, load it in the shell that runs the command.

~~~bash
npm --prefix tests run case -- cases/D/embedding-config-switch/scripts/run.ts
~~~

Both the direct command and `npm --prefix tests run test:d` run this case. The case checks the eight required inputs and any supplied batch sizes before starting the server or calling a provider. Each batch size defaults to 1 when unset or blank and otherwise must be a positive integer. The loopback relay gives each configuration its own route, injects that configuration's credential, and pauses B's first rebuild request. It forwards only synthetic text and caps each request at two inputs and each run at 12 requests, with no relay retries.

Document readiness and switch progress are checked by polling product state. The case has one five-minute execution budget after initial startup. If a poll is interrupted, `product_observations.json` records what it was waiting for and the last observed state. HTTP requests and server cleanup retain their own operational timeouts.

## Checks

1. Saving each configuration sends one probe request with one input. The request uses that configuration's dimension and the measured length matches it. The two configurations receive distinct IDs and retain their configured batch sizes.
2. After activating A, upload the first document and verify that its two chunks are embedded in batches according to A's configuration. Seed and verify two vectors under A in the isolated SQLite fixture. One references an event whose message is missing, and the other references a missing event. Activate B through the API and hold its first rebuild request. Upload the second document during that hold. The active configuration must remain A and both documents must be ready with A vectors.
3. Release B's request and wait for publication and cleanup. The rebuild batches use B's configuration, including a partial batch when applicable. Every active chunk in both documents must have exactly one vector with B's configuration ID and dimension. Restart the owned process. B must still be active and a third upload must produce B vectors.
4. The isolated process sets `KB_FLAT_THRESHOLD=1` to exercise both graphs with the same small fixture. A's graph must remain active during rebuild. B must acquire its own graph after publication and A's file must be removed. An SQLite query plan confirms that querying a KB by configuration uses the vector index.
5. After publication and cleanup, A's two orphan vectors must be gone and B must have created neither vector. The legacy event must remain with its original reference. The server log must record an English `WARN` with that event's ID, type and missing message ID.

Each run writes an ignored `reports/<run>/` directory. Start with `report.md` and `result.json`. Under `data/`, `provider_calls.json` records statuses, batch sizes and dimensions, `product_observations.json` records API and read-only SQLite observations, and `server-1.log` and `server-2.log` record the owned processes. The relay keeps credentials out of the product configuration and recorded request data.

`PASS` (0) means every check passed. `FAIL` (1) means the observed product behavior contradicted a check. `ERROR` (2) covers setup or tooling failure. `INCONCLUSIVE` (3) means the live provider did not supply enough evidence or the execution budget expired before the checks completed. This run covers KB writes, steady-state HNSW, cleanup and persistence after a clean restart. Separate checks cover the transient Flat handoff, retrieval and interruption recovery.

## Related acceptance checks

The Go [handoff and recovery tests](../../../../server/internal/service/embedding/) use local provider fixtures. They check Flat retrieval while B's HNSW request is held, forced exits around durable commits, cancellation, retry, and cleanup.

The live KB retrieval smoke test uses the environment variables in column A, including the optional batch size. It probes the provider and indexes two synthetic documents at a threshold of one. It then runs one vector-only query and checks that HNSW ranks the matching document first.

~~~bash
go -C server test -tags live_embedding ./internal/service/kb -run '^TestLiveKBEmbeddingRetrieval$' -count=1 -v
~~~
