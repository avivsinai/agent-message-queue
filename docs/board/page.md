# Use the live board page

*Reference.*

## The page

The live server takes the board watch lock and collects updates when no other
collector holds it. Only one collector runs. A `sync --watch` requests priority,
and a serving collector yields the lock to it. A server that cannot collect says
so on Health and in the live footer.

The live server binds 127.0.0.1 and [::1] on the same port, which is a free port
unless `--port` fixes it. It publishes the page as `http://localhost:<port>`
and redirects the page from `127.0.0.1` to that address. It
uses a random token on every route except the
tokenless `/loopback-proof` nonce challenge and a static help page at the bare
`/`. Host checks refuse DNS rebinding: they accept only the same-port localhost
and 127.0.0.1 aliases and the exact `--proxy-origin` host (see
[Private HTTPS proxy](service.md#private-https-proxy)). Existing
`http://127.0.0.1:<port>` pages keep ordinary actions with their matching Host
and Origin; signoff routes require localhost or the exact proxy address.
One-time `/passkey/` links, and the `/open/` sign-in pages with their two
`/open-link/` POST routes, are the other tokenless routes. A `/passkey/` link
works only while `amq-board passkey add --address` waits. The page opens on
Inbox. Its HTML routes are Inbox, Work, Teams, Rules, Health,
and Usage. Rules contains
standing rules and owner instructions. Usage contains
cost and model outcomes. Every figure comes from the published model. The page shows publication freshness and
each source not fully read. An unanswered copy action falls back to a
selectable command field. The live page polls `pane.json` every
15 seconds and applies a newer publication or confirmed read-clock
projection in place when the page is idle. It keeps the current view,
drafts, delivery state, focus and scroll position. Replacement waits for
held answers, running actions, focused controls, open dialogs,
dirty inputs, selections and recent pointer, wheel or keyboard activity.
A deferred publication waits and applies after the interaction ends. A hidden tab keeps only the newest publication and
applies it when visible. Visible changes use at most one polite
announcement per minute. Try again performs the same normal bounded read as
automatic polling and adds no source read. A failed poll keeps the existing
snapshot with a visible source error.

Every view is one `ViewSpec`: a model projection, a text writer, and JSON
fields. HTML views also name a `web/views/<id>.html` template. CLI-only views
keep their text and JSON faces without an HTML section. Projections read the
same published model and acquire no source. The server renders every HTML
partial into the page, so an update replaces every section together.

In the served Inbox, choosing an option or opening "Answer in your
own words" sends up to 64 KiB as `user` through a per-start token. When
text exceeds that limit, the refusal reports the answer's byte size and
the limit; the textarea keeps the unsubmitted text. The server checks
the obligation and runs `amq reply` in the owner mailbox. Concurrent
board submissions serialize across tabs and servers on the same project;
an ordinary CLI answer between the final check and send can produce a
duplicate. Two concurrent legacy publications that interrupt one sync
commit leave the failing command printing
`another writer published during this commit; run the command again`;
no publication is lost.

The served history windows are `5h`, `7d`, `30d` and `all`; an omitted or
invalid `history_window` selects `7d`. The header uses ordinary document
links and marks the selected window with `aria-current`; it needs neither
JavaScript nor a form. Each completed HTML, model and pane
render retains its own window variant, bounded to those four windows for the
current publication. A request receives a copy of its selected render, so
another reader cannot replace it. Refreshes use one completion signal per
refresh; successive readers cannot reuse a wait group that is still waking.

The machine card follows the reference order: total, Teams and sessions,
then By model. Its figures and their sources are:

| Field | Source and meaning |
| --- | --- |
| List-price dollars and tokens | The selected window of the locally merged transcript history. Dollars are a list-price equivalent, not billed spend; priced zero stays zero, unknown price stays unknown, and unpriced tokens remain visible. |
| Prices as of | The existing `UsageView.PricesAsOf`, not the history collection clock. The cost basis does not change by billing provider. |
| Team, seat, role and program | The shared `TeamSeat` metadata for an exact session/handle. Role underscores become spaces; program is its harness. No role is inferred from a transcript. Team and seat rows sort by descending known cost, then name. |
| This project, not a team seat | Buckets outside declared teams whose CWD is the loaded project directory or its descendant. These are lexical comparisons against the loaded model; rendering resolves or reads no paths. |
| Other on this machine | The other buckets, including other unmapped sessions. A count and up to ten cost-sorted safe project IDs are shown; the total still includes every selected other bucket. |
| Subagent cost | The labelled share of matching subagent rows inside the inclusive seat and team costs. It is never added a second time. |
| Models and no-price labels | Token totals by model/harness. `No price` means tokens exist without a current price. It never means `$0.00`. |

Team and group totals are nullable when no bucket was recorded; metadata-only
seats don't acquire zero usage. Publication age and normalized failures use
the history journal as described for collection. Component counters, scan
limits and capacity diagnostics stay under the closed History status details.
Raw transcript paths and native history IDs don't enter HTML, text or JSON;
project labels and the other-session IDs are safe labels and deterministic
opaque IDs.

A base-roster seat's Floor plate also has a Message form. Message sends
`todo`; Request sends `question`, with text limited to 64 KiB. The server
revalidates the recipient in the current roster and always dispatches
`amq send` as `user`. A Floor message keeps the authenticated base root; a
Team message resolves its selected child session by name through the
authenticated pinned-root selection, validates that session in the published
roster, and validates the recipient in the child roster. The command supplies
the canonical direct thread and reads literal text on stdin. It requires an
owner-unpinned serve process, under the same guard as browser answers.
The close-team handoff uses the same authenticated route to a declared lead
in the pinned named session. Other named-session plates keep their copy-only
send commands; no session field can select a cross-project or fanout send.

Every Close/Resume preview and command resolves and validates the selected
session's authenticated context. The board's base identity cannot substitute
for that session.

A close preview with `binding: absent` does not alone make a session a
closed managed launch. The Team page withholds launch controls when such a
session has a live seat, or has neither reboot eligibility nor a saved
launch conversation. When the launch has a durable `closed_at`, presence
activity at or before it does not count as live; later activity does. A live
notifier still blocks Resume. Closes without that timestamp retain the usual
presence-age rule. The action route requires the same published managed
launch classification before permitting Close team or Resume team.

For a managed launch, the Team page offers Close team only for a vacant or exited
team, then runs `amq launch close --session NAME --if-generation GENERATION
--json` after confirmation. This preserves mail and conversation records. It
does not pass `--stop` or signal a live seat. If the team is live or cannot be
verified, the page waits for the team to exit. Exactly one published `lead`
identity enables "Ask the team lead to close the team"; its handoff asks the lead to let
every coder exit, confirm their exits, exit itself, and report back. If the
team has a managed Codex chat, the page asks for confirmation and warns
about unsent text before it sends the request. The [command's stop
rules](../launch-recovery.md#close-a-vacant-layout) apply if the team is
closed with `--stop`. Zero or
multiple published leads disable the handoff; the board does not guess.
Confirmed Close and Resume, or a publication outside the waiting state, clear
the stored close-request wait before the next team generation.

Resume uses `amq launch --session NAME --resume-only --json` for a closed session only after
every configured non-human seat has a ready saved launch conversation, and
requires every returned conversation disposition to be `resumed`, or `fresh`
or `disabled` for a seat declared with that resume policy. An eligible
previous-boot launch instead uses `amq launch resume --session NAME
--if-generation GENERATION --json`. Both paths execute only for the selected
session; the board never asks for a fresh start of a seat that resumes. Stale or unavailable
previews disable the action. A failed reboot-resume preview is a refusal even
when its decoded row says `eligible`; a typed ineligible row supplies its
reason. Before dispatch, a fresh preview checks the
saved state and exact generation. An execution whose result cannot be
confirmed is indeterminate, logged by action id and session, and never
retried automatically; the page tells the owner to inspect the selected
session's state.

Each owner-action attempt (`send.handle`, and the `instruction.*` actions on Rules) carries an
`A-<8 hex UTC creation minute>-<12 hex random
digits>` action id and runs through one typed allowlisted runner as `--me user`
with no shell. Before execution, the
board atomically reserves `<board>/owner-actions/<id>.json` (mode `0600`)
under the owner action lock with a request fingerprint. An identical retry
replays the saved terminal result without running again; a different
request with the same id is refused. A reservation whose outcome is
uncertain stays pending/indeterminate and refuses another execution, including
after a crash between reservation and dispatch. Unknown outcome never becomes
an automatic retry. The file holds no message or brief text. Completed attempt
records expire with the history prune; pending and unreadable records
remain so retention cannot hide an uncertain execution. An action id carries
its creation minute. Once retention could have removed its record, a missing
record is refused with a thread-check command instead of allowing a second
execution; a still-present saved result can always replay. An id from a future
minute is refused before dispatch.

Text and HTML withhold request bodies; `--json` and the served
`model.json` carry the full published model, including request bodies.
Inspect the original thread when you need the text of a reply
referenced by key.

`~/.amq/board/serve.json` (mode 0600) lets local clients find the
view; shutdown removes its own record. A tokenless GET of the server's bare
`/` returns a short static page that names this file and `amq-board serve`;
it never returns the token or board data. Other tokenless board-data routes
stay unavailable. The optional Claude Code panel
reads `amq/board-pane/v1` from `pane.json` or `--pane-json`; both
transports cap at 4 MiB. The panel starts no acquisition, no
initialization and no worker. Run `amq-board sync --watch` separately
for updates.

The running watch and the running page each move to a strictly newer
installed release on their own at a quiet moment: the watch between
passes when no acquisition or notification is in flight; the page when
no HTTP handler is admitted. A refresh is the normal stop, then the
new image with the listener descriptor carried through
`AMQ_BOARD_SERVE_LISTENER_FD` only — the sealed `serve.<pid>.json`
record lets the next image adopt the same address, the URL secret and
the action token, so an open browser page keeps its URL without
reload. Either switch off (`--no-self-upgrade`, `AMQ_NO_SELF_UPGRADE`
or `~/.amq/self-upgrade.json`) keeps the running release and
`amq-board service status` names `amq-board service restart` as the
explicit restart command.
