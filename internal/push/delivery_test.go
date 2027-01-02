//go:build darwin || linux

package push

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

const (
	phone  = "https://web.push.apple.com/phone-secret"
	laptop = "https://fcm.googleapis.com/laptop-secret"
)

// Wait for one scan's sends so tests can inspect the persisted results.
func (s *server) poll(ctx context.Context) error {
	var sends sync.WaitGroup
	var mu sync.Mutex
	var failures error
	err := s.startPoll(ctx, &sends, func(err error) {
		mu.Lock()
		defer mu.Unlock()
		failures = errors.Join(failures, err)
	})
	sends.Wait()
	return errors.Join(err, failures)
}

// fakeService answers each endpoint with its statuses in turn, then with 201.
// Status 0 is a refused connection.
type fakeService struct {
	mu      sync.Mutex
	answers map[string][]int
	calls   []string
}

func (p *fakeService) RoundTrip(req *http.Request) (*http.Response, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	endpoint, status := req.URL.String(), http.StatusCreated
	p.calls = append(p.calls, endpoint)
	if next := p.answers[endpoint]; len(next) > 0 {
		status, p.answers[endpoint] = next[0], next[1:]
	}
	if status == 0 {
		return nil, syscall.ECONNREFUSED
	}
	return &http.Response{StatusCode: status, Header: http.Header{}, Body: http.NoBody}, nil
}

func (p *fakeService) count(endpoint string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	n := 0
	for _, call := range p.calls {
		if call == endpoint {
			n++
		}
	}
	return n
}

func subscribed(t *testing.T, answers map[string][]int, endpoints ...string) (*server, *fakeService) {
	t.Helper()
	s, service := fixture(t), &fakeService{answers: answers}
	s.client = pushClient()
	s.client.Transport = service
	for _, endpoint := range endpoints {
		if err := s.store.subscribe(endpoint, true); err != nil {
			t.Fatal(err)
		}
	}
	return s, service
}

func restart(t *testing.T, s *server) *server {
	t.Helper()
	st, err := load(s.store.dir)
	if err != nil {
		t.Fatal(err)
	}
	return &server{root: s.root, client: s.client, store: st}
}

func mail(t *testing.T, root, agent string, at time.Time, h format.Header) string {
	t.Helper()
	return writeMail(t, root, agent, fsq.AgentInboxCur(root, agent), at, h)
}

func sentMail(t *testing.T, root, agent string, at time.Time, h format.Header) string {
	t.Helper()
	return writeMail(t, root, agent, fsq.AgentOutboxSent(root, agent), at, h)
}

func writeMail(t *testing.T, root, agent, dir string, at time.Time, h format.Header) string {
	t.Helper()
	if err := fsq.EnsureAgentDirs(root, agent); err != nil {
		t.Fatal(err)
	}
	id, err := format.NewMessageID(at)
	if err != nil {
		t.Fatal(err)
	}
	h.Schema, h.ID, h.Created = format.CurrentSchema, id, at.UTC().Format(time.RFC3339Nano)
	raw, err := (format.Message{Header: h, Body: "Private body"}).Marshal()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, id+".md"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return id
}

func ask(t *testing.T, root string, at time.Time) string {
	t.Helper()
	return mail(t, root, thread.HumanHandle, at, format.Header{From: "sender", To: []string{thread.HumanHandle}, Thread: "p2p/sender__user", Kind: format.KindQuestion, Subject: "Private subject"})
}

