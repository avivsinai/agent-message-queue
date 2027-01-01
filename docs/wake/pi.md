# pi doorbell and dialog guard

Reference for `amq wake`. The pi bridge doorbell and dialog holds for pi prompts. Return to [Wake operations](../wake-operations.md).

## pi bridge doorbell

A seat with a live pi bridge (`extensions/pi-bridge/bridge.liveness`,
revision 9) is never typed into, whatever `--harness` the wake runs with,
except for the one doorbell_turns_failed operator signal below. The
bridge is its doorbell. The [pi bridge protocol](../pi-bridge-protocol.md#bridge-revision-9-busy-doorbell-queueing-and-never-type-rule)
owns the process-liveness predicate, owner proof, generation-bound claim,
one-queued-doorbell limit, `followUp` delivery, and terminal-path bypass rules.

An uncertain bridge state while the pi process is alive holds input with zero
terminal writes. That includes a stale, absent, or unreadable heartbeat,
failed proof of a recorded owner, or withdrawn ask. Inspect this shared hold
through `amq wake check`, sender hold reports, and held-doorbell notices. The
cause is `the pi bridge does not answer; mail waits until its turn ends or the
seat restarts`. Read mail with `amq drain --me <seat> --for-turn` in that
seat. A busy hold shows there too. The wake retries the bridge until pi
finishes its turn.

A doorbell turn that starts and then dies without draining the mail counts
as one failure for its unread cohort: an accepted:false drop after a claim,
or an ended turn attestation while the cohort stays unread. After three
consecutive failures the wake publishes no new bridge ask for that cohort
and types the full fixed doorbell line once (`doorbell_turns_failed`) as the
operator signal, then holds quietly until a drain empties the cohort and
resets the count. The terminal path records `bridge_unloaded`, `no_bridge`,
`pi_exited`, or `doorbell_turns_failed` as its bypass branch. This
failure-budget hold is wake memory; `amq wake check` does not show it.
For a live wake whose bridge is unloaded for new mail,
`amq doctor --ops --json` reports `pi_bridge: "unloaded"` and the
`pi_bridge_unloaded` warning, and the Floor wake line shows
`bridge not loaded`.

## Dialog guard (pi prompts)

pi asks "Trust project folder?" before a session starts in a folder with
project resources, and extensions open prompts (`confirm`, `select`,
`input`, `editor`, custom). The AMQ pi extension
(`integrations/pi/amq-bridge.ts`) writes the `.wake.dialog` marker
(`harness` `pi`) while either is open: `event` `project_trust` from pi's
`project_trust` event until the session starts, and `event` `ui_prompt`
while pi waits on an extension prompt. The wake holds the doorbell with the
same hold rules as above; a pi marker older than 10 minutes reads as
closed. The marker names the newest open question and
stays until the last one ends, also over a change of the chat; a question
that pi closes together with its chat, and every question when pi quits,
counts as ended. When a signal ends pi while it still asks the trust question,
the marker goes away at the next start of pi, or reads as closed after the 10
minutes. The extension is the only writer of a pi agent's marker and
removes only a marker it wrote. The guard runs only when the AMQ pi
extension is loaded; without it pi gets the plain doorbell. The marker
carries its process, session generation and prompt ID. Fresh bridge liveness
publishes the open-prompt count. `doctor --ops` retains an aged prompt as
`unconfirmed` only while the same live process and generation report an open
prompt; a closed prompt or replacement generation reads `none`. This
diagnosis does not change the 10-minute delivery hold or 15-minute reminder
bound.
