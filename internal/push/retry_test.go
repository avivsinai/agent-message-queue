//go:build darwin || linux

package push

import (
	"context"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/ownerask"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

func answer(t *testing.T, root, id string) {
	t.Helper()
	mail(t, root, "sender", time.Now(), format.Header{From: thread.HumanHandle, To: []string{"sender"}, Thread: "p2p/sender__user", Kind: format.KindAnswer, Refs: []string{id}})
}

func TestNewBrowserGetsWaitingRequestsOnce(t *testing.T) {
	s, service := subscribed(t, nil, laptop)
	if len(s.store.snapshot().Owed) != 0 {
		t.Fatal("notice before the first scan")
	}
	if err := s.poll(t.Context()); err != nil {
		t.Fatal(err)
	}
	register := func(want int) {
		t.Helper()
		if err := s.store.subscribe(phone, true); err != nil {
			t.Fatal(err)
		}
		s = restart(t, s)
		if err := s.poll(t.Context()); err != nil || service.count(phone) != want {
			t.Fatalf("phone got %d notices, want %d, err %v", service.count(phone), want, err)
		}
	}
	register(0)
	if err := s.store.remove(browserID(phone)); err != nil {
		t.Fatal(err)
	}
	ask(t, s.root, time.Now())
	if err := s.poll(t.Context()); err != nil {
		t.Fatal(err)
	}
	register(1)
	register(1)
	if service.count(laptop) != 1 {
		t.Fatal("registration repeated a notice on another browser")
	}
}

func TestNewBrowserRetriesEarlierRequestAfterLaterAnswer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, service := subscribed(t, map[string][]int{phone: {http.StatusServiceUnavailable}})
		ask(t, s.root, time.Now())
		if err := s.poll(t.Context()); err != nil {
			t.Fatal(err)
		}
		if err := s.store.subscribe(phone, true); err != nil {
			t.Fatal(err)
		}
		b := ask(t, s.root, time.Now())
		if err := s.poll(t.Context()); err == nil || service.count(phone) != 1 {
			t.Fatal("expected one failed send for both requests")
		}
		time.Sleep(firstPause)
		answer(t, s.root, b)
		if err := s.poll(t.Context()); err != nil || service.count(phone) != 2 || len(s.store.snapshot().Owed) != 0 {
			t.Fatalf("missing retry for the earlier request, sends %d, err %v", service.count(phone), err)
		}
	})
}

func followedResult(t *testing.T, root string) (string, string) {
	t.Helper()
	at := time.Now()
	followID := sentMail(t, root, "builder", at, format.Header{From: "builder", To: []string{thread.HumanHandle}, Thread: "work/follow", Kind: format.KindStatus, Notify: format.NotifyPassive, Labels: []string{"pinned"}, Subject: "Private promise", Context: map[string]any{"follow": map[string]any{"for": thread.HumanHandle, "subject": "Private promise"}}})
	resultID := sentMail(t, root, "builder", at.Add(time.Millisecond), format.Header{From: "builder", To: []string{thread.HumanHandle}, Thread: "work/follow", Kind: format.KindStatus, Notify: format.NotifyPassive, Labels: []string{"done"}, Refs: []string{followID}, Subject: "Private result"})
	return followID, resultID
}

func TestFollowedResultDeliversOncePerDeviceAndAfterRestart(t *testing.T) {
	s, service := subscribed(t, nil, phone)
	followedResult(t, s.root)
	if err := s.poll(t.Context()); err != nil {
		t.Fatal(err)
	}
	v, _ := s.view()
	if v.Count != 0 || v.Followed != 1 || service.count(phone) != 1 {
		t.Fatalf("view = %+v, sends = %d", v, service.count(phone))
	}
	s = restart(t, s)
	if err := s.poll(t.Context()); err != nil || service.count(phone) != 1 {
		t.Fatalf("restart duplicated the result: %v, sends %d", err, service.count(phone))
	}
	if body := get(s, "waiting").Body.String(); strings.Contains(body, "Private promise") || strings.Contains(body, "Private result") {
		t.Fatalf("details disabled: %s", body)
	}
	if err := s.store.subscribe(laptop, true); err != nil {
		t.Fatal(err)
	}
	if err := s.poll(t.Context()); err != nil || service.count(laptop) != 1 || service.count(phone) != 1 {
		t.Fatalf("new device: %v, calls %v", err, service.calls)
	}
}

