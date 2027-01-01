# One-way action gate

Reference for **Action policy** in **Seats**: policy rules, owner approval, and
permission boundaries for irreversible tool calls. See
[Architecture](architecture.md#parts-and-bounded-contexts).

AMQ can make a harness ask the owner before selected one-way tool calls. It is
local policy evaluation, not a second permission system. The existing harness,
terminal, Buzz and authenticated board owner-action paths supply owner
evidence. Claude approval is bound to the exact call, spent on success, and
retained for a limited retry after a non-interrupt tool failure. AMQ stores a
bounded, sanitized approval and audit record.

When the policy is enabled, every gate decision appends one JSON line to
`~/.amq/gate-decisions.jsonl`. A disabled or missing policy creates no AMQ
home, log, or lock and records no decision. The record contains only `time`,
`decision`, `rule_id`, and `tool_name`. It
never contains tool input, arguments, targets, reasons, or session paths.
Control characters in tool names become `?`, and names are capped at 160 bytes.
On Unix, the current and rotated files have mode `0600`; Windows uses the user
profile's ACLs because Go's Unix mode bits do not apply there. When the next
record would exceed 1 MiB, AMQ renames the complete current log to
`gate-decisions.jsonl.1` and starts a new current log. A stable
`gate-decisions.jsonl.lock` serializes concurrent appends and rotation, with a
500 ms acquisition bound. A log lock, write, or rotation failure is reported
privately once per process and never changes the gate decision.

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
session pin, including any queue pin left without a selected root. Root policy
without an authenticated queue scope denies a gated call; a native binding or
native policy does not replace that queue scope. An absent
policy or `enabled: false` disables the gate. A corrupt, unsafe, or unreadable present
policy denies rather than allowing a risky call. Stop with
`amq-remote claude uninstall-gate-hook` when the receiver is no longer wanted.

An ordinary call receives no decision from the gate. Claude's permissions apply
normally. A matched call receives `ask`, which makes Claude present its own
terminal dialog, only in `default`, `acceptEdits` or `auto` permission mode. In
`auto`, Claude Code [sends the hook's `ask` to the permission
prompt](https://code.claude.com/docs/en/hooks.md) and its classifier does not
decide the call, with two exceptions. The classifier can deny a call that Claude
Code's own checks flag too, such as a write to a protected path, before any
prompt appears; AMQ then closes the request, and the next exact call asks again.
A `SubagentHandback` call runs without a prompt, so the gate denies it when a
rule matches it. `plan` mode is denied without a dialog, because Claude Code
[can run a planning command without a
prompt](https://code.claude.com/docs/en/permission-modes.md) when bypass
permissions is available. In
`bypassPermissions` or `dontAsk`, the first call opens an external approval
request and is denied without waiting. A missing or unknown mode is denied
without opening a dialog. A started tool in a no-prompt mode never supplies
owner evidence. The existing `amq-remote claude
install-approval-hook` can mirror a terminal dialog to Buzz. A match without
an available owner channel is denied. Agent text claiming that the owner
approved does not count as a decision or a channel.

A GitHub pull-request merge must select one literal PR number with a literal
host-qualified `HOST/OWNER/REPO` through `--repo`, or one strict HTTPS PR URL.
Host-relative repository names are denied. Hosts are canonical lowercase names;
uppercase, `www.` hosts, GitHub subdomains, and extra labels before a `ghe.com`
tenant are denied, while enterprise and `TENANT.ghe.com` hosts are preserved.
Dynamic targets and repositories are
denied, including repository flags before `merge`. A merge must also include
`--match-head-commit` with exactly one 40-character lowercase commit SHA.
Unquoted shell expansions, shell comments, non-shell whitespace, brace
expansion, and glob patterns (including parenthesized groups) after `merge`
are denied because they can remove or replace the target or head flag. Shell
redirections are also denied. Only known merge flags are accepted, including
grouped short flags with values. A
merge in a compound command is denied when another part is unverified. A
missing, malformed, unknown, or duplicated flag is denied before AMQ creates an
approval request. `--disable-auto` needs no head because it does not merge. The
approval names the resolved PR number, host-qualified repository, and head SHA. All three are
typed approval fingerprint fields. A different PR, repository, or SHA needs a
new approval. Boolean flags accept only bare form or exact `true` and `false`
values. GitHub checks the SHA when a direct merge or auto-merge enable is
requested. A later push can change what a deferred auto-merge or merge queue
merges; the approval does not pin that later operation.

Limit: an unknown wrapper such as `xargs`, `find -exec`, `watch`, `setsid`,
`doas`, or `parallel` is not parsed as a merge. It keeps the previous approval
behavior and does not bind a PR head.

Limit: in `default`, `acceptEdits` or `auto`, a mod can still skip the hook's `ask`
unless managed settings or a Team/Enterprise login applies. In that
configuration, started-failure evidence can reflect a mod decision rather
than a human decision.

In no-prompt modes the gate accepts only the owner's phone-signed command,
checked again on every retry. In other modes, the agent's write to the gate's
store goes through the normal permission check (a
prompt or the auto-mode classifier), unless an allow rule covers it. The gate
does not protect against an agent that deliberately rewrites AMQ's own files
under `~/.amq`: the agent and AMQ run as the same OS user. Protection against
that needs AMQ's machine agent under a separate OS user, which is not built.

## External approval

In `bypassPermissions` and `dontAsk`, the first gated call records a pending
external request, opens a dialog with the request's full ID and deadline, and
tells the agent to retry the exact same command after approval. A queue seat
receives an AMQ retry notice after approval, or a denial notice that says the
action was not approved and must not be retried. A native session with no queue
seat posts an owner-facing Buzz notice: send the idle session any message to resume it, then
retry the exact call. A later native system-notice seam can forward the owner's
own reply verbatim instead. The original call does not execute. A later retry needs an owner-signed Buzz reply:

```text
allow <actiongate-request-id> <dialog-id> once
<exact sanitized action text>
```

The dialog shows the complete signed command, including the action. The reply
must answer that dialog's post and pass signature, request-pinned owner and
agent pairing, current-input, request, dialog, option, channel, event-binding,
signed-time, and receive-time checks. Every retry verifies the signed event
again; an approval row alone is never sufficient. Reactions, local answer
files, `owner.json`, body-key events, AMQ
notices, and board tokens are not approval evidence. The board can list or deny
an external request but cannot approve it. One pending external request is
allowed per harness session and tool; rephrasing the call does not open another
dialog. A refused retry records a denied audit attempt and posts its sanitized
reason to the owner without executing the call.

The owner key belongs to the external Buzz client or the separate owner-signing
process. **Never type the owner key into a terminal an agent can drive.** If the
agent can access that key or signer, external approval cannot be trusted.

### Local pairing limitation

The enrolled machine credential lives under the AMQ home and is writable by
the same OS user as the agent. In `bypassPermissions` or `dontAsk`, a
malicious agent can replace that credential with its own owner key and sign
its own approval reply. External approval therefore verifies a correctly
signed reply from the currently enrolled credential; it is not a boundary
against an agent that deliberately rewrites local AMQ state. Treat it as a
guard against accidental one-way actions, not as protection from a hostile
agent. A hostile-agent boundary requires relay-side verification of the
owner's signature or a machine agent that runs as a separate OS user.

With that approval hook installed, a terminal denial or cancellation closes
its gate reservation promptly. Without it, some cancellations emit no tool
result or post-tool event. A later state transaction then closes the
unresolved reservation and the new call asks again. This never
turns a denial or cancellation into approval.

## Board owner decisions

Pending tool approvals appear in the board Inbox. Requests retains pending,
approved, denied, expired and spent records as read-only history after a
decision. Expiry comes from the state reader; the board does not extend an
approval or edit the state file. Agent text cannot create or approve a record.
An approved reservation that expires without a successful run is labeled
`Approved, expired before a successful run` and leaves Inbox and Status Needs
you. Failed approval reads make Status Needs you unknown, not a complete count.

The tool-approval card sends only its deny choice and owner action receipt ID.
A terminal-channel permission dialog can instead offer `Allow once` through
the board passkey flow; `amq-board passkey add` registers the key once per
computer account. Its verified proof binds the exact request, tool call,
dialog, request body, selected option and tool digest. The server consumes the
challenge, verifies the assertion, and records the approval at once through
`RecordBoardApproval`. The write-token page shows the tool name and full
unredacted request text before the passkey prompt. Signed Allow requires
complete, untruncated printable ASCII plus newlines. Redacted or otherwise
ineligible text keeps Allow terminal-only. The
public model still omits the request text. An unsigned Allow writes nothing.
Dialog Deny keeps its
two-click confirmation and uses the existing denial recorder. External
approval keeps its existing owner-key signed Buzz reply. Permission-learning
writes keep their separate signed answer digest domain. The server derives
the tool-call ID, verified operation digest, root and
membership. Pending queue requests must match the published roster seat and
exact `ready` harness conversation; revoked conversations retain history only.
Native requests use their exact trusted native binding and harness session.
The binding root must also match the base root or a published session root,
not merely the shared AMQ home. Harness-session identifiers stay private after
membership verification. Missing or inconsistent state, including missing
queue membership, hides controls rather than proving an empty list.

Board controls require the existing write token, origin check, owner pin,
an unpinned owner terminal outside an agent session, fresh snapshot and
snapshot lock. Every decision re-reads the current validated state and its
original tool binding before recording `ByBoard` evidence. Replaying the same
receipt and intent is idempotent. A different receipt cannot replace the first
decision. A spent approval cannot be reopened; an expired one grants no new
execution. The board never executes
the tool call. If answer publication fails after state recording, the state
rolls back but any written dialog answer files remain; only the terminal can
answer that dialog.

Board approvals store `owner_proof_by=board`. Older releases reject that
value and fail closed on the action-gate state. Restore this or a newer
release after a downgrade. Discarding the action-gate state file also
discards approval history and needs explicit owner acceptance; no automatic
downgrade rewrite exists.

## How the owner proved an answer

The message that carries an owner answer has `context.owner_proof`. An agent
reads it with `amq read --id <message-id> --json` or `amq drain --json`:

| `surface` | `proof` | The owner |
| --- | --- | --- |
| `board` | `passkey` | confirmed the exact answer with the board passkey |
| `board` | `click` | clicked the answer on the board |
| `terminal` | `terminal` | ran the reply in an owner terminal |
| `chat` | `signature` | signed the chat reply or reaction with the owner key |

`key` names the passkey, when it has a name. The notice after an external
approval or denial has the same field. Only the owner write paths set it:
`send`, `reply` and the bridge refuse the key from an agent. The field is a
statement for the reader and grants nothing; the gate continues to use its own
proof.

`amq thread open --json` shows the state of a question before the answer; see
[amq thread open](cli.md#amq-thread-open).

## Doctor self-test

When Claude settings exist, `amq doctor` locates the installed AMQ
`PreToolUse` command and runs its executable as
`amq-remote claude gate-hook --self-test` on six canned calls: an ordinary
command, a pull-request merge, a force push, a Git configuration edit, an
ordinary file read, and a malformed command. It compares each result with the
active policy and repository facts, so custom `ask` rules do not create false
mismatches. A disabled policy still checks the ordinary allow path and is
reported as disabled.

A missing, duplicated, unreadable, or unrecognized hook produces a clear
doctor warning. A failing call or decision mismatch names that call; a
mismatch also includes the actual and expected decisions.

The self-test is read-only. Doctor first checks a no-write capability response,
so an older installed binary is rejected before a canned call can reach its
approval path. The self-test does not open an approval dialog, reserve or
change approval state, or write files. It exercises the same scope, policy
loading, repository discovery, and decision code as the installed hook, then
stops before approval handling.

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
approval or routing text from an agent. The dialog shows the complete sanitized
JSON `display_input` returned by the helper, never raw tool input. A missing
display field shows `input hidden`; an input that cannot be shown whole is
denied. An approval dialog
requires the current Pi tool-call ID. An ordinary call with a missing or
disabled policy does not. With no policy and a valid queue pin, or with a
properly unpinned session and native `~/.amq/one-way-actions.json` absent,
Pi allows the ordinary call without invoking `amq`. Configured or uncertain
policy needs a matching helper, and its failures deny.

## Missing `amq` with Claude

One installation writes `PreToolUse`, `PostToolUse` and `PostToolUseFailure`
in one atomic settings edit. All three run `amq-remote claude gate-hook`.
Upgrade restores missing completion entries. Uninstall removes only AMQ's
marked entries and leaves unrelated harness hooks intact. Do not install the
pre-tool hook alone: a call without its completion result cannot reuse its
approval safely.

The installed hooks set `onFailure: block`. Their ten-second harness timeout
contains a cooperative three-second local Git and directory-evidence discovery
deadline. Discovery drops resolved directory evidence that arrives after that
deadline, leaving an incomplete observation and an ordinary owner prompt. Pure
command parsing and classification are bounded by `maxGateInput` and
`maxGateHookInput` (1 MiB), `maxInlineNesting` (4), `maxOpaqueCommands` (64),
and `maxResolvedDirectories` (64), not by that wall-clock deadline. The
`amq gate check` CLI uses a separate five-second discovery context. A crash,
timeout, or nonzero exit cannot silently permit the call. If the installed
executable is missing, a selected queue root or a present native policy file
produces an `ask` through the normal terminal flow; otherwise the guard stays quiet. This
native fallback tests file presence, not the policy's `enabled` value. A
missing completion executable reports an error and cannot settle approval
state. Repair the installation rather than treating either fallback as gate
state.

Hook-form inspection keeps a recognizable older ungated command ungated.
Stop, PermissionRequest, and prompt hooks use the `|| exec` guard. The gate
hook uses its own `if`/`else` guard. An unidentifiable or malformed command
is stale, not ungated.

## Claude approval lifetime and records

An approval covers one normalized policy, actor and harness session, verified
queue root scope, repository state, tool name, canonical tool input, and
destination. Policy or repository changes while the owner decides deny a stale
request. A changed call requires a new request. Only an exact allow-once owner
choice activates it. A session-scoped or broader choice cannot supply approve-
once state. The policy revision is part of the fingerprint; restoring the exact
policy within the TTL can reuse its failed approval only with complete,
verified directory evidence. An incomplete observation grants one execution;
a failed result expires it, and a fresh call asks even when no completion
arrives. Stable completion identity precedes fingerprint selection. Changed
facts while the original one-time record is pending, approved, or denied, and
any replay of an expired or spent identity, deny against the original record.
Complete-evidence approvals keep fingerprint selection, so changed facts ask as
a new request. Identical failed completion replay
is idempotent and leaves the record expired. Terminal native failure also
expires it. Current call evidence protects records saved before the one-time
marker existed. A recognized directory change with an unresolved destination
is always incomplete evidence. A verified late owner denial closes an idle
approved request instead of leaving retries open.
Every non-external initial resolution and reuse checks the Buzz or linked-owner evidence.
The dialog request must carry the same approval-request ID, original tool-call
ID, session, harness, tool, and a SHA-256 digest of the complete published
dialog request, including its text and options. The approval stores the expected
tool, a SHA-256 digest of the owner public key, the owner channel, and digests
of any linked credential and document. All must match the current evidence.
Deleted, altered, revoked, or mismatched evidence denies and records the reason.
Raw owner keys, credential IDs, and dialog text are not stored in gate state.
Requests written before these binding fields were required retire individually
with all their attempts when loaded. They cannot approve or reuse an action and
do not block unrelated requests. Other malformed state still fails closed.
Terminal started-failure reuse instead requires the current terminal approval
attempt, because that path has no separate owner-resolution file. A refused
reuse keeps the prior approved record until its TTL; later exact retries deny
and do not open a replacement request.

A real Claude `PermissionRequest` has no `tool_use_id`. AMQ binds it only when
exactly one pending reservation matches the actor, session, harness, and tool
digest. Expired undecided requests are not candidates. Zero or multiple matching
reservations deny. The receiver binds the final request before publishing it
once, never publishes an expired reservation, and closes the dialog when the
reservation TTL expires. A parallel hook that loses the bind leaves the live
reservation untouched. The receiver records owner proof privately in
`decisions/`, then writes the owner-visible `resolved/` outcome only after the
store decides. An answer that races the TTL therefore publishes only the
store's final outcome. Reuse also requires that published outcome: Buzz or
linked approval needs `Allowed`, while a bound terminal approval accepts
`Allowed` or the normal terminal outcome. A missing or expired outcome closes
the approval without retry and the next exact call asks again. Private
decision files prune with their resolved requests. Check `amq gate status`
for adapters outside Claude.

Success spends the approval. A non-interrupt `PostToolUseFailure` is the
harness evidence of a tool failure on an exact reserved tool call. AMQ treats
it as a failed attempt, so the same fingerprint may reserve another execution
before expiry. Claude Code uses this event for a command that ran and exited
nonzero, a shell process it could not start, and a tool-reported timeout. AMQ
does not inspect `error` to distinguish these cases. An approval permits at
most three execution reservations; the fourth asks again. This is a fixed
retry cap. Policy configuration can be added if real workloads need it.
Repeated harness events are idempotent and do not increase the cap. Denied or
expired requests cannot enter the approved failed-retry state.

Limit: the event does not prove that the shell started or that the command had
no effect. A publish can succeed and lose its answer; a tool-reported timeout
can also happen after an effect. An exact retry then repeats the effect
without a new owner answer. Check the destination before you retry such an
action.

A terminal-dialog outcome alone is not owner approval. The harness's exact tool
result or post-tool event settles the call. A transcript error or permission
denial does not create failed-retry approval. Approval expiry and a missing
result also close without retry. A verified owner denial is never replaced by
a later result. An interrupt on `PostToolUseFailure` records `canceled` and
closes the request without a retry. A tool-reported timeout in a non-interrupt
`PostToolUseFailure` is different: it follows the failed-attempt retry rule
above. A success after a gate denial records `overridden_after_deny` for audit;
it grants no retry. Unrelated completion events, changed tool input, and
mismatched tool-call IDs are ignored.

The reuse deadline defaults to one hour after the request. Before it, an
unresolved active execution prevents another execution. A later state
transaction closes every expired unresolved request as `no_result`; the next
pre-tool check for that action asks again. Closing does not prove that the
original execution did not start, and does not stop a running tool. While the
record is retained, a later exact result settles its original request without
approving another execution. Attempts and completions cannot move backward
past the recorded attempt timeline; a backward clock step cannot reopen a
failed approval.

Queue-root state and the native user-home state both use
`extensions/actiongate/state.json`. State and audit transitions share one
atomic write under the authorized root's lock. Records include the owner tuple,
policy and tool digests, request and attempt IDs, type and destination, status,
permission mode, expiry, and outcomes (`failed`, `spent`, `no_result`, or `canceled`). They
exclude raw commands, tool input, transcripts, owner
prose, public keys, credentials, and claimed sender handles. Userinfo in URLs,
`Authorization` header values, `--password` and `--token` values, and
`GH_TOKEN`/`GITHUB_TOKEN` assignments are masked before summary truncation.
The same redactor covers hook reasons, dialog text and session labels, Pi's
`display_input`, Buzz-mirrored dialog text, and board-facing summaries. Bare
provider tokens, secret-keyed JSON values, URL fragments, and known webhook
paths are masked too. Token boundaries and minimum lengths keep ordinary
command text and prose visible. Path-segment masking is limited to known
webhook hosts and preserves the scheme and host. Credential patterns do not
join a token split across a newline. Raw input is retained only for
authorization fingerprints and is never shown as a fallback.
Closed requests and their audit entries use a seven-day retention cutoff.
There are at most 4,096 attempts. A flood of denied attempts within one
live TTL can fill that bound and deny new calls until the requests expire;
this is deliberate fail-closed behavior. Active attempts and unresolved native
outcomes keep their linked evidence until expiry and that cutoff. Expired
undecided requests also retire after the cutoff or when the attempt bound
requires space, so old requests cannot wedge new approvals. Read storage
errors are errors, not empty approval lists. Do not edit the state file
directly.

## Policy fields

- `enabled`: enable the installed adapter.
- `require_subagent_model`: defaults to `false`. When `true`, Claude `Agent`
  and `Task` calls must name a non-empty `model`. A call without one is denied
  with an instruction to add the field; it does not open an owner approval.
  A `subagent_type` of `fork` inherits the parent model and needs no `model`.
  The gate sees every tool call, so it refuses the call before the subagent
  starts. The refusal goes only to the gate decision log, not approval or
  permission-learning state.
- `require_recursive_delete_approval`: defaults to `false`. When `true`,
  recursive deletion asks for owner approval with the `recursive_delete`
  action. This covers `rm -r`, `rm -R`, and `--recursive`, `find -delete`
  and `find -exec` deletion, recursive `git rm`, the `rimraf` command (also
  through `npx` and `bunx`), and inline interpreter code that calls
  `rmtree`, `remove_tree`, `rm_rf`, `rimraf`, `rmSync`, or `fs.rm`. Deny
  blocks the tool call. Plain `rm` of one file stays ordinary, and omitting
  the flag preserves the old behavior. The flag is one of the default rules,
  so `use_default_rules: false` turns it off. `git clean -fdx` and `-ffdx`
  already ask as `clean_destructive` through their own default rule. The
  outside-worktree rule checks `rm`, `unlink`, and `git rm` operands for `..`
  and symlink escapes with or without this flag; `find` and interpreter
  deletions outside the worktree ask only through this flag. This is accident
  protection, not a sandbox. Script files, package and Makefile scripts,
  `rsync --delete`, PowerShell and `cmd` deletes, non-Bash delete tools, and
  text built at run time are not recognized. A here-document line or
  `git rm -r --cached` that looks like a recursive delete also asks. The
  interpreter check scans every argument, so a file named `test_rmtree.py`
  can also ask. Older AMQ versions ignore this field.
- `approval_ttl_seconds`: approval reuse window, default `3600`. Zero also
  selects the default. It does not stop a running tool.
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

`Edit` and `Write` calls that target recognized Git or agent configuration
paths ask. Git paths include `.git/config`, `.git/config.worktree`,
configurations under `.git/worktrees` and `.git/modules`, hooks under
`.git/hooks` and `.git/modules/**/hooks`, `.gitconfig`, and
`.config/git/config`. Agent paths are `.claude/settings*.json`,
`.codex/config.toml`, and `.codex/rules/*.rules` directly in those
directories. Absolute, project-relative, and Windows path forms are
covered. A relative file name resolves lexically against the supplied working
directory without filesystem reads. Missing or ambiguous targets or working
directories are denied. Only `Edit` and `Write`
tool calls are covered: shell writes such as `sed -i`, redirection, `tee`,
`cp`, `mv`, and `ln -s` are out of scope. The path check does not resolve
symlinks and is not a general filesystem sandbox; other filesystem
indirection remains subject to harness and OS permissions. Hook directories
selected through `core.hooksPath`, such as `.husky/`, are ordinary project
files and are not covered; the `.git/config` that sets that option is covered.

## Default rules

Program matching uses the normalized executable name, including full and
relative paths. Matching `gh` and `glab` pull/merge-request merges, approvals, closes,
reopens, and write-method API calls ask. `gh pr ready` and `gh pr edit` ask.
Any `glab mr update` other than a sole `-h` or `--help` asks as an edit, and `glab mr delete` asks.
A non-approve `gh pr review` with `--body` or `--body-file` asks; the same
review without a body keeps ordinary handling. `glab mr note` and its
`comment` alias ask as external messages. Only a sole `-h` or `--help` is
read-only; listing forms also ask because installed glab versions differ.
API data flags (`-f`, `-F`,
`--field`, `--raw-field`, `--input`) imply POST without an explicit method.
GET, HEAD, and OPTIONS keep ordinary harness handling; other, missing, or
conflicting explicit methods ask. `gh alias set` and `gh alias import`, and
`gh extension install`, ask because they can install a new command. Unknown
top-level `gh` commands ask for the same reason. Matching releases, tag pushes, forced
pushes, protected/default-branch pushes, pushes to a non-owned remote, remote
branch deletion, and deletion outside the working tree ask too. Forced
worktree removal asks. `git clean` with `-d`, `-x`, or `-X` asks unless a
dry-run flag is present; force is not required. Recognized
Slack/Discord/webhook and external-message tools ask.

Directory changes and deletions resolve both bash's logical path and the
filesystem's physical path. A relative deletion after a resolved `cd` in a
top-level `&&` chain uses that directory; other forms also check the original
directory. A `cd` operand that does not start with `/`, `./`, or `../` asks
when a later path operation depends on its target, because the caller shell's
exported CDPATH is unavailable. A set or unset CDPATH in the hook process
proves nothing about that shell. A command that does not operate on a path
after one `cd` keeps its ordinary outcome. For a missing tail, the walk keeps
raw dot and dot-dot components until it finds the deepest existing ancestor.
It resolves that ancestor's symlinks, then applies the missing tail to the real
ancestor. `..` after a missing part is trusted only when the call contains only
directory changes and checked deletions. A dangling link still refuses. Windows
junctions and bind mounts are not resolved.

An ordinary origin push to the current non-default, non-protected branch is
allowed only after local Git discovery verifies origin, its effective push
URLs, and `origin/HEAD`. A bare push also needs Git's resolved push remote and
branch. An explicitly named remote or URL without a refspec asks instead of
reusing the tracked push destination. `push.default`, `remote.pushDefault`, and `branch.*.pushRemote` cannot
silently turn it into an ordinary origin push. A `remote.*.push` refspec asks.
A missing or ambiguous fact does not become permission. Tags are looked up
locally, and discovery examines at most 64 remotes. Git reads use no network.
Direct URL or path push targets ask because this discovery verifies configured
remotes. A parsed branch push also makes one local `git worktree list` call.
When its destination branch is checked out in another worktree, the gate asks
and names the branch and claiming paths. The current worktree is excluded.
An unreadable registry asks with `branch_ownership_unverified` instead of
allowing. Branches not checked out anywhere have no claim. Non-push calls do
not list worktrees, so unrelated worktree changes do not stale their pending
approvals. A changed claim or registry completeness does stale a push approval.
Unknown pull-request and worktree subcommands ask. Shell expansions
in those verb positions and in clean or PR-review option positions ask. Quoted
simple scalar values of known data options, in attached or separate form, and
other known data operands stay ordinary. Unquoted, array, and operator
expansions ask because shell word splitting can create new options. Git remote `add`, `set-url`, and `rename`, plus writes to `remote.*`,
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

With an authenticated AMQ roster that declares at least one non-human seat
other than the actor, mutations in the primary checkout ask: `checkout` and
`switch`, including pathspec form, `restore`, `stash` except `list` and `show`,
`rebase`, `pull`, `merge`, `cherry-pick`, `revert`, `reset` with a destructive
flag or named commit, every non-dry-run `clean`, `bisect` except `log`, `view`
and `visualize`, and `symbolic-ref` deletion or its two-operand write form.
Declared seats include exited seats. Valid observed identity-only seats also
count; no liveness is inferred. A missing roster or missing `agents` key
declares nothing. A roster that fails to parse makes seat evidence unknown.
A verified linked worktree keeps ordinary handling except for `stash drop`
and `stash clear`, which change the shared stash. Help, read-only forms, and
known clean dry runs stay unchanged. Unknown checkout or roster evidence asks
for covered commands outside a verified linked worktree. Interpreter payloads
always use unknown checkout identity. Routine file edits, commits,
and other commands stay unchanged. Checkout and roster reads are lazy: an
uncovered command causes no additional registry or roster read. With no owner
channel, the ask is denied as usual.

## Check a call

Send one object with `cwd`, `tool_name`, and `tool_input` to the dry-run
classifier. `session_id` and `harness` are optional. Describe the owner channel
separately; do not write approval text into the call.

```sh
amq gate check --root "$AM_ROOT" --owner-channel terminal --json <<'JSON'
{"cwd":"/path/to/project","tool_name":"Bash","tool_input":{"command":"gh pr merge 42 --repo github.com/example/project --match-head-commit 0123456789abcdef0123456789abcdef01234567"}}
JSON
```

The result is `allow`, `ask`, or `deny`, with an action and sanitized reason.
Optional `detail` carries typed branch-claim text for owner dialog display;
`target` omits the claiming worktree paths, so board titles do not expose them.
For a matched call, `display_input` contains the complete sanitized JSON input
for owner display. This command does not grant permission, execute the call, create an approval,
or spend an existing approval. With no root, use
the shared native policy above. `--owner-channel` accepts `terminal` or
`buzz` only when the caller really has that channel. An empty value expresses
no channel. Authenticated board owner actions supply `ByBoard` evidence as
described above, not by passing agent prose or a claimed `by` field. `--cwd`
supplies a working directory when the input has none; the process working
directory is the final fallback.

`amq gate status [--json]` reports adapter support. Claude uses PreToolUse for
classification and PostToolUse/PostToolUseFailure for completion. Pi uses
`tool_call`. Codex is ungated because AMQ installs no hook for it: Codex has
[`PreToolUse`](https://learn.chatgpt.com/docs/hooks.md), but it does not support
`ask`; it reports a failed hook and continues the call. AMQ has no agy adapter,
so agy is ungated too.

Launch, resume, reboot, public Apply, and seat replacement use these same facts
for every seat they start. They warn on stderr and continue when a seat's
harness has no adapter and `one_way_actions.enabled` is false. When the policy
is enabled, they refuse with reason `gate_adapter_unavailable` before creating
the session roster or terminal layout. Use a harness with an adapter or disable
the policy to proceed. Settling an interrupted replacement and
`seat replace --abandon-failed` do not start a seat, so they neither warn nor
require admission.

Admission checks adapter support, not hook installation. A harness with an
adapter is admitted even when its hook is not installed. Run the harness's gate
hook installer separately to load that adapter.
