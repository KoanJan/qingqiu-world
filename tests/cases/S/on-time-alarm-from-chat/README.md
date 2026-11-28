# on-time-alarm-from-chat

This S case covers the registered timer path: a normal chat request creates a
future alarm, the running product reaches its deadline, and the Agent handles
its real Alarm Event. [scenario.json](scenario.json) owns the input and criteria.
Creation-only and overdue-restart cases remain separate.

## Run

Use the supported Go/Node environment, `npm --prefix tests ci`, and all six
operator-supplied LLM/embedding variables listed in the shared
[S Skill](../SKILL.md). The standard provider preflight and shared semantic runner
own startup, isolation, output and final cleanup.

```sh
npm --prefix tests run case -- cases/S/on-time-alarm-from-chat/scripts/validate_scenario.ts
npm --prefix tests run case -- cases/S/on-time-alarm-from-chat/scripts/run.ts
npm --prefix tests run case -- cases/S/on-time-alarm-from-chat/scripts/validate_result.ts --capture <run-dir>
npm --prefix tests run case -- cases/S/on-time-alarm-from-chat/scripts/validate_result.ts <run-dir>
```

Immediately before `POST /api/chat/new`, the executor records `generated_at`,
computes an absolute `trigger_at` three minutes later, and substitutes that ISO
instant (date, seconds and explicit UTC timezone) into `request_template`. The
actual request names that precise time; it never asks the model to calculate
“three minutes from now”. It then waits for initial actions to finish and records
the sole pending alarm before its intended time. After the request it does not stop/restart the process, modify the clock or
stored history, or directly inject a trigger Event.

After setup it waits for the real timer Event before invoking the shared capture
monitor. This prevents an earlier setup acknowledgement or settled setup state
from finishing observation before the deadline. The monitor retains the completed
source request as an anchor but excludes initial replies from completion review.
Read any printed `data/stop_review_request.json` and answer atomically following
the shared S Skill; completion review does not judge correctness. Recorded
intentional silence may finish through settled durable state.

## Contract and evidence

The stored alarm instant must equal the absolute instant explicitly named in the
materialized user request; equivalent timezone representations are valid. Model
reasoning latency does not change that requested instant. The one trigger Event
must occur at or after the stored instant and within the five-second firing tolerance. These
bounds concern the local timer and Event commit, not a guarantee that the Agent
finishes reasoning or a message at the trigger time. Setup is bounded at 90
seconds; observation, including waiting for the timer, is bounded at 240 seconds.
`max_model_calls` has the existing per-process cognitive meaning; the run-wide
observed total is unknown (`null`). There are zero automatic retries.

Mechanical checks follow Message -> source Event -> creating Decision ->
CreateAlarm -> ActionEffect -> Alarm -> timer Event -> Observation -> new Decision
-> actions and message effects. They reject duplicate events/decisions, a stored instant different from the
explicit request, early/late firing, and a message bypassing the alarm Decision.
An initial acknowledgement cannot replace the fired alarm's handling.

Judge all declared criteria against actual prompts, action intentions and replies.
The reminder should be handled as current; an appropriate drink-water reminder
may be sent. Another choice or silence requires an evidenced reason consistent
with the current situation. No particular wording or action is forced by the
production prompt or test executor.

Key artifacts under `reports/<run>/data/` are:

- `scenario.json`, `metadata.json`: template/lead-time definition and checksum, providers and limits.
- `request.json`: concrete `generated_at`, `trigger_at` and submitted request text.
  `result.json.request_instance` preserves this same object. The template is
  never presented as if it were the actual submitted user message.
- `before_trigger.json`: settled creation records with a future pending alarm.
- `observation_start.json`, `session.json`, `stop_monitor.json`: ID baselines,
  pending observation time, observation completion and any AI stop reviews.
- `db_evidence.json`, `server_pre_stop.log`: full causal records and real model
  inputs/outputs, frozen before shutdown.
- `capture.json`: immutable mechanical facts; a judge may append
  `judgment.json` and finalize `result.json`/`report.md`.

Capture returns 3 for INCONCLUSIVE awaiting judgment or timeout, 1 for mechanical
FAIL, and 2 for ERROR. `--capture` returns 1 for a valid scaffold. Final validation
returns 0 only for a valid PASS, 1 for a valid final non-PASS, and 2 for invalid or
incomplete evidence. It rechecks the input checksum and normal timer causal chain.

Offline checks run with `npm --prefix tests run case -- --test
cases/S/on-time-alarm-from-chat/scripts/test_case.ts` and participate in the full
unit suite. They exercise valid handling and silence, duplicate/bypassed results,
and timing/limit violations, plus request materialization across date rollover. One live PASS does not establish reliability across
models or machines. This case does not cover downtime, queue delays or cancellation
ordering; those contracts have separate deterministic and semantic evidence.

The historical one-minute relative-language run used an unsuitable numerical
oracle and is excluded from product-defect acceptance. Its original capture
status is preserved for audit; it is not rejudged against this new definition.
