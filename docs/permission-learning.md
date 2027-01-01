# Permission learning

Reference for owner-consented permission learning within **Action policy**.
The one-way-action gate owns irreversible-call classification; see
[One-way actions](one-way-actions.md) and
[Architecture](architecture.md#parts-and-bounded-contexts).

Permission learning groups permission prompts and automatic denials into
sanitized patterns. A pattern key contains an opaque digest of the canonical
repository root, the riskiest command part, and the risk class. The redacted
project label is display metadata, not identity. The canonical full project
root is stored separately for the owner-visible rule. Prompt and denial are sources
on the same record, not separate keys. The same command in another project has
a different key because its settings can differ.

Non-Bash tools use fixed allowlisted shapes. Tool input values are
analysis-only and are not stored. Unknown tools store no raw input values.

Permission learning asks once about each new pattern and remembers the first
verified answer. `Allow (remember only)` writes no settings. Only the separate
`Remember and write user rule` answer writes the exact shown
rule to the owner's user settings and verifies its presence. That option shows
the full rule, final settings path, user-wide persistence, classifier-prose
scope, and the absence of an enforced project boundary. `Keep blocked` writes
no settings. No answer changes the current permission check, generates a tool,
or bypasses managed policy.

## Questions and decisions

Queue-backed sessions publish a normal AMQ question. The decision-question
flow renders its phone buttons and verifies the signed answer. Every phone question mentions the
owner. The thread keeps the `permlearn/` prefix and 64-hex digest.
`context.task_ref` is the thread's first 64 ASCII bytes: `permlearn/` plus the
first 54 hex characters. The message format accepts its length, and the phone
answer reconciler still matches the prefix. A soft class without an exact
rule publishes four record-only answers: `Allow (remember only)`,
`Tool (remember only)`, `Teach (remember only)`, and the recommended
`Keep blocked`. Hard and unknown classes publish no question. A soft class
with an exact rule uses the three-answer shape below.

The board offers `Keep blocked` for a record-only question. Two clicks on the
same live card record board proof and close the question through the ordinary
settled-through marker. If close fails, retrying the same choice only retries
the close; it does not record another decision. A question with an exact rule
also offers `Remember and write user rule`. Its passkey challenge binds the
question, exact rule, settings path, link route, and file identity. After
passkey verification the board
re-checks the delivered bytes and settings identity, records board proof,
applies the exact rule, and closes the question. An apply failure logs the
question, leaves it open, and shows a retry reason. Fix settings and confirm
again with the board passkey to finish the recorded write. If an editor-style
replace changes the settings identity and blocks that retry, `Keep blocked`
replaces the unapplied write and closes the question. An applied write cannot
be replaced. If write intent exists or the rule may already be present, Block
refuses and asks for passkey retry. Board passkey retry completes the same
question and rule from any device, including a phone-recorded pending write.
A mid-apply crash followed by an editor-style replace still needs a manual
settings fix. Retry finishes only apply and close. An ordinary board reply
remains refused because it would suppress the phone question without recording
a choice. The terminal never writes an allow rule. Remember-only choices stay
on the phone or in the terminal question flow.

The three-answer shape adds `Remember and write user rule` with the exact
rule and final settings path in its signed option text. Phone publication and
apply emit this shape. The write option is absent when the approved action has
no faithful bounded shape. Records carry `project_root` and `action_exact` so
events retain their project and exact-action eligibility. Those fields do not
authorize a write. An older v0.274.0 rewrite drops both fields, and repeating
the same event does not restore them, so that event remains record-only.
Terminal `amq read` displays the option text in JSON frontmatter, so `&`,
`<`, `>`, and quotes use JSON escapes; board and phone show the same bytes
through their normal renderers. `amq permissions decide <key> write` is
always refused. Terminal decisions accept only `block`.

A phone write answer starts a 15-second Undo window from the machine agent's
receipt time. It records no learning decision and writes no settings during
that window. Commit runs after a further five-second delivery grace. `Undo`
before commit replaces the choice with signed Remember-only proof and writes
no settings. The answer can reply to the original question or its hold notice,
including after the question moves to done. If no decision is recorded yet,
a late process resume, laptop sleep, or forward clock jump starts a fresh
15-second window and repeats the notice. A recorded write finishes instead of
re-arming; Undo then names the recorded write and the `amq permissions forget`
command. A relay slow enough to exceed the sleep threshold keeps re-arming the
window instead of committing; restore timely delivery to finish the write. A
write recorded without a hold is never auto-applied after upgrade; restart the
machine agent before using the write choice. During a mixed upgrade, a machine
agent running v0.281.0 or v0.282.0 can keep showing `Writing in 15 s` without
a decision or settings write until it restarts. Restart the machine agent
after the upgrade so held writes complete. A process running v0.276.0 to
v0.280.x can instead record `applied=false` and close the answer without a
rule or warning; use `amq permissions show <key>` and restart instead of
treating that outcome as Remember-only. On those versions, a failed first
apply followed by the new binary starting within two seconds of that failure
can write without an Undo window.

Phone Deny requires two distinct signed events. The first arms confirmation
only in memory; the second must reply to the confirmation notice. A restart or
a one-minute expiry clears the arm. The same event delivered twice cannot
confirm Deny.

## Auto-mode allow rules

Claude Code documents `autoMode.allow` as an array of prose rules in
[`~/.claude/settings.json`](https://code.claude.com/docs/en/auto-mode-config#override-the-block-and-allow-rules).
The [settings documentation](https://code.claude.com/docs/en/settings#find-or-create-your-settings-files)
states that `CLAUDE_CONFIG_DIR` moves the user configuration directory. The
Claude hook resolves the full final settings target and records it in the
visible question. When the original `settings.json` is a link, the question
also shows `via <link>`. The question binds a digest of an existing file's
device/inode identity. Apply and forget resolve the whole link route again
under the final target's lock and refuse a moved link. Each AMQ atomic write
records its old-to-new identity transition in the shared sidecar before the
rename, so other consents and a post-write replay can continue. A refused
transition leaves the settings bytes unchanged. Any other replacement is refused while the exact rule is present.
If that rule is already absent, forget retires only this queue's reference
and records the tombstone without changing settings. An absent file at
consent permits AMQ to create that exact path. Platforms without file
identity support produce a record-only question. Apply, show, forget, and reset use only the
stored identity, not the login service or terminal environment. Apply
re-verifies the delivered question bytes, committed digest, and visible
identity before writing. A relative
`CLAUDE_CONFIG_DIR` produces a remembered-only question. AMQ never writes
project, local, or managed settings. Codex, Pi, and agy have no learned-rule
writer because they have no Claude-style settings allow list.

The question displays the complete prose rule before the owner answers. The
fixed template names the tool, the exact normalized action, and the canonical
full project path. It does not reconstruct raw tool input. Original parsed
shell segments decide eligibility before display masking, and only a boolean
is stored. Any compound, directory-changing command or option, repository
location override, or unknown analysis clears that boolean. Plain `git fetch`
can offer a rule; `cd ../other && git fetch` cannot. Argument-bearing commands
such as `kill 1234` and `go test ./...` also produce no exact-action rule.
Display text is still cleared before storage. Record-display controls and
newlines become spaces, backticks are escaped, wildcards and shapes over 200
bytes are refused. A tab, newline, or other control or format character in the
original action makes it write-ineligible. Empty, wildcard, masked, unbounded, partial, or oversized
shapes produce no write option but still allow a record-only question. Tool
names must match
`^[A-Za-z0-9_-]{1,64}$`; the project path must be clean and absolute. Unsafe
names produce a remembered-only question. The signed question digest binds
the exact rule text. Approving in one full path does not approve another
repository with the same folder name. The user settings file and the learning
record therefore contain that local path. Settings paths are bounded to 512
bytes, rules to 1024 bytes, and the signed consent summary to 2300 codepoints.
Before delivery AMQ also measures
the body and every option with space for the phone's fixed text. If the whole
question exceeds 3000 bytes, it publishes the released record-only choices. Symlink aliases of the same final settings
target count as one shared destination; a link that moves after consent is not
such an alias. The original path is retained before any parent
canonicalization, so a moved settings-directory symlink also refuses apply and
forget. One `.amq-permission-rules.json` sidecar beside the final settings file
tracks write intent and verified AMQ ownership across queue roots and HOMEs.
Its `.amq-permission-rules.lock` serializes updates. The atomic rename returns
the committed temporary-file identity inside the settings lock. After
unlocking, AMQ verifies the exact rule at that pinned identity before it
finishes the registry and queue receipts. An outside replacement fails that
verification, leaves the rule intact, and records no AMQ ownership. AMQ therefore writes one
sidecar in the Claude config directory, mode 0600. It retains the newest 64
identity transitions after rule references are gone, so an earlier consent
still works after a later forget. The sidecar is removed only when both rule
references and identity transitions are empty. Once AMQ has written the
file, its sidecar therefore remains even with no rule references. A pinned
identity older than the retained 64 transitions refuses with
`auto-mode settings file identity changed after consent`. A queue record or
one HOME alone is not proof that no other live record uses the rule.

The owner-side machine agent holds the existing settings lock, preserves every
unrelated byte, and atomically replaces the file. It adds `$defaults` only
when it creates the allow list; an existing list keeps its current entries.
A settings symlink is resolved to one regular target for publication, reading,
and writing. Before rename, AMQ re-reads and compares the file and retries a
bounded three times if Claude Code or another writer changed it. Claude Code
does not take AMQ's lock, so a change after the final comparison is still a
race; AMQ never claims cross-writer serialization. Invalid, unreadable,
duplicate-key, wrong-type, non-object, or missing-parent settings are refused
without a write and leave `applied=false`. Apply does not recreate a deleted
settings directory. Forget refuses a missing settings directory without
writing a tombstone, so a later directory cannot inherit that decision.

After writing, AMQ re-reads the file and requires the exact rule. Only then
does it set `applied=true`. This verifies file content only; it does not run
the classifier. A user allow rule is an exception to soft classifier blocks.
It does not override managed hard denies or the ordinary permission system.
Claude Code documents `autoMode.classifyAllShell` as \"Send every shell command
through the auto mode classifier, even ones a narrow allow rule matches.\" The
classifier still reads `autoMode.allow`, so these rules remain in effect. To
check the live classifier, the owner runs `claude auto-mode config`, confirms
the effective rule, and then runs one approved action in headless auto mode.

The explicit write choice commits its signed decision separately from
settings application. State-lock contention remains retryable after three
attempts, including after the decision commits, so releasing the lock allows
the recorded write to finish. A non-lock settings failure leaves the choice
remembered with `applied=false`, sends `Choice remembered. Auto-mode rule was
not verified.`, and does not enter a retry loop.

The option text is identical on the terminal, board, and phone. No writer
emits an `effect` key. `amq send` and `amq reply` decision files limit option
summaries to 200 codepoints. Phone learning consent summaries can use 2300
codepoints. The decision reader still accepts the effect field for
compatibility.

Board write proof carries the channel, question ID, question digest, and
write label, with no answer or event ID. Readers require the exact
question rule and a published decision at or after publication. Phone and
board writes store `kind: write`. A v0.275.0 or older reader fails closed on
the whole learning store. Reset on such a binary moves the store aside, after
which forget loses ownership of AMQ-added rules. Apply phone or board writes
only after every local reader upgrades.

Publication commits the question ID, thread, creation time, actor, content
digest, and any exact rule and settings path before delivery. A restart after that commit republishes the same bytes
and identity. It does not create a second phone ask. After delivery, the
publisher checks that the record still exists and withdraws the ask if the
record was evicted. An indeterminate read or write while marking publication
keeps the live question and reserved identity for retry. Only a positively
decided, unpublished record closes at this stage. A failed first delivery
clears its reservation when no question file exists. Reserved questions older than 14 days are closed and
suppressed during the next publication transaction. A close-delivery failure
keeps durable close intent and retries on a later publication.

At most three questions are open, including committed questions whose delivery
is not yet marked. A fourth pattern stays pending and unpublished until a
decision or expiry releases a slot. It publishes on its next gate event; a
pattern that never repeats does not publish. Closing an unanswered
question releases its slot and suppresses a new ask for seven days. A later
ask uses a new question identity. Replies to a closed or superseded
decision-question claim do not decide the newer question.

Only the enrolled owner can answer a decision question. A different signer
changes no learning state. A sandbox may open the queue root without having
write access to Claude settings. Queue access is not treated as settings
access. Before applying a write choice, AMQ requires the delivered write
option's decoded summary to match the exact rule, final path, link route, and
file identity in state. Reconciliation consumes only a delivered
decision-question claim and stores its canonical option, question ID and
question digest, answer message ID,
signed event ID, and decision time in one transaction. The committed AMQ
question digest is never overwritten. Signed bodies and owner keys are not
stored.

Other owner-answer store and lock failures are retried three times with a
two-second backoff. After the final failure AMQ sends exactly one `Not recorded. Answer in
the terminal.` reply. A failed notice send retries only that notice, never the
owner's answer. A terminal decision that wins during backoff sends one
`Not recorded: already decided in the terminal.` reply. Phone-question close
suppression instead retries until it succeeds; an unanswered close never sends a failure
notice. The first verified terminal or phone decision wins.

`amq permissions decide <key> block` records terminal proof and withdraws the
published phone ask through the ordinary `settled-through` decision marker. For
a queue record, an owner terminal sets `AM_ROOT` to that queue and leaves
`AM_ME` unset. An agent seat cannot use this fallback. A failed withdrawal
remains retryable by repeating the block command.

## Commands

```bash
amq permissions status --json
amq permissions list [--json]
amq permissions show [--json] <key>
amq permissions decide <key> block
amq permissions forget <key>
amq permissions reset
```

`decide` and `reset` require an unpinned owner terminal. Agent
sessions are refused through `ownerproof.GuardWrite`. Identical replays are
idempotent and conflicting decisions are refused.

The `amq permissions forget <key>` command is registered. It fits terminal
Block-only because it only narrows permissions: its lifecycle removes only
the exact rule that AMQ verifiably added and whose text is unchanged. It never
records a terminal write decision. It leaves `$defaults`, lookalike rules, and
every other setting in place. If the same rule existed before AMQ's answer or
an unforgotten decision in any queue uses it, forget leaves it and says why.
The last verified shared reference can remove an AMQ-added rule. A missing or
owner-edited exact rule produces no removal claim. After an external file
replacement, forget refuses while the exact rule remains but reconciles this
queue's reference once the owner has removed that rule, whether the owner
edited the file in place or replaced it. Identity is device and inode only:
an outside save that reuses the same inode on Linux can still match. After
successful removal or retention, the stored decision has `applied=false`.

The shared registry takes its own lock and fails closed when unreadable.
Pre-existing, pending, and crash-uncertain entries are never deleted. AMQ
records ownership only after exact settings verification; write intent alone
is not ownership. Retiring a reference also clears its add intent, so an exact
rule the owner adds again by hand is not removed as AMQ-owned. The removal
decision re-reads the registry and current queue
state under the settings lock. Removal, absence verification, reference
cleanup, and the forgotten-state commit hold that same lock. A durable
forgotten marker refuses a delayed answer retry or verification that would
otherwise reapply the rule. Forget refuses while the link points elsewhere
and works again after the owner restores the consented target.
Forget is permanent for that pattern while learning state is retained: no new
question opens and apply refuses the tombstone. Uncertain ownership does not
receive a tombstone or lose its registry reference. Reset first runs this same
forget path for every live rule. Safe references are retired before their
records are dropped. A shared rule stays for the other queue. An uncertain
rule and its record stay in place, with the settings path and rule printed for
manual cleanup. When forget cannot run, reset keeps the record and prints the
actual error instead. The remove-by-hand instruction appears only for
uncertain ownership.

When AMQ and a compatible local workflow are installed, the workflow runs
`amq permissions status --json`. Exit 0 with `"owns_questions": true` means
AMQ owns the learning questions and the local workflow only records. This
requires a healthy queue-backed store, both `AM_ROOT` and `AM_ME`, a live
mailbox binding with positive liveness proof for that seat, the current
complete Claude gate hook group including `PermissionDenied`, hooks that are
not disabled, an available hook executable, and a readable, enabled gate policy
for that root. An unbound seat records without publishing. Native sessions, unbound
seats, missing hooks, a disabled, missing or unreadable gate policy, an
unavailable command, corrupt state, or an error leave the local question flow
active.

`PreToolUse`, `PostToolUse`, `PostToolUseFailure`, and `PermissionDenied` are
installed together in one atomic settings write. Denied-hook recording and
publication are observational: failures produce a bounded local diagnostic and
exit zero without changing the permission result. The denied hook also closes
the pending gate request of the denied call, so the next exact call asks again.

## Storage and limits

Queue state lives under `AM_ROOT/extensions/permlearn/state.json`. Native state
lives under `~/.amq/extensions/permlearn/state.json`. Commands with `AM_ROOT`
open that authenticated queue root and verify its session pin. Writes use zap
admission, a bounded lock, and atomic replacement.

Records contain pattern metadata, verified owner proof, the canonical project
path, and the bounded prose rule shown in the question. The rule uses the
masked structural Part, not Shape or raw arguments. Records do not contain Shape, Reason, raw arguments,
signed event bodies, owner keys, or credential secrets.

The store holds at most 1,000 records and 4 MiB. At capacity, the oldest
unpublished, undecided pattern is evicted first. A published open question is
never evicted. If no such pattern exists, the oldest decided pattern is
evicted, except that an unforgotten settings-write decision is pinned and
counts against the cap. Every actual eviction is logged by key digest only
after a successful write. Corrupt or unavailable state suppresses publication.

`amq permissions reset` preserves the current file as
`state.json.bad-<time>` before reconciling rules and starting fresh; reset is
never automatic. Reset of an unreadable state cannot run forget and drops
every record after preserving that file. A crash, manual deletion, or such an
unreadable reset can therefore orphan a sidecar reference after these
safeguards. In that case AMQ reports manual cleanup;
the owner inspects `.amq-permission-rules.json` beside the final settings file
and removes only a rule whose ownership is known.
