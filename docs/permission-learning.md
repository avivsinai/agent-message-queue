# Permission learning

Permission learning groups repeated permission prompts and automatic denials
into sanitized patterns. A pattern key contains an opaque digest of the
canonical repository root, the riskiest command part, and the risk class. The
redacted project label is display metadata, not identity. Prompt and denial
are sources on the same record, not separate keys. The same command in another
project has a different key because its settings can differ.

The owner-terminal flow records decisions to **keep blocked**. It does not add
an automatic allow rule, change Claude settings, generate a tool, or bypass the
current permission check. Hard classes never offer allow or tool generation.

## Commands

```bash
amq permissions status --json
amq permissions list [--json]
amq permissions show [--json] <key>
amq permissions decide <key> block
amq permissions reset
```

`decide` and `reset` require an unpinned owner terminal. Agent sessions are
refused through `ownerproof.GuardWrite`. The first verified decision wins;
identical replays are idempotent and conflicting decisions are refused.

When AMQ and a compatible local workflow are installed, the workflow runs
`amq permissions status --json`. Exit 0 with `"owns_questions": true` means
AMQ owns the learning questions and the local workflow only records. An error,
an unavailable command, or `false` leaves the local question flow active.

The current store-and-terminal flow is **record-only**. It reports
`"owns_questions": false` because learning-question publication is not
installed yet. A later change can claim ownership only after publication and
signed answer handling are ready.

## Storage and limits

State lives under `~/.amq/extensions/permlearn/state.json` beneath the AMQ-home
capability. Writes use zap admission, a bounded lock, and atomic replacement.
Records contain pattern metadata and verified owner proof. They do not contain
Shape, Reason, raw arguments, signed event bodies, owner keys, or credential
secrets.

The store holds at most 1,000 records and 4 MiB. At capacity, the oldest
unpublished, undecided pattern is evicted first. A published open question is
never evicted. If no such pattern exists, the oldest decided pattern is
evicted with one digest-only local diagnostic. Corrupt or unavailable state
suppresses publication.
`amq permissions reset` preserves the current file as
`state.json.bad-<time>` before starting fresh; reset is never automatic.
