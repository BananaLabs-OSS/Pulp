# Pulp Intent Event and Direct Drive Orchestrators

Status: design proposal, 24 October 2026.

Pulp should offer three reusable interaction orchestrators: Intent, Event and
Direct Drive. Applications could compose them together, in the same modular
spirit as the Lua application orchestrator. Their contracts would describe who
controls work, what a message means, and which guarantees its owner provides.

The three models are intended to cover most communication between engines and
systems. Completeness remains a design hypothesis to test against concrete
workloads, including services, games, continuous processing and recovery.

## Three interaction models

| Model | Meaning | Owner responsibility | Example |
| --- | --- | --- | --- |
| Intent | Achieve this outcome within these constraints. | Select an allowed way to fulfill the request and report its lifecycle. | Ensure this session has a running server. |
| Event | This fact occurred. | Publish a defined fact with explicit delivery semantics. | The server became ready. |
| Direct Drive | Perform this operation with these inputs. | Execute the selected operation under its declared execution contract. | Read status, advance a simulation tick, or process an audio buffer. |

An intent delegates choices about fulfillment. A direct operation identifies
the particular work to perform. An event communicates an occurrence to
interested consumers. A request such as “please start a server” should retain
an accountable request owner even when events carry its progress.

Queues, RPC, streams and shared buffers are possible delivery mechanisms for
these models. A stream might carry events or provide data to a driven pipeline.
Its ordering and buffer ownership still need explicit contracts.

## Relationship to Lua composition

The existing Lua orchestrator supplies application workflow over engine calls.
Its [documented API](../../lua/README.md) includes handlers, sibling calls, state,
and commands and events returned to the caller. Returned commands and events
are applied after dispatch; those operations alone do not establish a durable
intent service or an event delivery service.

The proposed orchestrators would be focused engines with versioned,
language-independent contracts. Lua could compose them, while other cells and
authorized adapters could use those same contracts. Each application could
select one, two or all three models.

Lua would continue to own application policy: which intents are allowed, how
facts affect product decisions, and which execution pipelines to establish.
Reusable orchestrators would own mechanisms such as tracking requests,
delivering subscriptions and scheduling declared execution graphs.

## Intent orchestrator

An intent contract should identify the requested outcome, constraints, request
identity, responsible owner and any deadline. Its lifecycle should distinguish
acceptance, active work and terminal results. Acceptance means an owner has
taken responsibility; fulfillment requires evidence from the authoritative
system.

Owners would provide handlers or strategies for supported intent types. The
orchestrator could coordinate dependencies, durable progress and recovery
without embedding product-specific provisioning or business rules.

The contract must specify duplicate handling, retries, cancellation and
supersession. Cancellation may stop future work while leaving completed effects
in place; compensation requires an explicit application policy. Some intents
describe a finite outcome, while others maintain a desired condition until
withdrawn. These lifecycles should be declared separately.

## Event orchestrator

An event contract should identify its type, schema version, producer, event
identity and correlation with related work. Ordering guarantees should name
their scope, such as one entity or one stream.

Subscription contracts would declare buffering, backpressure, delivery,
acknowledgment and replay behavior. An application could choose transient
delivery for replaceable observations or durable delivery for facts needed
during recovery. Consumers need defined duplicate handling when replay or
redelivery is possible.

Authoritative state changes and their publication must have a defined failure
boundary. A durable outbox is one possible implementation. Transport delivery
does not by itself make a consumer effect transactional or exactly once.

## Direct Drive orchestrator

Direct Drive would establish explicit bindings, execution order and scheduling
between engines. It should support immediate queries and operations, along
with continuous workloads such as ticks, rendering and audio processing.

Its contracts would define inputs, results, execution context, deadlines,
reentrancy, cancellation and data ownership. Pipelines also need declared
behavior when a stage stalls, rejects input or exceeds its budget.

The orchestrator could establish and supervise an execution graph while the
actual calls follow an efficient engine-to-engine path. Frame and buffer
processing should have bounded allocation and copying requirements.

Pulp's existing isolation remains the boundary: sibling Wasm cells have
separate linear memories. Shared memory, zero-copy paths and placement-specific
optimizations would require explicit supported mechanisms and equivalent
capability enforcement. Direct Drive should preserve deterministic cycle and
reentrancy rules, including the Lua dispatch boundary for deferred effects.

## Shared runtime foundations

All three orchestrators should use the same identities, provider resolution,
capability checks, lifecycle control and observability. Routing through an
orchestrator must preserve the initiating authority; it must not turn the
orchestrator into an unrestricted deputy.

Privileged filesystem, network and process effects would remain behind host
capabilities. Storage and transport adapters would supply persistence and
delivery mechanisms. Product policy would remain in the owning application.
Cross-model correlation should allow one intent, its driven operations and
their events to be followed as one flow without conflating their guarantees.

## Example application flow

```mermaid
sequenceDiagram
    participant App as Application policy
    participant Intent as Intent orchestrator
    participant Drive as Direct Drive orchestrator
    participant Owner as Server owner
    participant Events as Event orchestrator
    App->>Intent: Ensure session server is running
    Intent->>Drive: Execute allowed allocation and provisioning plan
    Drive->>Owner: Invoke declared operations
    Owner->>Events: Publish authoritative server ready fact
    Events->>Intent: Deliver correlated fact
    Intent->>App: Report fulfilled outcome
```

The server owner performs authoritative mutations. The intent owner evaluates
whether the requested outcome is satisfied. Other subscribers can react to the
same ready event without becoming responsible for fulfilling the intent.

## Implementation and validation direction

Start with small independent contracts and reference engines that can coexist
with current Lua composition. Proposed names such as `intent-orchestrator`,
`event-orchestrator` and `direct-drive-orchestrator` are working names; provider
identifiers and wire schemas need separate definition.

Validate the design with three representative workloads:

1. A service intent that survives restart, duplicate requests and ambiguous
   operation results without repeating unauthorized effects.
2. An event flow exercised under redelivery, replay, slow consumers and producer
   failure around authoritative commit.
3. A driven simulation or media pipeline with measured scheduling, latency,
   memory use, teardown and reentrancy behavior.

Then compose the three in one application and test that correlation, authority
and recovery hold across their boundaries. Final decisions include persistence
requirements, supported delivery guarantees, intent cancellation semantics,
execution graph cycles and placement-specific performance contracts.
