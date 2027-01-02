# Answer owner requests

*Reference.*

## Inbox

After `dialog_wait`, supported Claude and Codex single-question dialogs show
their ordinary options and free-text answer control. Claude and Codex
permission requests offer Deny only when that option has one-shot scope. One
shared producer-shape classifier controls both the card and the writer. MCP
forms, multi-question forms, cancellation, persistent denial, Pi gate prompts,
and every unknown shape stay terminal-only. Text cut by its producer, whether
a question or a command, is terminal-only. A board answer uses the existing
write-token, Host and Origin checks, then revalidates the open phase, exact
action digest, which covers the request and binding, and exact option number
before one exclusive answer create.
Permission Deny takes two clicks. Permission Allow and every one-way answer
are refused without a file until signed owner approval is available. A
terminal-channel gated permission can use `Allow once` with the passkey
challenge. Its proof binds the exact request, tool call, dialog,
request body and selected option before `RecordBoardApproval` writes owner
evidence. The write-token page shows the tool name and full unredacted
request text before the passkey prompt. Signed Allow requires complete,
untruncated printable ASCII plus newlines. Redacted or otherwise ineligible
text keeps Allow terminal-only. External approval
keeps its owner-key signed Buzz reply, and
permission-learning writes keep their separate passkey digest domain. "Answer
in terminal" writes nothing. If answer publication fails after state
recording, the state rolls back but any written dialog answer files remain;
only the terminal can answer that dialog. A corrupt request, answer or
resolution is terminal-only and does not hide other dialogs. Board models omit tool input,
private roots and raw request digests. Mirrored posts show a fixed Board
outcome without answer text.

Dialog cards use the same verified queue-root membership as tool approvals. A
Claude seat that `amq launch` started gets an answerable card for an ordinary
prompt while the waiting hook runs under the seat's recorded live Claude
process, also after `/clear`. That card replaces the seat's own prompt item
when both show the same prompt: the same prompt ID or, when neither has one,
the same tool opened within 5 seconds with one such card only. After you decide
a prompt on the board, the seat's item for that prompt also goes, unless a
request that ended with no decision can be the same prompt. Without the
process proof the seat's prompt item stays, or a terminal-only card shows when
there is none. A gated request of a launched seat gets no dialog card while its
tool approval is pending or after it is decided; when the approval expires, a
prompt that still waits shows as terminal-only. A prompt whose hook process is
dead gets no card, for native sessions too. An unreadable dialog directory adds
an incomplete-reading notice instead of claiming the Inbox is empty. A binding
that cannot be read is skipped; healthy siblings remain visible. Dialog changes
advance the opaque overlay revision that refreshes an already-open tab.

Pending one-way tool approvals use the same owner-action controls as other
Inbox items, but never turn agent text into authority. The board derives
queue roster or exact native-binding membership, the tool-call ID and
digest from server-side validated state. Raw input, private root bindings
and tool-call IDs stay out of board JSON and HTML. Requests shows pending,
approved, denied, expired and spent records as read-only history. Unreadable
state is unavailable, not an empty list; excluded records contribute only a
count, without foreign identities.

A `team.launch` request comes from `amq launch --session NAME --ask-owner`.
The requester starts no seat and saves no launch trust. The card shows the
complete terminal trust text and requires a passkey for Approve or Decline;
there is no Acknowledge or Check again option. Its signature binds the request
ID, project root, session, live-seat policy, exact plan digest, complete
question, and AMQ executable path. Approve runs the ordinary launch with
`--trust-digest DIGEST --json` and optional `--on-live keep`. The result is
`Started` or the saved refusal and next step. Declaration drift, a different
board AMQ path, expiry, Decline, and replay of an answered request start
nothing. The board journals the pre-exec reservation and committed outcome;
an uncertain execution is not run again by a second answer.

`--view requests --json` includes the same non-nil `tool_approvals` object as
full model JSON. Every approval entry omits its private harness-session
identifier after exact membership verification. A native binding must also
match the base root or a published session root. Pending queue requests
require a `ready` conversation; revoked conversations retain history only.
Status includes pending approvals in Needs you. An approval read failure makes
that count unknown instead of claiming zero. An owner-approved reservation
that expires without a successful run is history, not waiting work, and is
labeled `Approved, expired before a successful run`.

The Inbox is what waits on the owner, by one rule:

1. an open obligation owed by `user` (a question, review request or todo
   that no closer closed, opened within `obligation_max_age`, default 14 d);