func TestFollowedResultDetailsRequireThePrivateOptIn(t *testing.T) {
	s, _ := subscribed(t, nil, phone)
	followedResult(t, s.root)
	if err := s.poll(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(s.store.dir, "details"), []byte("true"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := s.reload(); err != nil {
		t.Fatal(err)
	}
	body := get(s, "waiting").Body.String()
	if !strings.Contains(body, "builder — Private result") || strings.Contains(body, "Private body") {
		t.Fatalf("details = %s", body)
	}
}

// Review of #3420: an unrelated bad message must not hide a proved result
// from either the waiting view or the phone, on the first scan or a restart.
func TestPartialScanNotifiesAndKeepsAFollowedResult(t *testing.T) {
	s, service := subscribed(t, nil, phone)
	followedResult(t, s.root)
	bad := ask(t, s.root, time.Now())
	path := filepath.Join(fsq.AgentInboxCur(s.root, thread.HumanHandle), bad+".md")
	if err := os.WriteFile(path, []byte("not a message"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := s.poll(t.Context()); err != nil || service.count(phone) != 1 {
		t.Fatalf("partial scan: %v, sends %v", err, service.calls)
	}
	v, _ := s.view()
	if !v.Partial || v.Followed != 1 || len(s.store.snapshot().Followed) != 1 {
		t.Fatalf("partial view = %+v, store = %+v", v, s.store.snapshot().Followed)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := s.poll(t.Context()); err != nil || service.count(phone) != 1 {
		t.Fatalf("complete scan: %v, sends %v", err, service.calls)
	}
	bad = ask(t, s.root, time.Now())
	path = filepath.Join(fsq.AgentInboxCur(s.root, thread.HumanHandle), bad+".md")
	if err := os.WriteFile(path, []byte("not a message"), 0600); err != nil {
		t.Fatal(err)
	}
	s = restart(t, s)
	if err := s.poll(t.Context()); err != nil || service.count(phone) != 1 || len(s.store.snapshot().Followed) != 1 {
		t.Fatalf("partial restart forgot or repeated a result: %v, sends %v, followed %v", err, service.calls, s.store.snapshot().Followed)
	}
}

func TestCannotTellFollowIsNotANotice(t *testing.T) {
	s, service := subscribed(t, nil, phone)
	followID, _ := followedResult(t, s.root)
	raw, err := os.ReadFile(filepath.Join(fsq.AgentOutboxSent(s.root, "builder"), followID+".md"))
	if err != nil {
		t.Fatal(err)
	}
	msg, err := format.ParseMessage(raw)
	if err != nil {
		t.Fatal(err)
	}
	msg.Header.Subject = "A conflicting copy"
	raw, err = msg.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fsq.AgentInboxNew(s.root, thread.HumanHandle), followID+".md"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	found := ownerask.Open([]thread.ScanRoot{{Root: s.root}}, time.Now().Add(-thread.DefaultObligationMaxAge), nil)
	if len(found.Follows) != 1 || found.Follows[0].State != thread.FollowCannotTell || len(found.FollowResults()) != 0 {
		t.Fatalf("follows = %+v", found.Follows)
	}
	if err := s.poll(t.Context()); err != nil || service.count(phone) != 0 {
		t.Fatalf("cannot_tell: %v, sends %v", err, service.calls)
	}
}

func TestRetryOnlyForUnansweredRequests(t *testing.T) {
	for _, another := range []bool{false, true} {
		name := "only an already delivered question remains"
		if another {
			name = "one of two owed questions remains"
		}
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s, service := subscribed(t, map[string][]int{phone: {201, 503, 503}}, phone)
				ask(t, s.root, time.Now())
				if err := s.poll(t.Context()); err != nil {
					t.Fatal(err)
				}
				b := ask(t, s.root, time.Now())
				var c string
				if another {
					c = ask(t, s.root, time.Now())
				}
				if err := s.poll(t.Context()); err == nil {
					t.Fatal("missing failed delivery")
				}
				s = restart(t, s)
				time.Sleep(firstPause)
				answer(t, s.root, b)
				if another {
					if err := s.poll(t.Context()); err == nil || service.count(phone) != 3 {
						t.Fatal("remaining question did not get its retry")
					}
					time.Sleep(longPause)
					answer(t, s.root, c)
				}
				before := service.count(phone)
				if err := s.poll(t.Context()); err != nil || service.count(phone) != before || len(s.store.snapshot().Owed) != 0 {
					t.Fatalf("retried an answered request, sends %d, err %v", service.count(phone), err)
				}
			})
		})
	}
}

// One send remains blocked across the second scan. A second send to the
// same endpoint would also block and be counted.
type slowPhone struct{ *fakeService }

func (p slowPhone) RoundTrip(r *http.Request) (*http.Response, error) {
	resp, err := p.fakeService.RoundTrip(r)
	if r.URL.String() == phone {
		select {
		case <-r.Context().Done():
			return nil, r.Context().Err()
		case <-time.After(15 * time.Second):
		}
	}
	return resp, err
}

func TestSlowBrowserDoesNotDelayScans(t *testing.T) {
	for _, status := range []int{201, 503} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s, service := subscribed(t, map[string][]int{phone: {status}}, phone, laptop)
				s.client.Transport = slowPhone{service}
				ask(t, s.root, time.Now())
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				done := watchLastTry(t, s, ctx)
				ask(t, s.root, time.Now())
				time.Sleep(10 * time.Second)
				synctest.Wait()
				if v, ok := s.view(); !ok || v.Count != 2 || service.count(laptop) != 2 || service.count(phone) != 1 {
					t.Errorf("at 10s: waiting %d, laptop %d, phone %d", v.Count, service.count(laptop), service.count(phone))
				}
				time.Sleep(10 * time.Second)
				synctest.Wait()
				if service.count(phone) != 2 || s.store.snapshot().Owed[phone].Tries != 1 {
					t.Error("late result lost the new notice or its fresh retry budget")
				}
				if failed := strings.Contains(s.store.Status(), "gave up at"); failed != (status == 503) {
					t.Error("late result did not preserve the last delivery outcome")
				}
				time.Sleep(15 * time.Second)
				synctest.Wait()
				cancel()
				<-done
				if service.count(phone) != 2 || len(s.store.snapshot().Owed) != 0 {
					t.Error("second notice was not delivered exactly once")
				}
			})
		})
	}
}

