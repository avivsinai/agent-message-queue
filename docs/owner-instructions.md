# Owner instruction evidence

## Words, proof, and permission are separate

AMQ reads owner instructions and native input evidence from immutable owner
messages. It does not create a second ledger, ID sequence, or rewritten copy
of their words.

Keep these facts separate:

- **Words:** the stored message body and its line breaks. JSON transport does
  not turn them into a paraphrase or a new instruction.
- **Evidence:** the recorded native session, seat, queue root, target, instance,
  event ID, harness, method, capture time, and body digest.
- **Classification:** the actual AMQ message kind. A raw terminal capture is
  an `event`, even when its text starts with `todo:` or says that something is
  approved. It is not an instruction merely because it was captured.
- **Permission:** lookup and verification never grant execution permission.
  JSON always returns `permission_to_execute: "not_granted"`.

A reserved `user` sender, an agent quotation, a receipt, or a status reply is
not native owner-channel proof. Native provenance is channel evidence, not a
per-approval signature. It uses the same trust model as local AMQ hooks and
queue files; a hostile process with the same OS-user access is out of scope.
A legacy owner `todo` or `decision` may be a meaningful record while its
provenance remains `missing_provenance`.

## Inspect one record

Run this operation from an unpinned owner terminal. Passing `--me user` from an
agent seat does not make it an owner terminal.

```sh
amq instruction show --root /path/to/queue <message-id> --json --verify-owner
```

The optional returned qualifier is `<root>#<message-id>`. A qualified namespace
must match the selected queue root. Without one, lookup uses only the root
selected by the command. Use the existing owner-routing options to select an
explicit root or session.

Lookup acquires a delivery-root capability, reads the matching owner message,
and requires every retained copy to agree. Raw bytes are not rewritten during
lookup. It does not claim or move inbox messages, write receipts, or create
DLQ entries. An unknown record, disagreement between copies, or invalid capture
metadata fails closed.

Useful JSON fields are:

| Field | Meaning |
| --- | --- |
| `record.id` | The root-qualified immutable message ID. |
| `record.words` | The parsed stored message body. |
| `record.kind` | The actual original AMQ kind; raw native capture is `event`. |
| `record.body_sha256` | SHA-256 of the exact stored body. |
| `record.capture` | Optional native capture facts and source locator. |
| `lifecycle.state` | `unpromoted`, `open`, `done`, `deviated`, `superseded`, or `withdrawn`. |
| `lifecycle.type` | The promoted instruction type. |
| `lifecycle.current_id` | The immutable promotion, origin, or terminal action ID a mutation must name. |
| `lifecycle.promotion_id` | The explicit promotion action, when present. |
| `lifecycle.promoted_by` | The actual promoting actor. |
| `lifecycle.assignee` | The agent that may record its own done/deviated result. |
| `lifecycle.resolution_id` | The current done/deviated/supersede action. |
| `lifecycle.accepted_id` | The owner action that accepted the exact deviation, when present. |
| `lifecycle.actor` | The actual actor of that current resolution. |
| `lifecycle.reason` | The exact deviation reason. |
| `lifecycle.successor_id` | The linked replacement after owner supersession. |
| `verification.state` | `verified_terminal`, `missing_provenance`, `invalid_provenance`, or `not_checked`. |
| `verification.owner_verified` | Whether the selected verification passed. |
| `permission_to_execute` | Always `not_granted`. |

Without `--verify-owner`, verification is `not_checked`. With it, AMQ checks
the exact record ID and body digest against the stored source facts. These
include the matching root, owner-facing seat, terminal channel, native session,
target, instance, method, and timestamps. Proof checks describe origin only.
They do not turn quotations into owner words, approve an action, or authorize a
tool call.

