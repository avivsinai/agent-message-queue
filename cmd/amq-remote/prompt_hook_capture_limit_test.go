//go:build unix

package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/instruction"
	"github.com/avivsinai/agent-message-queue/internal/remote/claude"
	"github.com/avivsinai/agent-message-queue/internal/remote/ipc"
	"github.com/avivsinai/agent-message-queue/internal/remote/manifest"
	"github.com/avivsinai/agent-message-queue/internal/testenv"
)

func TestPromptHookDoesNotTransmitInputWithoutCaptureApproval(t *testing.T) {
	calls := make(chan ipc.PromptRequest, 2)
	home := promptHookEndpoint(t, func(r ipc.PromptRequest) ipc.PromptReply {
		calls <- r
		return ipc.PromptReply{}
	})
	in := claude.PromptHookInput{SessionID: "sess-abc", Mode: "default", Words: "private owner words",
		EventID: "event-private", ObservedAt: "2026-01-02T03:04:05Z", SourceBodySHA256: instruction.Digest("private owner words")}
	var out, warnings bytes.Buffer
	reportPrompt(home, in, &out, &warnings, time.Now().Add(promptHookBudget))
	if len(calls) != 1 {
		t.Fatalf("unapproved capture sent %d requests, want one metadata probe", len(calls))
	}
	got := <-calls
	if got.Words != "" || got.EventID != "" || got.SourceBodySHA256 != "" {
		t.Fatalf("unapproved capture received owner input: %#v", got)
	}
	if got.TargetID == "" || got.Instance == "" || got.NativeSession != in.SessionID || got.Mode != in.Mode {
		t.Fatalf("metadata-only report lost its routing facts: %#v", got)
	}
}

func TestPromptHookChannelChangeDoesNotSendInput(t *testing.T) {
	home := t.TempDir()
	stateDir := testenv.ShortSocketDir(t, "amqh")
	dir := filepath.Join(home, ".claude", "sessions", "amq-bound", "sess-abc")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	loc, err := json.Marshal(map[string]string{"state_dir": stateDir, "target": "cc-1"})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "inst-1"), loc, 0o600); err != nil {
		t.Fatal(err)
	}
	socket := manifest.EndpointSocketPath(stateDir)
	first, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	probes := make(chan ipc.PromptRequest, 1)
	replacementInput := make(chan ipc.PromptRequest, 1)
	serverDone := make(chan struct{})
	go func() {
		defer close(serverDone)
		conn, err := first.Accept()
		if err != nil {
			return
		}
		line, err := bufio.NewReader(conn).ReadBytes('\n')
		if err != nil {
			_ = conn.Close()
			return
		}
		var req ipc.Request
		if json.Unmarshal(bytes.TrimSpace(line), &req) == nil && req.Prompt != nil {
			probes <- *req.Prompt
		}
		_ = first.Close()
		_ = os.Remove(socket)
		replacement, err := net.Listen("unix", socket)
		if err != nil {
			_ = conn.Close()
			return
		}
		defer func() { _ = replacement.Close() }()
		_, _ = conn.Write([]byte("{\"reply\":{\"capture\":true}}\n"))
		_ = conn.Close()
		_ = replacement.(*net.UnixListener).SetDeadline(time.Now().Add(500 * time.Millisecond))
		second, err := replacement.Accept()
		if err != nil {
			return
		}
		defer func() { _ = second.Close() }()
		line, err = bufio.NewReader(second).ReadBytes('\n')
		req = ipc.Request{}
		if err == nil && json.Unmarshal(bytes.TrimSpace(line), &req) == nil && req.Prompt != nil {
			replacementInput <- *req.Prompt
		}
		_, _ = second.Write([]byte("{\"reply\":{}}\n"))
	}()
	t.Cleanup(func() {
		_ = first.Close()
		_ = os.Remove(socket)
		<-serverDone
	})
	words := "private words must stay on the consent channel"
	in := claude.PromptHookInput{SessionID: "sess-abc", Mode: "default", Words: words,
		EventID: "event-channel-change", ObservedAt: "2026-01-02T03:04:05Z", SourceBodySHA256: instruction.Digest(words)}
	var out, warnings bytes.Buffer
	reportPrompt(home, in, &out, &warnings, time.Now().Add(promptHookBudget))
	probe := <-probes
	if probe.Words != "" || probe.EventID != "" || probe.SourceBodySHA256 != "" {
		t.Fatalf("probe carried owner input: %#v", probe)
	}
	select {
	case got := <-replacementInput:
		t.Fatalf("replacement channel received owner input: %#v", got)
	default:
	}
}

func TestPromptHookWorstCaseInteractiveFrameArrives(t *testing.T) {
	calls := make(chan ipc.PromptRequest, 1)
	home := promptHookEndpoint(t, func(r ipc.PromptRequest) ipc.PromptReply {
		if r.Words != "" {
			calls <- r
		}
		return ipc.PromptReply{Capture: true}
	})
	words := strings.Repeat("\x00", instruction.MaxPromptBytes)
	in := claude.PromptHookInput{SessionID: "sess-abc", Mode: "default", Words: words,
		EventID: "event-limit", ObservedAt: "2026-01-02T03:04:05Z", SourceBodySHA256: instruction.Digest(words)}
	var out, warnings bytes.Buffer
	reportPrompt(home, in, &out, &warnings, time.Now().Add(promptHookBudget))
	select {
	case got := <-calls:
		if got.Words != words {
			t.Fatalf("worst-case prompt changed: got %d bytes, want %d", len(got.Words), len(words))
		}
	default:
		t.Fatal("worst-case interactive frame did not reach the endpoint")
	}
	if warnings.Len() != 0 {
		t.Fatalf("valid worst-case frame warned: %q", warnings.String())
	}
}

func TestPromptHookOversizeFrameWarnsWithoutBlocking(t *testing.T) {
	calls := make(chan ipc.PromptRequest, 1)
	home := promptHookEndpoint(t, func(r ipc.PromptRequest) ipc.PromptReply {
		if r.Words != "" {
			calls <- r
		}
		return ipc.PromptReply{}
	})
	in := claude.PromptHookInput{SessionID: "sess-abc", Mode: "default",
		Words: strings.Repeat("\x00", 2*instruction.MaxPromptBytes)}
	var out, warnings bytes.Buffer
	reportPrompt(home, in, &out, &warnings, time.Now().Add(promptHookBudget))
	if len(calls) != 0 {
		t.Fatal("oversize frame reached the prompt handler")
	}
	if !strings.Contains(warnings.String(), "prompt report") || !strings.Contains(warnings.String(), "exceeds") {
		t.Fatalf("oversize prompt failure was not visible: %q", warnings.String())
	}
	if strings.Contains(warnings.String(), in.Words) {
		t.Fatal("warning copied owner prompt text")
	}
}
