# Hub folder for a coordinator

Guide for setting up one **Seats** coordinator across several **Team work**
sessions. See [Architecture](architecture.md#parts-and-bounded-contexts).

One coordinator seat can serve teams in many repositories. The owner gives a
goal to the coordinator. The coordinator passes the work to the lead of the
right team, and leads relay the owner's direct instructions back up. This
guide sets up a hub folder for the coordinator and adds one team per
repository.

## Names

- **Hub folder:** a folder that holds `.amqrc` and `.amq/` for the
  coordinator. It holds no product code.
- **Hub queue:** `<hub folder>/.agent-mail`, the queue root that
  `amq env --json` reports as `base_root` in the hub folder. The
  [board team reference](board/teams.md#new-team) calls it `<hub>`.

## Who runs each step

Some steps run only in the owner's own terminal, outside every agent session:

| Step | Why |
| --- | --- |
| `amq setup` without `-y` | It asks its questions in a terminal. |
| `amq setup --coordinator` of a new hub, to make its board | In an agent session, setup makes no board and names the command for the owner. |
| The first `amq launch` in the hub folder | It asks the owner to trust the launch, which needs owner proof. In an agent session on a terminal it exits with code 5. Without a terminal it exits with code 6. |
| `amq-board team roots add` (optional) | It writes owner configuration and needs owner proof. |
| `amq team new` | It needs owner proof, then Enter or `--yes --trust sha256:<TrustToken>`. Only a plain preview works without it (see below). |
| `amq send --me user` | Only the owner sends as the owner handle `user`. |
| `amq session remove` and `amq session restore` | They need owner proof. |

In an agent session or a launched seat, such as the coordinator, the
owner-proof commands refuse, and the refusal names an `unpinned owner
terminal`. So the coordinator can pass work only to teams that exist.

Two exceptions: the coordinator may preview a team with `amq team new
<repository> --dry-run` or `--plan`. The preview has no trust token. It names the folder
and the command that the owner runs there to create the team. And it may ask
for the team with `amq team new <repository> --request`: the exact plan goes to
the board Inbox, and the owner approves it there with a passkey.

## Layout

```text
<hub folder>/
  .amqrc                       {"root": ".agent-mail"}
  .amq/launch.json             the coordinator seat
  .amq/roles/coordinator.json  the coordinator role
  .agent-mail/                 hub queue
    office/                    coordinator session
    <team>/                    one session per team, made by amq team new
<repository>/.amqrc            {"root": "<hub queue>/<team>"}
```

AMQ resolves the session name `<team>` from that root. The repository
`.amqrc` does not store it.

A dedicated hub folder is recommended, not required:

- The coordinator stays out of product code, and its context holds the
  priorities of all teams.
- Every team must live in the same hub queue as the coordinator, and the
  coordinator must be in a named session. A folder whose queue holds only the
  coordinator and the teams meets both.
- A product repository can host the hub instead. Its `.amqrc` then selects the
  hub queue, and `amq team new` refuses a team for that repository root. Give
  that team another project root in `team.roots`, for example a lead worktree.

The hub folder does not need to be a Git repository. You run `amq setup` and
`amq launch` there, and neither command requires Git for the hub folder. The
coordinator seat has no worktree.
Use Git only to keep the role file and `.amq/launch.json` under version control.

## 1. Set up the hub folder

Run this in the hub folder. Run it first with `--preview` in place of `-y` to
see the changes.

```sh
amq setup --project-root "$PWD" --coordinator <harness> --model <model-id> \
  --launcher-preference <launcher> -y
```

`--coordinator <harness>` declares one seat: the handle `coordinator` with
the role `coordinator`, in the session `office`. `--default-session <name>`
names another session. `--model` is optional; without it the harness uses its
own default model.

Setup writes the role file `.amq/roles/coordinator.json` with the harness
command, the model, and one line that tells the coordinator to load the
`amq-lead` skill and follow its section "Coordinator team lifecycle". The line
is the first input of a new coordinator on Claude, Codex, Grok and pi, and of
each resume on Claude, Codex and pi. A user alias of pi gets it only at the
start. On another harness, send the line to the coordinator yourself. The role
file is part of the same preview and the same
question as the other files. A `coordinator` role file that already exists in
the hub folder or in `~/.amq/roles/` is used as it is, and setup never
replaces it. If that file declares another harness, or another model than
`--model`, setup stops before it writes anything and names the file. Edit the
role file to add other harness options, such as a permission mode. See
[Roles](launch-api.md#roles) for the format.

Setup also writes `.amqrc`, `.amq/launch.json` and `.amq/launch.local.json`,
adds AMQ entries to `.gitignore`, and makes the coordinator session
`<hub queue>/office`. Then `amq env --json` in the hub folder reports
`"root_source": "project_amqrc"` and the hub queue as `base_root`. At the end
setup prints the command of the next step.

When setup makes a new hub queue in an owner terminal, it also makes the
board. It prints how to open the board, `amq-board serve`, and how to add the
passkey that approves team requests, `amq-board passkey add`. In an agent
session, or when the queue is older than this setup and has no board, setup
makes no board and prints the command for the owner: `amq-board sync --init` in
the hub folder.

A new hub folder's declaration sets `recover_exited_seats`, so a later
`amq launch` resumes a coordinator that exited. See
[Launch recovery](launch-recovery.md) for the limits.

## 2. Start the coordinator (owner terminal)

```sh
amq launch --session office
```

On macOS, the coordinator runs `amq-board open` at every start and resume.
This reuses a live board for the hub or installs and starts its login service,
then opens the page in Google Chrome or the default browser. With no live
board and no macOS login session, it writes the service for the next login,
prints that it starts at the next login, prints no address, and opens no
browser. With a login session but no desktop, or under SSH or CI, it prints a
tokenless board address and opens no browser. A failure does not stop the
coordinator start.

Set `{"open":{"enabled":false}}` in `~/.amq/board.json` to switch off board
auto-start. The coordinator keeps the same step. `amq-board open` checks the
setting and then starts nothing and opens nothing. The board keeps running
after the coordinator ends. Run `amq-board service uninstall` to stop an
already running board and its watcher.

## 3. Create each team (owner terminal)

Run this in the hub folder, with the path of the repository:

```sh
amq team new <repository>
```

The path must be the top folder of a Git worktree. The repository has no `.amqrc`, or one that selects exactly
`<hub queue>/<team>`. `amq team new` refuses a repository `.amqrc` that
selects another queue root or that names no root.

The command needs no setup step first. The preview says that the path is not
in `team.roots`, and Enter approves the path.

Without saved team defaults, the lead runs `claude-opus-5-5` on `claude`, one
coder runs like the lead, and the launcher is the first available one from
`--launcher-preference` of step 1. Flags such as `--lead`, `--coders`,
`--coder`, `--launcher` and `--name` change the preview. To keep other choices for a
repository, add it to `team.roots` or save team defaults; see
[New team](board/teams.md#new-team).

Before the preview, the command brings the board up to date. When the hub
queue has no board, it asks once on a terminal. On a new hub queue, press
Enter: the command makes the board and prints `Board: created for <hub
queue>`. Without a terminal, it makes no board. If the hub queue had a board,
stop and restore `<hub queue>/extensions/board` instead. `amq-board sync
--init` also makes a board.

Read the coordinator line of the preview before you press Enter:

```text
Coordinator: coordinator in session office; qualifying direct owner messages are relayed upward.
```

The line `No coordinator is published; the lead brief has no upward relay
command.` means that this hub queue has no coordinator in its published
roster: the role name is wrong, the board has not seen the launch yet, or the
command runs in the wrong folder. Fix that first. A stale board stops
`--dry-run` and `--plan` with `update first: the published view is stale`;
run `amq-board sync`. A `--request` brings a board that exists up to date
itself. If the route changes after the preview, creation stops
with `coordinator route changed` before it writes anything. Run `amq team new` again.

## How work flows

- **Owner to coordinator:** the owner talks to the coordinator in its
  terminal, or sends to `coordinator` in session `office`.
- **Coordinator to lead:** every session shares the hub queue, so the
  coordinator runs `amq send --to <team>-lead --session <team>`. No `.amqrc`
  `peers` entry is needed; `peers` connects two different queue roots and
  needs an entry on both sides.
- **Lead to coordinator:** the lead brief holds the
  [upward relay command](board/teams.md#new-team) for direct owner
  instructions, decisions, approvals and standing orders. Leads also reply to
  the coordinator's messages.
- **Daily digest:** set `daily_digest` and keep
  `amq-board sync --watch --session <session> --as <observer>` running in the
  hub folder. The observer must be registered in that session and must not be
  the coordinator. Without `--session`, the watch reads the hub queue, which
  has no session, and the digest is off. A day with no problems sends no
  digest, and with no running watch no digest is sent. See
  [Board daily digest](configuration.md#board-daily-digest).
- **Standing orders:** they live in the hub queue's owner mailbox and address
  all seats, one role or one session. See
  [Standing orders](board/owner-requests.md#standing-orders).

## Order, and a changed coordinator

`amq team new` sends the lead brief once, as an owner `todo` message, when it
creates the team. It never sends the brief again. So start the coordinator
before you create a team. A team created while the hub
queue has no coordinator in its published roster has no relay rule.

To give such a lead the rule, the owner sends it with the root of the team
session. The hub folder is in no session, so `--session <team>` alone is
refused there:

```sh
amq send --me user --to <team>-lead --root "<hub queue>/<team>" --kind todo --body - <<'RULE'
Team operating rule:
When the owner writes directly to you with an instruction, decision, approval, or standing order, relay his exact words upward to your coordinator.
Replace only the placeholder line with his exact words. The quoted heredoc keeps dollar signs, quotes, and backticks literal. If his words contain a line exactly AMQ_OWNER_WORDS, choose a different quoted delimiter that does not occur in the text.
amq send --to coordinator --session office --kind event --notify passive --body - <<'AMQ_OWNER_WORDS'
OWNER SAID: <the owner's exact words>
AMQ_OWNER_WORDS
Preserve OWNER SAID. Do not forward questions, status checks or chat. When unsure, forward. Keep passive delivery unless his words ask for immediate action. Wake the coordinator only for an act-now request.
RULE
```

To move the coordinator to another session, run the setup command of step 1
again with `--default-session <new session>`, then
`amq launch --session <new session>`. The old session holds the old identity
record, which stays after the seat exits, and no command removes the record of
one seat. While both records exist, two coordinators are published and
`amq team new` refuses and names both, so create no team in that time. When
every seat of the old session has exited, run
`amq launch close --session <old session> --stop`, then
`amq session remove <old session>`, in the hub folder in an owner terminal.
Then run `amq-board sync`.
Send the same message with the new `--to` and `--session` values to every
lead. A lead keeps the route from its brief, and its relays on the old route
do not reach the new coordinator.

`amq team new` and team defaults are not supported on native Windows; see
[#891](https://github.com/avivsinai/agent-message-queue/issues/891).