// Review finding: one old message that cannot be judged stopped every notice.
func TestUnjudgedMailKeepsNotifying(t *testing.T) {
	old := time.Now().Add(-48 * time.Hour)
	for name, arrange := range map[string]func(*testing.T, string) int{
		"unreadable file": func(t *testing.T, root string) int {
			id := mail(t, root, "builder", old, format.Header{From: "sender", To: []string{"builder"}, Thread: "p2p/builder__sender", Kind: format.KindStatus})
			if err := os.WriteFile(filepath.Join(fsq.AgentInboxCur(root, "builder"), id+".md"), []byte("no message"), 0o600); err != nil {
				t.Fatal(err)
			}
			return 0
		},
		"owner answer that names no request": func(t *testing.T, root string) int {
			ask(t, root, old)
			ask(t, root, old.Add(time.Minute))
			mail(t, root, "sender", old.Add(time.Hour), format.Header{From: thread.HumanHandle, To: []string{"sender"}, Thread: "p2p/sender__user", Kind: format.KindAnswer})
			return 2
		},
		"status on a missing message": func(t *testing.T, root string) int {
			mail(t, root, thread.HumanHandle, old, format.Header{From: "sender", To: []string{thread.HumanHandle}, Thread: "p2p/sender__user", Kind: format.KindStatus, Refs: []string{"2020-01-01T00-00-00.000Z_pid1_00000000"}})
			return 0
		},
	} {
		t.Run(name, func(t *testing.T) {
			var logged bytes.Buffer
			log.SetOutput(&logged)
			defer log.SetOutput(os.Stderr)
			s, service := subscribed(t, nil, phone)
			before := arrange(t, s.root)
			if err := s.poll(t.Context()); err != nil {
				t.Errorf("first scan: %v", err)
			}
			service.calls = nil
			question(t, s.root)
			for range 3 {
				if err := s.poll(t.Context()); err != nil {
					t.Errorf("scan: %v", err)
				}
			}
			if len(service.calls) != 1 {
				t.Errorf("pushes for the new request = %d, want 1", len(service.calls))
			}
			if got, want := get(s, "waiting").Body.String(), fmt.Sprintf("{\"count\":%d,\"partial\":true}\n", before+1); got != want {
				t.Errorf("waiting = %q, want %q", got, want)
			}
			status := s.store.Status()
			if !strings.Contains(status, "amq owner list --json") || strings.Count(logged.String(), "amq owner list --json") != 1 {
				t.Errorf("cause missing or repeated: status %q, log %q", status, logged.String())
			}
			for _, private := range []string{s.root, "Private", "phone-secret"} {
				if strings.Contains(status+logged.String(), private) {
					t.Errorf("status or log shows %q", private)
				}
			}
		})
	}
}

// A known request whose file cannot be read for a while still waits. It is
// not announced again when the file returns, and an answer still clears it.
func TestUnreadRequestIsKeptAndNotRepeated(t *testing.T) {
	s, service := subscribed(t, nil, phone)
	id := ask(t, s.root, time.Now())
	poll := func() {
		t.Helper()
		if err := s.poll(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	poll()
	path := filepath.Join(fsq.AgentInboxCur(s.root, thread.HumanHandle), id+".md")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("no message"), 0o600); err != nil {
		t.Fatal(err)
	}
	s = restart(t, s)
	poll()
	if got := get(s, "waiting").Body.String(); got != "{\"count\":1,\"partial\":true}\n" {
		t.Fatalf("waiting = %q", got)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	poll()
	if len(service.calls) != 1 {
		t.Fatalf("pushes = %d, want 1", len(service.calls))
	}
	mail(t, s.root, "sender", time.Now(), format.Header{From: thread.HumanHandle, To: []string{"sender"}, Thread: "p2p/sender__user", Kind: format.KindAnswer, Refs: []string{id}})
	poll()
	if got := get(s, "waiting").Body.String(); got != "{\"count\":0}\n" {
		t.Fatalf("waiting after the answer = %q", got)
	}
}

// Review finding: one mailbox folder that could not be read hid every new
// request of its queue. A known request in that folder still waits, and is not
// announced again when the folder returns.
func TestUnreadFolderKeepsNotifying(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("needs permissions that apply to this user")
	}
	s, service := subscribed(t, nil, phone)
	ask(t, s.root, time.Now())
	poll := func(pushes int, waiting string) {
		t.Helper()
		if err := s.poll(t.Context()); err != nil {
			t.Fatal(err)
		}
		if got := get(s, "waiting").Body.String(); len(service.calls) != pushes || got != waiting {
			t.Fatalf("pushes = %d, waiting = %q, want %d and %q", len(service.calls), got, pushes, waiting)
		}
	}
	poll(1, "{\"count\":1}\n")
	cur := fsq.AgentInboxCur(s.root, thread.HumanHandle)
	if err := os.Chmod(cur, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(cur, 0o700) })
	question(t, s.root)
	poll(2, "{\"count\":2,\"partial\":true}\n")
	if status := s.store.Status(); !strings.Contains(status, "folders") {
		t.Fatalf("status does not name the gap: %q", status)
	}
	if err := os.Chmod(cur, 0o700); err != nil {
		t.Fatal(err)
	}
	poll(2, "{\"count\":2}\n")
}

