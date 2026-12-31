# Owner instruction evidence

## Words, proof, and permission are separate

AMQ reads owner instructions and native input evidence from immutable owner
messages. It does not create a second owner-evidence ledger or rewritten copy
of their words. Short display aliases live in a separate index and never
replace canonical message IDs in proof, references, or writes.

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
not native owner-channel proof. Native provenance is channel evidence against
accidental mislabeling: AMQ-injected text, agent quotations, harness-generated
submits, the wrong seat or conversation, and stale bindings. It is not proof
against the agent itself. For Claude Code, Pi, and agy, a tool or another
process with the same OS-user access is outside the provenance boundary, and
capture never grants execution permission.
A legacy owner `todo` or `decision` may be a meaningful record while its
provenance remains `missing_provenance`.

## Observe an owner terminal

On macOS, an unpinned owner can configure a live managed Claude tab with one
command:

```sh
amq-remote instruction capture setup --root /path/to/queue --seat lead
```

The seat must have a live AMQ wake owner. Setup proves that owner against the
native process and its registry entry, attaches the tab without creating a
phone binding, takes the attachment instance from its sentinel, and writes the
existing capture configuration. The endpoint runs under its own `remote`
handle. When none runs, setup starts `amq-remote up --root ROOT` in the
background. Stop that supervisor with `pkill -TERM -f 'amq-remote up --root ROOT$'`.
Use the resolved root path, such as setup's printed root namespace or `realpath`
output. The command shuts down the supervisor's `serve` child. Setup does not install a login
service. Another seat with its own terminal needs no endpoint restart. Setup
refuses a terminal already enabled for another seat and names that seat.

Setup enables AMQ inspect, submit, IPC, and the prompt-capture sentinel for the
tab. It does not install or repair hooks. Its output reports the prompt-hook
state and any explicit installation remedy, including when the owner previously
removed the hook. It also prints a JSON group for a tab started with custom
`--settings`.

The tab stays attached for AMQ inspect, submit, IPC, and the capture sentinel.
The printed disable command stops capture only. Setup creates no phone binding,
so `detach --self` does not undo this attachment. There is no owner undo
command for the setup-created manifest attachment; it remains until the tab
exits. Setup reads capture settings again just before it writes them, so a
retention change made during attachment is kept. Setup still writes the
binding and enables capture.

Capture is opt-in for one exact terminal. The owner names the queue root, seat,
harness, native session, attachment target, and instance. AMQ never infers
owner authority from a name, role, paragraph, or the reserved `user` handle.
The command below is the manual form; normally use setup above to derive these
binding facts from the live tab. Run the configuration command outside an agent
session, with `AM_ME` unset or set to `user`:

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

For each native prompt, the endpoint reads `agents/` and selects exactly one
enabled configuration with the exact live binding. More than 512 entries
refuses capture for every seat. Adding or changing a seat's configuration
takes effect without an endpoint restart. `amq instruction configure --enable`
refuses a terminal already enabled for another seat and names that seat.
Directly duplicated files make the binding ambiguous: the probe refuses it and
reports the conflicting seats. A stale enabled configuration that an older
endpoint ignored can cause this collision after upgrade; capture stops until
one seat is disabled. A malformed configuration affects only its own seat and
is reported once per change.

For Pi, an enabled configuration that an older endpoint ignored becomes active
after upgrade because the bridge generation survives an endpoint restart. For
Claude Code, every endpoint start creates a new attachment instance. On macOS,
rerun `amq-remote instruction capture setup --root ROOT --seat SEAT` to refresh
the binding. A new session ID (`/clear`, `/resume`) also ends capture. Run setup
again. As a manual fallback, find the `owner-*` filename under
`~/.claude/sessions/amq-bound/<native-session>/`, then rerun configure from the
owner terminal with that instance, as after any restart on main:

```sh
amq instruction configure --root /path/to/queue --me user --seat SEAT \
  --harness claude --native-session SESSION --target-id TARGET \
  --instance INSTANCE --enable --json
```

Run the endpoint under its own `remote` handle. Do not set `--me` to a real
seat such as `lead`: the endpoint imports that handle's command mailbox and
would consume ordinary mail sent to the seat.

Claude Code prompts use only the live endpoint's in-process
`UserPromptSubmit` handler. The channel binding proves the seat and root, not
a separate human process. Configuration is owner-only and rejects an agent
asserting the reserved `user` identity.

Pi observed TUI input uses the same opt-in capture channel. Only the verified live TUI (`surface=tui` and `has_ui=true`) is a terminal; this identifies a surface, not physical typing or original editor bytes. The bridge starts one fixed, installed sidecar helper, never a `PATH` lookup, with only the root, native session, originating target, and bridge generation in argv. That helper sends a metadata-only probe on its exact-binding connection, then writes `ready` on stdout only after consent. The bridge keeps exact words in its process until it receives `ready` and rechecks the same live generation and native session; only then does it write them to the helper’s private stdin. The helper opens and consents that same connection before its first stdin read. Teardown, displacement, or session shutdown cancels the helper before any later write. The receiver revalidates the exact binding and waits within the existing capture bound for committed evidence readback. Capture errors and timeouts never change or delay the input delivered to Pi. A post-submit write, readback, transport failure, or timeout has an unknown outcome, not a claim that nothing saved. Extension input is not captured as observed TUI input.

