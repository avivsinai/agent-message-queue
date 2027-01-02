# Create and manage teams

*Reference.*

## New team

New team creates one AMQ session per team under the shared hub base:
`<hub>/<team>`. The lead, consultants, and
coders have independent harness and full-model choices. These seats are
available on claude, codex, agy, and pi when the repository configures their
catalogs. The launcher choice comes from the repository's managed
launcher preference and must be usable on this computer.
Roots with the same canonical folder count as one choice with their
combined provider catalogs and managed launchers. Roots with different bases
or one provider alias mapped to different models stay separate choices. A
root joins the first compatible choice in file order. When a folder has
several separate choices, `amq team new` requires `--repo <name>`; a saved
action resumes its original repository.
[Coordinator home](../../docs/coordinator-home.md) sets up one coordinator
for teams in many repositories.

`amq team new <path>` creates a team for the top folder of any Git worktree in
one step, with no `team.roots` entry. A folder inside a worktree is refused,
and the error names the top folder to pass. The preview names the path and says that it is not in
`team.roots`. Enter, or `--yes` with the exact Trust token, approves the path
and the folder on disk that the token covers. Such a team uses `claude`, its
lead runs `claude-opus-5-5`, and one coder runs like the lead. It uses the
launchers in `.amq/launch.local.json` of the hub folder, which
`amq setup --launcher-preference` writes, in their order: the first available
one starts the team. Its name is the folder name.

A `team.roots` entry in user-owned `~/.amq/board.json` keeps other choices for
a repository: providers, model aliases, launchers and a base. Without exact
trust, creation still needs a `team.roots` entry. Today only `amq team new`
creates teams. A project-file `team.roots` is refused because repository roots and
launch authority do not belong to untrusted repository configuration. Add a
root from an unpinned owner terminal with `amq-board team roots add <path> --name NAME --harness PROVIDER
[--harness PROVIDER ...] --launcher LAUNCHER --model ALIAS=MODEL [--model
HARNESS:ALIAS=MODEL ...] [--default-coder ALIAS] [--base REF]`. The first
provider is the legacy primary. Later providers use `harness_models`; agy is
valid only as an additional provider. Unqualified model aliases belong to the
first provider. With no `--harness`, the command lists installed claude, codex,
agy, and pi executables and prints a complete two-provider example.

The helper validates the canonical Git worktree root, appends `commands` to the
launcher preference, and prints the default lead model for `team new`. Repeating
it with the same name and path merges new providers and launchers in argument
order without duplicates and prints `Updated team repository`. Equal existing
values are no-ops. Conflicting model aliases, `--base`, or `--default-coder`
are refused without changing the file. The helper preserves unknown fields and
other roots, refuses invalid JSON and different duplicate names or roots, and
atomically updates only the user file. The `--view newteam --json` schema adds
an `aliases` list to each repository so saved drafts can resolve older root
names. Its `repositories` array combines compatible same-folder roots; roots
with different bases or conflicting provider aliases stay separate choices.