See the [generated CLI reference](cli.md#amq-instruction) for the complete flag
and argument syntax.

## Owner write identity

The shared owner-proof guard checks the acting terminal before owner evidence
and board mutations. When set, `AM_ME` must be canonical. The guard refuses a
set-but-empty or noncanonical pin, reserved `user` assertions, and marked
agent sessions for owner-only actions. It binds `AM_ROOT` to the exact
physical queue tree. There is no force path.

`amq-board` applies the guard to dismiss, attach, detach, cancel, reopen,
retro assignment, Claude list binding changes, browser answers, owner actions,
owner session launches, and gate denials. It checks the board store's base root before session routing. The
session router owns the child root after that check. Read-only `catalogue` and
snapshot reads remain available to agent sessions.

Browser checks use the identity of the `amq-board serve` process, not the
process that sends the HTTP POST. Any local process that can read the served
page can copy its write token and post as the serving owner. Start the board
only in the intended owner terminal and keep its URL private. Browser identity
refusals return HTTP 403 with a fixed public reason. Detailed root paths stay
in CLI errors, never in the page response.

A retry of a committed owner action returns its saved terminal result without
the identity check. An ID conflict also resolves before that check. Pending
recovery and every new mutation still require owner proof. Seat-pinned browser
checks still apply to saved retries.

## Verify an answer delivered to your seat

Run `amq instruction answer <message-id> --json` from the recipient seat.
The command uses its pinned queue and base. It checks the original
`answer` in the owner's sent mailbox and matches it against the copy in the
recipient's `inbox/new` or `inbox/cur`. The sender's recipient list and the
delivery together distinguish seats that use the same handle in different
sessions. An ID qualified with its source root selects that queue or base.
A sibling-session or cross-project source is unavailable. An expired
delivery copy leaves the destination unverified.

The result gives the exact words, source-qualified ID, and provenance.
An ordinary owner answer has `missing_provenance` for native terminal
verification. Reading it leaves mail and receipts in place and returns
`permission_to_execute: "not_granted"`.

## Promote and resolve

Mutations require an explicit actor through `--me` or `AM_ME`. Owner changes use
`--me user` outside a Claude or Codex session. The captured lead seat or an unpinned owner terminal explicitly promotes
verified raw evidence. `--assignee` is optional; its default is the promoting
seat:

```sh
amq instruction promote <event-id> --root <root> --kind instruction --assignee coder --json
```

`--kind` accepts `instruction`, `decision`, or `standing-order`. A lead can
promote only evidence captured at its own bound terminal. Quoted owner text,
an agent-authored event, and an already-typed owner message cannot be promoted.

Read the resulting `lifecycle.current_id`, then let that exact assignee record
its own result. `deviated` requires a reason:

```sh
amq instruction resolve <event-id> --root <root> --expected <current-id> --state done --json
amq instruction resolve <event-id> --root <root> --expected <current-id> --state deviated --reason "reason" --json
```

An unpinned owner terminal can resolve any current instruction. There is no
reassignment command. Receipts and ordinary status replies do not resolve an
instruction.

The owner can accept the exact current deviation without erasing its reason:

```sh
amq instruction accept <event-id> --me user --root <root> --expected <deviation-id> --json
```

Only the unpinned owner terminal can accept. The instruction must be deviated,
and `--expected` must name its current deviation ID. Agent channels, open or
done records, stale IDs, and repeat acceptance are refused. Acceptance sets
`lifecycle.accepted_id` and advances `lifecycle.current_id`; it keeps the
state `deviated` and retains `resolution_id` and `reason`. It grants no
execution permission. The Owner instructions board retains deviated rows,
shows their acceptance, and offers the action only while `accepted_id` is
empty. Its HTTP action uses the same owner-proof guard, exact expected ID,
and durable owner-action journal as other board mutations.

For the board's overdue clock, dispatch the order with a direct reference:

```sh
amq send --me lead --to coder --kind todo --refs <event-id> --body "Implement the order"
amq send --me coder --to lead --kind status --refs <todo-id> --body "Progress"
```

Only newer scoped status progress from the assignee on a request referencing
the instruction ID or promotion ID resets that clock. A todo without the ref,
or a status from another seat, does not. This progress does not resolve the
instruction.

Only the unpinned owner terminal can supersede. Promote the successor first,
then bind the exact current ID and words and link both records in one immutable
owner action:

```sh
amq instruction supersede <old-event-id> --me user --root <root> \
  --expected <current-id> --body-sha256 <record.body_sha256> \
  --successor <new-event-id> --json
```

A stale expected ID, changed body digest, missing or unpromoted successor,
divergent resolution, or conflicting successor fails without choosing a latest
writer. Replaying identical action IDs is idempotent; reusing an ID for
different content is a conflict. Existing standing-order withdrawal remains a
separate terminal fact. Lifecycle projection fails closed on unknown,
unreadable, or divergent history.

Promotion, resolution, acceptance, and supersession are `event` messages with low priority,
passive notification, structured `context.instruction_lifecycle`, and immutable
`refs` links. Owner-inbox delivery is the commit point and protects referenced
evidence. An outbox-only copy after a crash has no lifecycle effect until an
identical re-apply, which then counts it once. Projection uses only the acting
sender's matching outbox copy, so agent work is not credited to `user`. The channel field is an unpinned-terminal convention, not a signature.
No lifecycle record grants approval or execution permission.

Run `amq instruction list --json` from the owner terminal to read every record
and its lifecycle in one command. It uses the same owner-routing and pinned-root
checks as `instruction show`, does not claim messages, and returns `[]` when no
records exist. Add `--state open` to read only explicitly promoted open records.
That mode keeps a derived cache at
`extensions/instructions/instruction-headers.json` in the queue root. It stores
two flags plus size and `mtime_ns` per folder-relative message path, and
re-parses when either stat changes. The cache is capped at 50,000 entries and
6 MiB and is replaced atomically. Past either cap it is not written, lists scan
cold, and the command writes one cap warning to stderr. Empty and legacy-only
roots write no cache. The board runs this command only when its held
publication contains lifecycle evidence. A missing, corrupt, or wrong-version
cache causes a full scan and rewrite. Cache I/O failure never changes the
answer, and no mailbox message is modified. Only candidate records get the
fail-closed lifecycle projection.

A replacement with the same size and `mtime_ns` is not detected on a warm list.
This can occur through `cp -p`, `rsync -t`, tar, restore, or a coarse-mtime file
system. The upgrade path is inode and ctime on Unix and the file index on
Windows.

For a batch view, `instruction.ProjectAll(root)` returns `[]Projection` over one
header-filtered history scan. Each `Projection` holds one `Record` and
`Lifecycle`. Per-record lookup/projection failures set that projection's `Err`
and a typed `error_code` (`not_found`, `not_record`, `unauthorized`,
`invalid_action`, or `conflict`), without a path or raw error text. Only a
whole-history scan failure returns the function error. `ProjectAll` uses
original instruction IDs, not lifecycle action IDs. Ordinary owner messages with these reserved context keys can only be
written through the instruction command.

## Shared evidence commits

`instruction.CaptureThread` names the `owner-instructions` thread used by
owner evidence and its linked records.

A writer that commits lifecycle references protecting raw evidence must use
`instruction.WithOwnerEvidenceLock(root, commit)` with the authorized delivery
root. Publishing the reference and changing evidence therefore use one shared
serialization boundary. Lock acquisition has a bounded wait. Failure to acquire
or commit is returned to the caller; uncertain history is not treated as
permission or completion.

The lock coordinates storage operations only. It does not promote a raw event,
modify message text, create an approval, or permit execution. Read-only lookup
does not need the lock and does not create it merely to read records.
