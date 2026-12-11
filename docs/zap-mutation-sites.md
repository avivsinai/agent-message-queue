# Z2 portable-state mutation sites

Every `os.WriteFile`, `os.Rename`, `os.Remove`, `os.RemoveAll`, `os.Mkdir`, `os.MkdirAll`, `os.OpenFile(O_CREATE)` in `internal/` and `cmd/` that touches portable state, plus the fsq write primitives.

## fsq write primitives (the fence)

| File:Line | Primitive | Fenced | Covering test |
|---|---|---|---|
| `internal/fsq/delivery_root.go:WriteFileAtomic` | Atomic write to delivery root | YES (zapfence.Guard) | `TestZapfenceRefusesUnadmittedWrite` |
| `internal/fsq/delivery_root.go:WriteHeartbeatFile` | Heartbeat write | YES (zapfence.Guard) | `TestZapfenceRefusesUnadmittedWrite` |
| `internal/fsq/delivery_root.go:WriteFileExclusive` | Exclusive create | YES (zapfence.Guard) | `TestZapfenceRefusesUnadmittedWrite` |
| `internal/fsq/delivery_root.go:WriteFileWholeExclusive` | Whole exclusive create | YES (zapfence.Guard) | `TestZapfenceRefusesUnadmittedWrite` |
| `internal/fsq/delivery_root.go:Remove` | Remove file | YES (zapfence.Guard) | `TestZapfenceRefusesUnadmittedWrite` |
| `internal/fsq/delivery_root.go:RenameNoReplace` | Rename (no replace) | YES (zapfence.Guard) | `TestZapfenceRefusesUnadmittedWrite` |
| `internal/fsq/direct_child_remove.go:RemoveAllDirectChild` | Remove child dir | YES (zapfence.Guard) | `TestZapfenceRefusesUnadmittedWrite` |
| `internal/fsq/find.go:MoveNewToCur` | Claim rename | YES (zapfence.Guard) | `TestZapfenceRefusesUnadmittedWrite` |
| `internal/fsq/atomic.go:WriteFileAtomicFollowLinks` | Atomic write (arbitrary dir) | NO — takes a directory, not a queue root; used for non-portable writes (gate files) | N/A |

## CLI writers (admission via `admitZapGate`)

| Command | File:Line | Admission | Covering test |
|---|---|---|---|
| `send` | `internal/cli/send.go:651` | `AdmitAll(source, delivery)` | `TestProbeSendOutgoingReleasesCallerHandle` |
| `reply` | `internal/cli/reply.go:498` | `admitZapGate(root)` | `TestProbeSendOutgoingReleasesCallerHandle` |
| `drain` | `internal/cli/drain_for_turn.go:132` | `admitZapGate(root)` | `TestProbeSendOutgoingReleasesCallerHandle` |
| `read` | `internal/cli/read.go:85` | `admitZapGate(root)` | `TestProbeSendOutgoingReleasesCallerHandle` |
| `receipts mutators` | `internal/cli/receipts.go` | NOT YET — needs `admitZapGate` | — |
| `dlq retry` | `internal/cli/dlq.go:439` | `admitZapGate(root)` | `TestProbeSendOutgoingReleasesCallerHandle` |
| `dlq purge` | `internal/cli/dlq.go:715` | `admitZapGate(root)` | `TestProbeSendOutgoingReleasesCallerHandle` |
| `cleanup` | `internal/cli/cleanup.go:329` | `admitZapGate(common.Root)` | `TestProbeSendOutgoingReleasesCallerHandle` |
| `dispatch` | via `runSendStep` | `admitZapGate` in send | `TestProbeSendOutgoingReleasesCallerHandle` |
| `thread settle` | `internal/cli/thread_settle.go:194` | `admitZapGate(root)` | `TestProbeSendOutgoingReleasesCallerHandle` |
| `instruction` | `internal/cli/instruction_lifecycle.go:183` | `admitZapGate(root.Base())` | `TestProbeSendOutgoingReleasesCallerHandle` |
| `init` | `internal/cli/init.go:60,69` | `admitZapGate(root)` | `TestProbeInitNewChildUnderPausedBase` |
| `setup` | `internal/cli/setup.go:286` | `admitZapGate(state.queueRoot)` | `TestProbeSendOutgoingReleasesCallerHandle` |
| `coop init` | `internal/cli/coop.go:237` | `admitZapGate(queueRoot)` | `TestProbeSendOutgoingReleasesCallerHandle` |
| `coop exec` | `internal/cli/coop_exec_unix.go:177` | `admitZapGate(*c.rootFlag)` | `TestProbeSendOutgoingReleasesCallerHandle` |
| `launch` | `internal/cli/launch.go:197` | `admitZapGate(root)` | `TestProbeSendOutgoingReleasesCallerHandle` |
| `presence set` | `internal/cli/presence.go` | `admitZapGate(root)` | `TestProbeSendOutgoingReleasesCallerHandle` |
| `doctor --fix` | `internal/cli/doctor.go` | `admitZapGate(root)` | `TestProbeSendOutgoingReleasesCallerHandle` |

## Companion writers (writer lease via `AcquireWriterLease`)

| Binary | File:Line | Lease | Covering test |
|---|---|---|---|
| `amq-remote serve` | `cmd/amq-remote/serve.go` | `AcquireWriterLease(c.root)` | `TestProbeUnregisteredLeaseInvisibleToPause` |
| `amq-remote up` | `cmd/amq-remote/up.go` | `zapgate.Admit(c.root)` | `TestProbeUnregisteredLeaseInvisibleToPause` |
| `amq-bridge up` | `cmd/amq-bridge/up.go` | `AcquireWriterLease` | `TestProbeUnregisteredLeaseInvisibleToPause` |
| `amq-bridge sync` | `cmd/amq-bridge/sync.go` | `AcquireWriterLease` | `TestProbeUnregisteredLeaseInvisibleToPause` |
| `amq-acp host` | `cmd/amq-acp/host.go` | `AcquireWriterLease` | `TestProbeUnregisteredLeaseInvisibleToPause` |
| `amq-chatwatch` | `cmd/amq-chatwatch/main.go` | `AcquireWriterLease` | `TestProbeUnregisteredLeaseInvisibleToPause` |
| `amq-board` owner action | `cmd/amq-board/model_change.go` | `zapgate.Admit(base)` | `TestProbeUnregisteredLeaseInvisibleToPause` |
| `amq swarm` | `internal/cli/swarm.go` | `AcquireWriterLease` | `TestProbeUnregisteredLeaseInvisibleToPause` |

## Wake loop / coop hook (per-pass admission)

| Site | File:Line | Admission | Covering test |
|---|---|---|---|
| Follow-up promotion | `internal/cli/follow_up.go:22` | `admitZapGate(root)` per pass | `TestProbeFollowUpPromotionWritesPausedRoot` |
| Coop hook presence | `internal/cli/coop_hook_seat_status.go` | `admitZapGate(root)` per pass | `TestProbeFollowUpPromotionWritesPausedRoot` |

## Non-portable writes (not fenced)

| Site | Reason |
|---|---|
| `internal/cli/wake_*.go` | Wake runtime files (locks, stage dirs, bridge state) |
| `internal/cli/upgrade.go` | Temp directories for self-upgrade |
| `internal/cli/coop_hook_stop.go` | Temp file rename for hook state |
| `internal/cli/common.go:1109` | `.gitignore` update (not portable state) |
| `internal/cli/doctor_migrate_home_keepalive.go` | Home migration (not portable state) |
| `internal/fsq/atomic.go:WriteFileAtomicFollowLinks` | Gate files, lock files (not portable state) |
