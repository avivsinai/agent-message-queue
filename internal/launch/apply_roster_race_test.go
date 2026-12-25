package launch

import (
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/config"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

// Review finding on #2938 (agent-message-queue-2mpd): the launch read and wrote
// the roster under its lease only. An agent that a holder of the config lock
// added after that read was overwritten, or it made the launch fail. The wait is one-sided:
// a slow machine can only make this pass late, never fail.
func TestApplyRosterKeepsAnAgentRegisteredDuringTheLaunch(t *testing.T) {
	_, root := openTestRoot(t)
	if err := root.EnsureRootDirs(); err != nil {
		t.Fatal(err)
	}
	if _, err := config.EnsureAgentOn(root, "claude"); err != nil {
		t.Fatal(err)
	}
	lease, err := AcquireLease(root, "test-nonce-registration")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = lease.Release() })
	done := make(chan error, 1)
	if err := root.WithConfigLock(func(locked *fsq.DeliveryRoot) error {
		go func() { done <- provisionExistingApplyRoster(root, lease, []string{"claude", "codex"}) }()
		select {
		case err := <-done:
			t.Errorf("the launch wrote the roster while a registration held the config lock (error %v)", err)
			done <- nil
		case <-time.After(300 * time.Millisecond):
		}
		data, err := config.MarshalPreservingUnknowns(nil, config.Config{Version: 1, Agents: []string{"claude", "remote"}})
		if err != nil {
			return err
		}
		_, err = locked.WriteFileAtomic("meta", "config.json", data, 0o600)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	cfg, err := config.LoadConfig(filepath.Join(root.Base(), "meta", "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"claude", "codex", "remote"}; !slices.Equal(cfg.Agents, want) {
		t.Fatalf("agents = %v, want %v", cfg.Agents, want)
	}
}
