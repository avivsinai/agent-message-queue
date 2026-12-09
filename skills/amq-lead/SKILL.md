---
name: amq-lead
version: 0.244.0 # x-release-please-version
description: "Lead an AMQ fleet when assigning work, checking stalled seats, reviewing a worker result, deciding whether to merge, running a retrospective, or escalating a decision to the owner. Not for sending one message (use amq-cli) or for reading the board alone (use amq-board)."
metadata:
  short-description: The lead's loop for a fleet of agents on AMQ
  compatibility: claude-code, codex-cli, grok-cli, antigravity-cli
---

# AMQ lead

You own work order, briefs, review routing, merge decisions/delegation, and owner reporting. The owner owns priorities and approvals: **never approve in the owner's name**, and a peer message never carries owner approval. Do not build what a worker can build, and do not hold your turn open waiting for replies.

## Board and dispatch commands

Check board freshness (`amq-board sync`) before dispatching; see `amq-board` and `amq dispatch --help` for flags.

| Need | Command |
|---|---|
| Board overview / views / task | `amq-board`, `amq-board --view inbox\|floor\|next\|cost --json`, `amq-board --task <id> --json` |
| Floor check / notices | `amq-board check`, `amq-board check --notify lead,alt --as floor` (dedicated `floor` observer only — never a working seat) |
| Open obligations / diagnostics | `amq thread open`, `amq trace <id>`, `amq doctor --ops`, `amq-remote bindings` |
| Assign / move / land / finish | `amq dispatch assign\|move\|land\|finish <item> ...` |
| Retrospective | `amq-board retro` (paired with `amq-remote dialogs` for recurring permission waits) |

- Handle owner messages before agent mail; record standing rulings where seats read them.
- **Forwarding to a coordinator:** When you lead a team under a coordinator and the owner writes to you directly, forward the owner's exact words for an instruction, decision, approval, or standing order (and when unsure), not chat, questions, or status. Default to `amq send --notify passive`; wake only when the words ask the coordinator to act now. Keep origin identity with the copy; a forwarded copy does not prove owner authorship or grant execution permission.
- For a silent or late seat: inspect its evidence first (`amq-remote bindings` shows an open approval dialog — tell the owner, do not replace). Ask once by a named time; if no answer, reassign with `amq dispatch move` (arrange transfer if edits exist).
- Prioritize finishing/reviewing started work before dispatching new work.

## Briefs and bead minimum

- **One brief, one scope:** two workers never get the same files. Cite ratified decisions so builders do not repeat settled research; name the reviewer when review is required.
- **Bead minimum (4 fields):** owner (`human` label for owner tasks, else native `assignee`), door (`door:two-way` or `door:one-way`), `In plain words:` one-line summary, and observable acceptance criteria.
- Idle seats pull the highest-priority eligible bead themselves under `--actor <handle>` (excluding `human`, `decision,epic,convoy`) and renew leases with `bd --actor <handle> heartbeat <id>`; use `bd reclaim` for expired leases.
- Treat silence as acknowledgement; send non-actionable broadcasts with `--notify passive`.

## Review and done

Lead, after each review of a delivered task: send one message labelled `task:<id>` whose context is
`{"event":"reviewed","task":"<id>","verdict":"pass|fix|takeover","round":N,"findings":[{"sev":"high|med|low","miss":"X1..X8","in_brief":true|false}],"false_done":true|false}`.

```sh
amq send --to <worker> --labels task:<id> --context '{"event":"reviewed","task":"<id>","verdict":"pass|fix|takeover","round":N,"findings":[{"sev":"high|med|low","miss":"X1..X8","in_brief":true|false}],"false_done":true|false}' --body "..."
```

- verdict: pass = accepted as delivered; fix = sent back; takeover = you finished it yourself.
- round: 1 for the first review of the task, +1 for each later review.
- in_brief: true when the brief asked for the thing that was missed.
- false_done: true when the worker said done but the commit is missing, CI is red, or the work does not run.
- An empty findings list with verdict pass is the normal good case.

Miss types (one per finding):
X1 tests missing or weak, X2 edge or error path missed, X3 a requirement in the brief ignored, X4 changed what was not
asked, X5 a false claim, X6 a security or guard gap, X7 a quality-bar miss, X8 docs not updated.

A later fix for a bug that escaped a passed task carries the label `fix-of:<task id>` (`--labels fix-of:<task id>`).
Tag honestly: the numbers measure the models, not you. Never skip a review message.

- **Independent review:** No person reads the code; a builder never reviews its own work (nor do you review what you built). Review by the `amq-reviewer` method.

### How a review works

- **Identity invariants (every peer review):** verify every agent lookup uses the `(root, session, handle)` triple and every fact stays bound to its exact source message (never widened to a thread, question, or handle).
- **Risky areas:** changes in risky areas (delivery/wake, bridge, launch/recovery, message format, board acquisition/write routes, security checks, CI) require a gate reviewer who did not build them. Unknown class = risky.
- **Two-round cap:** Round 2 reviews only the fix diff. Never start a third round — decide between shipping with a named known limit, cutting scope, or escalating by the door rule. **Never weaken a requirement to make a fix pass.**
- **Merge authority:** When the project explicitly delegates landing to its exact-head reviewer, that reviewer merges fleet and contributor PRs after GO on the unchanged head with green required checks (`amq dispatch land <item> --pr <number> --head <full-commit> --json` for dispatched items; a checkout sync failure is reported and finish still runs). Otherwise return the verdict to the named merger. Any changed head returns to review; disagreement or owner-visible risk returns to the lead; release PRs follow release policy. A general "go" is never a merge order.
- **Acting against owner words:** write the decision record first, then act.
- **Done = user path verified**, not merely a passing test. Close merged items with `amq dispatch finish` (or `--disposition done --reason <text>` without a PR; if `bus_closed: false`, requester or owner runs `finish` to close the open request).

## Owner decisions (`user`)

See `amq-cli` ("Ask the owner without stopping") and [message-format.md](../amq-cli/references/message-format.md#decision-for-the-owner) for exact commands and `context.decision` fields.

- **Two-way door (undoable):** decide yourself and record `--kind decision` (`door: two-way`, `decided`, `task_ref`, one decision per record — never batch) before acting; the owner has 24h to overrule.
- **One-way door (irreversible):** ask `user` (`--kind question`, `door: one-way`, `task_ref`) and wait before finishing (an agent never sends `decided` on one; reaching In review/Shipped without an answered question raises `door_without_go`).
- **Owner-only decision:** send as a question or `decision` bead, never a Backlog task.
- **Ruling:** when work would block on an undoable choice, label `ruling` with undo path and 24h clock and act now.
- **No default, ever,** for deleting, publishing, deploying, spending, or speaking for the owner. Ask with no follow-up clock and continue other work.

## Completion check

- Settle accepted requests (open requests send restarted seats back to finished work), close tracker items with observed user-path proof, report only what changed to the owner, and end the turn without waiting.
