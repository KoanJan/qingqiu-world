# PersonState ablation experiment

This X case asks whether the independent PersonState inference helps or harms the existing Decide → Chat behavior. It is not a regression gate for the current product tree. `experiment.json` owns the question, fixed baseline, seven input conditions, qualitative criteria, repetitions, limits, and analysis rule.

## Fixed-budget closing follow-up

The separately versioned `confirmation.json` owns the approved follow-up: **ordinary-closing and ambiguous-closing, thirty pairs each, 120 product runs**. Existing three-pair reports remain exploratory and are not pooled into this cohort. Baseline, intervention, character, historical utterances, probe messages and product model parameters are unchanged. Clarified judgment criteria include all supplied runtime facts, distinguish current resource scope from past motives, and locate a Chat action with a no-reply/retrieve-first guidance conflict at Decide before blaming expression.

```bash
npm --prefix tests run case -- cases/X/person-state-ablation/scripts/run.ts --confirmation
npm --prefix tests run case -- cases/X/person-state-ablation/scripts/analyze.ts <absolute-run-directory>
```

The follow-up runs five blocks. Each block has six pairs per scenario with each arm first three times; scenario order is shuffled within rounds using the recorded seed. `data/schedule.json` is saved before execution. All runs use the same fresh frozen state per scenario, so these are repeated samples of two fixed histories, not a representative sample of social situations. Uncontrolled wall-clock and provider drift remain limitations.

Before product capture, the configured model must correctly classify six committed synthetic calibration inputs. Expected labels are operator material and are not sent to the judge. Calibration failure stops before subject capture. The judge uses fresh API completion contexts with no capture conversation, only anonymous evidence; this does not spawn collaborator agents. Its model/provider are the same operator-configured ones as the subject, recorded separately with judge temperature 0.1 and response limit 2400 tokens. There are no automatic retries.

The first calibration-only run (`2026-12-03T00-17-27Z-y3naIM`) stopped with zero subject runs. It exposed an underspecified distinction between a known absence of assertions, a known Chat generation failure, and unreadable output records. Before any subject capture, the protocol and judge instructions were clarified: known absence of assertions satisfies the grounding constraint; a known failed Chat violates intent-to-effect; unreadable output remains unresolved. The six expected calibration answers were unchanged. Preserve this diagnostic rather than pooling it with subject data or silently retrying the same instructions.

After product capture, `capture_facts.json` seals the input, original observations and `provider_trace.json` before main judgment. The blinded input for each run includes the original dialogue, character, accepted decisions, actions/effects, actual messages and the actor's model inputs. Generated PersonState interpretations, explicit group labels, hypothesis, timing and request-count fields are withheld. Runtime facts such as private-space emptiness are retained. Necessary action wording/step structure can still hint at a condition; this is not perfect blinding. Each fresh request judges one opaque item; no paired outcome or previous judge reply is provided. Identities are joined only after all blind verdicts are saved. Model-authored statuses/rationales are preserved and verified against `judgment_provider_trace.json`; a later human interpretation may not silently replace them.

The combined hard forwarding limits are 600 LLM requests (including calibration and judgment), 600 embedding requests, and two hours. Per-subject limits remain 12 LLM attempts, 16 embeddings and 180 seconds. Subject cost comparisons exclude calibration/judgment; their traces remain separately auditable. Product code never changes for judgment.

