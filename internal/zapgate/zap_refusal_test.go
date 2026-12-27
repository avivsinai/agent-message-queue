//go:build unix

package zapgate

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/lock"
	"github.com/avivsinai/agent-message-queue/internal/zapfence"
)

// Review found a failed parent stat silently classified a child as unregistered.
func TestUnreadableFamilyRefusesWrites(t *testing.T) {
	base, _ := probeFamily(t, "child")
	cfg := filepath.Join(base, "meta", "config.json")
	if err := os.Remove(cfg); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("config.json", cfg); err != nil {
		t.Fatal(err)
	}
	child := filepath.Join(base, "child")
	h, err := Admit(child)
	h.Release()
	if err == nil {
		t.Error("admitted through a looping parent config")
	}
	if release, err := zapfence.Guard(child); err == nil {
		release()
		t.Error("guard accepted uncertain parent")
	}
}

// Review found a busy slot did not identify the companion holding its lifetime lock.
func TestBusyWriterNamesBridge(t *testing.T) {
	base, c := probeFamily(t)
	if err := SlotAdd(base, c, "e", "i"); err != nil {
		t.Fatal(err)
	}
	l, err := AcquireWriterLease(base)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Release()
	if err := os.MkdirAll(filepath.Join(base, "bridge"), 0700); err != nil {
		t.Fatal(err)
	}
	release, ok, err := lock.TryExclusive(filepath.Join(base, "bridge", "up.pid"))
	if err != nil || !ok {
		t.Fatalf("bridge lock: %v", err)
	}
	defer release()
	var active *WritersActiveError
	if err := Pause(base); !errors.As(err, &active) || active.Name != "amq-bridge up" {
		t.Fatalf("pause: %v", err)
	}
}

// A running amq-remote on the moving family was not named by plan, so the
// refusal did not say what to stop.
func TestBusyWriterNamesRemoteAndHowToStopIt(t *testing.T) {
	base, c := probeFamily(t)
	if err := SlotAdd(base, c, "e", "i"); err != nil {
		t.Fatal(err)
	}
	l, err := AcquireWriterLease(base)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Release()
	state := filepath.Join(base, "extensions", "remote", "v1")
	if err := os.MkdirAll(state, 0700); err != nil {
		t.Fatal(err)
	}
	release, ok, err := lock.TryExclusive(filepath.Join(state, "owner.lock"))
	if err != nil || !ok {
		t.Fatalf("remote lock: %v", err)
	}
	defer release()
	registered, err := filepath.EvalSymlinks(base)
	if err != nil {
		t.Fatal(err)
	}
	// Bead agent-message-queue-7qtp: the commands named the folder as the user
	// typed it. In another upper or lower case they did not find the login
	// service. A link is another spelling on each file system.
	other := filepath.Join(t.TempDir(), "other")
	if err := os.Symlink(base, other); err != nil {
		t.Fatal(err)
	}
	var active *WritersActiveError
	if err := Pause(other); !errors.As(err, &active) || active.Name != "amq-remote" || active.Root != registered || active.Remote != registered ||
		!strings.Contains(err.Error(), "amq-remote up --root '"+active.Remote+"'") || !strings.Contains(err.Error(), "run amq-remote service status --root '"+active.Remote+"'") || !strings.Contains(err.Error(), "for all sessions") {
		t.Fatalf("pause: %v", err)
	}
}