2. a card under Needs you: an open bead of type `decision`, an in-progress
   bead with a human assignee, work whose blocker needs a human, or a pull
   request that asks for the owner's review. Failed checks and requested
   changes are the builder's work, also when the owner's account pushed. A
   task whose linked pull request asks for the owner's review is under Needs
   you, and its Inbox row names the pull request;
3. a seat whose terminal holds a prompt marker past `dialog_wait`.

`amq owner list [--json]` lists the first kind from a terminal, without the
board: the same decision facts and order, and every root or file it could not
read. Its window is not `obligation_max_age`: it is `--max-age`, 14 d by
default, and a request older than it is marked `older`. A dismissal on the
board does not hide a request there. `amq owner watch --json` prints the same
list, then one line for each request that opens, changes or closes. It
watches the owner's new and sent mail, so an answer from the phone, which is
written only to the requester's inbox, shows at its next recheck (5 min).
[Outside channels](../../docs/owner-channels.md) shows a menu-bar count that
reads `amq owner list --json`, and a push notice that reads this watch.
`amq owner answer <id> <option>` answers a listed question by option number or
label, as on the phone, through `amq reply --me user`.

The text header, the Flow strip, the pane's `waiting_total` and the
Requests headline all count these items. Items are listed blocking first,
then oldest first. The live browser tab shows the same count and updates it
with each snapshot refresh. On a live owner page, `Enable blocking notices`
records consent for this board and asks for browser permission only if needed.
Pre-granted browser permission does not replace that click. Each blocking item
then shows the generic title `AMQ: blocking item needs you` once per tab; the
item tag replaces a duplicate still shown from another tab. No card title,
body, handle or raw mail is shown. A click opens the item's card or the Inbox
view. Read-only pages have no control and emit no notices. Denied or
unsupported notifications stay off. To use an app window, choose Chrome's
`Create shortcut` and enable `Open as window`.

A question whose header carries a valid `context.decision` shows the
options with pros and cons, the recommended option, the
`context.decision.why` reasons, whether it blocks, what happens if the
answer comes late, and one copy command per option (the option label is
the body). A free-text answer command follows. A question whose
`context.decision` is malformed shows as a plain question. A question
whose top-level `context.task_ref` names a task joins that task's card;
a one-way-door task folds its own row into the question that names it.

A question whose header carries a valid `context.triage` also shows its
look-for line, its effort in words (about 1 min, about 5 min, or 15 min or
more) and up to 3 links. Each link opens in a new tab with its host beside
the label. Link hosts must be ASCII; write an international name in its xn--
form. Inbox JSON carries the same `look_for`, `effort` and `links`. An
invalid triage block is hidden; the question, its options and its answer
commands stay.

The detailed terminal Inbox view shows the same facts as plain text. Links
read `label (host): URL`. Terminal control and bidi characters become `?`;
hosts and URLs are never truncated. The overview stays unchanged.

A request with no answer command says why (for example, the requester's
project is missing from the configured peers). A past reply-by time is
marked overdue. A bead shows its `bd show` command.

The Inbox has no letter or number key. Tab moves between the rows and the
controls, the arrow keys move inside the options of one item, and Space and
Enter press. With live answer controls, two keys do more:

| Key | Action |
| --- | --- |
| `Enter` on the row of the open item | Go to the send button of the item, when the item has an answer to send. |
| `Esc` | Cancel a held answer before it sends. |

No key sends an answer: only the send button sends, by a click or by a key
press on the button itself. Neither key acts inside a text field or together
with Ctrl, Alt, or Meta.

Ordinary answers wait for `answer_hold` (default 15 s) before the page posts
them. `Esc` or Undo cancels the hold without posting an answer. A signed
one-way answer has no hold: the board sends it after the passkey prompt.
While the prompt is open the card says that it waits and that nothing is sent;
`Cancel` closes the prompt and returns to the chosen answer with nothing sent.
A page that is out of date sends no answer. Its card keeps the choice and the
typed words open, says that the page is out of date, and offers `Update the
page`, which runs the live update and keeps both.
The ordinary hold names the answer, including a denial. Until it expires,
nothing is sent, and Undo needs no retract message. Snapshot replacement waits so the
hold stays visible; owner-instruction overlays still clear on the next poll. A live update keeps the option that the owner chose and
each typed text. When that option is gone, the card has no option chosen:
the page never chooses another one for the owner.
Hiding the page flushes a hold with a typed `allow` effect once with
`keepalive`; one-way-door, denial, missing-effect, and unknown-effect holds
cancel instead. New holds use the latest
`answer_hold` after a live update.
Set `answer_hold` to `0s` to send at once. Values above `10m` are refused.
The Undo and Send now buttons ignore a press in the first half second of a
hold, because the hold takes the place of the button that started it and the
second press of a double press lands there. `Esc` cancels at once.

