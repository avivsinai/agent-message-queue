# One-way action gate

AMQ can make a harness ask the owner before selected one-way tool calls. It is
local policy evaluation, not a second permission system. It stores no
fingerprint, approval, or cooldown. The harness's dialog decides every
individual call, and a changed call asks again.

Every gate decision appends one JSON line to `~/.amq/gate-decisions.jsonl`.
The record contains only `time`, `decision`, `rule_id`, and `tool_name`. It
never contains tool input, arguments, targets, reasons, or session paths. The
file is mode `0600`. When the next record would exceed 1 MiB, AMQ moves the
complete current log to `gate-decisions.jsonl.1` and starts a new current log.
A stable `gate-decisions.jsonl.lock` serializes concurrent appends and rotation.
A log write or rotation failure is reported privately once per process and
never changes the gate decision.

## Enable Claude

The receiver installation and the policy are separate opt-ins:

```sh
amq-remote claude install-gate-hook
```

For an AMQ-rooted session, set `one_way_actions` in `root/meta/config.json`:

```json
{
  "one_way_actions": {
    "enabled": true
  }
}
```

For native sessions with no AMQ root, use the shared native policy at
`~/.amq/one-way-actions.json`:

```json
{
  "enabled": true
}
```

The root takes precedence when one is selected. It must match the inherited
session pin, including any queue pin left without a selected root. An absent
policy or `enabled: false` disables the gate. A corrupt, unsafe, or unreadable present
policy denies rather than allowing a risky call. Stop with
`amq-remote claude uninstall-gate-hook` when the receiver is no longer wanted.

An ordinary call receives no decision from the gate. Claude's permissions apply
normally. A matched call receives `ask`, which makes Claude present its own
terminal dialog. The existing `amq-remote claude install-approval-hook` can
mirror that dialog to Buzz. A match without an available owner channel is
denied. Agent text claiming that the owner approved does not count as a
decision or a channel.

## Enable Pi

Load the matching `amq-remote pi bridge-path` extension. The Pi `tool_call`
handler sends the same JSON shape through `amq gate check`. A matched call
uses an interactive TUI confirmation dialog only when `ctx.mode` is `tui` and
Pi reports UI availability. RPC UI is not an owner terminal. Instead, a live
owner binding selects the existing owner-verified Buzz dialog.

If neither channel exists, the helper denies the call. An unusable helper
result or a dialog failure also denies rather than becoming permission. Channel
availability is not approval: only the actual dialog result permits an `ask`.
The linked-task arm gate remains independent, and either gate's denial stops
the call. Each answer applies only to that call and its exact input, never to
approval or routing text from an agent. The dialog shows the complete escaped
input; an input that cannot be shown whole is denied. An approval dialog
requires the current Pi tool-call ID. An ordinary call with a missing or
disabled policy does not. With no policy and a valid queue pin, or with a
properly unpinned session and native `~/.amq/one-way-actions.json` absent,
Pi allows the ordinary call without invoking `amq`. Configured or uncertain
policy needs a matching helper, and its failures deny.

## Missing `amq` with Claude

The installed Claude hook sets `onFailure: block`. Its ten-second harness timeout
contains a three-second local Git discovery budget. A crash, timeout, or
nonzero exit cannot silently permit the call. If the installed executable is
missing, a selected queue root or a present native policy file produces an
`ask` through the normal terminal flow; otherwise the guard stays quiet. This
native fallback tests file presence, not the policy's `enabled` value. Repair
the installation rather than treating that fallback as gate state.

Hook-form inspection keeps a recognizable older ungated command ungated.
Stop, PermissionRequest, and prompt hooks use the `|| exec` guard. The gate
hook uses its own `if`/`else` guard. An unidentifiable or malformed command
is stale, not ungated.

## Policy fields

- `enabled`: enable the installed adapter.
- `use_default_rules`: defaults to `true`. Set it to `false` only to replace
  the defaults with explicit ask rules.
- `rules`: at most 256 ask-only rules with `tool`, optional `command_prefix`
  for Bash, and `effect: "ask"`. Matching is a literal prefix of the shell
  command. Rules cannot allow or exempt calls from defaults. Literal Bash
  tool-name matching is case-insensitive.
- `owned_push_urls`: owned remote URLs for pushes. Every effective push URL
  must match. Discovery applies Git `pushurl` and `pushInsteadOf` configuration
  to configured remotes. Comparison ignores only a trailing slash or `.git`
  suffix; URLs and local paths retain case.
- `protected_branches`: extra branch names, with or without `refs/heads/`.

All fields use the same JSON shape inside root `one_way_actions`.

AMQ is not a filesystem sandbox. An agent that already has harness and OS
permission to change `root/meta/config.json` or the native policy file can
change or disable the policy. Those edits are not themselves default one-way
rules. Protect the files with harness filesystem permissions and private OS
ownership, just as for any other permission configuration.

