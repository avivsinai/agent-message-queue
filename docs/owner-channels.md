# Outside channels for owner requests

`amq owner watch --json` prints the requests that wait on the owner, then one
line for each change. `amq owner list --json` prints the same list once. An
outside channel is a small program of your own that reads one of them and tells
the owner somewhere else: a menu bar, a push service or a chat app. AMQ never
starts a channel and never calls it.

## What a channel does

- **It shows the count.** By default every channel, a local menu bar too,
  shows only the count and where to answer, for example "3 wait on you.
  Answer on the board, the phone or the terminal."
- **It shows subjects only when the owner turns them on in the channel.** The
  lines carry each request's subject, and a subject can name a customer, code
  or a person.
- **It never answers.** An agent takes an owner answer as the owner's
  decision. A message from a push service or a chat bot can come from anyone
  who holds its token. So the owner answers on the board, the phone or the
  owner's terminal, where AMQ checks that the answer comes from the owner.
- **It only reads.** `amq owner list` and `amq owner watch` write nothing.

## A link to the board

When the board has a private HTTPS proxy origin, a channel may add a tokenless
link. For one request, use `/open/<request id>` with the `id` that
`amq owner list` and `amq owner watch` print; after passkey sign-in it opens
that request's card. For several requests,
`/open/` opens the Inbox. For example, with a made-up address:

`AMQ: 1 waits on you. https://board.example.invalid/open/2000-01-01T00-00-00.000Z_pid1_example`

The link contains no page token, subject, option or body. It tells the outside
service the board's host name, so a channel may leave it out. The proxy origin
must serve only the board. In a chat app, choose **Open in browser** instead of
using the app's in-app browser; passkeys often do not work there.

Removing a passkey stops new sign-ins. Pages already open keep working until a
cold start: run `amq-board service restart`, or stop and start `amq-board serve`.

## The lines

The first line is the snapshot: what `amq owner list --json` prints, with
`"event":"snapshot"` added. Each later line is `opened`, `changed`, `closed`,
`followed` or `heartbeat`, with the counts after it. Every line carries the
current `followed` count and `follows` list. A `followed` line means that list
changed; the other lines carry it so a channel does not need a second query.
Example lines, with made-up values:

```json
{"event":"snapshot","schema":"amq/owner-requests/v1","coverage":{"roots":1,"read":1,"complete":true,"max_age_seconds":1209600,"skipped":[],"unresolved_lineage":[],"ambiguous":[]},"open":0,"blocking":0,"older":0,"followed":0,"requests":[],"follows":[]}
{"event":"opened","open":1,"blocking":1,"followed":0,"complete":true,"request":{"root_id":"v1:darwin:100000e:27732859","id":"2026-12-29T22-32-48.063Z_pid53047_de7d2ba7","kind":"question","from":{"project":"","session":"","handle":"builder"},"subject":"Keep the old retry table?","since":"2026-12-29T22:32:48.063358Z","blocking":true,"options":[{"label":"Keep it"},{"label":"Drop it"}],"recommended":"Keep it","older":false},"follows":[]}
{"event":"closed","open":0,"blocking":0,"followed":0,"complete":true,"root_id":"v1:darwin:100000e:27732859","id":"2026-12-29T22-32-48.063Z_pid53047_de7d2ba7","follows":[]}
{"event":"heartbeat","open":0,"blocking":0,"followed":0,"complete":true,"follows":[],"at":"2026-12-29T22:33:50.053289083Z"}
```

- `open` is the number of requests that wait. `blocking` counts those that
  block work. An older request counts in `open`, not in `blocking`. `followed`
  counts proved follow results that are not ended. It is separate from `open`.
  The `follows` list uses the same records as `amq owner follow list --json`,
  but includes only `result` rows; `following`, `ended` and `cannot_tell` are
  excluded.
