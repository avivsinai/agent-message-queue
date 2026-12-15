package main

import (
	"errors"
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

// OpenPiPromptCapture consents and opens the exact capture connection before
// the helper reads any owner words from stdin.
func OpenPiPromptCapture(root, sessionID, target, generation string, deadline time.Time) (promptCaptureChannel, error) {
	endpoints := remotepi.PromptEndpoints(root, sessionID, target, generation)
	if len(endpoints) == 0 {
		return nil, errors.New("capture endpoint refused")
	}
	left := time.Until(deadline)
	if left <= 0 {
		return nil, errors.New("capture deadline expired")
	}
	ep := endpoints[0]
	probe := ipc.PromptRequest{TargetID: ep.Target, Instance: ep.Instance,
		NativeSession: sessionID, Harness: "pi", Mode: "interactive", CaptureProbe: true,
		WaitMS: int(left / time.Millisecond)}
	capture, reply, err := openPromptCapture(ep.StateDir, probe, left)
	if err != nil {
		return nil, err
	}
	if capture == nil || !reply.Capture {
		return nil, errors.New("capture consent refused")
	}
	return capture, nil
}

// SendPiPrompt sends words only on an already-consented connection.
func SendPiPrompt(root, sessionID, target, generation, words string, capture promptCaptureChannel, deadline time.Time) string {
	at := time.Now().UTC()
	eventID, err := format.NewMessageID(at)
	if err != nil {
		_ = capture.Close()
		return "refused"
	}
	in := claude.PromptHookInput{SessionID: sessionID, Harness: "pi", Mode: "interactive", Words: words,
		EventID: eventID, ObservedAt: at.Format(time.RFC3339Nano), SourceBodySHA256: instruction.Digest(words)}
	return reportPromptCapture(capture, target, generation, in, io.Discard, deadline).captureStatus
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

// ReportPiPrompt reports observed TUI input through the same discovery and
// two-frame capture path as the Claude hook. It returns no text to pi and
// never changes the input event.
func ReportPiPrompt(root, sessionID, target, generation, words string, deadline time.Time) string {
	at := time.Now().UTC()
	eventID, err := format.NewMessageID(at)
	if err != nil {
		return "refused"
	}
	in := claude.PromptHookInput{SessionID: sessionID, Harness: "pi", Mode: "interactive", Words: words,
		EventID: eventID, ObservedAt: at.Format(time.RFC3339Nano), SourceBodySHA256: instruction.Digest(words)}
	endpoints := remotepi.PromptEndpoints(root, sessionID, target, generation)
	if len(endpoints) == 0 {
		return "refused"
	}
	ep := endpoints[0]
	if words == "" {
		left := time.Until(deadline)
		if left <= 0 {
			return "refused"
		}
		probe := ipc.PromptRequest{TargetID: ep.Target, Instance: ep.Instance,
			NativeSession: sessionID, Harness: "pi", Mode: "interactive", CaptureProbe: true,
			WaitMS: int(left / time.Millisecond)}
		reply, err := ipc.Prompt(ep.StateDir, probe, left)
		if err == nil && reply.Capture {
			return "consented"
		}
		return "refused"
	}
	return reportPromptEndpointStatus(ep.StateDir, ep.Target, ep.Instance, in, "", io.Discard, io.Discard, deadline).captureStatus
}

func reportPromptEndpoint(stateDir, target, instance string, in claude.PromptHookInput, stub string, stdout, stderr io.Writer, deadline time.Time) string {
	reply := reportPromptEndpointStatus(stateDir, target, instance, in, stub, stdout, stderr, deadline)
	return reply.stub
}

type promptEndpointResult struct{ stub, captureStatus string }

type promptCaptureChannel interface {
	Send(ipc.PromptRequest, time.Duration) (ipc.PromptReply, error)
	Close() error
}

var openPromptCapture = func(stateDir string, req ipc.PromptRequest, within time.Duration) (promptCaptureChannel, ipc.PromptReply, error) {
	capture, reply, err := ipc.OpenPromptCapture(stateDir, req, within)
	if capture == nil {
		return nil, reply, err
	}
	return capture, reply, err
}

func reportPromptEndpointStatus(stateDir, target, instance string, in claude.PromptHookInput, stub string, stdout, stderr io.Writer, deadline time.Time) promptEndpointResult {
	left := time.Until(deadline)
	if left <= 0 {
		return promptEndpointResult{stub: stub}
	}
	captureRequest := ipc.PromptRequest{
		TargetID: target, Instance: instance, NativeSession: in.SessionID,
		Harness: in.Harness, Mode: in.Mode, WaitMS: int(left / time.Millisecond),
		Words: in.Words, EventID: in.EventID, ObservedAt: in.ObservedAt, SourceBodySHA256: in.SourceBodySHA256,
	}
	if in.Words != "" {
		if err := ipc.ValidatePromptRequest(captureRequest); err != nil {
			_, _ = fmt.Fprintf(stderr, "amq-remote: prompt report to %s failed: %v\n", target, err)
			return promptEndpointResult{stub: stub}
		}
	}
	probe := ipc.PromptRequest{
		TargetID: target, Instance: instance, NativeSession: in.SessionID,
		Harness: in.Harness, Mode: in.Mode, StubID: stub, WaitMS: int(left / time.Millisecond), CaptureProbe: true,
	}
	var reply ipc.PromptReply
	var err error
	var capture promptCaptureChannel
	if in.Words != "" && in.EventID != "" && in.SourceBodySHA256 != "" {
		capture, reply, err = openPromptCapture(stateDir, probe, left)
	} else {
		reply, err = ipc.Prompt(stateDir, probe, left)
	}
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "amq-remote: prompt report to %s failed: %v\n", target, err)
		return promptEndpointResult{stub: stub, captureStatus: "refused"}
	}
	if reply.Text != "" && stub != "" {
		_, _ = stdout.Write(claude.PromptHookOutput(stub, reply.Text))
		stub = ""
	}
	if capture == nil {
		status := "refused"
		if err != nil {
			status = "unknown"
		}
		return promptEndpointResult{stub: stub, captureStatus: status}
	}
	return reportPromptCapture(capture, target, instance, in, stderr, deadline)
}

func reportPromptCapture(capture promptCaptureChannel, target, instance string, in claude.PromptHookInput, stderr io.Writer, deadline time.Time) promptEndpointResult {
	left := time.Until(deadline)
	if left <= 0 {
		_ = capture.Close()
		return promptEndpointResult{captureStatus: "unknown"}
	}
	captureRequest := ipc.PromptRequest{
		TargetID: target, Instance: instance, NativeSession: in.SessionID,
		Harness: in.Harness, Mode: in.Mode, WaitMS: int(left / time.Millisecond),
		Words: in.Words, EventID: in.EventID, ObservedAt: in.ObservedAt, SourceBodySHA256: in.SourceBodySHA256,
	}
	contentReply, err := capture.Send(captureRequest, left)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "amq-remote: capture report to %s outcome unknown: %v\n", target, err)
		return promptEndpointResult{captureStatus: "unknown"}
	}
	status := contentReply.CaptureStatus
	if status == "" {
		status = "unknown"
	}
	return promptEndpointResult{captureStatus: status}
}
