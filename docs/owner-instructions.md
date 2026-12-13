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

## Observe an owner terminal

Capture is opt-in for one exact terminal. The owner names the queue root, seat,
harness, native session, attachment target, and instance. AMQ never infers
owner authority from a name, role, paragraph, or the reserved `user` handle.
Run the configuration command outside an agent session, with `AM_ME` unset
or set to `user`:

```sh
amq instruction configure --root /path/to/queue --me user \
  --seat lead --harness claude --native-session sess-abc \
  --target-id cc-lead --instance inst-abc --enable --json
```

Settings live in `agents/<seat>/extensions/instructions/capture.json`. This is
binding and retention metadata, not an instruction store. AMQ traverses its
path and the owner outbox through direct, non-symlink child directories of the
authorized delivery root. A missing file means capture is disabled. Malformed,
conflicting, unknown, or unreadable settings are not silently treated as off.
The setting is re-read for each native input. `--disable` stops new evidence at
the next input without changing the saved binding or retention settings.

The private `__instruction-capture` receiver accepts only structured requests
from the Pi extension with a canonical `AM_ME` matching the captured seat. A
marked agent session without that pin cannot write owner evidence, and an
agent can never act as `user`. Every managed co-op launch sets
`AMQ_MANAGED_SESSION=1`; managed Pi launch also sets `AMQ_PI_SESSION_ID` to
the exact native session. A pinned lead's own tool shell can invoke the Pi
receiver as that lead. The channel binding proves the seat and root, not a
separate human process. Claude Code prompts use only the live endpoint's in-process
`UserPromptSubmit` handler; the generic receiver cannot mint Claude evidence.
Configuration is owner-only and rejects an agent asserting the reserved
`user` identity.

Pi owner-input capture is not supported in this release. Earlier Pi input
handlers can transform `event.text`, and the extension cannot verify the
original submitted words before those handlers run. A configured Pi terminal
reports that capture is unsupported and writes no evidence; ordinary typed
input continues to the agent unchanged. A Claude terminal must match its live
target, instance, native session, and `UserPromptSubmit` report. Ordinary
prompt and grant handling continues even when capture is disabled or fails.

AMQ never records injected input as owner words. Text beginning with
`<cross-session-message` is skipped as `amq_injected_input`. This covers native
wake messages, text submitted through `amq-remote` including Buzz answers, and
injected continuations received after a cleared stub. Native adapters skip this
receipt and the fixed Pi urgent-steer line quietly. Capturing or the configured
seat alone does not promote these words to instructions, approvals, or permission.

Leading whitespace and BOM markers are ignored only for the injection-class
comparison. A wake or urgent-steer line inside other typed input is still dropped
and gets a reason-only `amq_injected_input` capture-log notice. Capture rejects a future
observation timestamp before writing any evidence file. Native `owner_input`
proof is accepted only from the reserved owner's `outbox/sent`, never from an
inbox copy alone.

Capture preserves the exact prompt body, including CRLF, trailing spaces,
Unicode, and a missing final newline. Claude prompt IPC allows a 6 MiB frame
for 1 MiB of decoded words with worst-case JSON control escaping. A larger
report returns an error and the hook warns on stderr without blocking the
prompt or copying its text. AMQ marshals and parses the complete
message and checks its words and proof before writing. It then reads the actual
owner message back and verifies its origin. Every capture is a low-priority,
passive `event`. Capture notices and errors use event IDs and reasons, not a
copy of the prompt text.

