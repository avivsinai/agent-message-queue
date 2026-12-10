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
| `record.kind` | The actual AMQ kind; raw native capture is `event`. |
| `record.capture` | Optional native capture facts and source locator. |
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
