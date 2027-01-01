# Wake doorbell acknowledgement policy

Architecture for **Seats** doorbell attempts and acknowledgement. Operational
procedures live in [Doorbell delivery](wake/delivery.md).

This is the binding contract for owner-bound wake input retries.

The normative words MUST, MUST NOT, SHOULD, and MAY describe the behavior
implemented by `amq wake`.

## Problem

An external `--inject-via` process exposes separate transport facts:

1. an explicit `AMQ_INJECT_PROGRESS=accepted` marker plus exit zero proves
   that the provider accepted the complete doorbell; and
2. removal of a message from `inbox/new` proves durable consumer progress.

Those facts are not interchangeable. Exit zero does not prove that an agent
executed the doorbell, while an unchanged inbox does not prove that a second
terminal prompt is useful. A legacy zero exit without the marker is recorded as
`written`/uncertain and is never provider acceptance. Integrations that already
own receipt-based recovery need the first fact to suppress duplicate terminal
turns; standalone AMQ keeps the second fact as its safer default.

## CLI contract

`amq wake` accepts:

```text
--retry-until drained|injected
```

- `drained` is the default and preserves the existing retry ladder.
- `injected` requires `--inject-via`. Only exit zero with the exact stderr line
  `AMQ_INJECT_PROGRESS=accepted` acknowledges provider dispatch for the current
  physical inbox cohort and suppresses further input retries for that unchanged
  cohort. A marker-less exit-zero command remains a legacy transport success:
  its ledger state is `written`, not provider `accepted`, but compatibility
  transitions the current cohort to `announced` under `--retry-until injected`.
- A timeout or deadline is `failed`, whatever the stderr markers say. Timeout
  wins over every marker.
- `AMQ_INJECT_PROGRESS=uncertain` wins over every other marker. AMQ MUST enter
  existing recovery and MUST NOT replay the payload before durable inbox
  progress.
- `AMQ_INJECT_PROGRESS=deferred` with a nonzero exit means the provider was
  busy or transitioning before dispatch. AMQ MUST retain the cohort, emit no
  terminal or attention fallback, and retry through the existing wake loop.
- Any other nonzero exit is `failed`, is terminal for that AttemptID, and MUST
  NOT be silently replayed. Authority refusal, partial write, and output-only
  fallback MUST NOT acknowledge injection.

The requested value is part of the retained wake target identity. The optional
`retry_until` target/state field omits the default `drained` value for byte and
digest compatibility with existing targets. A missing field MUST be read as
`drained`. Repair, reuse, and retirement MUST compare the normalized policy;
an `injected` wake cannot be silently reused or retired as a `drained` wake.

## Retry ladder (default `drained` mode)

Wake treats a terminal notification as an attempt, not delivery, and retries
on a capped backoff. Input-injecting attempts for an unchanged cohort stop
after four attempts; the cohort then parks until inbox progress or an eligible
new message. A parked cohort is offered again every 15 minutes to a live pi
bridge, which queues at most one doorbell. A built-in raw/paste terminal on a
non-Pi seat gets one full reminder at its first parked bound, within the same
eight-attempt lifetime cap and the ordinary input-stale guard. External-injector,
Claude-native, and Pi terminal paths keep their caps and are not offered that retry.
On a pi-family seat using the terminal path (no bridge loaded, or
the pi process has exited and been replaced by a shell), a possibly-submitted
write (text plus Enter) gets at most one later full re-ring while its mail
stays undrained. `re_ring_after` sets the delay from the first write and
defaults to three minutes; `0` disables it. The re-ring parks the cohort, so
no third write follows without inbox progress or a new or replaced physical
message. Draining before the delay cancels it. Later distinct nonurgent
additions can permit further attempts up to an eight-attempt lifetime cap. A
distinct urgent addition permits one more attempt even at that cap, with or
without priority holds. Attention-only attempts remain on their own cadence
while the cohort remains unread.

