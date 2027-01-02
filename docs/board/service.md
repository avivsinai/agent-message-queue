# Run board services

*Reference.*

## Serve and login service

On macOS, `amq-board open [--session NAME]` reuses a verified live serve for
the resolved store. If none is live, it installs and starts the login service
pair, then waits up to ten seconds after installation for the serve record.
With no live board and no macOS login session, it only writes the service for
the next login, prints that it starts at the next login, skips the ten-second
wait, prints no address, and exits successfully. Otherwise, it opens the page
in Google Chrome. If Chrome fails, it tries the default browser. Browser
launches require the current user to own the macOS console and neither SSH nor
CI markers to be present. `SSH_CONNECTION`, `SSH_TTY`, and `CI` suppress the
browser. A missing or different `/dev/console` owner, or a console stat
failure, also suppresses it. With a login session but no desktop, the command
still reuses or starts the service, prints only the tokenless
`scheme://host:port` board address, opens no browser, and exits successfully.
Each browser attempt has its own five-second timeout. Browser scripts receive
the token URL on standard input. The URL never appears in their process
arguments or command output.

Set `{"open":{"enabled":false}}` in the user file `~/.amq/board.json` to
switch off coordinator board auto-start. The default is `true`. A refused
user file or an `open` value other than an object with only a boolean
`enabled` key disables auto-start and prints a warning. When disabled,
`amq-board open` starts nothing, opens nothing, prints a disabled notice, and
exits successfully. The coordinator still runs the same command. The command
alone checks this setting. This setting does not stop an already running
board. The board keeps running after the coordinator ends. Run `amq-board
service uninstall` to stop the board and its watcher.

`amq-board serve` follows `pane.json` on its existing polls. The page
has one STALE banner; an old loaded page stays old between polls. No
poll reads a source or retries a failed provider.

`sync --watch` holds `<board dir>/watch.lock` for its lifetime and refuses to
start when another watcher already holds it, naming the other pid when
available. It reacts to queue directories and explicit refresh requests. Its
worker acquires sources serially, combines ordinary bursts with five-second
debounce, and spaces event-driven passes at least 60 seconds apart. It also
waits those 60 seconds after the first pass that follows a service gap. A change
in a validated human inbox's `new` or `cur` directory keeps the five-second
debounce but skips that 60-second gap, so owner mail appears in the next one
or two debounce passes. Other directories retain the gap.
New-seat/root discovery bypasses debounce and rebuilds the watch set. A new
publication directory is inspected by its parent watch. The base queue and
published named sessions are watched. Removing a watched directory reconciles
the directory set immediately. Overflow or another lost watch uses a
sixty-second convergence fallback; it is never treated as proof that nothing
changed. After a clean hour, a successful rebuild clears a retained degraded
watch fact and logs the recovery. A slow complete acquisition runs after ten
quiet minutes. On watch passes, the directory check skips only the history
listing. Both the fast path and the ten-minute reconciliation reuse immutable
envelopes after admission. An in-place edit to an admitted mailbox file is
therefore not reread. An inbox rename or newly delivered message changes the
directory and triggers the normal listing. An open page never requests a pass: sources with no local event can appear
up to ten minutes older.
With notifications enabled, minute-timer floor checks
project held state only: they do not read sources or make the evidence newer.
A failed pass prints once and the loop continues.

### Blocking-question popup

On macOS, set `"notifications":{"popup":"blocking"}` in the user file
`~/.amq/board.json` to show one modal popup at a time for new blocking owner
questions. The default is `off`. A question gets one popup while the watch
runs, including when the dialog closes without a pick. The dialog gives up
after 10 minutes; the question stays open on the board and the phone.
Turning the setting off cancels the active dialog and clears pending popups.

| Question | Buttons |
| --- | --- |
| One or two options, no one-way door | `Open board`, then the exact option labels |
| More than two options, no options, or a one-way door | `Open board` only |

`Open board` is always the default button, so Return cannot accidentally
answer a question. It opens the live board for this project and sends no
reply. An option pick uses the same freshness, owner-environment, route and
current-option checks as a board answer. The popup does not bypass one-way
door sign-off or any mailbox guard. Popup failures are logged and do not stop
source refreshes.

