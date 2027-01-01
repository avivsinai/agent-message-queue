# Codex dialog guard

Reference for `amq wake`. Dialog holds for Codex approvals. Return to [Wake operations](../wake-operations.md).

## Dialog guard (Codex approvals)

A doorbell at a Codex approval prompt cancels the pending command and runs
as a new prompt. The same marker and hold guard that prompt through
[Codex hooks](../cli.md#amq-wake-install-dialog-hook).

The installer writes `AMQ_DIALOG_HOOK=1` entries into `$CODEX_HOME/hooks.json`
(default `~/.codex/hooks.json`), after the entries already there, so the
trust of the person's own hooks stays where it is. Codex runs a new or
changed hook only after the person trusts it: open `/hooks` in Codex and
review the **AMQ approval guard** entries. Older installations show **Unnamed hook**.
Identify those entries by a command beginning with `AMQ_DIALOG_HOOK=1`.
The Codex startup review also offers "Trust all and continue".
Existing trusted entries keep working. The next install adds the label, which
changes the trust hash and requires a new review. Until the entries are trusted
and enabled, the guard is off and the seat gets the plain doorbell.

- **Open and close.** `PermissionRequest`, with no matcher, opens the marker.
  Only a turn or session event closes it: `Stop`, `Interrupt`,
  `UserPromptSubmit`, `SessionStart` (`startup|resume|clear`) or
  `SessionEnd`. A tool call's `PostToolUse` does not: Codex gives a prompt
  no call token, and a parallel call that Codex allowed without asking can
  finish with the same tool and input as the call whose prompt still shows.
  Each event closes only a marker of its own `session_id`. Subagents carry
  the root thread's `session_id`, so the main thread's `Stop` also closes a
  subagent's approval. A `SessionStart` from `startup` or `resume` closes the
  marker of any session, so a new Codex in the seat ends an approval that a
  crashed one left open. A second Codex started with the seat's `AM_ROOT`
  and `AM_ME` therefore also closes an open approval of the first one. A
  `clear` reaches the hook and closes only its own session's marker.
  `compact` and `fork` do not reach it. Codex runs no `Stop` hook for a turn
  that ends in an error. After such a turn, the next prompt of the same
  session closes the marker. After `/clear`, the `SessionEnd` of the old
  session closes it when Codex unloads that thread, about one minute later
  by default (`thread_unload_delay_secs`). With empty
  input, `amq wake dialog --harness codex close` closes an approval marker
  of any session, and `amq wake dialog close` also closes a Startup marker.
  The approval marker records its host, the Codex process that ran the
  hook: Codex starts each hook as `$SHELL -c`, so the host is the parent of
  the hook's shell. While the doorbell is held, the wake removes the marker
  once that process is gone, so an approval that a crashed Codex left open
  ends even when the seat next runs another harness. A marker that records
  no host, as when the hook cannot read its process chain, closes by any
  `Stop`, prompt or session event of any session, and by a Claude Code or
  Cursor hook too. A seat on the Codex daemon has the daemon as its host, so its marker
  ends when the daemon exits. A launch of another harness that owns the
  seat's wake, through `amq coop exec` or `amq launch`, removes a Codex
  approval marker. An approval that the daemon opens after that launch
  holds the doorbell until the daemon exits, the same Codex session has its
  next event, or a hand release. A Codex launch, also under a name from
  `~/.amq/harnesses.json`, keeps the marker, because a resume can show the
  same prompt again. So does a launch of a program that AMQ does not know,
  which may run Codex. To
  release it sooner, run `amq wake dialog close </dev/null` with the seat's
  `AM_ROOT` and `AM_ME`.
  A doorbell due mid-turn after an approval waits for the turn's end.
  `Interrupt` and `SessionEnd` have a 1 second timeout, the rest 5 seconds.
- **Identity.** Codex hooks run in the Codex process environment under the
  user's `$SHELL`. With `AM_ME` set (an embedded Codex started by
  `amq coop exec` or `amq launch`) the receiver uses it. Without it, the
  receiver takes the seat that `amq coop exec` recorded for the hook's
  `session_id`, the thread id, in `~/.amq/codex-threads`. With neither
  `AM_ME` nor that store the hook starts nothing; on a machine that has the
  store, a Codex session without `AM_ME` starts amq once per event.
- **Exit status.** The entries keep the shell as the parent and end in
  `|| true`, so an older amq that exits 2 never blocks a Codex prompt or
  continues a turn.

`amq doctor` reports, when the Codex home exists, Codex settings that run no
user hooks (`features.hooks = false` or `codex_hooks = false` in user
`config.toml`, or `features.hooks = false` or `allow_managed_hooks_only` in
`/etc/codex/requirements.toml`), missing or partial entries, a missing binary
or an older form (command, matcher, timeout, or an `async` entry, which would
let a prompt show before the marker), entries disabled in `/hooks`, and entries
whose stored `trusted_hash` does not match Codex's hash of the current entry.
It names the event for each missing or outdated trust record.
It reads the user `config.toml` and `/etc/codex/requirements.toml` only; a
project or profile layer that turns hooks off is not seen.
