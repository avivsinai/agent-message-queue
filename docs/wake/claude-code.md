# Claude Code dialog guard

Reference for `amq wake`. Native and terminal delivery, startup prompts, and dialog holds for Claude Code. Return to [Wake operations](../wake-operations.md).

## Dialog guard (Claude Code)

### Native delivery

The opt-in `claude-native` injector sends the fixed AMQ doorbell through the
launched Claude process's own inbox socket. It supports fresh managed launches on the releases named in
[Claude wake seams](../remote-compat.md#claude-code-wake-seams), without a wrapper.
Its session record is
read from the launch's Claude configuration directory ($CLAUDE_CONFIG_DIR, else
~/.claude). Set the participant's
`execution.require_wake` to `true` and
`execution.wake.injector.mode` to `claude-native` in the Launch API intent.
Existing AMQ dialog hooks are required. A SessionStart or UserPromptSubmit
hook must confirm the launch's session ID and process ancestry before delivery.

The original direct-child wake checks the connected peer PID and pins the
session and socket. A detected destination change disables native delivery
until a new launch. Native delivery retains startup and unknown dialog holds;
it can enqueue behind a known permission or question dialog without changing
the selected option. It never types terminal input or reads native auth keys.
One durable unconfirmed attempt suppresses replay until AMQ drain or DLQ
receipts close its message cohort. A successful socket write alone is not
consumption. Before any write, unavailable endpoints are rechecked at the
dialog-hold cadence without spending the input attempt budget.
Resume, `/clear`, wake repair, and self-upgrade are unsupported;
already queued native prompts cannot be retracted after a session change.

### Terminal delivery

