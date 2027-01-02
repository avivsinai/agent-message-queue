# Managed launch recovery

Reference for recovering managed **Seats** after a reboot, interrupted launch,
or exited seat. See [Architecture](architecture.md#parts-and-bounded-contexts)
for the seat-launch boundary.

Managed launcher backends can create a terminal resource before AMQ commits its
authoritative binding. AMQ records `meta/launch/journal.json` before `Create` so
a crash cannot turn that gap into permission to spawn a duplicate layout.

## Resume after a host reboot

After a host reboot, run **`amq launch resume --all`** to start every eligible
session. Add `--dry-run` to preview saved layouts without starting them. Both
forms accept `--json`, and `amq session list --json` reports reboot eligibility
and this resume remedy for named sessions in the selected base. To start only
one current-project session, run
`amq launch resume --session NAME --if-generation NONCE` with the eligible
generation from `session list --json`; a changed or ineligible binding exits 6
without creating a layout. On `outside_session_pin` or
`outside_selected_root`, the command emits that session's row first and exits 5
(`context mismatch`). Each session uses its normal resume policy and requires a
trusted launch plan.

After a terminal crash or hand-closed terminals without a host reboot, run
**`amq launch resume --all --same-boot`**. This explicit mode also restores
terminals the owner closed by hand. It never restores a session closed with
`amq launch close`, and it never creates a session, deletes state, or asks for
new trust. A coordinator may run it because it opens only saved teams whose
exact plans are already trusted. Add `--dry-run` and `--json` for the same
per-session preview rows as reboot recovery; only `eligible` rows would open.

Each session confirms its launch declaration independently. Confirmation covers
the generated fresh and resume commands for the declared seats. Editing the
declaration requires confirmation once in each session that uses it. A change
of AMQ executable identity, session root identity, or Codex daemon endpoint
also requires confirmation. A session without a local record can use a matching
legacy exact-plan grant. New confirmations write only the session record.
Changing `recover_exited_seats` changes the declaration digest and requires
this one-time confirmation in each session. `resume --all` cannot confirm a new
subject and returns `untrusted_config_digest` until that session's plan is
trusted through the normal launch flow. A signed board team-request approval
writes this same session trust after every seat is ready, but only when the
team declaration still matches the approved bytes. Its dry run and trust write
must both succeed; otherwise the started team remains available, the board
shows a warning, and resume still requires normal launch confirmation.

To approve a launch before starting it, run `amq launch --session NAME
--ask-owner` (add `--on-live keep` when the approved launch may retain live
seats). This command starts nothing and writes no launch trust. It prints only
the Inbox request ID and reuses an identical open request. An already trusted
plan, a live seat under the default refuse policy, or any non-trust validation
failure creates no request. The passkey card contains the same complete
authority, instruction, declaration and plan text as the terminal trust
question. Approve runs the ordinary `amq launch --session NAME --trust-digest
DIGEST --json` path from the project. That owner-only flag requires `--json`,
approves no other digest, and still refuses declaration drift before the first
seat. Decline, expiry, an AMQ executable mismatch, and a repeated answered card
start nothing. A launch whose result is uncertain is not retried by another
answer; inspect the team first.


A session normally qualifies when its binding records a different boot UUID
on this host. With `--same-boot`, an open binding from the current boot also
qualifies. In both cases the backend must confirm the layout and every bound
terminal are absent, and every seat process must be proven ended. A live or
unverified seat refuses. In both cases AMQ checks the coop exec registry for
a hand-restarted seat. On a host, a record from an older boot reads as ended.
After a reboot or a move to another container, AMQ skips a record from
another PID namespace only when its process is from another boot or is the
ticket's own seat process. A current
hand restart in that namespace still refuses. Same-container recovery on the
current boot, and close, also refuse an unverified record from that namespace.
AMQ also reads the last coop exec identity of every bound or declared seat in
the cases below, including a declared seat absent from the saved layout.
After a reboot, a wrapped or uncovered identity refuses only when observed
after the boot. An older identity passes. In the same container on the
current boot, any such identity refuses. An unreadable identity refuses
whenever the check runs. The registry covers Claude, Codex and Agy. In the same container
on the current boot, teams with a Pi, Grok, Cursor Agent, OpenCode or ACP
seat are not restored because AMQ cannot see whether a seat was restarted by
hand. Wrapped seats are not restored in that case either. A seat started by
hand outside `amq coop exec` is not seen. A live or unverified registry
holder refuses, except a record skipped as above. A damaged or newer-schema
record also refuses close and resume. The record can belong to any project.
Inspect it first. Upgrade AMQ if the record comes from a newer version. If no
running session uses it, repair or move it, then retry. A wake left after a
terminal crash does not block recovery. If
Ghostty is closed, open it and run the same command again. A bound seat's
missing execution ticket names the single-session `--resume-only` route with
the recorded launcher. Exit every seat of that team before using this route. A declared
seat outside the binding with no ticket is treated as never started. Its
registry record is still checked. The identity check applies in the cases
described above. AMQ then reopens the layout with each seat's normal resume policy.
After a move to another container on the same host boot, the identity check
does not run. A Pi, Grok, Cursor Agent, OpenCode, ACP or wrapped seat started
by hand there is not seen, and resume can open the layout beside it. The after-reboot identity check compares
wall-clock times. A forward clock step after boot can hide a hand start from
that check. A boot ID or start time in `identity.json` would remove both
limits in a later change.
Rex can restore pane IDs across server restarts, so its layouts require manual
inspection after a reboot or same-boot terminal loss. A tmux window or split
placed inside an existing session needs an operator to select its parent. A tmux layout created in its
own session can reopen automatically.

A present Ghostty layout, or a strict subset with named missing seats, can
instead recover in place when execution evidence proves that a seat's holder
died with the binding's previous boot. New setup declarations and board-created
teams write `recover_exited_seats: true` explicitly. An existing declaration
without the key keeps recovery off; add the key to opt in and confirm the new
trust subject once per session. Claude Code and Pi
seats support this recovery on every backend; embedded Codex recovers on tmux
only. Codex daemon capture and agy exited-seat recovery
stay refused before respawn. Enabling recovery does not create missing evidence in an
old layout. A legacy
layout without holder evidence or a holder without a boot ID returns
`seat_recovery_unavailable`; its remedy is to exit the seats, close the
layout, and launch again with recovery enabled. An unverified holder has the
same reason, but a retry may clear a transient inspection failure. Otherwise
the refusal repeats until relaunch. Mixed stale holders from different boots
return `mixed_boot_stale_seats`; `amq launch --session NAME --resume-only` is the explicit
remedy and also restarts the other stale seat. A live current-boot holder is
never revived by `launch resume`. A second resume after recovery is a no-op.
Dry-run returns `recovery_not_previewed` for this path and does not claim
`would_recover` or `would_attach`. Apply revalidates the binding generation
and eligible previous-boot seats under the session and per-seat leases. This
delegated path is recovery-only: a changed binding, a new current-boot exit,
or lost eligibility returns `action_required` instead of focusing the window
or falling through to an ordinary launch. In a mixed legacy layout, seats with
valid evidence recover and a holder-less seat still refuses; the result is
`action_required` with exit 6 and completed recoveries preserved. A partial
recovery keeps the binding's previous boot so the remaining seats can retry.
Closing a pane does not retire its seat. Remove the seat declaration and use
`amq launch seat remove`, or set `recover_exited_seats` to false for the old
close-and-relaunch workflow. Recovering the last
previous-boot seat advances the binding to the recovery boot under the
publication lease. A later same-boot close therefore cannot authorize a new
layout without `--same-boot`, and holders that exit on the recovery boot remain eligible on the
next boot. If the final seat fails before publication, journal cleanup does
not lose that transition: a later apply heals the binding under the session
and handle leases when no journal remains and every bound holder is valid or
stale on the current boot. Any previous-boot stale, foreign-boot, or
unverified holder blocks the heal, as does an empty seat set. Admission and
any requested generation check complete before this write. The generation is
rechecked under the lease, whose binding also supplies the handle set. A
session that needs no write stays skipped without taking admission. An
absent layout with any holder recorded on the current boot returns
`current_boot_seat_closed` without `--same-boot`, whether that holder is live,
stale, or unverified. The explicit flag admits the hand-closed terminal only
after the separate process checks prove every seat ended. A holder-less replacement ticket with a new recovery nonce gets
the same refusal. A pending joined ticket with no terminal yet, anchored to
the binding, instead returns `joined_seat_never_started` with the relaunch
remedy. True legacy absence with no holder evidence can reopen on
a later boot. An unreadable ticket returns `seat_evidence_unreadable`.
Reopening an absent layout with an existing holder requires a positive boot
mismatch; a `kern.boottime`-to-UUID comparison returns
`boot_identity_uncertain` instead of being treated as another boot.

With `--all`, AMQ waits up to 20 seconds in total for restored seats. Each
seat is `ready`, `failed`, or `not_attempted`. Ready requires a live wake, no
explicitly unresponsive health report, and no Startup or delivery hold. Each
health probe is bounded by the remaining batch deadline, including connect
and I/O, and no new probe starts after expiry. On Linux, `ready` means only
that the wake process is live; wake health is unknown there. Text output
marks a failed seat `failed (look at the pane)`. Any failed seat makes its session
`action_required` and the batch exits 6. Dry-run does not wait for wakes.

AMQ reopens a layout only after proving every terminal ID in its old binding
is absent. Tabs that Ghostty restored under new IDs were never recorded in
that binding and are not detected. Close those old tabs by hand. A future
read-only Ghostty inventory step could name them; resume does not claim to do
so today.

A session closed with `amq launch close` has no binding and stays skipped. If
a crash leaves the binding after the close record commits, the matching
closed generation also stays skipped, with or without `--same-boot`. An unresolved
journal, missing boot ID, uncertain inventory, or same-boot absence without
`--same-boot` requires
operator action. The batch continues through other sessions
and exits 6 if any session requires attention.

AMQ discovers previously launched session roots through private per-user
records and also inspects named sessions in the current project. Each record
identifies the project and session directories. Preview and apply both check
the declaration, mailboxes and existing trust before reporting a session ready. A managed session pin
restricts the operation to its authorized root. An external pre-upgrade
root without a discovery record must be resumed from its project.

## Move a session to another host

A targeted resume refuses a binding or unfinished launch that belongs to
another host and prints its recovery command. After the old team has ended,
run that command from a terminal in the session's project. When the launch
asks for the old resource disposition, answer `leave`; this is not an answer
to the configuration-trust question. When the old layout is still
present, AMQ refuses `leave` while one of its seats runs. For a layout of another
host or terminal server, a held seat lock refuses, and the owner answers for the
rest.

`--resume-only` requires a ready saved conversation for every seat that
resumes. A seat declared `fresh` or `disabled` starts a new conversation
instead. A seat that resumes but never ran has none, so the launch refuses
with `no_saved_conversation`. After confirming that the old team has ended,
use the same `amq launch` command without `--resume-only` to start such a
seat with a new conversation.

## Interrupted creation

A per-seat Git worktree has a separate registry boundary. A cancellation lets an already-authorized `git worktree add` finish, instead of killing Git between registry and checkout writes. Later checks still stop on that cancellation; prepare again to inspect the result. When an interrupted add leaves a locked worktree, later Prepare calls refuse it and preserve its lock reason and local evidence. A lock is not healthy reuse. Inspect it and explicitly unlock or remove it before preparing again; AMQ does not repair, reset, or unlock it.

Creation does not fetch missing promised objects. Require a local object set before Apply, or handle `worktree_fetch_required` by fetching outside AMQ and preparing again. A failed fetch or partial checkout is not promoted to healthy reuse. Its path, locks and owner work remain preserved for inspection.

The journal is a private, mode-0600 recovery transaction. It binds the canonical
project and session-root paths, session name, backend profile, host and backend
instance identities, roster digest, semantic plan digest, launch nonce, and
creation time. For numbered consultants, it also carries the highest consultant
number ever issued. The persistent binding owns that high-water mark after the
journal clears. A committed close transfers that mark and the closed numbered
identities to the mode-0600 last-close record before removing the binding.
Retained consultant mailboxes are also allocation evidence; deleting the close
record cannot lower the mark. Mailboxes do not make a dropped number active.
They supply resume identities only when the binding, journal, and close record
are all absent, and AMQ logs that total-loss recovery when they add earlier
consultants. A seat-operation unlink writes a mark-only close record with no
timestamp or resumable identities; it never deletes the last allocation mark. An interrupted commit takes the maximum of the
binding and journal, so a crash cannot lower the mark or issue the same number
twice. The journal can also
retain the validated candidate binding and final conversation records needed to
finish an interrupted commit. It contains no message data and is never a
launcher binding.

For a managed tmux join, the journal also records the authorized session
binding and one identity-checked delta per added window. Each delta carries
the session ID, name, nonce, epoch, window, and pane identity; AMQ revalidates
that session before the next window mutation. A crash after a delta is written
replays only the remaining deltas, so it cannot duplicate an added window or
write to a replacement session. The journal also records the seats the join
kept, and a replay leaves those seats untouched.

On the next launch, AMQ holds the session lease and follows these rules.
`ReconcileRequest`, `ApplyDependencies`, and `SeatReplaceRequest` accept a
caller-owned `Preflight` function. It runs immediately after session lease
acquisition and before handle locks, roster changes, binding mutation, or
backend creation. Public Go callers use `launchapi.ApplyWithPreflight` for the
same boundary. Team declaration holds the same lease while checking recovery
state and writing its record, so a declaration and a launch cannot both commit.
No process-global policy callback is used. Declaration refuses an unresolved
journal or an open executable launch ticket and preserves all recovery evidence.
Its refusal names an applicable `amq cleanup --launch-journal` or
`amq cleanup --launch-execution --dry-run` command when that command supports
the saved state. Other execution state requires declaration in a new session
because no cleanup command removes it.

Declared teams reference `meta/launch/declared.json` from their team record.
The launch layer owns this versioned, mode-0600, at-most-4-KiB fact and writes
it atomically under the session lease. Every `AcquireLease` caller validates
it before any caller preflight, including public `launchapi.Apply`; declaration
uses the named declaration-only lease because it owns the write. A missing fact
keeps pre-change teams launchable without changing normal launch output. A
present unreadable, invalid, or wrong-version fact fails closed with the
re-declaration remedy. A valid fact refuses launch into both open and closed
declared sessions. If a record write fails after the fact is published,
re-running `amq team declare` repairs the orphan fact by writing the record.
Declaration also writes a base-root name reservation under the shared session
creation lock before publishing the record. The reservation survives child
removal. Both Apply creation paths validate it under that lock and return
`action_required/session_declared` without publishing a replacement child.
The existing-child Apply path validates the same reservation before launch.
Ordinary `AcquireLease` also validates it under the launch interlock, so direct
reconcile and seat operations keep the fence without a surviving child fact.
Lease acquisition and the shared preflight resolve the canonical child name,
so a symlink alias cannot select another reservation name. Lease acquisition
also compares the child's physical identity with the pinned root. The shared
team launch preflight checks the same reservation for dry-run,
resume, and board creation paths. Direct `launchapi.Prepare` checks it in the
launch package and returns `session_declared` without provider execution or
filesystem mutation.

- A valid binding from the same launch generation is authoritative. AMQ
  completes any interrupted conversation writes and removes the journal.
- Without a matching binding, the journaled backend must implement `Reclaim`
  and prove the exact resource state within a bounded timeout.
- Proven absence permits recreation with the journaled, trusted plan.
- An adoptable resource must match the backend identity, profile, nonce, and
  full candidate binding. AMQ revalidates it immediately before committing the
  binding.
- Incomplete, foreign, unknown, changed, or unsupported recovery returns
  `action_required` and preserves the journal. Incomplete output includes the
  exact resource inventory known to the backend.

`Create` failures preserve the journal unless the backend returns the typed
definite-pre-create error that proves no resource was made. That definite
pre-create path also removes the pending execution tickets. Partial creation is
never adoptable. An indeterminate `Create` error preserves the journal and returns
`action_required` (exit 6); the definite pre-create path retains its general-error
code. A `Focus` error on an existing binding or a `Close` error during rebind
likewise returns `action_required` and preserves the binding. A Ghostty crash
between window creation and binding persistence leaves that window for manual close; AMQ never treats the gap as
proven absence and never creates a duplicate.

Consultant tmux creation has a narrower cleanup rule. After `new-session` or
`new-window` returns a valid resource ID, a later create-stage failure makes a
best-effort kill of that exact session or window ID. This intentionally stops
the lead and consultant processes that already started. Any native
conversations they created remain on disk and are not adopted or deleted
automatically. If the create command returns an error or its output has no valid resource
ID, AMQ does not attempt cleanup by name. The launch journal remains the
recovery record in both cases.

A sole-seat unlink with no consultant history removes `last-close.json`, as
before consultant support. With consultant history it retains only the
high-water mark and current consultant numbers, without a close timestamp or
resumable identities. The same declaration can therefore launch again after
all consultant seats were removed.

Cmux Create uses `--focus false` and restores the previously selected workspace
after Create, including on failure cleanup. Focus then Close can leave a
neighbor workspace selected.

A renamed bound tmux session is fenced by its immutable session ID, launch
nonce, and server epoch: inspection returns `inspect_unknown` (exit 6) naming
the session ID and recorded name to rename back or close, `Focus` and `Close`
refuse, and AMQ does not create a duplicate session. When `amq launch` runs
inside tmux against a healthy bound session on a server with no attached tmux
clients (`list-clients` empty), it returns `attached` (exit 0) and reports the
exact `tmux attach-session` command.

A tmux seat whose program ended is not a living seat. AMQ proves the end when
the bound pane is dead, or when the exact tmux server of the binding no longer
has the pane. `amq launch`, its `--dry-run`, and `--on-live keep` then do not
attach. They return exit 6 with the cause for each ended seat, leave the
terminal as it is, and name one command that starts the ended seats again.
`--on-live keep` still adds a newly declared seat when each dead pane is open:
the new seat starts, and the result reports the ended seat in the same way.
With `recover_exited_seats`, the launch starts the seat again in its retained
pane instead, when AMQ recorded a conversation ID for that seat. It keeps this
ID, also when the provider saved no conversation under it.

- Next to a living seat the command is `amq launch seat replace`, with
  `--keep-conversation` when the seat has a saved conversation that this option
  can resume. A `tmux kill-pane` comes first when only the tmux options of the
  user keep the dead pane open. With more than one ended seat the command
  replaces each of them. `cursor-agent`, and Codex without its app-server
  daemon, cannot keep their conversation this way. The text then also names the
  way that keeps it: end the other agents, then `amq launch close` and
  `amq launch`.
- Without a living seat the command is `amq launch close` and `amq launch`,
  which resume every seat. It has `--allow-fresh-fallback` when an ended seat
  has no saved conversation.
- The text says which seats keep their conversation and which start a new one.
  It uses the check of `amq launch seat replace --keep-conversation`, so a
  `resume_policy` of `fresh` does not hide a saved conversation. When AMQ cannot
  run this check, the text does not say that no conversation is saved.
- When a seat replacement was interrupted, the refusals of `amq launch` and
  `amq launch close` name its exact rerun, with `--keep-conversation` when the
  replacement was started with it.
- When the program of a tmux replacement did not start, that rerun settles the
  seat, or names `--abandon-failed` while the dead pane is still open or when
  the ticket records that the provider could not execute. Both leave a
  conversation that the replacement kept as it was, and both name the
  `amq launch` that starts the seat again. That launch follows `resume_policy`:
  with `fresh` it starts a new conversation. When the settlement refuses with
  `wake_active_or_unverified`, `amq wake check --root <session-root> --me HANDLE`
  inspects the lock of the replacement's wake. When it names a stale lock, do
  only its step that removes the lock, start no wake, then run the refused
  command again.
- When the program of a tmux replacement, or AMQ itself, stopped before AMQ
  marked the new pane, the rerun looks for that pane on the whole tmux server by
  its start command, which has the ID of the replacement. Without such a pane it
  names `--abandon-failed`, which settles the seat. This does not need the tmux
  session of the team: a pane ends with its server, so a server that is proved
  ended has no pane of the replacement, also when a new server uses the same pane
  numbers. A server that does not answer and is not proved ended keeps the
  refusal. A pane that is in several sessions of a tmux group is one pane, and
  the pane of another agent of the team is never named for closing. While another
  `amq` command holds the launch lease, the rerun says to wait and names no pane.
  A pane that it finds without complete marks is never settled away, also in
  another session: the refusal names the pane and the command that closes it. A
  pane with a different start command in the session of the layout, or a pane
  list that AMQ cannot read, keeps the refusal.
- A replacement can confirm its conversation and then end before AMQ records it.
  The rerun then records it as an ended seat, also when its pane is gone, and
  names the command that starts the seat again. When the other agents ended too,
  that command refuses and names `amq launch`.
- A settled seat has no terminal in the layout. `amq launch` and its `--dry-run`
  then do not attach: they return exit 6, say that the running layout has no
  seat for it, and name the launch with `--on-live keep` that starts it. A
  layout that cannot take a new seat next to its living seats, for example one
  with a declared `main` layout, needs the end of the other agents first. The
  text then says so and names `amq launch close` and `amq launch`.
- A window of the user in the tmux session of the layout keeps that session open
  after the last seat ended. `amq launch close` then leaves the session, and the
  `amq launch` after it refuses because a session with this name exists.
- A layout inside a tmux session of the user cannot replace a seat. A seat
  replacement also refuses while a declared agent cannot start, for example
  because it is not installed. Next to a living seat the text then says to end
  the other agents first. AMQ cannot check the saved conversations in the second
  case, so the command has `--allow-fresh-fallback`, and the text says which
  ended seat starts a new conversation if AMQ cannot resume the saved one.

When the end cannot be proved, for example because another tmux server answers
or a pane moved to another session, the launch refuses with `inspect_unknown`
or `live_participant_refused` and says which panes to look for.

Rex is a preview backend. A Rex binding records the Rex server generation and,
when the server reports it, the server's host id, which a restart keeps. Each
change AMQ makes to a Rex layout checks that generation on the
connection that makes the change. A create runs only on the generation its
journal names. Rex restores tabs and panes after a server
restart with a login shell in each pane, so the restored tab is a different
backend context. With `recover_exited_seats` on, an explicit `amq launch` can
adopt it and bring its seats back (see
[Recover a Rex layout after a server restart](#recover-a-rex-layout-after-a-server-restart));
otherwise `amq launch` reports `foreign_binding`.
`amq launch --launcher rex --rebind` starts a fresh generation; the operator
closes the restored tab.

Rex recovery finds a journaled layout by its recorded tab and pane identities.
A renamed tab, a pane of any kind that is added, moved, detached or missing, or
a changed generation returns `action_required` and preserves the journal. A
journal with no recorded identities is never absent. A tab that carries the
launch's name is foreign. With no such tab the launch is unknown: a Rex create
whose result was lost may have made a tab, a user can rename that tab, and no
Rex inventory field carries the launch nonce. Rex Create has no partial result to
roll back, and Rex Close closes only the panes the binding owns, never the
tab. A close or focus that meets a changed generation returns
`action_required`, and an interrupted close names the panes it closed.

A `current_window` layout shares its tab with panes of the user. The binding
owns its panes, never that tab: every check, seat change, and close looks only
at the bound panes, and recovery finds them by their recorded ids, whatever the
tab's name. When Rex does not confirm a `seat replace` there, the next run
treats it as unchanged only if every other pane of the tab was there before.

A managed Rex agent starts with an empty `OSC7577_TOKEN`, so programs in that
environment send no authenticated program resume report. Rex session restore
needs both a valid report and a matching rule, so it does not resume such a
seat. AMQ leaves the server's own session-restore policy alone.

If an operator chooses to abandon recovery evidence, first inspect the exact
target without mutation:

```bash
amq cleanup --launch-journal --root <session-root> --dry-run --json
```

Removal requires confirmation or `--yes`. It removes only the unchanged
journal under the session lease. It never closes or adopts backend resources.

## Close a vacant layout

From the target project, preview a named session and use the returned
generation to close that layout from outside its seats.

```bash
amq launch close --session demo --dry-run --json
amq launch close --session demo --if-generation "$generation" --json
```

A queue outside every project directory, as in a container, is named only
by the managed session. From a directory with no project queue, close uses
the pinned base when the pin carries its root identities, and still requires
the selected session to be the pinned one.

Supply either the session name or its existing queue directory with
`--root`. Apply takes the session lease and the bound handle locks. An
active wake, a live harness, a pending recovery journal, a changed
generation, or uncertain ownership returns exit 6 with a remedy. Exit a
running harness gracefully and inspect its wake with `amq wake check`.
tmux and Rex can close a bound pane whose program has exited. Ghostty
and cmux require the bound terminals to have disappeared before AMQ
can release the binding.

A tmux binding records the process id and the start time of its tmux server.
When another server answers on the socket and the recorded one has ended, the
bound panes are gone and the close releases the binding. The recorded server
has ended when no process has its id, or when the process with that id started
more than one minute later. The close sends the new server only a list command:
its panes and sessions stay, also a session with the bound name.

The close also releases the binding when tmux answers that no server runs on
the socket. tmux gives the same answer when only the socket file was removed
and the old server still runs, so this answer does not prove that the server
ended. A layout that was opened beside a launcher pane is released only with the
proof, because its close otherwise checks that this pane is still there.

When another server answers and the end is not proved, for example because the
socket was replaced, the close refuses with `tmux_server_epoch_mismatch` and
names the process to look at. A live seat process refuses the close in each
case.

`amq launch` opens the layout again on the new server when the bound session
name is free. When a session of the new server has that name, the launch
refuses and prints a `tmux rename-session` command, before and after a close.
Any free name works; then run `amq launch` again. A layout in its own window or
beside a launcher pane needs `amq launch close` first, and the refusal prints
that command.

`--stop` also asks an idle pi seat with an empty editor to exit through its
bridge. The bridge refuses a busy turn, a nonempty editor, an open extension
prompt, a changed session generation, or an expired request without stopping
the seat. Its dialog check covers only extension `ctx.ui` select, confirm,
input, and editor prompts; built-in pi selectors hold no session work and are
not refusal reasons. A live pi seat is stopped only in tmux or Rex, and only
when AMQ recorded the seat's own terminal process: a launch does so with
`recover_exited_seats`, and `amq launch seat replace` always does. Otherwise it
stays refused. A Claude Code seat on macOS exits through its terminal wake
only when Claude's own session record proves the exact interactive process,
conversation, process start, and idle status, no question or permission dialog
is open, and the terminal's last read was AMQ's own completed write. With
working dialog hooks, the wake uses those hooks to prove the dialog state. That read fact is kept even while the
`input_guard` waiting policy is off. A seat with no AMQ doorbell since its wake
started, AMQ's own unsubmitted text, or an earlier incomplete delivery refuses.
With working dialog hooks, the wake types `/exit` once, with no rescue Enter
and no signal. When the dialog hook is entirely missing, the wake instead sends
one `SIGTERM` to the exact Claude process after the same final process, idle,
dialog and terminal-read checks under its lock. A partial, disabled, stale or
unreadable hook still refuses. The signal path loses text typed but not sent;
the dry-run and close warning say so. A later read (including a focus report),
an unusable read time, Linux, or any missing proof refuses and names the seat
and reason. Only the read sampled after the raw
`/exit` settle and one 10 ms poll (about 160 ms) is credited to AMQ. A key between the drain and
that sample counts as AMQ's own, as for the doorbell guard; a read first visible
after the sample fails closed. Any later read, including one during the final
Claude check, refuses. Close refuses on paste seats; Claude uses raw delivery by
default. Dry-run reports `stop_preflight: ready` or its refusal reason for
every live Claude seat. A ready result prints `claude --resume ID`; run it in
the original folder with the same Claude configuration directory. A signal-stop
normally returns exit status 143.

**Claude seats without dialog hooks and all stopped Codex seats get a stop
signal. Text typed but not sent is lost.** Save any drafts first. Preview with `amq launch close --session NAME --stop --dry-run`.
On macOS, `--stop` can stop a native Codex program running alone in its
managed tmux or Rex pane. AMQ checks the process, its start time and boot,
the pane and foreground terminal, the wake, the local daemon and the saved
chat. The daemon must confirm the chat and folder, an idle turn, no open
question, no background terminal and no queued message. AMQ refuses a shared
chat, a delivery in progress, an unverified check or a seat without a local
daemon. Quit that seat by hand and run close again.

AMQ repeats the checks before sending one `SIGTERM` to the exact Codex
process. A new turn can still start between the last check and the signal.
AMQ sends no keys and no second signal. It waits for exit before closing the
terminal because Codex can leave the terminal in raw mode. To continue a
saved chat, run the printed `codex resume ID` command in its original folder
with the same Codex home.

Other live providers remain refused. Seats stop one after another. An earlier
seat can already be stopped when a later one refuses. The layout then stays open, and a
second run continues with the seats that still run. `--wait` is one absolute deadline shared by every seat for wake
retirement, stop dispatch, exit observation, and owner-bound wake recovery. The wake's connection handler caps each Claude request at 30 seconds.
If the wake accepts a Claude preflight but never replies, the handler returns `stop_timed_out` at the request deadline.
AMQ closes the layout and releases the binding only after every seat has
exited and every wake is absent, retired, or recovered.

`amq launch seat replace --keep-conversation --model <alias> --stop` reuses
that native Pi stop for a model-only replacement. The bridge rechecks idle,
generation, editor, and prompt state before shutdown. Replacement then proves
the old pane dead and every old holder's lease stale before resuming the saved
conversation. A newly busy seat returns `seat_busy_in_turn`; uncertain stop
evidence returns `stop_indeterminate`. An external inject-via wake refuses
before shutdown. Every failure after a proven stop keeps its specific reason
with `stop_state: stopped`. When the live ticket already has the requested
model, replacement writes any differing declaration and its trust before
returning `model_already_applied`; it does not plan a stop. This does not
enable live stops for other providers, live tmux seats created without
`recover_exited_seats: true`, or ordinary model-independent replacement.

Add `--remove-worktrees` to audit the exact working directories in the closed
seats' execution tickets after the close and lease release succeed. A linked
worktree is considered only when the audit proves it merged into origin's
default branch, clean of modified and untracked files, unlocked, present, and
error-free. The ticket's project must match the close project. A path named by
another registered session, or containing another session's working directory,
stays. The primary checkout and unmerged,
unpushed, dirty, locked, or unrelated worktrees stay too.

Immediately before each removal, AMQ uses its hardened Git runner to reject
ignored files and directories (including an ignored nested repository),
assume-unchanged or skip-worktree entries, ordinary dirt, and a HEAD commit
that moved after the audit. The runner ignores inherited Git overrides and
disables repository hooks, filesystem-monitor hooks, and conversion filters.
Removal uses non-force `git worktree remove` with an exact argument vector,
including for paths with spaces. A commit held only in a detached worktree's
own reflog is not detected.

A preview reports `would_remove` from the audit without removing anything.
Apply reports `removed` or `kept` with a reason for each seat worktree. An
audit, final-check, or individual removal failure is reported and does not
change the successful layout close; one failure does not prevent other
eligible removals.

The `amq/launch-close/v1` result gives the session, backend, generation,
binding state, per-target outcomes and exit code. A Codex stop includes
`stop_warning` and the target's `stop_seam: codex_signal`. A verified chat
also has a `resume_command`. A feasible preview reports
`would_close`. Apply reports `closed` after verifying terminal absence,
persisting the close, removing the exact binding and syncing its directory.
Before removing the binding, it atomically writes mode-0600
`meta/launch/last-close.json` with the generation and UTC `closed_at`. A later
`already_closed` dry run returns that same `closed_at`. A close from an older
version without this record omits the field; an unreadable record is refused
rather than treated as a legacy close. Other operations that unlink a binding
without closing a layout discard this record first. After a partial close,
inspect the reported targets and retry against the same generation. A session
with no binding or recovery journal reports `already_closed`, including on a
retry with its old generation. The session keeps its mail and conversations.

## Commands backend execution acknowledgement

An emitted command does not make a minted conversation resumable by itself.
Before AMQ prints the command, it writes a mode-0600 execution ticket for the
handle. The ticket binds the launch nonce, physical project, session-root and
working-directory identities, backend and adapter mode, AMQ and provider
executable identities, and the complete provider arguments and environment
overlay.

`coop exec` uses a private PID-preserving wrapper for emitted commands. The
wrapper checks the complete ticket immediately before provider execution. A
mismatch returns `action_required` and does not promote conversation state.
For a mint adapter, the wrapper promotes only the exact pending generation to
ready. For a capture adapter, it records `spawn_attempted`; only verified
provider start evidence can make the conversation ready.

If provider execution returns an error, AMQ changes the exact minted ready
generation back to pending with reason `spawn_failed`. A process kill in the
small interval after ready promotion and before the kernel replaces the AMQ
image can leave a ready record. The normal stale-conversation policy absorbs
this case; AMQ does not infer a second successful spawn.

On Unix, the program of a managed seat also holds a lifetime lock,
`meta/launch/executions/<handle>.lock`, that the kernel frees when the last
process of the seat ends. The ticket records the identity of the lock file, and
AMQ keeps the file for the life of the session. A launch or resume asks for
every recorded seat whether it ended:

- For a recorded process of this pid namespace and boot, only the process check
  decides. AMQ does not read the lock, so a child that outlives its program does
  not block a relaunch.
- In another container, after a reboot, or for a ticket that records no process,
  the lock decides. A held lock proves that the seat is live. In another
  container or after a reboot, a missing, replaced or unreadable lock does not
  prove that the seat ended.
- A start that fails before it records a process drops its lock record. A ticket
  with no process and no lock that is pending or `spawn_failed` never started.
- Any other seat without a recorded lock is unproven in another container or across a
  foreign binding. Only a proven reboot of the same machine, with no container,
  lets the process check decide for a bound seat without a ticket.

One seat without proof refuses the whole team with `seat_live_or_unverified`,
names that seat and changes nothing. Claude, Codex, Pi and agy seats record a
lock because their inherited file lifetime was measured. Every other provider
records none: an unmeasured provider's free lock is not proof. A platform
without `flock` records none either and keeps its process checks. The lock
protects computers or containers that share one file system; it does not replace
one-pod-per-volume in a cluster.

## Codex daemon capture

A managed Codex seat uses an existing compatible app-server daemon when its
startup state is clear and its launch options have a verified native resume
contract. AMQ never starts the daemon or edits saved Codex settings. Otherwise
the existing embedded launch is retained, and launch output, remote bindings,
and `doctor --ops` share its `Buzz approvals: terminal only: <reason>` line.

The seat needs no Codex setting. Its command is `codex --remote
unix://<socket> -c check_for_update_on_startup=false resume -C <dir>
<thread>`. AMQ builds `<socket>` from the validated binding and spells it as
Codex computes its control socket: a set `CODEX_HOME` canonicalized, otherwise
`$HOME/.codex`. An explicit `--remote` equal to that socket attaches the TUI
to the local daemon with no embedded fallback, so the `-c` that turns the
update prompt off does not move the seat off the daemon. Codex treats the
socket as its local daemon only when it is the daemon's private link (a
symlink into the user-owned 0700 shared socket directory); AMQ checks that
shape and otherwise keeps the embedded launch. A managed requirement that turns
the update check on also keeps it embedded.

The native execution ticket owns a pre-spawn `thread/start` observation. Its
`codex_daemon_thread_v1` evidence binds the handle, launch nonce, provider
version, working directory, physical session identity, socket, and daemon
process identity. It is distinct from the embedded seat's notify evidence.
The thread's AMQ routing record replaces shell-environment overrides, and is
published while the exact generation and handle remain locked, before provider
execution is acknowledged.

Before creating the thread, AMQ durably records `identity_requested`. If the
request outcome is uncertain and no evidence was persisted, automatic execution,
replacement, and ticket removal refuse and preserve the state. Persisted evidence
is reused after a crash; a journal replay cannot reset the acquisition to pending.
The TUI resumes only the acquired thread ID, after startup and directory checks
succeed again. A failed provider exec retains that identity for recovery.
Ready conversation evidence remains bound to its physical session root. Routing
publication requires the recorded socket and daemon process; a daemon restart or
endpoint change requires explicit recovery rather than silent re-adoption.

A failure proven to occur before `thread/start` returns the ticket to `pending`;
thread creation and later protocol failures preserve uncertain progress. Native
thread startup uses the same 60-second contention budget as session naming.
Sibling seats of one launch wait for its lease in turn; each live holder gets
120 seconds, which covers that budget and its checks, and the wait starts again
when the lease passes to the next holder.
An incomplete acquired ticket refuses a replacement generation: retry the
original emitted command to reuse its thread.

When retrying an incomplete native launch cannot succeed, inspect the Codex
daemon for the known thread or an orphan, then inspect the exact cleanup target:

```bash
amq cleanup --launch-execution <handle> --root <session-root> --dry-run
amq cleanup --launch-execution <handle> --root <session-root> --yes
```

Cleanup explicitly abandons an unchanged `identity_requested`,
`identity_acquired`, or `spawn_attempted` ticket under its exact session lease and
handle lock. The dry run prints the known thread ID so it can be resumed by hand.
Acquired progress requires valid bound evidence; when capture committed before
the ticket's identity update, cleanup validates that capture and displays its
thread too. Removal compares ticket bytes, file identity, and evidence references
again under the lease. It leaves all Codex threads, evidence, routing records,
conversations, and launch journals untouched. Cleanup does not require the old
executable or daemon to remain available. Tickets and evidence from an earlier
supported Codex release stay readable after an upgrade, so inspection and
cleanup still work. A CLI at or above 0.167.0 runs a new or recovered
execution when the daemon reports a release at or above 0.167.0 too. The CLI
and the daemon need not be the same release: Codex updates the daemon package
by itself, and a daemon newer than the seat CLI is a normal state.
Recovery refusals use exit 6 and name the retry or cleanup command. When a
recovery report includes evidence, human output prints it after the seat lines
as `Recovery: STATUS: EVIDENCE`. Each seat prints its reason only when it
differs from the aggregate reason. JSON includes the unchanged structured
recovery, aggregate, and per-seat reasons. Action-required inspection of a
bound layout, and an attached tmux launch on a server with no attached clients,
print their observation as `Observed: EVIDENCE` on human output (sanitized to
one line) and carry it in the optional `evidence` field in JSON. For
`launcher_not_available`, evidence names the refused launcher and its actual
detection failure. The remedy includes the saved-launcher retry when it
differs, and `--launcher commands` only when commands placement is admitted
and no saved launcher exists.

Every execution attempt, including recovery, checks inherited native-backend
exclusions and runs the full startup admission on the bound daemon before
publishing routing: provider release, sign-in, directory trust, daemon
release, hook trust, terminal instructions, managed update requirements,
and the seat's `--remote` matching the verified local socket. The daemon's
reported release has the same floor, read live. A recovered
execution that fails admission keeps its acquired thread; it never creates
a replacement.

A conversation resumes on the backend that created it; launch never moves it
implicitly. A conversation captured by notify resumes embedded. One whose
capture is `codex_daemon_thread_v1` resumes on the daemon when the launch
options are admitted, the daemon is eligible, the daemon listens at the socket
that captured the thread, and it reads the thread in the launch directory at
the release of the installed Codex on the same session. The socket path is
fixed by the canonical `CODEX_HOME`. A restarted daemon at that socket is a
successor; a daemon at another socket is not, even when it answers with the
same thread.
Static admission, including executable containment, completes before any probe
runs the provider or reads the daemon. Any other outcome (a changed endpoint,
no daemon, an option, sign-in, trust, or version that is not admitted, or a
thread the daemon does not prove) refuses with exit 6 and names the cause and
the fix, because another backend or rollout store may hold a different thread
under the same ID; `--allow-fresh-fallback` starts a new conversation instead.
Codex exposes no stable persistence-store identity, so AMQ cannot
distinguish a same-socket successor that uses a different SQLite store when it
returns the same thread ID and working directory.
A daemon resume ticket names its thread from creation and asks the
daemon to create nothing: it skips `identity_requested`, a failed verification
leaves it `pending`, and the TUI starts only after `codex_daemon_thread_v1`
evidence for the new generation binds the same thread and routing is published
again. The conversation record keeps its original evidence. Cleanup and retry of
an incomplete resume follow the rules above. When the thread is loaded
and another client is subscribed to it or a turn runs, Codex keeps its running
settings and warns that the resume settings are ignored.

Prepare authorizes the selected native or embedded identity contract. A daemon
or sign-in change that changes that selection before Apply requires a new
Prepare; Apply does not execute a different plan under the earlier authorization.

## Add a seat to a running layout

Declare the seat in `.amq/launch.json`, create its mailbox, and run:

```bash
amq launch --session NAME --on-live keep
```

The launch keeps every live seat and opens the declared seats that the layout
lacks. Without the flag it refuses with
`binding_present_without_resumable_conversation`. If one live seat cannot be
kept, no seat is opened. `--dry-run` does not accept the flag. With a launch
intent file, `amq launch --plan FILE --on-live keep --prepare --json` shows each
seat as `kept`, `created`, or `refused` without launching.

`amq setup` creates the mailbox in the default session; give it the declared
`--layout`, because it writes `columns` without one. For another session, run
`amq coop exec --session NAME --me HANDLE --no-wake true`.

tmux and Ghostty without a placement (explicit or declared), and Rex, support
this; other layouts refuse with `placement_unsupported`. Ghostty accepts exactly
one newly declared seat per launch.

In Ghostty, the join records its split before dispatch. If an interrupted
launch leaves a split whose agent did not start, close the terminal named in
the refusal and run `amq launch --on-live keep` again. If the recorded layout
is gone, inspect `amq cleanup --launch-journal --root ROOT --dry-run`, then
launch again. A binding without a generation token, or a generation probe that
fails, is unknown rather than absent; close the old Ghostty window before
launching a new generation. Joined tickets with backend identity retain the
binding's layout generation for close, seat operations, and recovery.
Terminal-only and resume-only tickets have no join anchor, as on tmux and Rex.
Reboot resume refuses a joined seat whose process never spawned and names
the relaunch remedy. A recorded terminal is
reopened only while its ticket is pending or after its holder process is proven
stale. Any post-pending ticket without holder proof refuses and names the
close-window and relaunch remedy.

In Rex, each new seat opens beside the last pane of the bound tab.

- The running layout keeps its shape. Changing `layout` from `main` to
  `columns` applies when the team is next opened; changing it to `main` refuses
  with `placement_unsupported` until then.
- If the launch is interrupted, run it again. When it left a pane whose agent
  did not start, or one that it did not record, it refuses and names that pane.
  Close the pane and run it again to open the missing seats.
- In a tab that the team shares with your own panes, such a retry also refuses
  when you opened a pane there after the interruption, because it cannot tell
  the two apart. Move your pane to another tab, then run it again.
- In a tab of its own, the team must be alone: a pane that you split into that
  tab blocks the join until you close it or move it to another tab.
- It refuses with `caller_context_differs` when another tool launched the
  layout with its own caller context.
- With `recover_exited_seats`, a seat that exited has the reason
  `exited_rerun_launch`, and the next `amq launch` recovers it.

## Recover an exited tmux seat

New setup declarations and board-created teams write `recover_exited_seats`
as true. Existing declarations without the key keep recovery off; add the key
to opt in, or set it to false to retain the old tmux close-on-exit behavior. For Rex see
[Recover an exited Rex seat](#recover-an-exited-rex-seat). Each seat’s execution
ticket records its pane, launch nonce and managed process. Existing layouts
need this evidence before they can be recovered: opting in cannot backfill
evidence for a seat that was never replaced or recovered.

With no dead pane or pending attempt, explicit `amq launch` focuses the layout
as usual. Otherwise it recovers retained dead seats one at a time, in declaration
order. Each attempt rechecks the layout, saved ID, former process and wake.
Other proven-dead seats wait in their original panes. Launch stops on the first
refusal and reports completed recoveries and seats still awaiting an attempt.
Pi, Claude Code, and (on tmux) embedded Codex seats recover in place: Pi
supplies its running ID through the Pi bridge, Claude Code supplies it through
its process session record, and Codex uses the rollout and writer-lock proof
below. Any other exited adapter, including agy and Codex daemon capture, refuses recovery before respawn with
`runtime conversation evidence unavailable for <adapter>` (reported as
`seat <handle>: runtime conversation evidence unavailable for <adapter>`) and
exit 6; live seats of other adapters still qualify as neighbors while a Pi or
Claude Code seat recovers. The refusal happens before an attempt ticket or
`respawn-pane` and names `amq launch seat replace --session <session> --handle
<handle>` for a fresh replacement of that one seat. A Codex seat with no
completed turn uses the same remedy; fleet-wide `--allow-fresh-fallback` is not
the recovery remedy. Each live neighbor must still own its pane, conversation
and wake. Only the replacement reports its running session ID. The
attempt records each neighbor’s exec, saved conversation, generation and wake
for comparison on retry. An unconfirmed wake, a live shell, or a replacement
adapter without running-session evidence returns exit 6. Use
`amq wake check --root <session-root> --me HANDLE` to inspect a wake that
survived its seat. When it names a stale lock, do only its step that removes the
lock, start no wake, then run the refused command again. Linux requires a live
wake in the exec’s process tree or, for a dead seat, an absent wake lock. Linux locks omit the PID namespace, and process
ancestry is unavailable after exit. Darwin has one PID space and also accepts a
matching wake lock whose recorded process is proven stale.

The seat’s execution ticket records the attempt before tmux receives it. The
next launch starts a fresh attempt when the same dead pane still has its
original generation and exit time. Neighbors can have exited in the meantime.
After a dispatch, AMQ verifies the replacement and compares the neighbors with
the snapshot taken for that dispatch. A change names the affected seat and
fact, returns exit 6 once, and records the outcome on the replacement ticket.
The next launch can recover any remaining dead seats.

An attempt cannot keep refusing because of an obsolete comparison. If tmux
consumed the generation but the replacement has yet to identify itself, the
attempt holds the only evidence of the original exec. Run `amq launch` again
when the managed holder, conversation and wake are verifiable. If that evidence
is permanently lost, let the live neighbors finish their current turns. For a
dedicated session, the refusal prints `tmux -S SOCKET kill-session -t =NAME`
with the bound socket path and exact tmux session name. This ends every live
seat in that layout too. Run the printed `amq launch --session SESSION` to
resume their saved conversations once AMQ confirms the old layout is absent.
For a shared tmux session the refusal names only the owned window
(`kill-window`) or individual participant panes (`kill-pane`). Recovery prints the seat,
pane and resumed ID after the replacement is live, and exposes them in the
per-seat JSON result.

### Embedded Codex resume proof

Only tmux records the previous seat generation this proof needs, so AMQ
reopens an embedded Codex seat on tmux and refuses it on Rex and Ghostty
before any pane change. Before an attempt ticket,
split, respawn, or key input, AMQ binds the ready `codex_notify_v1` capture to
the execution ticket, launch nonce, handle, canonical working directory, and
`CODEX_HOME`. AMQ reads the home from `CODEX_HOME` of the `amq launch`
process, otherwise from canonical `$HOME/.codex`, and it must equal the home
in the identity record, so run `amq launch` with the seat's `CODEX_HOME`.
The Codex identity record must name the same thread, home, session
root, and handle. For a fresh seat the Codex startup and prompt hooks write
that record (a launch that resumes a known thread records it through coop
exec), so a fresh seat with no record has no hook installed; AMQ names
`amq coop install-hooks --harness codex` and the seat replace remedy instead
of treating it as a mismatch. A fresh ticket takes its conversation ID from this ready
capture; a resume ticket must name it exactly once in its resolved argv.
Embedded Codex tickets remain `spawn_attempted`: AMQ accepts that state only
when the launch nonce and `ProviderProcess` match the backend's exec holder.
The thread's writer lock must be free and its current rollout must have the same
UUID and working directory.

After dispatch, AMQ requires the attempt's launch nonce and live
`ProviderProcess`. That process must hold exactly one open top-level user
rollout for the same UUID and working directory, and must have the writer-lock
file in its open-file set. AMQ rechecks the process and held lock before
confirming the replacement. Linux also requires the `/proc/locks` holder PID
to equal `ProviderProcess`. On macOS, `F_GETLK` reports a held lock without
its owner. The open-file and liveness checks remain mandatory, but a lock
handoff to another process between those checks is not attributable to a PID.

A missing, duplicate, changed, or uncertain proof returns exit 6 and preserves
the recovery attempt. Codex daemon tickets, wrapped execution, missing capture,
and unsupported shapes refuse before terminal side effects with the existing
single-seat replace remedy. When the planned replacement program is a Node
script (an npm-installed Codex), AMQ cannot know before the start whether the
reopened process keeps its PID and is Codex, so it refuses the dispatch for
every Node launcher and names the native Codex binary (first on PATH) or the
seat replace remedy. The closed seat's own launcher does not matter: only the
program about to start is judged, so a Node-launched seat still reopens
through a native planned replacement. A shell wrapper that ends in `exec`
keeps the recorded PID and is still supported.

## Stale conversations

A stale conversation is one that AMQ cannot resume safely (for example, an
uncaptured Codex launch). When `amq launch` refuses a stale seat (exit `6`), it
prints one operator remedy sentence (and records it in JSON `remedy`) naming
the stale handle(s), instructing the operator to let the other seats finish
their turns and close the session window if open, and giving the exact
`cd <project> && amq launch --session <session> [--launcher <launcher>] --allow-fresh-fallback`
command to run from a separate terminal (omitting `--launcher` when
`--launcher auto` has no bound or newly created backend). AMQ does not close
windows or run the command itself.

`--allow-fresh-fallback` (the public API's `fresh_once` decision) starts a fresh
conversation only for stale seats while resuming seats that have saved
conversations. `--fresh` starts fresh conversations for every seat in the
launch and is mutually exclusive with `--allow-fresh-fallback`.

## Recover an exited Ghostty seat

With `"recover_exited_seats": true`, an explicit `amq launch` can resume a
saved Pi or Claude Code conversation whose recorded managed process has exited,
either in a new split of its original Ghostty window (when its bound terminal
disappeared) or in its existing pane (when its bound terminal is still present).
A Claude seat that never saved a conversation starts again with `--session-id`
under its recorded ID instead of asking Claude to resume that unsaved ID. For a
missing terminal, AMQ uses the last surviving bound terminal as the split
parent; the window and surviving terminals keep their identities, and the
replacement can occupy a different position from the exited seat.

A ticket that contains the Ghostty process field from an opted-in launch
executes only on an AMQ version that knows the field; resume the layout's
seats with the version that started it or a newer one.

Recovery requires a recorded managed process that has exited and an absent or
verifiably stale wake. When the window still contains all its bound terminals
and no seat has a proven-exited holder (or `"recover_exited_seats"` is false),
launch focuses the window as usual. If a bound terminal has disappeared and its
managed process is still running, launch names the seat and PID and asks you to
retry after the process exits. If a bound terminal is still present and its
recorded holder has exited:

- For a Claude Code or Pi seat whose sole foreground process is a top-level
  login shell (`argv[0]` starting with `-`, either directly or under `login`)
  with no descendant jobs on the tty (detached non-foreground prompt helpers
  are tolerated), AMQ sends Ctrl-C and resumes that seat in its existing pane
  without changing its terminal UUID or binding. A busy or unprovable tty
  returns `action_required` (exit `6`) naming the seat, terminal, and
  foreground process and receives no key input. Known limitation: a builtin
  that the login shell itself runs at its prompt (for example `read`) is
  indistinguishable from an idle prompt; in-pane recovery and replace send
  Ctrl-C first.
- For any other provider or Codex execution shape, AMQ returns `action_required` (exit
  `6`, `ghostty_seat_recovery_unsupported`) naming the handle, window,
  terminal, exited PID, and provider, sends no key input, and prints
  `amq launch seat replace --session <session> --handle <handle>` for a fresh
  replacement of that one seat.
- A present seat whose ticket has no recorded process holder is skipped and
  focused as usual.

For a disappeared terminal, a ticket for an unsupported provider refuses with
`runtime conversation evidence unavailable for <provider>` before checking the
holder or splitting, and a ticket without a recorded process holder triggers
the whole-window remedy. Ordinary layout recovery handles an absent window.

Each seat has its own lease and journaled attempt. AMQ checks the bound
window, process identity and saved conversation again for each seat. After
sending the resume command, AMQ checks that the recorded provider process uses
the target terminal's controlling tty (the new split or the existing pane) and
that its start identity still matches. It confirms the replacement wake and the
provider's report of the same conversation ID. Under the publication lease it
verifies those facts and the window's terminal inventory again; split recovery
updates the one terminal in the binding, while in-pane recovery leaves the
unchanged binding as is. Recovery stops at the first refusal, keeping earlier
completed seats as `recovered` (code `0`), marking the refused seat
`action_required` (code `6`), and marking unattempted seats `not_attempted`.
Provider confirmation waits up to 15 seconds within the seat's 30-second
backend operation budget. A timeout leaves the original binding authoritative
and the intent and candidate terminal available for inspection. After explicit
journal cleanup, launch lists any unbound terminals still present in the
window. If the replacement ticket was written before the intent was abandoned
and the candidate terminal has since closed, use the whole-window recovery
procedure.

| Last durable action | What the next launch does |
| --- | --- |
| Before the seat intent | Checks the current binding and processes again. |
| Intent recorded, split outcome unknown | Returns exit 6 (`ghostty_seat_recovery_unfinished`) and identifies the seat and window for inspection. A split may already exist. |
| Candidate recorded, command sent, or wrapper acknowledged (or any unfinished in-pane intent before journal clear) | Returns exit 6 (`ghostty_seat_recovery_unfinished`) and identifies the candidate terminal. The original binding remains authoritative; in-pane recovery keeps the baseline binding unchanged, so it never auto-clears on retry. |
| Split candidate binding published, journal still present | Verifies the request and exact published binding, clears the matching intent under the lease, and returns `recovered`. |
| Journal cleared | Uses the updated binding for subsequent seats. |

For an unfinished attempt, inspect the window and the exact journal with the
printed `amq cleanup --launch-journal --root <session-root> --dry-run`
command. Let surviving turns finish and resolve any partial split before
confirming journal cleanup and relaunching from the project directory.

## Recover an exited Rex seat

A Rex pane stays open after its agent exits and reports how its program
exited. With `"recover_exited_seats": true` when the layout is created, each
seat's wrapper records in its execution ticket the pane it runs in
(`REX_BLOCK`), the tab and the server generation, and its own process. An
explicit `amq launch` then replaces each exited seat's pane with a new pane in
the same place that resumes the seat's saved conversation, one seat at a time
in declaration order, each under its own lease. A layout created without the
setting refuses with `managed exec evidence for this project and session is
missing`. Without the setting, a launch focuses the layout as before.

A seat qualifies when its tab holds exactly the bound panes, its pane reports
that its program exited, its ticket names that pane, tab and generation, its
recorded process is proven gone, its saved conversation is the authorized
resume, and its wake is absent or provably stale. Pi and Claude Code
seats recover. If the Pi bridge has no report for the saved conversation,
launch leaves the pane in place and prints the bridge installation instructions.
A shutdown report counts for this check. The replacement must still confirm
the conversation through its own live bridge.
Other adapters refuse before a replacement with `runtime conversation evidence
unavailable for <adapter>`. The refusal prints
`amq launch seat replace --session <session> --handle <seat>` in the terminal
and in the JSON `remedy` field. Run it from the project directory outside the
target session to start a fresh conversation in that seat.
Recovery stops at the first refusal, keeping
earlier completed seats as `recovered` (code `0`), marking the refused seat
`action_required` (code `6`), and marking exited seats not yet attempted
`not_attempted`; live seats read `unchanged`.

AMQ never types into a pane. One Rex script, on one connection, checks the
server generation, the tab, and the exited program again, splits a new pane
off the old one with the seat's command in the plan's working directory, and
closes the old pane; the new pane takes its place and keeps its size. The new
pane has a new id: the result reports it as the recovered pane, and the
binding names it once the replacement is proven. The replacement's wrapper
runs only while its pane is the recorded candidate, and only with that pane's
`REX_BLOCK`. Proof requires the acknowledged wrapper to run in the new pane,
to have left the wrapper, and to have a live wake and a provider that reports
the saved conversation. When the script refuses, or fails before it asks Rex
for the split, the tab is as it was and AMQ removes the intent. When the split
fails, its answer is lost, or its answer does not name exactly one new pane,
AMQ keeps the intent; in the last case the old pane stays open. When the answer
names the new pane, AMQ records it as the candidate before anything else, also
when Rex did not confirm closing the old pane; then no agent starts in the new
pane, because no ticket carries its launch nonce.
If a seat's execution ticket exists but does not read, or the panes of a
layout created with the setting cannot be read, the launch returns exit 6 with
the error instead of focusing the layout.

| Last durable action | What the next launch does |
| --- | --- |
| Before the seat intent | Checks the binding, the panes and the processes again. |
| Intent recorded, replacement outcome unknown | Returns exit 6 (`rex_seat_recovery_unfinished`) and names the seat, the tab, the old pane and the bound panes. It never replaces a pane again. |
| Candidate pane recorded, old pane not confirmed closed | Returns exit 6 (`rex_seat_recovery_unfinished`) and names both panes. No agent starts in the candidate pane, and the original binding remains authoritative. |
| Candidate pane recorded, acknowledgement missing or unproven | Returns exit 6 (`rex_seat_recovery_unfinished`) and names the candidate pane. The original binding remains authoritative. |
| Candidate binding published, journal still present | Verifies the request and exact published binding, clears the matching intent under the lease, and returns `recovered`. |
| Journal cleared | Uses the updated binding for subsequent seats. |

For an unfinished attempt, inspect the tab and the exact journal with the
printed `amq cleanup --launch-journal --root <session-root> --dry-run`
command. Let surviving turns finish and close the tab's panes before
confirming journal cleanup; the next launch resumes the saved conversations in
a new tab. A ticket that carries the Rex seat field executes only on an AMQ
version that knows the field.

### Recover a Rex layout after a server restart

A Rex server restart keeps the tab and pane ids and the server's host id,
ends every program, and leaves a login shell at its prompt in each pane. With
`recover_exited_seats` on, an explicit `amq launch` (not `--rebind`, not the
launch API) adopts such a layout when all of these hold, in this order:

1. The bound tab, under its launch's name, holds exactly the bound panes (a
   shared tab keeps its own name and may hold others) on
   the server whose host id the binding records, and each seat's ticket
   records its exec in its pane on the generation the binding names. A layout
   bound before AMQ recorded the host id is never adopted.
2. Every declared seat is bound, every seat is Pi or Claude Code,
   and every seat has a saved conversation. This reads records only, before anything is
   written.
3. Every recorded exec is proven gone.

Any "no" keeps `foreign_binding`; its `evidence` names the reason, and for a
seat that cannot come back, each such seat and why (for example
`seat codex: runtime conversation evidence unavailable for codex`).
`--rebind` works as before. Otherwise AMQ writes the new generation into the
binding under the launch lease, with the generation it was adopted from, and
recovers every seat as an exited seat, one at a time in declaration order.

A seat whose ticket records its exec on the generation the binding was adopted
from is a restored seat. Its pane is replaced only while it is a login shell
at its prompt or its shell has exited (the pane reports `last_exit` and no
process), which the replacement script checks on the connection that makes
the change; a pane where a program runs is refused with
`pane <id> runs a program; launch again`, nothing changes, and later seats
wait. The check does not see a background job started from the restored
shell, or text typed at its prompt and not entered, and a command entered in
the restored shell between the script's check and its close ends with the
pane. The recorded exec must be
proven gone and none of the pane's processes may carry its pid. A seat
recovered after the adoption has a ticket on the new generation and follows
the exited-seat rule again.

A launch journal from before the restart is refused as an unfinished launch or
recovery, and nothing is adopted. A second restart before every seat came
back keeps the layout `foreign_binding`: the seats that were not recovered
recorded their execs on a generation the binding no longer names.

Passing the adoption does not promise every seat comes back: a recovery can
still stop at one seat, as above, and the next launch settles it. If the launch
stops right after the generation write, the next launch finds a layout on the
current generation whose seats are all restored seats, and recovers them.

## Native resume settings

A daemon seat's settings have two carriers. The Codex terminal takes `--model <value>` and `--no-alt-screen` in its arguments. It refuses permission settings on a daemon resume, so AMQ sets `--sandbox`, `--ask-for-approval`, `-c approvals_reviewer=...` and `-c model_reasoning_effort=...` on the thread, in the request that starts or resumes it, and refuses the seat when the daemon's answer does not hold them: `codex daemon thread <id> does not hold the seat's pins (<setting>: want <value>, daemon has <value>)`. The execution ticket keeps the settings in their order, followed by the thread ID and any initial prompt; the terminal is started without the ones the thread carries.

`-c sandbox_workspace_write.network_access=...` and `-c sandbox_workspace_write.writable_roots=[]` are decided by the daemon's own configuration. A seat that pins one runs on the daemon only when that configuration already has the same value; otherwise it keeps the embedded path and says why. `--search`, the mailbox writable root, wrappers, environment overlays and bypass options also keep the embedded path. AMQ does not alter saved Codex configuration, and it does not read the thread's settings again after the terminal attaches: the owner can change them there.

## Renamed Pi executables

For a user-declared Pi executable, AMQ passes an exact session ID at launch.
The seat’s wake gives the Pi bridge 30 seconds after dispatch to report it.
Only a heartbeat from the launched process or a verified descendant can
confirm the ID. Commands printed for later execution begin this check when
they run. Stock Pi uses its existing version and flag checks.

A new ID stays pending until the wake confirms it. If the bridge fails to
report within the observation window, the wake marks the request stale.
With the wake disabled, the new ID stays pending. Enable the Pi bridge and
the wake for this seat to confirm a new ID.

Once confirmed, the ID stays ready across resumes. AMQ trusts the program
to continue honoring it, as it trusts stock Pi. A missing report on resume
leaves that evidence intact. A contradictory report in the observation window
makes the conversation stale and the next resume identifies both IDs. Use
`--allow-fresh-fallback` (the public API’s `fresh_once` decision) to start a
new conversation only for the stale seat while saved peers resume, or `--fresh`
to start fresh conversations for every seat in the launch.

The heartbeat has no authenticated launch nonce, so a process running as the
same user can report a descendant PID and the requested ID visible in argv,
within that user's existing authority over local launch state.
On Windows AMQ does not read user aliases or admit renamed Pi executables.
