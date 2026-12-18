# Test Engineering Inventory

This is a map of test assets and their boundaries, not a record of successful runs. Check the linked files against the working tree when planning an Issue or release. Record actual commands, revisions, results, and unverified risks in the Issue or PR. Update this inventory when an execution path or coverage boundary changes.

## Execution Entry Points

| Entry point | What it runs | Boundary |
| --- | --- | --- |
| `cd server && go test ./... -count=1 -short` | Go package tests. | A package result does not establish a full application startup or a model-dependent answer. Some packages may need external assets even in a short run; report any setup failure separately from assertion failures. |
| [`bash ci/ci.sh`](../ci/ci.sh) | Its [exit-status contract](../ci/test_ci_exit_status.sh), Go build, vet, and short tests; Web dependency installation, type check, and build; audit build and scan. | This local script is not invoked by the repository's existing GitHub workflow. Its contract test verifies failure propagation with simulated commands; it does not run the real build. The script does not run D/S/X cases or Web lint. |
| [DeepSeek API compatibility workflow](../.github/workflows/deepseek-compatibility.yml) | A scheduled or manually dispatched live Go contract test using the `live_llm` build tag. | It needs `DEEPSEEK_API_KEY` and probes the official DeepSeek API; it does not run the local `ci/ci.sh` or the D/S/X cases and is not a general PR gate. |
| `cd web && npm run lint` | Web static lint. | This is available in [web/package.json](../web/package.json) but is not invoked by `ci/ci.sh`. A build or lint result does not test UI behavior. |
| [`npm --prefix tests run typecheck`](package.json) and [`npm --prefix tests run test:unit`](package.json) | TypeScript case code and offline utility, contract, and provenance checks. | These checks require `npm --prefix tests ci`; they do not run a real product flow or establish a semantic verdict. |
| [`npm --prefix tests run test:d`](cases/D/README.md) | All D case runners in name order, including the live switch case. | Each runner checks its declared prerequisites. A missing runner or nonzero case result fails the aggregate command. |
| Each S case's commands in its README | That case's definition check, live capture, and final result validation. | A definition check or capture is not a semantic `PASS`; the live run needs the declared provider environment and completed judgment. |

The [root build scripts](../package.json) produce Web, server, Electron, and platform artifacts; they do not establish Electron startup, upgrade behavior, or user flows. Cross-component cases have separate commands and evidence rules in the [case index](cases/README.md).

## Existing Go Regression Tests

These tests stay beside the code they verify. The links identify concrete assertions to inspect before adding a similar test; they do not claim that the full package suite passed on the current revision.

| Behavior | Existing tests | Boundary to check for a change |
| --- | --- | --- |
| Runtime interruption and recovery | [Event buffer shutdown](../server/internal/service/runtime/event_buffer_shutdown_test.go), focused with `go test ./internal/service/runtime -run '^TestInterruptedEventBufferPreservesUndecidedDelivery$' -count=1`; other runtime package tests. The focused case uses an isolated SQLite database, buffers the same event twice, checks one preserved row and its payload, then checks that an accepted decision prevents an extra row. | Package tests do not prove an owned-process restart or every cancellation interleaving; this case stops at the package and persisted-buffer boundary. |
| Queued alarm temporal context | [Event formatting and stored-format test](../server/internal/service/eventqueue/event_test.go), including `TestQueuedAlarmRetainsTriggerTimeAndUsesCurrentHandlingTime`. | Checks original instants and Event identity survive buffering while handling time is current; Agent comprehension is judged by overdue-reminder semantic evidence, without a separate live case for every delay cause. |
| SQLite migration and KB writes | [Released-version upgrade](../server/internal/migration/migration_release_upgrade_test.go), [KB creation rollback](../server/internal/service/kb/kb_service_create_test.go), and nearby migration tests. | Check the release baseline and the affected write or rollback path before claiming migration coverage. |
| KB authorization and provenance | [Relation invalidation](../server/internal/service/kb/relation_lifecycle_test.go) and [nested document route scope](../server/internal/api/handler/kb_document_scope_test.go). | These deterministic checks do not establish what a live model says about retrieved evidence. |

