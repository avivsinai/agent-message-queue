# Wake state invariants

Architecture for **Seats** wake and keepalive state. Operational commands live
in [Wake operations](wake-operations.md); this page owns file, identity, and
crash-recovery invariants.

AMQ represents wake lifecycle state with several files and sockets under an
agent directory. These artifacts are related by generation, target digest, and
owner identity, but they do not have the same owner or commit point. This map
records the boundaries that readers, writers, cleanup, and recovery
code rely on.

## `.wake.lock`: live wake claim

**Owns:** process ownership and deduplication for one wake generation. The
record binds the root and agent to a PID, process start token, boot ID,
generation, wake mode, and, when applicable, cooperative owner and target
digest.

A cooperative owner claim is scoped to the OS session that created it. The
live owner (typically `coop exec --wake-inject-via`) releases only its own
exact claim by presenting the inherited `AMQ_WAKE_OWNER` token via
`amq wake recover-owner`; `recover-owner` does not require that token when the
recorded owner is conclusively dead. There is no force mode: an unknown, live,
or legacy owner state is preserved rather than guessed at. The token is
generated and consumed by AMQ and must never be set manually.

**Commit domain:** the lock becomes authoritative when `.wake.lock` is linked
into the retained agent directory. Readers verify both its content and file
identity. Removal is conditional on the exact inspected claim still matching;
a replacement lock is not selected for cleanup. For managed retirement, exact
lock removal is the commit point; its results are in
[wake inspection and recovery](wake/inspection.md#retirement).

**Independence invariant:** ownership changes only when the lock publication or
exact-claim removal commits. Treating a target update, preparation marker, ready
file, or socket event as the ownership commit would allow non-ownership state to
create, replace, or retire a live claim. Combining cleanup domains would also
allow cleanup for an old generation to remove a replacement.

Source anchors: `wake_lock.go`, `wake_lock_at_unix.go`, and
`wake_owner_storage_unix.go`.

## `.wake.target`: injector behavior contract

**Owns:** the resolved `inject-via` executable, its ordered fixed arguments,
root, agent, creation metadata, and optional cooperative owner. Its serialized
digest is stored in the corresponding lock.

**Commit domain:** the target is written and atomically renamed independently
of `.wake.lock`. During authoritative acquisition, the installed target is
re-read and directory-synced before lock publication. During release, target
cleanup occurs only after lock removal and only when file identity, raw bytes,
parsed value, and digest still match the captured target snapshot.
Managed retirement follows the same retained-directory capability boundary:
after exact lock removal commits, it removes only the captured matching target
and its exact corresponding bound state. Unbound projection state is removed
only when its target-section digest matches that target. Mailbox contents and
replacement target/state artifacts are preserved.

**Independence invariant:** changing injector behavior is not an ownership
transition. If target and lock shared one commit domain, a target replacement
could implicitly replace ownership, and a failure between target installation
and lock publication could not be represented without inventing a new partial
state. If their cleanup domains were combined, release of an old claim could
delete a newer target.

Source anchors: `wake_target.go` and `wake_owner_storage_unix.go`.

## `notification-attempts.jsonl`: durable notifier lifecycle audit

**Owns:** the audit of one AMQ notification attempt for one message cohort.
It does not own inbox delivery, provider consumption, terminal ownership, or
the in-memory doorbell schedule. Schema 2 writes one prepared `attempt` event
followed by ordered result states: `deferred`, `retried`, `accepted`,
`failed`, or `cancelled`. A deferred/retried sequence keeps the same AttemptID and cohort;
`accepted`, `failed`, and `cancelled` are terminal. A later unread notification gets a new
AttemptID. Schema 1 prepared/result records remain readable.

**Commit domain:** each event is one O_APPEND JSON line in the single journal,
with the existing rotation lock protecting rotation. The ledger is best effort:
a journal write failure never blocks wake delivery. Readers fold only
contiguous, valid lifecycle sequences. An out-of-order or contradictory
sequence is `invalid`, never accepted evidence.

**Transport taxonomy:** the injector marker protocol (`accepted`, `deferred`,
`uncertain`, timeout) is defined in
[the doorbell acknowledgement policy](wake-doorbell-acknowledgement.md#cli-contract).
A bare legacy exit zero and raw TIOCSTI are `written` byte evidence only, never
provider acceptance. `amq doctor --ops` projects the same folded state and
warns for deferred/retried attempts.

Source anchors: `internal/notificationattempt/ledger.go`, `wake.go`, and
`doctor_ops.go`. Raw-mode injection carries byte-level evidence only
([#703](https://github.com/avivsinai/agent-message-queue/issues/703)); provider
acceptance requires the injector marker protocol.

## `.wake.<lock|target>.quarantined.<timestamp>`: preserved blocked input

**Owns:** no wake authority. A quarantine artifact preserves the exact inode
and bytes of a blocked lock or orphan target while freeing the live pathname
for a fresh acquisition decision. `.wake.restart.quarantined.<timestamp>`
preserves a stale or superseded restart record through the same
verified rename, and the cleanup rules below apply to it too.

**Commit domain:** under the lifecycle guard and retained agent-directory FD,
AMQ revalidates identity and raw bytes, renames without replacement, syncs the
directory, and reopens the quarantine name to verify the moved inode and bytes.
The caller then discards every pre-move observation and starts acquisition from
a fresh inspection. The lock case is deliberately narrow: only aged,
syntax-invalid/empty/truncated, same-owner, regular 0600 generic files qualify.
Fresh creating, 0400, owner-shaped, unreadable, oversized, special, and
valid-JSON wrong-known-type locks are preserved at `.wake.lock`. With no lock,
a targetless acquisition may quarantine an exact readable regular 0600 orphan
target only when its bytes are conclusively ownerless. Clean owner-bearing and
malformed owner-shaped targets stay at the live pathname. `recover-owner` may
remove the clean form only after proving its exact owner dead; malformed
ownership remains inspection-only.

**Independence invariant:** quarantine is preservation, not cleanup or
ownership. `doctor --ops` scans the exact names independently of lock
discovery and reports `wake_quarantine` with `count` and a nullable
`newest_age_seconds` only after a complete root-wide scan. Any root or
agent-directory open/validation failure produces `wake_quarantine.error` and
blocks explicit quarantine cleanup rather than exposing a partial result.
Ordinary tmp cleanup never removes them. Only
`amq cleanup --wake-quarantine-older-than <duration>` does: its dry run does not
mutate, and the real run captures and revalidates exact identity and bytes
under the same guard before `unlinkat` and directory sync; ambiguity or
replacement preserves the artifact.

Source anchors: `wake_quarantine_unix.go`, `wake_unix.go`, and `cleanup.go`.

## `.wake.prepared`: generation preparation marker

**Owns:** the fact that one exact lock generation and target digest completed
wake preparation. It does not own the wake claim or caller admission.

**Commit domain:** the marker is published under the lifecycle guard only after
the current lock still matches the expected generation and its lock/target
relationship validates. Readers distinguish absence, a marker for a stale
generation, and a valid marker for the current generation. Cleanup uses a
captured generation-file snapshot and removes only that unchanged marker.
When `doctor --fix-wake-locks` removes a proven-stale lock, it also removes the
marker of that lock's generation and target digest, and the repair floor of
that generation. The proof for the lock is the only authority: without a lock,
doctor leaves both.

**Independence invariant:** lock acquisition does not imply preparation, and a
prepared marker from an earlier generation does not prepare its replacement.
Folding preparation into the lock or target would erase the observable
difference between not yet prepared, stale prior-generation evidence, and a
failed or torn marker publication.

Source anchors: `wake_prepared_unix.go`, `wake_ready_unix.go`, and
`wake_lock_at_unix.go`.

## Caller ready files: caller admission receipt

**Owns:** notification to one waiting caller that the expected wake generation
is ready. A ready file carries the generation and target digest, but its path
and lifetime belong to that caller-facing handshake rather than to the retained
agent state.

**Commit domain:** a ready file is published only after the current lock,
target, requested owner, and, for an existing wake, `.wake.prepared` validate.
Publication captures the installed file identity and bytes. Error cleanup
removes only that unchanged publication; a file that was replaced after
publication is preserved.

**Independence invariant:** caller admission is neither wake ownership nor wake
preparation, and consuming or replacing a caller's receipt must not mutate the
retained claim. Combining ready files with owner state or output delivery would
make caller-local cleanup capable of removing shared lifecycle evidence and
would make readiness indistinguishable from successful notification delivery.

Source anchors: `wake_ready_unix.go` and `wake_prepared_unix.go`.

## `.wake.settings`: operator policy values

**Owns:** the wake's policy settings (every key that `amq wake config`
lists) as canonical JSON, mode 0600. It holds no identity, generation, or
transport state.

**Commit domain:** the file is written atomically on the agent directory
descriptor, by `amq wake config` (including `--reset`), by a fresh `amq wake` with
explicit settings flags, or once by a resume that finds no file and has
explicit settings flags, under the lifecycle guard. A running wake only reads it:
it checks the file's version (device, inode, mode, size, mtime and ctime) at
each inbox scan and every 2 seconds, reads the file when the version changed or at least once a
minute, and validates it before it swaps the settings. A present file always wins over argv on a resume. A refused file never changes the running settings. A wake never
derives identity from it, and no wake cleanup (release, retire, repair,
self-upgrade, or `doctor --fix-wake-locks`) removes it.

**Independence invariant:** settings are not ownership. If the file shared a
commit domain with the lock or target, a policy change would imply an owner or
injector transition, and a failed settings write would leave an unrepresentable
partial wake state.

Source anchors: `wake_settings.go` and `wake_settings_unix.go`.

## `~/.amq/wake.settings`: machine policy defaults

**Owns:** default policy values for every wake of this user on this machine, in
the same canonical JSON and mode 0600 as `.wake.settings`. It sits below the
agent file in precedence, per key. It holds no identity, generation, or
transport state.

**Commit domain:** the operator writes it through `amq wake config --machine`,
under an exclusive lock on `~/.amq/wake.settings.lock`. Wakes only read it
(they check its version and that of `~/.amq` at each inbox scan and every 2
seconds, and read it when either changed), with the same trust checks as the agent
file (`~/.amq` must be a real directory owned by the user and not
group-writable or world-writable; a missing file always means no machine
layer), and never write it. A refused file keeps the last good machine layer in a
running wake and is skipped by a start. No wake cleanup (release, retire,
repair, self-upgrade, `doctor --fix-wake-locks`, or `amq cleanup`) removes it.

**Independence invariant:** it is per user and host and never travels with a
root. Its commit domain is separate from the lock and target, so a machine-wide
policy change implies no owner or injector transition in any wake, and a
refused machine file cannot block a lifecycle change.

Source anchor: `wake_machine_settings_unix.go`.

## `.wake.settings.applied`: applied-settings record

**Owns:** the status (`applied` or `refused`), the digest of the settings file
bytes the wake observed, and the error text, bound to the root, agent, and wake
generation. It is not a receipt: receipts record message consumption.

**Commit domain:** the running wake writes it under the lifecycle guard after
it re-inspects the lock and finds the same generation, and skips the write when
the content is unchanged. The write is best effort: a failure is logged,
never blocks or rolls back a settings swap, and is retried on the next check.
Lock release, owner-claim removal, and restart-residue repair remove it with the
other generation-bound diagnostics. `retire` leaves it; the generation binding
makes a stale record inert. `amq wake config --wait` reads it.

The record also carries `machine_status` and `machine_digest`: the status of
the machine layer (`applied` or `refused`, with the error) and the digest of
the `~/.amq/wake.settings` bytes the wake observed (the `"absent"` token when
the file is missing). They are additive under schema 1: a reader that does
not know them ignores them, and the `digest` field keeps its meaning. A record
without them reports nothing about the machine layer.

**Independence invariant:** the record reports what a generation applied; it
does not decide what the settings are. Putting it in the settings file would let
a reader mistake a stale record for the operator's intent.

Source anchor: `wake_settings_unix.go`.

## `.wake.dialog`: open harness dialog

**Owns:** whether a harness dialog, startup screen or busy turn holds this
agent's doorbell, as one JSON line, mode 0600: one file, or a directory with
one such file per open Claude Code dialog, keyed by session, subagent and
tool call, plus `legacy.json` for a single-file marker it absorbed. Its
writers:

- the hook receiver `amq wake dialog open|close`, run by the AMQ dialog hooks
  of Claude Code, Codex and Cursor;
- `amq coop exec`, which writes a `Startup` marker before it starts the
  harness (also the `claude-native` one), removes a `Startup` marker an
  earlier launch left, on a plain agy launch removes an agy marker, and on a
  launch of another known harness removes a Codex approval marker;
- the status relay of `amq coop exec agy` and `amq coop exec grok`, from
  the harness's OSC 7501 status;
- the AMQ pi extension.

**Invariant:** hook and relay writers are opt-in. A hook writes only once
the person installed it (for Codex, also trusted it); a guarded coop exec
writes a `Startup` marker only while that harness's hook is installed; the
agy relay runs only when the person set `AGY_CLI_OSC7501=on`; the Grok
relay runs for every `amq coop exec grok` in a terminal and answers Grok's
status query, but writes only while Grok reports a prompt; the pi extension
only when the person installed it. An unguarded managed Codex or
Pi launch writes a `Startup` marker only with launch-owned rollout or
launch-local session-signal evidence. Without an evidence path no marker
holds, and the wake rings a plain doorbell. Guarded Startup holds never
release by age. Unguarded managed Codex and Pi Startup holds release after
120 seconds without exact provider evidence. Other markers retain their
existing quiet-hold rules.

The wake reads the marker before each delivery attempt and each terminal
write and never infers it from other wake state. The doorbell is held while
any entry holds; each entry closes only on proof that its dialog closed. A
close with empty input closes every entry. `SubagentStop` closes every entry
of its `agent_id`. Every other event closes only entries of its own session:
a tool call's close only the entry of that tool call, a main-thread `Stop`
or `UserPromptSubmit` only the main-thread entries, `SessionEnd` all of
them, and `SessionStart` all of them only from `startup` or `resume`. A
Claude Code dialog hook's marker closes by these rules as an entry or as a
single file. Claude Code, Codex and the agy and Grok relay record a host: the process
that ran the Claude Code hook, the Codex process that ran the Codex hook, or
the relay process. A marker whose recorded host process is proven gone
closes; a Claude Code entry whose host is unknown holds. A Codex hook
closes a Codex approval marker only at an event of its own session, at a
`SessionStart` from `startup` or `resume` or with no source, or when the
marker has no session id. One that records no host also closes at any stop,
prompt or session event, from Claude Code and Cursor too. A close with empty
input closes any marker. The
directory replaces a single
file only by an atomic exchange and is removed only when empty, so the path
is never absent while a dialog is open. It writes no marker; it removes only
a marker whose recorded host process (Claude Code, Codex, or the agy or Grok relay) is
proven gone, or a Claude Code marker whose transcript proves its dialog gone
(a tool call
marker by that call's result, a permission marker by a newer non-synthetic
assistant message of its own chain; a subagent's marker only by that
subagent's own transcript, its `agent_transcript_path` or else the one file
found at the layout Claude Code writes, where a later interrupt record also
proves a permission dialog gone), and only the exact
version it read, under the marker lock. A guarded Startup marker's age
never releases input. Routine wake cleanup does not remove it; exact
provider-exit and managed-evidence cleanup remove only the exact Startup
marker and its declared signal files. A marker that is unreadable, dated in the
future, behind a non-canonical agent directory, or older than the quiet hold
blocks input only while the AMQ dialog hook of the harness that wrote it
(Claude Code, Codex trusted, or Cursor) is installed with its amq binary
present; an agy or pi marker never does. Otherwise it reads as closed.
Source anchors: `wake_dialog.go`, `wake_dialog_unix.go` and
`coop_exec_trust.go`.

## `.wake.lifecycle.lock`: mutation serialization

**Owns:** exclusion between cooperating mutations and compound validations in
one retained agent directory. It contains no wake generation or lifecycle
decision.

**Commit domain:** callers acquire an exclusive `flock`, validate that the
opened guard is still the guard at its pathname, perform a bounded group of
directory-relative reads or mutations, and release the guard when the callback
returns. The lock order is lifecycle guard, then wake lock/target/ready access.
The guard is released before child waits, pidfd exit waits, and control waits.

**Independence invariant:** serialization is not persisted lifecycle state.
Putting generation or readiness data in the guard, or retaining it across a
wait, would change the lock order and could block the child or control path that
must acquire the same guard to finish publication or exact-generation cleanup.

Source anchor: `wake_lifecycle_guard_unix.go`.

## Control endpoints: ephemeral authenticated transport

**Owns:** a live process endpoint for generation-bound control traffic. The
socket listener and authenticated peer exchange are runtime capabilities, not
durable proof that a wake exists.

**Commit domain:** on Darwin, the control socket name is derived from the
canonical root, agent, and generation and the corresponding path is advertised
by the lock only when the resume advertisement validates. Requests revalidate
the live lock and generation. Cleanup is tied to the released claim's recorded
socket path.

**Independence invariant:** a pathname or socket inode does not own the durable
claim. Persisting listener lifetime as owner state would let a stale endpoint
stand in for a live generation, while treating lock cleanup as unconditional
socket cleanup could unlink a successor endpoint. Control endpoints therefore
retain explicit generation or socket-identity fences and may be absent even
when the ordinary notifier remains valid.

Source anchors: `wake_control_darwin.go`, `wake_resume_protocol.go`, and
`wake_owner_storage_unix.go`.

## Crash matrix

Each row is an interleaving that a crash, a concurrent writer, or a replaced
file can produce, and the observation the code guarantees for it.

| Case | Interleaving | Required observation |
| --- | --- | --- |
| Target/state commit before lock | Fail after target publication, state publication, or either directory sync and before the lock link. | No lock exists. The installed target and state are preserved and claim nothing. A later targetless acquisition handles them through [quarantine](#wakelocktargetquarantinedtimestamp-preserved-blocked-input) and a fresh inspection. |
| Lock replacement during a reader | Replace `.wake.lock` between the reader's pathname snapshot, opened-file read, and final comparison while reading lock-, target-, prepared-, or ready-bound state. | The operation reports changed or inconclusive state and performs no mutation based on the old snapshot. The replacement remains present. |
| Prepared marker generation | The marker is absent, names a stale generation, matches the current generation and digest, or names the current generation with a wrong digest. | Absence and stale generation remain not prepared; the exact current marker is accepted; an incompatible current marker is refused rather than treated as readiness. |
| Ready file replacement during cleanup | Publish a caller ready file, replace its pathname, then run failure cleanup for the original publication. | Cleanup removes only the original unchanged snapshot. The replacement is preserved and is not reported as the original receipt. |
| Guard release before waits | Pause immediately before a child, pidfd, or control wait and attempt lifecycle-guard acquisition from another participant. | The second participant can acquire the guard. Completion paths may reacquire it for final publication or cleanup; the wait itself never owns it. |
| Endpoint generation mismatch | Address or request a Darwin control endpoint with the wrong generation. | The request is refused without lifecycle mutation. Cleanup removes only the endpoint authorized by the released generation or exact socket identity and preserves a successor. |
| Crash at every publication point | Stop after target temporary-file creation, target rename/sync, state temporary-file creation, state rename/sync/re-read, lock link, lock-temp removal, and final directory sync. | Pre-lock target and state never claim ownership and are preserved; post-link states are committed even if later cleanup or sync reports an error. Recovery preserves ambiguous installed artifacts and never removes a different generation by pathname alone. |
| Prepared marker before state refresh | Stop after `.wake.prepared` commits and before the `.wake.state` refresh. | An unbound claim falls back to the legacy marker. A bound claim is inconclusive and retry-only until an authorized mutating path refreshes the state; no reader rewrites it. |
| Torn or mismatched state document | Read `.wake.state` while it is missing, torn, non-canonical, of a newer schema, or out of step with the legacy files. | An unbound claim falls back silently to the legacy files. A bound claim is inconclusive and retry-only, and no mutation is authorized from the observation. |

## `.wake.state`: validated lifecycle projection

`agents/<agent>/.wake.state` is a validated projection of two artifacts: the
injector behavior in `.wake.target` and the exact-generation preparation marker
in `.wake.prepared`. This section defines its format, how it is published, and
how readers choose between it and the files it mirrors.

A wake claim is either bound or unbound:

- A **bound** claim is a `.wake.lock` that carries `state_generation` and
  `state_digest`. These fields bind the lock to the target section of
  `.wake.state`. Every inject-via claim that `amq wake` publishes is bound.
  A raw wake has no target and no `.wake.state`.
- An **unbound** claim is a lock without those fields, written by an older
  binary. For it, `.wake.target`, `.wake.prepared`, and `.wake.lock` are the
  authority and `.wake.state` is a disposable projection.

Reading never rewrites a claim. An unbound claim becomes bound only when its
wake restarts and publishes a new claim. The normative words MUST, MUST NOT,
SHOULD, and MAY describe the contract that `amq wake` implements.

### Scope of `.wake.state`

`.wake.state` mirrors the target and the prepared marker and nothing else:

| Artifact | Why it stays outside `.wake.state` |
| --- | --- |
| `.wake.lock` | The sole ownership and deduplication authority. Its link or exact removal is the ownership commit. A state document MUST never create, replace, or retire a lock. |
| `.wake.repair-floor` | Private mode-0600 continuity state with device/inode suppression identities and successor lineage. Its lifetime and sensitivity differ from target and prepared state. It never records message IDs. |
| Caller ready files | Caller-scoped admission receipts. Their replacement and cleanup MUST NOT mutate retained wake state. |
| `.wake.lifecycle.lock` | Serializes mutations and compound reads; holds no lifecycle decision. |
| Control endpoints | Ephemeral, generation- or socket-identity-bound capabilities, not durable proof that a wake exists. |

`.wake.state` is not an ownership claim, a readiness receipt, or a repair
floor. A target section without a lock does not imply ownership, and a
prepared section does not imply caller readiness.

### Document format

The document has one schema and exactly two sections. This JSON is
illustrative; the installed byte order is defined by the canonical-bytes rule
below.

```json
{
  "schema": 1,
  "target": {
    "schema": 1,
    "mode": "inject-via",
    "root": "/absolute/canonical/root",
    "agent": "codex",
    "created": "2026-08-01T22:00:00Z",
    "inject_via": "/absolute/path/to/injector",
    "inject_args": ["fixed", "argument"],
    "retry_until": "injected",
    "owner": {
      "pid": 1234,
      "process_start": "...",
      "boot_id": "...",
      "session_id": 99
    },
    "legacy_present": true,
    "target_digest": "sha256:<hex>",
    "legacy_digest": "sha256:<hex>"
  },
  "prepared": {
    "schema": 1,
    "generation": "32-lowercase-hex-characters",
    "legacy_present": true,
    "target_digest": "sha256:<hex>",
    "legacy_digest": "sha256:<hex>"
  }
}
```

`target` is required whenever `.wake.state` exists. If `.wake.target` is
absent after a guarded cleanup, `.wake.state` MUST also be absent.

The `target` section mirrors the validated `.wake.target` value, and
`legacy_present` is true. `retry_until` is part of injector behavior and target
identity: missing means `drained`, and `injected` is the only stored value. Its
delivery contract is in
[the doorbell acknowledgement policy](wake-doorbell-acknowledgement.md).

`prepared` is either `null`, the explicit absent marker, or a copy of the
`.wake.prepared` generation and target digest. A marker that names a dead
generation is stale evidence, not preparation. The section is valid for
readiness only when its generation equals the current lock generation and its
target digest equals the current lock/target digest.

### Digests and canonical bytes

There are exactly three digest kinds:

1. `target_digest`: `sha256:` plus the hex SHA-256 of `json.Marshal(wakeTarget)`
   without a trailing newline. It MUST agree with the lock's target digest
   whenever a lock/target relationship is validated.
2. `legacy_digest`: the SHA-256 of the exact installed bytes of the mirrored
   file (`.wake.target` or `.wake.prepared`), including formatting and any
   trailing newline. It is never computed by parse and reserialize, so raw
   corruption stays visible.
3. The canonical-state digest: the SHA-256 of the exact installed
   `.wake.state` bytes. It is document evidence only and never the lock
   binding.

The installed bytes MUST be one canonical JSON stream: `json.Marshal` of the
versioned Go struct (not `MarshalIndent`), with no maps, unordered extensions,
alternate number forms, insignificant whitespace, or trailing newline. The
writer re-opens the installed file and requires the bytes to equal what it
wrote.

### Closed schema

A reader MUST require every document and section schema to equal exactly 1
and MUST reject, without guessing, an older or newer schema, an unknown field,
a missing required field, a wrong type, a malformed digest, an invalid root,
agent, owner, or generation, and non-canonical bytes. A rejected document is
unverified state, not an instruction to delete or repair anything; the
[read rules](#read-rules) say what the reader does next.

Every present known `.wake.lock` field, including optional fields, MUST use
its declared JSON type; `null` is not an encoding for omission. A known field
occurs at most once, including names that match under Go's case-insensitive
JSON field matching. Unknown lock fields, including duplicates and nested
objects, stay opaque and tolerated.

### Adding target fields

`state_digest` binds a lock to the digest of the target it published, so any
change to the bytes the target digest covers breaks every existing binding. A
new target field MUST be additive in the byte sense:

- It is declared `omitempty` and left unset at its default, so an unchanged
  target serializes byte-identically before and after the field exists.
- Normalization MAY apply when comparing values but MUST NOT be persisted. A
  mutation that rewrites the target passes the stored value through unchanged.
- A field whose default cannot be omitted is not additive. It needs a new
  state schema and republication of every bound claim.

A bound read has no legacy fallback, so persisting a normalized default would
leave every bound claim permanently inconclusive after an upgrade.

### Lifetime and authority

| Section or artifact | Lifetime | Validity | Writer and remover |
| --- | --- | --- | --- |
| `target` / `.wake.target` | Spans lock generations. It can stay installed with no lock after a pre-lock failure. | Describes injector intent only. A target without a lock is never ownership. A digest or identity change is an inconclusive snapshot, not permission to clean it. | A guarded mutating path. Release removes only the exact captured target after the exact lock is gone. |
| `prepared` / `.wake.prepared` | Exactly one lock generation and target digest. | Absent or dead-generation means not prepared. Current generation plus current digest is preparation. Current generation with a wrong digest is invalid and MUST NOT be treated as ready. | A guarded path after lock/target validation. Release, and doctor after it removes the proven-stale lock, remove only an unchanged matching marker. |
| `.wake.repair-floor` | Successor lineage. | Handed to a successor; never rebuilt by resnapshotting the inbox. | Repair-floor paths only; `.wake.state` readers never rewrite it. |
| `.wake.lock` | One owner process generation. | Only the lock's validated identity and commit state authorize ownership. The state binding does not change this. | The lock publication and exact-removal protocol. |

### State publication sequence

Every write or removal of `.wake.state` runs under the lifecycle guard as part
of an already-authorized mutating operation. A failed state write MUST NOT make
a legacy operation look committed when it was not. The sequence is:

1. Validate the destination and the current legacy snapshots.
2. Create a unique 0600 temporary file with `O_CREAT|O_EXCL|O_NOFOLLOW`.
3. Write the canonical bytes, `fsync` the file, and close it.
4. `fsync` the agent directory.
5. Revalidate the destination and atomically rename the temporary file to
   `.wake.state`.
6. `fsync` the agent directory.
7. Re-open the installed file and verify ownership, mode, exact bytes, the
   closed schema, and every recorded legacy digest against a fresh snapshot of
   the installed legacy files.

Removal captures the file identity and bytes, re-reads them immediately before
`unlink`, unlinks only the unchanged snapshot, and syncs the directory. A
replacement document is preserved.

### Publication order

Every new inject-via claim is published in this order. The owner-bearing path
is `publishAuthoritativeWakeClaimWithDebugAt` in `wake_owner_storage_unix.go`;
the ownerless path is `acquireWakeLockWithOptionsInDir` in `wake_unix.go`.

1. `.wake.target`: write and sync a 0600 temporary file, rename it, re-read
   the installed identity and bytes, and sync the directory.
2. `.wake.state`: `publishWakeStateAndBindLockAt` publishes the state document
   with the sequence above, then sets the lock's `state_generation` to the
   lock generation and `state_digest` to the target section's
   `target_digest`.
3. `.wake.lock`: the owner-bearing path writes and syncs a lock temporary
   file, links it to `.wake.lock` without replacement, removes the temporary
   name, and syncs the directory; the ownerless path creates `.wake.lock` with
   `O_EXCL`. The no-replace link or exclusive create is the ownership commit; a
   later temp-removal or sync error is reported as a committed-lock error.
4. Verify: re-read the lock and the bound state (`validateWakeBoundStateAt`).

The state document never authorizes the lock: lock publication validates the
target directly. A failure before the lock commits leaves a target and state
with no lock; neither claims ownership, and both are preserved. With `--debug`,
AMQ logs the prior target and state digests before it replaces such a no-lock
residue. A later targetless acquisition handles that residue through
[quarantine](#wakelocktargetquarantinedtimestamp-preserved-blocked-input).
Recovery classifies the point reached rather than inferring one all-or-nothing
state across the files.

Every later mutation writes the legacy artifact first and then refreshes the
projection (`reconcileWakeStateAfterLegacyMutationAt`):

- **Prepared marker.** Validate the current lock and target, publish
  `.wake.prepared`, then refresh `.wake.state`. The lock is not rewritten,
  because it binds only the generation and the target-section digest. For a
  bound claim, a refresh failure after the marker commits is an error; for an
  unbound claim it is tolerated and readers fall back to the legacy marker.
- **Cleanup.** Remove the exact legacy artifact, then refresh the projection.
  When the last target is removed, the exact `.wake.state` snapshot is removed
  too; a state document never outlives its target.

A crash leaves either the prior or the new installed artifact; a temporary
name is never state. Readers re-read the installed identity and bytes and use
the document only after it passes the live digest checks in the
[read rules](#read-rules).

Managed retirement uses the same retained-directory boundary; its commit point
and results are in [wake inspection and recovery](wake/inspection.md#retirement).

### Read rules

1. **Document eligibility.** A reader uses `.wake.state` only after strict
   parsing, canonical-byte verification, root/agent and lifetime validation,
   semantic digest validation, and raw-digest equality with every live legacy
   file it mirrors. Existence must match in both directions: a legacy file
   without its section (or with `prepared: null`) is a mismatch, and a section
   without its legacy file is a mismatch.
2. **Unbound claims fall back.** For an unbound claim, every document failure
   (missing, torn read, corrupt or newer JSON, non-canonical bytes, invalid
   section, existence or digest mismatch) silently falls back to the
   self-consistent legacy files. The document is never authority.
3. **Bound claims fail closed.** For a bound claim, a read that cannot validate
   the document or its binding does not fall back. It returns the typed
   `wakeSnapshotReadChangedError`-family inconclusive, retry-only result,
   performs no mutation, and does not guess which side is newer. The next
   authorized mutating path re-reads the same lock generation and target and
   refreshes the document, or aborts if the generation changed.
4. **Read paths never rewrite.** `wake check`, doctor inspection, list, status,
   read-only repair assessment, and every other read surface MUST NOT create,
   refresh, delete, or repair `.wake.state` or any legacy file.
5. **Replacement during a read.** A reader re-opens and compares file identity
   and raw bytes. A replaced legacy file is inconclusive and retry-only, and
   the old snapshot is never used for cleanup, readiness, repair, or
   ownership.
6. **Stale prepared is not preparation.** A prepared section for a dead
   generation reads as not prepared and cannot authorize a ready file, repair,
   or owner transition.
7. **Deletion is scoped.** Deleting the document is a guarded cleanup only when
   the target is absent or the exact document snapshot was captured. It never
   deletes a replacement and never touches the legacy files because the
   projection is invalid. Deleting the `.wake.state` of an unbound claim
   removes only the projection.
8. **Repair floor stays separate.** No read or write path embeds, rewrites, or
   rebuilds `.wake.repair-floor`.

The typed `wakeSnapshotReadChangedError` behavior and the unverified/retry
decision in `wake_check_unix.go` are the classification precedent.

### Lock binding

The lock references the target section of the state document; the state
document never references the lock as authority.

- `state_generation` MUST equal the lock's own generation. It binds this
  target projection to one owner generation even though the target section
  spans generations.
- `state_digest` MUST equal the target section's `target_digest`, the same
  value as the lock's `target_digest`. It is never a digest of the whole
  document.
- The two fields are present together or not at all.
- The prepared section is not covered by the binding. It binds itself by
  `generation` plus `target_digest`, so a later prepared refresh can change the
  document bytes without changing the lock.

A bound result requires lock generation = `state_generation`, lock target
digest = target section `target_digest` = lock `state_digest`, and every
applicable legacy raw digest and existence marker to agree.

Existing locks are never rewritten. There is no in-place migration or lock
compare-and-swap: adding binding fields to a running owner's lock must never
stop it. An unbound lock stays unbound, under the fallback rules, until its
wake restarts and publishes a bound claim. An older binary may still release
its own exact claim; a rewrite that drops the binding fields leaves the pair
inconclusive.

Recovery of a bound claim validates the binding under the lifecycle guard
before stopping a wake or unlinking its lock. An inconclusive binding refuses
and preserves the lock, target, prepared marker, and state document; it never
falls back to a destructive legacy cleanup.

One terminal-cleanup exception exists for a retained agent-directory
descriptor (`wakeDetachedCleanupOnlyError`). After selecting an exact unchanged
lock snapshot, AMQ MAY remove only that lock from the retained directory when
the canonical agent path opens and a directory-identity comparison proves the
retained directory was replaced by a different canonical directory. The result
is a typed cleanup-only error and authorizes no repair, publication, or other
mutation through the detached descriptor. An absent or unopenable canonical
path, or any failed identity comparison, is inconclusive: the residue is
preserved.

### Mixed versions

| Situation | Read behavior | Mutation behavior |
| --- | --- | --- |
| Unbound claim from an older wake, read by this version | Legacy files are authority; the document is used only when it validates. | No mutation of the live claim from state-only evidence. A guarded mutating path may refresh the projection. |
| Bound claim, read by an older binary | The older binary reads the legacy files and ignores `.wake.state`. | It may release its own exact claim. It cannot validate the binding. |
| Missing, stale, invalid, or newer-schema document | Unbound: silent legacy fallback. Bound: inconclusive, retry-only. | No read surface repairs it; only a guarded mutating path refreshes it. A newer schema is preserved for a compatible reader. |
| Lock/state generation or digest mismatch | Unbound: legacy fallback. Bound: inconclusive, retry-only. | No cleanup, readiness, repair, owner transition, or state rewrite from the mismatched observation. |

Repair handoffs fail closed the same way. A wake whose repair handoff does not
announce its inbox parent directory identity (source schema 1) cannot be
repaired in place; restart it from its owning terminal so it announces at
schema 2. AMQ does not infer the missing identity from path names. When a newer
source schema reaches an older binary, upgrade `amq` or restart the newer wake
under the matching version.