Doorbell text and its Enter answer whatever has focus. When Claude Code shows
AskUserQuestion, ExitPlanMode, or a permission dialog, injected input picks an
option the person did not choose. The terminal gives no signal that tells an
open dialog from an idle prompt, so the opt-in guard uses
[Claude Code dialog hooks](../cli.md#amq-wake-install-dialog-hook).

The installer adds marked command hooks (`AMQ_DIALOG_HOOK=1`) to the user
settings file `$CLAUDE_CONFIG_DIR/settings.json` (default
`~/.claude/settings.json`), the file Claude Code reads, and leaves other
content as it is. The dialog guard reads the same file.
Running it again keeps current entries and replaces older forms;
`amq wake uninstall-dialog-hook` removes the entries. Running sessions pick up
the change through the settings watcher; if `/hooks` does not list the
entries, restart the session. `amq doctor` warns when `$CLAUDE_CONFIG_DIR`, or
`~/.claude` when it is not set, exists and
the hook is missing, runs an amq binary that is gone, or has an older form.
The installer reads the harness version with bounded output and a time limit,
and installs only the events that release supports. The version gates and
compatibility evidence are in [Claude wake seams](../remote-compat.md#claude-code-wake-seams).
With no readable version it leaves the optional events out. Doctor counts an
event as missing only when that release supports it.

- **Marker.** The hooks run `amq wake dialog open|close` (and `submit` on macOS
  for `UserPromptSubmit`). Claude Code can
  show several dialogs at once, the main thread's and each subagent's, so
  each open dialog is one entry: `<root>/agents/<me>/.wake.dialog/` is a
  directory of `<key>.json` files, where `<key>` is the first 32 hex digits
  of the SHA-256 of the dialog's session id, its `agent_id` (or `main`) and
  its `tool_use_id`, each entry one marker. The doorbell is held while any
  entry holds. `open` runs on `PreToolUse` for AskUserQuestion and
  ExitPlanMode, and on every `PermissionRequest`, and writes that dialog's
  entry. `close` runs on `PostToolUse` and `PostToolUseFailure` for the same
  two tools, and on `Stop`, `SubagentStop`, `SessionStart`, and `SessionEnd`
  (plus `UserPromptSubmit` on Linux; on macOS `UserPromptSubmit` runs `submit`,
  which closes main-thread entries and records `.wake.submit`). A `close` with
  empty input closes every
  entry. `SubagentStop` closes every entry of its `agent_id`. The other
  events close only entries of their own session: a tool call's close only
  the entry of that tool call, `Stop` and `UserPromptSubmit` its main-thread
  entries, `SessionEnd` (whatever its reason, `clear` included) and a
  `SessionStart` from `startup` or `resume` (a new process) all of them; a
  `--resume` of the same session in a second terminal therefore also closes
  the first terminal's entries of that session. A `SessionStart` from
  `clear`, `compact` or `fork` closes nothing. An entry also records its
  host, the Claude Code process: the `open` hook passes the pid of the
  process that ran it (`--host-pid "$PPID"`, the parent of its `sh -c`),
  and the receiver records it only when it is one of its own first two
  ancestors, each parent edge proven by its process start token. No
  executable name is matched, so an npm install that runs as `node` has a
  host too. An `open` hook of the older form passes no pid and records no
  host; `amq doctor` reports that form as stale, and
  `amq wake install-dialog-hook` replaces it. After an upgrade of amq, run
  `amq wake install-dialog-hook` or `amq-remote doctor --fix` once. A
  dialog cannot outlive its
  process, so while the doorbell is held an entry
  whose host is proven gone (not running, or its pid belongs to another process)
  closes, and `.wake.log` says `dialog host <pid> exited; entry closed`. An
  entry with no host, or a host the wake cannot prove gone, holds. Other writers (Codex, Cursor, agy,
  pi, `amq coop exec`) keep the single file `.wake.dialog`. When a Claude
  Code dialog opens over that file, the file becomes the entry
  `legacy.json` in one atomic exchange, so the path is never absent, and
  it keeps the single-file rules below. A Claude Code hook does not remove a
  single file that Codex, agy or pi wrote, except by a close with empty
  input or when it is a Codex approval marker that records no host. A
  marker the Claude Code dialog hook
  wrote closes by the rules above whether it is an entry or a single file.
  The directory goes with its last entry. The receiver exits 0 once its
  arguments parse and prints nothing on stdout; a refused hook says why on
  stderr. So the receiver never decides a tool call or a permission. The
  marker is
  advisory and is written without fsync; a marker lost in a crash leaves the
  wake as it is without the hook. Every hook has a 5 second timeout, except
  `SessionEnd` at 1 second, so the hook never extends Claude Code's exit.
- **Identity.** The receiver finds the mailbox through `AM_ME` and `AM_ROOT`
  in the Claude Code environment, which `amq coop exec` and `amq launch` set.
  A Claude Code process started without them gets no marker, and its wake
  behaves as it does without the hook. The hook command tests these in the
  shell before it starts amq: without `AM_ME` it starts nothing. A close
  skips amq only when `AM_ROOT` is absolute with no `.` or `..` segment and
  no surrounding whitespace, `AM_ME` holds only handle characters, and
  `<AM_ROOT>/agents/<AM_ME>` is a directory without a marker; otherwise it
  runs amq. Every other Claude Code session pays one `sh` per hook.
- **Hold.** Before each doorbell, reminder, or `--inject-cmd`/`--inject-via`
  delivery, the wake reads the marker. While it exists, the wake writes no
  terminal input, checks again every 2 seconds, and rings the full doorbell
  once the marker is gone. The message stays in `inbox/new`. A hold is not a
  delivery attempt: it does not use the reminder budget or write the
  notification ledger. Every terminal write checks the marker again, so a
  dialog that opens during a doorbell stops its remaining bytes; the held
  Enter is sent after the dialog closes. Urgent and interrupt mail is held the
  same way.
- **Held-doorbell notice.** A held doorbell is never silent, except during
  a busy harness turn (below). At the first
  delivery attempt a marker blocks, the wake shows a desktop notification
  titled `AMQ: <handle>@<project>[:<session>]`. Its body says how many
  messages of the whole pending cohort wait (`1 message waits.`, `N messages
  wait.`) and the hold reason, for example `1 message waits. Mail waits
  behind a Claude Code dialog (AskUserQuestion) (3 min)`. A startup marker
  shows only that a startup screen may be open, so its reason also says what
  to do when none is: `Mail waits behind the codex startup screen
  (resume_dir) (7 min). Open the seat's terminal and answer the prompt. If
  none shows, tell the agent to run amq drain --include-body` That is the
  command the doorbell types, and `amq coop exec` sets the seat's root and
  handle, so the notice names no path. If the notice returns after a prompt
  in that session, run `amq wake check --me <handle> --root <root>`, because
  the startup hooks may not reach AMQ. It also
  writes the terminal attention floor (title, bell, and an OSC 9 or OSC 777
  notice where the terminal supports one) to the wake's attention output. The
  notice repeats once per attention period (30 seconds, doubling to 15
  minutes) while the hold lasts; new messages do not make it due sooner. A
  new marker (a changed marker file) starts a new ladder, so a new prompt's
  notice shows at once, also when the wake never saw the busy turn between
  two prompts; an unchanged marker keeps its ladder.
  A change of cause logs one hold line in `.wake.log`. On
  macOS the notification comes from `osascript`; on
  Linux from `notify-send` when it is installed; elsewhere only the terminal
  floor is written. Each notification is one child process with a 2-second
  limit, and a failure is one diagnostic line. The live setting `held_notice`
  (default `true`) turns the desktop notification off; the terminal floor
  stays. During the moment before `amq coop exec` writes or clears the
  `Startup` marker, the wake holds without a notice.
- **Hold after a permission dialog.** Permission hook input has no tool
  call id, so no hook of a tool call clears a permission marker: a call that
  Claude Code allows without asking, with the same tool and input, would
  close a dialog that still shows. The events above clear it, and so does
  the session transcript. While a
  permission dialog blocks a tool call, the main chain writes no new
  assistant message, because the model waits for the whole tool batch. At
  each recheck (every 2 seconds while the doorbell is held, on the input
  retry ladder once the marker is older than 10 minutes) the wake reads the
  same bounded transcript tail as below and removes the marker when it
  holds a record with `type` `assistant`, not `isSidechain`, dated after
  the marker opened, whose message has no record dated at or before that.
  The marker opened by the end of its `opened_at` second or at its mtime,
  whichever is later. Subagent (sidechain) records run alongside a dialog,
  a later record of the message that asked belongs to the same batch, and a
  record whose `model` is `<synthetic>` (an API error Claude Code writes
  itself) can land while a dialog shows, so none of them proves anything.
  A dialog of a subagent (the hook input names its `agent_id`) blocks only
  that subagent while the main chain runs on, so the main transcript never
  proves it; only the subagent's own transcript does: an assistant record
  by the same rule without the sidechain filter, or a `user` record dated
  after the marker opened that carries an interrupt (`[Request interrupted
  by user`), which a reject writes after the rejected `tool_result` and an
  Esc writes at once, so the hold ends even when no `SubagentStop` follows.
  A `tool_result` alone proves nothing, because another call of the same
  batch can finish while the dialog still shows. A permission
  hook gives no `agent_transcript_path`, so the wake reads the transcript
  where Claude Code writes it:
  `<dir>/<session_id>/subagents/agent-<agent_id>.jsonl` or one or two
  subdirectories deeper (a workflow's subagents write to
  `subagents/workflows/<wf>/`), beside the session transcript
  `<dir>/<session_id>.jsonl`. It reads only a regular file reached through
  no symbolic link, found exactly once across those depths; none, several, or
  an unreadable file is no proof. A subagent can outlive the main thread's
  turn, so the main thread's `Stop` and `UserPromptSubmit` and a
  `SessionStart` from `clear`, `compact` or `fork` do not clear its entry,
  and a later dialog's open writes its own entry beside it. It clears on its
  proof, on its own `SubagentStop`, on `SessionEnd`, or on a `SessionStart`
  from `startup` or `resume`, which is a new Claude Code process that cannot
  show the old one's dialog. A doorbell that would land mid-turn after a
  permission dialog lands once the turn moves on, the turn ends, or the
  person types.
- **AskUserQuestion and ExitPlanMode.** An entry that the call's own
  `PreToolUse` wrote keeps its tool call id, so that call's `PostToolUse` or
  `PostToolUseFailure` closes it. A `PermissionRequest` names no tool call,
  so it writes its own permission entry beside the call's entry; no open
  replaces another dialog's entry. Where the file system refuses the
  exchange that turns a single file into entries, the single file stays:
  the new dialog's marker replaces it, except that a tool call's marker
  keeps a present marker without a tool call id. Esc on such a dialog runs no hook, but  Claude Code writes a `tool_result` for that tool call id (`is_error`, "User
  rejected tool use") to the session transcript at once, or for a subagent's
  call to the subagent's own transcript, which the wake finds as for a
  subagent's permission dialog above. The marker keeps the hook's
  `transcript_path` and `agent_transcript_path`. At each recheck the wake
  reads, read-only, at most the last 256 KiB of that file (a regular file,
  no symlink followed), and removes the marker when the tail holds a
  `tool_result` for the marker's tool call id. It removes it under the
  marker lock, without waiting, and only if the marker is still the version
  it read. A missing or unreadable transcript proves nothing: the hold
  stays, and the hold line says so.
- **Esc on a permission dialog, and stale markers.** Esc or a deny on a
  permission dialog runs no hook and interrupts the turn, so no new
  assistant message follows, and the marker stays until the person's next
  prompt. While the hook stays
  installed, a marker older than 10 minutes, dated in the future, or one the
  wake cannot read, still blocks input. The wake then stops the 2-second
  recheck and retries on the input retry ladder (5 seconds, doubling to 2
  minutes), with the held-doorbell notice on the attention cadence. The
  marker's age never releases the hold, because Enter on an open permission
  dialog approves the tool call; only a hook or a transcript proof does. Each hold line in  `.wake.log` starts with the UTC time and names the marker's event, kind,
  harness, tool, age, and transcript state.
  `Startup` is different: an aged Startup stays an open-dialog hold with
  the 2-second recheck instead of becoming `unconfirmed` on the input retry
  ladder. Input stays held, and no tight loop forms.

### Startup prompts

- **Marker creation.** Claude Code and Codex ask whether to trust a new
  directory before the session starts. Enter submits the selected answer.
  Codex can also show its update prompt first, whose default choice runs
  the upgrade. A launch publishes a Startup hold only when that launch shape
  has automatic provider-generated release evidence. New unguarded managed
  Claude launches, daemon Codex, agy, print and other non-interactive launches,
  disabled hooks or extensions, missing provider identity, and old reused wakes
  keep plain delivery. Unguarded Codex resume, fork, and ephemeral launches
  also keep plain delivery; guarded ones use their existing prompt-hook evidence. A
  bypass flag is allowed and can produce a hold of kind `bypass`. With the guard
  on, before it execs either harness, `amq coop exec` reads
  where the harness records trust: Claude Code's `.claude.json` (in
  `CLAUDE_CONFIG_DIR` or the home directory) for the directory or an
  ancestor inside its Git checkout, and Codex's `config.toml` `[projects]`
  for the directory or its Git trust root. Outside any Git checkout Codex
  may ask on every start and record no answer, so AMQ treats trust there as
  pending. Once its
  wake holds the agent's wake lock, coop exec writes a `Startup` marker that
  names the harness and directory when the harness has not recorded that it
  trusts the directory, including a Codex directory saved as untrusted,
  which opens on a restricted dialog. For Codex it also writes one when the
  update prompt or, on a release that reviews hooks, the hook review is not
  ruled out (see below). Otherwise it removes a
  `Startup` marker an earlier launch left. Guarded and native Claude keep
  their existing Startup markers. Guarded Claude keeps its trust-record
  release; native Claude does not release on a trust record. New unguarded
  managed Claude launches use plain delivery. Until coop exec has done this, its wake
  types nothing: coop exec passes the wake a startup-hold pipe and closes it
  only after the marker is durable and any launch-local signal file is
  synced. If Pi signal setup fails, the managed wrapper removes the marker
  and prints the error before exec. The managed wrapper then execs the provider
  in the same process.
  Claude Code native wake and Codex naming retain the provider PID; there
  is no Startup provider relay. Exec keeps the launcher and provider in one
  process, so no launcher can exit while its child still shows the prompt.

  Guarded Claude also releases on its trust record or `SessionStart` hook,
  as before. Managed Pi 1.8.0 and newer releases on `session_start` with reason
  `startup`, `new` or `resume`, or on `turn_start`; `reload` and `fork` do not close
  the original launch. Fresh Codex releases on launch-owned `session_meta`
  at or after `OpenedAt`, or a later exact root `task_started`. Cursor retains its
  existing session-start and prompt-hook release. A guarded Codex marker
  never closes on a shared trust record or marker age alone.

  Provider-exit cleanup takes precedence. The owner wake matches the
  provider PID and process-start identity and removes the exact marker and
  signal files. An enabled guard never releases a hold because of its age,
  since Enter on a trust screen can accept trust for the user. For an
  unguarded managed Codex hold with rollout evidence or a managed Pi hold
  with a launch signal, missing exact evidence releases the hold after 120
  seconds, logs a warning, and performs the same cleanup. If a startup
  screen is still open then, the next doorbell can reach it as it can for an
  unheld launch. Doctor and sender views report stored hold state without
  process or descriptor scans.
  `amq wake check` reports the hold as `startup_hold`, and `amq doctor
  --ops` reports Codex as `codex_trust_hold`. `amq launch close` cleans
  Startup state after proving the seats vacant, and `amq cleanup
  --launch-execution` removes the cleaned ticket's signal files.

  A late provider hook exits quietly. After the screen is gone, close an
  exact remaining hold with `amq wake dialog --me SEAT --root ROOT
  --opened-at OPENED_AT --kind=KIND close-startup`. It reads no stdin. A
  missing or different marker returns not found; evidence that cannot close
  returns action required. A clear relaunch also removes the marker. If
  the relaunch reports a stale owner-bound wake, inspect
  `amq wake check --me SEAT --json` and follow its `next_action`.
  To read mail immediately in that session, run `amq drain --me SEAT --for-turn`.
  agy has no Startup hold; its separate OSC 7501 permission relay is
  unchanged.

  Codex's "Not now" on the update prompt records nothing, so an update
  prompt marker does not release on a config change or marker age.
  Coop exec and `amq launch` start a Codex seat that carries AMQ's `-c`
  identity overrides with `-c check_for_update_on_startup=false`. Codex shows
  the prompt only when a legacy managed configuration layer or managed/cloud
  requirement overrides it, so the flag alone is not evidence. AMQ does not
  edit `config.toml`. A daemon seat has no launch-owned terminal rollout,
  so it gets no Startup hold and keeps its existing daemon behavior.

  The version-specific checks of the update cache, directory trust, native hook
  review and resume directory are in
  [Codex wake launch compatibility](../remote-compat.md#codex-wake-launch-compatibility).
  Directory trust and native hook review are separate startup screens. Coop
  exec asks Codex's own bounded probes when available and resolves each screen
  without changing its configuration. A seat starts with no `Startup` marker
  only when all three—the update prompt, trust and hook review—are ruled out.
  Unknown or newer releases, unreadable or unproven state, `session` mode,
  arguments AMQ cannot classify, or a `--profile` launch fail closed to a
  marker only for an embedded launch with rollout evidence. The provider
  must hold the exact rollout descriptor, its first metadata must name the
  launch's user thread, and another holder makes the evidence ambiguous. A
  fresh launch binds the ID from that metadata. Resume appends to the old
  rollout without writing new metadata, so unguarded resume and fork get no
  hold. This rollout release requires fresh Codex 0.178.0 or newer; older
  guarded launches retain their existing prompt-hook path. The trust record is shared across terminals, so another
  terminal's client or prompt cannot release it. A turn-level open never
  replaces the startup marker under the marker lock. A `Stop`, `Interrupt`
  or session event never releases a Codex Startup marker.

  For a resume or fork whose launch directory differs from the recorded thread
  directory, the compatibility checks above determine whether the seat needs
  a directory prompt. Coop exec preserves the effective resume mode. An unset
  mode becomes current only when AMQ proves it, using the seat's own app-server
  current-mode override or the daemon seat's launch directory. A mode AMQ
  cannot read, an unclassifiable set of arguments, or a thread-directory mode
  whose trust or hooks AMQ did not check, holds only when the embedded
  launch has rollout evidence.
  `-i`/`--image` takes one or more values before the next option.

  A seat on the Codex daemon runs its hooks in the daemon and has no
  launch-owned rollout. It therefore gets no Startup hold rather than
  switching to an embedded provider. With `TERM=dumb` (as Codex detects it)
  Codex asks `Continue anyway? [y/N]` before its TUI starts, where the
  doorbell's Enter answers No; coop exec refuses every Codex launch there
  with a usage error that names the remedy (set `TERM` to the terminal's
  type), except help, version, and the command modes listed in
  [Codex wake launch compatibility](../remote-compat.md#codex-wake-launch-compatibility).
  An option AMQ does not classify, such as
  `-i`, refuses too. A managed launch gets the same check, with the
  provider, arguments and environment overlay of its execution ticket.

  `amq-remote` holds a turn for a Codex seat on the managed daemon whose
  thread identity coop exec recorded: while that seat has a `Startup`
  marker that needs launch-specific dialog or rollout evidence, or operator
  close, the attachment refuses the
  submit as `busy`, so a remote prompt does not end the hold while the TUI
  shows a startup screen. The seat's `CODEX_HOME` comes from the daemon:
  the thread's rollout path, `<home>/sessions/YYYY/MM/DD/...`, must name
  the home the identity record holds. The `CODEX_HOME` of `amq-remote`
  itself and the socket's directory play no part. When the daemon reports
  no rollout path of that shape, AMQ cannot find the seat's marker and
  nothing holds. A busy attachment sends nothing to Codex, and the endpoint keeps
  the request re-admittable, so the sender's retry of the same request runs
  it once the marker closes. A retry while the target is offline is `busy`
  too, and a cancel ends the request at once as `cancelled`. A request
  from Buzz or a link keeps its terminal `busy` refusal; sending it again
  takes a new request. A turn from another client does not prove that this
  terminal's startup screens closed and does not release the hold.

  A raw doorbell's submit keys wait until the terminal reports that its
  text was read. Queued text or an unavailable queue inspection keeps those
  keys pending; a timeout never submits text left behind by an exited seat.

The guard does not cover other dialogs without a hook: MCP elicitation, slash-command pickers, the `/resume` and `/model` menus, the
rewind selector, login prompts, and update prompts other than Codex's startup prompt. It also cannot recall bytes the
terminal already holds when a dialog opens. Use `--inject-mode none` when AMQ
must write no terminal input at all.
