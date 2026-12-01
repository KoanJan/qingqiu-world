# Agent Runtime: Event Loop & Work Lifecycle — Engineering Implementation

This document describes how the agent runtime processes incoming events, transitions between Comprehend→Situation→Decide→Execute phases, and manages the lifecycle of Work (Task) and lightweight Chat actions. It also covers the energy budget system, the event-buffer recovery mechanism, and the agent info cache.

## Architecture Overview

```mermaid
graph TB
    subgraph "External Producers"
        Handler["HTTP Handler<br/>user messages, events"]
        TaskTools["Task Tools<br/>(task-internal tools)"]
        Scheduler["Scheduler<br/>timed alarms"]
    end

    subgraph "Event Transport"
        EQ["eventqueue<br/>durable recipient rows + bounded batch cache<br/>capacity-one readiness signal"]
    end

    subgraph "Agent Runtime (one goroutine per agent)"
        Loop["Event Loop<br/>select over queue.Ready + heartbeatTimer"]
        Wakeup["Energy admission<br/>pause normal queue delivery when depleted"]
        Handle["queue.Next → handleEvent<br/>one event at a time"]
        Energy["Phase 0: Energy<br/>RecoverEnergy → hard-block?"]
        Comprehend["Comprehend Phase<br/>parallel: preprocessing + person_state + KB retrieval"]
        Situation["Build Situation<br/>External: Event + Comprehension<br/>Internal: heartbeat description"]
        Decide["Decide Phase<br/>LLM-driven decision → Chat/CreateTask/RouteTask/CancelTask/CreateAlarm"]
        Execute["Execute Phase<br/>Chat: lightweight goroutine<br/>CreateTask: start TaskWork"]
        ActiveWorks["activeWorks<br/>running TaskWorks"]
    end

    subgraph "Work Execution"
        Chat["Chat (lightweight)<br/>goroutine → chat.ExecuteChat → commitMessage"]
        TaskWork["TaskWork<br/>ReAct loop → TaskLoop"]
        CommitCh["messageCommitCh<br/>serialized message writes"]
    end

    subgraph "Agent Info Cache"
        AgentCache["agent package<br/>sync.Map: personID → Agent<br/>(Person + AgentConfig + LLMConfig)"]
    end

    subgraph "Energy & Buffer"
        AgentState["agent_states<br/>energy / last_recovered_date / sleep_since"]
        EventBuffer["agent_event_buffers<br/>all intended Agent deliveries"]
    end

    subgraph "Heartbeat"
        HB["Exponential Backoff<br/>30min → 60min → 120min → 240min → 6h"]
        MemCheck["Memory density check"]
        RefCheck["Reflection check"]
        LearnCheck["Learning check"]
    end

    Handler --> EQ
    TaskTools --> EQ
    Scheduler --> EQ
    EQ --> Loop
    Loop --> Wakeup
    Wakeup --> Handle
    Loop --> Handle
    Handle --> Energy
    Energy -->|sufficient| Comprehend
    Energy -->|insufficient| EventBuffer
    EventBuffer --> AgentState
    Comprehend --> Situation
    Situation --> Decide
    Decide --> Execute
    Execute --> Chat
    Execute --> TaskWork
    Chat --> CommitCh
    Loop -.heartbeat ticks.-> HB
    HB --> MemCheck
    HB --> RefCheck
    HB --> LearnCheck
    AgentCache -.cache lookup.-> Comprehend
    AgentCache -.cache lookup.-> Decide
    AgentCache -.cache lookup.-> Chat
```

The runtime is a global singleton (`globalRuntimeManager` in manager.go). Each agent gets one `agentRuntime` with a dedicated goroutine running an event loop. The event loop processes decision opportunities serially; accepted Chat and Focus actions can continue asynchronously while later events are considered.

## Agent Info Cache (`service/agent`)

The `agent` package caches Person, AgentConfig, and LLMConfig together to eliminate repeated DB queries on the hot path:

```go
type Agent struct {
    Person model.Person
    Config model.AgentConfig
    LLM    model.LLMConfig
}
```

- `agent.GetAgent(personID)` — loads from `sync.Map` cache; falls back to DB on miss.
- `agent.Refresh(personID)` — invalidates cache entry via async channel. Called from API handlers on CreateAgent / UpdateAgent / DeleteAgent / UpdateLLMConfig.

