//go:build unix

package launch

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/harnessidentity"
)

func agyAcquireTestFixture(t *testing.T, body string) string {
	t.Helper()
	root := t.TempDir()
	path := filepath.Join(root, "agy-acquire")
	if err := os.WriteFile(path, []byte("#!/bin/sh\nset -eu\n"+body), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestAgyAcquireStopsAndReapsProviderStillRunningAfterInit(t *testing.T) {
	// Codex n07j finding 1: an expected stop is not a provider error.
	exe := agyAcquireTestFixture(t, `printf '%s\n' '{"event":"init","conversation_id":"034db48d-88f0-42cb-9a5d-23224a12bb3b"}'
sleep 5
`)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	event, err := agyAcquire(ctx, exe, t.TempDir(), nil)
	if err != nil || event.ConversationID != "034db48d-88f0-42cb-9a5d-23224a12bb3b" {
		t.Fatalf("agyAcquire() = %#v, %v", event, err)
	}
}

func TestAgyAcquireDoesNotWaitOnDescendantHoldingStdout(t *testing.T) {
	// Codex n07j finding 2: WaitDelay does not cancel synchronous StdoutPipe.
	exe := agyAcquireTestFixture(t, `trap '' TERM
sleep 30 &
printf '%s\n' '{"event":"user","conversation_id":"not-identity"}'
sleep 30 &
wait
`)
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := agyAcquire(ctx, exe, t.TempDir(), nil)
	if err == nil || time.Since(start) > 20*time.Second {
		t.Fatalf("agyAcquire() = %v, elapsed %v", err, time.Since(start))
	}
}

func TestAgyAcquireAllowsCallerHandshakeDeadline(t *testing.T) {
	// Codex review 2: cleanup's clock starts after identity, not after spawn.
	exe := agyAcquireTestFixture(t, `sleep 1.4
printf '%s\n' '{"event":"init","conversation_id":"034db48d-88f0-42cb-9a5d-23224a12bb3b"}'
exec sleep 5
`)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	if _, err := agyAcquire(ctx, exe, t.TempDir(), nil); err != nil {
		t.Fatal(err)
	}
}

func TestAgyAcquireRejectsIndependentNonzeroExit(t *testing.T) {
	// Codex review 2: observed identity never masks a natural exit 23.
	exe := agyAcquireTestFixture(t, `printf '%s\n' '{"event":"init","conversation_id":"034db48d-88f0-42cb-9a5d-23224a12bb3b"}'
exit 23
`)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	if _, err := agyAcquire(ctx, exe, t.TempDir(), nil); err == nil {
		t.Fatal("wanted provider exit refusal")
	}
}

func TestAgyAcquireMultiframeInitHasNoDisconnectedSink(t *testing.T) {
	// Codex n07j-r3: nine pre-init events must not stop a host-free acquire.
	exe := agyAcquireTestFixture(t, `i=0
while [ "$i" -lt 9 ]; do printf '%s\n' '{"event":"notice"}'; i=$((i + 1)); done
printf '%s\n' '{"event":"init","conversation_id":"034db48d-88f0-42cb-9a5d-23224a12bb3b"}'
`)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	e, err := agyAcquire(ctx, exe, t.TempDir(), nil)
	if err != nil || e.ConversationID == "" {
		t.Fatalf("agyAcquire = %v, %v", e, err)
	}
}

func TestAgyAcquireRefusesExitedWrapperWithOwnedDescendant(t *testing.T) {
	// Codex n07j-r3: a wrapper exit 23 stays fatal despite its live helper.
	exe := agyAcquireTestFixture(t, `(
sleep .20
printf '%s\n' '{"event":"init","conversation_id":"034db48d-88f0-42cb-9a5d-23224a12bb3b"}'
exec sleep 2
) &
exit 23
`)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	if e, err := agyAcquire(ctx, exe, t.TempDir(), nil); err == nil || !strings.Contains(err.Error(), "provider agy identity acquisition exited") {
		t.Fatalf("wanted wrapper exit refusal; event=%#v, error=%v", e, err)
	}
}

func TestAgyAcquireRejectsIndependentProviderSIGKILLBeforeStop(t *testing.T) {
	// Codex r6: a provider's own kill cannot substitute for our authorized stop.
	exe := agyAcquireTestFixture(t, `printf '%s\n' '{"event":"init","conversation_id":"034db48d-88f0-42cb-9a5d-23224a12bb3b"}'
kill -KILL "$$"
`)
	probeDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(probeDir, "ps"), []byte("#!/bin/sh\n/bin/sleep 0.10\nexec /bin/ps \"$@\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", probeDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	if got, err := agyAcquire(ctx, exe, t.TempDir(), nil); err == nil || !strings.Contains(err.Error(), "provider agy identity acquisition exited") {
		t.Fatalf("acquisition accepted independently killed provider; id=%q, error=%v", got.ConversationID, err)
	}
}

// agyExpiringContext reports a deadline when done closes, so the fixture needs
// no wall clock to exercise acquisition's deadline error path.
type agyExpiringContext struct {
	context.Context
	done chan struct{}
}

func (c agyExpiringContext) Done() <-chan struct{} { return c.done }

func (c agyExpiringContext) Err() error {
	select {
	case <-c.done:
		return context.DeadlineExceeded
	default:
		return nil
	}
}

func TestAgyAcquireDeadlineNamesConversationHandshake(t *testing.T) {
	dir := t.TempDir()
	ready := filepath.Join(dir, "diagnostic-ready")
	t.Setenv("AMQ_TEST_DIAGNOSTIC_READY", ready)
	provider := agyAcquireTestFixture(t, `printf 'Authentication required\nsecond-line must not be kept\n' >&2
: > "$AMQ_TEST_DIAGNOSTIC_READY"
exec /bin/sleep 30`)
	var pane bytes.Buffer
	done := make(chan struct{})
	var expire sync.Once
	defer expire.Do(func() { close(done) })
	ctx := agyExpiringContext{Context: t.Context(), done: done}
	acquired := make(chan error, 1)
	go func() {
		_, err := agyAcquire(ctx, provider, dir, &pane)
		acquired <- err
	}()
	waitForAgyFixtureMarker(t, ready)
	expire.Do(func() { close(done) })
	err := <-acquired
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("agyAcquire error = %v", err)
	}
	err = agyAcquisitionDeadlineError(15*time.Second, agyWaitingForConversation(err))
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("refusal lost its deadline error chain")
	}
	if err.Error() != "Google CLI did not report its conversation within 15s" {
		t.Fatalf("acquisition deadline gives no actionable handshake explanation: %v", err)
	}
	if pane.String() != "Google CLI said: Authentication required\n" {
		t.Fatalf("pane diagnostic = %q", pane.String())
	}
	// Peer review of exact head 794f7a3f reproduced leading-space loss and
	// the multibyte limit boundary with these two direct reader inputs.
	for input, want := range map[string]string{
		strings.Repeat(" ", 600) + "Authentication required": "Authentication required",
		strings.Repeat("a", 199) + "é":                       strings.Repeat("a", 199),
	} {
		if got := readAgyProviderStderr(strings.NewReader(input), nil); got != want {
			t.Errorf("bounded first diagnostic = %q, want %q", got, want)
		}
	}

	// Codex's gate reproduction at 6f3049ec: a completed first diagnostic
	// must not stop stderr draining before provider init.
	exe := agyAcquireTestFixture(t, `printf '%s\n' 'Startup notice' >&2
/usr/bin/head -c 524288 /dev/zero >&2
printf '%s\n' '{"event":"init","conversation_id":"034db48d-88f0-42cb-9a5d-23224a12bb3b"}'
exec /bin/sleep 30`)
	ctx2, cancel2 := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel2()
	result, initErr := agyAcquire(ctx2, exe, t.TempDir(), nil)
	if initErr != nil || result.ConversationID != "034db48d-88f0-42cb-9a5d-23224a12bb3b" {
		t.Fatalf("stderr backpressure blocked init: %#v, %v", result, initErr)
	}

	// Codex a0c10fa3 post-stream proof: an observed valid init cannot be
	// expelled by a separate independent cleanup clock crossing the deadline.
	id := "034db48d-88f0-42cb-9a5d-23224a12bb3b"
	marker := filepath.Join(dir, "init-entered")
	release := filepath.Join(dir, "init-release")
	t.Setenv("AMQ_GATE_PS_ENTERED", marker)
	t.Setenv("AMQ_GATE_PS_RELEASE", release)
	if writeErr := os.WriteFile(filepath.Join(dir, "ps"), []byte(`#!/bin/sh
: > "$AMQ_GATE_PS_ENTERED"
n=0; while [ "$n" -lt 7000 ] && [ ! -e "$AMQ_GATE_PS_RELEASE" ]; do /bin/sleep 0.001; n=$((n+1)); done
[ -e "$AMQ_GATE_PS_RELEASE" ] || exit 1
exec /bin/ps "$@"
`), 0o700); writeErr != nil {
		t.Fatal(writeErr)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	exe = agyAcquireTestFixture(t, `printf '%s\n' '{"event":"init","conversation_id":"`+id+`"}'
exec /bin/sleep 30`)
	ctx3, cancel3 := context.WithCancel(t.Context())
	defer cancel3()
	type acquireResult struct {
		event harnessidentity.AgyEvent
		err   error
	}
	finished := make(chan acquireResult, 1)
	go func() {
		got, stopErr := agyAcquire(ctx3, exe, dir, nil)
		finished <- acquireResult{got, stopErr}
	}()
	// Only agyAcquire's process inspection can create this marker. Cancel while
	// that inspection is in progress, then let its real ps result through.
	waitForAgyFixtureMarker(t, marker)
	cancel3()
	if err := os.WriteFile(release, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	got := <-finished
	if got.err != nil || got.event.ConversationID != id {
		t.Fatalf("completed init discarded during cleanup: %#v, %v", got.event, got.err)
	}

	// A clean provider exit without init must retain its own cause when the
	// caller deadline expires only while agyAcquire inspects the stopped process.
	exitEntered := filepath.Join(dir, "exit-entered")
	exitRelease := filepath.Join(dir, "exit-release")
	t.Setenv("AMQ_GATE_PS_ENTERED", exitEntered)
	t.Setenv("AMQ_GATE_PS_RELEASE", exitRelease)
	exe = agyAcquireTestFixture(t, `exit 0`)
	done = make(chan struct{})
	ctx = agyExpiringContext{Context: t.Context(), done: done}
	finished = make(chan acquireResult, 1)
	go func() {
		got, stopErr := agyAcquire(ctx, exe, dir, nil)
		finished <- acquireResult{got, stopErr}
	}()
	waitForAgyFixtureMarker(t, exitEntered)
	close(done)
	if err := os.WriteFile(exitRelease, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	got = <-finished
	if got.err == nil || got.err.Error() != "agy exited before its init event" || errors.Is(got.err, context.DeadlineExceeded) {
		t.Fatalf("clean exit cause = %v", got.err)
	}
}

func waitForAgyFixtureMarker(t *testing.T, path string) {
	t.Helper()
	deadline := time.Now().Add(60 * time.Second)
	for {
		if _, err := os.Stat(path); err == nil {
			return
		} else if !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		if time.Now().After(deadline) {
			t.Fatalf("fixture marker %q did not appear", path)
		}
		time.Sleep(time.Millisecond)
	}
}

func TestAgyAcquireErrorDoesNotWaitForEscapedStderrDescendant(t *testing.T) {
	// PR #2829 r1: wait for the detached descendant to retain only stderr.
	dir := t.TempDir()
	ready := filepath.Join(dir, "ready")
	exited := filepath.Join(dir, "holder-exited")
	release := filepath.Join(dir, "release-holder")
	provider := agyAcquireTestFixture(t, `printf 'Authentication required' >&2
"$AMQ_TEST_HELPER" -test.run '^TestAgyAcquireEscapedProviderHelper$'
n=0; while [ "$n" -lt 7000 ] && [ ! -e "$AMQ_TEST_HELPER_READY" ]; do /bin/sleep 0.01; n=$((n+1)); done
exit 23`)
	helper, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("AMQ_TEST_HELPER", helper)
	t.Setenv("AMQ_TEST_HELPER_LIVE", "1")
	t.Setenv("AMQ_TEST_HELPER_READY", ready)
	t.Setenv("AMQ_TEST_HELPER_EXITED", exited)
	t.Setenv("AMQ_TEST_HELPER_RELEASE", release)
	t.Cleanup(func() {
		if err := os.WriteFile(release, nil, 0o600); err != nil {
			t.Error(err)
		}
		if _, err := os.Stat(ready); err == nil {
			waitForAgyFixtureMarker(t, exited)
		}
	})
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	var pane bytes.Buffer
	_, err = agyAcquire(ctx, provider, dir, &pane)
	if err == nil {
		t.Fatal("provider exit was accepted")
	}
	if _, statErr := os.Stat(exited); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("acquisition waited for escaped stderr holder: %v", statErr)
	}
	if pane.String() != "Google CLI said: Authentication required\n" {
		t.Fatalf("pane diagnostic = %q", pane.String())
	}
}

func TestAgyAcquireEscapedProviderHelper(t *testing.T) {
	if os.Getenv("AMQ_TEST_HELPER_LIVE") != "1" {
		t.Skip("fixture helper")
	}
	null, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		os.Exit(2)
	}
	cmd := exec.Command(os.Args[0], "-test.run", "^TestAgyAcquireEscapedStderrHelper$")
	cmd.Stdout = null
	cmd.Stderr = os.Stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		os.Exit(3)
	}
	if err := cmd.Process.Release(); err != nil {
		os.Exit(4)
	}
}

func TestAgyAcquireEscapedStderrHelper(t *testing.T) {
	if os.Getenv("AMQ_TEST_HELPER_LIVE") != "1" {
		t.Skip("fixture helper")
	}
	if err := os.WriteFile(os.Getenv("AMQ_TEST_HELPER_READY"), nil, 0o600); err != nil {
		os.Exit(3)
	}
	// The safety deadline is only a leak bound if the fixture fails. The
	// assertion is the absent exit marker, not elapsed wall-clock time.
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(os.Getenv("AMQ_TEST_HELPER_RELEASE")); err == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := os.WriteFile(os.Getenv("AMQ_TEST_HELPER_EXITED"), nil, 0o600); err != nil {
		os.Exit(4)
	}
}
