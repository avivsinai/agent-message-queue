# Adapter Contract v1

This document defines the **v1 adapter contract** for AMQ integrations.

## Product Boundary

AMQ's canonical transport is the **message**.

Adapters emit messages; they are not a remote workflow engine and not a drain of a foreign host (see [two-host fleets](adr-two-host-fleets.md)). They convert external lifecycle or task events into normal AMQ messages so agents can consume them with the same primitives they already use for peer-to-peer coordination:

- `amq drain`
- `amq reply`
- `amq list --label ...`
- `amq thread`

That is the core boundary: AMQ transports messages; adapters annotate those messages with provenance.

## Envelope

Adapter metadata lives under `context.orchestrator`.

```json
{
  "orchestrator": {
    "version": 1,
    "name": "my-orchestrator",
    "transport": "hook",
    "event": "task_ready_for_review",
    "workspace": {
      "id": "workspace-123",
      "path": "/abs/path/to/worktree"
    },
    "task": {
      "id": "task-42",
      "prompt": "Review PR #47",
      "column": "review",
      "state": "awaiting_review",
      "review_reason": "task_ready_for_review",
      "agent_id": "codex"
    }
  }
}
```

Required top-level adapter fields:

| Field | Type | Meaning |
|------|------|---------|
| `version` | integer | Adapter envelope version. Current value: `1`. |
| `name` | string | Origin system name, for example `my-orchestrator`. |
| `transport` | string | Adapter transport mode, for example `hook`. |
| `event` | string | External lifecycle or task event name. |

Optional top-level adapter fields:

| Field | Type | Meaning |
|------|------|---------|
| `workspace` | object | Adapter-specific workspace provenance such as `path`, `key`, or `id`. |
| `task` | object | Adapter-specific task provenance such as `id`, `state`, `prompt`, or `agent_id`. |

## Built-in Adapters

AMQ ships no orchestrator adapter. An external orchestrator sends an ordinary
message with `amq send --context @file.json --labels ...` and this envelope;
AMQ transports it without inspecting its provenance.

## Labels

Adapter messages should remain filterable with generic AMQ primitives. An adapter uses:

- `orchestrator`
- `orchestrator:<name>`
- `task-state:<state>` when task state is known
- `handoff` for review-ready transitions
- `blocking` for failed, interrupted, or otherwise blocked work

## Threading and Delivery

An adapter uses **self-delivery** (`from=<me>`, `to=<me>`) so the receiving
agent can process adapter events from its own inbox.

Threading: `task/<task or workspace id>`.

## Notification Intent

A generated message that asks its receiver to act, or that a person waits on,
carries `notify: wake`. A generated message that only informs carries
`notify: passive`, so it waits in the inbox and never starts a turn. A
generator not listed here sets no `notify` and keeps the default wake
eligibility.

| Generator | `wake` | `passive` |
|-----------|--------|-----------|
| Swarm bridge | `task_assigned`, `task_unblocked`, `task_failed`, `task_blocked` | `task_added`, `task_completed` |
| ACP cockpit prompts, steering and replies | all | none |
| Remote prompts | all | none |

## Reply and Relay Semantics

Adapter messages are still AMQ messages, but reply behavior can be asymmetric across systems:

- Self-delivered adapter messages are primarily for local agent consumption
- Swarm external-to-Claude-teammate traffic still requires relay through the team leader's AMQ inbox
- Adapters should document any relay assumptions rather than implying universal direct reply routing

## Explicit Non-Goals for v1

The v1 adapter contract does **not** define:

- a universal remote execution API
- cross-tool task ownership semantics
- a global deduplication protocol across external systems
- adapter capability handshake, schema negotiation, or source-version checks
- built-in fan-out / watcher semantics such as "also notify coordinator X"
- automatic reply routing back into every upstream orchestrator