Usage principle: **fetch at point of use, don't hold or pass the pointer**. Each function that needs agent data calls `agent.GetAgent` itself. Passing `*Agent` between functions risks stale data if `Refresh` fires mid-flight (e.g., during an LLM call).

## Event Loop

The event loop runs in a dedicated goroutine per Agent. Runtime determines whether its energy permits normal delivery; queue internals own SQL, batches, positions, and removal. Alarm registration remains available even while normal delivery is paused.

```mermaid
flowchart TD
    Start["Run: start message-commit and cognition workers"] --> Select{"select"}
    Select -->|queue.Ready| Energy["Recover energy and set queue pause state"]
    Energy --> Next["queue.Next(ctx)"]
    Next -->|event| Handle["Reset idle backoff; handleEvent(ctx, event)"]
    Next -->|empty| Select
    Next -->|error| Error["Log error; await later notification or periodic check"]
    Error --> Select
    Handle --> Select
    Select -->|heartbeat| Heartbeat["Existing heartbeat maintenance and Decide"]
    Heartbeat --> Select
    Select -->|cancellation| Stop["Stop workers and await active work"]
```

`Ready` is a coalesced signal, not an event channel. `Next` does not wait for future events: it returns `(event, nil)`, `(nil, nil)` when empty, or `(nil, err)` on failure, cancellation, or subscription stop. Database access may wait for a connection or I/O under the caller's context. Runtime returns to `select` after each event, retaining heartbeat and cancellation opportunities.

### `handleEvent` — unified event entry

`handleEvent(ctx, event) bool` retains the existing Comprehend, Observation, Decide, and action behavior. Control-only `AlarmCreated` arms its alarm record and returns without an Observation or Decision. The queue has already removed a normal event's buffer row before returning it; this method's boolean result is not a queue acknowledgement.

### Event handling flow

1. **Phase 0 — Energy**: Runtime uses `energy.RecoverEnergy(personID)` before `Next` and pauses ordinary retrieval when energy is insufficient or its lookup fails. Pending rows remain in storage. `handleEvent` rechecks energy at the business boundary; insufficient energy or a lookup failure restores the removed delivery through `queue.Restore`. The queue reinstates its original buffer ID and context, then clears its batch and read position so a fresh bounded read preserves delivery order. Only known energy depletion records `sleep_since`; a lookup failure does not imply sleep. No independent replay loop is used.

2. **Observation creation**: After Comprehend, the runtime records the triggering durable Event and the exact Message Events it read. A message already consumed by an earlier batch already has its Observation; a buffered or unread message is not observed. An outgoing Message receives the sender's Observation when its Message and Event are committed.

3. **Batched message skip**: For `NewPrivateChatMessage`, if `last_read_message_id >= payload.MessageID`, the message was consumed by an earlier batch — return early.

4. **Comprehend**: Routes by Event type and returns a `Comprehension`. Chat comprehension can run preprocessing and person-state inference concurrently. See [context-engineering-pipeline.md](./context-engineering-pipeline.md).

5. **Build Situation**: The runtime assembles a `Situation` with `Source`, general `Subject` and `Environment`, and event-specific `Matter.Event` and `Matter.Comprehension`. It is the unified input to Decide.

6. **Decide**: `Decide(ctx, situation, personID, activeWorks)` produces a `DecisionResult`. LLM-driven paths may inspect authorized history in a bounded, read-only DecideLoop before calling the `decide` tool. Fixed-rule paths retain their direct behavior.

7. **Persist cause and read boundary**: An accepted Decision and its Actions are persisted with the triggering Event relationship; for a chat batch, `last_read_message_id` advances to `ReadMessageRange[1]` in the same transaction. A rejected or failed decision does not advance that boundary.

8. **Energy deduction**: If `len(Actions) > 0`, deduct energy. Cost depends on `Situation.Source` (External=1, Internal=5).

9. **Execute**: Each action is dispatched:
   - `Chat`: launches `go executeChat(ctx, situation, chatPlan)` — lightweight goroutine, no Work created
   - `CreateTask`: `newWork(situation, workPlan)` creates a TaskWork, adds to `activeWorks`
   - `RouteTask` / `CancelTask`: sends directive via `guidanceCh` to an existing active TaskWork
   - `CreateAlarm`: persists `Alarm` and registers alarm goroutine

