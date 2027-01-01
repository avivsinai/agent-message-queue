# Cursor dialog guard

Reference for `amq wake`. Dialog holds for Cursor approvals. Return to [Wake operations](../wake-operations.md).

## Dialog guard (Cursor approvals)

Cursor's "Run this command?" prompt selects "Run (once)" by default, so a
doorbell's Enter approves the command. Cursor runs no hook when the prompt
opens (it maps Claude Code's `PermissionRequest` and `Notification` to
nothing), but it runs `preToolUse` and waits for it to end before it decides
whether to ask. The guard uses
[its installed hooks](../cli.md#amq-wake-install-dialog-hook).

The installer writes `AMQ_DIALOG_HOOK=1` entries into `~/.cursor/hooks.json`
after the entries already there, and starts a missing file with
`"version": 1`, without which Cursor loads none of it. Cursor deletes `//`
to the end of a line and `/*` through the next `*/` before it parses the
file, inside strings too, so the entries write each `/` as `\/` and each `*`
as `\u002a`. Cursor reads the file when a session starts; restart running
sessions after an install.

- **Open and close.** `preToolUse`, with no matcher, opens the marker on
  every tool call. A matching `stop`, `sessionStart`, or `sessionEnd`
  closes it. A queued `beforeSubmitPrompt` cannot close a turn hold.
  Background abort/error stops need the same generation ID; a completed
  stop is awaited by Cursor and can close without that ID. A `postToolUse`
  does not: parallel calls
  share no prompt token, and Cursor reports a rejected call as a
  `postToolUse` too. The doorbell therefore waits from a turn's first tool
  call to the end of that turn, prompt or not. Every entry has a 5 second
  timeout and ends by printing `{}`: Cursor fails a hook whose stdout is not
  JSON, and the empty object gives no permission, follow-up or environment
  verdict.
- **Identity.** Cursor runs hooks in the agent's environment, so `AM_ME` and
  `AM_ROOT` from `amq coop exec` or `amq launch` reach the receiver. The
  commands carry the same shell gate as the Claude Code entries and
  `--harness cursor`. Cursor also runs the hooks of `~/.claude/settings.json`
  and drops a Claude Code hook whose command equals one of its own, so the
  flag keeps both. The receiver applies the same Cursor event and turn
  checks to imported Claude Code closes. Their `PreToolUse` and
  `PostToolUse` matchers (`AskUserQuestion|ExitPlanMode`) name no Cursor
  tool.
- **Startup.** With the hook installed, `coop exec` holds input before Cursor
  starts. Trust acceptance alone cannot release it because MCP and sandbox
  prompts can follow. Native `sessionStart` releases it; resumed sessions
  use the first human `beforeSubmitPrompt`. Without the hook coop exec
  writes no startup marker, and the doorbell rings plain.
- **Session naming.** coop exec starts the `/rename` namer only after it
  has published the startup marker decision. The namer waits while a dialog
  marker holds input, as the doorbell does, and checks the marker again
  before it types the command and right before its Enter; a marker then
  stops the attempt with the manual-rename reminder. When the seat is
  attended (`amq wake config --attended=true`), the attempt stops with the
  same reminder naming the attended seat.
- **Not covered.** Prompts that Cursor shows before any tool call run no
  hook: ask-question, mode switch, web search, and image approval. Esc on
  "Run this command?" opens "Tell the agent what to do instead"; that box is
  inside the same turn, so the hold covers it.

`amq doctor` reports, when `~/.cursor` exists, missing or partial entries, a
hooks file without a numeric positive integer `version`, unsafe comment
markers inside strings, a missing binary, or an older command. Reinstall
repairs AMQ entries; unrelated unsafe content needs an operator edit.
