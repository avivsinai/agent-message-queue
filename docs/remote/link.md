# Linked servers

Guide for `amq-remote`. Return to the [companion start page](../../cmd/amq-remote/README.md).

## Link

A link connects this machine to a server the user signs tasks in (for example
a web assistant). The machine dials the server; the server never connects in.
Protocol: [`amq.remote.link/1`](../../docs/remote-link-protocol.md).

1. In the server, create a link code and a consent passkey. It shows a code
   and the passkey fingerprint.
2. `amq-remote link add NAME URL --code CODE` mints the device key in the
   machine root, `~/.amq/remote/root`, unless `--root` names another root
   (`AM_ROOT` does not choose it). It redeems the code and asks for the
   fingerprint. Only a typed match pins the consent key; the server can never
   add one. The manifest gains a `links` entry (`schema_version` 2), and the
   endpoint for that root starts when none runs. It prints the commands that
   share a session and use the server's tools (`link tools`, `mcp --link`).
   A server's optional `default_tool_profile` applies when `--tools` is
   omitted (otherwise `read`). `link tools`, `link call` and `mcp --link`
   name the calling native binding when it is shared; an unshared caller
   receives the server's read tools.
3. In the session to share, from any AMQ root or none, run
   `amq-remote attach --self --link NAME` (`--consent passkey` by default, or
   `local`; `--tools read` by default; the server's `default_tool_profile`
   takes precedence when it is set). The share names the session's
   binding and runs through the endpoint of the link's root. The share adds
   no channel to a session that is connected through its AMQ mailbox. One
   link in the machine root serves every session on the machine: a pi session
   in another AMQ root is registered with its own root and is named
   `<handle> · <project>/<session>`. When the server lists
   the tool profiles it grants in its link info, `--tools` must be one of them.
   The endpoint reads the server's link info again each time the link connects,
   so a change on the server needs no restart.
4. `serve` (under `up`) keeps the link up and offers each request revision
   until the server acknowledges it. A revision the server holds with another
   digest is a conflict: never sent again, counted in `link status`.
5. To sign with another passkey (a second device), create it in the server
   and run `amq-remote link keys add NAME --code CODE`, typing its
   fingerprint. The server can remove a key, never add one.
6. A share with `--consent local` waits for you on this machine too: the
   signed task is held until you run `amq-remote link confirm ID` in a
   terminal, read the exact text on the page it opens, and confirm with
   Touch ID. That needs the link's local passkey, offered by `link add` when
   it runs in a terminal, or created later by `amq-remote link local-key NAME`
   while the endpoint runs. The endpoint serves both pages on one loopback
   port it records for the root, and the passkey is bound to that address: a
   look-alike page on another port cannot confirm. When that record is lost,
   the endpoint records a new port, and `link local-key NAME` creates the
   passkey again for the new address; a record it cannot read stops local
   confirmation until it can. A held
   task is dropped at its deadline (10 minutes) or on restart, never resent.
7. `amq-remote link status` shows each link's socket, generation, owed
   revisions, conflicts and retired sinks, and for each share whether the
   server sees it now: `shared`, or why not (`session changed`, `not attached
   now`, `no such binding`, or `ended`) with the step that fixes it. A share
   is announced only while its session is the one attached. The endpoint
   follows a session change in a live process and a proved pi resume. A
   native Claude session resumed in a new process needs
   `attach --self --link NAME` again, which keeps the share's binding name.
   `amq-remote detach --name <name>` drops an entry that has no binding.
   `amq-remote link remove NAME` retires the link's sink and deletes its device key; the records it created
   settle without network. The server keeps the machine until you unlink it
   on the server's connections page. `detach` removes the share's entry, and
   a detached session never comes back by itself.