### Event type routing

| Event Type | Source | Handling |
|---|---|---|
| `NewPrivateChatMessage` | Another person sends a message | Energy check → Batch-skip check → Comprehend → record exact Observations → Situation → Decide → persist Decision, Actions, and read boundary → DeductEnergy → Execute |
| `WorkCompleted` | Work finishes (Focus loop) | Energy check → Remove from activeWorks → Comprehend the result report → Situation → LLM Decide with recent experience and Work control attempts → DeductEnergy → Execute. Explicitly cancelled Work takes a fixed-rule empty Decision. |
| `Alarm` | Alarm fires | External Comprehend and LLM Decide with the original Event, current state and active Works. |
| `AlarmCancelled` | A cancellation attempt ends | External Comprehend and LLM Decide with its observed outcome and originating Action. |
| `AlarmCreated` | Pending alarm record | AlarmRegistry registers goroutine → return; independent of normal delivery energy admission |
| `GroupChatJoined` / `GroupChatLeft` | Session membership changes | Fixed-rule empty Decision |
| `SystemNotification` | World notification | Comprehend → Situation → LLM Decide |

Alarms only remind the Agent; they do not execute or send a prepared message. An accepted external Decision with Actions costs one energy point for the whole batch. Intentional silence costs none. `AlarmCreated` is control-only and does not deduct energy.

## Energy System

The energy system gives each agent a finite daily response budget.

### State

Persisted in the `agent_states` table, keyed by `person_id`:

| Field | Type | Description |
|---|---|---|
| `person_id` | int64 | FK to `persons` table, unique index |
| `energy` | int | Current energy, range `[0, 200]`, default 100 |
| `last_recovered_date` | text | `"YYYY-MM-DD"` in the global fixed timezone |
| `sleep_since` | text | RFC3339 timestamp marking sleep onset; empty when awake |

### Constants

| Constant | Value | Meaning |
|---|---|---|
| `MaxEnergy` | 200 | Energy cap at any moment |
| `DailyRecovery` | 100 | Energy granted per day |
| `CostPassive` | 1 | Cost per external-event-triggered Decide |
| `CostActive` | 5 | Cost per heartbeat-triggered Decide |

### Global fixed timezone

Energy recovery is date-based. `world.InitTime()` reads the persisted timezone from `<DATA_ROOT>/tz.txt` before runtime startup; `world.Now()`, `world.Today()`, and `world.Timezone()` provide the shared world clock.

### Recovery (`RecoverEnergy`)

Called at the start of every `handleEvent` and once during `createAgentRuntime` startup. Lazily applies daily recovery: if `last_recovered_date != today`, add `days * 100` energy, capped at `MaxEnergy`, and update `last_recovered_date`.

### Deduction (`DeductEnergy`)

Called after Decide, only when `len(Actions) > 0`. Deducts `cost` from energy, never lets it go negative.

### Prompt injection

- **Static rules** (in `decidePromptTemplate`): daily budget, carry-over, 200 cap, cost per response.
- **Dynamic suffix** (`buildEnergyDynamicSuffix`): current time, remaining energy, cost hint. Adds warnings at low thresholds (≤15 / ≤5).

### Situation source → cost mapping

| Source | Cost | When |
|---|---|---|
| `SituationSourceExternal` | 1 | Decide triggered by an eventqueue event |
| `SituationSourceInternal` | 5 | Decide triggered by a heartbeat |

## Durable Event Queue & Startup Reads

`agent_event_buffers` records all intended Agent deliveries when their Event is produced, including deliveries whose Runtime is absent or energy-depleted. The producer commits its Event and recipient rows in one transaction, then calls `eventqueue.Notify` with Person IDs. `(person_id, event_id)` is unique while a delivery remains pending; enqueue creates no Observation.

### Buffer storage

| Field | Type | Description |
|---|---|---|
| `id` | int64 | Monotonic delivery ID used for deterministic queue order |
| `person_id` | int64 | Intended Agent identity |
| `event_type` | int | Runtime event type |
| `session_id` | int64 | Associated Session, or zero for person-level events |
| `event_id` | int64 | Associated durable Event |
| `payload_json` | text | Typed payload and optional originating Action context |