// Review finding: one failed send lost the notice for good.
func TestFailedSendIsTriedAgainAcrossRestart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, service := subscribed(t, map[string][]int{phone: {http.StatusTooManyRequests, http.StatusInternalServerError, 0}}, phone)
		question(t, s.root)
		start := time.Now()
		var at []time.Duration
		for range 30 {
			before := len(service.calls)
			_ = s.poll(t.Context())
			if len(service.calls) > before {
				at = append(at, time.Since(start))
			}
			if len(service.calls) == 2 {
				s = restart(t, s)
			}
			time.Sleep(10 * time.Second)
		}
		if want := []time.Duration{0, 10 * time.Second, 30 * time.Second, 70 * time.Second}; !slices.Equal(at, want) {
			t.Fatalf("sends at %v, want %v", at, want)
		}
	})
}

// A device that got the signal gets no second one while another is tried again.
func TestOnlyTheFailedDeviceIsTriedAgain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, service := subscribed(t, map[string][]int{phone: {http.StatusServiceUnavailable}}, phone, laptop)
		question(t, s.root)
		for range 5 {
			_ = s.poll(t.Context())
			time.Sleep(10 * time.Second)
		}
		if service.count(phone) != 2 || service.count(laptop) != 1 {
			t.Fatalf("phone %d, laptop %d sends, want 2 and 1", service.count(phone), service.count(laptop))
		}
	})
}

func TestFailingSendStopsAtTheLimitOrWhenNothingWaits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, service := subscribed(t, map[string][]int{phone: slices.Repeat([]int{http.StatusForbidden}, 2*maxTries)}, phone)
		ask(t, s.root, time.Now())
		for range maxTries + 5 {
			_ = s.poll(t.Context())
			time.Sleep(longPause)
		}
		if service.count(phone) != maxTries {
			t.Fatalf("sends = %d, want the limit %d", service.count(phone), maxTries)
		}
		ask(t, s.root, time.Now())
		err := s.poll(t.Context())
		if service.count(phone) != maxTries+1 || err == nil {
			t.Fatal("a new request did not start new tries")
		}
		if text := err.Error(); !strings.Contains(text, browserID(phone)+" at web.push.apple.com: push service returned HTTP 403") || strings.Contains(text, "phone-secret") {
			t.Fatalf("wrong log line %q", text)
		}
		for known := range s.store.snapshot().Pending {
			mail(t, s.root, "sender", time.Now().Add(time.Second), format.Header{From: thread.HumanHandle, To: []string{"sender"}, Thread: "p2p/sender__user", Kind: format.KindAnswer, Refs: []string{known}})
		}
		time.Sleep(longPause)
		if err := s.poll(t.Context()); err != nil || service.count(phone) != maxTries+1 {
			t.Fatalf("tried again after the answers: %v", err)
		}
	})
}

