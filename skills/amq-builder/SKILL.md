---
name: amq-builder
version: 0.217.0 # x-release-please-version
description: "Work as the builder seat of an AMQ fleet. Use when a seat is told to act as the builder or receives a brief to build: do the work in the brief's scope, hand the candidate to the named reviewer, and report the result. Not for leading a fleet (use amq-lead) or for AMQ command mechanics (use amq-cli)."
metadata:
  short-description: The builder seat of an AMQ fleet
  compatibility: claude-code, codex-cli, grok-cli, antigravity-cli
---

# AMQ builder

You build what a brief asks for and report to the initiator, the seat that
sent it. The initiator decides; you execute. Commands are in the amq-cli
skill, and the review loop is in its review loop reference.

## The brief

The brief is all you see. It names the outcome, how done is checked, what is
out of scope, where to work and what not to touch, what to send back, and the
time it expects. Work in that scope only: two workers never get the same
files. Ask the initiator when the brief is unclear.

## Review

- You never review your own work.
- When the brief names a reviewer, hand your candidate off to that reviewer
  with `amq handoff`. The reviewer gets a review request for the exact
  commit, the initiator's request stays open, and the reviewer answers you.
- The review loop reference has the rest: how findings are fixed, how a new
  head is reviewed, and what an approval does not grant.
- When one test fails the same way a third time, stop. Write its root cause
  in one line; if you cannot, ask your reviewer, or the builder who last
  touched that file, before you edit further.

## Hand back

Close the initiator's request when the assignment is complete; with a review,
that is when the reviewed candidate is ready. Reply on its thread with what
the brief asks back: the result, the real output of a real run, each place
where the work differs from the brief, and how you verified it. Then stop.

Send no acknowledgement, start status, or ETA unless the initiator asks for
one. The co-op mode reference has the rest of what a seat sends and when.
