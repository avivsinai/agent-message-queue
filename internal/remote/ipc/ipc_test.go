package ipc

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/remote/core"
	"github.com/avivsinai/agent-message-queue/internal/remote/fake"
	"github.com/avivsinai/agent-message-queue/internal/remote/manifest"
	"github.com/avivsinai/agent-message-queue/internal/remote/protocol"
	"github.com/avivsinai/agent-message-queue/internal/remote/requests"
)

type closeSignalingAcceptGate struct {
	net.Listener
	closed  chan struct{}
	release chan struct{}
}

func (l *closeSignalingAcceptGate) Close() error {
	err := l.Listener.Close()
	close(l.closed)
	return err
}

func (l *closeSignalingAcceptGate) Accept() (net.Conn, error) {
	<-l.release
	return l.Listener.Accept()
}

// CI run 50999561813: old shutdown removed the pathname a second time after
// its listener had closed and a replacement had bound the same pathname.
func TestOldServeDoesNotRemoveReplacementSocket(t *testing.T) {
	dir, err := os.MkdirTemp("", "amqr")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	old, err := Listen(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	gate := &closeSignalingAcceptGate{Listener: old.listener, closed: make(chan struct{}), release: make(chan struct{})}
	old.listener = gate
	oldCtx, stopOld := context.WithCancel(context.Background())
	oldDone := make(chan error, 1)
	go func() { oldDone <- old.Serve(oldCtx) }()

	stopOld()
	<-gate.closed
	replacement, err := Listen(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	newCtx, stopNew := context.WithCancel(context.Background())
	newDone := make(chan error, 1)
	go func() { newDone <- replacement.Serve(newCtx) }()
	t.Cleanup(func() {
		stopNew()
		<-newDone
	})

	close(gate.release)
	if err := <-oldDone; err != nil {
		t.Fatalf("old Serve: %v", err)
	}
	conn, err := net.Dial("unix", manifest.EndpointSocketPath(dir))
	if err != nil {
		t.Fatalf("replacement socket after old Serve returned: %v", err)
	}
	_ = conn.Close()
}

// TestSubmitStatusWaitOverSocket is the happy path for the local carrier: a
// client submits to the fake runtime, reads status, and waits for the result
// that the runtime later produces. Socket paths must stay short, so the state
// directory lives directly under the system temp root.
func TestSubmitStatusWaitOverSocket(t *testing.T) {
	stateDir, err := os.MkdirTemp("", "amqr")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(stateDir) })

	store, err := requests.Open(stateDir)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	ep := core.New(core.Config{Store: store})
	rt := fake.New("fake", "e_1")
	ep.Register(rt)
	server, err := Listen(stateDir, ep)
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() { _ = server.Serve(ctx) }()

	cmd := &protocol.Command{
		Schema:    protocol.SchemaCommand,
		Op:        protocol.OpRequestSubmit,
		RequestID: "11111111-1111-4111-8111-111111111201",
		TargetID:  "fake",
		Epoch:     "e_1",
		NotAfter:  protocol.FormatTime(time.Now().Add(time.Minute)),
		Input:     &protocol.SubmitInput{Text: "say hi"},
	}
	resp, err := Call(stateDir, Request{Command: cmd})
	if err != nil || resp.AsError() != nil {
		t.Fatalf("submit: %v / %v", err, resp.AsError())
	}
	var rep protocol.Reply
	if err := json.Unmarshal(resp.Reply, &rep); err != nil {
		t.Fatal(err)
	}
	snap := rep.Snapshot
	if snap.State != protocol.StateRunning || snap.CreatorHost != LocalHost {
		t.Fatalf("unexpected submit reply: %+v", rep)
	}

	resp, err = Call(stateDir, Request{Command: &protocol.Command{Schema: protocol.SchemaCommand, Op: protocol.OpRequestGet, RequestRef: snap.RequestRef}})
	if err != nil || resp.AsError() != nil {
		t.Fatalf("status: %v / %v", err, resp.AsError())
	}
	_ = rep

	go func() {
		time.Sleep(30 * time.Millisecond)
		rt.Complete(cmd.RequestID, "hi")
	}()
	resp, err = Call(stateDir, Request{Wait: &WaitRequest{RequestRef: snap.RequestRef, TimeoutMS: 2000}})
	if err != nil || resp.AsError() != nil || resp.TimedOut {
		t.Fatalf("wait: %v / %v / timed out=%v", err, resp.AsError(), resp.TimedOut)
	}
	if err := json.Unmarshal(resp.Reply, &snap); err != nil {
		t.Fatal(err)
	}
	if snap.State != protocol.StateCompleted || snap.Result == nil || snap.Result.Text != "hi" {
		t.Fatalf("unexpected wait reply: %+v", snap)
	}
	cancel()
	_ = ep.Close()
}

