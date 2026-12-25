package ipc

import (
	"bufio"
	"context"
	"encoding/json"
	"net"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/remote/manifest"
)

// Every operation other than link.v1 and interactive prompt evidence keeps
// the 1 MiB record limit. An empty prompt object is not interactive evidence.
func TestNonLinkRecordOverOneMiBIsRefused(t *testing.T) {
	dir, err := os.MkdirTemp("", "ipcl")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	srv, err := Listen(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() { _ = srv.Serve(ctx) }()
	conn, err := net.Dial("unix", manifest.EndpointSocketPath(dir))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	pad := strings.Repeat("x", MaxRecordBytes)
	if _, err := conn.Write([]byte(`{"command":{"schema":"amq.remote.command/1","op":"session.list","pad":"` + pad + "\"}}\n")); err != nil {
		t.Fatal(err)
	}
	line, err := bufio.NewReader(conn).ReadBytes('\n')
	if err != nil {
		t.Fatal(err)
	}
	var resp Response
	if err := json.Unmarshal(line, &resp); err != nil || resp.Error == nil || resp.Error.Code != "invalid" || !strings.Contains(resp.Error.Message, "exceeds") {
		t.Fatalf("response %s; want invalid: record exceeds", line)
	}
}

func TestLinkRecordOverFourMiBIsRefused(t *testing.T) {
	dir, err := os.MkdirTemp("", "ipcl")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	srv, err := Listen(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() { _ = srv.Serve(ctx) }()
	conn, err := net.Dial("unix", manifest.EndpointSocketPath(dir))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	pad := strings.Repeat("x", LinkRecordBytes)
	if _, err := conn.Write([]byte(`{"link.v1":{},"pad":"` + pad + "\"}\n")); err != nil {
		t.Fatal(err)
	}
	line, err := bufio.NewReader(conn).ReadBytes('\n')
	if err != nil {
		t.Fatal(err)
	}
	var resp Response
	if err := json.Unmarshal(line, &resp); err != nil || resp.Error == nil || resp.Error.Code != "invalid" || !strings.Contains(resp.Error.Message, "exceeds") {
		t.Fatalf("response %s; want invalid: record exceeds", line)
	}
}

func TestEmptyPromptRecordOverOneMiBIsRefused(t *testing.T) {
	dir, err := os.MkdirTemp("", "ipcl")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	srv, err := Listen(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() { _ = srv.Serve(ctx) }()
	conn, err := net.Dial("unix", manifest.EndpointSocketPath(dir))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	pad := strings.Repeat("x", MaxRecordBytes)
	if _, err := conn.Write([]byte(`{"prompt":{},"pad":"` + pad + "\"}\n")); err != nil {
		t.Fatal(err)
	}
	line, err := bufio.NewReader(conn).ReadBytes('\n')
	if err != nil {
		t.Fatal(err)
	}
	var resp Response
	if err := json.Unmarshal(line, &resp); err != nil || resp.Error == nil || resp.Error.Code != "invalid" || !strings.Contains(resp.Error.Message, "exceeds") {
		t.Fatalf("response %s; want invalid: record exceeds", line)
	}
}

func TestPromptFrameLimitIncludesNewline(t *testing.T) {
	dir, err := os.MkdirTemp("", "ipcl")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	srv, err := Listen(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() { _ = srv.Serve(ctx) }()
	got := 0
	srv.SetPromptHandler(func(req PromptRequest) PromptReply {
		got = len(req.Words)
		return PromptReply{Capture: req.CaptureProbe}
	})
	base := PromptRequest{TargetID: "cc-x", Instance: "i", NativeSession: "s", Mode: "default", EventID: "e", ObservedAt: "2026-12-09T18:20:00Z", SourceBodySHA256: "d"}
	frameLen := func(words string) int {
		r := base
		r.Words = words
		data, err := json.Marshal(Request{Prompt: &r})
		if err != nil {
			t.Fatal(err)
		}
		return len(data)
	}
	overhead := frameLen("")
	for _, delta := range []int{-1, 0, 1} {
		words := strings.Repeat("x", PromptRecordBytes-overhead-len(`,"words":""`)+delta)
		got = 0
		r := base
		r.Words = words
		probe := base
		probe.EventID, probe.ObservedAt, probe.SourceBodySHA256 = "", "", ""
		probe.CaptureProbe = true
		session, _, err := OpenPromptCapture(dir, probe, 10*time.Second)
		if err == nil {
			_, err = session.Send(r, 10*time.Second)
		}
		if delta < 0 {
			if err != nil || got != len(words) {
				t.Fatalf("limit-1 JSON frame: handler=%d, err=%v", got, err)
			}
			continue
		}
		if err == nil || !strings.HasPrefix(err.Error(), "prompt report exceeds") || got != 0 {
			t.Fatalf("limit%+d JSON frame reached the server: handler=%d, err=%v", delta, got, err)
		}
	}
}

func TestPromptReportCarriesExactMultilineInput(t *testing.T) {
	dir, err := os.MkdirTemp("", "ipcp")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	srv, err := Listen(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() { _ = srv.Serve(ctx) }()
	words := "line one\nlast line\n" + strings.Repeat("x", 1100*1024)
	var got PromptRequest
	srv.SetPromptHandler(func(req PromptRequest) PromptReply {
		got = req
		return PromptReply{Capture: req.CaptureProbe}
	})
	req := PromptRequest{TargetID: "cc-example", Instance: "inst-1", NativeSession: "sess-abc",
		Mode: "default", Words: words, EventID: "event-abc", ObservedAt: "2026-12-09T18:20:00Z",
		SourceBodySHA256: "source-digest"}
	probe := req
	probe.Words, probe.EventID, probe.ObservedAt, probe.SourceBodySHA256 = "", "", "", ""
	probe.CaptureProbe = true
	session, _, err := OpenPromptCapture(dir, probe, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := session.Send(req, 5*time.Second); err != nil {
		t.Fatal(err)
	}
	if got.Words != words || got.EventID != req.EventID || got.SourceBodySHA256 != req.SourceBodySHA256 {
		t.Fatalf("prompt report changed exact input or source facts: %d bytes", len(got.Words))
	}
}