### Bounded retrieval and removal

Each subscription has one current batch of at most 64 records, one consumption index, an in-memory delivery position, and a capacity-one readiness signal. There is one serial `Next` consumer. Producers and periodic checks only signal; they do not mutate the cache. When the current batch is exhausted, `Next` queries later delivery IDs in ascending order. It returns the available rows without waiting to fill the batch.

Batch loading leaves all rows in the database. For each normal event, `Next` decodes the current cached row, deletes only that buffer row, then clears the slot, advances the position, signals another consumption opportunity, and returns the event. Query, decoding, or deletion failure returns an error without advancing the position; a failed current entry is retained for retry. Batching reduces payload queries, but each successful retrieval still performs a database delete. No connection or transaction remains held during business processing.

This is removal on retrieval, without status fields or ACK. A process interruption after deletion commits, including before `Next` returns or before Runtime finishes handling it, does not automatically restore the record. Queue removal proves neither Observation nor Decision nor Action completion. Event and business history are preserved. Runtime's explicit energy and graceful-shutdown retention uses `queue.Restore` to reinstate the latest delivery at its original ID and invalidate the current cache only after persistence succeeds. The queue retains that latest removed row solely for explicit retention; it does not infer processing progress from Decisions or Observations.

### Wake-ups, controls, and restart

Subscription startup signals readiness immediately. Every successful retrieval signals again so cached events and later batches remain accessible. Producers use nonblocking, coalesced notifications after commit. Queue-side checks every 30 seconds compensate for missed notifications and provide later retry opportunities without an immediate error loop. `nil, nil` is a valid result for stale signals or an empty queue.

Startup and resubscription use a fresh cache and position to read the remaining database rows. Teardown cancels the subscription's periodic worker without closing a readiness channel that producers might still reference. No Runtime-owned replay list or persistent position is needed.

Pending `alarms` are the durable source for control-only alarm registration. Startup, `NotifyAlarmCreated`, and periodic checks request registration reads inside the queue. Its alarm cursor tracks progress within one scan round and resets when no later pending record remains. A subsequent notification or periodic check scans pending records again, allowing failed Runtime registration to retry within the same subscription. Ending a round does not immediately signal another round. Runtime's existing registry prevents duplicate timer creation; its alarm module still owns arming, firing, and cancellation.

Development revision 3 merges equivalent historical buffer duplicates while retaining Session and Action context, then adds recipient/Event uniqueness and the Person/delivery-ID index. Conflicting duplicate payloads stop conversion rather than discard history. It does not synthesize deliveries for unrelated historical Events.

## Comprehend Phase

For chat Events, Comprehend runs preprocessing and person-state inference concurrently after fixing the unread message boundary. For full details, see [context-engineering-pipeline.md](./context-engineering-pipeline.md).

```mermaid
flowchart LR
    subgraph "Fixed Boundary"
        Range["ReadMessageRange<br/>=[prev_last_read, max_message_id]<br/>loaded from DB at entry"]
    end
    subgraph "Parallel Tasks"
        A["Preprocessing<br/>→ history keywords + KB hint"]
        B["Person State Inference<br/>emotion, purpose, situation"]
    end
    Range --> A
    Range --> B
    A -->|wg.Wait| Join["Both complete → proceed"]
    B --> Join
```

For `NewPrivateChatMessage`, Comprehend loads unread messages in the fixed `ReadMessageRange`, returns their exact IDs, and provides a bounded observed same-session window. Non-message Events use their event-specific comprehension path without the chat-specific inference pipeline.

## Situation — Unified Decide Input

Between Comprehend and Decide, the runtime builds a `Situation` DTO that is the sole cognitive input to Decide:

```go
type Situation struct {
    Source  SituationSource  // External (event) or Internal (heartbeat)
    Subject SituationSubject // Energy, ongoing work/actions, and bounded recent experience
    Environment SituationEnvironment // General sessions, people, and resources
    Matter  SituationMatter  // Event + Comprehension (external) or Description (internal)
}
```

**External path**: `event + direct Comprehension + general Subject and Environment → Situation → Decide`

**Internal (heartbeat) path**: `heartbeat self-observation → buildHeartbeatSituation → Decide`

