package launch

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/avivsinai/agent-message-queue/internal/harnessidentity"
)

// agyStopDelay bounds exiting an intentionally stopped child. Initial handshake
// time belongs only to the caller context.
var agyStopDelay = 5 * time.Second

// agyAcquire starts an isolated headless child and reads only its initial
// provider identity. stderrOutput is supplied only by the managed terminal
// wrapper; recovery/ACP passes nil. Diagnostics never enter evidence values.
// An os.Pipe, rather than StdoutPipe, allows Wait to run
// without closing buffered output before the stream decoder observes it.
func agyAcquire(ctx context.Context, executable, cwd string, stderrOutput io.Writer) (event harnessidentity.AgyEvent, returnErr error) {
	if err := validateAgyAcquirePlatform(); err != nil {
		return harnessidentity.AgyEvent{}, err
	}
	cmd := exec.Command(executable, harnessidentity.AgyStreamArgs()...)
	cmd.Dir = cwd
	configureAgyAcquireProcess(cmd)
	stdout, writer, err := os.Pipe()
	if err != nil {
		return harnessidentity.AgyEvent{}, err
	}
	// Wait closes parents after reaping; a lost-style descendant may keep
	// the inherited descriptors open after its provider has completed.
	var stdoutOnce, stderrOnce sync.Once
	closeStdout := func() { stdoutOnce.Do(func() { _ = stdout.Close() }) }
	defer closeStdout()
	stderr, stderrWriter, errStderr := os.Pipe()
	if errStderr != nil {
		_ = writer.Close()
		return harnessidentity.AgyEvent{}, errStderr
	}
	closeStderr := func() { stderrOnce.Do(func() { _ = stderr.Close() }) }
	defer closeStderr()
	cmd.Stdout, cmd.Stderr = writer, stderrWriter
	if err := cmd.Start(); err != nil {
		_ = writer.Close()
		_ = stderrWriter.Close()
		return harnessidentity.AgyEvent{}, err
	}
	_ = writer.Close()
	_ = stderrWriter.Close()
	stderrDone := make(chan string, 1)
	firstDiagnostic := make(chan string, 1)
	go func() { stderrDone <- readAgyProviderStderr(stderr, firstDiagnostic) }()
	defer func() {
		if returnErr != nil {
			drainAgyProviderStderr(firstDiagnostic, stderrDone, closeStderr, stderrOutput)
		}
	}()
	streamCtx, stopScanner := context.WithCancel(ctx)
	defer stopScanner()
	stream := harnessidentity.ReadAgyStream(streamCtx, stdout, false, nil)
	readDone := make(chan agyReadOutcome, 1)
	go func() {
		event, readErr := stream.Wait(context.WithoutCancel(ctx))
		readDone <- agyReadOutcome{event, readErr}
	}()
	var read *agyReadOutcome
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
	stopResult, stopErr := stopAgyAcquireProcess(cmd)
	waitDone := make(chan agyProcessWait, 1)
	go func() {
		state, err := cmd.Process.Wait()
		if err == nil && state != nil && !state.Success() {
			err = &exec.ExitError{ProcessState: state}
		}
		waitDone <- agyProcessWait{state: state, err: err}
	}()
	wait := waitForAgyStopped(waitDone)
	closeStdout()

	if !wait.completed {
		return harnessidentity.AgyEvent{}, errors.Join(stopErr, wait.err, errors.New("agy identity acquisition did not establish observed process wait status"))
	}
	// Only a signal delivered to a pre-stop-live provider authorizes its
	// killed status. Descendant cleanup cannot excuse its independent SIGKILL.
	stoppedProvider := stopResult.liveProviderSignaled && isRequestedAgyStop(wait.state)
	if wait.state == nil || (!wait.state.Success() && !stoppedProvider) {
		return harnessidentity.AgyEvent{}, fmt.Errorf("provider agy identity acquisition exited: %w", errors.Join(wait.err, stopErr))
	}
	inspectCtx, cancel := boundedAgyCleanupContext()
	defer cancel()
	inspectErr := verifyAgyAcquireStopped(inspectCtx, cmd)
	if waitErr != nil && (read == nil || read.err != nil) {
		var cleanupErr error
		if stopErr != nil {
			cleanupErr = agyAcquisitionCleanupError{error: stopErr}
		}
		if inspectErr != nil {
			cleanupErr = errors.Join(cleanupErr, agyAcquisitionCleanupError{error: inspectErr})
		}
		return harnessidentity.AgyEvent{}, errors.Join(waitErr, cleanupErr, wait.err, inspectErr, stopErr)
	}
	if stopErr != nil || inspectErr != nil {
		return harnessidentity.AgyEvent{}, errors.Join(stopErr, inspectErr)
	}
	if read == nil || read.err != nil {
		return harnessidentity.AgyEvent{}, errors.New("agy exited before its init event")
	}
	return read.event, nil
}