`Edit` and `Write` calls that target recognized Git configuration paths ask.
These include `.git/config`, `.git/config.worktree`, configurations under
`.git/worktrees`, `.gitconfig`, and `.config/git/config`, including their
absolute and project-relative forms. Missing or ambiguous targets are denied.
The path check is not a general filesystem sandbox; other filesystem
indirection remains subject to harness and OS permissions.

## Default rules

Program matching uses the normalized executable name, including full and
relative paths. Matching `gh` and `glab` pull/merge-request merges, approvals, closes,
reopens, and write-method API calls ask. API data flags (`-f`, `-F`,
`--field`, `--raw-field`, `--input`) imply POST without an explicit method.
GET, HEAD, and OPTIONS keep ordinary harness handling; other, missing, or
conflicting explicit methods ask. `gh alias set` and `gh alias import`, and
`gh extension install`, ask because they can install a new command. Unknown
top-level `gh` commands ask for the same reason. Matching releases, tag pushes, forced
pushes, protected/default-branch pushes, pushes to a non-owned remote, remote
branch deletion, and deletion outside the working tree ask too. Recognized
Slack/Discord/webhook and external-message tools ask.

An ordinary origin push to the current non-default, non-protected branch is
allowed only after local Git discovery verifies origin, its effective push
URLs, and `origin/HEAD`. A bare push also needs Git's resolved push remote and
branch. An explicitly named remote or URL without a refspec asks instead of
reusing the tracked push destination. `push.default`, `remote.pushDefault`, and `branch.*.pushRemote` cannot
silently turn it into an ordinary origin push. A `remote.*.push` refspec asks.
A missing or ambiguous fact does not become permission. Tags are looked up
locally, and discovery examines at most 64 remotes. Git reads use no network.
Direct URL or path push targets ask because this discovery verifies configured
remotes. Git remote `add`, `set-url`, and `rename`, plus writes to `remote.*`,
`url.*`, `push.*`, or `branch.*.push*` configuration ask; the corresponding
reads do not. Unknown Git verbs ask because they can be aliases or external
commands. Except for help and version, only `-P` and `--no-pager` are safe
Git global options here; other global options ask because they can change
repository selection, configuration, or executable routing. Shell wrappers,
unusual Git context, Git environment overrides, ambiguous tags, and commands
with relevant syntax AMQ cannot classify ask without granting permission.
Command substitutions (`$(...)` and backticks) ask, including inside double
quotes. Parameter expansion in a command/subcommand position, code evaluation,
or action path that needs resolution asks. Ordinary argument expansions such
as `echo $HOME` and `gofmt -l $f` do not by themselves ask. Literal arguments
to data-only commands, including grep patterns, stay data. Unknown wrappers
whose payloads contain a gated program ask. `env -S` and `--split-string`
re-parse their bounded argument before wrapper handling; ambiguous split
forms ask. Operand program names are limited to bare names, absolute paths,
and explicit `./`, `../`, or `~/` paths; ordinary directory paths stay data.
Quoted execution payloads use the same program-word boundaries. An environment
assignment whose value contains a gated program word asks. Git `rebase`
`--exec`/`-x`, `bisect run`, and `submodule foreach` check their execution
operands too. `make -f` follows the same stream-input rule below.
Without an explicit code option, an interpreter, `source`, or `.` with no
literal leading script operand, or with a stream operand, asks. `node --test`
keeps its native test-runner handling. More than 64 parenthesized command substitutions in one simple command asks as unverified syntax. Plain interpreter script
files are not inspected. Text built from smaller strings inside interpreter
code is not reconstructed. Inline interpreter code goes through the same command
splitter, with at most four nesting levels. Shell `-c` supports combined short
flags such as `-lc` and `-ec`. Python `-c`, JavaScript `-e`/`--print`, Ruby and
Perl eval options are inspected too. Text with command-like punctuation that
the splitter cannot classify still asks. The gate is rule-based protection,
not a general command sandbox. PR creation and read-only calls are not default
ask rules.

## Check a call

Send one object with `cwd`, `tool_name`, and `tool_input` to the dry-run
classifier. `session_id` and `harness` are optional. Describe the owner channel
separately; do not write approval text into the call.

```sh
amq gate check --root "$AM_ROOT" --owner-channel terminal --json <<'JSON'
{"cwd":"/path/to/project","tool_name":"Bash","tool_input":{"command":"gh pr merge 42"}}
JSON
```

The result is `allow`, `ask`, or `deny`, with an action and bounded reason.
This command does not grant permission or execute the call. With no root, use
the shared native policy above. `--owner-channel` accepts `terminal` or
`buzz` only when the caller really has that channel. An empty value expresses
no channel. Board owner actions are not an evidence channel yet. `--cwd` supplies a working directory when the input
has none; the process working directory is the final fallback.

`amq gate status [--json]` reports adapter support. Claude uses PreToolUse.
Pi uses `tool_call`. Codex and agy are ungated because they have no pre-tool
hook.