- By default, the first notification for a newly pending cohort is eligible
  immediately after debounce. The `hold_normal` and `hold_low` settings (`--hold-normal`, `--hold-low`, or
  `amq wake config`) delay
  that first attempt by priority; see [Doorbell delivery](wake/delivery.md#hold-by-priority).
- Outside the bridgeless-pi re-ring above, doorbell (input-injecting)
  attempts wait 5s after the first attempt and double after each later one
  (5s, 10s, 20s, ...) up to a 2-minute cap,
  because they drive the agent directly.
- Attention-only attempts (terminal output, no input) wait 30s and double
  (30s, 1m, 2m, 4m, 8m) up to a 15-minute cap, because they alert a human
  rather than act.
- The delay is measured from when the preceding injector process exits or
  times out, not from when the attempt was scheduled. A provider `deferred`
  result keeps the same durable attempt and retry ladder; a terminal
  `failed`/`uncertain` result does not silently replay the injector.
- A new message added to a pending cohort joins it and shares the next
  notification without resetting the ladder. An input-delivery addition may
  pull a decayed deadline forward to a delivery floor 5s after the last input
  attempt (or fire immediately if that floor already passed); an
  attention-only addition keeps the cohort's current decayed deadline.
  Removing or replacing a cohort member immediately rearms it.
- Bursts within the debounce window collapse to one notification.
- A successful input attempt does not also emit attention output. A transient
  foreground-authority or input-quiet refusal keeps the input retry armed
  while rate-limiting the separate attention output on its own slower
  cadence. Recovery-required state (see `amq wake check`) never retries uncertain
  terminal input; it repeats the manual drain-and-restart notice on the
  attention cadence until the unread cohort drains.
- Contextual peer headers (sender/subject) appear only in terminal output or
  attention notices; terminal input injection always uses the fixed doorbell
  text, never message-derived content.

`--retry-until injected` (below) changes only the owner-bound doorbell
acknowledgement; the attention ladder and the unowned default cadence above
are unaffected.

## State machine

Owner-bound doorbell state adds an `announced` phase:

```text
idle -> retrying -> announced
          |             |
          | failure     | new physical message
          v             v
       retrying      retrying
```

- `retrying` keeps the input and attention ladders above.
- Successful input delivery under `--retry-until injected` transitions to
  `announced`, retains the physical cohort snapshot, and owns no retry
  deadline.
- Re-scanning the same cohort, including after maintenance ticks, MUST NOT
  produce another input attempt.
- Removing already announced members rebases the snapshot without reannouncing
  the remaining members.
- Adding a new physical inbox member starts one fresh attempt covering the
  expanded cohort. A successful attempt announces the expanded cohort.
- Before a peer doorbell sends input, submits or retries it, or hands it to
  another transport, the canonical inbox must still contain a qualifying file
  from its scan. When the cohort is gone, the wake cancels the remaining
  notification and its deadlines. A prepared attempt that loses its mail before
  submitting the prompt closes as `cancelled`.
  Text already in the composer stays there. A prompt already submitted or
  queued by the harness can still start a turn after the inbox drains.
- An empty inbox resets the schedule to `idle`. Retained terminal input follows
  the existing physical-progress recovery rules. Owner commands have their
  own authorization and can run with an empty inbox.

The external injector ledger records the transport lifecycle in one append-only
log:

```text
attempt | retried  -> accepted | failed | deferred | cancelled
deferred           -> retried | cancelled
```

The same AttemptID and message cohort MUST be used across `deferred` and
`retried` events. A terminal `accepted`, `failed`, or `cancelled` event closes that ID.
A later unread re-notification starts a new AttemptID.

For raw TIOCSTI, `written` records byte-write evidence. If the primary Enter was
written and the mail then drains, the attempt stays `written` and its detail
records the skipped rescue Enter. If the mail disappears before this attempt
writes a submit key, it closes as `cancelled` even if it typed prompt text.
Raw byte-level injection cannot observe provider rejection
([#703](https://github.com/avivsinai/agent-message-queue/issues/703)); the
injector protocol above is the acceptance-proof path.

The announced state is process-local. A wake process replacement MAY produce
one fresh doorbell for an unread cohort; cross-process exactly-once injection
would require a separate durable injected-receipt protocol and is outside this
contract.

## Integration rule

Consumers selecting `injected` MUST retain their own durable-consumption
policy. Injector acceptance MUST NOT be reported as a drained message receipt.
An orchestrator that owns receipt-based recovery continues to use the original message's `drained` receipt for task
delivery status and explicit recovery.

## Keepalive adapter acceptance

`amq-keepalive inject` emits `AMQ_INJECT_PROGRESS=accepted` only for adapters
that implement the explicit provider-acceptance reporter contract. The
classifications are:

| Adapter | Acceptance evidence |
| --- | --- |
| `codex-queue` | The queue command accepts the message for the existing writer. |
| `claude-print` | The matching `isReplay` user event is observed in the Claude stream. |
| `file` | Legacy file-write evidence only; no provider marker. |
| `ghostty` | Legacy terminal text/Enter write evidence only; no provider marker. |
| `cmux` | Legacy terminal RPC text/Enter evidence only; no provider marker. |
| `codex-app` | Deep-link dispatch/prefill only; no provider marker. |
| `claude-desktop` | Deep-link dispatch/prefill only; no provider marker. |

`DeliverySubmitted` in the capability vector does not by itself authorize the
marker: it describes the seat's delivery shape, not an application-level
receipt.
