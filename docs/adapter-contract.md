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
    "name": "kanban",
    "transport": "bridge",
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
| `name` | string | Origin system name, for example `symphony` or `kanban`. |
| `transport` | string | Adapter transport mode, for example `hook` or `bridge`. |
| `event` | string | External lifecycle or task event name. |

Optional top-level adapter fields:

| Field | Type | Meaning |
|------|------|---------|
| `workspace` | object | Adapter-specific workspace provenance such as `path`, `key`, or `id`. |
| `task` | object | Adapter-specific task provenance such as `id`, `state`, `prompt`, or `agent_id`. |

## Built-in Adapters

The built-in `amq integration symphony` (`init`, `emit`) and `amq integration
kanban bridge` CLI adapters are deprecated and will be removed; there is no replacement.
External orchestrators should emit ordinary AMQ messages directly with
`amq send` instead.

### Symphony

Symphony is a **lightweight optional hook adapter** (deprecated and will be removed; no replacement).

- `name`: `symphony`
- `transport`: `hook`
- Events: `after_create`, `before_run`, `after_run`, `before_remove`
- Workspace shape: `path`, `key`
- Task shape: `id`, optional `state`

### Cline Kanban

Kanban is **experimental** (deprecated and will be removed; no replacement).

- `name`: `kanban`
- `transport`: `bridge`
- Event sources: `task_sessions_updated`, `task_ready_for_review`
- Workspace shape: `id`, `path`
- Task shape: `id`, optional `prompt`, `column`, `state`, `review_reason`, `agent_id`

Because it depends on a fast-moving preview WebSocket surface, its event mapping may evolve more aggressively than the core AMQ CLI.

## Labels

Adapter messages should remain filterable with generic AMQ primitives. Built-in adapters use:

- `orchestrator`
- `orchestrator:<name>`
- `task-state:<state>` when task state is known
- `handoff` for review-ready transitions
- `blocking` for failed, interrupted, or otherwise blocked work

## Threading and Delivery

Built-in adapters use **self-delivery** (`from=<me>`, `to=<me>`) so the
receiving agent can process adapter events from its own inbox.

Threading rules:

- Symphony: `task/<workspace-key>`
- Kanban: `task/<task-id>`

## Notification Intent

A generated message that asks its receiver to act, or that a person waits on,
carries `notify: wake`. A generated message that only informs carries
`notify: passive`, so it waits in the inbox and never starts a turn. A
generator not listed here sets no `notify` and keeps the default wake
eligibility.

| Generator | `wake` | `passive` |
|-----------|--------|-----------|
| Symphony | events sent at normal priority (`after_run`, `before_remove`) | events sent at low priority |
| Kanban | blocking and handoff todos | low-priority status updates |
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

If AMQ grows additional adapters later, changes should extend this document first and preserve the message-first product boundary.