Agy capture supports macOS only; installation and `amq instruction configure
--enable` refuse other platforms. The agy service controls plugin-loading
flags, so the plugin may not load on every account. Do not set those service
flags yourself. The explicit install command writes `~/.gemini/config/plugins/amq-owner` inside
agy's configuration folder. It uses the Agent Plugins 1.1.0 manifest and
`hooks.json` form, never a repository plugin. Its `UserPromptSubmit` handler
runs `./amq-owner-hook` from the plugin root. The wrapper requires POSIX
`/bin/sh` and executes the stable `amq-remote` by absolute path. Install it and
enable the exact conversation binding:

```sh
amq-remote agy install-prompt-hook
amq instruction configure --root /path/to/queue --me user --seat SEAT \
  --harness agy --native-session CONVERSATION_UUID --target-id agy:SEAT \
  --instance wake-owner --enable --json
```

The conversation must first have an AMQ record as the seat's current one. Only
an `amq` command that agy itself runs in its launched seat writes that record;
neither `amq coop exec`, the hook, nor `amq instruction configure` does. In the
seat, ask agy to run `amq who --json` once, and again after agy starts another
conversation. The command needs write access to `~/.amq`. When agy's tool
sandbox denies that access, the command still succeeds, but AMQ records nothing
and gives no notice. If agy asks to run the command outside its sandbox, you
decide. AMQ changes no agy sandbox or permission setting. In the same request,
ask agy to print `$ANTIGRAVITY_CONVERSATION_ID`; that value is the
`CONVERSATION_UUID` for the command above. For a seat in a named session,
`amq session list --json` shows the record: the `conversations[]` entry of the
seat with provider `agy` and state `ready` has that ID. The list does not show a
seat in the base root. A conversation that another one replaced in the seat
cannot be captured again, so use a new conversation.

The receiver accepts only a `UserPromptSubmit` whose direct parent is the
seat's live AMQ wake owner and whose conversation is that seat's current,
certain agy binding. It checks both again before capture. A child `agy-stream`,
a stale conversation, an unmanaged process, or another seat records nothing.
OSC relay mode (`AGY_CLI_OSC7501=on`) is unsupported for owner capture. Use a
direct launch without that setting.

The receiver has a four-second local capture budget. agy does not show the
messages of this hook: if a prompt is not saved, nothing appears in agy. Check
with `amq instruction list --root ROOT --json`, with the queue root of the seat,
and with `amq-remote doctor`.

With agy 1.6.3 and Google Cloud sign-in, agy loads and runs this hook as a
direct child of the seat's process. Saving a typed prompt from a real agy
session is not yet verified; check that your first prompt appears in
that list.

`amq coop exec` starts agy also when it cannot write its launch record in
`~/.amq`; it then prints a warning. Without that record AMQ saves nothing until
you start agy again in the seat. Another `amq coop exec` launch of the same
handle replaces the seat's current agy process, also when that launch has
already ended. The first process then saves nothing until you start agy again
in the seat.

Every prompt keeps stdout empty and exits 0. In agy 1.6.3, background and
subagent results did not fire this hook. Text injected by another terminal
program is indistinguishable from owner typing to this hook; AMQ refuses only its own recognized wake and
injection lines. A queued prompt is captured once when agy submits it; a
continuation after a Stop hook is not captured. Doctor reports that agy's
service controls plugin loading and shows an enabled conversation that is not
the seat's current one. It cannot check a seat for which AMQ has never recorded
a conversation. Portable hooks treat empty stdout as no opinion;
`{}` is not a valid no-op
response. Remove only AMQ's plugin with
`amq-remote agy uninstall-prompt-hook`. Run that uninstall step **before**
downgrading to an older `amq-remote` without the `agy` subcommand.

AMQ reads Codex evidence and capture settings for rollback compatibility but
captures no Codex input. The future Codex writer has a
temporary remote-client limit: owner typing in a thread bound to the phone
channel will not be captured; detaching makes terminal input eligible for that
writer. A later hook that proves turn origin can narrow the refusal to remote
turns.