// Outside review 2026-12-06 finding 5, bead agent-message-queue-63kr: a
// valid result's encoded snapshot may exceed the separate 1 MiB IPC read cap.
func TestStatusAndWaitReadMaximumResultWithinRecordBound(t *testing.T) {
	for _, verb := range []string{"request.get", "wait"} {
		t.Run(verb, func(t *testing.T) {
			dir, err := os.MkdirTemp("", "amqr")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.RemoveAll(dir) })
			store, err := requests.Open(dir)
			if err != nil {
				t.Fatal(err)
			}
			ep := core.New(core.Config{Store: store})
			rt := fake.New("fake", "e_1")
			ep.Register(rt)
			server, err := Listen(dir, ep)
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			t.Cleanup(func() { cancel(); _ = ep.Close() })
			go func() { _ = server.Serve(ctx) }()

			requestID := "11111111-1111-4111-8111-111111111202"
			resp, err := Call(dir, Request{Command: &protocol.Command{
				Schema: protocol.SchemaCommand, Op: protocol.OpRequestSubmit, TargetID: "fake",
				Epoch: "e_1", RequestID: requestID, NotAfter: protocol.FormatTime(time.Now().Add(time.Minute)),
				Input: &protocol.SubmitInput{Text: "bounded result"},
			}})
			if err != nil || resp.AsError() != nil {
				t.Fatalf("submit: %v / %v", err, resp.AsError())
			}
			result := strings.Repeat("\x01", protocol.MaxResultBytes)
			if !rt.Complete(requestID, result) {
				t.Fatal("fake request was not running")
			}
			ref := protocol.EncodeRef(LocalHost, "fake", requestID)
			var call Request
			if verb == "wait" {
				call = Request{Wait: &WaitRequest{RequestRef: ref, TimeoutMS: 2000}}
			} else {
				call = Request{Command: &protocol.Command{Schema: protocol.SchemaCommand, Op: protocol.OpRequestGet, RequestRef: ref}}
			}
			resp, err = Call(dir, call)
			if err != nil || resp.AsError() != nil || resp.TimedOut {
				t.Fatalf("%s: %v / %v / timed out=%v", verb, err, resp.AsError(), resp != nil && resp.TimedOut)
			}
			var snap protocol.Snapshot
			if verb == "wait" {
				err = json.Unmarshal(resp.Reply, &snap)
			} else {
				var reply protocol.Reply
				err = json.Unmarshal(resp.Reply, &reply)
				snap = reply.Snapshot
			}
			if err != nil {
				t.Fatal(err)
			}
			if snap.State != protocol.StateCompleted || snap.Result == nil || snap.Result.Text != result || snap.Result.Truncated {
				t.Fatalf("%s returned altered result: state=%s len=%d truncated=%t", verb, snap.State, len(snap.Result.Text), snap.Result.Truncated)
			}
		})
	}
}