An answer that the board refuses because the question or its options are not
the ones on the page carries `outcome: changed`. The page then says "The
question changed. Reload the page." and offers no second send of the same
answer. An answer to a question that is already closed carries `outcome:
closed`.

Permission-learning cards keep the generic answer action refused. `Keep
blocked` takes two clicks on the same live card, records board proof, and
closes the question. `Remember and write user rule` uses passkey signoff with
a separate action-specific digest and has no hold. The digest binds the
question, exact rule, settings path, link route, and file identity. An apply
failure leaves the question open; fix settings and confirm again to retry.
The reply for a recorded choice whose rule is not written carries `outcome:
choice_saved`, and `retry: true` when a new passkey step can finish it; the
page shows it as "Saved, not finished", not as an answer that was not sent.
If a settings replacement blocks that retry, `Keep blocked` replaces the
unapplied write and closes the question. An applied write cannot be replaced.
If write intent exists or the rule may already be present, Block is not
recorded: its reply carries `outcome: choice_saved` with no `retry`, because
an answer to allow is recorded and not finished, and it names the answer to
confirm with the passkey. An answer that meets any other recorded decision
carries `outcome: closed`. When the board cannot read the recorded decision,
the reply is `indeterminate`. Board passkey retry completes the same question and
rule from any device, including a phone-recorded pending write. A mid-apply
crash followed by an editor-style replace still needs a manual settings fix.
Retry finishes only apply and close. The terminal keeps Block only.

`Your last answers`, on the Answered tab, covers the last 12 hours: each row
repeats the question, the chosen words and time, and the drained-receipt
evidence ("Read by `<handle>` `<age>`" or "Delivered to `<handle>`, not read
yet"). A row with a thread opens in place and shows the last messages of the
thread as text. With nothing waiting, Waiting shows the lists of Answered in
place. A question
settled by `amq thread settle --superseded-by <owner-message-id>` instead
shows `settled in chat` and links the cited newer owner message; it is not
an answer and has no delivery receipt. A row counted here never counts in
Needs you, the Inbox headline, or mail.

`Decided without you` lists two-way-door decisions an agent made on its
own inside `decided_window` (default 24 h). The owner can overrule with
one reply; the overrule reaches the decider as an open todo. A row that can
still be overruled says until when. An
undisputed two-way-door decision leaves the lane quietly once the
window passes.

### Away periods

The owner-only **Away until** control records a pause in the published
snapshot. Every period has a required `Until` and requires both
`start <= now < until <= now + 14 days` and `until - start <= 14 days`.
Both limits apply to backdated starts. It refuses overlapping or second
active periods and retains at most 64 ordered periods. Each period receives a
server-assigned identifier. Before a new period reaches the cap, safe
retention removes ended periods that no open clock needs. If all 64 periods
are still needed, the start is refused until older owner questions are
answered or their overrule windows close.
There is no agent or CLI route. Start and return use the same fresh-login and
owner-proof checks as answers; every marked agent session gets the fixed 403
before a lock or write. A failed write leaves the old period unchanged.

For each away overlap, the time left at its start resumes at its `Until`.
Overlapping and back-to-back periods extend the moving deadline without
double-counting. A backdated start before the original deadline can take an
already-overdue owner question out of overdue; a period that starts after the
original deadline cannot revive it. Agent work, notifications, and delivery
do not pause. A Requests row for a question that also goes to an agent moves
only while the owner is its only open recipient, so a live agent deadline
never moves. Rulings keep their default time because the agent still acts at
the message deadline. Message `reply_by` values and Buzz text stay unchanged,
so the phone keeps the original deadline and every owner question keeps its
phone mention.

**I am back** ends only the active period whose server identifier the
control rendered. A stale or identity-less return cannot end a replacement,
even when the replacement reuses the same dates.
`Decided while you were away` then lists lead and standing-order agent
decisions created inside a
period. A row leaves when its paused overrule window expires; an owner reply
stays marked as answered. Restart and offline reads use the same snapshot.
Retention drops an ended period only when it overlaps neither an open
non-ruling owner question's creation-to-paused-deadline interval nor a
decision still inside its paused window. Dismissed open questions still count.
Questions without `reply_by` retain periods only when
`owner_question_reminder` gives them a reminder time. An incremental Watch
commit holds only changed messages, so it drops no period; the next full
board write applies the rule.

`older_obligations` folds unresolved obligations from before
`obligation_max_age` without adding them to the current items or headline.
It names the configured window, owner questions with their existing answer
controls, and counts for agent seats grouped by full participant identity.
Seat counts distinguish live wakes, off or dormant seats, and unknown
station evidence. Older owner answers use the same selection and settlement
revalidation as current questions. Older obligations never become current
work, blocking, overdue, or floor alerts merely because they appear here.

After the items, the owner's unread mail is one line per session with
count, oldest age and the `amq drain` command. Mail is not an item.

A `seat_waits_on_dialog` notice leaves the page's message list and its counts
when its prompt is over: a read after the prompt opened found the seat's
dialog state `none`, or `not_assessed` after an open or unconfirmed Grok
prompt, and the seat was active after the notice and after the board saw the
prompt disappear. `none` counts on any read. Grok's `not_assessed` counts
only on a complete read: not failed, and status OK. A status OK read with
coverage gaps still counts. Without that proof the notice stays. If the
board loses the proof, for example because a read missed the seat or a
read of a Grok seat was incomplete, the notice returns until a new proof. The
message stays in the mailbox, and the unread count per session still includes
it. The page has no list of these hidden notices.

## Decisions

Run `amq-board --view decisions` for the read-only history.

Decisions lists retained `kind: decision` records, including two-way
and one-way records that are not eligible for the Inbox window. It excludes
standing orders and their withdrawals, which belong to Orders, and replies
that inherit `kind: decision` without decision context. Current
one-way choices wait in the Inbox as questions. An `Overrule: choose` todo
from the owner marks its direct-parent record `overruled`; another owner
reply marks it `answered_by_owner`; an owner-authored record is
`decided_by_owner`, and other records are `decided_without_owner`.
The view is read-only and links to the existing Inbox answer and overrule
cards. Web and text bound chosen text to 280 characters; JSON retains the
full chosen text and bounded 50 newest records alongside the integer total.


## Requests

Every recorded `question`, `review_request` and `todo` in AMQ history
is a request, outside task and work counts. The board keeps facts and
observations apart.

A direct reply is a message whose last ref is the request, sent by a
recipient. Later thread activity is secondary context. Neither means
answered or finished.

When a scoped recipient sends a nonclosing `status` directly referencing the
request, Requests shows that recipient's latest partial handback
(`latest_progress` in JSON: source seat, time, and the safe summary or a
non-consuming local read command when available) beside the bound task's
recorded tracker state and the obligation state (`open`, `closed`,
`out of window`, or `unknown`). A partial status leaves an open request open,
and an older update, another seat's same-thread chatter, a closing status, or
an unbound bead never overwrites it. Expired requests outside
`obligation_max_age` never claim closure, a closed bead beside an open request
shows both facts, and incomplete history or tracker reads preserve unknown
source state.

A recipient's scope comes from the AMQ record (`reply_to`,
`reply_project`, and `amq thread list` per copy root). The board never
guesses a session from a bare handle.

