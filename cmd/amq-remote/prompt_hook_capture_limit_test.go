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

func TestPromptHookWorstCaseInteractiveFrameArrives(t *testing.T) {
	calls := make(chan ipc.PromptRequest, 1)
	home := promptHookEndpoint(t, func(r ipc.PromptRequest) ipc.PromptReply {
		calls <- r
		return ipc.PromptReply{}
	})
	words := strings.Repeat("\x00", instruction.MaxPromptBytes)
	in := claude.PromptHookInput{SessionID: "sess-abc", Mode: "default", Words: words}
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
		calls <- r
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
