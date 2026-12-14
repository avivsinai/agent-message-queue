//go:build unix

package main

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/instruction"
	"github.com/avivsinai/agent-message-queue/internal/remote/claude"
	"github.com/avivsinai/agent-message-queue/internal/remote/ipc"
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