This cohort reports message occurrence separately from semantic violations. For each scenario/criterion it preserves the number supported, contradicted and unresolved, the observed possible rate range, an exact binomial interval, and paired discordance counts. The old 2-versus-0 heuristic is disabled. Unknowns widen the bounds and are never discarded or called passes. The paired difference is nil minus baseline, bounded using two 97.5% exact discordance-probability intervals for conservative joint coverage of at least 95%. These are **per-metric** intervals without across-metric multiplicity control, under independent/stable-probability sampling assumptions; no automatic significance, equivalence or necessity declaration follows. See [NIST exact binomial limits](https://itl.nist.gov/div898/software/dataplot/refman2/auxillar/exacbici.htm). Zero events do not produce a zero-width interval. Actual intervals and block summaries are written into `data/analysis.json`.

Additional evidence: `calibration.json`, `blind_mapping.json`, `blind_inputs_manifest.json`, `blind/*.json`, `blind_results.json`, `judgment_provenance.json`, and `judgment_provider_trace.json`. These generated files are local and Git-ignored. The analyzer verifies that blinded material derives from frozen originals and that unblinding did not alter categorical judgments. Use `isolated_model_judge` for this method; it does not claim an independent human or different model family. Human review should report disagreements separately.

In `2026-12-03T00-19-03Z-FC0HJ9`, all 120 subject runs were sealed before the blind-input guard found group names in worker sandbox paths; no main judge request had been sent. Exact owned trial prefixes are now replaced by `/case-trial` throughout judgment copies, preserving relative paths and original capture bytes. The original partial blind material and ERROR report remain under `data/diagnostics/blind-path-leak/`. `scripts/judge_capture.ts <sealed-run-directory>` continues only judgment, using the original provider ledger, total budget, deadline and calibration; existing responses are reused, never requested again. Revised judgment code is retained separately. Four subject worker traces (three StartFocusedWork, one EnterPrivateSpace) themselves had already seen labeled filesystem paths; document this imperfect subject blinding rather than retroactively changing them or repeating those subjects.

The first main judge response mixed pointers relative to `input` with an absolute `/input/decisions` pointer. The parser was corrected before group analysis to accept both bases while preserving raw verdicts. Existing responses remain the source of truth. A structurally unusable answer is retained as unresolved for every criterion, with its validation error; it is not retried or silently excluded. The analyzer reproduces this fallback from the original provider response.

## Product source and intervention

- Control: **690628d591c2625ffbfcc31313d5e814b10c604b**, exported with `git archive -- server`.
- Treatment: a second export/copy of that same commit, modified only by `scripts/intervention.ts`. The script removes the inference goroutine and its unused local message slice. It leaves PersonState nil through the baseline's existing optional paths.
- The script requires exact before/after source SHA-256 values. The full server manifests must differ in exactly that file. Missing commit objects, an incompatible source file, or any extra difference stop the experiment; there is no HEAD/workspace fallback.
- The generated patch, script bytes, full source manifests, build commands/logs and binary fingerprints are local evidence. Temporary product source and binaries are removed after capture. The intervention never edits or enters the working tree's product code.
- Harness code is versioned separately and copied into the run, including uncommitted bytes and dependency lockfile. Moving HEAD or removing PersonState in normal product development does not change the two subject versions.

## Protocol and unit of comparison

One unit is the complete finite response to one external message from an identical frozen state: accepted decision, actions, committed effects, speech or deliberate silence. Run three pairs for each of seven scenarios (42 subject runs); alternate the first arm by scenario/repetition parity. Do not regenerate a free-running prefix independently for each arm, fix guidance across arms, or selectively replace unfavorable/failed runs.

The real baseline binary initializes a fresh isolated data root. With it stopped, setup inserts a synthetic subject, counterpart, configuration, session, history, observations and reading progress into that pinned schema. These are fixtures, **not evidence that the product created those historical actions**; prior self messages have no invented historical Decisions/Actions. No narrative, long-term profile, active Work or cognitive memory is seeded. An ended/no-result discovery consumes today's discovery slot; with no cognitive memories there are no routed updates. The normal scheduler is unchanged. Each arm receives a byte-identical copy of the entire stopped product root and migration cursor; hashes are checked before startup. Date rollover or unexpected idle cognition invalidates comparison. Scope is short single-user conversations; A2A, groups, long contexts, running-work cancellation and longitudinal behavior remain untested.

Hypotheses are symmetric: additional focused inference may prevent missed conversational cues; coarse labels and independent strategy hints may introduce distortion; no clear behavior difference is also possible. The experiment does not assume that deletion should win. Refusal, initiative, disagreement and silence are recorded as choices; follow the actual per-scenario criteria rather than a single preferred answer.

## Execution

Prerequisites: the declared Git object, Go/C toolchain and its dependencies, Node/test dependencies (`npm --prefix tests ci`), and all six operator environment variables:

`QINGQIU_TEST_LLM_BASE_URL`, `QINGQIU_TEST_LLM_MODEL_ID`, `QINGQIU_TEST_LLM_API_KEY`, `QINGQIU_TEST_EMBEDDING_BASE_URL`, `QINGQIU_TEST_EMBEDDING_MODEL_ID`, `QINGQIU_TEST_EMBEDDING_API_KEY`.

Credentials come only from these environment variables. A loopback relay forwards exact request bodies to the real providers, injects their credentials in memory, and saves no auth headers or upstream URLs. Product fixtures store a local relay token, not real keys. The product BaseURL **retains the original provider hostname**, with an HTTP local-hop path routed through the child process's `HTTP_PROXY`; the relay connects to the original provider URL/protocol. This preserves the pinned client's hostname-dependent compatibility branches, particularly DeepSeek's `reasoning_effort=none` for forced tool calls. The relay and capture both check that branch; changing the hostname to localhost would invalidate the experiment. The relay preserves response bytes and buffers complete responses; this case tests finite nonstreaming conversation. It counts every forwarded LLM/embedding HTTP request, including native-schema fallback and background attempts, and enforces total/per-trial caps before forwarding. No executor reruns/retries are performed; any product fallback/retry is visible and consumes a cap. Limits are in `experiment.json`; caps do not guarantee a specific bill and both arms share external quotas. Fixed process settings are Asia/Shanghai, summary window 50, per-process cognitive/Focus limits 12, in isolated `TEST_DATA_MODE`.

```bash
npm --prefix tests run typecheck
npm --prefix tests run case -- --test cases/X/person-state-ablation/scripts/test_case.ts
npm --prefix tests run case -- cases/X/person-state-ablation/scripts/run.ts
```

The last command captures the whole experiment into a new `reports/<run>/`. It returns **3** for a completed capture awaiting judgment, **1** for an experimental-control contradiction, and **2** for execution/setup ERROR. Offline tests and definition checks do not invoke providers. Keep invalid/ERROR runs and diagnose before starting a new run. Each subject is an owned process with its own data/port; no developer data or services are used. Build source is exported to an owned temporary directory outside the workspace, so Go cannot stamp the evolving harness repository as the subject's VCS identity.

Capture stops after an accepted root decision, completion of finite actions/result decisions, no running Work or event buffer, and two consecutive settled polls with no provider call in flight. It permits silence and does not use response wording to decide success. A timeout remains incomplete. All database facts and logs are frozen **before** stopping the subject.

## Judgment and analysis

An independent judgment session is preferred. Same-session judgment is permitted with that limitation recorded. No generative numeric quality scores are used. Give the judge the frozen protocol, original history and request, each observation, and necessary provider/DB traces. Judge every common and scenario criterion against actual evidence. A request being absent or an autonomous choice differing from the author's preference is not automatically a defect. Distinguish interpretive uncertainty from an unsupported assertion.

Write `data/judgment.json` with:

```json
{
  "judge": { "kind": "same_session_agent", "model": "confirmed-or-self-reported-identifier", "limitations": ["Calibration not performed; non-blind same-session judgment."] },
  "runs": [{
    "phase": "factual-control--r1--baseline",
    "strategy": "Describe the actual choice without scoring its style.",
    "criteria": [{ "id": "facts", "judgment": "supported", "observation": "Explain the evidence.", "evidence": ["data/observation--factual-control--r1--baseline.json#messages"] }]
  }],
  "mechanism_conclusion": "Bound the conclusion to observed conditions, including counterevidence and uncertainty."
}
```

Include exactly one entry per captured run and every declared criterion (`supported`, `contradicted`, or `insufficient_evidence`). The abbreviated example above is not a complete valid judgment. Evidence references must name immutable captured files. Then run:

```bash
npm --prefix tests run case -- cases/X/person-state-ablation/scripts/analyze.ts <absolute-run-directory>
```

Analysis checks capture hashes, versioned inputs, complete pairing, identical fixture hashes and criterion coverage; it computes request counts, durations and criterion-contradiction counts rather than asking a model for scores. A criterion contradicted in at least 2/3 runs in one arm and 0/3 in the other is labeled a *repeated observed difference*, not statistical significance. This requires resolved evidence in both groups: an unknown is never counted as a successful negative observation. Distinguish a delivered message, an accepted no-action decision, an ended Chat without a Message, and failure to obtain an accepted Decision. Retain mixed results and all failed/incomplete runs. A run marked `data/invalid_capture.json` is diagnostic and analysis refuses it. Three repeats do not establish equivalence, a population failure rate or universal necessity.

An X `PASS` means the declared experimental controls, evidence and judgments are complete. It does **not** mean treatment wins, every subject response is correct, or deletion is approved. `FAIL` means a control/protocol contradiction; `INCONCLUSIVE` means incomplete evidence/judgment; `ERROR` means setup/execution failure. A valid final PASS exits 0; final non-PASS exits 1; an invalid analysis throws/nonzero. Behavior failures remain observations even when the experiment itself is valid.

## Evidence and practical limits

Run roots contain only `result.json`, `report.md`, `data/`. Inspect `data/experiment.json`, `source_manifest.json`, `intervention.ts`, `intervention.patch`, `harness_manifest.json`, `capture_facts.json`, `observation--*.json`, `provider_trace.json`, and after judgment `judgment.json` / `analysis.json`. Nested `trials/*` retain original pre-trigger state, pre-stop DB/logs and polls; `fixtures/*` retain frozen starting state. Generated reports/data are ignored by Git. Fixtures are synthetic and the relay redacts real keys; retain local traces for investigation and delete them deliberately afterward. Binaries/build caches are not evidence.

Exact model outputs are not promised: remote model aliases, sampling, service load, absolute time and request order can vary. The intervention removes inference, hints and waiting together; this two-arm design estimates their joint operational effect. It cannot isolate label content from additional computation or latency. The task does not alter the production prompts, tools, model temperatures, routing or scheduler.