Raw evidence uses per-seat retention bounds. `--max-records` defaults to 256
and accepts 1–256. `--max-age` defaults to 168h and accepts whole seconds from
1s to one year. Capture and approved history cleanup can remove only complete,
re-checked, verified, unpromoted, unreferenced raw evidence. References linked
by lifecycle messages protect evidence. Unknown, unreadable, unverified,
conflicting, or referenced records remain. Every lifecycle action is also
protected by its message ID and filename. Real history deletion is restricted
to the paths selected by its preview. Pruning validates and stages the complete
set by same-directory private renames, validates it again, and only then
removes it. Capture writes and verifies owner input before a separate,
best-effort batch. It prunes one record ID per lock hold and repeats fresh
locks until the store is within bounds or its 200 ms housekeeping budget ends.
One scan is reused only while settings and the evidence-plan generation stay
unchanged. Every serialized writer advances the write generation; promotions,
settings, recovery, owner sends, agent deliveries whose refs name owner
evidence, and pruning also advance the plan generation.
A raw capture append does not invalidate an older record's protection plan.
Public cleanup yields for 20 ms after each 50 ms lock-holding slice. While that
cleanup is active, or after its two-second capture-lock wait expires, capture
writes a unique hidden staging file and reads its exact bytes back. The next
capture or lifecycle lock, and every public cleanup before it returns, rechecks
the enabled binding, ingests staged records, and verifies complete owner
messages before making them visible. A conflicting staged record is parked as
a retention conflict, never deleted as a duplicate.
A failed record is logged and the next record is attempted. Crash recovery
accepts only regular files with valid message or conflict names. If a new
original conflicts with a staged copy, recovery parks the conflict under a
unique hidden name and logs both paths once. Conflict preview requires valid
proof for the capturing seat. A parked copy is selected with its record or
when it expires, and public deletion requires its exact approved path.
`amq doctor` reports the retained conflict count and staged captures older
than one cleanup slice, and names `amq cleanup` as the cleanup step.
Agent-authored messages without lifecycle
context retain ordinary history bounds even when they contain
owner-input-shaped metadata.

Unrelated history is header-scanned. Full record lookup is limited to candidate
outbox evidence. An identical replay of a source event returns its existing
record. Changed words or conflicting copies are refused rather than rewritten.
Capture and lifecycle commits share the owner-evidence lock described below.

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
tool call. With `--verify-owner`, AMQ prints the complete JSON result and then
returns exit 6 (`action required`) unless `owner_verified` is true. The JSON
preserves the record and the missing or invalid proof state. This exit reports
the requested origin check only and never grants execution permission.

See the [generated CLI reference](cli.md#amq-instruction) for the complete flag
and argument syntax.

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
`--me user` outside a Claude, Codex, or Pi agent session. The captured lead seat or an unpinned owner terminal explicitly promotes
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

Promotion, resolution, and supersession are `event` messages with low priority,
passive notification, structured `context.instruction_lifecycle`, and immutable
`refs` links. Owner-inbox delivery is the commit point and protects referenced
evidence. An outbox-only copy after a crash has no lifecycle effect until an
identical re-apply, which then counts it once. Projection uses only the acting
sender's matching outbox copy, so agent work is not credited to `user`. The channel field is an unpinned-terminal convention, not a signature.
No lifecycle record grants approval or execution permission.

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
serialization boundary. Lock acquisition has a bounded wait. Terminal capture
waits up to two seconds on its asynchronous observation path, below the Pi
receiver's four-second command timeout. Other evidence writers keep the short
default. Failure to acquire or commit is returned to the caller; uncertain
history is not treated as permission or completion.

For native capture, lifecycle mutations, reserved-owner sends, and destructive
capture cleanup, a set `AM_ME` must be a valid canonical handle and the actor
must match it. A set empty value, surrounding whitespace, malformed value, or
mismatched actor fails with a context mismatch. When `AM_ROOT` names a
session, an explicit `--root` and a root resolved through `--session` must
name that same session. A matching actor may select a direct child session of
an `AM_ROOT` base; sibling and unrelated root changes are refused. A marked agent session without an identity pin cannot perform an
owner-proof write. Full managed-session pins also require `AM_ME`; only
`AM_ROOT` alone has the plain-terminal fallback. An agent can never act as
`user`, even with `AM_ME=user` and no harness-specific marker. Destructive cleanup with owner-evidence
candidates requires an owner terminal; a matching non-owner pin is not enough.
Read-only preview and lookup do not use this write guard.

`AM_ME` unset with no harness marker is the documented plain-owner-terminal
path. **SHORTCUT:** a process that strips every marker is indistinguishable
from that terminal. The upgrade path is owner evidence accepted only from the
live owner hook process, never from a shell command.

**SHORTCUT:** a pinned lead's own tool shell can use the Pi receiver or its
live Claude endpoint to mint owner evidence as that lead. The endpoint is
mode-0600 and verifies the live binding, but the calling process can supply
the report. This cannot widen the lead to `user` or grant execution
permission, and it does not prove separate human authorship. The upgrade
path is capture only from a process the agent cannot drive.

The lock coordinates storage operations only. It does not promote a raw event,
modify message text, create an approval, or permit execution. Read-only lookup
does not need the lock and does not create it merely to read records.