Requests from the last 14 days are Recent; the rest are Older, or
Undated when the time is missing, unreadable or in the future. The
Requests headline counts the Inbox items, so it always equals Needs
you. The section also reports requests to agents with no direct reply
("N recent requests to agents have no direct reply observed") as request
coverage, not owner-waiting work. Open agent todos and review requests are
counted separately in Flow and named on the Floor.

An unclosed request older than `obligation_max_age` expires, as in
`amq thread open`, and leaves both Needs you and the overdue check. It stays
visible in Older with obligation state `expired` and the words "open before
the obligation window"; eligible owner withdrawal uses the existing settle
path. The folded Inbox retains the same unresolved records for action.

## Standing orders

Open **Rules** on the live board to add, withdraw or change
an active order. An order can address all project seats, one role, or one
session. Text, JSON and HTML show the audience; legacy orders remain
project-wide. Scope controls delivery, not authorization. Read the same orders
with `amq-board --view orders` or `amq-board --view orders --json`.

An order is a local decision message from the reserved owner handle `user`
with the label `standing-order`. To withdraw one, the owner sends a decision
labeled `standing-order-withdrawn` whose `refs` includes the order's message
ID. Change writes that withdrawal and a linked replacement whose `refs`
includes the withdrawn order's ID, preserving the original audience. The live
board keeps the canonical records in the owner's base mailbox and sends a
passive status notice to every matching seat in the `standing-orders` thread.
If a notice fails, the saved record keeps its ID and the action names the
recipients without delivery. Optional `order_audience_role` or
`order_audience_session` context records the audience.

The coop SessionStart preamble lists each active order for the seat's session
and managed-launch role. This read uses the canonical base records, so a seat
created after an order also receives it at startup. Notices and the SessionStart
list are advisory context; agents decide how to act on the orders.
