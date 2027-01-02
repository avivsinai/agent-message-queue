<!-- GENERATED FILE. DO NOT EDIT. Run `make docs-cli` to regenerate. -->
# AMQ CLI reference

This reference is generated from the built `amq` binary. It includes the
root command, every command listed by root help, and every listed
subcommand. The binary's `--help` output is authoritative for aliases and
options not repeated here.

## Command index

- [amq](#amq)
- [amq init](#amq-init)
- [amq setup](#amq-setup)
- [amq launch](#amq-launch)
- [amq team](#amq-team)
- [amq send](#amq-send)
- [amq list](#amq-list)
- [amq read](#amq-read)
- [amq instruction](#amq-instruction)
- [amq thread](#amq-thread)
- [amq owner](#amq-owner)
- [amq trace](#amq-trace)
- [amq gate](#amq-gate)
- [amq permissions](#amq-permissions)
- [amq presence](#amq-presence)
- [amq cleanup](#amq-cleanup)
- [amq drain](#amq-drain)
- [amq monitor](#amq-monitor)
- [amq reply](#amq-reply)
- [amq dispatch](#amq-dispatch)
- [amq handoff](#amq-handoff)
- [amq dlq](#amq-dlq)
- [amq wake](#amq-wake)
- [amq upgrade](#amq-upgrade)
- [amq env](#amq-env)
- [amq coop](#amq-coop)
- [amq swarm](#amq-swarm)
- [amq receipts](#amq-receipts)
- [amq session](#amq-session)
- [amq who](#amq-who)
- [amq route](#amq-route)
- [amq doctor](#amq-doctor)
- [amq shell-setup](#amq-shell-setup)
- [amq completion](#amq-completion)
- [amq launch close](#amq-launch-close)
- [amq launch resume](#amq-launch-resume)
- [amq launch seat](#amq-launch-seat)
- [amq team new](#amq-team-new)
- [amq team defaults](#amq-team-defaults)
- [amq team declare](#amq-team-declare)
- [amq team list](#amq-team-list)
- [amq team close](#amq-team-close)
- [amq team open](#amq-team-open)
- [amq instruction list](#amq-instruction-list)
- [amq instruction show](#amq-instruction-show)
- [amq instruction configure](#amq-instruction-configure)
- [amq instruction start-numbering](#amq-instruction-start-numbering)
- [amq instruction backfill](#amq-instruction-backfill)
- [amq instruction answer](#amq-instruction-answer)
- [amq instruction promote](#amq-instruction-promote)
- [amq instruction resolve](#amq-instruction-resolve)
- [amq instruction accept](#amq-instruction-accept)
- [amq instruction supersede](#amq-instruction-supersede)
- [amq instruction promise](#amq-instruction-promise)
- [amq instruction import](#amq-instruction-import)
- [amq thread open](#amq-thread-open)
- [amq thread list](#amq-thread-list)
- [amq thread settle](#amq-thread-settle)
- [amq owner list](#amq-owner-list)
- [amq owner watch](#amq-owner-watch)
- [amq owner follow](#amq-owner-follow)
- [amq owner unfollow](#amq-owner-unfollow)
- [amq owner answer](#amq-owner-answer)
- [amq gate check](#amq-gate-check)
- [amq gate status](#amq-gate-status)
- [amq permissions status](#amq-permissions-status)
- [amq permissions list](#amq-permissions-list)
- [amq permissions show](#amq-permissions-show)
- [amq permissions decide](#amq-permissions-decide)
- [amq permissions forget](#amq-permissions-forget)
- [amq permissions reset](#amq-permissions-reset)
- [amq presence set](#amq-presence-set)
- [amq presence list](#amq-presence-list)
- [amq dispatch plan](#amq-dispatch-plan)
- [amq dispatch next](#amq-dispatch-next)
- [amq dispatch assign](#amq-dispatch-assign)
- [amq dispatch move](#amq-dispatch-move)
- [amq dispatch park](#amq-dispatch-park)
- [amq dispatch land](#amq-dispatch-land)
- [amq dispatch finish](#amq-dispatch-finish)
- [amq dlq list](#amq-dlq-list)
- [amq dlq read](#amq-dlq-read)
- [amq dlq retry](#amq-dlq-retry)
- [amq dlq purge](#amq-dlq-purge)
- [amq wake check](#amq-wake-check)
- [amq wake config](#amq-wake-config)
- [amq wake repair](#amq-wake-repair)
- [amq wake restart](#amq-wake-restart)
- [amq wake recover-owner](#amq-wake-recover-owner)
- [amq wake retire](#amq-wake-retire)
- [amq wake dialog](#amq-wake-dialog)
- [amq wake install-dialog-hook](#amq-wake-install-dialog-hook)
- [amq wake uninstall-dialog-hook](#amq-wake-uninstall-dialog-hook)
- [amq coop init](#amq-coop-init)
- [amq coop exec](#amq-coop-exec)
- [amq coop join](#amq-coop-join)
- [amq coop leave](#amq-coop-leave)
- [amq coop install-hooks](#amq-coop-install-hooks)
- [amq coop uninstall-hooks](#amq-coop-uninstall-hooks)
- [amq coop hook](#amq-coop-hook)
- [amq coop parent-start](#amq-coop-parent-start)
- [amq swarm list](#amq-swarm-list)
- [amq swarm join](#amq-swarm-join)
- [amq swarm leave](#amq-swarm-leave)
- [amq swarm tasks](#amq-swarm-tasks)
- [amq swarm claim](#amq-swarm-claim)
- [amq swarm complete](#amq-swarm-complete)
- [amq swarm fail](#amq-swarm-fail)
- [amq swarm block](#amq-swarm-block)
- [amq swarm bridge](#amq-swarm-bridge)
- [amq receipts list](#amq-receipts-list)
- [amq receipts wait](#amq-receipts-wait)
- [amq session create](#amq-session-create)
- [amq session list](#amq-session-list)
- [amq session remove](#amq-session-remove)
- [amq session restore](#amq-session-restore)
- [amq route explain](#amq-route-explain)
- [amq route peers](#amq-route-peers)
- [amq launch seat add](#amq-launch-seat-add)
- [amq launch seat replace](#amq-launch-seat-replace)
- [amq launch seat remove](#amq-launch-seat-remove)

## amq

```text
$ amq --help
amq - agent message queue

Parts:
  Messages   Crash-safe mail, threads, and receipts.
  Seats      Opt-in wake, launch, remote control, and action policy.
  Team work  Optional work items, board, and teams.
  Several computers  Optional multi-host routing and remote seats.

Docs: README.md, INSTALL.md, COOP.md, docs/architecture.md

Usage:
  amq <command> [options]

Commands:
  init         Initialize the queue root and agent mailboxes
  setup        Configure project launch and session defaults
  launch       Launch or resume a configured AMQ session
  team         Record existing and managed teams
  send         Send a message
  list         List inbox messages
  read         Read a message by id
  instruction  Read owner instructions and terminal evidence
  thread       View a thread
  owner        List, watch, answer and follow what waits on the owner
  trace        Join current evidence for a message
  gate         Classify one-way tool calls
  permissions  Inspect and decide permission-learning patterns
  presence     Set or list presence
  cleanup      Remove selected tmp, wake quarantine, launch recovery, or empty mailbox artifacts
  drain        Drain new messages (read, move to cur, emit receipts)
  monitor      Combined watch+drain for co-op mode
  reply        Reply to a message (auto thread/refs)
  dispatch     Plan, assign, move, park, land, or finish local work items
  handoff      Hand a candidate commit to a reviewer and tell the requester
  dlq          Dead letter queue management
  wake         Seats wake delivery and recovery
  upgrade      Upgrade amq to the latest release
  env          Output shell commands to set environment variables
  coop         Co-op mode setup (init, exec, join, hooks)
  swarm        Claude Code Agent Teams integration (join, tasks, bridge)
  receipts     Message delivery receipts
  session      Create, list, remove, and restore named AMQ sessions
  who          Show sessions and agents in current project
  route        Explain canonical routing
  doctor       Verify installation and configuration
  shell-setup  Output shell aliases (amc/amx/amg/amy)
  completion   Generate shell completions (bash, zsh, fish)

Agent rules (the amq-cli skill has the full text):
  Use the amq CLI for all queue operations; never edit Maildir files directly.
  Start in the right context:
    Use the first case that applies:
    AM_ME is set (amq coop exec or amq launch): run bare amq commands.
    Do not override --me, reconstruct the root, or run amq env --me.
    Claude Code or Codex chat without AM_ME, on macOS and Linux: run amq coop join once (add --me "<handle>" if named or taken; rejoin after /clear).
    Do not use amq env export here (shell exports do not persist across calls).
    Any other shell: export full context first:
    amq_context="$(amq env --me "<handle>" --export)" && eval "$amq_context" && amq drain --for-turn
    Add --session <name> for a named session.
    Route deliberately with --session or --project; never point a participating command at another queue via raw --root.
  Receive under a live wake:
    When a live injecting wake, wait hook, or attended seat is active (amq wake check --me <handle> --json), run amq drain --for-turn on each doorbell (and once early in any running turn) and act on actionable mail.
    When it reports remaining actionable mail, run it again; passive leftovers alone need no drain or turn.
    Never run amq monitor, sleep-poll, or a blocking user-prompt tool under a live injecting wake, wait hook, or attended seat.
    End the turn when work finishes; do not start or hold a turn for passive mail.
  Send useful handoffs:
    A request (todo, question, review_request) must state the wanted outcome, done check, scope boundary, expected time, and output location.
    Send actionable work with --notify wake, routine FYIs with --notify passive, and availability with amq presence set.
    Send no pure acknowledgements ("started", "got it"). Silence is normal.
    Reply to todo defaults to --kind status (--kind todo opens a new request).
    Will the receiver do something now? yes: wake, no: passive.
    A non-urgent reply --labels done becomes passive; any other status without an explicit --notify is refused (exit 2), so always pass --notify wake or --notify passive.

Global options:
  --no-update-check  Disable update check

Environment:
  AM_ROOT             Queue root directory (from flags, env, config, or coop exec session setup)
  AM_ROOT_ID          Opaque physical identity token for AM_ROOT when available
  AM_ME               Default agent handle
  AM_BASE_ROOT        Authorized session base, or exact root for a sessionless pin
  AM_BASE_ROOT_ID     Opaque physical identity token for AM_BASE_ROOT when available
  AM_SESSION          Pinned session identity (empty means exact-root context)
  AMQ_GLOBAL_ROOT     Global root fallback (for agents spawned by external orchestrators)
  AMQ_NO_UPDATE_CHECK  Disable update check (1/true/yes/on)
  AMQ_NO_SELF_UPGRADE  Disable automatic self-upgrade (1/true/yes/on; legacy wake alias: AMQ_WAKE_NO_SELF_UPGRADE)

Exit codes:
  0  Success
  1  General error
  2  Usage error
  3  Not found
  4  Timeout
  5  Context mismatch (pinned root or AM_ME)
  6  Action required

Use "amq <command> --help" for more information about a command.
Use "amq-zap slot add --root R --control C" to register a queue family.
Use "amq-zap pause|status|resume --root R" to control writes to that family.
Use "amq-zap root export|import --root B FILE" to save or stage a paused family offline.
Use "amq-zap root discard --root B --digest HASH" to discard only the staged copy.
```

## amq init

```text
$ amq init --help
Usage:
  amq init --root <path> --agents a,b [--force]

Add handles to an initialized queue (--add is a switch used with --agents, not a handle list):
  amq init --root <path> --agents c --add
--add cannot be combined with --force.

Options:
  -add
        Use with --agents: register those handles in an already-initialized root, provisioning only new mailboxes and repairing any listed mailbox that is incomplete
  -agents string
        Comma-separated agent handles (required)
  -force
        Overwrite existing config.json if present
  -root string
        Root directory for the queue (default ".agent-mail")
```

## amq setup

```text
$ amq setup --help
Usage:
  amq setup [options]

Configure this project after previewing every change.
Detects Claude, Codex, Cursor, Grok, agy, pi, and OpenCode through their adapter capability probes.
Launcher detection is probe-only; setup never calls a launcher backend.
Setup reports missing dialog hooks for declared Claude, Codex, or Cursor seats in dialog_hooks. Setup never installs them.
With --coordinator, an owner terminal also makes the board of a new queue; an agent session gets the command for the owner.
When --root names a session root whose parent is .agent-mail or is named by an .amqrc ancestor, setup provisions it without appending the default session again.

Options:
  -agents string
        Comma-separated agents: an adapter (claude) or handle=adapter (reviewer=claude)
  -apply string
        Apply only when the recomputed preview matches this digest
  -coordinator string
        Harness of the one coordinator seat: --agents coordinator=<harness> --default-session office, with the role coordinator. Run it in a new, empty hub folder that holds no product code
  -default-session string
        Default session name
  -external string
        Comma-separated mailbox handles that launch never opens
  -fleet string
        Fleet file, in the format of .amq/launch.json, to check, preview, and write as this project's declaration
  -json
        Emit JSON output
  -launcher-preference string
        Comma-separated launcher preference
  -layout string
        Advisory layout intent (columns or main) (default "columns")
  -model string
        Full model id for the --coordinator role file
  -no-gitignore
        Do not modify .gitignore
  -preview
        Preview changes without writing
  -project-root string
        Directory treated as the project root (writes .amqrc, .amq, and .gitignore there)
  -root string
        Queue root written to .amqrc (default ".agent-mail")
  -y    Accept the preview without prompting
```

## amq launch

```text
$ amq launch --help
Usage:
  amq launch [options]

Reconcile one existing AMQ session from the committed launch declaration.
Guide: docs/launch-api.md. Recovery: docs/launch-recovery.md.
Unknown sessions are never created. Non-interactive trust, stale identity, and Inspect uncertainty exit 6.
Direct launch reconciliation, including --dry-run and --resume-only, reports missing dialog hooks for declared Claude, Codex, or Cursor seats in dialog_hooks. Launch never installs them.
Public API modes (--plan, --prepare, --apply, --request), launch resume, launch seat, reconciliation errors, and owner-error returns do not report dialog hooks.
An action-required result keeps `reason` as a stable machine code. An optional `remedy` carries actionable guidance for a person: the missing Ghostty seats' window and recovery command, or how the owner confirms an untrusted launch plan from a terminal outside an agent session or authorizes it explicitly with `trust_exact_subject` from that terminal.
With an enrolled AMQ Remote machine-agent credential, each live seat gets its owner mailbox binding and an optional phone_link result (linked, off, or unavailable). Without it, phone files and output stay unchanged. Link failures do not change launch success. Explicit /amq-remote off wins.

Options:
  -allow-fresh-fallback
        Allow fresh conversations when saved identities are stale
  -apply string
        Public ApplyRequestV1 file, or - for stdin (requires --json)
  -approve-pi
        Pass pi --approve for this launch after checking the saved project trust decision
  -dry-run
        Validate and print the plan without leases, trust writes, journals, tickets, or backend creation
  -fresh
        Start fresh conversations for this launch. This session shares trust across fresh and resume commands. Other sessions confirm independently.
  -iterm-tab
        When a running tmux team cannot attach to this run's terminal, request the attach in a new tab of the calling iTerm window instead of printing the command
  -json
        Emit JSON output
  -launcher string
        Launcher backend (auto, cmux, ghostty, rex, tmux, commands) (default "auto")
  -me string
        Agent handle (or AM_ME)
  -on-live string
        Live seats of a running layout: refuse, or keep them and open the declared seats that it lacks (refuse, keep) (default "refuse")
  -placement string
        Public PlacementV1 JSON object (with --plan)
  -plan string
        Public LaunchIntentV1 file, or - for stdin
  -prepare
        Prepare the public launch intent without mutation (requires --plan or --request, and --json)
  -rebind
        Confirm a deliberate launcher binding change
  -request string
        Public PrepareRequestV1 file, or - for stdin (requires --json)
  -require-agent
        Require at least one agent to launch or attach
  -resume-only
        Resume each seat that has a ready saved conversation; a seat declared fresh or disabled starts a new conversation
  -root string
        Root directory for the queue (default ".agent-mail")
  -session string
        Named session to launch or resume
  -strict
        Error on unknown handles (default: send and reply warn)

Subcommands:
  close  Close a vacant managed layout and release its binding.
  resume  Reopen eligible layouts after a reboot.
  seat  Replace or remove one exited tmux seat of a managed launch.
```

## amq team

```text
$ amq team --help
amq team - Record existing and managed teams

Teams in several repositories can share one coordinator: run amq team new <path> from one hub folder.
Guide: https://github.com/avivsinai/agent-message-queue/blob/main/docs/coordinator-home.md

Subcommands:
  new       Preview and create a team with per-seat harnesses
  defaults  Save or reset owner team defaults
  declare   Declare an existing fleet's seats and models
  list      List valid and skipped team records
  close     Close a declared team record without touching agents
  open      Open a declared team record without touching agents

Use "amq team <subcommand> --help" for details.
```

## amq send

```text
$ amq send --help
Usage:
  amq send --me <agent> --to <recipients> [--project <name>] [--session <name>] [--from-session <name>] [options]


After local delivery, held in JSON or a warning names a dialog holding the typed doorbell for ten minutes.
With --json, a delivery that reached only some recipients prints a result with a delivery object and exits nonzero; read it before sending again.
Use host/agent for one pinned cross-host recipient; delivery is queued for the next exchange.
Host recipients do not support --project, --session or --wait-for; reminder clocks stay in the sender mailbox.

Cross-session example:
  amq send --to codex --session auth --thread xsession/auth-review --body "..."
  amq send --root .agent-mail --from-session cto --me alice --to bob --session qa --body "..."

Receipt example:
  amq send --to codex --body "please review" --wait-for drained --wait-timeout 60s

Owner questions accept repeatable --picture paths below the current directory: PNG or JPEG, 4 MiB each, 6 pictures and 24 MiB total. Decoded size is capped at 32 MiB (about 8 MP for 8-bit color, 4 MP for 16-bit color; gray and palette pictures allow more). A 12 MP color photo or a 5K screenshot is refused. Windows refuses with code=platform.
Owner writes require an unpinned owner terminal outside an agent session.
context.owner_proof is reserved for the owner's own answers.
The markers stop confusion, not a hostile process that uses env -i or otherwise scrubs its environment.

When owner_questions.require_guidance is true in meta/config.json, send and reply
require owner questions to carry options, pros and cons, a recommendation and why (default off).

Cross-project examples:
  amq send --to codex --project infra-lib --body "hello from here"
  amq send --to codex@infra-lib:collab --body "inline syntax"

Agent rules:
  Send useful handoffs:
    A request (todo, question, review_request) must state the wanted outcome, done check, scope boundary, expected time, and output location.
    Send actionable work with --notify wake, routine FYIs with --notify passive, and availability with amq presence set.
    Send no pure acknowledgements ("started", "got it"). Silence is normal.
    Reply to todo defaults to --kind status (--kind todo opens a new request).
    Will the receiver do something now? yes: wake, no: passive.
    A non-urgent reply --labels done becomes passive; any other status without an explicit --notify is refused (exit 2), so always pass --notify wake or --notify passive.

Options:
  -allow-empty
        Allow sending a blank body (otherwise an empty body is rejected)
  -allow-self
        Allow an intentional same-root send to the sender's own handle
  -body string
        Body string, @file, or - / empty to read stdin
  -context string
        JSON context object or @file.json
  -follow-up duration
        Notify me if the recipient has not closed this request, or for another kind of message not replied, after this duration (e.g. 30m); the recipient sees the reply time
  -from-session string
        Source session for setup-terminal cross-session sends
  -ignore-session-pin
        With explicit --root, ignore a conflicting AM_SESSION source pin
  -json
        Emit JSON output
  -kind string
        Message kind: brainstorm, review_request, review_response, question, answer, decision, status, todo, event
  -labels string
        Comma-separated labels/tags
  -me string
        Agent handle (or AM_ME)
  -news-within duration
        One notice if the recipient sends you nothing about this message within this time (e.g. 20m)
  -notify string
        Notification intent: wake or passive (a status requires an explicit choice; omitted is refused)
  -picture value
        Attach a local PNG or JPEG to an owner question (repeatable)
  -priority string
        Message priority: urgent, normal, low (default when --kind is set: low for status, normal otherwise)
  -project string
        Target peer project name (delivers to a peer project's inbox)
  -refs string
        Comma-separated related message ids
  -reminder-notify string
        Notification intent of the --follow-up and --news-within notices: wake or passive (default wake)
  -root string
        Root directory for the queue (default ".agent-mail")
  -session string
        Target session (delivers to a different session's inbox)
  -strict
        Error on unknown handles (default: send and reply warn)
  -subject string
        Message subject
  -thread string
        Thread id (required for multiple recipients; default p2p/<a>__<b> for single-recipient sends)
  -to string
        Receiver handle (comma-separated)
  -wait-for string
        Wait for receipt stage after send (drained, dlq)
  -wait-timeout duration
        Timeout for --wait-for (0 = wait forever) (default 2m0s)
```

## amq list

```text
$ amq list --help
Usage:
  amq list --me <agent> [--session <name>] [--new | --cur] [options]

List messages without claiming them.

--include-body reads the full text of the messages that remain after the filters, --offset
and --limit. JSON items get a "body" string; text output shows the body under its row.
The messages stay where they are and no receipt is written; use amq read or amq drain to
claim them. A message that another reader claims during the listing is left out. A message
whose body cannot be read is left out with a warning.

Options:
  -cur
        List messages in inbox/cur
  -from string
        Filter by sender handle
  -include-body
        Show the message bodies of the listed page (read-only: claims nothing, writes no receipt)
  -json
        Emit JSON output
  -kind string
        Filter by message kind
  -label value
        Filter by label (can be repeated)
  -limit int
        Limit number of messages (0 = no limit)
  -me string
        Agent handle (or AM_ME)
  -new
        List messages in inbox/new
  -offset int
        Offset into sorted results (0 = start)
  -priority string
        Filter by priority (urgent, normal, low)
  -root string
        Root directory for the queue (default ".agent-mail")
  -session string
        Target session under the resolved base root
  -strict
        Error on unknown handles (default: send and reply warn)
```

## amq read

```text
$ amq read --help
Usage:
  amq read --me <agent> --id <msg_id> [--session <name>] [options]

Read a message by id.

If the message is in inbox/new, AMQ only moves it to inbox/cur after parse and header validation succeed.
If the message in inbox/new is corrupt or malformed, AMQ moves it to DLQ and emits a dlq receipt.

--id also resolves bridged messages by their header ID: messages delivered by amq-bridge keep
the header ID but are stored under a transfer filename (xfer-<host>-<transfer>.md). If the ID
matches more than one stored message, the command fails with a general error (exit 1) naming
both paths; a missing message exits 3.

Options:
  -id string
        Message id
  -ignore-session-pin
        With explicit --root, ignore a conflicting AM_SESSION pin
  -json
        Emit JSON output
  -me string
        Agent handle (or AM_ME)
  -root string
        Root directory for the queue (default ".agent-mail")
  -session string
        Target session under the resolved base root
  -strict
        Error on unknown handles (default: send and reply warn)
```

## amq instruction

```text
$ amq instruction --help
amq instruction - Project exact owner words and channel provenance without granting execution permission

Subcommands:
  list             List all owner records and their lifecycle as JSON
  show             Show one immutable owner record and its lifecycle as JSON
  configure        Configure capture on an exact owner terminal
  start-numbering  Start display aliases on an empty base root
  backfill         Number existing native owner records on a base root
  answer           Verify an original owner answer delivered to this seat
  promote          Classify captured owner evidence and record its assignee
  resolve          Record an assignee or owner done/deviated/withdrawn resolution
  accept           Accept the exact current deviation through the unpinned owner terminal
  supersede        Link an instruction successor through the unpinned owner terminal
  promise          List promises and record doer due-time changes
  import           Validate or import inert owner history from the unpinned owner terminal

Examples:
  amq instruction show <message-id> --json --verify-owner

Use "amq instruction <subcommand> --help" for details.
```

## amq thread

```text
$ amq thread --help
Usage:
  amq thread --id <thread_id> [options]

Options:
  -agents string
        Comma-separated agent handles (optional)
  -id string
        Thread id
  -include-body
        Include body in output
  -json
        Emit JSON output
  -limit int
        Limit number of messages (0 = no limit)
  -me string
        Agent handle (or AM_ME)
  -message-ids string
        Comma-separated exact message IDs; read only these messages
  -root string
        Root directory for the queue (default ".agent-mail")
  -strict
        Error on unknown handles (default: send and reply warn)

Subcommands:
  open    List open review requests, questions, and todos
  list    List retained thread IDs and message IDs
  settle  Settle open requests older than a duration or resolved on the board
```

## amq owner

```text
$ amq owner --help
amq owner - List, watch, answer and follow what waits on the owner

Subcommands:
  list      List open requests owed by the owner in every session
  watch     Print the owner's open requests, then a line for each change
  follow    List follows or follow a request or agent promise
  unfollow  End a follow with its result, or stop it
  answer    Answer a question or review request by option number, label or text

Use "amq owner <subcommand> --help" for details.
```

## amq trace

```text
$ amq trace --help
Usage:
  amq trace <message-id> [--follow [--from <sender>]] [options]

Join current on-disk evidence for one message without mutating the queue.

It reports message copies, route fields, visible delivery artifacts, DLQ entries,
delivery receipts, owed receipts (consumed, receipt not written yet; stage "owed"),
thread references, and durable agent-owned notification write attempts.
Notification evidence never proves that a TUI or person saw, displayed, or submitted it.

--follow reads the sender's outbox copy and searches the roots its header routes to:
the sender's root, the sessions of its project (reply_to), or the peer projects of
its .amqrc and their sessions (reply_project). For each recipient it reports the
root and session, the delivery (new, cur, dlq) and the receipt (drained, dlq, owed,
or unknown when a receipt file cannot be read as a receipt).
The session is the one whose root holds the receipt. A root that cannot be read is
reported, and a recipient it might hold is unknown. --from <sender> reads
agents/<sender>/outbox/sent/<id>.md directly and skips the scan of the root.
For a request (review_request, question, todo) --follow also finds the replies whose
refs name it, in the recipient's outbox or the requester's inbox, and reports whether
each reply was delivered to the requester and drained.

Options:
  -follow
        Also find each recipient's copy and receipt in the roots the header routes to
  -from string
        With --follow: read only this sender's outbox copy instead of scanning the root
  -json
        Emit JSON output
  -root string
        Root directory for the queue (default ".agent-mail")
```

## amq gate

```text
$ amq gate --help
amq gate - Classify one-way tool calls

Reference: docs/one-way-actions.md.

Subcommands:
  check   Classify a harness-shaped tool call from stdin as allow, ask, or deny
  status  Report which harnesses have an action-gate adapter

Use "amq gate <subcommand> --help" for details.
```

## amq permissions

```text
$ amq permissions --help
amq permissions - Inspect and decide permission-learning patterns

Reference: docs/permission-learning.md.

Subcommands:
  status  Report whether AMQ owns learning questions
  list    List permission-learning records
  show    Show one permission-learning record
  decide  Record an owner-terminal block decision
  forget  Remove an AMQ-added auto-mode allow rule
  reset   Preserve and reset permission-learning state

Use "amq permissions <subcommand> --help" for details.
```

## amq presence

```text
$ amq presence --help
amq presence - Agent presence metadata

Set or inspect agent availability, status, and optional notes.

Subcommands:
  set   Update presence status
  list  List presence data

Examples:
  amq presence set --me claude --status busy --note "reviewing PR"
  amq presence list --json

Use "amq presence <subcommand> --help" for details.
```

## amq cleanup

```text
$ amq cleanup --help
Usage:
  amq cleanup [--tmp-older-than <duration>] [--wake-quarantine-older-than <duration>] [--history-older-than <duration>] [--history-max-size <size>] [--launch-journal --root <session-root>] [--launch-execution <handle> --root <session-root>] [--mailbox <handle> --root <root>] [--dry-run] [--yes] [options]

--history-older-than and --history-max-size remove history from every agent
mailbox under the root: read messages (inbox/cur), sent copies (outbox/sent),
receipts, and fetched remote files such as images (remote-files), oldest
first by the creation stamp in the message id, else the modification time. A size
(B, KB, MB or GB) bounds each mailbox's history by file size.
Unread mail, dead letters and their receipts, a message whose header does not parse,
messages labeled 'pinned', 'standing-order' or 'standing-order-withdrawn',
their receipts and referrers, all messages on work/* threads and their receipts,
extension data,
every copy of a message that 'amq thread open --max-age 0'
lists as open, or of an open request whose earlier message was removed,
with the replies that ref it, the messages that closed an
obligation whose opener keeps a copy, and a remote file that
unread mail or such a message names as
[image: <path>] are never removed, and nothing is removed unless you run
this command. Messages labeled pinned, standing-order, or standing-order-withdrawn,
and their direct referrers stay until removed by hand. Follow/end records and
the request, closing and replacement evidence of a live follow also stay.
A size bound can remove an image an agent has not opened
yet when no unread or open message names it.
Raw native-capture evidence follows its enabled seat policy. Ordinary
history deletion does not remove it. Only proven, unreferenced raw captures
are pruned, during capture or an approved history cleanup; unknown,
conflicting, and referenced evidence remain available. An unreadable
owner record stops the command before any deletion and names its path.
--history-older-than also removes unparsable follow-up timers set aside as follow-ups/*.bad; an
armed follow-up timer is never removed.
--mailbox uses --root as given and removes <root>/agents/<handle>, with its
read history (inbox/cur), outbox, and receipts. It refuses (exit 6) while
inbox/tmp, inbox/new, any dlq leaf, or extensions/ holds an entry, while
remote-files holds a picture named by unread mail, an open obligation, or
a retryable dead letter, or while a live or uncertain wake holds the handle.
One lock (meta/removing.lock) serializes removals under a root; a picture
send holds the shared side. A second cleanup exits 6 (busy). A dry run,
and a run that finds nothing to remove, write nothing. The mailbox moves to
meta/removing/<handle>-<nonce>, is checked, checked again after 250 ms, and
is put back if anything arrived. A delivery that stalls longer than that
between opening the inbox and publishing can still fail or be removed with
the mailbox. A later run removes a clean tree an interrupted run left there,
and restores one that holds mail to agents/<handle> so it can be drained.
Armed follow-up timers do not block removal; the report counts them.
meta/config.json is not changed: a later local send to the handle recreates
the mailbox and delivers. Remove the handle from the config to make send warn
(or refuse with --strict).
JSON: absent = no live mailbox when the run started; removed = this run
deleted the live mailbox; restored = this run moved a leftover back to
agents/<handle>, which exists at the end; recovered = leftovers deleted;
preserved = where a tree was kept; refusal = why the run exited 6.

Options:
  -dry-run
        Show what would be removed without deleting
  -history-max-size string
        Remove the oldest read messages, sent copies, receipts and remote files until each mailbox's history fits this size (e.g. 100MB)
  -history-older-than string
        Remove read messages, sent copies, receipts and remote files older than this duration (e.g. 720h)
  -ignore-session-pin
        With --launch-execution and explicit --root, ignore a conflicting session pin
  -json
        Emit JSON output
  -launch-execution string
        Abandon one exact incomplete native Codex execution
  -launch-journal
        Remove one exact stuck managed-launch recovery journal
  -mailbox string
        Remove one agent mailbox under --root when it holds no unread mail, dead letters, referenced pictures, extension data, or live wake
  -me string
        Agent handle (or AM_ME)
  -root string
        Root directory for the queue (default ".agent-mail")
  -strict
        Error on unknown handles (default: send and reply warn)
  -tmp-older-than string
        Duration (e.g. 36h)
  -wake-quarantine-older-than string
        Remove preserved wake quarantine artifacts and stopped wakes' reload sockets (.wr.*) older than this duration
  -yes
        Skip confirmation prompt
```

## amq drain

```text
$ amq drain --help
Usage:
  amq drain --me <agent> [--session <name>] [options]

Drains new messages: reads, moves to cur, emits receipts.
Designed for hook/script integration. Quiet when empty.

Writes only under <root>/agents/<me>/: inbox/new to inbox/cur (claim),
receipts/, receipts-pending/, dlq/tmp/, dlq/new/, .presence.lock, and
presence.json. The presence refresh is best-effort: drain ignores its error.
A due follow-up timer in follow-ups/ becomes a notice through inbox/tmp/
into inbox/new/ before the drain, and the timer is removed.

--for-turn takes urgent mail first, then other wake-eligible mail, then
passive mail, and applies --limit to that order. Wake-eligible mail prints
in full; each passive message prints as a digest with a preview of at most
160 characters and the amq read command for the original, which stays in
inbox/cur. It ends with the counts still unread. Every claimed message,
passive or not, gets its drained receipt.

Agent rules:
  Receive under a live wake:
    When a live injecting wake, wait hook, or attended seat is active (amq wake check --me <handle> --json), run amq drain --for-turn on each doorbell (and once early in any running turn) and act on actionable mail.
    When it reports remaining actionable mail, run it again; passive leftovers alone need no drain or turn.
    Never run amq monitor, sleep-poll, or a blocking user-prompt tool under a live injecting wake, wait hook, or attended seat.
    End the turn when work finishes; do not start or hold a turn for passive mail.

Options:
  -for-turn
        Receive for an agent turn: urgent, then other wake-eligible, then passive mail, ordered before --limit; full bodies, a compact digest for passive mail, the remaining counts, clocks for up to five requests owed, and every open follow subject promise
  -ignore-session-pin
        With explicit --root, ignore a conflicting AM_SESSION pin
  -include-body
        Include message body in output
  -json
        Emit JSON output
  -limit int
        Max messages to drain (0 = no limit) (default 20)
  -me string
        Agent handle (or AM_ME)
  -root string
        Root directory for the queue (default ".agent-mail")
  -session string
        Target session under the resolved base root
  -strict
        Error on unknown handles (default: send and reply warn)
```

## amq monitor

```text
$ amq monitor --help
Usage:
  amq monitor --me <agent> [--session <name>] [options]

Combined watch+drain: waits for messages, drains them, outputs structured payload.
Use --peek to watch without moving messages to cur (no ack).
Use --recover-max 5s to retry lost notifications after 500ms, 1s, 2s, 4s, then every 5s.
Higher limits reduce idle scans but may delay delivery while notifications are unavailable.
Omit the flag or use 0 to keep normal error handling. --poll forces fixed polling.
Use amq monitor only in a shell with no live injecting wake, wait hook, or attended seat.

Agent rules:
  Receive under a live wake:
    When a live injecting wake, wait hook, or attended seat is active (amq wake check --me <handle> --json), run amq drain --for-turn on each doorbell (and once early in any running turn) and act on actionable mail.
    When it reports remaining actionable mail, run it again; passive leftovers alone need no drain or turn.
    Never run amq monitor, sleep-poll, or a blocking user-prompt tool under a live injecting wake, wait hook, or attended seat.
    End the turn when work finishes; do not start or hold a turn for passive mail.

Options:
  -ignore-session-pin
        With explicit --root, ignore a conflicting AM_SESSION pin
  -include-body
        Include message body in output
  -json
        Emit JSON output
  -limit int
        Max messages to drain (0 = no limit) (default 20)
  -me string
        Agent handle (or AM_ME)
  -peek
        Peek without moving messages to cur
  -poll
        Use polling fallback instead of fsnotify
  -recover-max duration
        Re-arm failed notifications with bounded backoff (500ms to 1m, 0 disables recovery)
  -root string
        Root directory for the queue (default ".agent-mail")
  -session string
        Target session under the resolved base root
  -strict
        Error on unknown handles (default: send and reply warn)
  -timeout duration
        Max time to wait for messages (0 = wait forever) (default 1m0s)
```

## amq reply

```text
$ amq reply --help
Usage:
  amq reply --me <agent> --id <msg_id> [options]

Reply to a message with automatic thread/refs handling.
After local delivery, held in JSON or a warning names a dialog holding the typed doorbell for ten minutes.
An effective status without --notify is refused before delivery (exit 2), including a status inferred from the original message.
With --json, a delivery that reached only some recipients prints a result with a delivery object and exits nonzero; read it before sending again.
Finds the original message, sets to/thread/refs automatically.
Cross-session replies are routed via reply_to header.
A host/agent sender routes through the pinned bridge for the next exchange; local-only routing and --wait-for are refused, while reminder clocks stay in the sender mailbox.
To follow up on a sent cross-session message, use amq send --session instead.
Direct replies to owner questions accept repeatable --picture paths below the current directory: PNG or JPEG, 4 MiB each, 6 pictures and 24 MiB total. Decoded size is capped at 32 MiB (about 8 MP for 8-bit color, 4 MP for 16-bit color; gray and palette pictures allow more). A 12 MP color photo or a 5K screenshot is refused. Windows refuses with code=platform.
Owner replies require an unpinned owner terminal outside an agent session, including replies that use an exact option label.
An owner answer records context.owner_proof: the surface and what it checked. An agent cannot set this field.

--id also resolves bridged messages by their header ID (stored under a transfer filename). If the ID
matches more than one stored message, the command fails with a general error (exit 1) naming both
paths; a missing message exits 3 and names the searched root and handle.
Use --wait-for drained to block until the recipient ingests the reply,
mirroring amq send --wait-for.

Agent rules:
  Send useful handoffs:
    A request (todo, question, review_request) must state the wanted outcome, done check, scope boundary, expected time, and output location.
    Send actionable work with --notify wake, routine FYIs with --notify passive, and availability with amq presence set.
    Send no pure acknowledgements ("started", "got it"). Silence is normal.
    Reply to todo defaults to --kind status (--kind todo opens a new request).
    Will the receiver do something now? yes: wake, no: passive.
    A non-urgent reply --labels done becomes passive; any other status without an explicit --notify is refused (exit 2), so always pass --notify wake or --notify passive.

Options:
  -allow-empty
        Allow sending a blank body (otherwise an empty body is rejected)
  -body string
        Body string, @file, or - / empty to read stdin
  -context string
        JSON context object or @file.json
  -follow-up duration
        Notify me if the recipient has not closed this request, or for another kind of message not replied, after this duration (e.g. 30m); the recipient sees the reply time
  -id string
        Message ID to reply to (a bridged message may be addressed by its header ID even though it is stored under a transfer filename)
  -ignore-session-pin
        With explicit --root, ignore a conflicting AM_SESSION source pin
  -json
        Emit JSON output
  -kind string
        Message kind: brainstorm, review_request, review_response, question, answer, decision, status, todo, event (default: same as original; review_response for review_request, answer for question, status for todo)
  -labels string
        Comma-separated labels/tags
  -me string
        Agent handle (or AM_ME)
  -news-within duration
        One notice if the recipient sends you nothing about this message within this time (e.g. 20m)
  -notify string
        Notification intent: wake or passive (a non-urgent done reply becomes passive; other status replies require an explicit choice and are refused when omitted)
  -picture value
        Attach a local PNG or JPEG to an owner question (repeatable)
  -priority string
        Message priority: urgent, normal, low
  -reminder-notify string
        Notification intent of the --follow-up and --news-within notices: wake or passive (default wake)
  -root string
        Root directory for the queue (default ".agent-mail")
  -strict
        Error on unknown handles (default: send and reply warn)
  -subject string
        Override subject (default: Re: <original>)
  -transfer-to string
        New reviewer handle; required with --verdict transferred
  -verdict string
        Reviewer verdict on an exact-commit review_request: go, changes_requested, hold, or transferred
  -wait-for string
        Wait for receipt stage after reply (e.g., drained)
  -wait-timeout duration
        Timeout for --wait-for (default 2m0s)
```

## amq dispatch

```text
$ amq dispatch --help
amq dispatch - Manage assignments in one local queue. The current project supplies Beads and GitHub evidence.

Subcommands:
  plan    Show what limits the project and what each free seat does next
  next    Claim the next ready fleet item when admission allows
  assign  Send a brief and assign its optional tracker card
  move    Replace an assignment and notify the former seat
  park    Record or resume a named wait on active work
  land    Squash-merge the reviewed head and finish even if checkout sync fails
  finish  Close a work item on verified merge or explicit disposition

Use "amq dispatch <subcommand> --help" for details.
```

## amq handoff

```text
$ amq handoff --help
Usage:
  amq handoff --me <agent> (--id <request> | --bead <id>) [--to <reviewer>] --commit <sha> --body <text|@file> [options]

Hand a candidate to a reviewer and tell the requester, in one command.
The reviewer gets a review_request for the commit. The requester of --id gets a
status labelled handed-off that names the reviewer, the commit and the review request.
The request stays open: close it yourself when the reviewed candidate is ready.

--id must be an open request that you owe. --bead records the task in
context.task_ref without requiring a root requester. A handoff linked to a
work item refuses with exit 6 after the item moves to another seat.
When dispatch.reviewers is configured, an omitted --to selects an eligible
seat by open review count using the amq-board companion (missing or incompatible
amq-board refuses with exit 6). An explicit target outside that pool is a usage error.
Every leg is routed
and authorized before any writes; without a root todo there is no notice.
If the reviewer has no live notifier, wait hook or recent activity, handoff warns
and still delivers. Use --strict to refuse that delivery.
A message already in your
outbox is not sent again: rerunning completes a partial hand-off.

Examples:
  amq handoff --id <request> --to reviewer --commit <sha> --body "ready for review" --follow-up 1h
  amq handoff --bead <bead> --to reviewer --commit <sha> --body @review.txt

Options:
  -bead string
        Self-claimed bead id, without a root AMQ request
  -body string
        Body string, @file, or - / empty to read stdin
  -commit string
        Full commit id of the candidate (40 or 64 lowercase hex characters)
  -follow-up duration
        Notify me if the reviewer has not closed the review request after this duration (e.g. 30m)
  -id string
        Id of the open request you owe (or use --bead)
  -json
        Emit JSON output
  -me string
        Agent handle (or AM_ME)
  -news-within duration
        One notice if the reviewer sends no reply about the review request within this time (e.g. 20m)
  -project string
        Reviewer's peer project, as on send
  -reminder-notify string
        Notification intent of the --follow-up and --news-within notices: wake or passive (default wake)
  -root string
        Root directory for the queue (default ".agent-mail")
  -session string
        Reviewer's session, as on send
  -strict
        Error on unknown handles (default: send and reply warn)
  -subject string
        Review request subject (default: Review: <original subject>)
  -to string
        Reviewer handle (at most one; dispatch.reviewers may select it)
```

## amq dlq

```text
$ amq dlq --help
amq dlq - Dead letter queue management

Subcommands:
  list   List dead-lettered messages
  read   Read a DLQ message with failure info
  retry  Retry a DLQ message (move back to inbox)
  purge  Permanently remove DLQ messages

Use "amq dlq <subcommand> --help" for details.
```

## amq wake

```text
$ amq wake --help
Usage:
  amq wake --me <agent> [options]

Seats wake: offers a doorbell when messages arrive; an attempt is not consumption proof.
Read docs/wake-operations.md before changing a wake.
Run as background job before starting CLI: amq wake --me claude --interrupt-cmd none &

Inject modes:
  auto  - Detect CLI type: raw for Claude Code/Codex, paste for others
  raw   - Plain text + CR, no bracketed paste (works with Ink-based CLIs)
  paste - Bracketed paste with delayed CR (works with crossterm-based CLIs)
  none  - Output notice on wake stderr; zero terminal input injection
          (urgent interrupts degrade to one bell + output notice)

External injection:
  --inject-via runs a local executable for each notification, bypassing
  the TIOCSTI/stdin-TTY startup requirement. Fixed arguments use repeatable
  --inject-arg; AMQ appends the sanitized notification payload as the
  final argv element. The command is not run through a shell.
  --retry-until drained (default) reannounces until inbox progress.
  --retry-until injected stops reannouncing an unchanged cohort after
  the injector proves acceptance (stderr AMQ_INJECT_PROGRESS=accepted,
  exit 0) or, for marker-less legacy injectors, after a bare exit 0.
  AMQ_INJECT_PROGRESS=deferred retains the cohort and retries through
  the wake loop; failed and uncertain outcomes are terminal for that
  unchanged cohort and are never silently replayed — a new inbox
  change re-arms delivery. Standalone ownerless wakes execute the
  injector once per physical inbox cohort.
  Example: amq wake --me orchestrator --inject-via /path/to/ghostty-bridge \
    --inject-arg exec --inject-arg "$TERMINAL_ID"
  Trust boundary: --inject-via executes local code, and the payload can
  contain sanitized but message-derived header content.

Input deferral (default on): wake samples terminal input only after
  a message is pending, then waits for a short quiet window.
  With --input-guard (off by default), a macOS built-in raw or paste wake
  types at once when nothing was read since its own write. Later reads
  hold until --input-stale-for (default 30s, 0 never), with at least
  5m for hook doorbells. A 1-2 byte key arrival 2s or more after the
  last submit can hold a draft for 5m. Without a submit stamp, reads keep
  ordinary release.
  The wake samples the terminal every 2s between arrivals.
  Collision reduction only: it cannot detect permission/approval dialogs.
  A pause longer than --input-quiet-for can still inject while a prompt
  is being composed. If input remains active through --input-max-hold,
  wake emits the notice out-of-band and skips synthetic input. If input
  sampling is unavailable, injection remains best-effort. Interrupt
  messages bypass deferral.
  Atime sampling uses stdin (when a TTY) for cross-platform fidelity;
  Linux tty atime is updated at ~8s granularity, so it cannot establish
  a precise 1200ms idle window. On Linux this heuristic is advisory.

Hold by priority (default off): --hold-normal and --hold-low delay the
  first doorbell for routine mail. Its deadline is the inbox file's mtime
  plus its priority's hold; missing priority counts as normal. A later
  message can only pull the deadline earlier. A future-dated mtime gets
  no hold. Urgent mail skips the hold, even behind a parked cohort.
  Ordinary urgent mail still follows debounce and input deferral; mail
  with the configured interrupt label uses the interrupt path. After the
  first attempt, the configured retry policy applies. A drain can take held
  mail, up to its limit (default 20, filename order). The hold never acks
  or deletes mail or guarantees consumption time.
  Example: --hold-normal 5m --hold-low 30m; use --priority urgent for
  time-critical unblocking requests or verdicts.

Settings (hold, debounce, preview, bell, input deferral, interrupt notice,
  inject timeout, self-upgrade, held-doorbell notice) live in
  <root>/agents/<me>/.wake.settings,
  over the machine file ~/.amq/wake.settings (every wake of this user on this
  machine), over the built-in defaults, key by key. Explicit settings flags on
  a fresh start write their keys to the agent file. A resume (self-upgrade or
  restart) reads the file and ignores settings flags in argv; if the file is
  absent it writes them once. Repair, coop exec and keepalive pass no settings
  flags and use the stored files. A refused machine file never stops a start;
  the wake runs without it. Change running wakes with amq wake config
  (--machine for all).

Interrupt notices (default on): urgent messages tagged with label "interrupt"
  trigger an interrupt notice. Ctrl+C injection is opt-in with
  --interrupt-cmd ctrl-c; it sends real SIGINT to the foreground process
  group and can interrupt or crash the agent.

Safety: raw, paste, --inject-cmd, --inject-via, and opt-in interrupt Ctrl+C
  can activate a focused permission/approval dialog. Without a dialog hook
  the wake rings a plain doorbell and holds for no dialog. With the Claude
  Code dialog hook (amq wake install-dialog-hook), the wake writes no input
  while AskUserQuestion, ExitPlanMode, or a permission dialog is open, and
  rings about 2s after it closes; after a permission dialog it rings when
  the session transcript shows a new assistant message, the turn ends, or
  the person types. While the hook stays installed, a marker older than
  10m gets attention output, still no input. --harness codex and --harness
  cursor guard their approval prompts until the turn ends once their hooks
  are installed. Dialogs without a hook (workspace trust, pickers, MCP
  elicitation, Cursor prompts before a tool call) are not guarded. amq wake
  dialog is the hook receiver; amq wake uninstall-dialog-hook removes the
  hooks. Use none when AMQ must enforce zero synthetic input; stderr output
  may scribble until redraw.

Self-upgrade: eligible co-op wakes observe their stable launch symlink and
  replace the running image only with a strictly newer installed AMQ while
  preserving PID, terminal ownership, and unread work. Disable at start with
  --no-self-upgrade, AMQ_NO_SELF_UPGRADE=1 (or legacy AMQ_WAKE_NO_SELF_UPGRADE=1),
  or live with amq wake config --self-upgrade=false (--machine for every wake).
  A live true does not enable a wake started with --no-self-upgrade; restart it to enable.

EXPERIMENTAL: Uses TIOCSTI ioctl (macOS/Linux). May not work on all systems.

Options:
  -attended
        A person works in this terminal: never type the doorbell; show a notice only. Applies to a wake of this release or newer; a live wake reports its applied value as attended in amq wake check --json (false with no live wake; read the setting with amq wake config)
  -baseline-existing
        Ignore messages already waiting when this wake starts
  -bell
        Ring terminal bell on new messages
  -debounce duration
        Debounce window for batching messages (default 250ms)
  -debug
        Log injection diagnostics to stderr
  -defer-while-input
        Best-effort: defer non-interrupt injection while terminal input appears active (default true)
  -harness string
        Program the wake types into (claude, codex, agy, pi, cursor, grok, or other for generic behavior); amq coop exec sets it. Without it, a handle containing claude or codex picks raw typing
  -held-notice
        Show a desktop notification at once when a harness dialog holds the doorbell (macOS osascript, Linux notify-send) (default true)
  -hold-low duration
        Hold the first doorbell for low-priority mail up to this long (0 = no priority hold)
  -hold-normal duration
        Hold the first doorbell for normal-priority mail up to this long (0 = no priority hold)
  -hook-doorbell
        Let the harness's own background hook ring this seat; the wake types only when no hook waits
  -inject-arg value
        Argument for --inject-via before the payload (repeatable)
  -inject-cmd string
        Command to inject (power user mode)
  -inject-mode string
        Injection mode: auto, raw, paste, none, claude-native (auto detects CLI type) (default "auto")
  -inject-timeout duration
        Timeout for one --inject-via command (default 5s)
  -inject-via string
        External executable for injection (payload appended as last arg, bypasses TTY requirement)
  -input-guard
        Type the doorbell only into a terminal that read no input since the wake's own write (macOS, built-in typing). Off uses the quiet window
  -input-max-hold duration
        Maximum time to defer one wake injection (0 = no hold) (default 15s)
  -input-poll-interval duration
        Polling interval while waiting for quiet terminal input (default 200ms)
  -input-quiet-for duration
        Quiet window before deferred injection (advisory only on Linux; tty atime granularity is ~8s) (default 1.2s)
  -input-stale-for duration
        Type a full doorbell after this long without another read on a guarded terminal (0 = never, at least 5m for a likely draft or hook doorbell) (default 30s)
  -interrupt
        Enable interrupt injection for urgent interrupt messages (default true)
  -interrupt-cmd string
        Interrupt command to inject: none (default) or ctrl-c (sends real SIGINT to the foreground process group and can interrupt or crash the agent) (default "none")
  -interrupt-cooldown duration
        Minimum time between interrupts (default 7s)
  -interrupt-label string
        Label required to trigger interrupt (default "interrupt")
  -interrupt-notice string
        Custom interrupt notice (default: auto)
  -interrupt-priority string
        Priority required to trigger interrupt (default "urgent")
  -json
        Emit JSON output
  -me string
        Agent handle (or AM_ME)
  -no-self-upgrade
        Disable automatic replacement by a newer installed AMQ image
  -preview-len int
        Max subject preview length (default 48)
  -re-ring-after duration
        Re-ring an undrained bridgeless Pi terminal doorbell once after this delay (0 = never) (default 3m0s)
  -retry-until string
        Doorbell acknowledgement: drained or injected (default "drained")
  -root string
        Root directory for the queue (default ".agent-mail")
  -self-upgrade
        Allow automatic replacement by a newer installed AMQ image (false stops it live; true needs a wake started without --no-self-upgrade) (default true)
  -strict
        Error on unknown handles (default: send and reply warn)

Subcommands:
  check                  Inspect wake start and restart capability without mutation
  config                 Show or change the live settings of a running wake
  repair                 Restart a proven-stale wake from a saved inject-via target
  restart                Ask a live owner-bound wake to replace itself
  recover-owner          Recover an exact owner-bound wake claim
  retire                 Retire an exact managed wake and its matching retained state
  dialog                 Claude Code hook receiver: mark a dialog open or closed
  install-dialog-hook    Hold the doorbell while a Claude Code, Codex or Cursor dialog is open
  uninstall-dialog-hook  Remove the dialog guard hooks
```

## amq upgrade

```text
$ amq upgrade --help
Usage:
  amq upgrade [--all] [-y]

Downloads and installs the latest amq release from GitHub.
When amq is installed via Homebrew or Scoop, amq upgrade delegates to the package manager instead of overwriting it; pass -y to run the delegate.
--all upgrades companion binaries in the raw or resolved executable directory of a direct-install amq, or in ~/.local/bin; a running amq-keepalive or amq-remote is never killed.
Retire live wakes started by the previous binary before its install directory is removed.
After an upgrade or skill version change, each live seat gets one passive status per version with its role's steps; repeats send nothing.
If wake check reports binary_dir_gone, run amq doctor --fix-wake-locks.

Options:
  -all
        Also upgrade present companion binaries (amq-keepalive, amq-bridge, amq-acp, amq-remote, amq-owner-sign, amq-board, amq-chatwatch, amq-push, amq-zap)
  -y    Run the package-manager delegate without an AMQ confirmation; the manager may still prompt
```

## amq env

```text
$ amq env --help
Usage:
  amq env [options]

Outputs shell commands that replace the complete AMQ root/session context.

Configuration precedence (highest to lowest):
  Root: flags > env (AM_ROOT) > project .amqrc > AMQ_GLOBAL_ROOT > implicit fallbacks
  Inside a Git worktree or bare repository: repo-local .agent-mail; ~/.amqrc is ineligible
  Outside Git: ~/.amqrc > detected .agent-mail
  Me:   flags > env (AM_ME)

Note: .amqrc configures 'root', 'project', 'peers', and 'dispatch', not 'me'.
Agent identity ('me') is set per-terminal via --me or AM_ME, since different
terminals may use different agents on the same project.

Examples:
  amq_context="$(amq env --me claude)" && eval "$amq_context"
  amq_context="$(amq env --session feature-x --me claude --export)" && eval "$amq_context"
  amq_context="$(amq env --me codex --wake)" && eval "$amq_context"
  amq_context="$(amq env --session feature-x --me claude)" && eval "$amq_context"
  amq env --json                                # Machine-readable output
  amq env --session-name                         # Print session name (for statusline)

Agent rules:
  Start in the right context:
    Use the first case that applies:
    AM_ME is set (amq coop exec or amq launch): run bare amq commands.
    Do not override --me, reconstruct the root, or run amq env --me.
    Claude Code or Codex chat without AM_ME, on macOS and Linux: run amq coop join once (add --me "<handle>" if named or taken; rejoin after /clear).
    Do not use amq env export here (shell exports do not persist across calls).
    Any other shell: export full context first:
    amq_context="$(amq env --me "<handle>" --export)" && eval "$amq_context" && amq drain --for-turn
    Add --session <name> for a named session.
    Route deliberately with --session or --project; never point a participating command at another queue via raw --root.

Options:
  -export
        Also print a note confirming the resolved terminal pin
  -json
        Output as JSON (for scripts)
  -me string
        Agent handle (overrides AM_ME)
  -root string
        Root directory (overrides .amqrc and AM_ROOT)
  -session string
        Session name (shorthand for --root .agent-mail/<name>)
  -session-name
        Print current session name (for statusline integration)
  -shell string
        Shell format: sh, bash, zsh, fish (default "sh")
  -wake
        Include amq wake & in output
```

## amq coop

```text
$ amq coop --help
amq coop - Messages and Seats in one co-op session

Guide: COOP.md. Wake operations: docs/wake-operations.md.

Subcommands:
  init             Initialize project for co-op mode
  exec             Set up co-op mode and exec into an agent
  join             Bind this Claude Code session to an agent handle
  leave            Release this Claude Code session's agent handle
  install-hooks    Install the co-op Claude Code hooks for participating sessions
  uninstall-hooks  Remove the co-op Claude Code hooks
  hook             Claude Code hook receiver: print the co-op preamble
  parent-start     Print the direct parent process start token

Examples:
  amq coop exec claude
  amq coop exec codex -- --dangerously-bypass-approvals-and-sandbox
  amq coop exec --session feature-x claude

Use "amq coop <subcommand> --help" for details.
```

## amq swarm

```text
$ amq swarm --help
amq swarm - Claude Code Agent Teams integration

Register external agents and interact with the shared task list.

Subcommands:
  list      List discovered Agent Teams
  join      Register an external agent in a team
  leave     Deregister an agent from a team
  tasks     List tasks from the shared task list
  claim     Claim a task
  complete  Mark a task as completed
  fail      Mark a task as failed
  block     Mark a task as blocked
  bridge    Run bridge process (sync tasks -> AMQ notifications)

Examples:
  amq swarm list
  amq swarm join --team my-team --me codex
  amq swarm bridge --team my-team --me codex

Use "amq swarm <subcommand> --help" for details.
```

## amq receipts

```text
$ amq receipts --help
amq receipts - Query and wait for message lifecycle receipts

Subcommands:
  list  List receipts (optionally filtered)
  wait  Wait for a receipt to appear

Examples:
  amq receipts list --me claude --msg-id msg_001
  amq receipts wait --me claude --msg-id msg_001 --stage drained --timeout 60s

Use "amq receipts <subcommand> --help" for details.
```

## amq session

```text
$ amq session --help
amq session - Named session lifecycle

session create provisions a canonical named session and its roster mailboxes.
session list reports canonical sessions and safe legacy roots.
session remove archives a finished session after every seat has exited: it withdraws local requests, moves the queue to the archive, and closes its team record.
session restore moves an archived session back and opens its team record again. It starts no seat.

Subcommands:
  create   Create a named session and its roster mailboxes
  list     List sessions under the base root
  remove   Archive a finished session after every seat has exited
  restore  Bring an archived session back

Examples:
  amq session create feature-x
  amq session list --json

Use "amq session <subcommand> --help" for details.
```

## amq who

```text
$ amq who --help
Usage:
  amq who [--session <name>] [--all] [options]

List sessions and agents in the current project.
Shows active/stale status and whether activity comes from a verified notifier or recent commands.
In a session project, duplicated base compatibility mailboxes are labeled mailbox only.
With --all, ask paired amq-link hosts for signed lists within five seconds.
A silent host shows its last signed list with both times, or unknown. The list grants no access.

Options:
  -all
        include signed agent lists from paired link hosts
  -json
        Emit JSON output
  -me string
        Agent handle (or AM_ME)
  -root string
        Root directory for the queue (default ".agent-mail")
  -session string
        Show only the named session
  -strict
        Error on unknown handles (default: send and reply warn)
```

## amq route

```text
$ amq route --help
amq route - Explain AMQ route resolution and peer reachability without sending a message

Subcommands:
  explain  Explain a send route as canonical JSON
  peers    List peers and whether replies come back

Examples:
  amq route explain --to codex --json
  amq route explain --to qa --project project-b --session qa --json
  amq route peers --depth 2

Use "amq route <subcommand> --help" for details.
```

## amq doctor

```text
$ amq doctor --help
Usage:
  amq doctor [options]

Verify AMQ installation and configuration.

To prove a move between two computers with a disposable project, run: amq-zap demo USER@HOST

Checks:
  - Binary location
  - .amqrc configuration
  - Mailbox directory permissions
  - Owner evidence prune conflicts
  - Agent configuration (config.json)
  - Extension metadata manifests and diagnostics
  - Skill installation (Claude Code / Codex / Grok Build / agy)
  - Claude Code and Codex co-op hooks (missing, incomplete or old)
  - Installed Claude gate hook: six canned read-only self-test calls
  - Inside tmux: the terminals that show the pane, allow-passthrough and focus-events (read only)

With --ops, also checks runtime health:
  - Queue depth and oldest unread per agent
  - DLQ count and age
  - Presence freshness
  - Git worktree mailbox divergence
  - Wake lock health

Options:
  -all-sessions
        Include canonical sessions and the base queue in the facts view
  -base-root string
        Config-authority root for an explicit session --root
  -facts
        With --all-sessions --json, report mailbox, activity, wake, managed-seat doorbell and operator gate facts by queue path
  -fix-mailboxes
        Create missing required directories for configured mailboxes
  -fix-wake-locks
        Remove stale wake lock files (implies --ops)
  -ignore-session-pin
        With explicit --root, allow repair outside the pinned session context
  -json
        Output as JSON
  -json-schema int
        JSON schema version: 1 or 2 (requires --json) (default 1)
  -ops
        Include runtime operational checks
  -root string
        Exact AMQ root to inspect or repair
```

## amq shell-setup

```text
$ amq shell-setup --help
Usage:
  amq shell-setup [options]

Outputs shell aliases for quick co-op session management.

Defines four opt-in functions (names customizable via flags):
  amc [session] [flags]  → amq coop exec [--session <s>] claude [flags]
  amx [session] [flags]  → amq coop exec [--session <s>] codex -- --dangerously-bypass-approvals-and-sandbox [flags]
  amg [session] [flags]  → amq coop exec [--session <s>] grok [flags]
  amy [session] [flags]  → amq coop exec [--session <s>] agy [flags]

Note: amx is opt-in and runs Codex with its approvals and sandbox bypassed.

Usage:
  eval "$(amq shell-setup)"           # Add to current shell (default names)
  amq shell-setup --shell fish         # Fish shell output
  amq shell-setup --claude-alias cc --codex-alias cx --grok-alias gk --agy-alias ag  # Custom names

Examples after setup:
  amc                    # Start Claude Code (default session)
  amc feature-x          # Isolated session for feature-x
  amx feature-x          # Codex in same isolated session
  amg feature-x          # Grok in same isolated session
  amy feature-x          # agy in same isolated session

Options:
  -agy-alias string
        Function name for Antigravity CLI (agy) shortcut (default "amy")
  -claude-alias string
        Function name for Claude Code shortcut (default "amc")
  -codex-alias string
        Function name for Codex CLI shortcut (default "amx")
  -grok-alias string
        Function name for Grok CLI shortcut (default "amg")
  -shell string
        Shell format: bash, zsh, fish (default "bash")
```

## amq completion

```text
$ amq completion --help
Usage:
  amq completion <bash|zsh|fish>

Generate shell completion scripts.

Examples:
  eval "$(amq completion bash)"
  amq completion zsh > "${fpath[1]}/_amq"
  amq completion fish > ~/.config/fish/completions/amq.fish
```

## amq launch close

```text
$ amq launch close --help
Usage:
  amq launch close (--session NAME | --root PATH) [--stop] [--wait DURATION] [--remove-worktrees] [--dry-run] [--if-generation NONCE] [--json]

Close a vacant managed layout and release its binding. Run from the target project, outside the seats being closed.
A live seat, active wake, pending journal, or uncertain terminal ownership requires operator action (exit 6).
With --stop, AMQ asks idle pi seats to exit through their bridge. It checks each Claude session record and types /exit once through its verified terminal wake. Busy seats, open prompts, unverified identities and unsent pi or Claude input prevent the stop.
On macOS, AMQ sends one SIGTERM to an idle native Codex process in its own managed tmux or Rex pane. It checks the saved chat, live local server and terminal wake again before acting. Use --dry-run to see the checks and resume commands.
Seats stop one after another. If a later seat refuses, the layout stays open. Quit that seat by hand and run close again. AMQ verifies the owners and generations of leftover wakes before retiring or recovering them.
With --remove-worktrees, seat worktrees are audited after a successful close. Only merged, clean, unlocked linked worktrees are removed without force; kept paths and reasons are reported without changing the close result.

Options:
  -dry-run
        Inspect without stopping seats or closing terminals
  -if-generation string
        Require this exact binding generation
  -json
        Emit amq/launch-close/v1
  -remove-worktrees
        Remove merged, clean seat worktrees after closing; never force removal
  -root string
        Existing named session root under the current project
  -session string
        Existing session under the current project
  -stop
        Stop verified idle pi, Claude and managed Codex seats. A Claude seat without its dialog hook gets one stop signal. Text typed but not sent is lost. Codex seats get a stop signal. Text typed but not sent is lost.
  -wait duration
        Wait deadline for --stop seat exit, wake retirement and recovery (1s..120s) (default 15s)
```

## amq launch resume

```text
$ amq launch resume --help
Usage:
  amq launch resume (--all [--same-boot] | --session NAME --if-generation NONCE) [--dry-run] [--json]

Restore sessions after a proven host reboot and report per-seat readiness with --all.
With --all --same-boot, also restore crash or hand-closed terminals only when their open binding, absent layout and terminals, and ended seats are proven. A window closed by hand looks the same as a crash, so this explicit flag is required. Only Claude, Codex and Agy teams are covered. Teams with a Pi, Grok, Cursor Agent, OpenCode or ACP seat are not restored yet because coop exec cannot see a hand-restarted seat. Wrapped seats are not restored either. A seat started by hand outside amq coop exec is not seen. Sessions closed with amq launch close stay skipped. Eligible present Ghostty layouts recover only seats with stale holders from the binding's previous boot. Tabs restored under new IDs are not detected; close them by hand. Unindexed pre-upgrade roots outside the current project are undiscoverable.
With an enrolled AMQ Remote machine-agent credential, live seats get owner mailbox bindings and phone link results as amq launch does: --all emits phone_link on each seat, and --session emits phone_links on the session. Without it, phone files and output stay unchanged.

Options:
  -all
        Inspect all registered launch roots and current-project sessions
  -dry-run
        Report eligibility without launching sessions
  -if-generation string
        Require this exact prior-boot binding generation with --session
  -json
        Emit per-session results
  -same-boot
        With --all, restore open bindings after crash or hand-closed terminals on the current boot
  -session string
        Inspect one current-project session with --if-generation
```

## amq launch seat

```text
$ amq launch seat --help
Usage:
  amq launch seat <subcommand> [options]

Manage one seat of a running managed launch without restarting surviving sibling seats.
Live seats are refused except for an idle Pi model-only replacement with --keep-conversation and --stop. Other live seats must exit first; --stop also retires a leftover wake on an already-exited seat.


Subcommands:
  add      Declare and join one managed seat to a running tmux, Rex, or Ghostty layout.
  replace  Replace one exited seat (tmux, rex, ghostty, or cmux) with a fresh conversation.
  remove   Remove one exited, undeclared seat (tmux, rex, ghostty, or cmux) from the running layout.
```

## amq team new

```text
$ amq team new --help
Usage:
  amq team new [PATH | --repo NAME|PATH] [--lead [harness:]model] [--coders N]
               [--harness HARNESS] [--coder-model MODEL]
               [--coder harness:model ...]
               [--consultant harness:model] [--launcher LAUNCHER]
               [--name NAME] [--mission TEXT] [--dry-run|--plan|--request]
  amq team new --yes --trust sha256:TRUST_TOKEN [options]
  amq team new --withdraw A-...
  amq team new --action-id A-... [--choice ITEM=OPTION] [--mission TEXT]

Preview a schema-2 team for a Git worktree, then press Enter once to create
it. Run it in the hub folder and give the path of the repository, for example:
  amq team new ~/src/repo-a
The path can come before or after the flags, or as --repo. A path that no
team.roots entry names needs no setup step: the preview says so, and Enter
approves the path. It must be the top folder of a Git worktree, and its name
is the folder name.
Flags come first, then saved team defaults. Without both, the lead runs the
lead model of the first harness of the repository (claude-opus-5-5 on
claude, or else the first model in sorted alias order), and there is one
coder: the first default coder of the team.roots entry, or else a coder like
the lead. A path that no entry names uses claude. The team uses the managed
launchers of the team.roots entry in their order, and the first available
one starts it; a path that no entry names uses the order in
.amq/launch.local.json of the hub folder.
In the owner's run, team new brings the board up to date before the preview.
When the queue has no board, it asks once on a terminal; Enter makes the
board and prints "Board: created for <queue>", and end of input or any other
answer makes nothing. Without a terminal on stdin and stdout, it asks nothing
and makes no board. If the queue had a board, stop and restore
<queue>/extensions/board instead. amq-board sync --init also makes a board,
and so does the owner's amq setup --coordinator for a new hub queue.
A board folder on a computer with no board host identity stops every run:
use the board on the computer that made it, or restore board-host-id in the
AMQ home.
Without --name, the repository name is lowercased, characters
outside [a-z0-9-] become dashes, repeated dashes collapse, edge dashes are
trimmed, and the result is limited to 40 bytes. The preview shows the derived
Team name. An explicit --name is never rewritten.
--harness and --coder-model require at least one coder seat: pass --coders
greater than 0 when saved defaults are lead-only, or when --coders 0 would
remove every coder.
Repeat --coder harness:model to give each coder its own harness and model,
in flag order, for example:
  amq team new ~/src/repo-a --coder codex:gpt-5.5 --coder claude:claude-sonnet-5
--coder replaces saved coder rows and cannot be combined with --coders,
--harness or --coder-model. When saved coders are mixed, --coders N accepts
them only for their own count, or 0 for no coders; for another count, pass
--harness and --coder-model, or one --coder per coder. Zero coders keeps the
saved consultants, and --coders 0 --consultant none gives the lead alone.
--dry-run and --plan stop after the preview, and --plan prints it as JSON.
They change no team, board or project. A board that is missing or stale
stops them, and a missing board also stops --yes.
An agent session may run a plain preview, for example:
  amq team new --dry-run ~/src/repo-a
Its preview has no trust token. The text names the folder and the command the
owner runs there, and the JSON has "preview_context": "agent_session" and no
trust_token. To ask for creation instead, use --request. It saves the exact
plan and requester for an owner passkey decision in the board Inbox, creates
no team, and reuses the same unexpired open request. It brings a board that
exists up to date first and never makes one; without a board on the computer,
the refusal names the command for the owner. Its lifetime is the
board's ordinary owner-question lifetime. --withdraw A-... lets the same
coordinator withdraw its own open request. A value or a folder name with a
control character other than newline and tab is refused. Any other call from
an agent session is refused as before.
--yes requires the exact preview Trust token, covering the plan and trust
facts. The token also covers the identity of the repository folder on disk.
If that folder is moved away and another folder takes its path, the token
changes. A restart can change it too. A folder that is deleted and created
again can keep the same identity.
Repeat --consultant to replace saved consultant rows in flag order;
--consultant none clears them. --mission - requires --yes --trust.
Windows is unsupported: https://github.com/avivsinai/agent-message-queue/issues/891.
For one coordinator over many repositories, see the guide in amq team --help.
Resume fills the default mission; a custom mission must be given again.
Resume refuses when the folder is missing, or was moved away and another
folder is at its path.
```

## amq team defaults

```text
$ amq team defaults --help
Usage:
  amq team defaults --lead [harness:]model (--coders N:harness:model | --coder harness:model ...) [--consultant harness:model] --launcher LAUNCHER
  amq team defaults --reset

Save or remove owner defaults in ~/.amq/team-defaults.json. Repeat --consultant
for multiple saved consultant rows. Repeat --coder, in place of --coders, to
save coders with different harnesses or models; team new uses them in that
order.
```

## amq team declare

```text
$ amq team declare --help
Usage:
  amq team declare [options] <session>

Declare the lead, coders, programs, worktrees, and exact models of an existing fleet.
Handles must belong to the live session or base roster. Identity records supply observed facts; input may fill only missing facts and must not conflict.
Models are validated by their provider's launch rule and stored exactly as supplied. History starts at declaration, never before it.

Options:
  -coder value
        Coder as HANDLE=MODEL; repeat for each coder
  -file string
        Read the declaration from a JSON file
  -json
        Emit JSON output
  -lead value
        Team lead as HANDLE=MODEL (required unless --file)
  -me string
        Agent handle (or AM_ME)
  -program value
        Observed-program fallback as HANDLE=PROGRAM
  -repo string
        Repository main worktree when Git cannot derive it
  -root string
        Root directory for the queue (default ".agent-mail")
  -strict
        Error on unknown handles (default: send and reply warn)
  -worktree value
        Working-directory fallback as HANDLE=PATH
```

## amq team list

```text
$ amq team list --help
Usage:
  amq team list [--json]

List valid and skipped team records without reading mail.

Options:
  -json
        Emit JSON output
  -me string
        Agent handle (or AM_ME)
  -root string
        Root directory for the queue (default ".agent-mail")
  -strict
        Error on unknown handles (default: send and reply warn)
```

## amq team close

```text
$ amq team close --help
Usage:
  amq team close [options] <session>

Close a declared team record without touching harnesses or launch state.
Only an unpinned owner shell or the reserved user handle may change records. Model history stays unchanged.
A launched team ends with amq launch close --session <session> --stop, then amq session remove <session>.

Options:
  -json
        Emit JSON output
  -me string
        Agent handle (or AM_ME)
  -root string
        Root directory for the queue (default ".agent-mail")
  -strict
        Error on unknown handles (default: send and reply warn)
```

## amq team open

```text
$ amq team open --help
Usage:
  amq team open [options] <session>

Open a declared team record without touching harnesses or launch state.
Only an unpinned owner shell or the reserved user handle may change records. Model history stays unchanged.
A launched record must use amq launch --session <session> --resume-only.

Options:
  -json
        Emit JSON output
  -me string
        Agent handle (or AM_ME)
  -root string
        Root directory for the queue (default ".agent-mail")
  -strict
        Error on unknown handles (default: send and reply warn)
```

## amq instruction list

```text
$ amq instruction list --help
Usage:
  amq instruction list [--state open] [--include-deviations] --json [options]

List owner records and their lifecycle. --state open selects promoted or imported open records.
--include-deviations retains deviated records for the owner board.
Per-record errors use error_code and do not hide other records. No inbox message is claimed or moved.
Display aliases come from the base-root index; canonical records remain visible without it.
The open filter reuses only settled device, inode and ctime identities; recent or replaced files are always read.

amq instruction list --mine --json runs in a pinned agent seat. It lists only the captures of this
seat in its own queue, with their lifecycle and alias, so the seat can promote them. It takes no
--me, --root, --session, --ignore-session-pin, --state, --include-deviations or --strict. It prints
{"records": [...], "unattributed": N, "permission_to_execute": "not_granted"}. Each row adds
verification, the source check that promote applies. N counts owner records that name no valid seat,
with no ID or words. The owner terminal sees them with amq instruction list --json.

Options:
  -ignore-session-pin
        With explicit --root, ignore a conflicting AM_SESSION pin
  -include-deviations
        With --state open, retain deviated records for the owner board
  -json
        Emit JSON output
  -me string
        Agent handle (or AM_ME)
  -mine
        From a pinned agent seat: list only the owner words captured in this seat
  -root string
        Root directory for the queue (default ".agent-mail")
  -session string
        Owner session under the resolved base root
  -state string
        Set to open for promoted or imported open records
  -strict
        Error on unknown handles (default: send and reply warn)
```

## amq instruction show

```text
$ amq instruction show --help
Usage:
  amq instruction show <namespace#message-id|message-id> --json [--verify-owner] [options]

Read the exact immutable words and origin evidence of one owner instruction or terminal capture.
OR-12 and its zero-padded form resolve the same owner-record display alias.
The base-root index stores each target root and canonical ID. Wrong-root reads name the exact rerun.
Instruction writes take canonical IDs only; aliases are display-only and never grant authority.

A message ID is read only inside the explicitly routed owner root. A qualified namespace must match that root.
No inbox message is claimed or moved and no receipt is changed.

Legacy owner messages may be valid records with missing provenance. Verification never upgrades
an agent quote, reserved sender name, receipt or status reply into owner authorship.
The result concerns origin only: it is never approval or permission to execute anything.

Example:
  amq instruction show 2026-01-02T03-04-05.006Z_pid123_abcd1234 --json --verify-owner

Options:
  -id string
        Owner message ID (also accepted as the single positional argument)
  -ignore-session-pin
        With explicit --root, ignore a conflicting AM_SESSION pin
  -json
        Emit JSON output
  -me string
        Agent handle (or AM_ME)
  -root string
        Root directory for the queue (default ".agent-mail")
  -session string
        Owner session under the resolved base root
  -strict
        Error on unknown handles (default: send and reply warn)
  -verify-owner
        Check the exact words against recorded native terminal provenance
```

## amq instruction configure

```text
$ amq instruction configure --help
Usage:
  amq instruction configure --seat <lead> (--enable <binding facts> | --disable) [options]

Opt one exact owner-facing lead terminal into raw evidence capture, or switch it off.

Only an unpinned owner terminal can configure capture. Settings are re-read for every prompt;
disable takes effect on the next input. An incorrect or incomplete binding records nothing.
Captured prompts are evidence, never automatic instructions, approval or execution permission.
Only unpromoted evidence is subject to bounded age/count retention. Unknown records are not discarded.

Example:
  amq-remote instruction capture setup --root <root> --seat <seat>
  amq instruction configure --seat lead --harness claude --native-session sess-abc --target-id cc-lead --instance inst-abc --enable --json
  amq instruction configure --seat lead --disable --json

Options:
  -disable
        Disable capture on this seat without changing its other settings
  -enable
        Enable capture on this exact terminal binding
  -harness string
        Native harness: claude, pi, agy
  -ignore-session-pin
        With explicit --root, ignore a conflicting AM_SESSION pin
  -instance string
        Exact bound attachment instance
  -json
        Emit JSON output
  -max-age duration
        Whole-second retention age per binding, between one second and one year
  -max-records int
        Retention bound per binding, between 1 and 256
  -me string
        Agent handle (or AM_ME)
  -native-session string
        Exact native session identity
  -root string
        Root directory for the queue (default ".agent-mail")
  -seat string
        Owner-facing lead handle (required; never inferred from role or name)
  -session string
        Owner session under the resolved base root
  -strict
        Error on unknown handles (default: send and reply warn)
  -target-id string
        Exact bound attachment target
```

## amq instruction start-numbering

```text
$ amq instruction start-numbering --help
Usage:
  amq instruction start-numbering --me user --json

Start OR and S numbering on an empty base root. Existing owner records require import first.

Options:
  -ignore-session-pin
        With explicit --root, ignore a conflicting AM_SESSION source pin
  -json
        Emit JSON output
  -me string
        Agent handle (or AM_ME)
  -root string
        Root directory for the queue (default ".agent-mail")
  -strict
        Error on unknown handles (default: send and reply warn)
```

## amq instruction backfill

```text
$ amq instruction backfill --help
Usage:
  amq instruction backfill (--dry-run | --confirm <plan-sha256>) --me user --json [options]

Number existing native owner records on the base root.
Existing and imported aliases never change. Missing native aliases append in creation-time and canonical-ID order.
After confirmation, new native records number normally and start-numbering is a no-op.
Changing history is retried outside the alias lock and then refused; run backfill --dry-run again after a refusal.

Options:
  -confirm string
        SHA-256 of the exact dry-run plan
  -dry-run
        Preview stable aliases without writing
  -json
        Emit JSON output
  -me string
        Agent handle (or AM_ME)
  -root string
        Root directory for the queue (default ".agent-mail")
  -strict
        Error on unknown handles (default: send and reply warn)
```

## amq instruction answer

```text
$ amq instruction answer --help
Usage:
  amq instruction answer <message-id> --json

Read an owner answer delivered to this pinned seat. A qualified ID can name its queue or base.

Options:
  -id string
        Original owner answer ID
  -json
        Emit the original answer and its provenance
```

## amq instruction promote

```text
$ amq instruction promote --help
Usage:
  amq instruction promote <capture-id> [--kind instruction|decision|standing-order] [--assignee <handle>] --json [options]

Classify exact captured owner evidence through an explicit immutable promotion.
The captured lead or the unpinned owner terminal can promote; quoted owner text cannot.
Without --assignee, the promoting seat records done or deviated. The owner can always resolve.
Promotion does not grant approval or execution permission.

Options:
  -assignee string
        Handle allowed to record done/deviated (default: promoting seat)
  -id string
        Captured terminal event ID
  -ignore-session-pin
        With explicit --root, ignore a conflicting AM_SESSION pin
  -json
        Emit JSON output
  -kind string
        Promoted type: instruction, decision or standing-order (default "instruction")
  -me string
        Agent handle (or AM_ME)
  -root string
        Root directory for the queue (default ".agent-mail")
  -session string
        Owner session under the resolved base root
  -strict
        Error on unknown handles (default: send and reply warn)
```

## amq instruction resolve

```text
$ amq instruction resolve --help
Usage:
  amq instruction resolve <instruction-id> --state done|deviated|withdrawn --expected <current-id> [--reason <text>] --json [options]

Record an immutable done, deviated or withdrawn resolution linked to the expected current state.
The withdrawn state is owner-only; Drop records it through the same owner-terminal guard.
Only the promotion's assignee or an unpinned owner terminal can resolve.
A deviated resolution requires --reason. A receipt or ordinary status reply is not a resolution.
Resolution does not grant approval or execution permission.

Options:
  -expected string
        Current ID returned by instruction show
  -id string
        Instruction or promoted capture ID
  -ignore-session-pin
        With explicit --root, ignore a conflicting AM_SESSION pin
  -json
        Emit JSON output
  -me string
        Agent handle (or AM_ME)
  -reason string
        Required deviation reason: literal text, @file, or stdin
  -root string
        Root directory for the queue (default ".agent-mail")
  -session string
        Owner session under the resolved base root
  -state string
        Resolution: done, deviated or owner-only withdrawn
  -strict
        Error on unknown handles (default: send and reply warn)
```

## amq instruction accept

```text
$ amq instruction accept --help
Usage:
  amq instruction accept <instruction-id> --expected <deviation-id> --json [options]

Accept the exact current deviation through the unpinned owner terminal.
Only a deviated instruction can be accepted. --expected refuses stale or repeat acceptance.
Acceptance records the owner's decision; it does not change the deviation reason or grant execution permission.

Options:
  -expected string
        Current deviation ID returned by instruction show
  -id string
        Deviated instruction or promoted capture ID
  -ignore-session-pin
        With explicit --root, ignore a conflicting AM_SESSION pin
  -json
        Emit JSON output
  -me string
        Agent handle (or AM_ME)
  -root string
        Root directory for the queue (default ".agent-mail")
  -session string
        Owner session under the resolved base root
  -strict
        Error on unknown handles (default: send and reply warn)
```

## amq instruction supersede

```text
$ amq instruction supersede --help
Usage:
  amq instruction supersede <instruction-id> --expected <current-id> --body-sha256 <digest> --successor <instruction-id> --json [options]

Link an immutable successor through the unpinned owner terminal.
--expected and --body-sha256 bind this exact change to the current ID and words; stale links are refused.
Only the unpinned owner terminal can supersede. The successor must already be promoted.
Supersession records classification history, never execution permission.

Options:
  -body-sha256 string
        SHA-256 of the exact current instruction body returned by instruction show
  -expected string
        Current ID returned by instruction show
  -id string
        Current instruction or promoted capture ID
  -ignore-session-pin
        With explicit --root, ignore a conflicting AM_SESSION pin
  -json
        Emit JSON output
  -me string
        Agent handle (or AM_ME)
  -root string
        Root directory for the queue (default ".agent-mail")
  -session string
        Owner session under the resolved base root
  -strict
        Error on unknown handles (default: send and reply warn)
  -successor string
        Existing promoted successor instruction ID
```

## amq instruction promise

```text
$ amq instruction promise --help
Usage:
  amq instruction promise list [--instruction <id>] [--all] --json
  amq instruction promise evidence [--repo .] [--base main] [--days 14] [--max-commits 1000] --json
  amq instruction promise add <instruction-id> --expected <current-id> --text <text> --due <RFC3339> [--trigger <text>] --json
  amq instruction promise redate <instruction-id> <number> --expected <current-id> --due <RFC3339> --reason <text> [--escalation <question-id>] --json
  amq instruction promise close <instruction-id> <number> --expected <current-id> [--reason <text> | --delivers <full-sha> [--repo .] [--base main]] --json

List shows open promises by default. Promise text stays at the owner instruction boundary.
Evidence lists commit-backed close proposals and never closes a promise.
Add, re-date and close require the assignee and the exact --expected action ID.
From the third re-date, --escalation must name the doer's unanswered, unsettled owner question with context.task_ref equal to the instruction ID. Its options are exactly GO and NO GO; indeterminate question history is refused.
```

## amq instruction import

```text
$ amq instruction import --help
Usage:
  amq instruction import --from FILE --expect-sha256 <digest> [--dry-run] --json [options]

Validate or import owner history and standing orders into the base root.
The owner terminal and exact bundle digest are required. Imported owner records remain unverified history; active standing orders are advisory.
Without --dry-run, canonical records commit before their aliases and targeted passive notices. Rerun the same bundle after an interrupted import.

Options:
  -dry-run
        Validate and print the import plan without writing
  -expect-sha256 string
        SHA-256 of the exact bundle
  -from string
        Generic owner-history bundle, or - for stdin
  -json
        Emit JSON output
  -me string
        Agent handle (or AM_ME)
  -root string
        Root directory for the queue (default ".agent-mail")
  -strict
        Error on unknown handles (default: send and reply warn)
```

## amq thread open

```text
$ amq thread open --help
Usage:
  amq thread open [--all-sessions] [--include-base] [--owed-by <handles>] [--owed-to <handles>] [--kind <kinds>] [--max-age <dur>] [--follow] [options]

List open review requests, questions, and todos per thread.
An obligation closes when its owner replies with the expected kind, with a closing label, or when its requester settles it.
Read-only: it never moves a message, writes a receipt, or reads a body.

With --json, a question to the owner has an owner_question object: one_way, state (waiting,
answered, refused, expired) and answer_on, the surfaces known to accept an answer now:
terminal, and chat when amq-remote connects the asking seat. The board is never listed,
because only the running board knows whether it can accept one. A closed or expired
question that was read has its owner_question under coverage.action_outcomes, without
answer_on. A file pruned by --max-age is not read, so its question has no row. Use
--max-age 0 to read every file.

--follow adds, for each listed request and each request sent to a root outside
the scan (outbound_routed_openers), where it was delivered and drained and whether
a reply came back and was drained, with the result of 'amq trace <id> --follow'.

Options:
  -all-sessions
        Scan every canonical session under the base root
  -follow
        Follow each listed request and each request routed outside the scan, as trace --follow does
  -include-base
        Include base-root mailboxes with --all-sessions
  -json
        Emit JSON output
  -json-schema int
        JSON schema version: 1 (requires --json) (default 1)
  -kind string
        Comma-separated opener kinds: review_request, question, todo
  -limit int
        List at most N obligations, oldest first, after the whole window is reduced (0 = no limit)
  -max-age string
        Ignore openers older than this (e.g. 14d, 36h; 0 = read every file) (default "14d")
  -me string
        Agent handle (or AM_ME)
  -owed-by string
        Comma-separated handles that owe a reply (host/handle for an agent on a bridged host)
  -owed-to string
        Comma-separated handles that are owed a reply (host/handle for an agent on a bridged host)
  -root string
        Root directory for the queue (default ".agent-mail")
  -strict
        Error on unknown handles (default: send and reply warn)
```

## amq thread list

```text
$ amq thread list --help
Usage:
  amq thread list [--all-sessions] [options]

List retained thread IDs and their message IDs.
Read-only: scans inbox/new, inbox/cur, and outbox/sent message headers. It includes closed and withdrawn messages. Use 'amq thread --id <thread_id> --include-body --json' to read message bodies.
With --known-entries, supply the exact id, thread and created strings from a previous read of the same mailboxes. Listing still discovers every copy and omits IDs that are no longer present.

Options:
  -all-sessions
        Scan every canonical session under the base root
  -json
        Emit JSON output
  -known-entries string
        Read trusted immutable entries from a JSON Lines file (- for stdin), with id, thread, and original created fields
  -me string
        Agent handle (or AM_ME)
  -root string
        Root directory for the queue (default ".agent-mail")
  -strict
        Error on unknown handles (default: send and reply warn)
```

## amq thread settle

```text
$ amq thread settle --help
Usage:
  amq thread settle [--older-than <dur>] [--superseded-by <message-id>] [--owed-by <handles>] [--thread <id>] [--dry-run] [--json] [--me user --requester <h> --reason <text>] [--me user --owed-by <h> --all-requesters --reason <text> [--yes]] [--root <path>] | --stale-resolved [--owed-by <handles>] [--dry-run] [--json]

With --stale-resolved, reply to each board request already resolved by done or merged work, closing only that exact obligation. Other owners' commands are reported as not yours. The published board request projection is read only through the amq-board companion (missing or incompatible amq-board refuses with exit 6); write authorization and delivery remain reply's.
Without --stale-resolved, send one decision labelled settled-through from me to each owner of my open requests older than the bound, per (thread, owner). An explicit --requester requires --me user to withdraw that requester's asks in one --thread. Without --requester, preserve ordinary self-settlement. Selection is one scanned root. A follow-up timer on the anchor cancels with the marker; any other pending true timer still fires. The passive marker does not wake the owner.
Ordinary requesters settle only their own asks; --requester for a different handle requires --me user and otherwise exits 2.
Owner withdrawal: amq thread settle --me user --requester <handle> --thread <id> --older-than 0 --reason 'both seats retired' [--owed-by <owner>].
Bulk owner withdrawal: amq thread settle --me user --owed-by <handle> --all-requesters --reason '<reason>'. This defaults to a dry run listing requester, thread, opener and age; add --yes to write one withdrawal per requester/thread/owner group.
This withdraws the request; it does not answer/complete it or infer seat death. Reason is required (max 1,024 characters). Records are context.settled_for and context.settlement_reason. Withdrawal bodies include the reason; chat-settlement markers keep it in context only; thread and trace display it.
Use --thread <id> --superseded-by <new-request-id> --reason <text> to link a withdrawal to a newer request from the same requester in this root. The successor can have a different thread or recipient. Replacement defaults --older-than to 0.
An owner terminal can settle one question owed to user with --me user --requester <handle> --thread <id> --superseded-by <owner-message-id> --reason <text>. The owner message must be newer than the question and addressed to the requester. The marker records context.settled_in_chat; board and Buzz show 'settled in chat', and a late plain Buzz reply keeps main's answer-linked closing reply.
Reassignment is a new request, not automatic transfer. Only the existing owner-terminal authority may act as user.

Options:
  -all-requesters
        Withdraw every requester's asks to one --owed-by handle; requires --me user
  -dry-run
        Report but do not send markers
  -json
        Emit JSON output
  -json-schema int
        JSON schema 1
  -me string
        Agent handle (or AM_ME)
  -older-than string

  -owed-by string
        Restrict to these owner handles (host/handle for an agent on a bridged host)
  -reason string
        Reason for a withdrawal or replacement
  -requester string
        Withdraw this requester's asks; requires --me user
  -root string
        Root directory for the queue (default ".agent-mail")
  -stale-resolved
        Close requests whose bound tracker work is already done or merged
  -strict
        Error on unknown handles (default: send and reply warn)
  -superseded-by string
        Newer request or owner chat message replacing the selected request
  -thread string
        Restrict to one thread id
  -yes
        Write the withdrawals selected by --all-requesters; otherwise preview only
```

## amq owner list

```text
$ amq owner list --help
Usage:
  amq owner list [--max-age <dur>] [options]

List the open requests that wait on the owner (handle user) in the base root and every session.
A reply or settlement in any session closes a request. An older request stays listed.
The followed count and follows list contain only proved, unended follow results.
Read-only: it never moves a message, writes a receipt, or reads a body.

Options:
  -json
        Emit JSON output
  -max-age string
        Mark requests older than this as older (e.g. 14d, 36h; 0 = none) (default "14d")
  -me string
        Agent handle (or AM_ME)
  -root string
        Root directory for the queue (default ".agent-mail")
  -strict
        Error on unknown handles (default: send and reply warn)
```

## amq owner watch

```text
$ amq owner watch --help
Usage:
  amq owner watch --json [--max-age <dur>] [--interval <dur>] [--recheck <dur>] [--heartbeat <dur>] [options]

Print what amq owner list --json prints, then a line for each change: opened, changed or
closed, followed or heartbeat. It watches the owner's mail and live follow folders, then
computes the list after a change and every --recheck. Followed lines carry proved results.
A phone answer is written only to the requester's inbox, so
it closes its request at the next recheck. A request that is no longer read because its
root, a mail folder of it or its file could not be read is kept, not closed. When the list
cannot be computed, it keeps the last list and marks it incomplete. It stops when its
output closes. Read-only.

Options:
  -heartbeat duration
        Print a heartbeat line with the counts this often (default 1m0s)
  -interval duration
        After a folder change, compute the list at most once per this time (default 10s)
  -json
        Emit JSON output
  -max-age string
        Mark requests older than this as older (e.g. 14d, 36h; 0 = none) (default "14d")
  -me string
        Agent handle (or AM_ME)
  -recheck duration
        Compute the list this often also when no folder changed (default 5m0s)
  -root string
        Root directory for the queue (default ".agent-mail")
  -strict
        Error on unknown handles (default: send and reply warn)
```

## amq owner follow

```text
$ amq owner follow --help
Usage:
  amq owner follow [--json] [<request id> | --subject <text>]

With no id or subject, list follows. Following an open request again is idempotent, including after replacement.
Only an agent may create a subject promise. The follow is a passive pinned status to user; its target is not in refs.

Options:
  -json
        Emit JSON output
  -me string
        Agent handle (or AM_ME)
  -root string
        Root directory for the queue (default ".agent-mail")
  -strict
        Error on unknown handles (default: send and reply warn)
  -subject string
        Promise text; the calling agent owes the result
```

## amq owner unfollow

```text
$ amq owner unfollow --help
Usage:
  amq owner unfollow [--stop] [--json] <follow id>

Without --stop, end a follow whose proved result is on the screen. Only the project-less owner user may write an end.
An already ended follow is left unchanged. Stop also works when the state is cannot_tell.
The end is written and proved in the follow writer's queue root.

Options:
  -json
        Emit JSON output
  -me string
        Agent handle (or AM_ME)
  -root string
        Root directory for the queue (default ".agent-mail")
  -stop
        Stop without naming a result; works in every state
  -strict
        Error on unknown handles (default: send and reply warn)
```

## amq owner answer

```text
$ amq owner answer --help
Usage:
  amq owner answer <request-id> <option> [--json] [options]

Answer a question or a review request to the owner (handle user), by the id that amq owner list prints. A todo is answered with amq reply.
<option> names an option as on the phone: its label with case folded, else its number (1 is option A of amq owner list). A label that two options fold to names none.
For a request without options, <option> is the answer text, read as amq reply --body reads it.
The answer is sent by amq reply --me user from the root that holds the request, and amq reply decides: it refuses a second answer to a decision question.
Owner answers require an unpinned owner terminal outside an agent session.

Options:
  -json
        Emit the JSON of amq reply
  -root string
        Root directory for the queue (default ".agent-mail")
```

## amq gate check

```text
$ amq gate check --help
Usage:
  amq gate check [--root <root>] [--owner-channel <channel>] --json < tool-call.json

Classify a tool call as allow, ask, or deny using the installed policy. A missing policy is disabled.
The caller supplies owner-channel only when a terminal or verified Buzz channel exists. An agent's prose approval is never interpreted by this command.
Example: amq gate check --owner-channel terminal --json < call.json

Options:
  -cwd string
        Working directory for facts (default: stdin cwd or current directory)
  -json
        Emit JSON output (required for harness adapters)
  -owner-channel string
        Owner channel available to the caller: terminal, buzz, or empty for none
  -root string
        Root directory for the queue policy; without one, use the native user policy (default ".agent-mail")
```

## amq gate status

```text
$ amq gate status --help
Usage:
  amq gate status [--json] [--harness <name>]

Claude has a PreToolUse adapter; pi has a tool_call adapter. AMQ installs no gate hook for Codex or agy. Codex has a PreToolUse hook, but it does not support ask and continues the call.

Options:
  -harness string
        Report one harness: claude, pi, codex, or agy
  -json
        Emit JSON output
```

## amq permissions status

```text
$ amq permissions status --help
amq permissions status [--json]
```

## amq permissions list

```text
$ amq permissions list --help
amq permissions list [--json]
```

## amq permissions show

```text
$ amq permissions show --help
amq permissions show [--json] <key>
```

## amq permissions decide

```text
$ amq permissions decide --help
amq permissions decide <key> block
The board records only "Keep blocked".
```

## amq permissions forget

```text
$ amq permissions forget --help
amq permissions forget <key>
```

## amq permissions reset

```text
$ amq permissions reset --help
amq permissions reset
```

## amq presence set

```text
$ amq presence set --help
Usage:
  amq presence set --me <agent> --status <status> [options]

Options:
  -from-hook
        Report harness activity; a turn-start running report clears finished
  -json
        Emit JSON output
  -me string
        Agent handle (or AM_ME)
  -note string
        Optional note
  -root string
        Root directory for the queue (default ".agent-mail")
  -serving-generation string
        Require this live pi bridge generation with --from-hook
  -status string
        Status string
  -strict
        Error on unknown handles (default: send and reply warn)
```

## amq presence list

```text
$ amq presence list --help
Usage:
  amq presence list [options]

Text output includes every stored note and its own note_at age, or (age unknown) for a legacy record without one. JSON includes note_at. Only the board Floor hides notes older than liveness_window; presence list does not drop old records.

Options:
  -json
        Emit JSON output
  -me string
        Agent handle (or AM_ME)
  -root string
        Root directory for the queue (default ".agent-mail")
  -strict
        Error on unknown handles (default: send and reply warn)
```

## amq dispatch plan

```text
$ amq dispatch plan --help
Usage:
  amq dispatch plan [--why <item>] [--json]

Show what limits the project now and the next step of each free seat of this host, with the reason. Read-only advice: it claims and sends nothing.
The background sync of the board (amq-board sync --watch) writes the plan. A seat whose workers are all busy has no line.
An old plan, using the board's configured liveness window, is shown with its age first. Exit 6 means that there is no usable plan. With --why, exit 3 means that the plan does not know the item.

Options:
  -json
        Emit the stored plan as JSON
  -root string
        Root directory for the queue (default ".agent-mail")
  -why string
        Say who takes this item and why, or why it waits
```

## amq dispatch next

```text
$ amq dispatch next --help
Usage:
  amq dispatch next [--me <seat>] [--json]

Claim a ready, unassigned Beads item labeled fleet. The project .amqrc must name dispatch.lead.
Items are ordered by priority, then oldest unless dispatch.plan is follow and a fresh plan names this seat's Build move. A planned wait exits 6 with its reason; a missing, stale, foreign, or no-move plan falls back with one explanatory line. Exit 3 means no claimable item. Epics are not offered. JSON includes priority and estimated_minutes when available; missing and outlier estimates warn without blocking. The optional median read is capped at 2 seconds.
An assigned Beads item in progress blocks a claim unless it is an epic or has an open blocker.
Other open todos and review requests in the default thread open window block a new claim.

Options:
  -json
        Emit JSON output
  -me string
        Agent handle (or AM_ME)
  -root string
        Root directory for the queue (default ".agent-mail")
  -strict
        Error on unknown handles (default: send and reply warn)
```

## amq dispatch assign

```text
$ amq dispatch assign --help
Usage:
  amq dispatch assign <work-item> [options]

Assign, move, park, land, or finish an item using its retained local queue thread. Retry after partial delivery to continue. Assign JSON includes priority and estimated_minutes when available; missing and outlier estimates warn without blocking. The optional median read is capped at 2 seconds. Remote host assignments require a sender completion or news clock; queued is not delivery.
Finish requires a verified merged PR or a requester/owner disposition and reason. The assignee cannot finish its own item.

Options:
  -body string
        Brief text, @file, or - for stdin
  -follow-up duration
        Notify me if the recipient has not closed this request, or for another kind of message not replied, after this duration (e.g. 30m); the recipient sees the reply time
  -json
        Emit JSON output
  -me string
        Agent handle (or AM_ME)
  -news-within duration
        One notice if the recipient sends you nothing about this message within this time (e.g. 20m)
  -reopen
        Explicitly start a new assignment after completion or a conflicting tracker assignment
  -root string
        Root directory for the queue (default ".agent-mail")
  -strict
        Error on unknown handles (default: send and reply warn)
  -subject string
        Assignment subject
  -to string
        Local assignee or host/agent (queued, not delivered)
  -tracker string
        auto, beads, or none (default "auto")
```

## amq dispatch move

```text
$ amq dispatch move --help
Usage:
  amq dispatch move <work-item> [options]

Assign, move, park, land, or finish an item using its retained local queue thread. Retry after partial delivery to continue.
Finish requires a verified merged PR or a requester/owner disposition and reason. The assignee cannot finish its own item.

Options:
  -body string
        Brief text, @file, or - for stdin
  -expect string
        Opener message ID of the assignment to change
  -follow-up duration
        Notify me if the recipient has not closed this request, or for another kind of message not replied, after this duration (e.g. 30m); the recipient sees the reply time
  -json
        Emit JSON output
  -me string
        Agent handle (or AM_ME)
  -news-within duration
        One notice if the recipient sends you nothing about this message within this time (e.g. 20m)
  -reason string
        Reason for reassignment or disposition
  -root string
        Root directory for the queue (default ".agent-mail")
  -strict
        Error on unknown handles (default: send and reply warn)
  -to string
        Local assignee
  -tracker string
        auto, beads, or none (default "auto")
```

## amq dispatch park

```text
$ amq dispatch park --help
Usage:
  amq dispatch park <work-item> [options]

Assign, move, park, land, or finish an item using its retained local queue thread. Retry after partial delivery to continue. Park records a named wait on the owner, an outside person, or an outside event and frees the worker; --resume ends that wait. Only the holder or requester may write either event. Review waiting is derived from the handover and needs no park.
Finish requires a verified merged PR or a requester/owner disposition and reason. The assignee cannot finish its own item.

Options:
  -expect string
        Opener message ID of the assignment to change
  -json
        Emit JSON output
  -me string
        Agent handle (or AM_ME)
  -reason string
        Reason for reassignment or disposition
  -resume
        End the active wait
  -root string
        Root directory for the queue (default ".agent-mail")
  -strict
        Error on unknown handles (default: send and reply warn)
  -tracker string
        auto, beads, or none (default "auto")
```

## amq dispatch land

```text
$ amq dispatch land --help
Usage:
  amq dispatch land <work-item> [options]

Assign, move, park, land, or finish an item using its retained local queue thread. Retry after partial delivery to continue. A verified merged PR records delivery at merge time for the assignee; an exact-head AMQ GO also records review. Replay fills missing events without duplicates. A finish by disposition records no delivery.
Finish requires a verified merged PR or a requester/owner disposition and reason. The assignee cannot finish its own item.

Options:
  -head string
        Full reviewed commit ID
  -json
        Emit JSON output
  -me string
        Agent handle (or AM_ME)
  -pr int
        Associated pull request number
  -root string
        Root directory for the queue (default ".agent-mail")
  -strict
        Error on unknown handles (default: send and reply warn)
  -tracker string
        auto, beads, or none (default "auto")
```

## amq dispatch finish

```text
$ amq dispatch finish --help
Usage:
  amq dispatch finish <work-item> [options]

Assign, move, park, land, or finish an item using its retained local queue thread. Retry after partial delivery to continue. A verified merged PR records delivery at merge time for the assignee; an exact-head AMQ GO also records review. Replay fills missing events without duplicates. A finish by disposition records no delivery.
Finish requires a verified merged PR or a requester/owner disposition and reason. The assignee cannot finish its own item.

Options:
  -disposition string
        done, wontfix, or withdrawn
  -expect string
        Opener message ID of the assignment to change
  -json
        Emit JSON output
  -me string
        Agent handle (or AM_ME)
  -pr int
        Associated pull request number
  -reason string
        Reason for reassignment or disposition
  -root string
        Root directory for the queue (default ".agent-mail")
  -strict
        Error on unknown handles (default: send and reply warn)
  -tracker string
        auto, beads, or none (default "auto")
```

## amq dlq list

```text
$ amq dlq list --help
Usage:
  amq dlq list --me <agent> [--session <name>] [--new | --cur] [options]

Options:
  -cur
        List only inspected DLQ messages (dlq/cur)
  -ignore-session-pin
        With explicit --root, ignore a conflicting AM_SESSION pin
  -json
        Emit JSON output
  -me string
        Agent handle (or AM_ME)
  -new
        List only unread DLQ messages (dlq/new)
  -root string
        Root directory for the queue (default ".agent-mail")
  -session string
        Target session under the resolved base root
  -strict
        Error on unknown handles (default: send and reply warn)
```

## amq dlq read

```text
$ amq dlq read --help
Usage:
  amq dlq read --me <agent> --id <dlq_id> [--session <name>] [options]

Options:
  -id string
        DLQ message ID to read
  -ignore-session-pin
        With explicit --root, ignore a conflicting AM_SESSION pin
  -json
        Emit JSON output
  -me string
        Agent handle (or AM_ME)
  -root string
        Root directory for the queue (default ".agent-mail")
  -session string
        Target session under the resolved base root
  -strict
        Error on unknown handles (default: send and reply warn)
```

## amq dlq retry

```text
$ amq dlq retry --help
Usage:
  amq dlq retry --me <agent> --id <dlq_id> [--session <name>] [--force] [options]

Or: amq dlq retry --me <agent> --all [--session <name>] [--force]

Options:
  -all
        Retry all DLQ messages
  -force
        Force retry even if max retries exceeded
  -id string
        DLQ message ID to retry
  -ignore-session-pin
        With explicit --root, ignore a conflicting AM_SESSION pin
  -json
        Emit JSON output
  -me string
        Agent handle (or AM_ME)
  -root string
        Root directory for the queue (default ".agent-mail")
  -session string
        Target session under the resolved base root
  -strict
        Error on unknown handles (default: send and reply warn)
```

## amq dlq purge

```text
$ amq dlq purge --help
Usage:
  amq dlq purge --me <agent> [--session <name>] [--older-than <duration>] [--dry-run] [--yes] [options]

Options:
  -dry-run
        Show what would be removed without deleting
  -ignore-session-pin
        With explicit --root, ignore a conflicting AM_SESSION pin
  -json
        Emit JSON output
  -me string
        Agent handle (or AM_ME)
  -older-than string
        Duration (e.g. 24h) - only purge messages older than this
  -root string
        Root directory for the queue (default ".agent-mail")
  -session string
        Target session under the resolved base root
  -strict
        Error on unknown handles (default: send and reply warn)
  -yes
        Skip confirmation prompt
```

## amq wake check

```text
$ amq wake check --help
Usage:
  amq wake check --me <agent> [--session <name>] [options]

Inspect wake start and restart capability without mutation.

Reports whether this process can start a full-strength terminal wake,
whether an existing wake is live or repairable, the running and current
AMQ images, and the exact non-destructive next action.

Only restart_capability=agent_safe authorizes an agent-side action.

Options:
  -json
        Emit JSON output
  -json-schema int
        JSON schema version: 1 or 2 (requires --json) (default 1)
  -locate-seat
        Verify the managed terminal pane for this seat using live inventory
  -me string
        Agent handle (or AM_ME)
  -root string
        Root directory for the queue (default ".agent-mail")
  -session string
        Target session under the resolved base root
  -strict
        Error on unknown handles (default: send and reply warn)
```

## amq wake config

```text
$ amq wake config --help
Usage:
  amq wake config [--me <agent>] [--machine] [setting flags] [--unset <key>]... [--reset] [--wait] [options]

Show or change the live settings of the agent's wake.

Each setting comes from the agent's file (.wake.settings), else the machine file
(~/.amq/wake.settings, shared by every wake of this user on this machine), else the
built-in default. With no setting flag and no --unset, print each setting, its value,
and which layer it comes from, then what the running wake did with the files.
Otherwise validate the whole new set and store it. A running wake applies a change
within a few seconds. Flags fixed for a running wake (--harness, --inject-via,
--inject-mode, --inject-arg, --inject-cmd, --interrupt-cmd, --retry-until) are refused.
An invalid file is shown as refused and cannot be changed with set or --unset;
--reset replaces it with exactly the given setting flags. --reset with no setting
flag means no overrides: the agent's file then falls through to the machine file and
the defaults. --unset returns a key to the next layer (machine or default).

With --machine, set, --unset and --reset change the machine file; --me is optional
there and, when given, adds that agent's wake status. --machine --wait needs --me and
waits on that one wake; other wakes are not tracked. --wait exits 1 when the wake
refuses the file this command changed; a refusal of the other file is a warning
and exit 0.

While the agent file is absent and the running wake does not report live settings
(unreported) past a short startup grace, set and --unset exit 6; the wake may be an older
image, have a failed status write, or be a resume still storing its command-line settings
in the file. Restart the wake or use --reset with the full set.

Options:
  -attended
        A person works in this terminal: never type the doorbell; show a notice only. Applies to a wake of this release or newer; a live wake reports its applied value as attended in amq wake check --json (false with no live wake; read the setting with amq wake config)
  -bell
        Ring terminal bell on new messages
  -debounce duration
        Debounce window for batching messages (default 250ms)
  -defer-while-input
        Best-effort: defer non-interrupt injection while terminal input appears active (default true)
  -held-notice
        Show a desktop notification at once when a harness dialog holds the doorbell (macOS osascript, Linux notify-send) (default true)
  -hold-low duration
        Hold the first doorbell for low-priority mail up to this long (0 = no priority hold)
  -hold-normal duration
        Hold the first doorbell for normal-priority mail up to this long (0 = no priority hold)
  -hook-doorbell
        Let the harness's own background hook ring this seat; the wake types only when no hook waits
  -inject-timeout duration
        Timeout for one --inject-via command (default 5s)
  -input-guard
        Type the doorbell only into a terminal that read no input since the wake's own write (macOS, built-in typing). Off uses the quiet window
  -input-max-hold duration
        Maximum time to defer one wake injection (0 = no hold) (default 15s)
  -input-poll-interval duration
        Polling interval while waiting for quiet terminal input (default 200ms)
  -input-quiet-for duration
        Quiet window before deferred injection (advisory only on Linux; tty atime granularity is ~8s) (default 1.2s)
  -input-stale-for duration
        Type a full doorbell after this long without another read on a guarded terminal (0 = never, at least 5m for a likely draft or hook doorbell) (default 30s)
  -interrupt
        Enable interrupt injection for urgent interrupt messages (default true)
  -interrupt-cooldown duration
        Minimum time between interrupts (default 7s)
  -interrupt-label string
        Label required to trigger interrupt (default "interrupt")
  -interrupt-notice string
        Custom interrupt notice (default: auto)
  -interrupt-priority string
        Priority required to trigger interrupt (default "urgent")
  -json
        Emit JSON output
  -machine
        Show or change the machine settings (~/.amq/wake.settings) shared by every wake of this user
  -me string
        Agent handle (or AM_ME)
  -preview-len int
        Max subject preview length (default 48)
  -re-ring-after duration
        Re-ring an undrained bridgeless Pi terminal doorbell once after this delay (0 = never) (default 3m0s)
  -reset
        Replace the settings file with exactly the given setting flags (none = no overrides)
  -root string
        Root directory for the queue (default ".agent-mail")
  -self-upgrade
        Allow automatic replacement by a newer installed AMQ image (false stops it live; true needs a wake started without --no-self-upgrade) (default true)
  -strict
        Error on unknown handles (default: send and reply warn)
  -timeout duration
        Maximum time for --wait (0 = wait forever) (default 1m0s)
  -unset value
        Return a setting to the next layer (machine, then default) by key, e.g. hold_normal (repeatable)
  -wait
        Wait until the running wake has applied the settings files
```

## amq wake repair

```text
$ amq wake repair --help
Usage:
  amq wake repair --me <agent> [options]

Repair an eligible wake by restarting it from a saved inject-via target.

Accepts proven-stale or unverified ownerless generic locks. Refuses
owner-bound or invalid unverified claims and raw terminal wake targets.
This command only uses .wake.target files created for --inject-via wakes.

Options:
  -json
        Emit JSON output
  -me string
        Agent handle (or AM_ME)
  -root string
        Root directory for the queue (default ".agent-mail")
  -strict
        Error on unknown handles (default: send and reply warn)
```

## amq wake restart

```text
$ amq wake restart --help
Usage:
  amq wake restart --me <agent> [options]

Ask a live owner-bound wake to replace itself without a caller TTY.

The existing wake keeps its terminal and PID, validates a fresh AMQ image,
then execs that image only from a quiescent delivery boundary.

Options:
  -json
        Emit JSON output
  -me string
        Agent handle (or AM_ME)
  -root string
        Root directory for the queue (default ".agent-mail")
  -strict
        Error on unknown handles (default: send and reply warn)
```

## amq wake recover-owner

```text
$ amq wake recover-owner --help
Usage:
  amq wake recover-owner --me <agent> [options]

Recover one exact owner-bound wake claim.

Live release requires the exact AMQ_WAKE_OWNER token and the caller's
current OS session to match the persisted owner. There is no force mode.

Options:
  -json
        Emit JSON output
  -me string
        Agent handle (or AM_ME)
  -root string
        Root directory for the queue (default ".agent-mail")
  -strict
        Error on unknown handles (default: send and reply warn)
```

## amq wake retire

```text
$ amq wake retire --help
Usage:
  amq wake retire --me <agent> --inject-via <path> [options]

Stop an identity-confirmed live inject-via wake or remove its exactly-bound proven-stale lock.

The expected executable and ordered arguments must exactly match the saved target.
Pass --if-generation with the generation from amq wake check so a replacement published after that check is refused.
Retirement preserves the mailbox, removes the exact saved target and coupled state projection, and never stops raw wakes.
--takeover is for an explicit take by another surface of the same user: it skips only the injector match; the generation, lock and owner checks still apply.

Options:
  -if-generation string
        Retire only if the current lock generation still matches this exact value
  -inject-arg value
        Expected fixed injection argument (repeatable)
  -inject-via string
        Expected external injection executable
  -json
        Emit JSON output
  -me string
        Agent handle (or AM_ME)
  -retry-until string
        Expected doorbell acknowledgement: drained or injected (default "drained")
  -root string
        Root directory for the queue (default ".agent-mail")
  -strict
        Error on unknown handles (default: send and reply warn)
  -takeover
        Retire a wake another surface started (a take): match the saved target's injector instead of --inject-via; requires --if-generation
```

## amq wake dialog

```text
$ amq wake dialog --help
Usage:
  amq wake dialog [--me <agent>] [--root <path>] [--harness claude|codex|cursor] [--host-pid <pid>] open|close|submit|close-startup

Claude Code hook receiver for the wake dialog guard; amq wake install-dialog-hook
installs it. Reads the hook input JSON on stdin.

open writes <root>/agents/<me>/.wake.dialog; the wake writes no terminal input while
it is present. close removes it; a close with a tool_use_id removes only the marker
of that tool call, and a close with unreadable input keeps it. A close with empty
stdin removes it. With --harness codex or cursor only a turn or session event
removes it; for codex without AM_* the seat is the one amq coop exec recorded for
the hook's session_id.
On macOS a Claude, Codex or Cursor submit hook records the submitting host and closes the dialog.
close-startup takes --opened-at and --kind, reads no stdin, and removes only that exact Startup marker.
A late provider-token close exits 0 quietly; an unmatched operator close returns not found.

Options:
  -harness string
        Hook input of claude, codex or cursor (default "claude")
  -host-pid int
        Pid of the process that ran the hook ($PPID); a Claude Code open records it as the dialog's host
  -kind string
        Exact Startup marker kind for operator close
  -me string
        Agent handle (or AM_ME)
  -opened-at string
        Exact Startup marker opening timestamp for operator close
  -root string
        Root directory for the queue (default: AM_ROOT, else .amqrc discovery from the hook's cwd)
  -session-id string
        Provider session for a launch-local Startup signal
  -startup-token string
        Launch-local Startup signal token
```

## amq wake install-dialog-hook

```text
$ amq wake install-dialog-hook --help
Usage:
  amq wake install-dialog-hook [--dry-run] [--harness claude|codex|cursor|all]

Install the wake dialog guard hooks in $CLAUDE_CONFIG_DIR/settings.json (default
~/.claude/settings.json), with --harness codex in $CODEX_HOME/hooks.json
(in Codex /hooks, review and trust the entries named AMQ approval guard),
or with --harness cursor in ~/.cursor/hooks.json (Cursor reads it when a session
starts; it holds the doorbell from a tool call to the end of that turn).

While Claude Code shows AskUserQuestion, ExitPlanMode or a permission dialog,
the hooks keep a marker in the agent's mailbox and every wake of that agent
holds its doorbell, so injected input cannot answer the dialog. The hooks find
the agent through AM_ME and AM_ROOT in the Claude Code environment, which
amq coop exec and amq launch set; without them the guard does nothing.

Running again keeps the same entries and replaces entries of another amq
binary. Other settings and hooks are not changed. Running Claude Code
sessions pick the change up through the settings watcher; if /hooks does not
list the AMQ_DIALOG_HOOK entries, restart the session.

Options:
  -dry-run
        Print the hooks without changing the settings file
  -harness string
        claude, codex, cursor, or all (each harness whose home exists) (default "claude")
```

## amq wake uninstall-dialog-hook

```text
$ amq wake uninstall-dialog-hook --help
Usage:
  amq wake uninstall-dialog-hook [--harness claude|codex|cursor|all]

Remove the wake dialog guard hooks (AMQ_DIALOG_HOOK entries) from
$CLAUDE_CONFIG_DIR/settings.json (default ~/.claude/settings.json),
$CODEX_HOME/hooks.json with --harness codex, or
~/.cursor/hooks.json with --harness cursor.
Other settings and hooks are not changed.

Options:
  -harness string
        claude, codex, cursor, or all (each harness whose home exists) (default "claude")
```

## amq coop init

```text
$ amq coop init --help
Usage:
  amq coop init [options]

Initialize a project for co-op mode with sensible defaults.

Creates:
  - .amqrc file with root configuration
  - Mailbox directories for each agent
  - Updates .gitignore (unless --no-gitignore)

Defaults:
  --root=.agent-mail  --agents=claude,codex,user

Explicit three-engine example (not a default):
  --agents claude,codex,grok,user

Options:
  -agents string
        Comma-separated agent handles (default "claude,codex,user")
  -force
        Overwrite existing config if present
  -json
        Output as JSON
  -no-gitignore
        Do not modify .gitignore
  -root string
        Root directory for the queue (default ".agent-mail")
```

## amq coop exec

```text
$ amq coop exec --help
Usage:
  amq coop exec [options] <command> [-- <command-flags>]

Set up co-op mode and exec into the agent (usually replaces this process).

Sets AM_ROOT to the selected base or session root, and AM_ME,
starts amq wake in background, then
replaces itself with the given command via exec.
When stdin is a terminal and this launch owns the agent's wake (not
with --no-wake or a managed launch), Grok, and agy with
AGY_CLI_OSC7501=on, run behind a terminal relay instead: coop exec
stays as their terminal and reads their prompt status, so the
doorbell waits while a prompt is open. Grok needs stdout and stderr
to be terminals too; otherwise it starts directly.

If neither --session nor --root is given, defaults to the declared
default_session from .amq/launch.json, or collab when none is declared.
The agent handle is derived from the command basename unless --me is set.
--role records the seat's declared role in its identity. Omitting --role keeps a recorded role. A different role that is already recorded is refused. For a seat started by amq launch, a later plain coop exec keeps the role but drops the launch cwd and model.

Examples:
  amq coop exec claude                              # Exec into Claude Code (declared session or collab)
  amq coop exec codex -- --dangerously-bypass-approvals-and-sandbox  # Codex with flags
  amq coop exec grok                                # Grok CLI, caller flags forwarded as-is
  amq coop exec agy                                 # Antigravity CLI, caller flags forwarded as-is
  amq coop exec --session feature-x claude          # Isolated session
  amq coop exec --root .agent-mail/auth claude      # Explicit root (no session default)
  amq coop exec --require-wake --wake-inject-mode none claude  # Zero-input wake
  amq coop exec --wake-inject-via /path/to/injector codex
  amq coop exec --me myagent bash                   # Debug shell with AMQ env
  amq coop exec --named=false claude              # Disable automatic session naming

Wake readiness:
  Coop never reuses a generic wake because it has no persisted
  exact-owner identity. Only an exact owner-bound inject-via wake can be
  reused; stop an older generic wake before retrying coop exec.

Options:
  -managed-no-wake-reason string

  -me string
        Agent handle (override auto-derivation from command name)
  -named
        Stamp the session and AM_ME onto the spawned CLI session name (default true)
  -no-gitignore
        When auto-initializing, do not modify .gitignore
  -no-init
        Don't auto-initialize if .amqrc is missing
  -no-wake
        Don't start amq wake in background
  -require-wake
        Fail if amq wake cannot start and acquire its lock
  -role string
        Declared role to record in the agent identity
  -root string
        Root directory (override auto-detection)
  -session string
        Session name (shorthand for --root .agent-mail/<name>)
  -wake-inject-arg value
        Fixed argument for wake --inject-via before the payload (repeatable)
  -wake-inject-mode string
        Wake injection mode: auto, raw, paste, none, claude-native (default "auto")
  -wake-inject-via string
        Start wake with this absolute --inject-via executable, enabling later amq wake repair
  -y    Skip confirmation prompts (including clearing a blocking wake)
```

## amq coop join

```text
$ amq coop join --help
Usage:
  amq coop join [--me <handle>] [--session <name>]

Bind this Claude Code session or Codex thread to an agent handle. Run it
inside the session, through its shell tool. It is for a session that amq
coop exec did not start, such as a chat of the Claude Code or Codex desktop
app. It tells the harness from CLAUDE_CODE_SESSION_ID or CODEX_THREAD_ID,
and refuses a shell that has both.

After a join, amq commands and the co-op hooks of this session use the handle
with no --me and no AM_* variable. Under an application that hosts Claude
Code, such as the desktop app, the binding belongs to the chat, by the chat
id in Claude Code's session record: it survives a resume, a compaction and
/clear. In a session with no host it belongs to CLAUDE_CODE_SESSION_ID: it
survives a resume and a compaction, and a session after /clear joins again.
In Codex the binding belongs to the thread, by CODEX_THREAD_ID.
A new or forked session joins.

Without --me, a session that holds a handle keeps it, and a session whose
binding cannot be read is refused. A Claude Code session that holds
none takes the name the user gave it in Claude Code (/rename reviewer), in
lower case, when that is a handle, and otherwise claude, the handle amq coop
exec claude uses. A Codex thread that holds none takes codex. The output
says which one it took.

The root comes from the project configuration, as for other commands. The
project must be set up (amq coop init, or amq setup) and the session must
exist (amq session create, which also makes the queue a project file
names). The mailbox of a new handle is created.

The command must run in a session that runs: under the Claude Code process
of the session, found by the session record Claude Code keeps while it runs,
or in a Codex thread whose writer lock Codex holds. It refuses a session
that has AM_* identity variables, a handle that another running session
holds (run amq coop leave there), a handle bound in the other harness, and
a handle with a running wake that is not this session's own. It takes the
handle of a session that does not run, such as a chat with no process, and
says so; that session is then refused with the reason until it joins with
--me. Joining again with the same handle changes nothing; another handle
replaces the first.

It prints the unread count, the command that lists requests still owed an
answer (amq thread open --owed-by <handle>), and whether a hook wakes
the session for new mail
(see amq coop install-hooks). A Codex thread has no wake yet.

Agent rules:
  Start in the right context:
    Use the first case that applies:
    AM_ME is set (amq coop exec or amq launch): run bare amq commands.
    Do not override --me, reconstruct the root, or run amq env --me.
    Claude Code or Codex chat without AM_ME, on macOS and Linux: run amq coop join once (add --me "<handle>" if named or taken; rejoin after /clear).
    Do not use amq env export here (shell exports do not persist across calls).
    Any other shell: export full context first:
    amq_context="$(amq env --me "<handle>" --export)" && eval "$amq_context" && amq drain --for-turn
    Add --session <name> for a named session.
    Route deliberately with --session or --project; never point a participating command at another queue via raw --root.

Options:
  -me string
        Agent handle for this session (default: the one it holds; else, in Claude Code, the name the user gave the session or claude, and in Codex, codex)
  -session string
        Session name (default: the project's declared default session)
```

## amq coop leave

```text
$ amq coop leave --help
Usage:
  amq coop leave

Release the handle that amq coop join bound to this Claude Code session or
Codex thread. The mailbox and its messages stay. After it, amq commands in
this session resolve their context as in a session that never joined, and
another session can join with the handle. When another session took the
handle after this one ended and came back, that session keeps it.
```

## amq coop install-hooks

```text
$ amq coop install-hooks --help
Usage:
  amq coop install-hooks [--dry-run] [--harness claude|codex] [--seat-status]

Install the co-op hooks in $CLAUDE_CONFIG_DIR/settings.json (default
~/.claude/settings.json), or with --harness codex the wait, attended-stop
notice and prompt hooks in $CODEX_HOME/hooks.json.

SessionStart (startup, resume, clear, compact) gives the agent its co-op
preamble: handle, session, peers, unread count, the command that lists
requests still owed an answer, and what announces new mail.
Stop blocks a stop once for unread mail that no wake doorbell will announce.
PreCompact records when compaction starts; the wake bounds its grace so
it does not type into the compacting editor. The existing SessionStart
compact hook ends the bounded grace and resumes delivery.
UserPromptSubmit adds context with the unread count to the person's prompt.
A seat with an earlier hook installation adds this entry at the next install.
The wait hook, on SessionStart and Stop, is the doorbell of a session that no
wake rings, such as a session of the Claude Code desktop app: it runs in the
background (asyncRewake) and wakes the session when mail arrives. It stops
after 7 days without a turn; the next turn starts it again.

The hooks run only in sessions that take part: sessions with AM_ME set, which
amq coop exec and amq launch set, and sessions bound with amq coop join.
Other Claude Code sessions start no amq.
With --seat-status, separate Claude hooks record running and idle in presence
hook_activity. A new prompt clears a manual finished status. Other events do
not change the manual status, note or last_seen heartbeat. After an upgrade,
rerun install-hooks to refresh host proof; doctor warns about old entries.
Host proof supports macOS and Linux; other platforms write no activity.
Notification and StopFailure need Claude 2.1.78 or later. If Claude is on
PATH but its version cannot be read, installation fails before any write;
run it again. If Claude is absent, existing optional entries are kept.
A known version below 2.1.78 removes those unsupported entries.
Without --seat-status the installed entries are unchanged.

With --harness codex, the wait hook runs on SessionStart and Stop as an async
Codex hook and is the doorbell of a chat bound with amq coop join: it queues
the doorbell to the chat's thread when mail arrives. Codex runs it only after
you approve it, in a chat opened after that. It stops after 7 days without
a turn, or when Codex unloads the chat; the next turn starts it again.
The prompt hook runs on UserPromptSubmit and adds context with the unread
count to the person's prompt in a joined chat. A seat with an earlier hook
installation adds this entry at the next install; approve it in Codex.
The attended-stop hook runs synchronously at a turn end and shows unread
mail as a warning, without a block or continuation; reinstall and approve
it to add this entry to an earlier hook installation.
With AMQ_SEAT_STATUS=1, these plain co-op hooks also record Codex running
and idle in presence hook_activity.

Running again keeps the same entries and replaces entries of another amq
binary. Other settings and hooks are not changed. It also lists old project
hook entries that run the co-op scripts; remove them, or both run.

Options:
  -dry-run
        Print the hooks without changing the settings file
  -harness string
        claude, or codex for the hooks of a joined Codex chat (default "claude")
  -seat-status
        Also report Claude seat status through AMQ presence
```

## amq coop uninstall-hooks

```text
$ amq coop uninstall-hooks --help
Usage:
  amq coop uninstall-hooks [--harness claude|codex] [--seat-status]

Remove the co-op hooks (AMQ_COOP_HOOK, AMQ_COOP_STOP_HOOK and AMQ_SEAT_STATUS_HOOK entries) from
$CLAUDE_CONFIG_DIR/settings.json (default ~/.claude/settings.json), or with
--harness codex from $CODEX_HOME/hooks.json.
Other settings and hooks are not changed. With --seat-status only the activity chain
is removed. Existing hook chains and empty arrays are preserved.

Options:
  -harness string
        claude, or codex (default "claude")
  -seat-status
        Remove only Claude seat-status hooks
```

## amq coop hook

```text
$ amq coop hook --help
Usage:
  amq coop hook session-start|pre-compact|stop|prompt|seat-status|wait|codex-wait|codex-prompt|codex-stop

Hook receivers for the co-op hooks; amq coop install-hooks installs them.
They read AM_ME, AM_ROOT and the session pin from the environment, or the
identity amq coop join bound to the session, and never read .amqrc. They exit
0 once the arguments parse, except that a recorded identity that cannot be
used is a context mismatch (exit 5), as for every command.

session-start prints the co-op preamble as SessionStart additionalContext:
the agent's handle, session and peers, unread count, up to five owed request
clocks, active standing orders for the seat, the command for all open
requests, and whether a wake rings this terminal. Without AM_ME or an
absolute AM_ROOT, with a session pin
that does not match AM_ROOT, or when the mailbox does not exist, it prints
nothing.

pre-compact records the harness's compaction, for a bounded wake grace.
A SessionStart from compact records the harness's completion. A missing or
stale record leaves the wake's behavior as it is with an older hook set.

stop blocks the stop once for unread mail it has not reported yet. Under a
live wake it counts only mail created at or before the wake's startup
baseline, because the wake or its hook rings for later mail. On an attended
seat it never blocks: it reports each unread message once. It allows the
stop after 5 blocks in one chain, and prints a systemMessage when the
context conflicts or the mailbox cannot be read. It also blocks once per
owed request (thread open --owed-by) that was read and is still pending.

prompt: on UserPromptSubmit, adds a line of context when unread mail waits;
prints nothing for the wake's own doorbell.

seat-status applies Claude lifecycle events to opt-in seat presence.

wait rings a supported Claude Code session when it owns the doorbell.
Desktop sessions support it by default. Terminal sessions enable it with
--hook-doorbell=true. The asyncRewake hook waits for unread mail due under
the wake settings hold_normal, hold_low and
debounce and that no hook has announced, then prints the doorbell on stderr
and exits 10, which the installed command turns into the exit code 2 that
wakes the session. It exits quietly when the host cannot run it or the
terminal has not enabled the hook.

codex-wait is the doorbell of a joined Codex chat. It runs as
an async Codex hook and reads the thread id from the hook input's session_id.
It rings by queueing the doorbell to the thread with codex queue (the
desktop app's binary when CODEX_APP_RUNTIME_CLI_PATH names it), and always
exits 0; a ring that fails prints a systemMessage and is rung again by the
next waiter.

codex-prompt is prompt for a joined Codex chat: it reads the thread id from
the hook input's session_id, and always exits 0.

codex-stop reports unread mail at a turn end on an attended joined Codex
chat, as a systemMessage with no block or continuation; otherwise prints
nothing and always exits 0.
```

## amq coop parent-start

```text
$ amq coop parent-start --help
Usage:
  amq coop parent-start [--json]

Print the start token of the process that invoked AMQ directly.

Options:
  -json
        Output the token as a JSON string
```

## amq swarm list

```text
$ amq swarm list --help
Usage:
  amq swarm list [options]

List all discovered Claude Code Agent Teams.

Scans ~/.claude/teams/ for team configurations.

Options:
  -json
        Emit JSON output
```

## amq swarm join

```text
$ amq swarm join --help
Usage:
  amq swarm join --team <name> --me <agent> [options]

Register an agent in a Claude Code Agent Team.

The agent is added to the team's config.json with the specified type.
This makes the agent discoverable by the team lead and other teammates.

Options:
  -agent-id string
        Agent ID (auto-generated if empty)
  -json
        Emit JSON output
  -me string
        Agent handle (e.g., codex)
  -team string
        Team name (required)
  -type string
        Agent type (external, codex, claude-code) (default "external")
```

## amq swarm leave

```text
$ amq swarm leave --help
Usage:
  amq swarm leave --team <name> --agent-id <id>

Deregister an agent from a Claude Code Agent Team.

Options:
  -agent-id string
        Agent ID to remove (required)
  -json
        Emit JSON output
  -team string
        Team name (required)
```

## amq swarm tasks

```text
$ amq swarm tasks --help
Usage:
  amq swarm tasks --team <name> [options]

List tasks from the shared Agent Teams task list.

Tasks are stored at ~/.claude/tasks/{team-name}/.

Options:
  -json
        Emit JSON output
  -status string
        Filter by status: pending, in_progress, completed, failed, blocked
  -team string
        Team name (required)
```

## amq swarm claim

```text
$ amq swarm claim --help
Usage:
  amq swarm claim --team <name> --task <id> --me <agent>

Claim a task from the shared task list.

Sets the task status to in_progress and assigns it to the agent.
Uses agent_id from the team config as assigned_to for CC interop.

Options:
  -agent-id string
        Agent ID to use as assigned_to (auto-detect from team config)
  -json
        Emit JSON output
  -me string
        Agent handle
  -task string
        Task ID to claim (required)
  -team string
        Team name (required)
```

## amq swarm complete

```text
$ amq swarm complete --help
Usage:
  amq swarm complete --team <name> --task <id> --me <agent>

Mark a task as completed in the shared task list.

Optionally attach structured proof-of-work via --evidence.

Options:
  -agent-id string
        Agent ID (auto-detect from team config)
  -evidence string
        Evidence JSON object or @file.json
  -json
        Emit JSON output
  -me string
        Agent handle
  -task string
        Task ID to complete (required)
  -team string
        Team name (required)
```

## amq swarm fail

```text
$ amq swarm fail --help
Usage:
  amq swarm fail --team <name> --task <id> --me <agent> [options]

Mark a task as failed in the shared task list.

The current assignee, or any member while the task has no assignee, can fail an in-progress task.

Options:
  -agent-id string
        Agent ID (auto-detect from team config)
  -json
        Emit JSON output
  -me string
        Agent handle
  -reason string
        Failure reason
  -task string
        Task ID to fail (required)
  -team string
        Team name (required)
```

## amq swarm block

```text
$ amq swarm block --help
Usage:
  amq swarm block --team <name> --task <id> --me <agent> [options]

Mark a task as blocked in the shared task list.

The current assignee, or any member while the task has no assignee, can block an in-progress task.

Options:
  -agent-id string
        Agent ID (auto-detect from team config)
  -json
        Emit JSON output
  -me string
        Agent handle
  -reason string
        Blocking reason
  -task string
        Task ID to block (required)
  -team string
        Team name (required)
```

## amq swarm bridge

```text
$ amq swarm bridge --help
Usage:
  amq swarm bridge --team <name> --me <agent> [options]

Run the swarm bridge process.

Watches the Agent Teams task list for changes relevant to the
specified agent and delivers notifications via AMQ.

The bridge translates between Claude Code Agent Teams' shared task
list and AMQ's Maildir-based messaging, enabling Codex agents to
participate in the swarm.

Run this alongside the Codex agent session. Press Ctrl+C to stop.

Options:
  -agent-id string
        Agent Teams agent_id (auto-detect from team config)
  -json
        Emit JSON output
  -me string
        Agent handle (or AM_ME)
  -no-self-upgrade
        keep the current binary when a newer release is installed
  -poll
        Use polling instead of fsnotify
  -poll-interval duration
        Poll interval for task changes (polling mode) (default 3s)
  -root string
        Root directory for the queue (default ".agent-mail")
  -strict
        Error on unknown handles (default: send and reply warn)
  -team string
        Team name (required)
```

## amq receipts list

```text
$ amq receipts list --help
Usage:
  amq receipts list --me <agent> [--msg-id <id>] [--stage <stage>] [options]

List the receipts this consumer wrote, plus the receipts it owes: a message it
already consumed whose receipt write failed and was parked. Owed rows carry
"owed": true in JSON and are marked owed in text; the next drain, read, or
monitor writes them.

Options:
  -json
        Emit JSON output
  -me string
        Agent handle (or AM_ME)
  -msg-id string
        Filter by message ID
  -root string
        Root directory for the queue (default ".agent-mail")
  -stage string
        Filter by stage (drained, dlq)
  -strict
        Error on unknown handles (default: send and reply warn)
```

## amq receipts wait

```text
$ amq receipts wait --help
Usage:
  amq receipts wait --me <agent> --msg-id <id> [--stage <stage>] [--timeout <duration>] [options]

Wait for this consumer's receipt for one message. A timeout exits 4. When the
message was already consumed and its receipt is owed (parked, not written yet),
the timeout says so, and JSON adds "owed": true.

Options:
  -json
        Emit JSON output
  -me string
        Agent handle (or AM_ME)
  -msg-id string
        Message ID to wait for (required)
  -poll-interval duration
        Polling interval (default 1s)
  -root string
        Root directory for the queue (default ".agent-mail")
  -stage string
        Stage to wait for (drained, dlq) (default "drained")
  -strict
        Error on unknown handles (default: send and reply warn)
  -timeout duration
        Maximum time to wait (0 = wait forever) (default 1m0s)
```

## amq session create

```text
$ amq session create --help
Usage:
  amq session create <name> [options]

Create a named session and its roster mailboxes under the base root.
Canonical names only ([a-z0-9_-]+). Existing sessions fail loudly; create is never silent.

Options:
  -json
        Emit JSON output
  -me string
        Agent handle (or AM_ME)
  -root string
        Root directory for the queue (default ".agent-mail")
  -strict
        Error on unknown handles (default: send and reply warn)
```

## amq session list

```text
$ amq session list --help
Usage:
  amq session list [options]

List named sessions under the base root.
Canonical sessions are listed normally. Safe legacy roots are marked legacy_name with an exact --root hint.
--json includes reboot.status and reboot.reason for each canonical session.
--json adds conversations[] per session: {handle, provider, id, state, source}, the harness sessions that exact AMQ records tie to an agent. source is launch (managed launch record), codex-thread (the Codex thread coop exec created), exec-pid (the Claude Code process coop exec became, joined with Claude's sessions/<pid>.json), remote (an amq-remote binding of that process), or pi-bridge (the session that the agent's pi bridge reports). state is ready, revoked (a later coop exec replaced it; listed for 7 days), stopped (the last session of a pi bridge that is not live), or uncertain. Nothing is inferred from a cwd.

Options:
  -json
        Emit JSON output
  -me string
        Agent handle (or AM_ME)
  -root string
        Root directory for the queue (default ".agent-mail")
  -strict
        Error on unknown handles (default: send and reply warn)
```

## amq session remove

```text
$ amq session remove --help
Usage:
  amq session remove <name> [--dry-run] [--confirm-exited HANDLES] [--json]

Withdraw local requests, archive a finished coop session, and close its team record.
Run from an unpinned owner terminal. Every live seat must be exited in its terminal first. Managed layouts use amq launch close. No mail is deleted; amq session restore brings the session back.

Options:
  -confirm-exited string
        Comma-separated unknown seats the owner confirms exited (no 'all')
  -dry-run
        Inspect without withdrawing requests or archiving
  -json
        Emit JSON output
  -me string
        Agent handle (or AM_ME)
  -root string
        Root directory for the queue (default ".agent-mail")
  -strict
        Error on unknown handles (default: send and reply warn)
```

## amq session restore

```text
$ amq session restore --help
Usage:
  amq session restore <name> [--archive UTC-TIMESTAMP] [--dry-run] [--json]

Bring an archived session back: its mail, seats and saved conversations. Open its team record again.
Run from an unpinned owner terminal. No seat is started; the output names the next command. Requests that the removal withdrew stay withdrawn.

Options:
  -archive string
        UTC timestamp of the archive to restore (default: the newest)
  -dry-run
        Inspect without opening the team record or moving the archive
  -json
        Emit JSON output
  -me string
        Agent handle (or AM_ME)
  -root string
        Root directory for the queue (default ".agent-mail")
  -strict
        Error on unknown handles (default: send and reply warn)
```

## amq route explain

```text
$ amq route explain --help
Usage:
  amq route explain --to <handle> [--project <project>] [--session <session>] --json

Explains canonical AMQ routing without sending a message.
root_source names where the source root came from (as in 'amq env --json'),
source_config names the .amqrc that decided the route, and peer_key names
the peers-map key a cross-project route went through.

Examples:
  amq route explain --to codex --json
  amq route explain --to qa --project project-b --session qa --json

Options:
  -from-cwd string
        Working directory to resolve .amqrc and auto-detection from
  -from-root string
        Source AMQ root to explain from
  -json
        Emit JSON output
  -me string
        Sender handle (or AM_ME)
  -project string
        Target peer project name
  -root string
        Source AMQ root to explain from (alias for --from-root)
  -session string
        Target session
  -to string
        Receiver handle
```

## amq route peers

```text
$ amq route peers --help
Usage:
  amq route peers [--depth N] [--json]

Lists each peer in this project's .amqrc peers map and whether it can answer.
status is ok, unreadable, missing_root, or no_amqrc. reply_back is yes only
when the peer's .amqrc lists this project under its exact project name and
that entry is this project's base root; with no, replies from that peer fail.
--depth follows the peers' own .amqrc, visiting each project once (at most 64).
Reads only .amqrc files and base roots, never message files.

Examples:
  amq route peers
  amq route peers --depth 2 --json

Options:
  -depth int
        Follow peers' own .amqrc this many hops (1-4) (default 1)
  -json
        Emit JSON output
  -root string
        Source AMQ root (default: resolved like other commands)
```

## amq launch seat add

```text
$ amq launch seat add --help
Usage: amq launch seat add (--session SESSION | --root ROOT) --handle NAME (--adapter ADAPTER | --role ROLE) [--model MODEL] [--fresh] [--if-generation TOKEN] [--dry-run] [--json]
Append one managed seat to .amq/launch.json and join it to a running tmux, Rex, or Ghostty layout.
Use --root ROOT in place of --session SESSION to address a session root directly.
A changed declaration needs the same terminal trust prompt as amq launch, answered by the owner outside an agent session. Scripted adds use the launch API trust_exact_subject decision from an owner terminal.
  -adapter string
        Provider adapter
  -dry-run
        Preview the declaration and launch without writing state
  -fresh
        Start a fresh conversation
  -handle string
        Managed seat handle
  -if-generation string
        Required launch generation
  -json
        Emit JSON
  -model string
        Provider model for a direct adapter
  -role string
        Declared role name
  -root string
        Existing session queue root
  -session string
        Running session
```

## amq launch seat replace

```text
$ amq launch seat replace --help
Usage:
  amq launch seat replace (--session NAME | --root PATH) --handle HANDLE [--model ID] [--keep-conversation] [--stop] [--wait DURATION] [--abandon-failed] [--dry-run] [--trust-digest DIGEST] [--if-generation TOKEN] [--json]

Replace one exited seat (tmux, rex, ghostty, or cmux) with a fresh conversation. With --model ID, replace the declared model. Add --keep-conversation to resume the saved conversation without touching surviving sibling seats; an ended tmux seat needs no --model for it. For an idle Pi seat on a retained tmux pane, --model ID --keep-conversation --stop performs a model-only live stop and replacement. Run from outside the target session.
Live seats are refused; exit the seat first. The only exception is the Pi model-only stop above. Other replacements, including one that creates a terminal tab, do not stop a live holder. --stop also retires a leftover wake on an already-exited seat.
Trust confirmation is scoped to the selected session: unchanged declarations keep other sessions trusted; after editing .amq/launch.json, each session of the project confirms the edited declaration once when it next launches or replaces a seat.
With --json, a replacement that needs this confirmation refuses with trust_digest and trust_plan, the text the terminal shows before its question. After the owner reads trust_plan, --trust-digest DIGEST confirms that declaration. Any other declaration still refuses before a stop. An agent session cannot use --trust-digest.

Options:
  -abandon-failed
        Settle a failed dead replacement for this handle; after its crash, a plain rerun resumes that Abandon journal
  -dry-run
        Inspect without locking, retiring wakes, or mutating terminals
  -handle string
        Bound agent handle to replace
  -if-generation string
        Require this exact binding generation
  -json
        Emit amq/launch-seat/v1
  -keep-conversation
        Resume the saved conversation during replacement
  -model string
        Change this seat's declared --model value during replacement
  -root string
        Existing named session root under the current project
  -session string
        Existing session under the current project
  -stop
        Retire or recover a leftover wake, or stop an idle Pi seat for a --model --keep-conversation replacement
  -trust-digest string
        With --json, confirm trust only for the declaration with this digest; owner terminal only
  -wait duration
        Wait deadline for --stop wake retirement, native Pi stop, and recovery (1s..120s) (default 15s)
```

## amq launch seat remove

```text
$ amq launch seat remove --help
Usage:
  amq launch seat remove (--session NAME | --root PATH) --handle HANDLE [--stop] [--wait DURATION] [--dry-run] [--if-generation TOKEN] [--json]

Remove one exited seat (tmux, rex, ghostty, or cmux) from a running managed launch without touching surviving sibling seats, conversations, or mailboxes. Run from outside the target session.
Remove the handle from .amq/launch.json first; seat remove refuses while it is still declared.
Live seats are refused; exit the seat first (use --stop to retire a leftover wake on an already-exited seat).

Options:
  -dry-run
        Inspect without locking, retiring wakes, or mutating terminals
  -handle string
        Bound agent handle to remove
  -if-generation string
        Require this exact binding generation
  -json
        Emit amq/launch-seat/v1
  -root string
        Existing named session root under the current project
  -session string
        Existing session under the current project
  -stop
        Retire or recover a leftover wake on an already-exited seat before removing
  -wait duration
        Wait deadline for --stop wake retirement and recovery (1s..120s) (default 15s)
```