The heartbeat does NOT go through Comprehend and does NOT create a fake event. It observes runtime facts (active works, pending alarms, recent conversations) and writes a natural-language description into `Matter.Description`. `Matter.Event` and `Matter.Comprehension` remain nil. Heartbeat and external-event Situations construct the same general `Subject` and `Environment`; the recent experience in `Subject` is not limited to the triggering Session.

## Decide Phase

```mermaid
flowchart TD
    Input["Situation"] --> Source{"Situation.Source?"}
    Source -->|Internal| HB["decideHeartbeat<br/>bounded LLM DecideLoop"]
    Source -->|External| EventType{Event.Type?}
    EventType -->|NewPrivateChatMessage| LLM["decideWithLLM<br/>LLM call → Chat / CreateTask / RouteTask / CancelTask"]
    EventType -->|ordinary WorkCompleted| WorkResult["decideWithLLM<br/>Focus report + Work control attempts"]
    EventType -->|explicitly cancelled WorkCompleted| Cancelled["fixed-rule empty Decision"]
    EventType -->|Alarm / AlarmCancelled| AlarmDecide["external LLM Decide"]
    EventType -->|SystemNotification and other LLM events| OtherLLM["decideWithLLM"]
    EventType -->|membership or control event| NoOp["fixed-rule empty Decision"]
```

### Action types

| Action | Semantics | Implementation |
|---|---|---|
| `Chat` | Send a chat message. Does NOT create a Work. | `go executeChat()` → `chat.ExecuteChat` → `commitMessage`. ChatPlan carries guidance + session target. |
| `CreateTask` | Start a new multi-step TaskWork with ReAct loop. | `newWork()` creates Work, starts goroutine via `go w.Run(ctx)`. |
| `RouteTask` | Route to an existing active TaskWork. | Directive sent via `guidanceCh`. Only routes to TaskWork. |
| `CancelTask` | Request an active TaskWork to stop. | Appealable — not forceful. Directive via `guidanceCh`. |
| `CreateAlarm` | Set a future alarm. | Persists `Alarm`, registers alarm goroutine. |

### ChatPlan — delivery target encoding

Chat actions carry a `ChatPlan` that encodes the delivery target:

```go
type ChatPlan struct {
    Guidance          string // First-person intention plus the known facts needed to express it
    SessionID         int64  // >0: existing session; -1: new 1v1 session; 0: illegal
    RecipientPersonID int64  // Required when SessionID == -1
}
```

- `SessionID > 0` — send to the specified existing session.
- `SessionID == -1` — create a new 1v1 session with `RecipientPersonID`.
- `SessionID == 0` — always illegal (Go zero value, indistinguishable from missing field in LLM JSON).

`UseNewSession()` helper: `return plan.SessionID < 0`.

### Decision validation (`filterValidActions`)

- Actions referencing non-existent or completed works are dropped.
- Route/Cancel without a matching active TaskWork are dropped.
- Route/Cancel targeting a non-TaskWork are dropped.
- Chat actions with `session_id == 0` are dropped (illegal).
- Chat actions with `session_id == -1` must have valid `recipient_person_id`.
- If all actions are filtered out, the agent takes no action.

### Sessions context injection

The general `Situation.Environment` provides a bounded roster of accessible sessions, contactable people, and resources. It does not preload every conversation or EntityProfile. `Situation.Subject` also carries a bounded chronological view of this agent's earlier observed Events, subsequent Decisions, and recorded Action effects across Sessions. It excludes the current Event and does not treat an Action's intention as a completed effect. The triggering chat's direct Comprehension can include a small observed same-session window; the DecideLoop can inspect other authorized history and a known entity's current profile on demand. This lets the LLM choose a session target without treating unobserved messages as memories.

An ordinary `WorkCompleted` event includes a bounded excerpt of the Focus output or says that no result was reported. Its Decide input also queries recent Route/Cancel attempts by that Work's ID, including attempts with no accepted control effect. The triggering message remains subject to Observation and source-access checks. The Focus report is evidence of what the executor reported, not independent proof that the requested goal was achieved.

### `trigger` field — causal semantic description

`buildTriggerContext` renders the earlier Action's recorded background and reason when an Event carries `TriggerAction`; Decide receives this as a causal clue. Message history and other source records still follow their own Observation and access checks.

