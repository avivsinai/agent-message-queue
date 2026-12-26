package mailboxsetup

import (
	"bufio"
	"crypto/sha1" //nolint:gosec // RFC 6455 WebSocket handshake
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/amqhome"
	"github.com/avivsinai/agent-message-queue/internal/config"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/harness"
	"github.com/avivsinai/agent-message-queue/internal/harnessidentity"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/remote/binding"
	"github.com/avivsinai/agent-message-queue/internal/remote/bodykey"
	"github.com/avivsinai/agent-message-queue/internal/remote/machinecred"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
)

func enrollTestMachineGrantAt(t *testing.T, home string, expiresAt time.Time) string {
	t.Helper()
	amqHome := amqhome.Under(home)
	if err := os.MkdirAll(amqHome, 0o700); err != nil {
		t.Fatal(err)
	}
	pub, err := machinecred.Mint(amqHome)
	if err != nil {
		t.Fatal(err)
	}
	var owner [32]byte
	owner[31] = 7
	tag, err := bodykey.SignAuthTag(owner, pub, bodykey.MachineConditions(expiresAt.Unix()))
	if err != nil {
		t.Fatal(err)
	}
	grant, err := machinecred.EncodeGrant(pub, "wss://relay.example", *tag)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := machinecred.Enroll(amqHome, grant); err != nil {
		t.Fatal(err)
	}
	return pub
}

func enrollTestMachineGrant(t *testing.T, home string) {
	t.Helper()
	enrollTestMachineGrantAt(t, home, time.Now().Add(time.Hour))
}

func staleHolderForTest(live launch.HolderIdentity) launch.HolderIdentity {
	stale := live
	stale.BootID = "00000000-0000-4000-8000-000000000000"
	if live.BootID == stale.BootID {
		stale.BootID = "11111111-1111-4111-8111-111111111111"
	}
	return stale
}

func startFakeAppServer(t *testing.T, loaded []string) string {
	t.Helper()
	// Keep unix socket path short for macOS 104-byte sun_path limit.
	sockDir, err := os.MkdirTemp("", "amq-codex-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	sock := filepath.Join(sockDir, "app.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go serveFakeAppServerWS(conn, loaded)
		}
	}()
	return sock
}

func serveFakeAppServerWS(c net.Conn, loaded []string) {
	defer func() { _ = c.Close() }()
	br := bufio.NewReader(c)
	req, err := http.ReadRequest(br)
	if err != nil {
		return
	}
	sum := sha1.Sum([]byte(req.Header.Get("Sec-WebSocket-Key") + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11")) //nolint:gosec // RFC 6455
	resp := "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n" +
		"Sec-WebSocket-Accept: " + base64.StdEncoding.EncodeToString(sum[:]) + "\r\n\r\n"
	if _, err := io.WriteString(c, resp); err != nil {
		return
	}
	for {
		var hdr [2]byte
		if _, err := io.ReadFull(br, hdr[:]); err != nil {
			return
		}
		n := int(hdr[1] & 0x7f)
		if n == 126 {
			var ext [2]byte
			if _, err := io.ReadFull(br, ext[:]); err != nil {
				return
			}
			n = int(binary.BigEndian.Uint16(ext[:]))
		}
		var mask [4]byte
		if hdr[1]&0x80 != 0 {
			if _, err := io.ReadFull(br, mask[:]); err != nil {
				return
			}
		}
		payload := make([]byte, n)
		if _, err := io.ReadFull(br, payload); err != nil {
			return
		}
		if hdr[1]&0x80 != 0 {
			for i := range payload {
				payload[i] ^= mask[i%4]
			}
		}
		var rpc struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		if json.Unmarshal(payload, &rpc) != nil || len(rpc.ID) == 0 {
			continue
		}
		var result any = map[string]any{"userAgent": "fake"}
		if rpc.Method == "thread/loaded/list" {
			result = map[string]any{"data": loaded}
		}
		body, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": rpc.ID, "result": result})
		frame := []byte{0x81}
		if len(body) < 126 {
			frame = append(frame, byte(len(body)))
		} else {
			frame = append(frame, 126, byte(len(body)>>8), byte(len(body)))
		}
		frame = append(frame, body...)
		if _, err := c.Write(frame); err != nil {
			return
		}
	}
}

func setupMailboxSetupFixture(t *testing.T) (*fsq.DeliveryRoot, string, launch.HolderIdentity) {
	t.Helper()
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv(binding.EnvPath, filepath.Join(home, ".amq", "remote", "binding.json"))
	root := filepath.Join(home, "queue")
	if err := fsq.EnsureRootDirs(root); err != nil {
		t.Fatal(err)
	}
	for _, handle := range []string{"agent", "agent-two"} {
		if err := fsq.EnsureAgentDirs(root, handle); err != nil {
			t.Fatal(err)
		}
	}
	if err := config.WriteConfig(filepath.Join(root, "meta", "config.json"), config.Config{Version: 1, Agents: []string{"agent", "agent-two"}}, false); err != nil {
		t.Fatal(err)
	}
	enrollTestMachineGrant(t, home)
	identity, err := fsq.SnapshotDeliveryRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	deliveryRoot, err := fsq.OpenDeliveryRoot(root, identity)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = deliveryRoot.Close() })
	holder, err := launch.HolderOf(os.Getpid())
	if err != nil {
		if runtime.GOOS == "darwin" || runtime.GOOS == "linux" {
			t.Fatal(err)
		}
		t.Skip("no process identity on this platform")
	}
	return deliveryRoot, root, holder
}

