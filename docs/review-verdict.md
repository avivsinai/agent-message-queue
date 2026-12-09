# Reviewer Verdict Field Specification

This document specifies the persisted `context.review_verdict` field on AMQ
`review_response` messages, its provenance rules, and how readers and
`amq-board` display it.

## Purpose and Authority Boundary

A reviewer seat uses `context.review_verdict` to record a structured verdict on
one exact candidate commit in reply to a `review_request`. This lets operators
and leads distinguish "reviewer replied" from "reviewer gave GO on this SHA" or
"reviewer requested changes on this SHA," including when several agent seats
share one forge account.

The AMQ verdict is strictly the **reviewer seat's report**. It grants **no**
merge authority, release authority, or owner-approval authority:

- Only a forge review by a non-author on the current PR head is a forge
  approval (`reviewDecision: APPROVED`).
- `amq-board` labels the AMQ record **`reviewer verdict (AMQ)`** and shows it
  **beside**, never in place of, the forge review decision.
- A builder's `"merged"` status message remains a builder report until the
  forge supplies `mergedAt`.

## Persisted Header Schema (`schema: 1`)

### Opener (`kind: "review_request"`)

`amq handoff` records `context.handoff` on the `review_request` opener:

```json
{
  "handoff": {
    "reviewer": "reviewer-handle",
    "commit": "<40-or-64-lowercase-hex-oid>",
    "request": "<optional-root-request-id>",
    "requester": "<optional-requester-label>",
    "bead": "<optional-task-ref>"
  }
}
```

- `context.handoff.commit`: required for an exact-commit review request; full
  lowercase hexadecimal Git object ID (`^[0-9a-f]{40}$` or `^[0-9a-f]{64}$`).
  `commit` alone binds the verdict to the candidate head.

### Reply (`kind: "review_response"`)

A `review_response` replying to an exact-commit `review_request` may carry an
optional top-level `context.review_verdict` object:

```json
{
  "review_verdict": {
    "verdict": "go",
    "commit": "80ef0901ad9a7ab0ac288422437bb300270e846f"
  }
}
```

#### Contract Keys and Values

Decoded with normal JSON decoding. Every key is lowercase; unknown keys, case
variants (`Verdict`, `Commit`), null values, or invalid values are refused on
write (exit `2`) and treated on read as `replied, verdict unspecified`.

| Key | Required | Type / Grammar | Meaning |
| --- | --- | --- | --- |
| `verdict` | Yes | `"go"` \| `"changes_requested"` \| `"hold"` | Reviewer seat's disposition for this exact candidate. |
| `commit` | Yes | `^[0-9a-f]{40}$` or `^[0-9a-f]{64}$` | Full lowercase hex commit OID derived from the opener's `context.handoff.commit`. |

Verdict values:

- `go`: the reviewer seat reports no blocking findings on this exact candidate.
- `changes_requested`: the reviewer seat reports findings that require changes
  before landing.
- `hold`: the reviewer seat reports the review is paused pending an external
  condition (for example missing verification, a dependency, or an unanswered
  question), distinct from requesting code changes.

#### Fields Intentionally Omitted from `context.review_verdict`

Reporting seat, addressee, response ID, timestamp, and opener link are **not**
duplicated inside `context.review_verdict`:

- Reporting seat comes from the message envelope (`from`, `from_project`, and
  the reader's scoped session/namespace).
- Addressee comes from the opener's `to` list and the reply envelope (`to`,
  `reply_to`).
- Response ID, creation time, and opener reference come from `id`, `created`,
  and `refs`.

Avoiding duplicate identity fields prevents a payload from disagreeing with its
envelope.

## CLI Derivation and Write-Side Rules

`context.review_verdict` is set **only** by `amq reply --verdict`:

