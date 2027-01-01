# agy dialog guard

Reference for `amq wake`. Dialog holds for agy turns and prompts. Return to [Wake operations](../wake-operations.md).

## Dialog guard (agy turns and prompts)

AMQ reads agy's prompt state only from the terminal status (OSC 7501) that agy
writes when `AGY_CLI_OSC7501=on`. AMQ does not turn it on. No agy hook opens or
closes the marker: the [owner-input plugin](../owner-instructions.md) handles
submitted prompts only. With Google Cloud sign-in, agy 1.6.3 loads and runs
that plugin's hook. When the person sets it and stdin is a terminal,
`amq coop exec agy` runs agy on a pseudo-terminal, passes its output
through unchanged, sets `AGY_CLI_OSC7501_MESSAGES=brief` unless it is set,
and keeps the marker in step with the status. Otherwise agy runs directly
and gets the plain doorbell.

- **Open.** `blocked:kind=permission` and `blocked:kind=auth` open the
  marker, and so does `working`. agy queues a doorbell typed during a turn
  and ignores the Enter-only reminders, so without the turn hold the
  attempt budget ends while agy is busy and nothing rings when it is
  idle. agy reports `working` once when a turn starts and again after a
  prompt is answered. Each `working` report writes the marker again, and a
  repeated `blocked` report of the same prompt changes only its file time,
  so its age is the time since agy last reported.
- **Close.** `done` and `idle` close it, and so does agy's exit. Esc reports
  `idle`. The marker records the relay process (`amq coop exec`) as its
  host, so the wake removes a marker that a killed relay left once that
  process is gone. A Claude Code hook does not remove it. The doorbell rings once, within 2 seconds of the close. A held
  attempt is not an attempt, so the turn spends no budget. A turn hold is
  quiet: it shows no desktop notice and no terminal attention, and the
  `.wake.log` hold line says the harness is busy. A permission or sign-in
  prompt shows the held notice at once.
- **Not covered.** A marker agy has not renewed for 10 minutes reads as
  closed, so the doorbell rings during a longer turn (agy queues it) or at a
  prompt still open after 10 minutes. Another `blocked` kind changes
  nothing and is logged once. A record with an `id`, a child's, changes
  nothing. A plain launch removes a marker that a relay
  killed during a turn left.