// Phone linking trusts the ticket holder, not a doorbell-only coop-exec fallback.
func TestResolveSeatHolderRejectsStaleTicketHolderWithLiveCurrentCoopExec(t *testing.T) {
	deliveryRoot, root, live := setupMailboxSetupFixture(t)
	stale := staleHolderForTest(live)
	executable := filepath.Join(t.TempDir(), "tool")
	if err := os.WriteFile(executable, []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	const nonce = "11111111-1111-4111-8111-111111111111"
	lease, err := launch.AcquireLease(deliveryRoot, nonce)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = lease.Release() })
	if err := lease.LockHandles("agent"); err != nil {
		t.Fatal(err)
	}
	ticket, err := launch.NewExecutionTicket(launch.ExecutionTicketRequest{
		Handle: "agent", LaunchNonce: nonce,
		Mode: launch.AdapterModeMint, Provider: launch.ClaudeProvider, Backend: launch.LauncherTMux, Profile: "default",
		ProjectRoot: root, SessionRoot: root, Cwd: root,
		ProviderExecutable: executable, AMQExecutable: executable, TargetArgv: []string{executable},
		State: launch.ExecutionPending,
	})
	if err != nil {
		t.Fatal(err)
	}
	ticket.RecoverExitedSeat = true
	ticket.TmuxPane = &launch.TmuxSeatProcess{
		Session: "$1", Window: "@1", Pane: "%1", LayoutNonce: nonce,
		Server: live, PaneProcess: live, Exec: live,
	}
	if err := launch.WriteExecutionTicket(deliveryRoot, lease, ticket); err != nil {
		t.Fatal(err)
	}
	if _, err := launch.CompareAndSwapExecutionTicket(deliveryRoot, lease, ticket.Handle, launch.ExecutionPending, launch.ExecutionSpawnAttempted, "spawn_attempted"); err != nil {
		t.Fatal(err)
	}
	ticket, err = launch.CompareAndSwapExecutionTicket(deliveryRoot, lease, ticket.Handle, launch.ExecutionSpawnAttempted, launch.ExecutionAcknowledged, "child_spawn_acknowledged")
	if err != nil {
		t.Fatal(err)
	}
	ticket.TmuxPane.Server = stale
	ticket.TmuxPane.PaneProcess = stale
	ticket.TmuxPane.Exec = stale
	ticket.ExecutionProcess = &stale
	if err := launch.WriteExecutionTicket(deliveryRoot, lease, ticket); err != nil {
		t.Fatal(err)
	}
	startUnix, err := launch.ProcessStartUnix(live)
	if err != nil {
		t.Fatal(err)
	}
	baseRoot := filepath.Dir(ticket.SessionRoot)
	baseRootID, err := fsq.StableTreeIdentity(baseRoot)
	if err != nil {
		t.Fatal(err)
	}
	if err := harnessidentity.ExecPublish(harnessidentity.ExecRecord{
		Harness: ticket.Provider, Holder: live, StartUnix: startUnix,
		Root: ticket.SessionRoot, BaseRoot: baseRoot, Session: "collab", Me: ticket.Handle,
		RootID: ticket.SessionIdentity, BaseRootID: baseRootID,
	}); err != nil {
		t.Fatal(err)
	}
	if holder, err := resolveSeatHolder(deliveryRoot, Seat{Handle: "agent"}); err == nil || err.Error() != "boot id mismatch" {
		t.Fatalf("resolveSeatHolder = %+v, %v; want boot id mismatch", holder, err)
	}
}

