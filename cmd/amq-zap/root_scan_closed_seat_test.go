//go:build darwin || linux

package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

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
		pid     = 72975 // The scratch seat used for this fixture has exited.
	)
	ref := protocol.EncodeRef("host", "target", nonce)
	for _, test := range []struct {
		name   string
		mutate func(*testing.T, string, string)
		want   string
	}{
		{name: "closed used seat passes"},
		{name: "active binding refuses", mutate: func(t *testing.T, root, _ string) {
			put(t, filepath.Join(root, "meta/launch/binding.json"), []byte(`{}`))
		}, want: "amq launch close --session demo"},
		{name: "launch journal refuses", mutate: func(t *testing.T, root, _ string) {
			put(t, filepath.Join(root, "meta/launch/journal.json"), []byte(`{}`))
		}, want: "journal.json"},
		{name: "malformed conversation refuses", mutate: func(t *testing.T, root, _ string) {
			put(t, filepath.Join(root, "meta/launch/conversations/sleeper.json"), []byte(`{}`))
		}, want: "conversations/sleeper.json"},
		{name: "malformed close record refuses", mutate: func(t *testing.T, root, _ string) {
			put(t, filepath.Join(root, "meta/launch/last-close.json"), []byte(`{}`))
		}, want: "last-close"},
		{name: "spawn attempted alone is not pending", mutate: func(t *testing.T, root, _ string) {
			path := filepath.Join(root, "meta/launch/executions/sleeper.json")
			data, err := os.ReadFile(path)
			mustOK(t, err)
			var ticket map[string]any
			mustOK(t, json.Unmarshal(data, &ticket))
			ticket["state"] = "spawn_attempted"
			delete(ticket, "execution_process")
			put(t, path, encoded(t, ticket))
		}},
		{name: "unfinished recovery refuses", mutate: func(t *testing.T, root, _ string) {
			path := filepath.Join(root, "meta/launch/executions/sleeper.json")
			data, err := os.ReadFile(path)
			mustOK(t, err)
			var ticket launch.ExecutionTicket
			mustOK(t, json.Unmarshal(data, &ticket))
			ticket.RecoveryAttempt = &launch.TmuxSeatAttempt{PreviousGeneration: nonce}
			put(t, path, encoded(t, ticket))
		}, want: "recovery"},
		{name: "open Pi request refuses", mutate: func(t *testing.T, _, bridge string) {
			mustOK(t, os.Remove(filepath.Join(bridge, "events", ref+".jsonl")))
		}, want: "has no terminal event"},
		{name: "live Pi process refuses", mutate: func(t *testing.T, _, bridge string) {
			put(t, filepath.Join(bridge, "bridge.liveness"), []byte(`{"protocol":"amq:pi-bridge:v1","bridge_revision":13,"live":true,"pid":`+strconv.Itoa(os.Getpid())+`,"session_generation":"closed-generation"}`))
		}, want: "not proven stopped"},
		{name: "unknown Pi record refuses", mutate: func(t *testing.T, _, bridge string) {
			put(t, filepath.Join(bridge, "unexpected.json"), []byte(`{}`))
		}, want: "unexpected pi bridge file"},
		{name: "malformed Pi terminal evidence refuses", mutate: func(t *testing.T, _, bridge string) {
			put(t, filepath.Join(bridge, "events", ref+".jsonl"), []byte("not-json\n"))
		}, want: "has no terminal event"},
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
			if err == nil || !strings.Contains(err.Error(), test.want) || !strings.Contains(err.Error(), seat) && !strings.Contains(err.Error(), "launch") {
				t.Fatalf("refusal = %v, want %q and seat/launch context", err, test.want)
			}
		})
	}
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
	ticket.ExecutionProcess = &launch.HolderIdentity{PID: pid, ProcessStart: "1797951886.187274000"}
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
	request := map[string]any{"ref": ref, "text": "terminal fixture", "deliver_as": "followUp", "not_after": "2026-12-22T15:05:00Z", "created_at": "2026-12-22T15:00:00Z", "bridge_revision": 13, "epoch_hint": "closed-generation"}
	receipt := map[string]any{"protocol": "amq:pi-bridge:v1", "ref": ref, "session_generation": "closed-generation", "delivered_at": "2026-12-22T15:00:01Z", "pid": 72975}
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
	put(t, filepath.Join(bridge, "urgent-steer", "0123456789abcdef", "0123456789abcdef.json"), []byte(`{"protocol":"amq:pi-bridge:v1"}`))
	put(t, filepath.Join(bridge, "gate-dialogs", "01234567-89ab-cdef-0123-456789abcdef.json"), []byte(`{"schema":1}`))
	put(t, filepath.Join(bridge, "bridge.liveness"), []byte(`{"protocol":"amq:pi-bridge:v1","bridge_revision":13,"live":false,"pid":72975,"process_start":"1797951886.187274000","session_generation":"closed-generation"}`))
	put(t, filepath.Join(bridge, "activity/session-one.jsonl"), []byte(`{"protocol":"amq:pi-bridge:v1","at":"2026-12-22T15:00:02Z","kind":"settled","session":"session-one"}`+"\n"))
}
