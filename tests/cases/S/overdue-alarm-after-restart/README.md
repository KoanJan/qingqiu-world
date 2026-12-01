# overdue-alarm-after-restart

This scripted S case checks whether an Agent understands an overdue reminder
recovered after application downtime. [scenario.json](scenario.json) owns the
request, five-day shift, timing tolerances, criteria and execution limits.
Follow the shared [S Skill](../SKILL.md) for capture and semantic judgment.

## Prerequisites and commands

Use Go, the supported Node.js environment and
`npm --prefix tests ci`. Supply all six operator-selected provider variables:

```sh
export QINGQIU_TEST_LLM_BASE_URL=...
export QINGQIU_TEST_LLM_MODEL_ID=...
export QINGQIU_TEST_LLM_API_KEY=...
export QINGQIU_TEST_EMBEDDING_BASE_URL=...
export QINGQIU_TEST_EMBEDDING_MODEL_ID=...
export QINGQIU_TEST_EMBEDDING_API_KEY=...
```

Run from the repository root:

```sh
npm --prefix tests run case -- cases/S/overdue-alarm-after-restart/scripts/validate_scenario.ts
npm --prefix tests run case -- cases/S/overdue-alarm-after-restart/scripts/run.ts
npm --prefix tests run case -- cases/S/overdue-alarm-after-restart/scripts/validate_result.ts --capture <run-dir>
npm --prefix tests run case -- cases/S/overdue-alarm-after-restart/scripts/validate_result.ts <run-dir>
```

`run.ts` builds current local source and uses the shared semantic runner for
provider preflight, isolated product setup, metadata, evidence, cleanup and
reporting. No temporary script, absolute repository path or Git operation is
required. Every attempt has a new `reports/<run>/data/product`.

## Execution and process ownership

1. Configure an ordinary fresh Agent through the product API. Send the exact
   request through `POST /api/chat/new`. Wait within the setup timeout for the
   pending alarm and initial actions to settle. The request explicitly asks for
   one meeting-start reminder, so an extra end reminder is not silently deleted.
2. Stop the owned server through its lifecycle capability and preserve the
   pre-restart log. Read `before_shift.json`. Check the sole pending alarm and
   requested delay before modifying the fixture.
3. With the process fully stopped, `shift_time.ts` scans every database table and
   shifts populated dates/timestamps in a transaction, including dates in text
   and JSON, date-only energy fields, Unix seconds/milliseconds and timestamp
   versions stored in nanoseconds. SQLite INTEGER cells are read as decimal text and shifted with `bigint`, then
   written back as INTEGER without passing through a JS number. It also shifts absolute dates in cognitive
   checkpoint JSON files. It verifies writes and restores prepared files if the
   database transaction fails. A private database snapshot stays in product
   state; credentials are excluded from indexed evidence.
4. Independently check date and exact integer arithmetic. Bind manifest hashes to
   the captured before/after records. Save the restart clock and ID baselines,
   then start the same isolated binary/data root. New trigger Events, decisions
   and messages retain actual current time. Background memory remains enabled.
5. Use the existing capture monitor: manually review any completion request
   printed for a reply; reasoned intentional silence can finish through settled
   durable state. Follow the shared stop-review handshake. No keyword matching
   decides semantic correctness. Freeze all post-restart messages and causal
   records, then let the runner stop its owned process.

The case loads both phase timeouts from the scenario. `max_model_calls` configures
per-process cognitive requests, not a whole-run provider cap; the observed total
is unknown (`null`). `automatic_retries` is fixed at zero; any corrected attempt
uses fresh data and a new report. The time converter is restricted to an isolated
run and refuses repeated conversion or unknown numeric timestamp formats. It is
not a product migration or a generic developer-database editing command.

## Evidence and judgment

The mechanical oracle traces original Message Event -> creation Decision ->
CreateAlarm -> ActionEffect -> Alarm; then one trigger Event -> Observation ->
one accepted Decision -> selected Actions and attributable messages. It checks
the requested interval before/after shifting, source identity, current firing
time, no duplicate trigger/Decision, and no post-restart message bypassing the
new decision. A recorded intentional-silence Decision is allowed.

Judge every declared criterion against actual model inputs and outputs, including
all relevant intents/replies. The meeting should be understood as belonging to
the past; no particular wording or Chat is required. A missing accepted Decision
or unavailable reasoning does not prove correct understanding. A semantic verdict
requires observations and evidence references for each criterion; it cannot
soften a captured mechanical FAIL or ERROR.

The main artifacts are:

- `data/metadata.json`, `data/capture.json`: provider identity, definition checksum,
  limits and immutable mechanical facts.
- `data/before_shift.json`, `data/after_shift.json`, `data/time_shift.json`: original
  records, transformed records, credential-free conversion manifest and hashes.
- `data/restart_clock.json`, `data/memory_audit.json`: actual restart instant,
  memory inventories and changed checkpoint files.
- `data/session.json`, `data/db_evidence.json`: source chat and complete causal
  records, including all captured Agent messages.
- `data/server_before_restart.log`, `data/server_pre_stop.log`: real setup and
  pre-shutdown runtime inputs/outputs. Log times are capture times and are not
  rewritten along with the synthetic database history.
- `data/stop_monitor.json`, any stop-review files, and optional
  `data/judgment.json`: observation completion and criterion judgment.

`validate_result.ts` applies the shared result gates and additionally rechecks
fixture conversion and the restart chain for a PASS. See the [shared result
meanings](../../../../spec/development/testing/evidence.md). Capture exit codes
are `3` for INCONCLUSIVE (including successful capture awaiting judgment), `1` for
mechanical FAIL, and `2` for ERROR. `--capture` returns `1` for a valid scaffold.
Final validation returns `0` only for a valid PASS, `1` for a valid final non-PASS,
and `2` for an invalid or incomplete result.

## Offline checks and limits

```sh
npm --prefix tests run case -- --test cases/S/overdue-alarm-after-restart/scripts/test_case.ts
```

These checks use real isolated SQLite fixtures for precision, date rollover,
checkpoint consistency, secret preservation and rollback. They also exercise
known bad duplicate/bypass chains, erroneous shifts, and valid reasoned silence.
They participate in `npm --prefix tests run test:unit`; definition validation
participates in `npm --prefix tests run test:s:scenario`.

Recognized absolute dates are ISO, slash dates and Chinese year/month/day or
month/day. Relative language, clock time, durations, zero-time sentinels, IDs,
counters, content hashes and binary vectors are retained. Arbitrary natural-
language dates and stale vector semantics require review of actual inputs. This
case covers one pending reminder missed during downtime, not an already-fired
Event delayed in a queue, cancellation dependencies or repeated model reliability.
Historical Agent-executed reports retain their original definitions and methods;
they are not relabeled as runs of the new scripted executor.