func TestStatusShowsAbandonedNotice(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		failures := slices.Repeat([]int{503}, maxTries)
		s, _ := subscribed(t, map[string][]int{phone: failures, laptop: failures}, phone, laptop)
		ask(t, s.root, time.Now())
		for range maxTries {
			time.Sleep(longPause)
			_ = s.poll(t.Context())
		}
		s = restart(t, s)
		status := s.store.Status()
		if strings.Count(status, "gave up at "+time.Now().UTC().Format(time.RFC3339)) != 2 || strings.Contains(status, "secret") || strings.Contains(status, s.store.snapshot().Secret) {
			t.Fatal("missing or unsafe failure status")
		}
		if err := s.store.remove(browserID(laptop)); err != nil {
			t.Fatal(err)
		}
		if err := s.store.subscribe(laptop, true); err != nil {
			t.Fatal(err)
		}
		if strings.Count(s.store.Status(), "gave up at") != 1 {
			t.Error("removed browser kept its failure")
		}
		ask(t, s.root, time.Now())
		if err := s.poll(t.Context()); err != nil || strings.Contains(restart(t, s).store.Status(), "gave up at") {
			t.Fatalf("success did not clear failure: %v", err)
		}
	})
}

func TestPartialZeroOnPageAndNotification(t *testing.T) {
	const script = `
const fs = require("node:fs"), vm = require("node:vm");
const title = {};
let notice;
const ctx = vm.createContext({
  fetch: async () => ({ ok: true, json: async () => ({ partial: true, count: 0 }) }),
  document: { getElementById: id => id === "title" ? title : { replaceChildren() {} }, addEventListener() {} },
  navigator: {}, boardLink: "", setInterval() {}, importScripts() {}, AbortSignal,
  self: { addEventListener() {}, registration: { showNotification(value) { notice = value; } } }
});
for (const file of ["app", "sw"]) vm.runInContext(fs.readFileSync("web/" + file + ".js", "utf8"), ctx);
vm.runInContext("show()", ctx).then(() => {
  if (title.textContent !== "No known requests waiting. The list is incomplete." || notice !== title.textContent)
    throw Error(JSON.stringify([title.textContent, notice]));
});`
	if out, err := exec.CommandContext(t.Context(), "node", "-e", script).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
}

