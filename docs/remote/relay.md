# Relay and owner surfaces

Reference for `amq-remote`. Return to the [companion start page](../../cmd/amq-remote/README.md).

## Relay

A manifest with `"schema_version": 2` may carry one `relay` object. Without
it, `serve` makes no relay connection. A binary without relay support
refuses a `schema_version` 2 file instead of ignoring the object.

```json
{
  "schema_version": 2,
  "layer": "remote",
  "adapters": [{"kind": "codex", "target": "codex-work", "config": {"socket": "...", "thread": "..."}}],
  "relay": {
    "url": "wss://relay.example",
    "shares": [{"target": "codex-work", "session": "work", "owner_pubkey": "<64 lowercase hex>"}]
  }
}
```

Each share binds one declared target to the body key enrolled under
`amq-remote share --session <session>`. `share --target --relay` writes this
block (see [Strict share in one owner step](#strict-share-in-one-owner-step));
do not edit it by hand. The target must already be an adapter in the
manifest. `url` must be `wss://`; `ws://` is accepted only for a loopback
host. A target or session can be shared once.
`commands` needs `dm_channel_id` and `native_session_id`; `activity` needs
`native_session_id`. The optional `relay_self` pins the relay's NIP-11
`self` key (64 lowercase hex); without it, `serve` reads the key from the
relay's NIP-11 document and refuses a redirect.

`serve` keeps one authenticated connection per share, signed in with the
share's body key and the owner's grant until the grant's signed expiry. It
picks up a renewal without a restart. The first body
`serve` loads stays pinned: a different body enrolled under the same owner
is refused until `serve` restarts or the share is removed and added again.
A lost connection reconnects with backoff. Local IPC and AMQ delivery keep
working while the relay is down. The authentication, reconnect, and DM
surface rules are in [Relay connection rules](#relay-connection-rules).

A running `serve` follows the relay block. When the manifest bytes change,
it applies the shares as a restart would:
- A share added starts, with the same enrollment checks, pins and surfaces
  as at startup. A share whose target or enrolled body a running share
  still holds is refused whole until that share is removed or `serve`
  restarts.
- A share removed stops. The other shares are not touched.
- A share whose entry changed in any field keeps its running values. `serve`
  logs once that you must restart `serve`, or remove and re-add the share,
  to adopt the change.
- A changed `url` or `relay_self` needs a restart while a share runs.
- A manifest that does not load keeps every running share and is reported
  once.
- A share surface that was refused at setup is set up again on the next
  manifest change.

`serve` never mints, renews or enrolls a key. Use `amq-remote share` for
that.

Treat a body key and its tags as one credential: to revoke it, remove the
owner's relay membership or ban the body key on the relay. A socket that is
already open stays open until it reconnects.

### Relay connection rules

`amq-remote serve` connects to a Buzz relay for each share in the manifest's
`relay` block.

#### Authentication

`serve` keeps one connection per share. It answers the relay's NIP-42
challenge with a kind 22242 event signed by the body key, carrying exactly
one enrolled NIP-OA tag: the owner's kind 1059 grant. The connection counts
as authenticated only after the relay's positive OK for that event. On each
connect, and every minute while connected, `serve` re-reads the enrolled
generation, so a renewal is picked up. The connection closes at the grant's
signed expiry. An enrolled owner that differs from `owner_pubkey` stops
authentication. A lost connection reconnects with backoff of 1 to 30
seconds.

At NIP-42 AUTH, a Buzz relay verifies the owner signature on the NIP-OA tag
and refuses self-attestation. A relay may also refuse a grant whose
`created_at` bounds have passed; a relay that does not check them accepts a
signed grant until the owner or the body key is removed from the relay. No
relay checks `kind=` conditions at connection admission, so `amq-remote`
enforces the per-kind limit itself.

#### Owner DM surface

The DM surface opens only when the relay's own key signs the channel's
NIP-29 membership (kind 39002) as exactly the owner and the body, and its
metadata (kind 39000) as private and of type `dm`. `serve` reads the
membership and the native session again every minute and closes the surface
on the first read that no longer verifies. These are stored relay snapshots,
not a read of current membership, so a change can show late; no bound on the
delay is claimed.

The body signs a kind 9 or 40003 event only when the enrolled generation has
the owner's grant for that kind. It attaches that grant as the event's
NIP-OA tag. The relay does not enforce these grants; `serve` does, and it
checks them again before it sends owed output. Each owner event is claimed
once and its outcome recorded, so a redelivered DM never runs again, even
after a busy rejection. Output owed from an earlier channel or body is kept,
never redirected.

#### Owed output

A relay refusal of a DM output describes one attempt, so the output stays
owed and is retried with a backoff of 30 seconds, doubling to 10 minutes.
Order is kept per request: while a request's earlier output is owed, its
later outputs wait; other requests' outputs still go out. `doctor` reports
each refused output under `publication_refused`.

#### Activity frames

Codex deltas for one item are merged into one kind 24200 frame per 100 ms,
so a fast stream stays well under the 100 frames per second cap.

### Strict share in one owner step

The strict relay path uses per-kind, expiring owner grants and works while
Buzz Desktop is off. The owner signs every grant in one run of
`amq-owner-sign`, a separate binary that keeps the owner key in its own
process. `amq` and `amq-remote` never read the owner key.

```bash
amq-remote share --session work --enable buzz-dm > share.txt
amq-owner-sign --share share.txt --out bundle.json --relay wss://relay.example
amq-remote share --session work --bundle bundle.json --target codex-work \
  --relay wss://relay.example --dm-channel <channel> --native-session <id>
amq-remote up
```

`--target` and `--relay` are set together: one without the other is an error.

1. `share` mints the body key and prints one preimage per kind for a new
   window. Add `--enable buzz-profile` for [presence](#presence-in-buzz-desktop).
2. `amq-owner-sign` checks each printed preimage against the body and
   conditions. The signer shows what it signs: the session, the body pubkey,
   and each kind with its expiry date. Check the body pubkey against the
   share output before you confirm by typing its first 8 characters. Only
   then does it read the owner key (`nsec1...` or 64 hex) from the terminal
   without echo. It signs every grant, writes one bundle, mode 0600, that
   holds only the public signed tags, and then publishes the owner's kind
   30177 policy for the body on the relay. If the publish fails, the bundle
   is already written; run it again with the same flags.
3. `share --bundle` checks every tag the same way `--tag-file` does and
   enrolls the whole bundle, or nothing. With `--target` and `--relay` it
   writes the relay block in the same locked step. It copies the owner
   public key from the tags. `--dm-channel` and `--native-session` turn on
   [owner DM commands](#owner-dm-commands); they need the buzz-dm grants in
   the bundle. `--presence <name>` turns on
   [presence](#presence-in-buzz-desktop).

The owner can open the DM only after the bundle is enrolled. Then run
`share --session work --target codex-work --relay wss://relay.example
--dm-channel <channel> --native-session <id>` without `--bundle`. It writes
the binding under the enrolled grants: nothing to sign, and `--dry-run`
shows the bind without writing it. `--presence` and `--min-evidence` work
the same way.

Renewal is the same owner step: `share --session work --renew > share.txt`,
one `amq-owner-sign` run, and one `share --bundle` with the same `--target`
and `--relay`. With `--target`, a bundle signed by a different owner is
refused before anything is enrolled. Without `--target`, `share --bundle`
enrolls the bundle and leaves the manifest unchanged. The policy event is
addressed by the body key, so publishing it again replaces it.

To share an AMQ handle instead of a harness session, add a `mailbox`
target for it to the manifest and bind the share with `--target <target>
--relay <url> --dm-channel <channel> --native-session <handle> --min-evidence
submitted`. The owner's DM then
reaches the handle as one AMQ message, and the handle's `amq reply` is the
result row. Buzz Desktop does not need to run.

The body cannot open a DM channel. Its grants cover the kinds in
`ShareKinds` plus the opt-in surfaces, and none creates a channel. The owner
opens the one-to-one DM with the body from the Buzz client and passes its
channel id with `--dm-channel`.

### Presence in Buzz Desktop

With `share --presence <name>` (1 to 64 printable characters, no path
separator), which writes `"presence": true` and `"name"`, `serve` publishes the body's Buzz profile and status so
the owner's Buzz Desktop can list it as an owned agent.

- Enroll the profile kind first with `amq-remote share --session <session>
  --enable buzz-profile`. The kind 0 profile carries the owner's one kind 0
  grant; without that grant no profile is published.
- The kind 10100 status is `online` while the endpoint has the target
  attached and `away` otherwise. A graceful shutdown publishes `offline`. A
  crash cannot, so `offline` is never a liveness claim.
- Desktop also needs the owner's own kind 30177 policy, with `d` set to the
  body's public key. The relay accepts an event only from the key that
  authenticated, so the owner publishes that policy, not `serve`:
  `amq-owner-sign` does it in the owner step. `serve` reads it and reports
  `policy_present` or `policy_missing`.

The name and status are clear text on the relay. Do not put a path or
prompt data in `name`.

### Activity in Buzz Desktop

With `"activity": true` and `"native_session_id": "<id>"`, `serve` exports
the pinned session's turns, messages and tool calls to the owner as NIP-44
encrypted kind 24200 frames, which the Buzz Desktop agent session panel
renders. For Codex the id is the thread id. A Codex turn streams live,
whether it started in the Codex TUI or from Buzz: the user prompt, the
assistant text as it is written, each command with its output so far, and
the plan. Approvals are not shown. For Claude the id is the registry `sessionId`, and the activity
comes from the transcript the adapter already parses, one message at a
time; a prompt sent from Buzz shows as the text the owner typed. Export
runs only while the target's attached native
session is the pinned one, and stops the moment it is not. Activity carries
no control: nothing in it can submit, cancel or approve. A frame the relay
may or may not have accepted is never sent again. Codex, Claude and pi targets
export activity. For pi the bridge writes the session's turns, whole messages
and tool calls to `activity/<session_id>.jsonl`; a pi bridge without that file
exports none.

The endpoint socket also serves a local, read-only `activity` stream of one
request while it runs, under the request's native pin. `amq-acp` remote mode
reads it to show the turn to its ACP client while it runs (see
[the amq-acp companion](../../cmd/amq-acp/README.md#remote-mode)).

### Owner DM commands

With `"commands": true`, `"dm_channel_id": "<channel>"` and
`"native_session_id": "<id>"`, the owner can operate the shared target from
the Buzz DM channel. `native_session_id` is the native session you approve
for sharing: the Codex thread id (the `thread` in `--discover` output), the
Claude `sessionId` in `~/.claude/sessions/<pid>.json`, or the pi session id
that a bridge of revision 4 or later publishes as `session_id` in
`bridge.liveness`. Commands run only while the target's attached session
has that id, so a different session under the same target is never shared
by inheritance. Enroll the DM kinds first with `amq-remote share --session
<session> --enable buzz-dm`; without them the surface stays closed and no
command runs. `share --dm-channel <channel> --native-session <id>` writes
these three fields.

Owner commands submit with evidence floor `admitted` by default. A target
whose adapter proves only delivery, such as pi or Claude (`submitted`),
refuses those submits. `"min_evidence": "submitted"` on the share, written by `share
--min-evidence submitted`, accepts the weaker evidence. Until the request
ends, the result row says so: once the request runs, that it reached the
session and its start is not proven; before that, only that the share
accepts submitted evidence.

| Owner sends | Result |
| --- | --- |
| Plain text | One submit to the target. The body replies with one result row and edits that row as the request changes. |
| `/inspect` | The target's session state. |
| `/status <ref>` | The state of a request that this channel submitted. |
| `/cancel <ref>`, or ❌ on a result row | Cancels that request. |

With `"mention_channels": ["<channel>", ...]` (at most 16, commands
required), an owner message in one of those channels that mentions the body
submits a plain prompt too. A leading `nostr:npub1…` mention is dropped from
the prompt. The result row goes to the DM channel, never to the mentioning
channel. Slash commands work only in the DM.

The surface opens only while the relay shows the channel as a private DM
whose members are exactly the owner and the body, and closes when that no
longer holds; a membership change can show late. A redelivered DM never runs
again, even after a busy rejection; the busy row says to send the message
again. The exact checks are in [Owner DM surface](#owner-dm-surface).

Privacy: Buzz DM content is not end-to-end encrypted. The relay operator can
read the prompts and the result rows. Do not share a session whose prompts or
results the relay operator must not see.
