# Experiments About Mechanism Effects

X cases produce experimental evidence about a mechanism's incremental benefits, costs, or behavioral effects under declared conditions. They inform design decisions; they are not routine regression or product-quality tests, release acceptance, or PR gates. Quality, token use, and response time may be measured without making one condition's desired behavior the experiment's passing criterion.

These are minimum evidence requirements informed by the [PersonState ablation](../../../tests/cases/X/person-state-ablation/README.md). That case provides an implemented example, not a mandatory method or a general experiment framework. An X case need not remain a maintained test of the evolving product or be rerun for ordinary product changes.

Put each experiment under `tests/cases/X/<case-name>/` using the [case directory layout](case_directory.md) and shared [isolation and evidence rules](evidence.md). Its protocol may be a section in the case README or a separate versioned definition. No separate schema or shared executor is required.

## Minimum Experiment Contract

Before collecting observations, record:

- The mechanism question or hypothesis, comparison conditions, intended intervention, and unit of comparison.
- The declared subject versions and inputs, starting state, model/tool configuration, and conditions kept comparable. Identify other differences and plausible confounders; change only the intended mechanism where practical.
- What will be observed and how: for example decisions, actions, effects, speech, silence, token use, or elapsed time. State how missing or ambiguous observations will be represented.
- The execution method, planned repetitions or stopping rule, time/request/retry limits, and initial analysis approach. Choose the scope for the question and intended claim; there is no universal minimum sample count.

Capture the actual inputs and outputs needed to audit the comparison. Compute counts and numerical differences with code. Interpretations must cite the observations and explain uncertainty and scope; a difference alone does not establish causation. Use the contract here for X instead of the D/S requirement-and-pass/fail contract.

## Methods and Exploration

Pairing, randomized order, blinding, judge calibration, multiple models, and statistical intervals are case-specific choices. Explain relevant limitations of the chosen method; none of these techniques is mandatory for every X case. Stronger claims require supporting evidence, while a small exploratory experiment may provide useful, explicitly limited observations. No observed difference does not establish equivalence or universal lack of value.

Exploration may reveal new questions, metrics, or scenarios. Preserve the earlier protocol and observations, record changes and their reasons, and distinguish analyses chosen before collection from those developed after seeing results. Additional or confirmatory runs use a recorded protocol version; explain any pooling or exclusion. Retain failed and incomplete attempts rather than selectively replacing unfavorable observations.

## Fixed Subject Versions and Reproducible Interventions

An X protocol declares the product source for every condition independently of the current workspace. Pin full commits or equally immutable source identities; record the harness version separately. Do not silently build HEAD, substitute current local source, or require a particular mechanism to remain in the evolving product tree. If declared source is unavailable, stop with a diagnostic result rather than changing the comparison.

When a condition is a modification of a baseline, keep that intervention in a versioned case-owned script or patch. Apply it only to a fresh disposable export of the declared baseline, verify its preconditions and exact allowed source difference, and retain its bytes, checksum and resulting source identities. Never apply the experimental intervention to the developer's product tree or commit the generated modified product source. Both conditions are built from their declared inputs even when the workspace happens to match one of them.

Record original input and starting-state identities, source/intervention identities, actual commands, provider/model configuration, limits, output traces and analysis. Future executions reproduce the declared comparison; stochastic model outputs and wall-clock conditions may still vary.

## Validity, Observations, and Conclusions

Report separately whether execution and comparison controls were valid, what was observed, and what conclusion those observations support. Include counterevidence, unresolved observations, and limitations. The declared checks concern protocol and evidence validity; a subject's behavioral error or a result against the hypothesis is experimental data, not by itself a failed experiment.

When using the shared result statuses, an X `PASS` means the declared execution, evidence, and analysis checks are complete; it does not mean one condition wins or a product change is approved. `FAIL` identifies a control/protocol contradiction, `ERROR` a setup/execution failure, and `INCONCLUSIVE` missing evidence or unfinished judgment required by that case. The README states the status scope and commands. An unresolved observation may limit a conclusion without invalidating the comparison; report which layer is affected. A complete, valid experiment may conclude that no clear benefit was observed or that the evidence cannot distinguish the conditions. Neither conclusion requires continuing until a preferred result appears.

The common report format is sufficient; no additional status enum or universal result schema is required. Product decisions may use the findings with their stated limits. Any recurring product guarantee derived from them needs its own D/S acceptance criteria and checks.
