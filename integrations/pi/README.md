# pi

`amq-bridge.ts` is a [pi](https://github.com/earendil-works/pi) extension. It
makes a live pi session reachable by `amq-remote` target kind `pi`: a remote
request arrives in the session as a follow-up user message, and `amq-remote`
sees its admission, its completion, and session changes. The wire contract is
[the pi bridge protocol](../../docs/pi-bridge-protocol.md).

## Install

Load the extension that matches the installed `amq-remote`:

```bash
pi -e "$(amq-remote pi bridge-path)"
```

`amq-remote pi bridge-path` writes the extension built into that binary to
`~/.amq/pi/amq-bridge.ts` and prints the path. After an AMQ upgrade, the next
pi start loads the new bridge.

Or install the package from a release tag:

```bash
pi install git:github.com/avivsinai/agent-message-queue@<tag>
```

Or load it for one invocation from a checkout:

```bash
pi -e ./integrations/pi/amq-bridge.ts
```

## Run pi under AMQ

The extension takes its identity from `AM_ROOT` and `AM_ME`. Start pi through
`amq coop exec`, which sets both:

```bash
amq coop exec --me pi-main pi
```

Without those variables the extension stays inactive and says so once. When
it is active it creates
`<AM_ROOT>/agents/<handle>/extensions/pi-bridge/` and keeps
`bridge.liveness` fresh while the session runs.

## Report seat status

Opt in to `presence.hook_activity` in the environment that starts pi:

```bash
AMQ_SEAT_STATUS=1 amq coop exec --me pi-main pi
```

The extension reports hook activity `running` at `agent_start` and `idle` at
`agent_settled` and session start. The nested record has its own state,
observation time and session id. It never changes the manual status, note or
`last_seen` heartbeat. Only the serving bridge
generation reports it; a waiting pi writes nothing. Each queued write records
its captured source generation and the CLI re-reads `bridge.liveness` inside
the presence lock. Readers compare the saved source with the current bridge,
so a handoff during a write cannot show the old generation as current. On the
board, fresh activity has its own freshness-bounded line and never makes a
seat Working. Waiting on a
prompt remains the dialog guard's job.

Reporting is limited to pi's terminal UI (`ctx.mode === "tui"`). In RPC and
other nonterminal modes, reporting makes no status call and shows no warning.

## Embed in a host application

A host application that runs pi with its own identity or prompt queue loads
the file that `amq-remote pi bridge-path` prints, unmodified, and calls `registerAmqBridge(pi, options)` instead of
the default export:

- `identity(ctx)` returns `{root, handle}` instead of `AM_ROOT` and `AM_ME`.
- `deliver` gives `busy(ctx)` and `send(ctx, request, report)` instead of
  `sendUserMessage`. The host reports `started` and then exactly one terminal
  outcome for each request it is handed.
- `busyDoorbell: true`, together with `deliver`, lets AMQ queue its doorbell and
  its urgent line into a turn that pi already runs, so each urgent mail arrives
  at pi's next tool step. Default: off, and mail waits until the turn ends.
- `upgrade` is the remedy `amq-remote` shows when the bridge is too old.
- `seatStatus: true` enables the same running and idle presence reports as
  `AMQ_SEAT_STATUS=1` for the plain extension, in a TUI session only.

The contract is [the protocol's Embedding section](../../docs/pi-bridge-protocol.md#embedding).

## Answer an extension prompt from Buzz

`registerAmqBridge(pi, options)` returns a handle. An extension that shows
its own approval prompt offers the same choice in Buzz with `openDialog`:

```ts
openDialog(d: {
  title: string;
  body?: string;
  options: { label: string; deny?: boolean }[];
  signal?: AbortSignal;
}): Promise<{ by: "buzz"; index: number } | undefined>
```

The extension owns the terminal prompt and races it with `openDialog`. It
aborts `signal` when the terminal answers first, and it closes its terminal
prompt when `openDialog` resolves an answer. Buzz shows option `index` as
number `index + 1`; ✅ picks the first option and ❌ the one marked `deny`.
The promise resolves the owner's choice only after the Buzz agent verified
the owner's answer and this dialog was resolved for Buzz. It resolves
`undefined`, and never rejects, when no `/amq-remote` binding serves this pi,
when `signal` aborted, when the dialog expired, or when Buzz failed: the
terminal then keeps the decision. While an `openDialog` is open, the bridge
posts no option-less copy of a pi prompt beside it.

## Owner terminal evidence

After the owner enables capture for this exact Pi terminal with `amq instruction configure`, observed TUI input is observed through the existing owner-instruction evidence channel. One fixed sidecar helper, never resolved through `PATH`, consents its exact-binding connection with a metadata-only probe and then signals `ready`. The bridge rechecks its same live generation and native session before writing exact words to that helper’s private stdin. Teardown or rebinding cancels the helper before any later write. Capture is asynchronous and fail-open for Pi input: disabled capture, a missing TUI binding, helper errors, and timeouts leave the input unchanged. Pre-submit refusal saves no evidence; a post-submit timeout has an unknown evidence outcome. Extension input and injected wake text are not observed TUI input.

## Doorbell guard

While pi asks "Trust project folder?" at startup, and while an extension
prompt (`confirm`, `select`, `input`, `editor`, or a custom prompt) is open,
the extension writes `<AM_ROOT>/agents/<handle>/.wake.dialog`, and the AMQ
wake holds its doorbell instead of typing into pi. It removes the marker
when no question is open any more: the session started after the trust answer,
pi stopped waiting on the prompt, pi closed the prompt together with its chat,
or pi quit. When a signal ends pi while it still asks the trust question, the
marker goes away at the next start of pi, or the wake reads it as closed after
10 minutes. A prompt that an extension opens after its chat ended also holds
the doorbell. The guard runs only when this extension is loaded.

The marker records the owning process, session generation and a prompt ID.
Fresh `bridge.liveness` publishes `open_prompts`. `amq doctor --ops` retains
an aged prompt as `unconfirmed` only when its process and generation match
that live record and the count is positive. A closed prompt or replacement
generation reads `none`. This diagnosis does not extend the wake's existing
10-minute delivery hold or 15-minute prompt reminder bound.

The bridge advertises its wake doorbell only after pi has an active model.
Before that, the wake holds without typing and the bridge does not claim a
doorbell. Model selection opens the exchange; a restored session uses the
model already present at session start.

## Urgent wake steering

A bridge at revision 10 advertises `urgent_steer: 10` when it may put its own
lines into a running turn. When the pinned wake has unread urgent headers
and a claimed doorbell of this seat is queued behind a busy pi, it requests one
fixed steer for each new group of urgent mail: a custom message of type
`amq-urgent-steer`, sent with `{ deliverAs: "steer" }`. The request has
no message bodies and never aborts work or changes ordinary remote-request
`busy` refusals. A host with its own `deliver` advertises the capability only
with `busyDoorbell: true`, and receives no implicit fallback without it.

The bridge sends the line when the current assistant message's tool batch ends,
and pi shows it to the model at once; a running tool is not interrupted. Urgent
mail that a tool of that batch drained gets no line; if it drained only a part,
one line asks for the rest. Urgent mail that waits when Esc or `/compact` ends
the run gets its line in the next run, after pi holds the doorbell again. The
bridge records `submitted_at` before the call and `observed_at` only after that
custom message's own `message_start`. Call return alone is uncertain. A line
that never started is sent again only in a later run, and only for mail that is
still unread; a crash or a session change never triggers a retry. Manual drain
and the normal follow-up doorbell remain available.

## Declare the target

Add a kind `pi` entry to the `amq-remote` manifest
(`<root>/extensions/remote/manifest.json`) with the handle pi runs as. The
root is the `AM_ROOT` of the pi process. Start pi once before `amq-remote
serve`, so the bridge directory exists when the adapter attaches.

```json
{
  "schema_version": 1,
  "layer": "remote",
  "adapters": [
    {"kind": "pi", "target": "pi:pi-main", "config": {"handle": "pi-main"}}
  ]
}
```

Ordinary remote submits deliver as follow-ups only. Steering is available only
to the pinned wake for urgent mail, not through remote submission. Cancel is exact (bridge revision 5): the bridge aborts the request in
flight when a `cancels/<ref>.json` names it, and refuses a request that has
not run yet as `cancelled`.

A pi session in its terminal UI takes a link's session grant (bridge revision
6): while a granted task may still run, every tool call except pi's own
`read`, `grep`, `find` and `ls` waits until the person types `yes` at the
terminal, in the person's own runs too until the person starts a new run after
the granted run settled, or pi restarts. In another mode, or embedded with a host's `deliver`, the session
takes no grant and each task needs its signature
([the guard](../../docs/pi-bridge-protocol.md#bridge-revision-6-the-guard-of-granted-tasks)).

## One-way action gate

The Pi guard sends selected shell tool calls to the shared `amq gate check`
policy. Read [One-way actions](../../docs/one-way-actions.md) for the policy
file and the commands the policy selects.

The guard uses Pi's confirmation dialog only with an interactive TUI
(`ctx.mode === "tui"` and UI availability). RPC UI is not an owner terminal.
Without a TUI it uses the existing owner-verified Buzz dialog when a live
binding serves the session. If neither channel is available, the helper denies
the call. A channel's presence never supplies approval; only the actual dialog
answer does. Helper errors, dialog failures and cancellation remain denials.

The linked-task arm gate stays independent, and either gate's denial stops the
call. Approvals apply only to the current call and exact input. The dialog
shows only the helper's complete sanitized `display_input` JSON, never raw
tool input. A missing display field shows `input hidden`; an input that cannot
be shown whole is denied. An approval dialog requires the current Pi tool-call ID. An ordinary
call with a missing or disabled policy does not. An agent's text cannot approve
itself or redirect the approval to another binding.

Pi does not invoke `amq` when root config has no `one_way_actions` key, or
when native `~/.amq/one-way-actions.json` is absent. Configured or uncertain
policy requires a matching `amq gate check`, and its failures deny.

## Test

The end-to-end test builds and invokes the real `amq gate check` helper. Run
`npm test` from the repository checkout with the pinned Go toolchain.

```bash
npm ci --legacy-peer-deps --ignore-scripts
npm test
```