// Launch must take zap admission before updating the Buzz roster or phone bindings.
func TestLinkHonorsZapAdmission(t *testing.T) {
	for _, test := range []struct {
		name      string
		paused    bool
		wantState string
	}{
		{name: "open slot links", wantState: StateLinked},
		{name: "paused slot refuses all phone writes", paused: true, wantState: StateUnavailable},
	} {
		t.Run(test.name, func(t *testing.T) {
			deliveryRoot, root, holder := setupMailboxSetupFixture(t)
			if err := zapgate.SlotAdd(root, t.TempDir(), "e", "i"); err != nil {
				t.Fatal(err)
			}
			if test.paused {
				if err := zapgate.Pause(root); err != nil {
					t.Fatal(err)
				}
			}

			links := Link(deliveryRoot, []Seat{{Handle: "agent", Holder: holder}, {Handle: "agent-two", Holder: holder}})
			for _, handle := range []string{"agent", "agent-two"} {
				if links[handle].State != test.wantState {
					t.Fatalf("link %s = %+v, want %s", handle, links[handle], test.wantState)
				}
			}
			roster, err := config.LoadConfig(filepath.Join(root, "meta", "config.json"))
			if test.paused {
				if err != nil || len(roster.Agents) != 2 || roster.Agents[0] != "agent" || roster.Agents[1] != "agent-two" {
					t.Fatalf("roster changed: %+v, %v", roster, err)
				}
			} else if err != nil || len(roster.Agents) != 3 || roster.Agents[2] != "buzz" {
				t.Fatalf("Buzz was not registered with admission: %+v, %v", roster, err)
			}
			all, err := binding.List()
			wantBindings := 2
			if test.paused {
				wantBindings = 0
			}
			if err != nil || len(all) != wantBindings {
				t.Fatalf("bindings = %+v, %v; want %d", all, err, wantBindings)
			}
		})
	}
}

func TestConfiguredStates(t *testing.T) {
	for _, tc := range []struct {
		name        string
		setup       func(t *testing.T, home string)
		wantOK      bool
		wantErrText string
		wantState   string
	}{
		{
			name:   "no_key",
			setup:  func(t *testing.T, home string) {},
			wantOK: false,
		},
		{
			name: "one_key_without_grant",
			setup: func(t *testing.T, home string) {
				amqHome := amqhome.Under(home)
				if err := os.MkdirAll(amqHome, 0o700); err != nil {
					t.Fatal(err)
				}
				if _, err := machinecred.Mint(amqHome); err != nil {
					t.Fatal(err)
				}
			},
			wantOK: false,
		},
		{
			name: "one_valid_key_and_grant",
			setup: func(t *testing.T, home string) {
				enrollTestMachineGrant(t, home)
			},
			wantOK:    true,
			wantState: StateLinked,
		},
		{
			name: "more_than_one_key",
			setup: func(t *testing.T, home string) {
				enrollTestMachineGrant(t, home)
				if _, err := machinecred.Mint(amqhome.Under(home)); err != nil {
					t.Fatal(err)
				}
			},
			wantErrText: "machine agent keys under",
			wantState:   StateUnavailable,
		},
		{
			name: "grant_outside_window",
			setup: func(t *testing.T, home string) {
				enrollTestMachineGrantAt(t, home, time.Now().Add(-time.Hour))
			},
			wantErrText: "the owner's grant ended",
			wantState:   StateUnavailable,
		},
		{
			name: "key_or_grant_does_not_load",
			setup: func(t *testing.T, home string) {
				pub := enrollTestMachineGrantAt(t, home, time.Now().Add(time.Hour))
				grantPath := filepath.Join(amqhome.Under(home), "remote", "machine", pub, "grant.json")
				if err := os.WriteFile(grantPath, []byte("{corrupt"), 0o600); err != nil {
					t.Fatal(err)
				}
			},
			wantErrText: "its enrolled grant does not load",
			wantState:   StateUnavailable,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv("HOME", home)
			t.Setenv(binding.EnvPath, filepath.Join(home, ".amq", "remote", "binding.json"))
			tc.setup(t, home)

			got, err := Configured()
			if tc.wantErrText != "" {
				if got || err == nil || !strings.Contains(err.Error(), tc.wantErrText) {
					t.Fatalf("Configured() = %t, %v; want false and error containing %q", got, err, tc.wantErrText)
				}
			} else if err != nil || got != tc.wantOK {
				t.Fatalf("Configured() = %t, %v; want %t, nil", got, err, tc.wantOK)
			}

			root := filepath.Join(home, "queue")
			if err := fsq.EnsureRootDirs(root); err != nil {
				t.Fatal(err)
			}
			if err := fsq.EnsureAgentDirs(root, "agent"); err != nil {
				t.Fatal(err)
			}
			id, err := fsq.SnapshotDeliveryRoot(root)
			if err != nil {
				t.Fatal(err)
			}
			dr, err := fsq.OpenDeliveryRoot(root, id)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = dr.Close() }()
			holder, err := launch.HolderOf(os.Getpid())
			if err != nil {
				t.Skip("no process identity on this platform")
			}

			links := Link(dr, []Seat{{Handle: "agent", Holder: holder}})
			if tc.wantState == "" {
				if links != nil {
					t.Fatalf("Link() = %+v, want nil", links)
				}
			} else {
				if links["agent"].State != tc.wantState {
					t.Fatalf("Link()[agent] = %+v, want %s", links["agent"], tc.wantState)
				}
				if tc.wantErrText != "" && !strings.Contains(links["agent"].Reason, tc.wantErrText) {
					t.Fatalf("Link()[agent].Reason = %q, want substring %q", links["agent"].Reason, tc.wantErrText)
				}
			}
			all, err := binding.List()
			wantBindings := 0
			if tc.wantState == StateLinked {
				wantBindings = 1
			}
			if err != nil || len(all) != wantBindings {
				t.Fatalf("bindings = %+v, %v; want %d", all, err, wantBindings)
			}
		})
	}
}