`amq team new` and `amq team defaults` are not supported on Windows because
native Windows terminal supervision is not a contract; see
[#891](https://github.com/avivsinai/agent-message-queue/issues/891).

`amq team defaults` saves owner-only lead, coder, consultant, and launcher
defaults in `~/.amq/team-defaults.json`. Without saved defaults, the lead runs
the repository model unless you pass `--lead`. If the catalog omits the
harness default, the CLI uses the first model in sorted alias order.
The interactive form leaves that choice to you. One coder uses the first
`--default-coder` of the `team.roots` entry on its primary provider, or else a
coder like the lead.
`amq team new` resolves the repository of the path, or of the current
folder, prints one schema-2 launch preview, and asks for Enter once before
creation. The path is one word, before or after the flags, or `--repo`.
In the owner's run, `amq team new` brings the board up to date before the
preview. When the hub queue has no board, it asks once on a terminal: `No board
in <hub>. If this queue had a board, stop and restore <hub>/extensions/board.
Press Enter to make a new board.` Enter makes the board and prints `Board:
created for <hub>`. End of input or any other answer makes nothing. Without a
terminal on stdin and stdout, the run asks nothing and makes no board. A board
folder on a computer with no board host identity stops every run, the previews
too: use the board on the computer that made it, or restore `board-host-id` in
the AMQ home.
`--dry-run` stops without writes and `--plan` prints the preview as JSON.
`--yes`, `--dry-run` and `--plan` never make a board: a missing board stops
them with the `amq-board sync --init` hint, and a stale board stops the
previews. An agent session may run only this plain preview: it has no
trust token and names the folder and the command that the owner runs there.
It may also ask for the team with `--request`, which brings a board that
exists up to date first and never makes one: on a computer with no board, the
refusal names the hub folder and the command for the owner.
Scripted creation uses `--yes --trust sha256:<TrustToken>`.
The token covers the versioned trust question, plan, executable, wrapper,
reviewer, terminal-only trust facts, the coordinator route, and the identity of
the repository folder on disk. When the route
changes after the preview, creation stops with `coordinator route changed`
before it reserves the action or writes anything; run `amq team new` again.
The question binds the session,
project, and required-action choices, not the internal subject digest whose
session identity exists only after session create. `--mission -` requires that
form because interactive confirmation owns stdin. After confirmation, Ctrl-C
and SIGHUP stay active until launch commit. After commit, they are ignored
until the stated deadline while Mission delivery finishes. `--action-id`
resumes a saved action and `--choice ITEM=OPTION` answers a launch choice.
Resume needs the original repository folder at its path. Resume fills the
default mission; a custom mission must be given again with `--mission` before
any write. Both commands use the matching `amq-board` sibling and owner proof,
except the plain preview from an agent session.

`amq team new --coder harness:full-model-id` adds one coder; repeat the flag
for more. The coders come in flag order, each with its own harness and model,
so one team can mix them, and they replace saved coder rows. `--coder` cannot
be combined with `--coders`, `--harness` or `--coder-model`. `amq team
defaults --coder harness:full-model-id`, repeated in place of `--coders
N:harness:model`, saves such a mix, and `amq team new` without coder flags
uses it. `--coders N` accepts a saved mix only for its own count, or 0 for no
coders. For another count, pass `--harness` and `--coder-model`, or one
`--coder` per coder. Zero coders keeps the saved consultants, and `--coders 0
--consultant none` gives the lead alone. A team has at most 6 followers,
consultants included.

A schema-2 `consultant` row declares an advice seat through the existing launch
`consultants` field. `amq team new --consultant harness:full-model-id` adds
one; repeat the flag for more. Explicit flags replace saved consultant rows in
flag order. `--consultant none` clears them. Coder flags change only coder
rows. Requests and launches use canonical order: lead, consultants, then
coders. Other request orders are refused. Each consultant runs in the project
root without a worktree. The preview states `Consultant: the lead is instructed
to request advice only; the consultant can still edit files in <root>.` The
lead sends design questions over AMQ and treats answers as advice, not
approvals. Mission goes only to the lead. Team records keep consultant and
coder seats in canonical order. Consultant seats have `role: "consultant"`; a
consultant is never a coder.

Setup makes the selected project's `.amqrc` resolve `root=<hub>/<team>`,
`base_root=<hub>`, and `session_name=<team>` through the project AMQ route.
Each root entry has `name`, absolute `project_root`, optional `base`,
`harness`, a `models` map of display alias to full model ID, optional
`default_coders`, optional `harness_models`, and `launcher_preference`.
`harness_models` maps additional schema-2 harness names to their own alias and
full-model maps. An invalid catalog prints one warning and is ignored without
dropping the root. Agy roots are available to schema-2 planning and creation.
The roots helper accepts agy only in `harness_models`, not as the legacy
primary. Saved-action recovery
reads its own plan, not the current roots. A schema-2 launcher choice must
already be in the root's `launcher_preference`; the choice moves first and the
remaining configured order stays as fallback. The CLI's Claude lead default is
`claude-opus-5-5`.
Each coder receives a board-derived, project-relative
`.worktrees/<team>-coder-N` declaration. Creation is detached at the prepared
commit. Reuse preserves registered work, branches, and uncommitted files. The
lead remains at the selected project root; New team does not create its own
lead worktree.

Configure at least one launcher per repository. Setup picks the first
configured available managed launcher. `commands` alone is refused. Up to six
coder and consultant seats are admitted. Name and Mission are required; Mission
is limited to 4000 characters. Entry calls `internal/ownerproof.GuardWrite`
on both the base and the new session root before any lookup, reservation, or
write. A marked agent session or conflicting root pin is refused before
mutation.

A signed team-request approval covers the unchanged team's later resume as
well as its first launch. After every seat is ready, the board runs the real
launch dry run, verifies that all declaration files still match the approved
bytes, and saves ordinary session launch trust for the dry run's semantic
digest. Check again performs the same check after a delayed start. A changed
declaration, failed dry run, or failed trust write does not undo a completed
team start: the board shows a warning and saves no new trust. The owner can
inspect the declaration and use the normal launch confirmation flow.

The team request asks for the `main` layout and leaves the placement target
to the launcher, as the team declaration does, so every managed launcher can
start a team. tmux starts a detached session. Ghostty opens a tab in the front
window, or a new window when none is open. Rex opens one new window. Both put
the lead on top and the consultant and coders below, because the team request
carries the consultant as an ordinary participant. Rex works only
inside a Rex pane, and only a later `amq launch` of the team declaration opens
a Rex team with a consultant in columns. Cmux opens a new workspace with
columns. A Ghostty team ends when Ghostty quits; a tmux team
keeps running.

A schema-2 team
starts only with exact preview trust from `amq team new`. Any other schema-2
request refuses before reservation, and a
saved schema-2 action refuses to continue; only `amq team new --action-id <id>`
resumes it, and a custom mission is given again with `--mission`. Before
reserving the action, a read-only setup preview validates the project `.amqrc`
root and an available managed launcher. An open, closed, or unreadable Team
record with the requested name also refuses Start. A refusal reserves no action
and creates no child session. `amq team new` in the owner's terminal then
creates the session, previews and applies its own fleet through `amq setup`,
and starts the team with the typed launch Prepare/Apply API. The declaration
and prepared request both enable
`recover_exited_seats`, so new board seats record holder and conversation
evidence for later in-place recovery on tmux, Ghostty and Rex. Cmux seats use
`amq launch seat replace`. A saved team action keeps its original recovery
choice when it resumes. An existing declaration without the key keeps recovery
off; adding the key opts in with one trust confirmation per session. An
existing declaration for another team is preserved and refused, except the
declaration of an ended team of this project: its Team record is closed and its
session folder is gone. The setup preview decides which of `.amq/launch.json`
and `.amqrc` the new team replaces. The team preview names the ended team, and
an Undo or Abort removes the replacing files, does not restore the old ones, and
keeps an `.amqrc` that setup kept. A different prepared
subject also stops the existing choice before Apply. Only a real
stale, rebind, capability, or other native launch decision adds a second
confirmation, with the required action ID and its allowed choices.

A team launch that was interrupted during Apply does not resume.
`amq team new --action-id <id>` refuses and prints how to start again: exit
each agent of the session, run `amq launch close --session <team> --stop` and
`amq session remove <team>`, then run the same `amq team new` command with
`--name <team>`. If the close or a later `amq launch` reports a recovery
journal (`launch_journal_context_mismatch`), inspect it with
`amq cleanup --launch-journal --root <session root> --dry-run`, then run it
again without `--dry-run`. Cleanup asks first and leaves any half-started
window or session as it is; close that one by hand.

After committed launch, the owner handle `user` sends Mission once directly
to `<team>-lead` in the authenticated child session created by that action,
with strict recipient validation. It uses the same owner-send path as the Team
page, never an invented source session. Owner-send
also reads the typed team record directly, so a closed or unreadable record
refuses even when the Team view says open. The brief preserves Mission
verbatim. For the single published seat with role
`coordinator`, it includes this upward relay command (substituting the seat's
actual handle and session):

```sh
amq send --to <coordinator> --session <session> --kind event --notify passive --body - <<'AMQ_OWNER_WORDS'
OWNER SAID: <the owner's exact words>
AMQ_OWNER_WORDS
```

The quoted heredoc supplies literal stdin. Dollar signs, quotes, and backticks
in the owner's words are not shell-expanded. Replace only the placeholder
line and preserve `OWNER SAID`. If the words contain a line exactly
`AMQ_OWNER_WORDS`, choose a different quoted delimiter that does not occur in
the text.

Only a direct owner instruction, decision, approval, or standing order is
relayed, with the owner's exact words. Questions, status checks, and chat are
not forwarded. When unsure, forward. Keep passive delivery unless the owner
requires immediate action. With no published coordinator, the brief contains
no relay command. Before Enter, the `amq team new` preview prints this route
as its `Coordinator:` line, or says that no coordinator is published. More
than one published coordinator
refuses Start before action reservation. A coordinator without a named session
also refuses instead of emitting an unproven route. The brief includes all seven
points of the engineering quality bar and the complete optional
[task-tag rule](../../skills/amq-lead/references/task-tags.md) for existing
delivery and review messages. Its Mission message ID, thread, and recipient
are retained by the same action, so terminal replay never sends it twice.

If Apply refuses before mutation, or the real child roster proves the lead is
absent after launch, the action does not send Mission. It closes the exact
launch generation when one exists, removes the generated fleet and only the
declaration files this action created, and ends with `launch undone`. The
session name stays used; choose a new name to start again. A failed compensation
is indeterminate; retrying the same action resumes the close and cleanup without
launching or sending Mission. Unrelated hub-roster edits do not block that
compensation resume. A roster read error or an uncertain Apply never triggers
compensation. A later `mission-sent` stage never rolls back the delivered team.

The shared Team record is `extensions/amq-team/teams/<name>.json`, with
schema, repository, session, subject digest, lead, coders, and creation time.
Mission is never stored there. The hub roster is not changed.

The durable stages are session-created, setup-preview, setup-applied,
launch-prepared, applied, compensating, and complete. Each mutation has an
explicit in-flight state. An interrupted or uncertain mutation is indeterminate
and is not re-executed automatically. Only the compensating stage resumes its
own idempotent close and exact-file cleanup. A terminal replay returns the saved result
without creating seats or resending Mission. Inspect the exact session, setup,
launch journal, outbox, and owner-action record before recovering an
indeterminate action.

Only `amq team new --action-id <id>` continues
a saved schema-2 action; a resend of its payload refuses. A new ID does not
continue the attempt: once `<hub>/<team>` exists, it is refused as an existing
team. Before Mission starts, the result names the failed step but has no
lead-thread command because that thread does not exist yet. `check_thread`
appears for launch compensation and for `mission-sending` and later stages.

For an abandoned attempt, first prove that launch Apply and Mission did not
commit. Then remove the child `<hub>/<team>` (which includes
`extensions/teams/fleet.json`), the action record
`<hub>/extensions/board/owner-actions/<action-id>.json`, and only the
`.amqrc`, `.amq/launch.json`, and `.amq/launch.local.json` files that this action created in the selected
project. Preserve the hub's `meta/config.json` and every pre-existing project
declaration. After launch Apply or Mission, do not use this cleanup path and do
not start another team with the same name. Inspect the child launch journal,
Mission outbox, owner-action record, and
`<hub>/extensions/amq-team/teams/<team>.json` if present; use their typed
recovery path instead.


## Team

Team reuses the same seat projection as Coders. A session is a team only when
it has at least one declared non-coordinator role. Other observed seats stay
under `Not on a team`. Every non-human declared role except `lead` and
`coordinator` is coder-class. A roleless member displays `Unknown`. The session
need not have a lead. The coordinator is routing evidence, not a member card.
Each page retains launch facts, Floor state, and seven-day seat usage. Team and
Coders show opt-in hook activity only inside `liveness_window`, as Floor does.
Status and Floor JSON retain the raw activity record, including `observed_at`,
for older-observation notes. Home prefixes are replaced with `~`; an absolute
path outside the known home contributes only its folder name. Harness and
handle never supply a missing model or role. Cost stays unpriced when the
usage record cannot price it, and hook activity does not change the Floor state.

The session's unique declared `lead` is its team lead. No declared lead displays
`no team lead declared`; more than one displays `ambiguous team lead`. Exactly
one declared `coordinator` across the published roster is the general lead.
Human mailboxes are not agent seats. These rules never infer identity from a
handle or presence claim.

The shared team record `<base-root>/extensions/amq-team/teams/<session>.json`
is read through the shared `internal/team` record reader.
Its `repo` supplies the header's repository folder name without exposing the
path, and its RFC 3339 `created_utc` supplies `open since` on open teams.
The HTML Team page lists a closed team only when its managed launch can be
resumed, and omits `open since`. Team JSON and text omit closed teams. The roster still supplies declared membership; the record does not
supply Mission text. The unnamed base roster has no team record. A new
named-session send accepts only the selected team's uniquely declared lead.
It rechecks the Team projection, shared records, and the live identity
records in the current rosters. A closed team, a session that is not a team,
or a recipient who is not the sole live lead returns HTTP 409 without sending.
With live owner write authority, each non-lead coder row in Agents also offers
`Change model`. Its label pairs the declared alias with the plain names of
the models reported under it. Lead, coordinator and unknown-role rows have no model control.
Static HTML and seat-pinned boards have no model control either. The action
and its recovery contract are described under Coders below.
A saved result still replays by its original action id. Base-root sends keep
their existing recipient checks.

Without a matching record, an absent record omits `open since`, and Repo is
the declared `.amqrc` project name when there is one. Else text and JSON name
the pinned base-root folder, and the page names the project folder.
File timestamps do not replace the recorded creation time.
The text always says `Mission: not in the team record`; the page says
`No mission set yet.` when there is no mission. Both quote the earliest
verified direct message to the declared team lead from the declared
coordinator or the owner, whichever came first. For a team with more than
one lead, the page quotes the first such message to one of its leads. A team
with no lead has no mission. The text labels are
`The first message from the lead,` and `The first message from you,`; the
page says `the coordinator` in place of `the lead`. If the
retained window may exclude earlier messages, it adds `among the newest
read`. Subject is preferred; otherwise the first 160 Unicode characters of
the body are used. Owner mission candidates are canonical p2p messages in
the team session, use the same 50-row bound and verified text, and do not
change the direct-message or thread counts. With neither message, the text
says `The lead has sent the team lead no message yet.` and the page says
`The coordinator has sent the team lead no message yet.` Neither fact
depends on an optional record.

With live owner write authority and exactly one declared lead, a rounded
message card stays open below the conversation, with its `To: team lead` pill
inside the card. The placeholder is `Message the team. The team lead passes it
on.` There is no message-kind selector; the lead classifies
messages. It uses the existing `send.handle` action with the selected session
and live declared lead. Static pages, seat-pinned boards, and teams without one
declared lead do not offer the form.
Adding a seat to an existing team is not a board action. This view does not
change team membership. Close team and Resume team use the existing managed
launch actions described below.

Conversation contains only canonical p2p messages with one recipient, between
the declared team members and the general lead, with evidence observed in the
current session. Seat facts and usage match both session and handle.
Custom threads, broadcasts, unrelated sessions and inferred roles are excluded.
A team with no declared lead, such as one started with `amq coop exec`, also
shows the threads with messages between any two of its seats or a seat and the
general lead, most recent first, and the owner questions of its seats without
a role. Those seats keep no role label.
At most six connections and the newest 50 messages per connection are read.
When a team with no declared lead has more threads with messages, the page and
text say that only the six with the newest messages are shown.
Each displayed message is bounded to 4,096 Unicode code points. Secret-shaped
text is masked and full hexadecimal commit hashes keep nine characters. A
closed long message keeps a visible eight-line preview outside its disclosure.
Native `Show all` / `Show less` expands the bounded text without another read.
Unreadable evidence leaves metadata visible but withholds its text explicitly.
Existing owner-question asks also join the timeline by time. Their sender's
session and handle must match a declared team lead, consultant or coder, or,
in a team with no declared lead, a seat without a role. They show the
question id, subject (bounded to 200 characters), state, and creation time,
without another history read. `owner_replied` displays Answered, a ruling
without a reply displays Accepted by default. A latest direct owner reply
labelled `discuss` displays Marked to discuss and still waits. Other open
questions wait for the owner. At most 50 questions per member are retained; a
cut window says older questions are omitted. A waiting
row links to Inbox only when that view is rendered. These rows do not change
the direct-message or thread counts.
`teams[]` in Team JSON carries these records and raw facts without display
labels or record paths.

The view orders header facts, Mission, latest direct team-lead report to the
general lead, Agents, and conversation like the reference Team page. It has no
forms or write handlers. The Inbox link is ordinary navigation. Its own
script only retains chat reading positions. One selected team is visible.

Read failures use their own sources: `Questions: <detail>.` for owner asks,
`Some messages were not read: <detail>.` for message failures, and `On and off
are unknown: <detail>.` for presence failures. An unavailable tool raises no
warning. Hook activity has no separate source status, so no fourth failure
line is printed.