A terminal must match its live target, instance, native session, and
harness-specific report. The hook sends a metadata-only probe and optional
content on one connection. It transmits prompt words, an event ID, or a
digest only after consent on that channel. The endpoint binds consent to the
target, instance, native session, and a generation. Attachment replacement
closes older channels for that target. Rebind and endpoint shutdown close all
channels before waiting for the content lock. The endpoint checks live consent
before
and after reading content, with a two-second bound, so a native session
switch or capture-off between those checks stops before the prompt handler.
It checks the binding again before writing. The content frame does not run
the grant handler again. Other traffic keeps metadata-only prompt and grant
handling, including when capture is disabled or fails. Disconnecting with
`/amq-remote off` (`amq-remote detach --self`) does not turn capture off;
turn capture off to stop it.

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
by lifecycle messages protect evidence. Unknown, unverified, conflicting, or
referenced records remain. An unreadable owner-history record stops the
retention run, and nothing after that point is deleted; the error names its
path. When the failure is present during preview, it prevents all retention
deletion. During `amq cleanup --history-*`, a preview failure also stops the
command's temporary-file cleanup. Every lifecycle action is also
protected by its message ID and filename. Real history deletion is restricted
to the paths selected by its preview. The preview binds each approved path
to its verified bytes and physical file identity. Execution revalidates the
complete current copy group against that approved plan. Discovery accounts
for every sibling before parsing or approval filtering, including groups
with only parked copies and no visible original. Ordinary and parked copies
are assembled before deletion selection. The one comparison source is a
normal, verified record in the owner's `outbox/sent`, from the local owner
with an empty `FromProject` and a filename matching its header ID. Inbox and
parked copies are evidence to compare, never canonical proof. A parked copy
is removed only when a verified owner-outbox record matches it; without that
source the whole group remains. An unreadable, unverifiable, or disagreeing
sibling also keeps its whole group. An added, changed,
replaced, unapproved, or unverifiable copy keeps that whole group and reports
a per-group error; an independent approved group can still be removed,
including a group from another capture seat. An unreadable copy stops the
run at that point, as described above. Pruning validates and stages the complete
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
capture or lifecycle lock rechecks the enabled binding, ingests staged records,
and verifies complete owner messages before making them visible. A malformed,
conflicting, or unbound staged record remains hidden and is kept. A conflicting
staged record is parked as a retention conflict, never deleted as a duplicate.
A failed record is logged and the next record is attempted. Crash recovery
accepts only regular files with valid message or conflict names. If a new
original conflicts with a staged copy, recovery parks the conflict under a
unique hidden name and logs both paths once. Conflict preview requires valid
proof for the capturing seat. A parked copy is selected with its record or
when it expires, and public deletion requires every copy of its selected group
in the approved plan.
`amq doctor` reports the retained conflict count and staged captures older
than one cleanup slice. It explains that the next owner message takes in valid
staged records whose original recording binding still matches. A retained count
can have other causes, including disabled recording or a read/rename failure.
The conflict row links to this section.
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
amq instruction show --root /path/to/queue OR-12 --json
```

The zero-padded spelling of `OR-12` resolves the same owner record. Owner
aliases print with at least four digits. Standing orders use `S3`, without
padding. The alias kind follows the original record: todos, captures, and
plain owner decisions use OR; a native standing-order decision uses `S<n>`; a
terminal capture keeps its OR number after promotion to any type. Only local
owner-channel records receive aliases. A todo routed to another project and a
decision carrying both `standing-order` and `standing-order-withdrawn` receive
none. A withdrawal carrying only `standing-order-withdrawn` remains a decision
and receives an OR alias. Alias lookup reads `<base-root>/meta/display-aliases.json`. This
release reads and writes that index. Start numbering on an empty base root
with:

```sh
amq instruction start-numbering --root /path/to/queue --me user --json
```

The command is owner-only and idempotent. It refuses a base or session that
already has owner records: import the existing numbers first. It also refuses
a session root. For a root that already has native records, preview and
confirm backfill from the unpinned owner terminal:

```sh
amq instruction backfill --root /path/to/queue --me user --dry-run --json
amq instruction backfill --root /path/to/queue --me user --confirm <plan-sha256> --json
```

The preview binds the exact assignments and shows counts and number ranges.
Missing native records append in `(created, canonical ID, target root)` order.
Imported and existing native aliases never move, so native source times do not
interleave with legacy imported numbers. Import first, then backfill. A later
import whose legacy numbers overlap backfilled numbers refuses with
`duplicate_number` instead of moving aliases. Confirmation scans before the
alias lock and rechecks only history filenames under it. A changed history is
scanned again after releasing the lock. Three changing attempts refuse with
`history_changed`. One atomic write commits the batch. After confirmation,
new native records number exactly as after `start-numbering`; running
`start-numbering` later returns `started: false` without rewriting the
sidecar. A changed plan requires a new dry-run. Repeating the dry-run and
confirmation after a commit is a no-op.

A native record committed during a backfill can still exceed its 750 ms alias
lock wait and defer its alias. Run backfill again to repair any deferred
alias. Damaged record projections are listed in `skipped` with their reasons;
valid records still receive aliases even when only their lifecycle projection
is damaged. Sessions that cannot be opened or whose owner outbox cannot be
stat'ed are also listed in `skipped`. Sessions without an owner outbox are
ignored. An unreadable inbox under a readable owner outbox aborts the whole
plan. Run `amq instruction list --root /path/to/queue --json` and
`amq doctor --root /path/to/queue --json` to inspect damaged evidence. The
sidecar has a 16 MiB whole-batch limit. An oversized root stays
canonical-ID-only: move future work to a new base root and start numbering
there. Numbering the old root requires a separate sidecar format or retention
change, not a partial backfill.

Backfill reads Claude, Pi, and agy capture records through the same record
path. Claude, Pi, and agy owner input can be captured. Codex owner input is not
captured: configure a Claude, Pi, or supported macOS agy binding first.

Writer use requires a release that contains the display-alias reader. Hosts
that run `amq-zap` on a numbered root need that reader release or newer.
The reader requires only `schema` and `aliases` and ignores other top-level
fields inside schema 1. A native rewrite preserves every unrecognized
top-level value as raw JSON.

The native writer allocates after the canonical owner-outbox or capture commit.
It never changes an existing alias. The canonical record and alias index are
separate commits, so a crash, lock timeout, or staged capture can leave an
alias missing until a later backfill. This never rolls back the canonical
record. During a pending import, a native record still commits without an
alias. Rerun the pending import to clear the reservation. Import completion
does not allocate an alias for that native record. Run backfill after the
import completes to allocate it. Later native records can receive aliases
after the import completes.

Writer fields have these meanings:

| Field | Meaning |
| --- | --- |
| `next` | The next unused positive number for each kind. It is greater than every allocated or imported number of that kind. |
| `import_pending` | True while one reserved import is incomplete. Native records still commit without aliases. Rerun the pending import to clear the reservation, then run backfill for those records and allow later native aliases. |
| `import_batch` | Present only while pending. `sha256`, `max`, and `reserved_at` bind the exact bundle and its reserved maxima. |
| `last_import_abort` | Reserved for a future import abort. This release preserves it but never writes it. The reserved range stays used, so numbers are not reused. |

The base root holds the writer lock. Alias and owner-evidence locks are never
nested: send and capture allocate only after releasing evidence locks. Zap
admission remains outermost. Cleanup and archive scans do not take the alias
lock.

The base root holds the only sequence for itself and its sessions. Each alias
target stores `root` (`base` or `session/<name>`) and the canonical `id`.
Lookup never reads across roots. If the record belongs to another session, the
command refuses with the exact `--session <name>` rerun. For a base record
viewed from a session, rerun without `--session`. A copied message ID in
another root does not inherit the alias.

Aliases are display-only. All instruction writes require canonical IDs. A bare
alias or malformed alias is a usage error, never a same-named file lookup. In
the rare case that a canonical file itself has an alias-shaped ID, reach it
only with the qualified `<root>#<id>` form.