func TestLinkSeatLifecycleRules(t *testing.T) {
	t.Run("ensure_buzz_failure_writes_no_binding", func(t *testing.T) {
		deliveryRoot, root, holder := setupMailboxSetupFixture(t)
		if err := os.WriteFile(filepath.Join(root, "meta", "config.json"), []byte("{not-json"), 0o600); err != nil {
			t.Fatal(err)
		}
		links := Link(deliveryRoot, []Seat{{Handle: "agent", Holder: holder}})
		if links["agent"].State != StateUnavailable {
			t.Fatalf("Link()[agent] = %+v, want unavailable", links["agent"])
		}
		all, err := binding.List()
		if err != nil || len(all) != 0 {
			t.Fatalf("EnsureBuzz failure still wrote bindings: %+v, %v", all, err)
		}
	})

	t.Run("unproven_holder_reports_unavailable_and_keeps_ended_tombstone", func(t *testing.T) {
		deliveryRoot, root, _ := setupMailboxSetupFixture(t)
		ended := NewBinding(root, "agent")
		ended.Name = "agent-ended"
		if err := binding.WriteNamed(ended); err != nil {
			t.Fatal(err)
		}
		if removed, err := binding.Retire(binding.RemovedEnded, ended.Same); err != nil || len(removed) != 1 {
			t.Fatalf("retire ended = %v, %v", removed, err)
		}
		links := Link(deliveryRoot, []Seat{{Handle: "agent", Harness: harness.Claude, HarnessSession: "s1"}})
		got := links["agent"]
		if got.State != StateUnavailable || !strings.Contains(got.Reason, "amq-remote attach --self") {
			t.Fatalf("link = %+v, want unavailable with attach --self remedy", got)
		}
		if all, err := binding.List(); err != nil || len(all) != 0 {
			t.Fatalf("unproven holder wrote binding: %+v, %v", all, err)
		}
		tombs, err := binding.Tombstones()
		if err != nil || len(tombs) != 1 || tombs[0].Name != ended.Name || tombs[0].Removed != binding.RemovedEnded {
			t.Fatalf("ended tombstone not preserved: %+v, %v", tombs, err)
		}
	})

	t.Run("live_binding_kept_across_clear_and_fresh", func(t *testing.T) {
		deliveryRoot, root, holder := setupMailboxSetupFixture(t)
		live := NewBinding(root, "agent")
		live.Name = "agent-live"
		live.Harness = harness.Claude
		live.HarnessSession = "session-after-clear"
		live.Holder = holder
		if err := binding.WriteNamed(live); err != nil {
			t.Fatal(err)
		}
		links := Link(deliveryRoot, []Seat{{
			Handle: "agent", Harness: harness.Claude, HarnessSession: "session-before-clear", Holder: holder, ReplaceExisting: true,
		}})
		if links["agent"].State != StateLinked || links["agent"].Name != live.Name {
			t.Fatalf("link = %+v, want kept live %q", links["agent"], live.Name)
		}
		got, err := binding.ReadNamed(live.Name)
		if err != nil || got.HarnessSession != "session-after-clear" {
			t.Fatalf("live binding was overwritten: %+v, %v", got, err)
		}
	})

	t.Run("codex_rollout_unknown_liveness_kept_and_holder_backfilled", func(t *testing.T) {
		deliveryRoot, root, holder := setupMailboxSetupFixture(t)
		const threadID = "019d7540-0000-7000-8000-000000000001"
		existing := NewBinding(root, "agent")
		existing.Name = "agent-codex"
		existing.Harness = harness.Codex
		existing.Transcript = "/tmp/sessions/2026/01/02/rollout-2026-01-02T03-04-05-" + threadID + ".jsonl"
		if err := binding.WriteNamed(existing); err != nil {
			t.Fatal(err)
		}
		links := Link(deliveryRoot, []Seat{{Handle: "agent", Harness: harness.Codex, HarnessSession: threadID, Cwd: root, Holder: holder}})
		if links["agent"].State != StateLinked || links["agent"].Name != existing.Name {
			t.Fatalf("link = %+v, want kept codex binding %q", links["agent"], existing.Name)
		}
		got, err := binding.ReadNamed(existing.Name)
		if err != nil || got.Transcript != existing.Transcript || got.Holder != holder || got.HarnessSession != threadID || got.Cwd != root {
			t.Fatalf("codex rollout binding = %+v, %v; want preserved transcript with backfilled holder/session/cwd", got, err)
		}
	})

	t.Run("dead_holder_replaced_under_same_name_preserving_transcript", func(t *testing.T) {
		deliveryRoot, root, holder := setupMailboxSetupFixture(t)
		stale := NewBinding(root, "agent")
		stale.Name = "agent-restarted"
		stale.Harness = harness.Claude
		stale.HarnessSession = "session-1"
		stale.Transcript = "/cfg/projects/p/session-1.jsonl"
		stale.ConfigDir = "/cfg"
		stale.Holder = staleHolderForTest(holder)
		if state, why := stale.Liveness(); state != binding.Ended {
			t.Fatalf("stale fixture liveness = %s (%s), want ended", state, why)
		}
		if err := binding.WriteNamed(stale); err != nil {
			t.Fatal(err)
		}
		links := Link(deliveryRoot, []Seat{{Handle: "agent", Harness: harness.Claude, HarnessSession: "session-1", Holder: holder}})
		if links["agent"].State != StateLinked || links["agent"].Name != stale.Name {
			t.Fatalf("link = %+v, want replaced under %q", links["agent"], stale.Name)
		}
		got, err := binding.ReadNamed(stale.Name)
		if err != nil || got.Holder != holder || got.Transcript != stale.Transcript || got.ConfigDir != stale.ConfigDir {
			t.Fatalf("dead holder replacement = %+v, %v; want holder %+v and preserved transcript/config", got, err, holder)
		}
	})

	t.Run("ended_tombstone_preserves_transcript_on_same_conversation_relink", func(t *testing.T) {
		deliveryRoot, root, holder := setupMailboxSetupFixture(t)
		prior := NewBinding(root, "agent")
		prior.Name = "agent-prior"
		prior.Harness = harness.Claude
		prior.HarnessSession = "session-resume"
		prior.Transcript = "/cfg/projects/p/session-resume.jsonl"
		prior.ConfigDir = "/cfg"
		if err := binding.WriteNamed(prior); err != nil {
			t.Fatal(err)
		}
		if removed, err := binding.Retire(binding.RemovedEnded, prior.Same); err != nil || len(removed) != 1 {
			t.Fatalf("retire ended = %v, %v", removed, err)
		}
		links := Link(deliveryRoot, []Seat{{Handle: "agent", Harness: harness.Claude, HarnessSession: "session-resume", Holder: holder}})
		if links["agent"].State != StateLinked || links["agent"].Name != prior.Name {
			t.Fatalf("link = %+v, want %q", links["agent"], prior.Name)
		}
		got, err := binding.ReadNamed(prior.Name)
		if err != nil || got.Transcript != prior.Transcript || got.ConfigDir != prior.ConfigDir {
			t.Fatalf("relinked binding = %+v, %v; want preserved transcript/config", got, err)
		}
	})

	t.Run("live_codex_app_server_kept_and_absent_replaced", func(t *testing.T) {
		deliveryRoot, root, holder := setupMailboxSetupFixture(t)
		liveSock := startFakeAppServer(t, []string{"thread-live"})
		liveBind := NewBinding(root, "agent")
		liveBind.Name = "agent-app-live"
		liveBind.Harness = harness.Codex
		liveBind.HarnessSession = "thread-live"
		liveBind.AppServer = binding.AppServerThread{Socket: liveSock, Thread: "thread-live", Daemon: holder}
		if err := binding.WriteNamed(liveBind); err != nil {
			t.Fatal(err)
		}
		links := Link(deliveryRoot, []Seat{{
			Handle: "agent", Harness: harness.Codex, HarnessSession: "thread-new", Holder: holder, ReplaceExisting: true,
		}})
		if links["agent"].State != StateLinked || links["agent"].Name != liveBind.Name {
			t.Fatalf("live app-server link = %+v, want kept %q", links["agent"], liveBind.Name)
		}
		got, err := binding.ReadNamed(liveBind.Name)
		if err != nil || got.AppServer.Thread != "thread-live" {
			t.Fatalf("live app-server binding was replaced: %+v, %v", got, err)
		}

		absentSock := startFakeAppServer(t, []string{"other-thread"})
		absentBind := NewBinding(root, "agent-two")
		absentBind.Name = "agent-app-ended"
		absentBind.Harness = harness.Codex
		absentBind.HarnessSession = "thread-gone"
		absentBind.AppServer = binding.AppServerThread{Socket: absentSock, Thread: "thread-gone", Daemon: holder}
		if err := binding.WriteNamed(absentBind); err != nil {
			t.Fatal(err)
		}
		links = Link(deliveryRoot, []Seat{{
			Handle: "agent-two", Harness: harness.Codex, HarnessSession: "thread-replacement", Holder: holder, ReplaceExisting: true,
		}})
		if links["agent-two"].State != StateLinked || links["agent-two"].Name != absentBind.Name {
			t.Fatalf("absent app-server link = %+v, want replaced %q", links["agent-two"], absentBind.Name)
		}
		got2, err := binding.ReadNamed(absentBind.Name)
		if err != nil || got2.HarnessSession != "thread-replacement" || got2.Holder != holder {
			t.Fatalf("absent app-server binding was not replaced: %+v, %v", got2, err)
		}
	})

	t.Run("attach_after_detach_wins_even_after_prune_ended", func(t *testing.T) {
		deliveryRoot, root, holder := setupMailboxSetupFixture(t)
		detached := NewBinding(root, "agent")
		detached.Name = "agent-old-detach"
		if err := binding.WriteNamed(detached); err != nil {
			t.Fatal(err)
		}
		if removed, err := binding.Retire(binding.RemovedDetached, detached.Same); err != nil || len(removed) != 1 {
			t.Fatalf("retire detached = %v, %v", removed, err)
		}
		named := NewBinding(root, "agent")
		named.Name = "agent-phone"
		named.Harness = harness.Claude
		named.HarnessSession = "session-a"
		named.Holder = staleHolderForTest(holder)
		if err := binding.WriteNamed(named); err != nil {
			t.Fatal(err)
		}
		if err := binding.SupersedeDetached(named); err != nil {
			t.Fatal(err)
		}
		if pruned, err := binding.PruneEnded(binding.Binding.Liveness); err != nil || len(pruned) != 1 {
			t.Fatalf("PruneEnded = %v, %v", pruned, err)
		}
		links := Link(deliveryRoot, []Seat{{
			Handle: "agent", Harness: harness.Claude, HarnessSession: "session-b", Holder: holder, ReplaceExisting: true,
		}})
		if links["agent"].State != StateLinked || links["agent"].Name != named.Name {
			t.Fatalf("older detach won after explicit attach and prune: %+v", links["agent"])
		}
	})
}