Reads never fork a source pass. A command read whose
confirmation is older than a minute writes `refresh-requests/refresh.json` in the existing board store. The watch's
added directory watch reacts to it while the root is reachable. This request
file is evidence-free and does not change the viability contract. A fatal
read-only error on a command still exits nonzero. The page meanwhile probes the written generation and renders
the current view. The panel retains its existing `pane.json` polls and runs
no acquisition, initialization or worker. Cost and model reads give an
installed watch up to two seconds to publish the requested pass; they never
acquire sources themselves. A publication that remains stale names the
missing or stopped service, or the last failed source, and its repair command.
Their JSON `refresh` object carries the same `state`, `reason` and `repair`.

### Private HTTPS proxy

To open the page from another device on a private network, put a local HTTPS
reverse proxy in front of it and name its exact origin:

```sh
amq-board serve --port 8765 --proxy-origin https://my-mac.example.ts.net
tailscale serve --bg 8765                                       # second terminal
amq-board passkey add --address https://my-mac.example.ts.net   # prints a QR code
```

1. Scan the code with the phone, tap **Create passkey**, and confirm with Face ID.
2. Type the 6-digit code of the phone in the terminal.
3. On the phone, open `https://my-mac.example.ts.net/<token>/`, with the token of the
   localhost link from `amq-board serve` or `amq-board service status`.
4. Tap the answer of a one-way question, tap **Confirm … with your passkey**,
   and confirm with Face ID.

The board still listens on localhost only, and AMQ does not run or configure
the proxy. The proxy must keep the original `Host` header. `--proxy-origin`
takes one `https://host[:port]` with a full domain name; every other `Host`
is still refused against DNS rebinding. `--port` refuses a port in use.

Everyone who can reach the proxy and has the token URL has the authority of
the page, which includes ordinary answers and owner messages. Keep the proxy
private: do not publish it with `tailscale funnel`. A one-way answer there
needs a passkey of that address. A cold start changes the token, so a saved
link stops working; a self-refresh keeps it. The passkey stays.

#### Owner link

`https://my-mac.example.ts.net/open/<request id>` opens that request's card
after passkey sign-in when the fresh board view has exactly one matching
card. Duplicate matches open the Inbox. A closed or unknown request, or one
the fresh board view does not show, opens the Inbox with a short notice. `/open/`
opens the Inbox. These links carry no page token and read no board data
before sign-in.

The proxy origin must serve only the board. A passkey for that address now
opens the whole page, including from devices where it syncs. Removing a
passkey stops new sign-ins, but pages already open keep their token until a
cold start. `amq-board passkey remove NAME` prints this reminder. Run
`amq-board service restart`, or stop and start `amq-board serve`, to end that
access; a self-refresh is not a cold start.

### Login service

After initializing the board with `amq-board sync --init`, run the following
from the project directory to react to directory events, send floor notices, or send the daily digest.

```sh
amq-board service install --session review --notify lead,alt --as floor
amq-board service install --session review --as observer  # digest only, to the published coordinator
amq-board service install --session review --serve  # also start the page
amq-board service status --json
amq-board service restart  # restart the installed watch and page units
amq-board service uninstall
```

From the project directory, `amq-board service status` shows the configured
reviewer route for each repository in the board's GitHub scope. JSON lists
these under `review_routes`. The diagnostic checks the watch's store,
working directory, session, notice settings and running state. A missing
service leaves an externally supervised notifier unverified. To enable notices,
substitute registered lead and observer handles in the displayed install
command. The observer must be distinct from the reviewer. Initial contributor
review requires a PR older than one hour. A new head after a prior review
can qualify earlier. A running notifier alone does not establish eligibility
or delivery for a particular PR.

Use `--as` without `--notify` for a digest-only watch. It sends no floor notices.
Omit both notice flags to publish without sending notices. Install starts
`amq-board sync --watch` and configures it to start at login. If macOS has no
GUI login session, the service starts at the next login. Each canonical board store has one service, named by the first eight hex digits
of its path's SHA-256 digest; reinstalling from another directory using the
same store replaces the service and updates its working directory.
Before changing a login unit, install verifies the full published history.
Large histories can take longer than a board view's ten-second read budget.
Interrupting this verification leaves the login unit untouched.
Install resolves the login route without the shell's AMQ pins, prints the
session and project, and checks every notice handle against that session's
roster. Select a named session with `--session NAME`. An invalid name exits 2
and a missing session exits 3. If the session directory exists without
`meta/config.json`, create the missing config and keep its existing
mailboxes with `amq init --root .agent-mail/<session> --agents floor` from
the project root. Do not use `--add`: it requires an existing config.
Install looks up `amq` on the service PATH.
The service PATH is the install command's PATH, with the installed binary's
directory first and duplicate directories removed. Reinstalling refreshes it.

