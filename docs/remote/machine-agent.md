# Machine agent

Guide for `amq-remote`. Return to the [companion start page](../../cmd/amq-remote/README.md).

## Machine agent

One machine agent per machine runs inside `amq-remote serve`.
It has its own key, a grant the owner signs, and connects
directly to the relay. The owner reads and writes in the Buzz app. No Buzz
desktop app is needed. For each session that attaches it makes a private
channel, adds the owner as an admin and mentions them, and posts that
session's approval dialogs. After `mirror on`, it also posts the session's
mirror. An owner's message in that channel reaches the session. Until the session answers, the channel shows
the agent as working (a Buzz typing pulse every 3 seconds, for at most
30 minutes).

Set it up once per machine:

1. `amq-remote machine request > request.txt` makes the agent key and
   prints the grant request.
2. The owner runs `amq-owner-sign --machine request.txt --out grant.json
   --relay URL` in their own terminal. The owner key never reaches
   `amq-remote`.
3. `amq-remote machine enroll --grant grant.json` stores the grant.

`amq-remote up`, or the login service that `amq-remote service install`
writes (see [Restart after a reboot](link.md#restart-after-a-reboot)), then runs the
agent: every `serve` follows the enrolled key while it runs and starts the
agent when exactly one key with a valid grant is enrolled. When several
`serve` processes run, one runs the agent and another takes over when it
stops.

The grant lets the agent key act as the owner's Buzz agent for every event
kind until the date that `machine request --valid-for` asks for: 90 days by
default, at most one year. To renew, run `amq-remote machine request` again
(it reuses the key), have the owner sign it, and run `amq-remote machine
enroll --grant FILE`. A running `serve` adopts a renewed grant for the same
key, relay and owner with no restart.

The machine agent has a name in Buzz: when it connects and the relay has no
profile that names it, it publishes one with the name `AMQ Remote (<first 8
characters of the agent key>)` and the owner's grant. Each member of the
community can read that name, so it does not hold the host name. A name that
the agent key already has stays. When the stored profile carries the grant of
another owner, the agent also publishes it again with the grant of its owner
and keeps the name and the other fields.

The machine agent keeps a record of each channel write for three days after
its outcome is known. A write with no known outcome stays until it is
known; `amq-remote doctor` notes one that is older than a day.

The machine agent reads each channel's relay-signed state once a minute. A
channel that the owner archived, made public, or left, or that the machine
agent no longer owns, is suspended: nothing is sent there and no message is
taken from it, and `amq-remote bindings`, `attach` and `doctor` say why.
The agent never undoes the owner's change; when the state is good again the
channel works again, and turns that ended meanwhile are not posted.
`amq-remote channel reset NAME` makes a new channel.

One machine agent serves a machine. Two enrolled keys are refused; remove
the directory of the one you do not use.

The key that creates a session channel owns it. Another key of the same
owner has no membership and cannot read or archive it. Before replacing a
key, run `amq-remote detach --all` while `serve` runs with the old key. The
agent archives the channels within about a minute; confirm in Buzz that
they are archived before you replace the key. `amq-remote
doctor` names channels the earlier key's records show as unarchived. The
owner is an admin of each session channel and can archive it in Buzz.

`serve` writes what the agent does to
`~/.amq/remote/machine/<agent pubkey>/status.json`: `state` (`serving`,
`waiting` or `refused`), the refusal `code` and its `line`, which ends with
the next step, `relay_url`, `relay_state`, `relay_error`, `grant_not_after`,
`not_authenticated_since` (present while the relay connection is not
authenticated), `pid` and `updated` (when the file was last written). It is a snapshot that
`attach`, `bindings` and `doctor` read, not a setting. The codes are
`identity_ambiguous`, `no_authority`, `authority_expired`,
`relay_self_unknown`, `relay_self_changed` and `auth_refused`.
A relay that does not answer is `waiting`, with the cause in `line`; the
agent starts when the relay answers.

Limits:

- An image in an owner's message is not downloaded: the session gets an
  `[image not attached: ...]` line for it.
- A channel the owner archives is not unarchived: when that session attaches
  again, it gets a new channel.