type agyProcessWait struct {
	state *os.ProcessState
	err   error
}

type agyReadOutcome struct {
	event harnessidentity.AgyEvent
	err   error
}

type agyWaitOutcome struct {
	completed bool
	state     *os.ProcessState
	err       error
}

func waitForAgyStopped(result <-chan agyProcessWait) agyWaitOutcome {
	select {
	case result, ok := <-result:
		if !ok {
			return agyWaitOutcome{err: errors.New("agy identity acquisition wait channel closed")}
		}
		return agyWaitOutcome{completed: true, state: result.state, err: result.err}
	case <-time.After(agyStopDelay):
		return agyWaitOutcome{err: errors.New("agy identity acquisition did not observe Wait within " + agyStopDelay.String())}
	}
}

func boundedAgyCleanupContext() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), agyStopDelay)
}

// drainAgyProviderStderr gives buffered diagnostics a short EOF grace. Closing
// the read end then releases a reader whose writer escaped the stopped group.
func drainAgyProviderStderr(firstDiagnostic, done <-chan string, closeReader func(), output io.Writer) {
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
	writeAgyProviderStderr(output, diagnostic)
}

type agyWaitingForConversationError struct{ error }

func (e agyWaitingForConversationError) Error() string { return e.error.Error() }

func (e agyWaitingForConversationError) Unwrap() error { return e.error }

type agyAcquisitionCleanupError struct{ error }

// agyWaitingForConversation marks an already proven child-stop and post-Wait
// inspection. Other deadlines are not displayed with this waiting text.
// Errors from proving that stop are never relabeled as an init wait.
func agyWaitingForConversation(err error) error {
	if !errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	var failed agyAcquisitionCleanupError
	if errors.As(err, &failed) {
		return err
	}
	return agyWaitingForConversationError{error: err}
}

type agyAcquisitionDeadlineErr struct {
	text  string
	cause error
}

func (e agyAcquisitionDeadlineErr) Error() string { return e.text }

func (e agyAcquisitionDeadlineErr) Unwrap() error { return e.cause }

// agyAcquisitionDeadlineError names the provider's init-conversation_id
// handshake instead of relying on a context's timer text. It preserves all
// underlying identity/lifecycle errors for errors.Is / errors.As callers.
func agyAcquisitionDeadlineError(bound time.Duration, err error) error {
	if !errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	var pending agyWaitingForConversationError
	if !errors.As(err, &pending) {
		return err
	}
	text := fmt.Sprintf("Google CLI did not report its conversation within %s", bound)
	return agyAcquisitionDeadlineErr{text: text, cause: err}
}

// readAgyProviderStderr retains one first non-empty diagnostic line only
// while draining all later input until EOF. Retention is bounded, not the
// provider's pipe capacity. It is neither returned nor persisted.
func readAgyProviderStderr(reader io.Reader, firstDiagnostic chan<- string) string {
	buf := bufio.NewReaderSize(reader, 4096)
	var line strings.Builder
	var text string
	for {
		r, _, err := buf.ReadRune()
		if err != nil {
			if text == "" {
				text = strings.TrimSpace(line.String())
			}
			return text
		}
		if text != "" {
			continue
		}
		if r == '\n' || r == '\r' {
			text = strings.TrimSpace(line.String())
			line.Reset()
			if text != "" && firstDiagnostic != nil {
				firstDiagnostic <- text
			}
			continue
		}
		if unicode.IsControl(r) || unicode.In(r, unicode.Cf) || line.Len() >= 200 {
			continue
		}
		if strings.TrimSpace(line.String()) == "" && unicode.IsSpace(r) {
			continue
		}
		if line.Len()+len(string(r)) <= 200 {
			line.WriteRune(r)
		}
	}
}

// writeAgyProviderStderr owns the only destination allowed for the provider
// wording. This output path is separate from returned and stored errors.
func writeAgyProviderStderr(w io.Writer, line string) {
	if w != nil && line != "" {
		_, _ = fmt.Fprintf(w, "Google CLI said: %s\n", line)
	}
}