## Work Lifecycle

### TaskWork

The only Work type. A ReAct loop that runs tools to accomplish a goal:

```mermaid
flowchart TD
    Create["newWork<br/>stores Work record"] --> Setup["Setup executor<br/>ContextManager + tools + TaskLoop"]
    Setup --> Loop["TaskLoop runs<br/>ReAct iterations<br/>(see task-loop-context-management.md)"]
    Loop --> Complete{"Completion?"}
    Complete -->|success or failure| Deferred["Deferred cleanup"]
    Complete -->|cancelled| HandleCancel["Handle cancellation<br/>(appealable)"]
    Deferred --> Done["WorkCompleted Event + recipient row<br/>→ queue notification"]
    HandleCancel --> Done
```

- Uses TaskLoop for ReAct execution (see [task-loop-context-management.md](./task-loop-context-management.md))
- Supports Guidance (directive injection from Decide) and Cancel (appealable)
- `runTask` fetches agent info via `agent.GetAgent` at the point of use, then passes `LLMConfig` and `PersonID` to `task.RunTask`

### Chat — lightweight action

Chat is NOT a Work. It is a lightweight goroutine that calls `chat.ExecuteChat` and commits the result directly:

It is nevertheless a persistent Action: its Decision records why it was chosen, and its Action can be shown as ongoing until the asynchronous execution ends. Active Works and active Actions answer different questions; neither replaces the other.

```mermaid
flowchart LR
    ChatAction["Chat action<br/>from Decide"] --> Goroutine["go executeChat<br/>resolve target session"]
    Goroutine --> Execute["chat.ExecuteChat<br/>(no draft, no Work record)"]
    Execute --> Commit["commitMessage<br/>→ messages table + SSE push"]
```

- No Work record, no draft, no `WorkCompleted` event.
- `executeChat` fetches agent info via `agent.GetAgent` right before calling `chat.ExecuteChat`.
- Message commits are serialized through `messageCommitCh`.

### Active works management

