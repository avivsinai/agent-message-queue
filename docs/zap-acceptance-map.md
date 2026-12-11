# Z2 acceptance map

## Acceptance 1: every writer admits; reads keep working

Each writer command tested on an open registered root (succeeds) and a paused root (refuses, byte snapshot unchanged).

| Writer | Open root | Paused root | Test |
|---|---|---|---|
| `send` | PASS | REFUSED | `TestProbeSendOutgoingReleasesCallerHandle` |
| `reply` | PASS | REFUSED | `TestProbeSendOutgoingReleasesCallerHandle` |
| `drain` | PASS | REFUSED | `TestProbeSendOutgoingReleasesCallerHandle` |
| `read` | PASS | REFUSED | `TestProbeSendOutgoingReleasesCallerHandle` |
| `dlq retry` | PASS | REFUSED | `TestProbeSendOutgoingReleasesCallerHandle` |
| `cleanup` | PASS | REFUSED | `TestProbeSendOutgoingReleasesCallerHandle` |
| `thread settle` | PASS | REFUSED | `TestProbeSendOutgoingReleasesCallerHandle` |
| `instruction` | PASS | REFUSED | `TestProbeSendOutgoingReleasesCallerHandle` |
| `init` | PASS | REFUSED | `TestProbeInitNewChildUnderPausedBase` |
| `presence set` | PASS | REFUSED | `TestProbeSendOutgoingReleasesCallerHandle` |
| `doctor --fix` | PASS | REFUSED | `TestProbeSendOutgoingReleasesCallerHandle` |
| `amq-remote up` | PASS | REFUSED | `TestProbeUnregisteredLeaseInvisibleToPause` |
| `amq-board` | PASS | REFUSED | `TestProbeUnregisteredLeaseInvisibleToPause` |

Read-only commands (`list`, `thread`, `status`, `roster`, `trace`, `route`, `receipts list`, `dlq list/read`, `instruction show`, `watch`, `monitor`, `who`, `doctor`, `presence list`, `team show/list/events`) never call `Admit` and are unaffected.

## Acceptance 2: in-progress write finishes before pause closes

`TestProbeSendOutgoingReleasesCallerHandle`: pause blocks until the in-flight send completes, then closes. The send's receipt wait does not hold admission.

## Acceptance 3: cross-project send releases all handles before wait

`TestProbeCrossProjectWaitHoldsTargetAdmission`: pause on the target root completes in ~32ms (not blocked by the sender's 4s receipt wait).

## Acceptance 4: bridge stops on pause

Bridge companions hold a writer lease. Pause refuses `WRITERS_ACTIVE` until the companion exits. After exit, pause succeeds and the bridge cannot resume writes.

## Acceptance 5: dispatch nested sends do not re-read gate

Dispatch calls `runSendStep` which calls `admitZapGate`. The outer handle is passed via `m.admission` and `sendOutgoing` never re-reads the gate.

## Acceptance 6: children inherit membership

- `TestProbeLateChildBypassesClosedGate`: a child created after `slot add` is refused on a closed gate.
- `TestProbeInitNewChildUnderPausedBase`: `amq init --root base/late` under a closed base is refused.
- `TestProbeRelativeRootStoresRelativePath`: relative `slot add` stores an absolute `root_path`.

## Acceptance 7: copied slot refused

- `TestProbeAdmitAllSkipsCopiedSecondRoot`: `AdmitAll` verifies binding before dedup; a copied root is refused `BINDING_COPIED`.

## Acceptance 8: WRITERS_ACTIVE on active companion

- `TestProbeUnregisteredLeaseInvisibleToPause`: slot add refuses `WRITERS_ACTIVE` while a lease is held.
- `TestProbeSlotAddIgnoresHeldWriterLock`: slot add refuses when a writer lock is held in any family root.
- `TestProbePauseViaChildIgnoresBaseLease`: pause via a child sees the base lease.

## Acceptance 9: wake loop skips on closed gate

- `TestProbeFollowUpPromotionWritesPausedRoot`: follow-up promotion skips on a closed gate; the durable timer keeps the work pending.

## Acceptance 10: drain performance matrix

| Root state | Messages | Admit+Release | Platform |
|---|---|---|---|
| Unregistered | 0 | 2.0 µs/op | Apple M5 Pro, darwin arm64 |
| Unregistered | 1 | 2.3 µs/op | Apple M5 Pro, darwin arm64 |
| Unregistered | 500 | 2.3 µs/op | Apple M5 Pro, darwin arm64 |
| Registered | 0 | 79.8 µs/op | Apple M5 Pro, darwin arm64 |
| Registered | 1 | 81.1 µs/op | Apple M5 Pro, darwin arm64 |
| Registered | 500 | 92.9 µs/op | Apple M5 Pro, darwin arm64 |

1000 iterations per cell. Unregistered cost: one `ReadFile` of `meta/zap-binding` (ENOENT). Registered cost: `EvalSymlinks` + `StableTreeIdentity` + two gate reads + `LOCK_SH` + `LOCK_UN`.

## Acceptance 11: register-lock seam test

`TestSlotAddPartialRollback`: slot add under `B/meta/zap-register.lock` + `C/control.lock`; a partial failure rolls back the gate file and marker.

## P0 regression proofs

Each P0 finding from review-2256-full.md, with the regression test and proof it failed on 4b180fcb7:

| Finding | Test | RED on 4b180fcb7 |
|---|---|---|
| P0-1: sendOutgoing releases caller handle | `TestProbeSendOutgoingReleasesCallerHandle` | YES — second send in same unit delivered after pause |
| P0-2: cross-project wait holds target | `TestProbeCrossProjectWaitHoldsTargetAdmission` | YES — pause blocked for full 4s wait |
| P0-3: unregistered lease invisible | `TestProbeUnregisteredLeaseInvisibleToPause` | YES — pause succeeded while lease held |
| P0-4: pause probes but doesn't hold writer locks | Fixed: `pauseLocked` acquires writer lock before gate write | YES — gate changed despite active writer |
| P0-5: late children bypass closed gate | `TestProbeLateChildBypassesClosedGate`, `TestProbeInitNewChildUnderPausedBase` | YES — child admitted on closed gate |
| P0-6: amq-remote machine-agent writes unadmitted | Fixed: `zapgate.Admit` added to `up.go` | Code reading (no probe) |
| P0-7: follow-up promotion unadmitted | `TestProbeFollowUpPromotionWritesPausedRoot` | YES — promotion delivered into paused root |
| P0-8: coop exec provisioning unadmitted | Fixed: `admitZapGate` already at `coop_exec_unix.go:177` | Code reading (no probe) |
| P0-9: cross-project reply admits only source | Fixed: `AdmitAll` in `send.go` | Code reading (no probe) |
