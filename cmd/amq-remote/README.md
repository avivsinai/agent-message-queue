# amq-remote

`amq-remote` attaches to a harness session that is already running. Use it to
reach that session from Buzz, a linked server, or another client. Run `inspect`
on a target and use only the operations and evidence it advertises. A declared
harness does not imply `submit` or `cancel`.

The companion is separate from `amq`: the queue binary gains no network
listener. You do not need `amq-remote` for ordinary mailbox commands, local
launch, or wake delivery. Use `amq-acp` when an ACP client needs an AMQ mailbox
or remote target, and load the pi extension when pi needs the remote bridge.

## Start

Install the companion and owner signer with the Homebrew `amq` formula, or use
matching release assets. See [installation](../../INSTALL.md#companion-binaries)
for platform commands and checksums. `amq upgrade` does not update companion
binaries; use `brew upgrade amq` or install the new asset.

Initialize or choose an AMQ queue, then start the endpoint in its own terminal:

```sh
amq-remote up --root /absolute/path/to/queue
```

The root must contain a queue. `up` refuses an empty folder instead of creating
one. The endpoint keeps its state under `<root>/extensions/remote/`.

In another terminal, list targets and inspect the one you want:

```sh
amq-remote sessions --root /absolute/path/to/queue
amq-remote inspect --root /absolute/path/to/queue TARGET
```

The inspection result tells you whether the target accepts submission,
cancellation, attachments, and owner-answer routes. Do not infer a capability
from the harness name. Use [Commands and status](../../docs/remote/operate.md)
for request syntax and [Flags and exit codes](../../docs/remote/flags.md) for
all command flags.

## Choose a page

| Topic | Page |
| --- | --- |
| Install, state, and owner capture | [Start and state](../../docs/remote/start.md) |
| Commands, requests, and status line | [Commands and status](../../docs/remote/operate.md) |
| Adapter declarations | [Adapter manifest](../../docs/remote/manifest.md) |
| Relay, owner messages, presence, and activity | [Relay and owner surfaces](../../docs/remote/relay.md) |
| Signed machine enrollment and grants | [Machine agent](../../docs/remote/machine-agent.md) |
| Linked servers and restart after reboot | [Linked servers](../../docs/remote/link.md) |
| Flags and exit codes | [Flags and exit codes](../../docs/remote/flags.md) |
| Diagnosis and repair | [Doctor and repair](../../docs/remote/doctor.md) |
| Claude Code integration | [Claude Code](../../docs/remote/claude-code.md) |
| Owner approvals | [Approvals from Buzz](../../docs/remote/approvals.md) |
| ACP client and host | [amq-acp](../amq-acp/README.md) |
| pi installation and integration | [pi extension](../../integrations/pi/README.md) |
| Server wire contract | [amq.remote.link/1](../../docs/remote-link-protocol.md) |
| pi wire contract | [pi bridge protocol](../../docs/pi-bridge-protocol.md) |
| Harness seams and evidence | [Compatibility manifest](../../docs/remote-compat.md) |
| Design boundaries and invariants | [Remote-control ADR](../../docs/adr-remote-control.md) |

The sections below keep released links valid. Each one points to the page that
now owns its content.

## Install

See [Install](../../docs/remote/start.md#install).

## Where state lives

See [Where state lives](../../docs/remote/start.md#where-state-lives).

## Owner capture configuration

See [Owner capture configuration](../../docs/remote/start.md#owner-capture-configuration).

## Commands

See [Commands](../../docs/remote/operate.md#commands).

## Status line

See [Status line](../../docs/remote/operate.md#status-line).

## Manifest

See [Manifest](../../docs/remote/manifest.md#manifest).

## Relay

See [Relay](../../docs/remote/relay.md#relay).

### Relay connection rules

See [Relay connection rules](../../docs/remote/relay.md#relay-connection-rules).

#### Authentication

See [Authentication](../../docs/remote/relay.md#authentication).

#### Owner DM surface

See [Owner DM surface](../../docs/remote/relay.md#owner-dm-surface).

#### Owed output

See [Owed output](../../docs/remote/relay.md#owed-output).

#### Activity frames

See [Activity frames](../../docs/remote/relay.md#activity-frames).

### Strict share in one owner step

See [Strict share in one owner step](../../docs/remote/relay.md#strict-share-in-one-owner-step).

### Presence in Buzz Desktop

See [Presence in Buzz Desktop](../../docs/remote/relay.md#presence-in-buzz-desktop).

### Activity in Buzz Desktop

See [Activity in Buzz Desktop](../../docs/remote/relay.md#activity-in-buzz-desktop).

### Owner DM commands

See [Owner DM commands](../../docs/remote/relay.md#owner-dm-commands).

## Machine agent

See [Machine agent](../../docs/remote/machine-agent.md#machine-agent).

## Link

See [Link](../../docs/remote/link.md#link).

### Restart after a reboot

See [Restart after a reboot](../../docs/remote/link.md#restart-after-a-reboot).

## Flags

See [Flags](../../docs/remote/flags.md#flags).

### Common

See [Common](../../docs/remote/flags.md#common).

### `serve` and `up`

See [`serve` and `up`](../../docs/remote/flags.md#serve-and-up).

### `up` only

See [`up` only](../../docs/remote/flags.md#up-only).

### Endpoint log

See [Endpoint log](../../docs/remote/flags.md#endpoint-log).

### `submit TARGET`

See [`submit TARGET`](../../docs/remote/flags.md#submit-target).

### `status`, `wait`, `cancel`, `requests`

See [`status`, `wait`, `cancel`, `requests`](../../docs/remote/flags.md#status-wait-cancel-requests).

### `requests release`

See [`requests release`](../../docs/remote/flags.md#requests-release).

### `attach`, `detach`, `bindings`, `channel reset`

See [`attach`, `detach`, `bindings`, `channel reset`](../../docs/remote/flags.md#attach-detach-bindings-channel-reset).

### Dialog history

See [Dialog history](../../docs/remote/flags.md#dialog-history).

### `link`, `mcp`

See [`link`, `mcp`](../../docs/remote/flags.md#link-mcp).

### `share`

See [`share`](../../docs/remote/flags.md#share).

## Exit codes

See [Exit codes](../../docs/remote/flags.md#exit-codes).

## Doctor

See [Doctor](../../docs/remote/doctor.md#doctor).

### Repair

See [Repair](../../docs/remote/doctor.md#repair).

## Claude Code

See [Claude Code](../../docs/remote/claude-code.md#claude-code).

### Session grants and the prompt hook

See [Session grants and the prompt hook](../../docs/remote/claude-code.md#session-grants-and-the-prompt-hook).

### agy owner-input plugin

See [agy owner-input plugin](../../docs/remote/claude-code.md#agy-owner-input-plugin).

### Claude Code approval hook

See [Claude Code approval hook](../../docs/remote/claude-code.md#claude-code-approval-hook).

### Requests to the owner

See [Requests to the owner](../../docs/remote/claude-code.md#requests-to-the-owner).

### Turns in the session's channel

See [Turns in the session's channel](../../docs/remote/claude-code.md#turns-in-the-sessions-channel).

## Approvals from Buzz

See [Approvals from Buzz](../../docs/remote/approvals.md#approvals-from-buzz).

### One-time setup

See [One-time setup](../../docs/remote/approvals.md#one-time-setup).

### The Buzz message

See [The Buzz message](../../docs/remote/approvals.md#the-buzz-message).

### Answers

See [Answers](../../docs/remote/approvals.md#answers).

### Per harness

See [Per harness](../../docs/remote/approvals.md#per-harness).

### Slash commands

See [Slash commands](../../docs/remote/approvals.md#slash-commands).

### Limits

See [Limits](../../docs/remote/approvals.md#limits).

### Mechanism

See [Mechanism](../../docs/remote/approvals.md#mechanism).