The optional returned qualifier is `<root>#<message-id>`. A qualified namespace
must match the selected queue root. Without one, lookup uses only the root
selected by the command. Use the existing owner-routing options to select an
explicit root or session.

Lookup acquires a delivery-root capability, reads the matching owner message,
and requires every retained copy to agree. Raw bytes are not rewritten during
lookup. It does not claim or move inbox messages, write receipts, create DLQ
entries, or create alias state. An unknown record, disagreement between copies,
or invalid capture metadata fails closed. An unknown alias exits 3, a
wrong-root alias exits 5, malformed alias input exits 2, and an unavailable or
colliding index exits 6. An alias for a record of another kind exits 3 with
`wrong_kind`. A missing or bad index never blocks canonical lookup.

A process that can write the queue root can swap alias targets. An alias is not
owner proof. Check the returned canonical `record.id` and act on that ID.

`amq-zap` treats the base-root sidecar as portable state and keeps its lock
local. Export, import, and reconciliation preserve the sidecar bytes at the
destination and remove them from the retired source. Moving a family to a host
with an older `amq-zap` fails closed without deleting the aliases.

Useful JSON fields are:

| Field | Meaning |
| --- | --- |
| `record.id` | The root-qualified immutable message ID. |
| `record.words` | The parsed stored message body. |
| `record.kind` | The actual original AMQ kind; raw native capture is `event`. |
| `record.body_sha256` | SHA-256 of the exact stored body. |
| `record.display_number` | The stable display alias for this root and canonical ID, when allocated. |
| `record.display_status` | `ok` when an alias is shown; otherwise `unavailable`. |
| `record.display_reason` | Why this record has no display alias, including `not_allocated` or `not_initialized`. |
| `alias_input` | The exact alias supplied by the caller, when used. |
| `display_status` | In an alias-error object: `malformed`, `not_found`, `wrong_root`, `unavailable`, or `collision`. |
| `display_reason` | In an alias-error object: the machine-readable failure reason, including `wrong_kind`. |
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
tool call. With `--verify-owner`, AMQ prints the complete JSON result and then
returns exit 6 (`action required`) unless `owner_verified` is true. The JSON
preserves the record and the missing or invalid proof state. This exit reports
the requested origin check only and never grants execution permission.