// A wait with --timeout 0 ("no limit") must not inherit the SHORT-verb client
// read deadline. Regression: agent-message-queue-611.22.28,
// reproduced live: Call bounded every read at callReadDeadline
// while the server treats TimeoutMS<=0 as 24h, so the default `amq-remote
// wait` died at 30s with "read endpoint response: i/o timeout" — a plain
// error, not a refusal, which cmd/amq-remote maps to exit 1 ("work failed or
// cancelled") for a request that is untouched and still running.
//
// Its tail reproduces agent-message-queue-611.22.27: the wait handler
// special-cased only context.DeadlineExceeded, so the context.Canceled of an
// endpoint shutting down under a live wait was reported as failure (exit 1)
// for a request that was untouched and still running. Any context error
// means "not observed yet" (TimedOut, exit 4).
func TestWaitWithoutTimeoutIgnoresTheShortVerbReadDeadline(t *testing.T) {
	dir, err := os.MkdirTemp("", "amqr")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	store, err := requests.Open(dir)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	ep := core.New(core.Config{Store: store})
	ep.Register(fake.New("fake", "e_1"))
	ctx, cancel := context.WithCancel(context.Background())
	srv, err := Listen(dir, ep)
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	go func() { _ = srv.Serve(ctx) }()
	t.Cleanup(func() { cancel(); _ = ep.Close() })

	id := "11111111-1111-4111-8111-1111111119b2"
	submit := &protocol.Command{
		Schema:    protocol.SchemaCommand,
		Op:        protocol.OpRequestSubmit,
		RequestID: id,
		TargetID:  "fake",
		Epoch:     "e_1",
		NotAfter:  protocol.FormatTime(time.Now().Add(time.Minute)),
		Input:     &protocol.SubmitInput{Text: "work"},
	}
	if _, err := Call(dir, Request{Command: submit}); err != nil {
		t.Fatalf("submit: %v", err)
	}
	ref := protocol.EncodeRef(LocalHost, "fake", id)

	// Shorten the short-verb deadline only for the wait under test. Setting it
	// before the setup submit made THAT read time out on a loaded CI runner
	// (agent-message-queue-khg: PR #752 run 34956096321, PR #755 run
	// 34956140979), which is not the behaviour this test pins.
	saved := callReadDeadline
	callReadDeadline = 150 * time.Millisecond
	t.Cleanup(func() { callReadDeadline = saved })

	type result struct {
		resp *Response
		err  error
	}
	done := make(chan result, 1)
	go func() {
		// TimeoutMS 0 is the CLI default: "no limit".
		resp, err := Call(dir, Request{Wait: &WaitRequest{RequestRef: ref}})
		done <- result{resp, err}
	}()

	// Well past the (shortened) short-verb deadline, the wait must still be
	// waiting rather than have failed with a read timeout.
	select {
	case r := <-done:
		t.Fatalf("wait returned after the short-verb deadline: resp=%+v err=%v", r.resp, r.err)
	case <-time.After(600 * time.Millisecond):
	}

	// Shutting the server down cancels the live wait's context, and that is a
	// timeout, never a failure.
	cancel()
	select {
	case r := <-done:
		if r.err != nil {
			t.Fatalf("wait error = %v, want a TimedOut response", r.err)
		}
		if r.resp.Error != nil {
			t.Fatalf("shutdown reported as failure (%+v); a context error must never read as 'work failed'", r.resp.Error)
		}
		if !r.resp.TimedOut {
			t.Fatalf("wait resp = %+v, want TimedOut", r.resp)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("wait did not return after endpoint shutdown")
	}
}

// sessionAttachment gives the fake runtime a native session that can differ
// from its target id, as a Claude pid that moved to another session does.
type sessionAttachment struct {
	core.Attachment
	native string
}

func (s sessionAttachment) NativeSessionID() string { return s.native }

// A local submit pinned to session A, whose target is attached to session B
// by the time the endpoint recovers it after a crash after the received
// write, is refused before dispatch (agent-message-queue-611.70: the pin
// was checked only at the socket, so recovery dispatched into B).
func TestPinnedSubmitSessionChangedBeforeDispatchAfterRestart(t *testing.T) {
	stateDir, err := os.MkdirTemp("", "amqr")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(stateDir) })
	store1, err := requests.Open(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	ep1 := core.New(core.Config{Store: store1, Crash: func(p string) error {
		if p == core.PointAfterReceived {
			return errors.New("power loss")
		}
		return nil
	}})
	ep1.Register(sessionAttachment{Attachment: fake.New("fake", "e_1"), native: "sess-A"})
	server, err := Listen(stateDir, ep1)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	go func() { _ = server.Serve(ctx) }()
	cmd := &protocol.Command{Schema: protocol.SchemaCommand, Op: protocol.OpRequestSubmit,
		RequestID: "11111111-1111-4111-8111-111111111270", TargetID: "fake", Epoch: "e_1",
		NotAfter: protocol.FormatTime(time.Now().Add(time.Minute)), Input: &protocol.SubmitInput{Text: "for A"}}
	if resp, err := Call(stateDir, Request{Command: cmd, NativeSession: "sess-A"}); err == nil && resp.AsError() == nil {
		t.Fatal("submit did not stop at the crash point")
	}
	cancel()
	_ = ep1.Close()
	_ = store1.Close()

	store2, err := requests.Open(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	ep2 := core.New(core.Config{Store: store2})
	t.Cleanup(func() { _ = ep2.Close(); _ = store2.Close() })
	ep2.Register(sessionAttachment{Attachment: fake.New("fake", "e_1"), native: "sess-B"})
	if err := ep2.Reconcile(); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	rec, _, err := store2.Get(requests.Key{CreatorHost: LocalHost, TargetID: "fake", RequestID: cmd.RequestID})
	if err != nil || rec == nil || rec.State != protocol.StateRejected || rec.Code != protocol.CodeSessionChanged || rec.NativeDispatches != 0 {
		t.Fatalf("recovered record = %+v, %v; want rejected session_changed before any dispatch", rec, err)
	}
}
