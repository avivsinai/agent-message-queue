# Permission learning

Permission learning groups permission prompts and automatic denials into
sanitized patterns. A pattern key contains an opaque digest of the canonical
repository root, the riskiest command part, and the risk class. The redacted
project label is display metadata, not identity. Prompt and denial are sources
on the same record, not separate keys. The same command in another project has
a different key because its settings can differ.

Non-Bash tools use fixed allowlisted shapes. Tool input values are
analysis-only and are not stored. Unknown tools store no raw input values.

Permission learning asks once about each new pattern and remembers the first verified answer.
It does **not** apply that answer. It does not add an allow rule, change Claude
settings, generate a tool, or bypass the current permission check. Every stored
decision has `applied=false`.

## Questions and decisions

Queue-backed sessions publish a normal AMQ question. The decision-question
flow renders its phone buttons and verifies the signed answer. Every phone question mentions the
owner. The thread keeps the `permlearn/` prefix and 64-hex digest.
`context.task_ref` is the thread's first 64 ASCII bytes: `permlearn/` plus the
first 54 hex characters. The message format accepts its length, and the phone
answer reconciler still matches the prefix. Options come from `Offered(Class(event))`:

The board does not answer permission-learning questions. An ordinary board reply
would suppress the phone question without recording a choice. The card offers no
options or free text and directs the owner to the phone, or to
`amq permissions decide <key> block` from the project to keep the pattern blocked.
The board POST handler refuses the same answers.

- `Allow (remember only)`
- `Tool (remember only)`
- `Teach (remember only)`
- `Keep blocked`

Hard and unknown classes do not publish allow, tool, or teach choices. They
remain block-only. The question body says that no settings change occurs now.

Publication commits the question ID, thread, creation time, actor, and content
digest before delivery. A restart after that commit republishes the same bytes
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
changes no learning state. Reconciliation consumes only a delivered
decision-question claim and stores its canonical option, question ID and
question digest, answer message ID,
signed event ID, and decision time in one transaction. The committed AMQ
question digest is never overwritten. Signed bodies and owner keys are not
stored.

Owner-answer store and lock failures are retried three times with a two-second
backoff. After the final failure AMQ sends exactly one `Not recorded. Answer in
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
amq permissions reset
```

`decide` and `reset` require an unpinned owner terminal. Agent sessions are
refused through `ownerproof.GuardWrite`. Identical replays are idempotent and
conflicting decisions are refused.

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
exit zero without changing the permission result.

## Storage and limits

Queue state lives under `AM_ROOT/extensions/permlearn/state.json`. Native state
lives under `~/.amq/extensions/permlearn/state.json`. Commands with `AM_ROOT`
open that authenticated queue root and verify its session pin. Writes use zap
admission, a bounded lock, and atomic replacement.

Records contain pattern metadata and verified owner proof. They do not contain
Shape, Reason, raw arguments, signed event bodies, owner keys, or credential
secrets.

The store holds at most 1,000 records and 4 MiB. At capacity, the oldest
unpublished, undecided pattern is evicted first. A published open question is
never evicted. If no such pattern exists, the oldest decided pattern is
evicted. Every actual eviction is logged by key digest only after a successful
write. Corrupt or unavailable state suppresses publication.

`amq permissions reset` preserves the current file as
`state.json.bad-<time>` before starting fresh; reset is never automatic.
