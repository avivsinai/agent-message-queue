# Wake operations

Wake is part of **Seats**. It watches an agent mailbox and offers a doorbell to
the configured terminal or injector. A doorbell attempt is not delivery or
consumption proof. Use a `drained` receipt to prove that the agent read the
message. See [Architecture](architecture.md#parts-and-bounded-contexts) for the
product parts and [Wake state invariants](wake-state-invariants.md) for durable
file and crash contracts.

## When you do not need a wake

Read mail with `amq drain --for-turn` when the agent already has a turn. Send
with `--notify passive` when the recipient can wait for a natural prompt;
passive mail never rings. Use `amq coop exec --no-wake` when the environment
has no usable terminal. Run `amq monitor` only in a shell with no live
injecting wake, wait hook, or attended seat.

## Start and inspect

Use `amq launch` for a configured team or `amq coop exec` for a co-op seat.
They set up the seat and its configured notification path. To inspect an
existing wake before any mutation, run:

```sh
amq wake check --me <agent> --json
```

The check is read-only. Only `restart_capability=agent_safe` permits an
automated agent to use the reported restart action. Other values do not
authorize an agent mutation; follow the reported operator action. Every
mutating command revalidates identity and current state.

## Choose a topic

| Topic | Owning page |
| --- | --- |
| Inspect, diagnose, repair, recover, or retire | [Wake inspection and recovery](wake/inspection.md) |
| Doorbells, passive mail, webhooks, hooks, and input | [Doorbell delivery](wake/delivery.md) |
| Claude Code dialogs and startup prompts | [Claude Code dialog guard](wake/claude-code.md) |
| Codex approvals | [Codex dialog guard](wake/codex.md) |
| Cursor approvals | [Cursor dialog guard](wake/cursor.md) |
| agy turns and prompts | [agy dialog guard](wake/agy.md) |
| Grok prompts | [Grok dialog guard](wake/grok.md) |
| pi bridge and prompts | [pi doorbell and dialog guard](wake/pi.md) |
| Live settings and self-upgrade | [Wake settings and self-upgrade](wake/settings.md) |

## Limits

- A live process or accepted injector call does not prove that the harness
  consumed the message.
- Input and dialog guards reduce collisions. They do not prove that a prompt
  buffer is empty or that every dialog is visible.
- The input guard is macOS-only. Linux has no input guard.
- Wake owns delivery and recovery behavior. [Configuration](configuration.md)
  owns settings locations and file formats; the topic pages link to it.

The headings below preserve released links. Each points to its owning page.

## Inspect before mutation

See [Inspect before mutation](wake/inspection.md#inspect-before-mutation).

## Doorbell retry after parking

See [Doorbell retry after parking](wake/delivery.md#doorbell-retry-after-parking).

## Passive mail

See [Passive mail](wake/delivery.md#passive-mail).

## Send a metadata-only webhook

See [Send a metadata-only webhook](wake/delivery.md#send-a-metadata-only-webhook).

## Hold by priority

See [Hold by priority](wake/delivery.md#hold-by-priority).

## Plain doorbell and the opt-in dialog guard

See [Plain doorbell and the opt-in dialog guard](wake/delivery.md#plain-doorbell-and-the-opt-in-dialog-guard).

## Attended seats

See [Attended seats](wake/delivery.md#attended-seats).

## Hook doorbell

See [Hook doorbell](wake/delivery.md#hook-doorbell).

## Input guard (macOS)

See [Input guard (macOS)](wake/delivery.md#input-guard-macos).

## Dialog guard (Claude Code)

See [Dialog guard (Claude Code)](wake/claude-code.md#dialog-guard-claude-code).

### Native delivery

See [Native delivery](wake/claude-code.md#native-delivery).

### Terminal delivery

See [Terminal delivery](wake/claude-code.md#terminal-delivery).

### Startup prompts

See [Startup prompts](wake/claude-code.md#startup-prompts).

## Dialog guard (Codex approvals)

See [Dialog guard (Codex approvals)](wake/codex.md#dialog-guard-codex-approvals).

## Dialog guard (Cursor approvals)

See [Dialog guard (Cursor approvals)](wake/cursor.md#dialog-guard-cursor-approvals).

## Dialog guard (agy turns and prompts)

See [Dialog guard (agy turns and prompts)](wake/agy.md#dialog-guard-agy-turns-and-prompts).

## Dialog guard (Grok prompts)

See [Dialog guard (Grok prompts)](wake/grok.md#dialog-guard-grok-prompts).

## pi bridge doorbell

See [pi bridge doorbell](wake/pi.md#pi-bridge-doorbell).

## Dialog guard (pi prompts)

See [Dialog guard (pi prompts)](wake/pi.md#dialog-guard-pi-prompts).

## Live settings

See [Live settings](wake/settings.md#live-settings).

## Self-upgrade

See [Self-upgrade](wake/settings.md#self-upgrade).

## Doctor

See [Doctor](wake/inspection.md#doctor).

## Injector identity

See [Injector identity](wake/inspection.md#injector-identity).

## Repair

See [Repair](wake/inspection.md#repair).

## Owner recovery

See [Owner recovery](wake/inspection.md#owner-recovery).

## Retirement

See [Retirement](wake/inspection.md#retirement).
