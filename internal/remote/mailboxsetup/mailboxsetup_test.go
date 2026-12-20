package mailboxsetup

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/config"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/remote/binding"
	"github.com/avivsinai/agent-message-queue/internal/remote/bodykey"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
)

// Review finding: PR 2797 review, blocker B2: launch wrote the Buzz roster outside zap admission; take admission before the roster write.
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
			if err := zapgate.SlotAdd(root, t.TempDir(), "e", "i"); err != nil {
				t.Fatal(err)
			}
			if test.paused {
				if err := zapgate.Pause(root); err != nil {
					t.Fatal(err)
				}
			}
			identity, err := fsq.SnapshotDeliveryRoot(root)
			if err != nil {
				t.Fatal(err)
			}
			deliveryRoot, err := fsq.OpenDeliveryRoot(root, identity)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = deliveryRoot.Close() }()

			links := Link(deliveryRoot, []Seat{{Handle: "agent"}, {Handle: "agent-two"}})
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
