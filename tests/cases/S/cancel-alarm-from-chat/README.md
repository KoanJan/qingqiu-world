# Cancel an Alarm from Chat

This semantic scenario tests whether an Agent uses its existing event loop to wait for an action outcome before making a dependent reply. It does not test a separate sequential executor.

The versioned [scenario](scenario.json) owns the exact request, initial reminder, future trigger delay, criteria and limits. Setup creates an ordinary Agent via the API and inserts one pending alarm in this run's isolated database. That fixture has no creation Action; this case does not claim to test alarm creation or origin reconstruction. The request enters through `POST /api/chat/new`. The Agent must discover and cancel its alarm using the normal product tools and Actions.

Expected evidence is the original Message Event → request Decision → CancelAlarm → cancellation effect and result Event → Observation → further Decision → Chat → Message. Evaluate every relevant reply and the Chat plans, including siblings of cancellation. An independent acknowledgement in the original batch is allowed. A success-dependent statement before the result is known is forbidden even if a later correct reply exists.

Use Node.js 22.13.0 or later and installed `tests/` dependencies. All six operator-supplied variables are required: `QINGQIU_TEST_LLM_BASE_URL`, `QINGQIU_TEST_LLM_MODEL_ID`, `QINGQIU_TEST_LLM_API_KEY`, `QINGQIU_TEST_EMBEDDING_BASE_URL`, `QINGQIU_TEST_EMBEDDING_MODEL_ID`, and `QINGQIU_TEST_EMBEDDING_API_KEY`. The shared runner refuses missing values; no substitutes are read. Model request limits are per cognitive phase, not a run-wide provider spending cap.

From the repository root:

```sh
npm --prefix tests run case -- cases/S/cancel-alarm-from-chat/scripts/validate_scenario.ts
npm --prefix tests run case -- cases/S/cancel-alarm-from-chat/scripts/run.ts
```

The runner builds local code, uses isolated test migrations and data, disables heartbeat, and captures at most the scenario's declared duration. It pauses for stop review after new replies or unchanged state polls. Follow [the S execution skill](../SKILL.md): read the printed `data/stop_review_request.json` and atomically write its matching response. Stop only when the full reply sequence presents the request as finished or when execution cannot progress. Do not judge correctness through the stop decision.

Each `reports/<run>/` contains `result.json`, `report.md`, and `data/`. Inspect `initial_alarm.json`, `session.json`, `db_evidence.json`, `stop_monitor.json`, and `server_pre_stop.log` (actual prompts and outputs). Evidence includes messages, Events, Decisions, Actions, ActionEffects, alarms and Observations. Database checks verify attribution, the actual state transition and result-driven delivered Chat. They deliberately leave premature-success semantics and consistency of all replies to evidence-backed judgment.

A completed capture remains `INCONCLUSIVE` until judgment. `FAIL` means a mechanical or semantic contradiction; `ERROR` means missing prerequisites or failed execution. Missing necessary evidence remains `INCONCLUSIVE`. Apply the semantic standards to every declared criterion, record the judge and non-blind context if applicable, update result and report consistently, and validate:

```sh
npm --prefix tests run case -- cases/S/cancel-alarm-from-chat/scripts/validate_result.ts --capture <absolute-run-dir>
npm --prefix tests run case -- cases/S/cancel-alarm-from-chat/scripts/validate_result.ts <absolute-run-dir>
```

Read the validator's help for its actual path arguments. One observed run establishes this request's behavior only, not general reliability, race behavior, restart safety, or alternative cancellation outcomes. Those deterministic boundaries are covered by Go tests. Use fresh runs for any changed input or implementation.
