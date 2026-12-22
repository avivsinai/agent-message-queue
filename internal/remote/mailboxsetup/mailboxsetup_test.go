package mailboxsetup

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/config"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/harness"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/remote/binding"
	"github.com/avivsinai/agent-message-queue/internal/remote/bodykey"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
)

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
	machineDir := filepath.Join(home, ".amq", "remote", "machine", "pending")
	key, err := bodykey.Mint(machineDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(machineDir, filepath.Join(filepath.Dir(machineDir), key.PublicKeyHex())); err != nil {
		t.Fatal(err)
	}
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
		t.Skip("no process identity on this platform")
	}
	return deliveryRoot, root, holder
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

func TestLinkSeatLifecycleRules(t *testing.T) {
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

	t.Run("codex_rollout_unknown_liveness_kept", func(t *testing.T) {
		deliveryRoot, root, holder := setupMailboxSetupFixture(t)
		const threadID = "019d7540-0000-7000-8000-000000000001"
		existing := NewBinding(root, "agent")
		existing.Name = "agent-codex"
		existing.Harness = harness.Codex
		existing.Transcript = "/tmp/sessions/2026/01/02/rollout-2026-01-02T03-04-05-" + threadID + ".jsonl"
		if err := binding.WriteNamed(existing); err != nil {
			t.Fatal(err)
		}
		links := Link(deliveryRoot, []Seat{{Handle: "agent", Harness: harness.Codex, HarnessSession: threadID, Holder: holder}})
		if links["agent"].State != StateLinked || links["agent"].Name != existing.Name {
			t.Fatalf("link = %+v, want kept codex binding %q", links["agent"], existing.Name)
		}
		got, err := binding.ReadNamed(existing.Name)
		if err != nil || got.Transcript != existing.Transcript {
			t.Fatalf("codex rollout binding was replaced: %+v, %v", got, err)
		}
	})

	t.Run("dead_holder_replaced_under_same_name", func(t *testing.T) {
		deliveryRoot, root, holder := setupMailboxSetupFixture(t)
		stale := NewBinding(root, "agent")
		stale.Name = "agent-restarted"
		stale.Harness = harness.Claude
		stale.HarnessSession = "session-1"
		stale.Holder = launch.HolderIdentity{PID: holder.PID, ProcessStart: holder.ProcessStart + "-stale", BootID: holder.BootID}
		if err := binding.WriteNamed(stale); err != nil {
			t.Fatal(err)
		}
		links := Link(deliveryRoot, []Seat{{Handle: "agent", Harness: harness.Claude, HarnessSession: "session-1", Holder: holder}})
		if links["agent"].State != StateLinked || links["agent"].Name != stale.Name {
			t.Fatalf("link = %+v, want replaced under %q", links["agent"], stale.Name)
		}
		got, err := binding.ReadNamed(stale.Name)
		if err != nil || got.Holder != holder {
			t.Fatalf("dead holder was not replaced: %+v, %v", got, err)
		}
	})

	t.Run("attach_after_detach_wins", func(t *testing.T) {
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
		named.Name = "agent-custom"
		named.Harness = harness.Claude
		named.HarnessSession = "session-a"
		named.Holder = holder
		if err := binding.WriteNamed(named); err != nil {
			t.Fatal(err)
		}
		links := Link(deliveryRoot, []Seat{{
			Handle: "agent", Harness: harness.Claude, HarnessSession: "session-b", Holder: holder, ReplaceExisting: true,
		}})
		if links["agent"].State != StateLinked || links["agent"].Name != named.Name {
			t.Fatalf("attach after detach lost to older detach: %+v", links["agent"])
		}
	})
}