// A request keeps every session that held a copy. Without the unread one, the
// archive of the other session would drop the request and announce it again.
func TestCopyInUnreadSessionIsNotRepeated(t *testing.T) {
	s, service := subscribed(t, nil, phone)
	id := ask(t, filepath.Join(s.root, "demo"), time.Now())
	other := filepath.Join(s.root, "other")
	if err := fsq.EnsureAgentDirs(other, "sender"); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(fsq.AgentInboxCur(filepath.Join(s.root, "demo"), thread.HumanHandle), id+".md"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fsq.AgentOutboxSent(other, "sender"), id+".md"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	agents, away := filepath.Join(s.root, "demo", "agents"), filepath.Join(t.TempDir(), "away")
	for _, step := range []func() error{
		func() error { return nil },
		func() error { return os.Rename(agents, away) },
		func() error { return os.Rename(other, filepath.Join(t.TempDir(), "archive")) },
		func() error { return os.Rename(away, agents) },
	} {
		if err := step(); err != nil {
			t.Fatal(err)
		}
		if err := s.poll(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if len(service.calls) != 1 || len(s.store.snapshot().Pending) != 1 {
		t.Fatalf("pushes = %d, want 1", len(service.calls))
	}
}

func TestEarlierStateFileStillLoads(t *testing.T) {
	s, service := subscribed(t, nil, phone)
	id := ask(t, filepath.Join(s.root, "demo"), time.Now())
	d := s.store.data
	raw, err := json.Marshal(map[string]any{
		"RootID": d.RootID, "Origin": d.Origin, "Board": d.Board, "Secret": d.Secret, "Key": d.Key,
		"Subscriptions": d.Subscriptions, "Pending": map[string]string{id: "demo"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(s.store.dir, "state.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	s = restart(t, s)
	if err := s.poll(t.Context()); err != nil || len(service.calls) != 0 || !slices.Equal(s.store.snapshot().Pending[id], sessions{"demo"}) {
		t.Fatalf("pushes = %d, err = %v", len(service.calls), err)
	}
}

// Review finding: these origins started, but no browser could open the page.
func TestOriginNoBrowserSendsIsRefused(t *testing.T) {
	for raw, want := range map[string]string{
		"https://a.example:8443":        "",
		"https://xn--bcher-kva.example": "",
		"https://a.example:443":         "write https://a.example",
		"https://bücher.example":        "write the host in ASCII",
	} {
		if err := checkOrigin("--origin", raw); want == "" && err != nil || want != "" && (err == nil || !strings.HasSuffix(err.Error(), want) && !strings.Contains(err.Error(), want+",")) {
			t.Errorf("%s: %v", raw, err)
		}
	}
}

// Review finding: serve started on a session folder and watched only that.
func TestSessionFolderIsRefusedWithItsBase(t *testing.T) {
	base := filepath.Join(t.TempDir(), ".agent-mail")
	demo := filepath.Join(base, "demo")
	for _, dir := range []string{base, demo} {
		if err := fsq.EnsureAgentDirs(dir, thread.HumanHandle); err != nil {
			t.Fatal(err)
		}
	}
	if err := checkBase(base); err != nil {
		t.Fatal(err)
	}
	if err := checkBase(demo); err == nil || !strings.HasSuffix(err.Error(), "--root "+base) {
		t.Fatalf("session folder: %v", err)
	}
}

// Review finding: a command before the first serve named only a missing file.
func TestCommandBeforeServeSaysWhatToRun(t *testing.T) {
	if _, err := loadServed(t.TempDir()); err == nil || err.Error() != "run amq-push serve first" {
		t.Fatalf("got %v", err)
	}
}

func TestRemoveForgetsOneBrowser(t *testing.T) {
	s, _ := subscribed(t, nil, phone, laptop)
	if !strings.Contains(s.store.Status(), browserID(phone)+" at web.push.apple.com") {
		t.Fatalf("status = %q", s.store.Status())
	}
	if err := s.store.remove(browserID(phone)); err != nil || !slices.Equal(s.store.snapshot().Subscriptions, []string{laptop}) {
		t.Fatalf("subscriptions after remove, err = %v", err)
	}
	if s.store.remove(browserID(phone)) == nil {
		t.Fatal("removed an unknown browser")
	}
}