`--serve` installs a second unit running `amq-board serve` with the same
working directory and session. A plain reinstall refreshes an existing
second unit without enabling a missing one; only `--serve=false` removes it.
`amq-board open` always requests `--serve=true`, so it re-adds the page
service after `amq-board service install --serve=false`.
Uninstall removes both units. Each process
start chooses a new token, and a new loopback port unless `--port` fixes it.
`--port` and `--proxy-origin` need `--serve`, and a plain reinstall keeps
them; `--port 0` and `--proxy-origin=` clear them. Run `amq-board service status`
for the current URL. Install JSON carries `store_digest`; direct serve prints
the token URL only on a terminal. Service and piped output name the mode-0600
serve discovery record instead. Self-upgrade keeps the existing URL through
its listener handover.

- On macOS the agents end in `amq-board.HASH.plist` and
  `amq-board.HASH.serve.plist` under `~/Library/LaunchAgents/`.
  `HASH` remains the unsalted store digest, so the service identity does not
  rotate when `board-label-key` is lost. The installed `BASE_ROOT/extensions/board/watch.log` receives startup errors
  and watch output; the page uses `serve.log` beside it. Each has one rotated
  copy and holds at most 1 MiB.
- On Linux the units end in `amq-board-HASH.service` and
  `amq-board-HASH-serve.service` under `$XDG_CONFIG_HOME/systemd/user/`.
  The default configuration directory is `~/.config`. Read the logs with
  `journalctl --user -u amq-board-HASH.service -u amq-board-HASH-serve.service`.

Status reports whether each installed unit is current, stale or missing,
whether it is running, its executable and version, and its notice recipients
and observer. For a running unit it also compares the manager-owned process
image with the installed image, including a macOS version-store copy. The
running release and self-refresh capability come from each unit's own process
image, not from the published view. When self-refresh is ready to take a
strictly newer installed release, a mismatch says `refresh pending: running
binary differs from disk` and needs no action. Otherwise it says `restart
needed: running binary differs from disk` and names `amq-board service
restart`. An unreadable PID or image says `running binary unknown` and always
names `amq-board service restart`. Neither case is reported as current. A
stale unit definition keeps `amq-board service install` as its remedy. On
macOS, reinstalling also associates the unit with the signed `AMQ.app` used
for the Login Items label; upgrades do not rewrite installed units. Text
status prints the token URL only after resolving the
project store, matching its digest to the record and manager-owned PID, and
verifying process-start identity. The stored address is exactly
`http://127.0.0.1:<port>` (or `http://localhost:<port>` from a transitional
serve), with a numeric port from 1 to 65535 and no user info,
path, query or fragment. Status presents localhost only after a fresh 32-byte
nonce to `/loopback-proof` returns the expected HMAC-SHA256 for the listener's
local address, or when the computer has no IPv6. The token keys the proof but is
never sent. An IPv4-only,
foreign, relayed, or otherwise unproven listener uses the IPv4 link, including
for a transitional localhost record.
An unresolved store withholds the URL. Otherwise,
status names the expanded discovery path. JSON never prints that token and
carries `store_digest`. Status and uninstall work after the board store is
removed.
After pointing a project at another store, run `amq-board service install` again.
Uninstall before moving a project. On macOS uninstall also removes the watch
log, rotated copy and lock. A refused stop leaves the unit in place for a retry.
Serve log files are removed the same way.

When status names `amq-board service restart`, run it from the project
directory. A refresh-pending status needs no action; the running process takes
the release at its next quiet pass. Restart reloads each owned installed unit
without rewriting its definition and requires a new manager-owned PID with a
verified image.
For the page it also waits for a discovery record that matches that PID, then
prints status with the new URL. Reinstalling with the desired
notice flags and `--serve` choice also restarts the services. A failed start
or verification prints status and exits 6. On macOS the previous page process
has 5 seconds to stop, so a long owner answer in flight can be cut. The first
text look names an older publisher and tells you to restart the watch or
reinstall the service.
