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

// Review finding: PR 2797 review B2 found that launch wrote the Buzz roster outside zap admission; take admission before the roster write.
func TestLinkHonorsZapAdmission(t *testing.T) {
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
	if err := fsq.EnsureAgentDirs(root, "agent"); err != nil {
		t.Fatal(err)
	}
	if err := config.WriteConfig(filepath.Join(root, "meta", "config.json"), config.Config{Version: 1, Agents: []string{"agent"}}, false); err != nil {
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
	identity, err := fsq.SnapshotDeliveryRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	deliveryRoot, err := fsq.OpenDeliveryRoot(root, identity)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = deliveryRoot.Close() }()

	links := Link(deliveryRoot, []Seat{{Handle: "agent"}})
	if links["agent"].State != StateLinked {
		t.Fatalf("link = %+v, want linked", links["agent"])
	}
	roster, err := config.LoadConfig(filepath.Join(root, "meta", "config.json"))
	if err != nil || len(roster.Agents) != 2 || roster.Agents[1] != "buzz" {
		t.Fatalf("Buzz was not registered with admission: %+v, %v", roster, err)
	}
	all, err := binding.List()
	if err != nil || len(all) != 1 {
		t.Fatalf("bindings = %+v, %v", all, err)
	}
}