- `activeWorks` holds only TaskWorks (Chat actions don't create works).
- `hasActiveWorkInSession(sessionID)` checks whether any active work targets the given session.
- Works are removed from `activeWorks` when their `WorkCompleted` event is processed.

## Heartbeat System

The heartbeat uses exponential backoff starting from `heartbeatBase` (30min). Each subsequent idle heartbeat doubles the interval, capped at `heartbeatMax` (6h):

```
tick 1 → 30min, tick 2 → 60min, tick 3 → 120min, tick 4 → 240min, tick 5+ → 360min
```

Any external event resets `idleTicks` to 0, restarting from 30min.

### Heartbeat → Decide flow

Heartbeats do NOT go through Comprehend or the event queue. The flow is:

```mermaid
flowchart LR
    Timer["heartbeatTimer fires"] --> Observe["buildHeartbeatDescription<br/>active works, pending alarms, recent sessions"]
    Observe --> Situation["buildHeartbeatSituation<br/>Source=Internal, Matter.Description"]
    Situation --> Decide["Decide(ctx, situation, personID, activeWorks)<br/>→ decideHeartbeat → LLM"]
    Decide --> Execute["executeActions<br/>validated heartbeat actions"]
```

Heartbeat Decide may choose Chat, CreateAlarm, UpdateBio, EnterPrivateSpace, SendJinshu, InspectOwnedSpace, or WaitForExecutionSlot. It cannot start, route, or cancel a Focus Work directly.

### Heartbeat checks

| Check | Frequency | What it does |
|---|---|---|
| `checkMemoryDensity` | Every 6 ticks | Triggers EntityProfile generation when observation density crosses threshold |
| `checkReflection` | Every tick | Scans notes.jsonl for new insights |
| `checkLearning` | Every tick (with in-progress guard) | Discovers public experiences worth adopting |

## Alarm System

Alarms implement the `CreateAlarm` action — the agent asks to be woken at a specific time:

```mermaid
flowchart TD
    Decide["Decide produces CreateAlarm<br/>with AlarmPlan"] --> Persist["Persist to alarms<br/>status=pending"]
    Persist --> FireEvent["NotifyAlarmCreated(personID)<br/>queue reads pending registration"]
    FireEvent --> Runtime["Runtime creates alarm goroutine"]
    Runtime --> Wait["Goroutine sleeps until trigger_at"]
    Wait --> Recheck["Re-check DB status"]
    Recheck -->|still pending| MarkTriggered["Commit status=triggered<br/>+ Alarm Event + recipient row"]
    Recheck -->|already triggered/expired| Skip["Skip (idempotent)"]
    MarkTriggered --> PushEvent["Notify recipient<br/>Runtime retrieves Alarm event"]
```

- Each alarm is a goroutine tracked in `alarmRegistry`.
- On runtime restart, `recoverAlarms` restores all pending alarms.
- `AlarmCreated` events are handled before the energy check — they register the alarm goroutine and return immediately.

## Startup & Recovery

1. **`world.InitTime()`**: load the world timezone from `<DATA_ROOT>/tz.txt`.
2. **Reset participant sessions**: all AI `participant_sessions` with `status=working` reset to `idle`.
3. **Recover active works**: `recoverActiveWorks` marks running works as `Abandoned`, resets participant status.
4. **Start agent runtimes**: one `agentRuntime` per `agent_config`. Each runtime calls `energy.RecoverEnergy(personID)` at construction.
5. **Recover scheduled events**: `recoverAlarms` restores pending alarms.
6. **Read pending deliveries**: subscription startup signals `Ready`; Runtime retrieves one event at a time through `Next`, using the same path as normal delivery.

### Work recovery

Abandoned works are marked `abandoned` and their participant sessions reset to `idle`. Works are not resumable after a crash — TaskWorks leave state in notes.jsonl and workspace files, so the agent can re-read context on the next task.

## Configuration

| Config | Description | Default |
|---|---|---|
| `heartbeatBase` | First heartbeat interval after an external event | 30 min |
| `heartbeatMax` | Maximum heartbeat interval (exponential backoff cap) | 6 h |
| `energy.MaxEnergy` | Energy cap at any moment | 200 |
| `energy.DailyRecovery` | Energy granted per day | 100 |
| `energy.CostPassive` | Cost per external-event-triggered Decide | 1 |
| `energy.CostActive` | Cost per heartbeat-triggered Decide | 5 |

## Shutdown

```mermaid
flowchart LR
    Signal["SIGTERM/SIGINT"] --> CancelCtx["Cancel runtime context"]
    CancelCtx --> WaitWorks["Wait 10s for works to finish"]
    WaitWorks --> CancelMemory["Cancel memory background services"]
    CancelMemory --> ShutdownSSE["Shutdown SSE connections"]
    ShutdownSSE --> ShutdownHTTP["Shutdown HTTP server (3s)"]
```

The 10-second grace period allows in-progress TaskWorks to reach a natural stopping point. Chat goroutines are lightweight and complete quickly.

### Alarm boundary and cancellation feedback

An `Alarm` contains an owner, intended trigger time, reminder text, lifecycle status, and timestamps. It has no Session association or prepared message. Its origin follows the creating `CreateAlarm` ActionEffect through the Action and Decision to the original Event. Context identifies missing origin as unknown and checks observation and current access before offering a source conversation as a reply destination.

Firing supplies the intended time, actual Event time, handling time, and delay. The reminder records an earlier intention; ordinary external Decide chooses any next action or silence. A selected Chat composes from its new Action intent. Startup converts both historical handling modes and persistent queued payloads before queue initialization, retaining IDs and historical links while discarding prepared sending instructions.

Firing and cancellation serialize their pending-state transitions in database transactions. Only status `0` may become triggered `1` or cancelled `-1`. Firing commits its Event and recipient delivery with the state change. Cancellation commits a new cancellation effect, its outcome Event, the Action's completion, and recipient delivery together; it reports already cancelled, already triggered, or failure when appropriate. Only a new successful cancellation records a state-changing effect. Every attempt's result links to its cancellation Action.

Actions in one Decision have no execution-order guarantee. Dependencies use separate decisions: submit prerequisite actions first, then decide further action after observing their outcomes. This uses the existing event loop; there is no separate sequential executor. Alarm and cancellation-result deliveries retain the existing recovery and model-failure policy: interrupted persistent deliveries retain Event identity; ended model-request failures are logged and are not reconstructed from missing Decisions.
