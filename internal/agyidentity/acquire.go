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
		// The select performs no kill until this exact cancellation.
		stopErr := stopAcquireProcess(cmd)
		_ = stdout.Close()
		<-readDone
		wait := waitForStopped(waitDone)
		if !wait.completed {
			return Event{}, errors.Join(ctx.Err(), stopErr, wait.err)
		}
		inspectCtx, cancel := boundedAgyCleanupContext()
		defer cancel()
		if err := verifyAcquireStopped(inspectCtx, cmd); err != nil {
			return Event{}, errors.Join(ctx.Err(), stopErr, wait.err, err)
		}
		return Event{}, ctx.Err()
	}

	// Exactly one stop after the read. A raced prior exit makes ESRCH or,
	// on macOS, EPERM; the actual process status below distinguishes an
	// expected stopped child from a natural nonzero failure.
	stopErr := stopAcquireProcess(cmd)
	wait := waitForStopped(waitDone)
	_ = stdout.Close()
	if !wait.completed {
		return Event{}, errors.Join(stopErr, wait.err, errors.New("agy identity acquisition did not establish observed Wait status"))
	}
	// A provider's own nonzero or unrelated signal must never be hidden by
	// the controller's stop succeeding against another live group member.
	if wait.state == nil || (!wait.state.Success() && (stopErr != nil || !isRequestedAgyStop(wait.state))) {
		return Event{}, fmt.Errorf("provider agy identity acquisition exited: %w", wait.err)
	}
	inspectCtx, cancel := boundedAgyCleanupContext()
	defer cancel()
	if verifyErr := verifyAcquireStopped(inspectCtx, cmd); verifyErr != nil {
		return Event{}, errors.Join(stopErr, wait.err, verifyErr)
	}
	if read.err != nil {
		return Event{}, fmt.Errorf("acquire agy conversation identity: %w", read.err)
	}
	return read.event, nil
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
