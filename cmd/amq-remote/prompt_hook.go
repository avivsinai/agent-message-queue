package main

import (
	"fmt"
	"io"
	"os"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/instruction"
	"github.com/avivsinai/agent-message-queue/internal/remote/claude"
	"github.com/avivsinai/agent-message-queue/internal/remote/ipc"
	remotepi "github.com/avivsinai/agent-message-queue/internal/remote/pi"
)

// promptHookBudget bounds the prompt hook's whole run: the read of its input
// and every call to an endpoint. The installed hook timeout is longer.
const promptHookBudget = 4 * time.Second

// promptHook is the receiver of AMQ's UserPromptSubmit hook for Claude Code.
// It decides nothing: it reports the prompt (its session, the permission
// mode the harness gave it, and the stub id when the prompt is a granted
// stub) to every endpoint that serves the session, and prints the text the
// first endpoint gives as the prompt's added context. It always returns 0 so
// a prompt is never blocked. Report failures warn on stderr without copying
// prompt text.
func promptHook(home string, stdin io.Reader, stdout io.Writer, newMessageID func(time.Time) (string, error)) int {
	defer func() { _ = recover() }()
	deadline := time.Now().Add(promptHookBudget)
	read := make(chan claude.PromptHookInput, 1)
	go func() {
		defer func() { _ = recover() }()
		if in, ok := claude.ParsePromptHookInput(stdin); ok {
			read <- in
		}
		close(read)
	}()
	var in claude.PromptHookInput
	timer := time.NewTimer(time.Until(deadline))
	defer timer.Stop()
	select {
	case got, ok := <-read:
		if !ok {
			return 0
		}
		in = got
	case <-timer.C:
		return 0
	}
	if in.Words != "" {
		at := time.Now().UTC()
		id, err := newMessageID(at)
		if err == nil {
			in.EventID = id
			in.ObservedAt = at.Format(time.RFC3339Nano)
		}
	}
	reportPrompt(home, in, stdout, os.Stderr, deadline)
	return 0
}

// reportPrompt reports the prompt in to every endpoint that serves its
// session and prints the text the first one gives, all within deadline, the
// one deadline of the hook's run: the discovery of the endpoints spends it
// too, and every call gets only what is left, so once it is used up no call
// is made and nothing is printed.
func reportPrompt(home string, in claude.PromptHookInput, stdout, stderr io.Writer, deadline time.Time) {
	stub := in.StubID
	for _, ep := range claude.PromptEndpoints(home, in.SessionID) {
		stub = reportPromptEndpoint(ep.StateDir, ep.Target, ep.Instance, in, stub, stdout, stderr, deadline)
	}
}

// ReportPiPrompt reports typed pi input through the same discovery and
// two-frame capture path as the Claude hook. It returns no text to pi and
// never changes the input event.
func ReportPiPrompt(root, sessionID, target, generation, words string, deadline time.Time) {
	at := time.Now().UTC()
	eventID, err := format.NewMessageID(at)
	if err != nil {
		return
	}
	in := claude.PromptHookInput{SessionID: sessionID, Harness: "pi", Mode: "interactive", Words: words,
		EventID: eventID, ObservedAt: at.Format(time.RFC3339Nano), SourceBodySHA256: instruction.Digest(words)}
	for _, ep := range remotepi.PromptEndpoints(root, sessionID, target, generation) {
		reportPromptEndpoint(ep.StateDir, ep.Target, ep.Instance, in, "", io.Discard, io.Discard, deadline)
	}
}

func reportPromptEndpoint(stateDir, target, instance string, in claude.PromptHookInput, stub string, stdout, stderr io.Writer, deadline time.Time) string {
	left := time.Until(deadline)
	if left <= 0 {
		return stub
	}
	captureRequest := ipc.PromptRequest{
		TargetID: target, Instance: instance, NativeSession: in.SessionID,
		Harness: in.Harness, Mode: in.Mode, WaitMS: int(left / time.Millisecond),
		Words: in.Words, EventID: in.EventID, ObservedAt: in.ObservedAt, SourceBodySHA256: in.SourceBodySHA256,
	}
	if in.Words != "" {
		if err := ipc.ValidatePromptRequest(captureRequest); err != nil {
			_, _ = fmt.Fprintf(stderr, "amq-remote: prompt report to %s failed: %v\n", target, err)
			return stub
		}
	}
	probe := ipc.PromptRequest{
		TargetID: target, Instance: instance, NativeSession: in.SessionID,
		Harness: in.Harness, Mode: in.Mode, StubID: stub, WaitMS: int(left / time.Millisecond), CaptureProbe: true,
	}
	var reply ipc.PromptReply
	var err error
	var capture *ipc.PromptCaptureSession
	if in.Words != "" && in.EventID != "" && in.SourceBodySHA256 != "" {
		capture, reply, err = ipc.OpenPromptCapture(stateDir, probe, left)
	} else {
		reply, err = ipc.Prompt(stateDir, probe, left)
	}
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "amq-remote: prompt report to %s failed: %v\n", target, err)
		return stub
	}
	if reply.Text != "" && stub != "" {
		_, _ = stdout.Write(claude.PromptHookOutput(stub, reply.Text))
		stub = ""
	}
	if capture == nil {
		return stub
	}
	left = time.Until(deadline)
	if left <= 0 {
		_ = capture.Close()
		return stub
	}
	captureRequest.WaitMS = int(left / time.Millisecond)
	_, err = capture.Send(captureRequest, left)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "amq-remote: capture report to %s failed: %v\n", target, err)
	}
	return stub
}
