//go:build darwin || linux

package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/remote/protocol"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
)

// Regression: close leaves managed-seat tickets and the Pi bridge's terminal
// evidence on the source host. They must not stop a two-host zap or travel.
// Open exchanges and active or unprovable ownership remain hard refusals.
func TestClosedSeatResidueScannerMatrix(t *testing.T) {
	const (
		session = "demo"
		seat    = "sleeper"
		nonce   = "8ec81118-f987-4db9-8c76-4a30c49a3d33"
		pid     = 2147483647 // No supported Unix assigns this PID.
	)
	ref := protocol.EncodeRef("host", "target", nonce)
	for _, test := range []struct {
		name   string
		mutate func(*testing.T, string, string)
		want   string
	}{
		{name: "closed used seat passes"},
		{name: "deleted request records pass", mutate: func(t *testing.T, _, bridge string) {
			removeDir(t, filepath.Join(bridge, "requests"))
			removeDir(t, filepath.Join(bridge, "receipts"))
			removeDir(t, filepath.Join(bridge, "events"))
		}},
		{name: "unknown Pi subdirectory refuses", mutate: func(t *testing.T, _, bridge string) {
			mustOK(t, os.Mkdir(filepath.Join(bridge, "new-private-state"), 0o700))
		}, want: "unexpected pi bridge directory"},
		{name: "hidden Pi subdirectory refuses", mutate: func(t *testing.T, _, bridge string) {
			mustOK(t, os.Mkdir(filepath.Join(bridge, ".private-state"), 0o700))
		}, want: "unexpected pi bridge directory"},
		{name: "hidden generation directory refuses", mutate: func(t *testing.T, _, bridge string) {
			mustOK(t, os.MkdirAll(filepath.Join(bridge, "urgent-steer", ".private"), 0o700))
		}, want: "urgent-steer"},
		{name: "missing launch residue directories pass", mutate: func(t *testing.T, root, _ string) {
			removeDir(t, filepath.Join(root, "meta/launch/evidence"))
			removeDir(t, filepath.Join(root, "meta/launch/conversations"))
		}},
		{name: "active binding refuses", mutate: func(t *testing.T, root, _ string) {
			put(t, filepath.Join(root, "meta/launch/binding.json"), []byte(`{}`))
		}, want: "amq launch close --root"},
		{name: "launch journal refuses", mutate: func(t *testing.T, root, _ string) {
			put(t, filepath.Join(root, "meta/launch/journal.json"), []byte(`{}`))
		}, want: "journal.json"},
		{name: "malformed conversation refuses", mutate: func(t *testing.T, root, _ string) {
			put(t, filepath.Join(root, "meta/launch/conversations/sleeper.json"), []byte(`{}`))
		}, want: "conversations/sleeper.json"},
		{name: "creation lock is host local", mutate: func(t *testing.T, root, _ string) {
			put(t, filepath.Join(root, "meta/launch/create-0123456789abcdef01234567.lock"), nil)
		}},
		{name: "unknown launch residue refuses", mutate: func(t *testing.T, root, _ string) {
			put(t, filepath.Join(root, "meta/launch/unknown.json"), []byte(`{}`))
		}, want: "unexpected launch residue"},
		{name: "declared team residue refuses", mutate: func(t *testing.T, root, _ string) {
			put(t, filepath.Join(root, "meta/launch/declared.json"), []byte(`{"version":1,"team":"demo"}`))
		}, want: "amq team close --root"},
		{name: "mismatched declared reservation filename refuses", mutate: func(t *testing.T, root, _ string) {
			put(t, filepath.Join(root, "meta/launch/declared-0123456789abcdef01234567.json"), []byte(`{"version":1,"team":"other"}`))
		}, want: "does not match its team"},
		{name: "malformed close record refuses", mutate: func(t *testing.T, root, _ string) {
			put(t, filepath.Join(root, "meta/launch/last-close.json"), []byte(`{}`))
		}, want: "last-close"},
		{name: "spawn attempted alone is not pending", mutate: func(t *testing.T, root, _ string) {
			mutateExecutionTicket(t, root, func(ticket *launch.ExecutionTicket) {
				ticket.State = launch.ExecutionSpawnAttempted
				ticket.ExecutionProcess = nil
			})
		}},
		{name: "live execution process refuses", mutate: func(t *testing.T, root, _ string) {
			holder, err := launch.HolderOf(os.Getpid())
			mustOK(t, err)
			mutateExecutionTicket(t, root, func(ticket *launch.ExecutionTicket) {
				ticket.ExecutionProcess = &holder
			})
		}, want: "identity confirmed"},
		{name: "unfinished recovery refuses", mutate: func(t *testing.T, root, _ string) {
			mutateExecutionTicket(t, root, writeCloseRecoveryAttempt)
		}, want: "recovery"},
		{name: "closed recovery issue alone passes", mutate: func(t *testing.T, root, _ string) {
			mutateExecutionTicket(t, root, func(ticket *launch.ExecutionTicket) {
				pane := closeRecoveryProcess(nonce)
				ticket.TmuxPane = &pane
				ticket.RecoverExitedSeat = true
				ticket.RecoveryIssue = &launch.TmuxRecoveryIssue{PreviousGeneration: "4b08bd60-1c59-49da-b503-df6ebf48e7b6", Detail: "closed after the prior seat exited"}
			})
		}},
		{name: "closed evidence records pass", mutate: func(t *testing.T, root, _ string) {
			payload := []byte(`{"outcome":"closed","provider":"pi"}`)
			payloadDigest := sha256.Sum256(payload)
			record := launch.EvidenceRecord{EvidenceVersion: 1, Kind: launch.EvidenceManual, Handle: seat,
				ObservedAt: time.Date(2026, 12, 22, 15, 0, 0, 0, time.UTC), Payload: payload,
				PayloadSHA256: "sha256:" + hex.EncodeToString(payloadDigest[:])}
			mustOK(t, record.Validate())
			data := encoded(t, record)
			digest := sha256.Sum256(data)
			id := hex.EncodeToString(digest[:])
			put(t, filepath.Join(root, "meta/launch/evidence", id+".json"), data)
			put(t, filepath.Join(root, "meta/launch/evidence/by-handle", seat, id), nil)
			put(t, filepath.Join(root, "meta/launch/evidence/by-handle", ".complete"), nil)
		}},
		{name: "completion marker at both evidence index levels passes", mutate: func(t *testing.T, root, _ string) {
			put(t, filepath.Join(root, "meta/launch/evidence/by-handle/.complete"), nil)
			put(t, filepath.Join(root, "meta/launch/evidence/by-handle", seat, ".complete"), nil)
		}},
		{name: "crashed bridge passes", mutate: func(t *testing.T, _, bridge string) {
			put(t, filepath.Join(bridge, "bridge.liveness"), encoded(t, map[string]any{
				"protocol": "amq:pi-bridge:v1", "bridge_revision": 13, "live": true, "pid": pid,
				"process_start": "1797951886.187274000", "session_generation": "closed-generation", "at": "2026-12-22T15:00:00Z",
			}))
			mustOK(t, os.Chtimes(filepath.Join(bridge, "bridge.liveness"), time.Now().Add(-time.Minute), time.Now().Add(-time.Minute)))
		}},
		{name: "fresh Pi heartbeat refuses", mutate: func(t *testing.T, _, bridge string) {
			put(t, filepath.Join(bridge, "bridge.liveness"), encoded(t, map[string]any{
				"protocol": "amq:pi-bridge:v1", "bridge_revision": 13, "live": true, "pid": pid,
				"process_start": "1797951886.187274000", "at": time.Now().UTC().Format(time.RFC3339Nano),
			}))
			mustOK(t, os.Chtimes(filepath.Join(bridge, "bridge.liveness"), time.Now().Add(-time.Minute), time.Now().Add(-time.Minute)))
		}, want: "heartbeat is not yet stale"},
		{name: "fresh Pi liveness mtime refuses", mutate: func(t *testing.T, _, bridge string) {
			put(t, filepath.Join(bridge, "bridge.liveness"), encoded(t, map[string]any{
				"protocol": "amq:pi-bridge:v1", "bridge_revision": 13, "live": true, "pid": pid,
				"process_start": "1797951886.187274000", "session_generation": "closed-generation", "at": "2026-12-22T15:00:00Z",
			}))
		}, want: "not yet stale"},
		{name: "missing Pi heartbeat timestamp refuses", mutate: func(t *testing.T, _, bridge string) {
			put(t, filepath.Join(bridge, "bridge.liveness"), []byte(`{"protocol":"amq:pi-bridge:v1","bridge_revision":13,"live":true,"pid":2147483647,"process_start":"1797951886.187274000"}`))
			mustOK(t, os.Chtimes(filepath.Join(bridge, "bridge.liveness"), time.Now().Add(-time.Minute), time.Now().Add(-time.Minute)))
		}, want: "invalid liveness record"},
		{name: "open Pi request refuses", mutate: func(t *testing.T, _, bridge string) {
			removeFile(t, filepath.Join(bridge, "receipts", ref+".json"))
			put(t, filepath.Join(bridge, "events", ref+".jsonl"), encoded(t, map[string]any{
				"protocol": "amq:pi-bridge:v1", "ref": ref, "event": "delivered", "at": "2026-12-22T15:00:02Z",
			}))
		}, want: "has no terminal event"},
		{name: "live Pi process refuses", mutate: func(t *testing.T, _, bridge string) {
			holder, err := launch.HolderOf(os.Getpid())
			mustOK(t, err)
			put(t, filepath.Join(bridge, "bridge.liveness"), encoded(t, map[string]any{
				"protocol": "amq:pi-bridge:v1", "bridge_revision": 13, "live": true, "pid": os.Getpid(),
				"process_start": holder.ProcessStart, "session_generation": "closed-generation", "at": time.Now().UTC().Format(time.RFC3339Nano),
			}))
			mustOK(t, os.Chtimes(filepath.Join(bridge, "bridge.liveness"), time.Now().Add(-time.Minute), time.Now().Add(-time.Minute)))
		}, want: "heartbeat is not yet stale"},
		{name: "old live Pi process refuses", mutate: func(t *testing.T, _, bridge string) {
			holder, err := launch.HolderOf(os.Getpid())
			mustOK(t, err)
			put(t, filepath.Join(bridge, "bridge.liveness"), encoded(t, map[string]any{
				"protocol": "amq:pi-bridge:v1", "bridge_revision": 13, "live": true, "pid": os.Getpid(),
				"process_start": holder.ProcessStart, "session_generation": "closed-generation", "at": "2026-12-22T15:00:00Z",
			}))
			mustOK(t, os.Chtimes(filepath.Join(bridge, "bridge.liveness"), time.Now().Add(-time.Minute), time.Now().Add(-time.Minute)))
		}, want: "not proven stopped"},
		{name: "normally closed live Pi process refuses", mutate: func(t *testing.T, _, bridge string) {
			holder, err := launch.HolderOf(os.Getpid())
			mustOK(t, err)
			put(t, filepath.Join(bridge, "bridge.liveness"), encoded(t, map[string]any{
				"protocol": "amq:pi-bridge:v1", "bridge_revision": 13, "live": false, "pid": os.Getpid(),
				"process_start": holder.ProcessStart, "session_generation": "closed-generation", "at": time.Now().UTC().Format(time.RFC3339Nano),
			}))
		}, want: "not proven stopped"},
		{name: "different Pi process start proves pid reuse", mutate: func(t *testing.T, _, bridge string) {
			holder, err := launch.HolderOf(os.Getpid())
			mustOK(t, err)
			put(t, filepath.Join(bridge, "bridge.liveness"), encoded(t, map[string]any{
				"protocol": "amq:pi-bridge:v1", "bridge_revision": 13, "live": true, "pid": os.Getpid(),
				"process_start": "1", "session_generation": "closed-generation", "at": "2026-12-22T15:00:00Z",
			}))
			mustOK(t, os.Chtimes(filepath.Join(bridge, "bridge.liveness"), time.Now().Add(-time.Minute), time.Now().Add(-time.Minute)))
			if holder.ProcessStart == "1" {
				t.Skip("process start token is unexpectedly 1")
			}
		}},
		{name: "missing Pi liveness passes", mutate: func(t *testing.T, _, bridge string) {
			removeFile(t, filepath.Join(bridge, "bridge.liveness"))
		}},
		{name: "stale pending message path refuses", mutate: func(t *testing.T, _, bridge string) {
			put(t, filepath.Join(bridge, "pending.md"), []byte("unread"))
		}, want: "unexpected pi bridge file"},
		{name: "crash temporary records pass after bridge stops", mutate: func(t *testing.T, _, bridge string) {
			put(t, filepath.Join(bridge, "receipts", ".tmp-123-8ec81118-f987-4db9-8c76-4a30c49a3d33"), []byte(`{}`))
			put(t, filepath.Join(bridge, "doorbell", ".tmp-123"), []byte(`{}`))
			put(t, filepath.Join(bridge, "cancels", ".tmp-123-8ec81118-f987-4db9-8c76-4a30c49a3d33"), []byte(`{}`))
			put(t, filepath.Join(bridge, "activity", "session-one.jsonl.tmp"), []byte(`{}`))
			put(t, filepath.Join(bridge, "doorbell", ".doorbell-0123456789abcdef-1.turn.json.tmp"), []byte(`{}`))
			put(t, filepath.Join(bridge, "requests", ".tmp-123"), []byte(`{}`))
			put(t, filepath.Join(bridge, "gate-dialogs", ".tmp-123-8ec81118-f987-4db9-8c76-4a30c49a3d33"), []byte(`{}`))
			put(t, filepath.Join(bridge, "urgent-steer", "0123456789abcdef", ".tmp-123-8ec81118-f987-4db9-8c76-4a30c49a3d33"), []byte(`{}`))
			put(t, filepath.Join(bridge, "urgent-steer", "0123456789abcdef", ".tmp-123"), []byte(`{}`))
		}},
		{name: "temporary Pi record refuses without stopped bridge", mutate: func(t *testing.T, _, bridge string) {
			removeFile(t, filepath.Join(bridge, "bridge.liveness"))
			put(t, filepath.Join(bridge, "cancels", ".tmp-123-8ec81118-f987-4db9-8c76-4a30c49a3d33"), []byte(`{}`))
		}, want: "requires a stopped bridge"},
		// Live check for agent-message-queue-i9ro: AMQ Remote writes a delivery
		// without a protocol, and the move refused each project that had one.
		{name: "Pi request as AMQ Remote writes it passes", mutate: func(t *testing.T, _, bridge string) {
			put(t, filepath.Join(bridge, "requests", ref+".json"), encoded(t, map[string]any{
				"ref": ref, "text": "say ok", "deliver_as": "followUp", "epoch_hint": "closed-generation",
				"created_at": "2026-12-22T15:00:00Z", "not_after": "2026-12-22T15:05:00Z", "bridge_revision": 3,
			}))
		}},
		{name: "refused Pi request passes without receipt", mutate: func(t *testing.T, _, bridge string) {
			removeFile(t, filepath.Join(bridge, "receipts", ref+".json"))
			put(t, filepath.Join(bridge, "events", ref+".jsonl"), encoded(t, map[string]any{
				"protocol": "amq:pi-bridge:v1", "ref": ref, "event": "refused", "reason": "expired", "at": "2026-12-22T15:00:02Z",
			}))
		}},
		{name: "refused shutdown passes without receipt", mutate: func(t *testing.T, _, bridge string) {
			removeFile(t, filepath.Join(bridge, "receipts", ref+".json"))
			put(t, filepath.Join(bridge, "requests", ref+".json"), encoded(t, map[string]any{
				"protocol": "amq:pi-bridge:v1", "ref": ref, "kind": "shutdown", "session_generation": "closed-generation",
				"created_at": "2026-12-22T15:00:00Z", "not_after": "2026-12-22T15:05:00Z", "bridge_revision": 13,
			}))
			put(t, filepath.Join(bridge, "events", ref+".jsonl"), encoded(t, map[string]any{
				"protocol": "amq:pi-bridge:v1", "ref": ref, "event": "refused", "reason": "expired", "at": "2026-12-22T15:00:02Z",
			}))
		}},
		{name: "completed shutdown requires matching kind and generation", mutate: func(t *testing.T, _, bridge string) {
			removeFile(t, filepath.Join(bridge, "receipts", ref+".json"))
			put(t, filepath.Join(bridge, "requests", ref+".json"), encoded(t, map[string]any{
				"protocol": "amq:pi-bridge:v1", "ref": ref, "kind": "shutdown", "session_generation": "closed-generation",
				"created_at": "2026-12-22T15:00:00Z", "not_after": "2026-12-22T15:05:00Z", "bridge_revision": 13,
			}))
			put(t, filepath.Join(bridge, "events", ref+".jsonl"), encoded(t, map[string]any{
				"protocol": "amq:pi-bridge:v1", "ref": ref, "event": "completed", "kind": "shutdown", "session_generation": "closed-generation", "at": "2026-12-22T15:00:02Z",
			}))
		}},
		{name: "completed shutdown with mismatched generation refuses", mutate: func(t *testing.T, _, bridge string) {
			removeFile(t, filepath.Join(bridge, "receipts", ref+".json"))
			put(t, filepath.Join(bridge, "requests", ref+".json"), encoded(t, map[string]any{
				"protocol": "amq:pi-bridge:v1", "ref": ref, "kind": "shutdown", "session_generation": "closed-generation",
				"created_at": "2026-12-22T15:00:00Z", "not_after": "2026-12-22T15:05:00Z", "bridge_revision": 13,
			}))
			put(t, filepath.Join(bridge, "events", ref+".jsonl"), encoded(t, map[string]any{
				"protocol": "amq:pi-bridge:v1", "ref": ref, "event": "completed", "kind": "shutdown", "session_generation": "other-generation", "at": "2026-12-22T15:00:02Z",
			}))
		}, want: "does not match its request"},
		{name: "live granted guard refuses", mutate: func(t *testing.T, _, bridge string) {
			holder, err := launch.HolderOf(os.Getpid())
			mustOK(t, err)
			started, err := launch.ProcessStartTime(holder)
			mustOK(t, err)
			put(t, filepath.Join(bridge, "granted-guard."+strconv.Itoa(os.Getpid())+".json"), encoded(t, map[string]any{"pid": os.Getpid(), "started": float64(started.UnixNano()) / 1e9}))
		}, want: "granted guard process"},
		{name: "live guard after exec with older kernel start refuses", mutate: func(t *testing.T, _, bridge string) {
			holder, err := launch.HolderOf(os.Getpid())
			mustOK(t, err)
			started, err := launch.ProcessStartTime(holder)
			mustOK(t, err)
			put(t, filepath.Join(bridge, "granted-guard."+strconv.Itoa(os.Getpid())+".json"), encoded(t, map[string]any{"pid": os.Getpid(), "started": float64(started.Add(time.Minute).UnixNano()) / 1e9}))
		}, want: "granted guard process"},
		{name: "reused granted guard pid passes", mutate: func(t *testing.T, _, bridge string) {
			holder, err := launch.HolderOf(os.Getpid())
			mustOK(t, err)
			started, err := launch.ProcessStartTime(holder)
			mustOK(t, err)
			put(t, filepath.Join(bridge, "granted-guard."+strconv.Itoa(os.Getpid())+".json"), encoded(t, map[string]any{"pid": os.Getpid(), "started": float64(started.Add(-time.Minute).UnixNano()) / 1e9}))
		}},
		{name: "stopped granted guard passes", mutate: func(t *testing.T, _, bridge string) {
			put(t, filepath.Join(bridge, "granted-guard.2147483647.json"), encoded(t, map[string]any{"pid": pid, "started": 1}))
		}},
		{name: "shutdown without completion kind passes", mutate: func(t *testing.T, _, bridge string) {
			put(t, filepath.Join(bridge, "requests", ref+".json"), encoded(t, map[string]any{
				"protocol": "amq:pi-bridge:v1", "ref": ref, "kind": "shutdown", "session_generation": "closed-generation",
				"created_at": "2026-12-22T15:00:00Z", "not_after": "2026-12-22T15:05:00Z", "bridge_revision": 13,
			}))
			put(t, filepath.Join(bridge, "events", ref+".jsonl"), encoded(t, map[string]any{
				"protocol": "amq:pi-bridge:v1", "ref": ref, "event": "failed", "at": "2026-12-22T15:00:02Z",
			}))
		}},
		{name: "terminal event for a different ref refuses", mutate: func(t *testing.T, _, bridge string) {
			put(t, filepath.Join(bridge, "events", ref+".jsonl"), encoded(t, map[string]any{
				"protocol": "amq:pi-bridge:v1", "ref": "different", "event": "completed", "at": "2026-12-22T15:00:02Z",
			}))
		}, want: "event ref"},
		{name: "oversized retained event log refuses", mutate: func(t *testing.T, _, bridge string) {
			put(t, filepath.Join(bridge, "events", ref+".jsonl"), []byte(strings.Repeat("x", 64*1024*1024+1)))
		}, want: "exceeds"},
		{name: "oversized request refuses", mutate: func(t *testing.T, _, bridge string) {
			put(t, filepath.Join(bridge, "requests", ref+".json"), []byte(strings.Repeat("x", 7*256*1024)))
		}, want: "exceeds"},
		{name: "unknown Pi record refuses", mutate: func(t *testing.T, _, bridge string) {
			put(t, filepath.Join(bridge, "unexpected.json"), []byte(`{}`))
		}, want: "unexpected pi bridge file"},
		{name: "malformed Pi terminal evidence refuses", mutate: func(t *testing.T, _, bridge string) {
			put(t, filepath.Join(bridge, "events", ref+".jsonl"), []byte("not-json\n"))
		}, want: "invalid character"},
	} {
		t.Run(test.name, func(t *testing.T) {
			base, _ := slot(t, func(root string) {
				mustOK(t, fsq.EnsureRootDirs(filepath.Join(root, session)))
				mustOK(t, fsq.EnsureAgentDirs(filepath.Join(root, session), seat))
				writeClosedManagedSeat(t, filepath.Join(root, session), nonce, pid)
				bridge := filepath.Join(root, session, "agents", seat, "extensions/pi-bridge")
				writeClosedPiSeat(t, bridge)
				msg, err := (format.Message{Header: format.Header{ID: "x", From: seat, To: []string{"user"}, Thread: "test"}, Body: "inert"}).Marshal()
				mustOK(t, err)
				put(t, filepath.Join(root, session, "agents", seat, "outbox/sent/x.md"), msg)
			})
			if test.mutate != nil {
				test.mutate(t, filepath.Join(base, session), filepath.Join(base, session, "agents", seat, "extensions/pi-bridge"))
			}
			identity, err := fsq.SnapshotDeliveryRoot(base)
			mustOK(t, err)
			root, err := fsq.OpenDeliveryRoot(base, identity)
			mustOK(t, err)
			manifest, err := familyManifest(root, zapgate.Marker{}, false)
			_ = root.Close()
			if test.want == "" {
				mustOK(t, err)
				if len(manifest.Entries) == 0 {
					t.Fatalf("closed residue stopped admission: %+v", manifest)
				}
				for _, file := range manifest.Entries {
					if strings.Contains(file.Path, "launch/") || strings.Contains(file.Path, "pi-bridge/") {
						t.Fatalf("host-local residue selected for travel: %s", file.Path)
					}
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("refusal = %v, want %q", err, test.want)
			}
		})
	}
}

func mutateExecutionTicket(t *testing.T, root string, mutate func(*launch.ExecutionTicket)) {
	t.Helper()
	path := filepath.Join(root, "meta/launch/executions/sleeper.json")
	data, err := os.ReadFile(path)
	mustOK(t, err)
	var ticket launch.ExecutionTicket
	mustOK(t, json.Unmarshal(data, &ticket))
	mutate(&ticket)
	mustOK(t, ticket.Validate())
	put(t, path, encoded(t, ticket))
}

func writeCloseRecoveryAttempt(ticket *launch.ExecutionTicket) {
	previous := closeRecoveryProcess("4b08bd60-1c59-49da-b503-df6ebf48e7b6")
	ticket.RecoveryAttempt = &launch.TmuxSeatAttempt{
		PreviousGeneration: "4b08bd60-1c59-49da-b503-df6ebf48e7b6", Previous: previous,
		ExitedAt: "123", Authority: "sha256:" + strings.Repeat("a", 64), Neighbors: map[string]string{},
	}
	ticket.RecoverExitedSeat = true
}

func closeRecoveryProcess(nonce string) launch.TmuxSeatProcess {
	holder := launch.LocalHolder(2147483647, "1797951886.187274000", "closed-boot")
	return launch.TmuxSeatProcess{Session: "$1", Window: "@1", Pane: "%1", LayoutNonce: nonce, Server: holder, PaneProcess: holder, Exec: holder}
}

func removeFile(t *testing.T, path string) {
	t.Helper()
	mustOK(t, os.Remove(path))
}

func removeDir(t *testing.T, path string) {
	t.Helper()
	mustOK(t, os.RemoveAll(path))
}

func writeClosedManagedSeat(t *testing.T, root, nonce string, pid int) {
	t.Helper()
	identity, err := fsq.SnapshotDeliveryRoot(root)
	mustOK(t, err)
	dir, err := fsq.OpenDeliveryRoot(root, identity)
	mustOK(t, err)
	defer func() { _ = dir.Close() }()
	// This is the real Pi close fixture, with its root-bound ticket regenerated
	// for this temporary root by the owner package.
	conversation := []byte(`{"version":1,"handle":"sleeper","state":"ready","identity":{"provider":"pi","id":"fc3b5b69-2957-8b7b-8916-a903dd849b3f"},"provider_version":"1.2.0","launch_nonce":"` + nonce + `","execution_evidence":{"backend":"tmux","profile":"tmux/darwin/v1","outcome":"created","launch_nonce":"` + nonce + `","conversation_id":"fc3b5b69-2957-8b7b-8916-a903dd849b3f"}}`)
	put(t, filepath.Join(root, "meta/launch/conversations/sleeper.json"), conversation)
	executable, err := os.Executable()
	mustOK(t, err)
	ticket, err := launch.NewExecutionTicket(launch.ExecutionTicketRequest{
		Handle: "sleeper", LaunchNonce: nonce, Mode: launch.AdapterModeMint,
		Provider: "pi", ProviderVersion: "1.2.0", ConversationID: "fc3b5b69-2957-8b7b-8916-a903dd849b3f",
		Backend: "tmux", Profile: "tmux/darwin/v1", ProjectRoot: filepath.Dir(filepath.Dir(root)),
		SessionRoot: root, Cwd: filepath.Dir(filepath.Dir(root)), ProviderExecutable: executable, AMQExecutable: executable,
		TargetArgv: []string{executable}, State: launch.ExecutionAcknowledged, Reason: "child_spawn_acknowledged",
	})
	mustOK(t, err)
	ticket.ExecutionProcess = func() *launch.HolderIdentity {
		holder := launch.LocalHolder(pid, "1797951886.187274000", "")
		return &holder
	}()
	put(t, filepath.Join(root, "meta/launch/executions/sleeper.json"), encoded(t, ticket))
	put(t, filepath.Join(root, "meta/launch/handles/sleeper.lock"), nil)
	put(t, filepath.Join(root, "meta/launch/lease.lock"), nil)
	put(t, filepath.Join(root, "meta/launch/last-close.json"), []byte(`{"version":1,"generation":"`+nonce+`","closed_at":"2026-12-22T15:04:59.996126Z"}`))
}

func writeClosedPiSeat(t *testing.T, bridge string) {
	t.Helper()
	ref := protocol.EncodeRef("host", "target", "8ec81118-f987-4db9-8c76-4a30c49a3d33")
	for _, kind := range []string{"requests", "receipts", "events"} {
		mustOK(t, os.MkdirAll(filepath.Join(bridge, kind), 0o700))
	}
	request := map[string]any{"protocol": "amq:pi-bridge:v1", "ref": ref, "text": "terminal fixture", "deliver_as": "followUp", "not_after": "2026-12-22T15:05:00Z", "created_at": "2026-12-22T15:00:00Z", "bridge_revision": 13, "epoch_hint": "closed-generation"}
	receipt := map[string]any{"protocol": "amq:pi-bridge:v1", "ref": ref, "session_generation": "closed-generation", "delivered_at": "2026-12-22T15:00:01Z", "pid": 2147483647}
	started := map[string]any{"protocol": "amq:pi-bridge:v1", "ref": ref, "event": "started", "at": "2026-12-22T15:00:01Z"}
	event := map[string]any{"protocol": "amq:pi-bridge:v1", "ref": ref, "event": "completed", "at": "2026-12-22T15:00:02Z"}
	for kind, record := range map[string]any{"requests": request, "receipts": receipt} {
		put(t, filepath.Join(bridge, kind, ref+".json"), encoded(t, record))
	}
	events := append(encoded(t, started), '\n')
	events = append(events, encoded(t, event)...)
	put(t, filepath.Join(bridge, "events", ref+".jsonl"), append(events, '\n'))
	attempt := "doorbell-0123456789abcdef-1"
	put(t, filepath.Join(bridge, "doorbell", attempt+".json"), []byte(`{"protocol":"amq:pi-bridge:v1","op":"doorbell"}`))
	put(t, filepath.Join(bridge, "doorbell", attempt+".cohort.json"), []byte(`{"protocol":"amq:pi-bridge:v1","message_ids":["x"]}`))
	put(t, filepath.Join(bridge, "urgent-steer", "0123456789abcdef", "0123456789abcdef.result.json"), []byte(`{"protocol":"amq:pi-bridge:v1"}`))
	put(t, filepath.Join(bridge, "gate-dialogs", "01234567-89ab-cdef-0123-456789abcdef.json"), []byte(`{"schema":1}`))
	put(t, filepath.Join(bridge, "bridge.liveness"), encoded(t, map[string]any{
		"protocol": "amq:pi-bridge:v1", "bridge_revision": 13, "live": false, "pid": 2147483647,
		"process_start": "1797951886.187274000", "session_generation": "closed-generation", "at": time.Now().UTC().Format(time.RFC3339Nano),
	}))
	put(t, filepath.Join(bridge, "activity/session-one.jsonl"), []byte(`{"protocol":"amq:pi-bridge:v1","at":"2026-12-22T15:00:02Z","kind":"settled","session":"session-one"}`+"\n"))
}
