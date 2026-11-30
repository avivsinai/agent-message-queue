package agyidentity

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"time"
)

// StopDelay bounds exiting an intentionally stopped child. Initial handshake
// time belongs only to the caller context.
var StopDelay = 5 * time.Second

// Acquire starts an isolated headless child and reads only its initial
// provider identity. An os.Pipe, rather than StdoutPipe, allows Wait to run
// without closing buffered output before the stream decoder observes it.
func Acquire(ctx context.Context, executable, cwd string) (Event, error) {
	cmd := exec.Command(executable, StreamArgs()...)
	cmd.Dir = cwd
	cmd.Stderr = io.Discard
	configureAcquireProcess(cmd)
	stdout, writer, err := os.Pipe()
	if err != nil {
		return Event{}, err
	}
	defer func() { _ = stdout.Close() }()
	cmd.Stdout = writer
	if err := cmd.Start(); err != nil {
		_ = writer.Close()
		return Event{}, err
	}
	_ = writer.Close()
	waitDone := make(chan processWait, 1)
	go func() {
		state, err := cmd.Process.Wait()
		if err == nil && state != nil && !state.Success() {
			err = &exec.ExitError{ProcessState: state}
		}
		waitDone <- processWait{state: state, err: err}
	}()
	streamCtx, stopScanner := context.WithCancel(ctx)
	defer stopScanner()
	stream := Read(streamCtx, stdout, false, nil)
	readDone := make(chan readOutcome, 1)
	go func() {
		event, readErr := stream.Wait(context.WithoutCancel(ctx))
		readDone <- readOutcome{event, readErr}
	}()
	var read *readOutcome
	select {
	case result := <-readDone:
		read = &result
	case <-ctx.Done():
		// cancellation uses the same single-stop path below.
	}
	// Initial provider output can arrive before a rapid natural exit or
	// before a long-lived session. Host-like grace sees natural exit first;
	// no pending startup clock is accidentally used here.
	var early *processWait
	if read != nil && ctx.Err() == nil {
		timer := time.NewTimer(500 * time.Millisecond)
		select {
		case w := <-waitDone:
			early = &w
		case <-timer.C:
		}
		if !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
	} else {
		// Explicit stop and no model turn on cancellation.
		_ = stdout.Close()
	}
	stopErr := stopAcquireProcess(cmd)
	wait := waitAfterOptionalEarlyExit(waitDone, early)
	_ = stdout.Close()
	if ctxErr := ctx.Err(); ctxErr != nil {
		return Event{}, errors.Join(ctxErr, stopErr, wait.err)
	}
	if !wait.completed {
		return Event{}, errors.Join(stopErr, wait.err, errors.New("agy identity acquisition did not establish observed process wait status"))
	}
	// Only the one controller-requested SIGKILL defeats provider status.
	if wait.state == nil || (!wait.state.Success() && (stopErr != nil || !isRequestedAgyStop(wait.state))) {
		return Event{}, fmt.Errorf("provider agy identity acquisition exited: %w", wait.err)
	}
	inspectCtx, cancel := boundedAgyCleanupContext()
	defer cancel()
	if err := verifyAcquireStopped(inspectCtx, cmd); err != nil {
		return Event{}, errors.Join(stopErr, wait.err, err)
	}
	if read == nil || read.err != nil {
		return Event{}, errors.New("agy exited before its init event")
	}
	return read.event, nil
}

func waitAfterOptionalEarlyExit(channel <-chan processWait, early *processWait) waitOutcome {
	if early != nil {
		return waitOutcome{completed: true, state: early.state, err: early.err}
	}
	return waitForStopped(channel)
}

type readOutcome struct {
	event Event
	err   error
}

type processWait struct {
	state *os.ProcessState
	err   error
}

type waitOutcome struct {
	completed bool
	state     *os.ProcessState
	err       error
}

func waitForStopped(result <-chan processWait) waitOutcome {
	select {
	case result, ok := <-result:
		if !ok {
			return waitOutcome{err: errors.New("agy identity acquisition wait channel closed")}
		}
		return waitOutcome{completed: true, state: result.state, err: result.err}
	case <-time.After(StopDelay):
		return waitOutcome{err: errors.New("agy identity acquisition did not observe Wait within " + StopDelay.String())}
	}
}

func boundedAgyCleanupContext() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), StopDelay)
}
