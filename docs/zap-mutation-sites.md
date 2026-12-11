# Zap portable-state mutation sites

Reference for the Z2 zap gate: every `os.WriteFile`, `os.Rename`, `os.Remove`, `os.RemoveAll`, `os.Mkdir`, `os.MkdirAll`, `os.OpenFile(O_CREATE)` in `internal/` and `cmd/` that touches portable state, plus the fsq write primitives.

## fsq write primitives (the fence)

The zap gate's write fence sits in these fsq primitives. A write to a registered slot with no admission in this process is refused `ZAP_UNADMITTED`.

| File | Primitive | Fenced | Reason |
|---|---|---|---|
| `internal/fsq/delivery_root.go` | `WriteFileAtomic` | YES | zapfence.Guard on the delivery root |
| `internal/fsq/delivery_root.go` | `WriteHeartbeatFile` | YES | zapfence.Guard on the delivery root |
| `internal/fsq/delivery_root.go` | `WriteFileExclusive` | YES | zapfence.Guard on the delivery root |
| `internal/fsq/delivery_root.go` | `WriteFileWholeExclusive` | YES | zapfence.Guard on the delivery root |
| `internal/fsq/delivery_root.go` | `Remove` | YES | zapfence.Guard on the delivery root |
| `internal/fsq/delivery_root.go` | `RenameNoReplace` | YES | zapfence.Guard on the delivery root |
| `internal/fsq/direct_child_remove.go` | `RemoveAllDirectChild` | YES | zapfence.Guard on the delivery root |
| `internal/fsq/find.go` | `MoveNewToCur` | YES | zapfence.Guard on the claim path |
| `internal/fsq/atomic.go` | `WriteFileAtomicFollowLinks` | NO | Takes an arbitrary directory, not a queue root; used for non-portable writes (gate files) |

## CLI writers (admission via `admitZapGate`)

Each command calls `admitZapGate(root)` or `zapgate.AdmitAll(source, delivery)` before its first portable-state write. The owner releases all handles before any wait.

| Command | File | Admission |
|---|---|---|
| `send` | `internal/cli/send.go` | `AdmitAll(source, delivery)` |
| `reply` | `internal/cli/reply.go` | `admitZapGate(root)` |
| `drain` | `internal/cli/drain_for_turn.go` | `admitZapGate(root)` |
| `read` | `internal/cli/read.go` | `admitZapGate(root)` |
| `dlq retry` | `internal/cli/dlq.go` | `admitZapGate(root)` |
| `dlq purge` | `internal/cli/dlq.go` | `admitZapGate(root)` |
| `cleanup` | `internal/cli/cleanup.go` | `admitZapGate(common.Root)` |
| `dispatch` | via `runSendStep` | `admitZapGate` in send |
| `thread settle` | `internal/cli/thread_settle.go` | `admitZapGate(root)` |
| `instruction` | `internal/cli/instruction_lifecycle.go` | `admitZapGate(root.Base())` |
| `init` | `internal/cli/init.go` | `admitZapGate(root)` |
| `setup` | `internal/cli/setup.go` | `admitZapGate(state.queueRoot)` |
| `coop init` | `internal/cli/coop.go` | `admitZapGate(queueRoot)` |
| `coop exec` | `internal/cli/coop_exec_unix.go` | `admitZapGate(*c.rootFlag)` |
| `launch` | `internal/cli/launch.go` | `admitZapGate(root)` |
| `presence set` | `internal/cli/presence.go` | `admitZapGate(root)` |
| `doctor --fix` | `internal/cli/doctor.go` | `admitZapGate(root)` |

Receipts have no mutating commands; receipts are written by `drain`/`read`/`monitor`, which already have admission.

## Companion writers (writer lease via `AcquireWriterLease`)

Each long-running companion holds one lifetime `LOCK_SH` on `B/meta/zap-writers.lock`. Pause tries `LOCK_EX` non-blocking before changing the gate; failure returns `WRITERS_ACTIVE`.

| Binary | File | Lease |
|---|---|---|
| `amq-remote serve` | `cmd/amq-remote/serve.go` | `AcquireWriterLease(c.root)` |
| `amq-remote up` | `cmd/amq-remote/up.go` | `zapgate.Admit(c.root)` |
| `amq-bridge up` | `cmd/amq-bridge/up.go` | `AcquireWriterLease` |
| `amq-bridge sync` | `cmd/amq-bridge/sync.go` | `AcquireWriterLease` |
| `amq-acp host` | `cmd/amq-acp/host.go` | `AcquireWriterLease` |
| `amq-chatwatch` | `cmd/amq-chatwatch/main.go` | `AcquireWriterLease` |
| `amq-board` owner action | `cmd/amq-board/model_change.go` | `zapgate.Admit(base)` |
| `amq swarm` | `internal/cli/swarm.go` | `AcquireWriterLease` |

## Wake loop / coop hook (per-pass admission)

The wake loop and coop hook admit per pass. A closed gate skips the pass and the process keeps running; the durable follow-up timer keeps the work pending.

| Site | File | Admission |
|---|---|---|
| Follow-up promotion | `internal/cli/follow_up.go` | `admitZapGate(root)` per pass |
| Coop hook presence | `internal/cli/coop_hook_seat_status.go` | `admitZapGate(root)` per pass |

## Non-portable writes (not fenced)

| Site | Reason |
|---|---|
| `internal/cli/wake_*.go` | Wake runtime files (locks, stage dirs, bridge state) |
| `internal/cli/upgrade.go` | Temp directories for self-upgrade |
| `internal/cli/coop_hook_stop.go` | Temp file rename for hook state |
| `internal/cli/common.go` | `.gitignore` update (not portable state) |
| `internal/cli/doctor_migrate_home_keepalive.go` | Home migration (not portable state) |
| `internal/fsq/atomic.go` | Gate files, lock files (not portable state) |
