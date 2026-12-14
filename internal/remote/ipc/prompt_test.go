package ipc

import (
	"context"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/remote/core"
	"github.com/avivsinai/agent-message-queue/internal/remote/requests"
)

// A session hook's prompt report reaches the endpoint's prompt handler whole
// and comes back with its text; an endpoint with no handler refuses it, so
// the hook gives nothing.
func TestPromptReportOverSocket(t *testing.T) {
	stateDir, err := os.MkdirTemp("", "amqp")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(stateDir) })
	store, err := requests.Open(stateDir)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	ep := core.New(core.Config{Store: store})
	t.Cleanup(func() { _ = ep.Close() })
	server, err := Listen(stateDir, ep)
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() { _ = server.Serve(ctx) }()

	want := PromptRequest{TargetID: "cc-1", Instance: "owner-1", NativeSession: "sess-1", Mode: "default", StubID: "stub-1", WaitMS: 1500}
	if _, err := Prompt(stateDir, want, time.Second); err == nil {
		t.Fatal("an endpoint with no prompt handler answered the report")
	}
	var got PromptRequest
	calls := 0
	server.SetPromptHandler(func(r PromptRequest) PromptReply {
		calls++
		got = r
		return PromptReply{Text: "the task"}
	})
	reply, err := Prompt(stateDir, want, time.Second)
	if err != nil || reply.Text != "the task" {
		t.Fatalf("Prompt = %+v, %v; want the handler's text", reply, err)
	}
	if got != want {
		t.Fatalf("handler got %+v, want %+v", got, want)
	}
	for _, invalid := range []PromptRequest{
		{TargetID: "cc-1", Instance: "owner-1", NativeSession: "sess-1", Words: "unconsented content"},
		{TargetID: "cc-1", Instance: "owner-1", NativeSession: "sess-1", CaptureProbe: true, EventID: "evidence-in-probe"},
	} {
		if _, err := Prompt(stateDir, invalid, time.Second); err == nil {
			t.Fatalf("invalid capture frame was accepted: %#v", invalid)
		}
	}
	if calls != 1 {
		t.Fatalf("invalid capture frames reached the handler %d times", calls-1)
	}
}

func TestCaptureContentRechecksConsentAfterRead(t *testing.T) {
	stateDir, err := os.MkdirTemp("", "amqp-post-read")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(stateDir) })
	server, err := Listen(stateDir, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() { _ = server.Serve(ctx) }()
	var checks atomic.Int32
	server.SetCaptureBinding(func(PromptRequest) bool {
		return checks.Add(1) < 3
	})
	var handlerCalls atomic.Int32
	server.SetPromptHandler(func(req PromptRequest) PromptReply {
		handlerCalls.Add(1)
		return PromptReply{Capture: req.CaptureProbe}
	})
	probe := PromptRequest{TargetID: "cc-1", Instance: "inst-1", NativeSession: "sess-1", CaptureProbe: true}
	session, _, err := OpenPromptCapture(stateDir, probe, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	full := probe
	full.CaptureProbe = false
	full.Words = "content after consent ends"
	full.EventID = "event-post-read"
	full.ObservedAt = "2026-01-02T03:04:05Z"
	full.SourceBodySHA256 = "digest"
	if _, err := session.Send(full, time.Second); err == nil {
		t.Fatal("content send succeeded after consent ended during the read")
	}
	if got := checks.Load(); got != 3 {
		t.Fatalf("binding checks = %d, want pre-read and post-read checks", got)
	}
	if got := handlerCalls.Load(); got != 1 {
		t.Fatalf("content reached the prompt handler: %d calls", got)
	}
}
