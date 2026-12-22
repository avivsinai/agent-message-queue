package agyidentity

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sync"
	"time"
)

// StopDelay bounds exiting an intentionally stopped child. Initial handshake
// time belongs only to the caller context.
var StopDelay = 5 * time.Second

// Acquire starts an isolated headless child and reads only its initial
// provider identity. stderrOutput is supplied only by the managed terminal
// wrapper; recovery/ACP passes nil. Diagnostics never enter evidence values.
// An os.Pipe, rather than StdoutPipe, allows Wait to run
// without closing buffered output before the stream decoder observes it.
func Acquire(ctx context.Context, executable, cwd string, stderrOutput io.Writer) (Event, error) {
	return acquire(ctx, executable, cwd, stderrOutput)
}

func acquire(ctx context.Context, executable, cwd string, stderrOutput io.Writer) (event Event, returnErr error) {
	if err := validateAcquirePlatform(); err != nil {
		return Event{}, err
	}
	cmd := exec.Command(executable, StreamArgs()...)
	cmd.Dir = cwd
	configureAcquireProcess(cmd)
	stdout, writer, err := os.Pipe()
	if err != nil {
		return Event{}, err
	}
	// Wait closes parents after reaping; a lost-style descendant may keep
	// the inherited descriptors open after its provider has completed.
	var stdoutOnce, stderrOnce sync.Once
	closeStdout := func() { stdoutOnce.Do(func() { _ = stdout.Close() }) }
	defer closeStdout()
	stderr, stderrWriter, errStderr := os.Pipe()
	if errStderr != nil {
		_ = writer.Close()
		return Event{}, errStderr
	}
	closeStderr := func() { stderrOnce.Do(func() { _ = stderr.Close() }) }
	defer closeStderr()
	cmd.Stdout, cmd.Stderr = writer, stderrWriter
	if err := cmd.Start(); err != nil {
		_ = writer.Close()
		_ = stderrWriter.Close()
		return Event{}, err
	}
	_ = writer.Close()
	_ = stderrWriter.Close()
	stderrDone := make(chan string, 1)
	firstDiagnostic := make(chan string, 1)
	go func() { stderrDone <- readProviderStderr(stderr, firstDiagnostic) }()
	defer func() {
		if returnErr != nil {
			drainProviderStderr(firstDiagnostic, stderrDone, closeStderr, stderrOutput)
		}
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
		// Prefer an init event already available when the wait ended.
		select {
		case result := <-readDone:
			read = &result
		default:
		}
	}
	waitErr := ctx.Err()
	// Stop while the initialized owned-group identity is still held. This is
	// the sole positive-stop authority: a later read-only probe cannot kill.
	stopResult, stopErr := stopAcquireProcess(cmd)
	waitDone := make(chan processWait, 1)
	go func() {
		state, err := cmd.Process.Wait()
		if err == nil && state != nil && !state.Success() {
			err = &exec.ExitError{ProcessState: state}
		}
		waitDone <- processWait{state: state, err: err}
	}()
	wait := waitForStopped(waitDone)
	closeStdout()
	if !wait.completed {
		return Event{}, errors.Join(stopErr, wait.err, errors.New("agy identity acquisition did not establish observed process wait status"))
	}
	// Only a signal delivered to a pre-stop-live provider authorizes its
	// killed status. Descendant cleanup cannot excuse its independent SIGKILL.
	stoppedProvider := stopResult.liveProviderSignaled && isRequestedAgyStop(wait.state)
	if wait.state == nil || (!wait.state.Success() && !stoppedProvider) {
		return Event{}, fmt.Errorf("provider agy identity acquisition exited: %w", errors.Join(wait.err, stopErr))
	}
	inspectCtx, cancel := boundedAgyCleanupContext()
	defer cancel()
	inspectErr := verifyAcquireStopped(inspectCtx, cmd)
	if waitErr != nil && (read == nil || read.err != nil) {
		var cleanupErr error
		if stopErr != nil {
			cleanupErr = acquisitionCleanupError{error: stopErr}
		}
		if inspectErr != nil {
			cleanupErr = errors.Join(cleanupErr, acquisitionCleanupError{error: inspectErr})
		}
		return Event{}, errors.Join(waitErr, cleanupErr, wait.err, inspectErr, stopErr)
	}
	if stopErr != nil || inspectErr != nil {
		return Event{}, errors.Join(stopErr, inspectErr)
	}
	if read == nil || read.err != nil {
		return Event{}, errors.New("agy exited before its init event")
	}
	return read.event, nil
}

type processWait struct {
	state *os.ProcessState
	err   error
}

type readOutcome struct {
	event Event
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

// drainProviderStderr gives buffered diagnostics a short EOF grace. Closing
// the read end then releases a reader whose writer escaped the stopped group.
func drainProviderStderr(firstDiagnostic, done <-chan string, closeReader func(), output io.Writer) {
	var diagnostic string
	select {
	case diagnostic = <-firstDiagnostic:
	case diagnostic = <-done:
	case <-time.After(100 * time.Millisecond):
		closeReader()
		select {
		case diagnostic = <-firstDiagnostic:
		case diagnostic = <-done:
		}
	}
	writeProviderStderr(output, diagnostic)
}