8. A share with `--consent passkey` can take a session grant: you sign one
   grant in the server, and for up to 24 hours the server sends tasks to that
   one session with no touch per task. The machine shows a notice when it
   accepts a grant and when a grant ends, and `link status` lists each stored
   grant (binding, grant id, expiry).
   `amq-remote link grant revoke NAME [BINDING]` ends the grant of one
   binding, or of every binding of the link, at once; it needs no running
   endpoint. A grant also ends at its expiry, at `attach --self --link` again,
   at `detach`, when a consent key is added or removed, and when the server
   revokes it. A granted task that meets its binding with a different epoch
   or native session also ends the grant with the notice "session changed";
   before then `link status` says when an unattached session can serve no
   task. A granted task runs only while the harness reports that the
   session asks before a tool acts: on Codex, an approval policy of
   `untrusted` or `on-request` with the user as reviewer and a `readOnly` or
   `workspaceWrite` sandbox, and a working directory, writable roots, runtime
   workspace roots and (under `workspaceWrite`, unless excluded) `/tmp` and
   `$TMPDIR` that neither hold nor lie inside the endpoint's state directory.
   Otherwise the server must ask for a signature per task. A Claude Code
   terminal session takes a grant when the owner has installed the
   [prompt hook](claude-code.md#session-grants-and-the-prompt-hook) with
   `amq-remote claude install-prompt-hook` and its latest report names a mode
   that asks or refuses before an action without prior permission.
   A pi terminal session takes a grant when its bridge advertises
   [the granted-task guard](../../docs/pi-bridge-protocol.md#bridge-revision-6-the-guard-of-granted-tasks).
   The guard asks the user to type `yes` before each tool call except
   pi's built-in `read`, `grep`, `find` and `ls`.
   A link in the machine root (the default) can
   grant; a link kept inside a project cannot grant to that project's
   sessions. A link's state is never moved: to grant there, `link remove` it
   and `link add` it again without `--root`, or keep a signature per task.

   What you accept when you sign a grant:
   - Every passkey share takes grants: one touch on a compromised server's
     page can sign a grant where you meant to sign one task. The notice on
     this machine shows it; run `link grant revoke` if you did not mean it.
   - The server writes the task text; your passkey no longer sees each task.
   - The session reads with no dialog what it reads with no dialog now, and
     the server gets the answer back. On Codex, that is every file your user
     can read.
   - What a prompt can do with no dialog in that session, a granted task can
     do, including everything you pre-allowed in the harness. A pre-allowed
     command that runs project code (tests, a build) runs code the task
     wrote.
   - On Codex `on-request`, commands that stay inside the sandbox run with no
     dialog. With network access in the sandbox, that includes commands that
     send data to any address.
   - The server can keep the session busy and spend your usage until the
     grant ends or you revoke it.
   - A session grant covers task submission. Answering a linked approval
     requires its own passkey touch. A dialog
     you answer "yes, and do not ask again" during a granted task leaves a
     rule that later granted tasks use.
   - The mode is a report, not a lock: a change you make in the middle of a
     granted task applies to the rest of that task. A restore of the
     machine's state from a backup can bring back a grant that has not
     expired.
   - On Codex another local client of yours can change the thread's
     settings between the machine's read and the turn.

### Restart after a reboot

Nothing restarts the endpoint after a reboot unless a login service does.
`amq-remote service install` writes one that runs `amq-remote up --root ROOT`
at login (`ROOT` defaults to the machine root) and starts it now, replacing a
running one. It reports started only after it saw the service run; a loaded job
that does not run is started one time, and if it still does not run the command
exits 6 with the state and the command to start it.

- macOS: the launchd user agent
  `~/Library/LaunchAgents/io.github.avivsinai.amq-remote.plist`, logging to
  `ROOT/extensions/remote/up.log` (see [Endpoint log](flags.md#endpoint-log)). The
  Homebrew install associates it with the signed `AMQ.app` for the Login Items
  label. An older unit becomes stale after this change; run `amq-remote
  service install` again to refresh the label. Over SSH, with no login session
  to start it in, install writes it and it starts at the next login.
- Linux: the systemd user unit
  `$XDG_CONFIG_HOME/systemd/user/amq-remote.service` (default `~/.config`),
  logging to the journal (`journalctl --user -u amq-remote`). A user unit
  runs while you are logged in; for a machine that must serve its links
  before anyone logs in, run `loginctl enable-linger` once.

There is one login service per user. Installing it for another root replaces
the old root's service, and install says so.

The service runs the `amq-remote` found on `PATH` when it is this binary, so a
Homebrew upgrade keeps it working; otherwise install warns which binary the
service runs. A temporary build (`go run`) is refused. The service restarts
`up` only when `up` fails, and `up` keeps its single-instance lock: a manual
`up` for the same root while the service runs exits 6, and while a manual `up`
runs, the service retries every 10 s and takes over when it stops. When the
service's queue is gone, for example on a disk that is not connected, `up`
exits 6 and makes no queue there; the service retries every 10 s and serves the
queue when it is back.

Install preserves the installing command's `PATH`, with the installed binary's
directory first and duplicates removed. Reinstalling refreshes it. Entries
containing a newline or another control character are omitted with a warning.

`amq-remote service status` reports the root the installed unit runs, its
stored service `PATH`, and its state: `current` (the unit install would write
now, apart from the stored `PATH`), `stale` (another `amq-remote` binary:
install again), `other_root`, or `missing`; and whether its process runs now. `amq-remote service uninstall` stops the service and
removes its unit; when the stop fails (no login session to reach), it still
removes the unit and says that the running endpoint stops at logout. Neither
command changes a unit it did not write. `doctor` names `service install` when
the root has a link and no current service for it. It also notes a running
endpoint that reports another version than the installed binary (or none), with
`service install` as the command that restarts it when a login service runs
this root, and a restart of `amq-remote up` otherwise. Doctor promises a future
refresh only while the controller reports a strictly newer applicable candidate;
known refusals and unavailable state carry their reason. `--fix` does not restart
the endpoint.

A link lives in exactly one root, normally the machine root; its state is
never copied or moved. One link name in two roots is refused. The state
files are listed in [the protocol's endpoint state](../../docs/remote-link-protocol.md#endpoint-state).
When the server revokes the device, the endpoint retires the sink and
deletes the device key.

By default, tool approvals stay on the machine. To show eligible dialogs on
the task’s card, attach the binding with `--approvals link --consent passkey`.
The card shows the tool, full decision text, and the available allow-once or
deny-once choices. Each choice needs its own passkey touch. The terminal
or Buzz can answer first, and the task reports where the answer came from.
A session-wide permission change stays on the machine.

A share can show a qualifying dialog opened by local typing in the same
Claude or ACP session during a linked task. Codex also requires the dialog’s
turn to match the task. Only a dialog the adapter can render in full
qualifies. [Signed dialog answers](../../docs/remote-link-protocol.md#signed-dialog-answers)