- The snapshot gives coverage in `coverage.complete`, each later line in
  `complete`. When it is `false`, AMQ could not read a root or a file, or could
  not tell which request a message belongs to. In the watch it is also `false`
  after a list run fails: the watch then keeps its last list. So the count can
  miss a request or still hold one that closed. A channel says so. Incomplete
  request coverage does not suppress a proved follow result; each follow is
  reconciled from its own evidence.
- Most changes show within about 10 seconds (`--interval`). An answer from
  the phone is written only to the requester's inbox, so its request closes at
  the next recheck, within 5 minutes (`--recheck`).
- A heartbeat comes every minute (`--heartbeat`), so a channel can tell a
  quiet stream from a stopped one.
- The watch keeps no state. A restart prints a new snapshot, so a channel that
  must not repeat a notice keeps its own record of what it sent.
- The watch stops when its output closes.

## Follow results are not requests

`amq owner follow` lists durable "tell me when done" records. Their proved
results appear in `owner list` and `owner watch` as described above, but do
not change the number of requests that wait on the owner. Follow a request
with `amq owner follow <request-id>`;
repeating the command while that follow is live returns the existing record.
An agent can remember a promise made outside AMQ with
`amq owner follow --subject "<promise>"` and sees it on every
`amq drain --for-turn` until its own direct `done` or `withdrawn` reply.

A follow is `following`, `result`, `ended`, or `cannot_tell`. Request
replacement resolves before its result; with several parts, the last closing
message is the result. The owner uses `amq owner unfollow <follow-id>` for Got
it, or `amq owner unfollow --stop <follow-id>` to stop without a result. Only
project-less `user` can write the end. Request-follow ends go to `user`; subject-promise ends go to the promising agent. Both are written and proved in the follow writer's queue root. Cleanup keeps the records a live follow
needs and always keeps a checked follow/end pair. Unreadable or conflicting
decisive evidence keeps the state `cannot_tell` rather than guessing.

## Example: a menu-bar count

A menu-bar host such as SwiftBar runs a script on a schedule and shows the
first line it prints. The `1m` in the file name means every minute. This
script reads the JSON of one project with `amq owner list --json`, the same
JSON as the snapshot line:

```sh
#!/bin/sh
# amq-owner.1m.sh: how many requests wait on the owner in one project.
cd "$HOME/work/project" || { echo "AMQ !"; exit 0; }
json=$(amq owner list --json) || { echo "AMQ !"; exit 0; }
printf '%s\n' "$json" | jq -r '
  (if .open == 0 then "AMQ" else "AMQ \(.open)" end)
  + (if .blocking > 0 then " (\(.blocking) blocking)" else "" end)
  + (if .coverage.complete then "" else " · incomplete" end),
  "---",
  "Answer on the board, the phone or the terminal",
  "Refresh | refresh=true"'
```

The host reads `|` as the start of its options and a line break as a new
item. If the owner turns subjects on, replace both in each subject first. If
the host does not find `amq` or `jq`, give their full paths.

## Example: a push notice

This made-up notifier reads the watch and sends one push notice each time the
count goes up. It sends the count and a tokenless Inbox link. The addresses
are not real services. The
watch runs until it is stopped, so when it ends the notifier says so and exits
with 1: a stopped notifier must not look like nothing waits.

```sh
#!/bin/sh
last=0
board=https://board.example.invalid/open/
cd "$HOME/work/project" && amq owner watch --json | while IFS= read -r line; do
  n=$(printf '%s\n' "$line" | jq -r '.open')
  if [ "$n" -gt "$last" ]; then
    curl -fsS -d "AMQ: $n wait on you. $board" \
      https://push.example.invalid/owner || continue
  fi
  last=$n
done
echo "amq owner watch stopped: no more notices" >&2
curl -fsS -d "AMQ notices stopped. Restart the notifier." https://push.example.invalid/owner
exit 1
```

At its start `last` is 0, so a restart sends one notice when requests already
wait. Keep `last` in a file to avoid that. A chat app looks the same, with its
own send call.