## Cross-Component Cases

| Track | Existing case | Tested boundary and result requirement |
| --- | --- | --- |
| D | [background-upload-restart](cases/D/background-upload-restart/README.md) | Uses two owned server processes and isolated file storage to check uploaded bytes, invalid-extension rejection, persistence across restart, and deletion. It does not establish browser rendering. |
| D | [embedding-config-switch](cases/D/embedding-config-switch/README.md) | Uses two live embedding configurations. Checks publication with a missing event source and a warning, KB writes during rebuild, configuration-scoped HNSW graphs, cleanup, a query plan, and a new write after restart. [Go handoff and recovery checks](../server/internal/service/embedding/) cover transient Flat retrieval and interruption. |
| D | [user-profile-restart](cases/D/user-profile-restart/README.md) | Uses the real API and two owned server processes with isolated SQLite data to assert profile persistence and immutable name. Its runner must pass on the revision being evaluated; it does not cover Electron startup or released-version migration. |
| S | [rag-source-order](cases/S/rag-source-order/README.md) | Tests whether a real model answers the third-disciple question from an ordered original record. A final result requires provider execution, evidence capture, semantic judgment, and validation; an independent judge is preferred. |
| S | [rag-insufficient-evidence](cases/S/rag-insufficient-evidence/README.md) | Tests whether a real model acknowledges that the original record does not identify a third disciple. A final result requires provider execution, evidence capture, semantic judgment, and validation; an independent judge is preferred. |
| S | [schedule-reminder-from-chat](cases/S/schedule-reminder-from-chat/README.md) | Checks a chat request's path to a pending reminder, including its time, content, and decision-to-effect link. Semantic criteria still require judgment after mechanical capture. |
| S | [on-time-alarm-from-chat](cases/S/on-time-alarm-from-chat/README.md) | Materializes now + three minutes as an explicit absolute time in the chat request, then runs continuously to that deadline; checks timer firing, causal identity and the Agent’s current-reminder decision. |
| S | [overdue-alarm-after-restart](cases/S/overdue-alarm-after-restart/README.md) | Scripted chat creation, owned process stop, transactional whole-history time shift and same-binary restart; deterministic provenance and temporal checks precede semantic judgment of the overdue reminder. |
| S | [relay-message-to-person](cases/S/relay-message-to-person/README.md) | Checks a chat request's path to the named recipient and delivery of the requested message details. Semantic criteria still require judgment after mechanical capture. |

The first [X case, person-state-ablation](cases/X/person-state-ablation/README.md), exports baseline 690628d… and generates a temporary nil-PersonState arm through a checked case-owned script. Its initial protocol declares seven short-dialogue conditions and three paired repetitions; its separate closing follow-up declares thirty pairs for each of two conditions. Both retain provider caps and evidence-backed analysis. Local execution reports establish actual outcomes; this inventory does not claim success. The [experiment standard](../spec/development/testing/experiments.md) defines minimum evidence requirements informed by this case; its specific methods do not become requirements for all X cases, and X is not a routine quality or acceptance gate.

## Known Verification Boundaries

- No Web `*.test.*` or `*.spec.*` files were found in `web/`. Type checking, lint, and build remain static checks; add a UI test when a concrete recurring behavior needs one.
- The current S cases cover a RAG question pair and chat-driven creation, cancellation, overdue recovery and relay paths. They do not establish breadth across experience use or every Agent decision; add a case when one of those becomes an acceptance risk.
- Cross-component cases are outside `ci/ci.sh`; select and run them according to the changed behavior and the [test engineering standard](../spec/development/testing/README.md). Preserve the actual run evidence and status.
