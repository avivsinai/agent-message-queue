//go:build darwin || linux

package push

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

// Exact-candidate review regression: an uncertain copy must not erase a
// delivered result and make the same result fresh when the copy returns.
func TestTemporaryConflictKeepsDeliveredFollow(t *testing.T) {
	s, service := subscribed(t, nil, phone)
	_, path := promiseFollowResult(t, s.root)
	if err := s.poll(t.Context()); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	conflict, err := format.ParseMessage(raw)
	if err != nil {
		t.Fatal(err)
	}
	conflict.Header.Subject = "A conflicting copy"
	conflicting, err := conflict.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, conflicting, 0o600); err != nil {
		t.Fatal(err)
	}
	s = restart(t, s)
	if err := s.poll(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := service.count(phone); got != 1 {
		t.Fatalf("deliveries = %d after temporary conflict, want 1", got)
	}
	if got := get(s, "waiting").Body.String(); got != "{\"count\":0,\"followed\":1}\n" {
		t.Fatalf("waiting = %q", got)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.poll(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := service.count(phone); got != 1 {
		t.Fatalf("deliveries = %d after recovery, want 1", got)
	}
}

// Partial coverage does not hold a new device's follow-only notice. An
// existing retry still follows its own backoff and is due again after recovery.
func TestPartialScanDeliversFollowOnlyNoticeAndRetainsRetry(t *testing.T) {
	s, service := subscribed(t, map[string][]int{phone: {500}}, phone)
	_, _ = promiseFollowResult(t, s.root)
	if err := s.poll(t.Context()); err == nil {
		t.Fatal("first delivery unexpectedly succeeded")
	}
	bad := mail(t, s.root, "builder", time.Now().UTC(), format.Header{From: "alice", To: []string{"builder"}, Thread: "p2p/alice__builder", Kind: format.KindStatus})
	path := filepath.Join(fsq.AgentInboxCur(s.root, "builder"), bad+".md")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("not a message"), 0o600); err != nil {
		t.Fatal(err)
	}
	s = restart(t, s)
	if err := s.store.subscribe(laptop, true); err != nil {
		t.Fatal(err)
	}
	if err := s.poll(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := service.count(phone); got != 1 {
		t.Fatalf("retry deliveries during partial scan = %d, want 1", got)
	}
	if got := service.count(laptop); got != 1 {
		t.Fatalf("new-device deliveries during partial scan = %d, want 1", got)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	s.store.mu.Lock()
	owed := s.store.data.Owed[phone]
	owed.Next = time.Time{}
	s.store.data.Owed[phone] = owed
	s.store.mu.Unlock()
	if err := s.poll(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := service.count(phone); got != 2 {
		t.Fatalf("retry deliveries after recovery = %d, want 2", got)
	}
	if got := service.count(laptop); got != 1 {
		t.Fatalf("new-device deliveries after recovery = %d, want 1", got)
	}
}

func promiseFollowResult(t *testing.T, root string) (string, string) {
	t.Helper()
	at := time.Now().UTC()
	follow := sentMail(t, root, "builder", at, format.Header{
		From: "builder", To: []string{thread.HumanHandle}, Thread: "p2p/builder__user",
		Kind: format.KindStatus, Notify: format.NotifyPassive, Labels: []string{"pinned"},
		Context: map[string]any{"follow": map[string]any{"for": thread.HumanHandle, "subject": "Ship it"}},
	})
	result := sentMail(t, root, "builder", at.Add(time.Second), format.Header{
		From: "builder", To: []string{thread.HumanHandle}, Thread: "p2p/builder__user",
		Kind: format.KindStatus, Notify: format.NotifyPassive, Labels: []string{"done"}, Refs: []string{follow},
	})
	path := filepath.Join(fsq.AgentInboxCur(root, thread.HumanHandle), result+".md")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(fsq.AgentOutboxSent(root, "builder"), result+".md"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return follow, path
}