- `amq reply --id <opener_id> --verdict go|changes_requested|hold`:
  - Defaults `--kind` to `review_response`; refuses any explicit `--kind` other
    than `review_response` (exit `2`).
  - Reads the opener referenced by `--id` and verifies:
    1. Opener has `kind == "review_request"`.
    2. Opener carries a valid exact-commit `context.handoff.commit`.
    3. The caller (`--me`) is an addressee of the opener and not its sender
       (blocks self-verdicts and third-party verdicts).
  - Derives `commit` from `opener.Context["handoff"]["commit"]` and writes
    `context.review_verdict = {"verdict": ..., "commit": ...}`.
- `amq send` and `amq reply`: refuse raw `--context` containing a
  `review_verdict` key (exit `2`).

## Provenance and Read-Side Verification

Because any local process with mailbox write access can write header `context`,
the presence of `context.review_verdict` alone is never trusted. Readers and
`amq-board` re-verify every invariant from the stored opener and reply
envelopes using normal JSON decoding:

1. Reply has `kind == "review_response"` and a valid `context.review_verdict`
   object.
2. Reply directly references (`refs`) a stored `kind == "review_request"` opener
   in the scanned history (`DirectReplies` / `lastRef`).
3. Opener carries a valid `context.handoff.commit` equal to
   `review_verdict.commit`.
4. Reply's scoped sender (`Participant`) matches a scoped recipient of the
   opener and differs from the opener's sender.

A verified verdict is anchored to:
`(response_id, opener_id, reporting_seat, verdict, commit, created)`.

If any check fails (missing opener, non-addressee sender, commit mismatch, or
invalid object), the verdict is **not** accepted; the reply displays as
`replied, verdict unspecified`.

## Obligation Closure and Board Display

### Obligation Closure

Existing `review_request` obligation closure (`internal/thread/obligation.go`)
is **unchanged**: any `review_response` from the owed reviewer—whether carrying
`go`, `changes_requested`, `hold`, or no verdict—closes that `review_request`
obligation.

### Requests View (`amq-board`)

- Verified structured verdict: shows `reviewer verdict (AMQ): <verdict>` with
  reporting seat, commit SHA, and the response message ID.
- Multiple verified responses from the same reviewer on the same opener: the
  latest by response `created` time (tie-break by message ID) stands.
- Legacy `review_response` without `context.review_verdict`, or a response whose
  `review_verdict` is invalid or fails verification: shows **`replied, verdict
  unspecified`**. Readers never infer a verdict from message body prose.

### Linked PR Cards (`amq-board`)

On a card with a GitHub PR item carrying `headRefOid`, `amq-board` attaches a
verified AMQ verdict only when the `review_request` opener establishes an exact
association with that card—either through `context.handoff.pull_request`
matching that PR's canonical identity (`https://github.com/<owner>/<repo>/pull/<n>`),
or (when no `handoff.pull_request` is set) through a bound task ID matching the
card. A bare commit SHA match without PR or task identity is never enough to
attach a verdict to a PR card; unassociated verdicts stay on the Requests view.

When associated:

- **Exact-head match (`verdict.commit == headRefOid`)**: displayed as current
  `reviewer verdict (AMQ): <verdict>` (with seat, SHA, and response ID)
  **beside** the forge `reviewDecision`.
- **Head advanced (`verdict.commit != headRefOid`)**: marked **historical**
  (`historical reviewer verdict (AMQ): <verdict> ...`). A verdict on an older
  commit never applies to a newer head, while preserving its PR association.
- **Contradictory current evidence**: if two verified reviewer seats report
  different verdicts on the same current `headRefOid`, or if the AMQ verdict
  differs from the forge `reviewDecision`, the board displays **every** current
  source with its attribution and never suppresses or resolves the conflict.
- **Rework round counting**: deferred; not derived in this contract.

## Backward and Forward Compatibility

- **Schema version**: stays `schema: 1`. `context` is already an open
  `map[string]any` in message headers.
- **Older `amq` / `amq-bridge` binaries**: continue reading and relaying
  messages with `context.review_verdict` without error.
- **Older `amq-board` releases**: ignore `context.review_verdict` and display
  the message as an ordinary direct `review_response`.
- **Existing stored messages**: require no migration; prior `review_response`
  messages without `context.review_verdict` display as `replied, verdict
  unspecified`.