func TestFollowedResultOnPageAndNotification(t *testing.T) {
	const script = `
const fs = require("node:fs"), vm = require("node:vm");
const title = {};
let notice, body;
const ctx = vm.createContext({
  fetch: async () => ({ ok: true, json: async () => ({ count: 0, followed: 1, followed_details: ["builder — result"] }) }),
  document: { getElementById: id => id === "title" ? title : { replaceChildren() {} }, createElement: () => ({}), addEventListener() {} },
  navigator: {}, boardLink: "", setInterval() {}, importScripts() {}, AbortSignal,
  self: { addEventListener() {}, registration: { showNotification(value, options) { notice = value; body = options.body; } } }
});
for (const file of ["app", "sw"]) vm.runInContext(fs.readFileSync("web/" + file + ".js", "utf8"), ctx);
vm.runInContext("show()", ctx).then(() => {
  if (title.textContent !== "1 followed item has a result" || notice !== title.textContent || body !== "builder — result")
    throw Error(JSON.stringify([title.textContent, notice, body]));
});`
	if out, err := exec.CommandContext(t.Context(), "node", "-e", script).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
}

// Start a real watch loop with one try left for the phone.
func watchLastTry(t *testing.T, s *server, ctx context.Context) <-chan struct{} {
	t.Helper()
	if _, err := s.scan(); err != nil {
		t.Fatal(err)
	}
	d := s.store.snapshot()
	d.Owed = maps.Clone(d.Owed)
	owed := d.Owed[phone]
	owed.Tries = maxTries - 1
	d.Owed[phone] = owed
	if err := s.store.commit(d); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { defer close(done); s.watch(ctx) }()
	synctest.Wait()
	return done
}

func TestShutdownKeepsCancelledNotice(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, service := subscribed(t, nil, phone)
		s.client.Transport = slowPhone{service}
		ask(t, s.root, time.Now())
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		done := watchLastTry(t, s, ctx)
		start := time.Now()
		cancel()
		<-done
		if time.Since(start) != 0 || service.count(phone) != 1 || restart(t, s).store.snapshot().Owed[phone].Tries != maxTries-1 {
			t.Fatal("shutdown waited for the timeout or lost the cancelled send")
		}
	})
}

func TestRemovedBrowserIgnoresOldExpiry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, service := subscribed(t, map[string][]int{phone: {410}}, phone)
		s.client.Transport = slowPhone{service}
		ask(t, s.root, time.Now())
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		done := watchLastTry(t, s, ctx)
		for _, add := range []bool{false, true} {
			if err := s.store.subscribe(phone, add); err != nil {
				t.Fatal(err)
			}
		}
		time.Sleep(16 * time.Second)
		synctest.Wait()
		if service.count(phone) != 1 || len(s.store.snapshot().Subscriptions) != 1 || len(s.store.snapshot().Owed) != 1 {
			t.Fatal("old send overlapped or expired the new subscription")
		}
		time.Sleep(20 * time.Second)
		synctest.Wait()
		cancel()
		<-done
		if service.count(phone) != 2 || len(s.store.snapshot().Owed) != 0 {
			t.Fatal("new subscription did not receive the waiting request")
		}
	})
}

// An old signal has no IDs. Keep it until its next result or until nothing
// waits, then track new notices by ID even with an older question still open.
func TestLegacyNoticeThenNewRequest(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, service := subscribed(t, map[string][]int{phone: {201, 503}}, phone, laptop)
		a := ask(t, s.root, time.Now())
		b := ask(t, s.root, time.Now())
		if _, err := s.scan(); err != nil {
			t.Fatal(err)
		}
		d := s.store.snapshot()
		d.Owed = map[string]signal{phone: {Tries: 1}, laptop: {Tries: 1, Next: time.Now().Add(longPause)}}
		if err := s.store.commit(d); err != nil {
			t.Fatal(err)
		}
		s = restart(t, s)
		time.Sleep(firstPause)
		answer(t, s.root, b)
		if err := s.poll(t.Context()); err != nil || service.count(phone) != 1 || len(s.store.snapshot().Owed) != 1 {
			t.Fatal("lost the old signal or repeated it")
		}
		answer(t, s.root, a)
		if err := s.poll(t.Context()); err != nil || len(s.store.snapshot().Owed) != 0 || service.count(laptop) != 0 {
			t.Fatal("kept a legacy signal with nothing waiting")
		}
		ask(t, s.root, time.Now())
		if err := s.poll(t.Context()); err == nil {
			t.Fatal("expected a failed send")
		}
		if !strings.Contains(s.store.Status(), "tries 1") {
			t.Fatal("new notice inherited legacy attempts")
		}
		// A second request resets the budget and joins the first.
		c := ask(t, s.root, time.Now())
		if _, err := s.scan(); err != nil {
			t.Fatal(err)
		}
		answer(t, s.root, c)
		if err := s.poll(t.Context()); err != nil || service.count(phone) != 3 || service.count(laptop) != 1 {
			t.Fatal("wrong browsers retried after a new request was answered")
		}
	})
}