See the [generated CLI reference](cli.md#amq-instruction) for the complete flag
and argument syntax.

## Imported owner history

Validate or import a generic owner-history bundle from an unpinned owner
terminal:

```sh
amq instruction import --from bundle.json --expect-sha256 <digest> --dry-run --json
amq instruction import --from bundle.json --expect-sha256 <digest> --json
```

The command requires the base root and the SHA-256 of the exact bundle. The
bundle schema is `amq/owner-history-import/v2`. Its `source_record` is opaque
JSON text with a separate SHA-256; AMQ does not interpret source-specific
fields. The dry run lists source-open words and canonical IDs without writing
queue files, caches, locks, aliases, or reservations. Dry-run standing-order
IDs are provisional and can differ from the IDs written by the real import.

A real import reserves the exact digest and maxima, commits canonical
records, then writes aliases and clears the reservation in one atomic sidecar
write. A closed standing-order pair publishes its withdrawal before its
canonical order, so an interrupted pair cannot expose an active order that is
already withdrawn in the bundle. Targeted standing-order notices follow those
commits. This starts numbering on an existing root. The next native number is
the highest imported number plus one. Rerun the same bundle after an
interrupted import: committed messages and aliases are idempotent, and the
numbers do not change. If a withdrawal commits after the reservation, the
matching pending bundle still finishes: it keeps the withdrawal, writes the
remaining records, and sends no add notice for the withdrawn order.

For `kind: "owner_record"`, the reader accepts immutable imported records
from the owner's `outbox/sent`. They use native kind `status`, low priority,
passive notice, the `pinned` label, and `context.owner_import`. The typed
import evidence supplies the historical record kind and state. The canonical
ID ends in `_import_<hash>`. An identical replay is a skip. Changed words,
timestamps, or source facts are conflicts. Normal cleanup retains the pinned
history.

A stored owner-record row with invalid import evidence shows `invalid_proof`;
a foreign sender shows `not_owner`. These bad rows do not hide other valid
rows, and `ProjectAll` reports the same codes as open mode. A row with a
future import evidence schema is skipped by design. A missing owner outbox
fails the plan with a typed error instead of creating one.

Owner-record evidence is not a native owner capture or promotion. It has no
assignee, execution permission, owner approval, lifecycle clock, unread mail,
receipt, wake, phone post, promise alert, floor notice, digest entry, or
Requests row. Board actions and native lifecycle writes refuse it. A later
owner action must create separate native evidence.

### Standing-order records

A bundle record with `kind: "standing_order"` keeps its S number and uses
`record_kind: "standing_order"`, state `active`, `withdrawn`, or `replaced`,
and scope `all`, `role:<name>`, or `session:<name>`. A replaced record names
its successor in the same bundle. Its exact words, timestamps, source record,
and digest remain in the bundle and the dry-run or result JSON.

Supported records use the native standing-order shape: an owner decision
in `standing-orders`, the `standing-order` label, and the existing role or
session audience context. `context.standing_order_import` records the source
system as `source` and the SHA-256 of the first importing bundle as
`bundle_digest`. Later replays keep that digest. This separate key lets
released readers keep treating `owner_import` as owner-record evidence.
Withdrawals use `standing-order-withdrawn` and `refs`. S aliases target the
canonical order. Current native readers therefore read active orders,
replacements, and withdrawals without a format migration. Canonical owner
copies are outbox-only. Unlike an interactive self-send, the import creates
no owner inbox copy or unread owner mail. An import reads the mailbox files,
not the board snapshot, so a prune on the board does not change a later
replay.

The explicit digest-checked import from an owner terminal is the owner act,
with the same authority as `amq send --me user`. The board can withdraw or
change an imported order. A later snapshot that lists a withdrawn or changed
order as active fails the whole import; this fail-closed check leaves the
queue unchanged. If an import stopped before it cleared its reservation,
rerun the same bundle first. After the reservation is cleared, a bundle that
lists a withdrawn or changed order as active refuses; export a new snapshot
and import that.
Its import provenance remains on the canonical record.
Delivery is advisory only. Each matching seat receives its own
low-priority passive status notice and sees the exact order in its next
SessionStart. A successor's notice references its predecessor. There is no
wake, phone post, request, receipt, reminder, promotion, or execution
permission. Fresh closed history sends no notice. A later snapshot withdraws
an order activated by an earlier import. A session scope absent from the
current roster writes the order with zero notices.

Records with a nonempty `gate` or a `project:<key>` scope stay source-only:
no message, alias, notice, or authority is created. Their S numbers still
advance the counter so later native orders cannot collide with them. Source
fields never prove owner authority.

Deterministic identity suffixes make canonical writes and per-recipient
notices resumable without duplicates. Fresh-history withdrawals carry
`standing-order-fresh-history`; later imports read that stored marker instead
of deriving the decision again. The reservation timestamp classifies a
withdrawal only when it is first written. Each new file gets a current ID
time, including a delayed resume; existing files keep their IDs through stable
suffixes. Canonical historical `created` values are normalized to UTC
RFC3339Nano. Notice `created` is the send time, with the historical order time
in `order_created_at` or `order_closed_at` context. Incremental caches
therefore see new files. Notices carry the standing-order retention labels,
so cleanup does not make a later replay deliver them again. A later snapshot
with identical facts is a no-op; changed stored facts are a conflict.

The bundle additions are `kind: "standing_order"`, `scope`, and `gate`.
Dry-run and result records add `scope`, `disposition` (`active`, `history`, or
`source_only`), `withdrawal_id`, and `notice_count`. The result's `counts`
adds `source_only` and `notices`. A dry run reports pending notices; a real
run reports the notices it sent.

## Promises and due times

A promise belongs to one promoted instruction and its assignee, the doer. Its
identity is `<instruction-message-id>#<number>`. Lifecycle actions
`promise_add`, `promise_redate`, and `promise_close` project the promise text,
current due time, optional trigger, state, re-date history, and close evidence.
Every mutation names the expected current lifecycle action. A stale action,
duplicate sequence, closed promise, or actor other than the assignee conflicts
and writes nothing. Closing a promise does not resolve the instruction.

Use `amq instruction promise list --json` at the owner terminal to inspect open
promises; `--all` includes closed promises and `--instruction` selects one
instruction. Add, re-date, and close require the instruction's assignee and
the exact `--expected` action ID.

A non-merge commit whose subject does not start with `Revert "` can propose a
close when it is reachable from the selected base and has an exact
`Delivers: <instruction-message-id>` trailer. A later
commit on that base whose message contains `This reverts commit <full-sha>`
withdraws the proposal. A re-land carries its own trailer.

At the owner terminal, `amq instruction promise evidence --json` lists proposals
without writing. Its day window (1 to 3650) and commit cap bound the Git read.
Reaching the cap or Git output bound is an error with a `narrow --days` remedy.
An instruction with multiple open promises produces a review row, not an
implicit choice. SHA-256 repositories are refused.

The assignee confirms a proposal with `promise close --delivers
<full-commit-sha>` and the exact `--expected` action ID. `--repo` and `--base`
are valid only with `--delivers`. The writer revalidates the commit, trailer,
reachability, later reverts, and single open promise before the normal
lifecycle compare-and-swap. `close_reason` stores the full commit ID, base name,
and subject as the assignee's delivery claim, not independent proof that the
work landed. A subject stays whole unless the close reason would exceed the
64 KiB promise text limit; a longer subject ends at a rune boundary with `…`.
No automatic close path exists.

Each re-date requires a reason and appends the previous due time to history.
From the third re-date onward, the reader requires a non-empty escalation ID
and stores it as given. A missing ID makes only that instruction a history
error; other instructions still project. The reader does not look up the
question because its state can change after the re-date.

Before writing a third or later re-date, the writer checks that the question is
from the same doer to `user`, is unanswered and unsettled, and carries
`context.task_ref` exactly equal to the instruction message ID. Its options are
exactly `GO` and `NO GO`. Missing, answered, settled, unrelated, wrong-sender,
wrong-recipient, or indeterminate questions refuse that write.

An open promise is overdue when the current time reaches its due time. The
`promise_overdue` floor problem starts with `PROMISE OVERDUE` and shows only the
promise identity and due time. Promise text and re-date reasons stay in the
owner-only instruction view. The notification dedupe key is instruction ID,
promise number, and due time. A re-date produces one new incident; a future
re-date or close clears the previous problem immediately.

## Owner write identity

The shared owner-proof guard checks the acting terminal before owner evidence
and board mutations. When set, `AM_ME` must be canonical. The guard refuses a
set-but-empty or noncanonical pin, reserved `user` assertions, and marked
agent sessions for owner-only actions. It binds `AM_ROOT` to the exact
physical queue tree. There is no force path.

`amq-board` applies the guard to dismiss, undismiss, attach, detach, cancel, reopen,
retro assignment, Claude list binding changes, browser answers, owner actions,
owner session launches, gate denials, and away-period changes. It checks the
board store's base root before session routing. The
session router owns the child root after that check. Read-only `catalogue` and
snapshot reads remain available to agent sessions.

Browser checks use the identity of the `amq-board serve` process, not the
process that sends the HTTP POST. Any local process that can read the served
page can copy its write token and post as the serving owner. Start the board
only in the intended owner terminal and keep its URL private. Browser identity
refusals return HTTP 403 with a fixed public reason. Detailed root paths stay
in CLI errors, never in the page response.

Away periods are board-only owner writes. Start and **I am back** have no agent
or CLI route and use the same fresh-login and owner-proof checks. Away pauses
only non-ruling owner question and overrule clocks. Rulings keep their default
time. Phone mentions, message deadlines, agent work, notifications, and
delivery stay unchanged.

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

## List the words captured at your seat

Run `amq instruction list --mine --json` from a pinned agent seat. The command
uses only its pinned queue, base, and handle. It refuses `--me`, `--root`,
`--session`, `--ignore-session-pin`, `--state`, `--include-deviations`, and
`--strict`. A pinned owner terminal,
an unpinned shell, and a pin that does not match its queue are refused. The output is one object:

```json
{"records": [...], "unattributed": 0, "permission_to_execute": "not_granted"}
```

`records` holds each capture in that queue whose source seat is this seat,
with its lifecycle and display alias, in the same row shape as
`amq instruction list --json`. Use the listed `message_id` to promote the
capture. Captures of other seats are not listed. A capture that was staged
while a cleanup ran is listed only after the next capture or lifecycle change
takes it in.

Each row also has `verification`, the source check that `promote` applies, in
the shape that `amq instruction answer` returns. `promote` refuses a capture
whose `verification.state` is not `verified_terminal`, and
`verification.reason` says why. Examples are a capture whose words no longer
match their digest, or a capture stored under the physical path of a queue
that the seat reaches through a symlink.

`unattributed` counts the owner records in the queue that name no valid
agent seat. These are the records with an error and no readable capture, for
example a capture type that a newer release writes, an import with an invalid
proof, or an owner message whose lifecycle cannot be read, and the readable
captures whose source seat is empty, is not a valid agent handle, or is the
owner handle. They may belong to any seat, so the command gives only
their number, never their ID or words, and still lists this seat's readable
captures. The owner terminal sees them with `amq instruction list --json`.
When any file in the owner history of the queue cannot be scanned, the
command lists nothing and exits with code 6. Reading leaves mail and receipts
in place.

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
instruction. The owner instructions page's Done button uses this existing
`resolve --state done` operation.

`resolve --state withdrawn` records an owner-only withdrawal. The owner
instructions page's Drop button uses this operation and its durable
owner-action journal. Only the unpinned owner terminal can drop an open
instruction; stale IDs and agent channels are refused before writing.

Ask again reuses ordinary delivery instead of adding a lifecycle operation.
It sends the exact current words to the current assignee as a todo referencing
the instruction ID:

```sh
amq send --me user --to <assignee> --kind todo --refs <event-id> --body @words.txt --json
```

The instruction stays open and its current ID does not change. The message
format appends a final newline when the captured words do not end with one;
no other text is added.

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

The board retains the newest 128 deviated rows within the sidecar room left
by current open and error rows, including promise text, and reports how many
rows were omitted. Current open instructions are independent of that cap,
including their overdue alerts. If history is too large to read, the open rows
still show and the page says the history was not read. When an older CLI
rejects `--include-deviations`, the board retries open-only only for that exact
unsupported-flag usage error. Other read errors leave the owner instruction
read unavailable.

For the board's overdue clock, dispatch the order with a direct reference:

```sh
amq send --me lead --to coder --kind todo --refs <event-id> --body "Implement the order"
amq send --me coder --to lead --kind status --refs <todo-id> --notify passive --body "Progress"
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

Promotion, resolution, acceptance, and supersession are `event` messages with
low priority, passive notification, structured `context.instruction_lifecycle`,
and immutable `refs` links. An agent action commits its sender outbox before
owner-inbox delivery. An owner action commits directly to the owner outbox and
needs no inbox redelivery. An agent outbox-only copy after a crash or a refused
owner delivery has no lifecycle effect. An agent action's ID is the creation
stamp of its first attempt, then `_lifecycle_` and a hash of its actor,
instruction, expected ID, operation and normalized content. `Apply` gives
every agent action this ID and refuses any other. A retry of the same action
lists the sender folder once by name, opens only the name that carries its
hash, and keeps the first stamp. The retry runs the write checks again and
delivers the waiting copy, which then counts once; the command prints the
delivered action ID. Two names with one hash are a conflict. A different
action at the same expected ID is checked on its own, and a waiting copy that
it makes stale stays without effect.
Projection uses only the acting sender's matching outbox copy, so agent work is
not credited to `user`. The channel field is an unpinned-terminal convention,
not a signature.
No lifecycle record grants approval or execution permission.

Run `amq instruction list --json` from the owner terminal to read every record
and its lifecycle in one command. It uses the same owner-routing and pinned-root
checks as `instruction show`, does not claim messages, and returns `[]` when no
records exist. Add `--state open` to read only promoted or imported open records.
That mode reuses a header only when its settled device, inode and ctime
identity is unchanged. A recent file is always read, so same-size,
same-mtime replacement cannot hide a new promotion. Platforms without a
kernel change time always read. Empty and legacy-only roots write no derived
files. The board runs the open-only command when its held publication contains
lifecycle evidence. Every pass, idle watch passes included, runs it, so a
recovered or replaced source shows on the next pass. A separate all-records
read runs when a base-root capture or lifecycle row is new or changed, after
another writer's publication, after a failed read, and on an hourly interval.
The sync run memoizes its result, so idle passes neither rerun the command nor
reopen capture evidence. It keeps creation times for all unpromoted captures
whose immutable words and origin pass `Verify().OwnerVerified`, including
recent captures, so ageing past 15 minutes needs no new read. Session-root
captures neither trigger nor contribute to this read. The hourly read runs even
when history holds no capture, repairing pruning that temporarily hides them.
The owner Instructions view reports their count and oldest age as information,
with the base-root limit stated in text, HTML and JSON. It creates no Floor
problem, check failure or notification. A failed source, history, all-records
or capture-evidence read says `not read`; its JSON count is null, never zero.
This state is independent of the open-instruction read, which keeps its own
not-read state and never retains stale open rows. Promoted and resolved records
do not count as unrecorded. No mailbox message is modified. Only candidate
records get the fail-closed lifecycle projection. Capture retention can leave
historical gate evidence after mailbox deletion, so a later read returns zero.
History size pruning can temporarily undercount, including zero, until the
hourly read repairs it. A capture deleted from the mailbox can stay in the
count for up to an hour because its history row remains until that read.
If capture times would push the owner sidecar past its size limit, the
instruction rows stay and the summary says `not read`.

Instruction rows are owner-only. The words are the owner's. A captured row
labels its source seat as `typed_in`; a legacy record omits that seat. The
promoter comes from the existing lifecycle record. Rows stay out of the shared board snapshot
and journal. A generation-bound mode-0600 sidecar reattaches them only after
the owner-proof check, so a non-owner reading an owner-generated snapshot gets
no instruction rows in static HTML or JSON. The sidecar's separate `unrecorded`
and `unrecorded_read` fields contain only capture times and their read state;
public owner JSON receives only the computed count, oldest age and base-root
scope. Both fields follow the same owner-proof attachment and clearing rules.
An independent mode-0600 revision
marks every quiet owner-state update. Live-view caching reloads when that
revision changes, even at one snapshot generation and freshness stamp. An
unchanged owner result keeps its revision. A pending revision precedes the
sidecar write and the matching revision follows it, so readers cannot cache a
new revision with old content. A failed write removes the revision and leaves
older rows ineligible. Stable Lstat identity avoids a content read; unstable
metadata requires a bounded, validated content hash and a failed read is
unavailable. The model, pane, and embedded page model carry an opaque
`overlay_revision` hash so an open tab refreshes when only this state changes.
Observed invalidation clears the instructions DOM before the HTML refresh;
a failed or mismatched response leaves the new revision unaccepted for retry. A
cleared overlay is retried even when the server returns to the last accepted
revision before a matching page arrives.
A degraded reload clears owner rows while retaining public facts; recovery
uses the same signal. Shared history `derived.summary`
can retain capture words on main and in this version; that existing storage
limit is unchanged. A missing, corrupt, or mismatched sidecar or revision is
not-read evidence. The sidecar uses the same local OS-user trust
model as the queue files; another process running as that user can forge it.
Floor alerts name the instruction and elapsed time but never its words;
details stay in the authenticated owner view. Progress resets only for the
assignee seat in the instruction record's canonical session, the base root; the
same handle in a session root is another seat and does not reset it.

For a batch view, `instruction.ProjectAll(root)` returns `[]Projection` over one
header-filtered history scan. Each `Projection` holds one `Record` and
`Lifecycle`. Per-record lookup/projection failures set that projection's `Err`
and a typed `error_code` (`not_found`, `not_record`, `unauthorized`,
`invalid_action`, `invalid_proof`, `not_owner`, `unsupported_proof`, or
`conflict`), without a path or raw error text. Only a
whole-history scan failure returns the function error. `ProjectAll` uses
original instruction IDs, not lifecycle action IDs. Ordinary owner messages with these reserved context keys can only be
written through the instruction command.

`context.owner_relay` is reserved for owner relays. `amq send`, `amq reply`,
`amq-bridge put` and `amq-bridge enqueue` refuse it in any letter case. No
command writes or checks a relay yet.

## Shared evidence commits

`instruction.CaptureThread` names the `owner-instructions` thread used by
owner evidence and its linked records.

A writer that commits lifecycle references protecting raw evidence must use
`instruction.WithOwnerEvidenceLock(root, commit)` with the authorized delivery
root. Publishing the reference and changing evidence therefore use one shared
serialization boundary. Lock acquisition has a bounded wait. Terminal capture
waits up to two seconds on its asynchronous observation path, below the Claude
prompt hook's four-second command budget. Other evidence writers keep the short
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

**SHORTCUT:** a pinned lead's own tool shell can use its live Claude endpoint
to mint owner evidence as that lead. The endpoint is
mode-0600 and verifies the live binding, but the calling process can supply
the report. This cannot widen the lead to `user` or grant execution
permission, and it does not prove separate human authorship. The upgrade
path is capture only from a process the agent cannot drive.

The lock coordinates storage operations only. It does not promote a raw event,
modify message text, create an approval, or permit execution. Read-only lookup
does not need the lock and does not create it merely to read records.
