//go:build darwin || linux

package link

import (
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/bridge/linkipc"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/lock"
	"github.com/avivsinai/agent-message-queue/internal/route"
)

// A link setup run with AM_BASE_ROOT pointing at a child recorded project
// scope for the child and offered to list its entire subtree.
func TestPhysicalSessionKeepsItsScopeWithAStaleBaseHint(t *testing.T) {
	base := t.TempDir()
	session := filepath.Join(base, "pair")
	for _, path := range []string{base, session} {
		if err := fsq.EnsureRootDirs(path); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv(route.EnvBaseRoot, session)
	root, err := Resolve(session)
	if err != nil {
		t.Fatal(err)
	}
	if root.Scope.Session() != "pair" || root.Base != filepath.Dir(root.Path) {
		t.Fatalf("got session %q under %q, want pair under its physical parent", root.Scope.Session(), root.Base)
	}
}

// Review 6563141841, item 4: an older companion rejects the invitation
// field and keeps its prior table even after later removals.
func TestInvitationExcludesOlderCompanionThroughPublication(t *testing.T) {
	home, err := os.MkdirTemp("/tmp", "link")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(home) })
	home, err = filepath.EvalSymlinks(home)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	queue := filepath.Join(home, "queue")
	if err := fsq.EnsureRootDirs(queue); err != nil {
		t.Fatal(err)
	}
	root, err := Resolve(queue)
	if err != nil {
		t.Fatal(err)
	}
	b := linkipc.Binding{
		Host: "west", Root: root.Path, RootID: root.ID, Scope: "project", Pairing: strings.Repeat("a", 64),
		TransportID: "12D3KooW9pP4Seg3kZYhySpuVjn1RPdQBsUFZKiFxGMGQN5MeL6A",
		Invitation:  linkipc.Invitation{Relay: "12D3KooWQwz1ySFdZZeEBvy2jPBS4PbWdT2jfGgRDStaT3e7Sb6g"},
	}
	dir, err := linkipc.Dir()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	// Older companions hold this lock exclusively before reading bindings.
	legacy, err := os.OpenFile(filepath.Join(dir, "link.sock.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = legacy.Close() }()
	socket := filepath.Join(dir, "link.sock")
	old, err := net.ListenUnix("unix", &net.UnixAddr{Name: socket, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	old.SetUnlinkOnClose(false)
	defer func() { _ = old.Close() }()
	if err := os.Chmod(socket, 0600); err != nil {
		t.Fatal(err)
	}
	if err := lock.Lock(legacy); err != nil {
		t.Fatal(err)
	}
	prepared := false
	prepare := func() ([]byte, error) {
		prepared = true
		return nil, nil
	}
	if err := root.Enroll(t.Context(), b, prepare); err == nil || !strings.Contains(err.Error(), "amq-link") || prepared {
		t.Fatalf("older companion: prepared %v, err %v", prepared, err)
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	if err := lock.Unlock(legacy); err != nil {
		t.Fatal(err)
	}
	if err := root.Enroll(t.Context(), b, func() ([]byte, error) {
		if err := linkipc.CheckCompanion(); !errors.Is(err, linkipc.ErrNoListener) {
			t.Fatalf("writer alone reported as listener: %v", err)
		}
		if held, err := lock.TryLock(legacy); err != nil || held {
			t.Fatalf("older companion could start during enrollment: held %v, err %v", held, err)
		}
		return nil, nil
	}); err != nil {
		t.Fatal(err)
	}
	current, err := linkipc.ListenCompanion()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = current.Close() }()
	if err := linkipc.CheckCompanion(); err != nil {
		t.Fatal(err)
	}
	b.Host, b.Scope, b.Pairing = "east", "other", strings.Repeat("b", 64)
	b.TransportID = "12D3KooW9pP4Seg3kZYhySpuVjn1RPdQBsUFZKiFxGMGQN5MeL6B"
	if err := root.Enroll(t.Context(), b, prepare); err != nil {
		t.Fatal(err)
	}
}
