package adapter

import (
	"context"
	"errors"
	"runtime"
	"slices"
	"strings"
	"testing"
)

type fakeCommandRunner struct {
	output  []byte
	err     error
	calls   []commandCall
	results []fakeCommandResult
	// The process listing is answered apart from the ordered results. The
	// zero value is a blank listing, which proves nothing about Ghostty.
	psOutput []byte
}

type fakeCommandResult struct {
	output []byte
	err    error
}

type commandCall struct {
	name string
	args []string
}

func (f *fakeCommandRunner) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	if name == "/bin/ps" {
		return f.psOutput, nil
	}
	f.calls = append(f.calls, commandCall{name: name, args: append([]string{}, args...)})
	if index := len(f.calls) - 1; index < len(f.results) {
		return f.results[index].output, f.results[index].err
	}
	return f.output, f.err
}

func TestGhosttyDiscoverReturnsTerminalTarget(t *testing.T) {
	skipNonDarwin(t)
	runner := &fakeCommandRunner{output: []byte("BEDE3893-CE56-4309-8AEC-3D930F11225D\n")}
	target, err := (Ghostty{Runner: runner}).Discover(context.Background())
	if err != nil {
		t.Fatalf("Discover() error = %v", err)
	}
	if target != "ghostty:terminal:BEDE3893-CE56-4309-8AEC-3D930F11225D" {
		t.Fatalf("target = %q, want terminal id target", target)
	}
	if len(runner.calls) != 1 || runner.calls[0].name != "osascript" {
		t.Fatalf("calls = %#v, want one process-targeted read", runner.calls)
	}
}

func TestGhosttyProbePassesTerminalIDAsArgument(t *testing.T) {
	skipNonDarwin(t)
	runner := &fakeCommandRunner{output: []byte("ok\n")}
	err := (Ghostty{Runner: runner}).Probe(context.Background(), "ghostty:terminal:terminal-1")
	if err != nil {
		t.Fatalf("Probe() error = %v", err)
	}
	if len(runner.calls) != 1 {
		t.Fatalf("calls = %#v, want one process-targeted probe", runner.calls)
	}
	call := runner.calls[0]
	if got := call.args[len(call.args)-1]; got != "TERMINAL-1" {
		t.Fatalf("last osascript arg = %q, want terminal id", got)
	}
}

// Regression for agent-message-queue-8k6x: discovery, a health check,
// reattach, or cleanup must not start Ghostty, including when it quits after
// the process lookup. Process, generation, and incomplete reads are not detach proof.
func TestGhosttyReadChecksProcessWithoutStartingApp(t *testing.T) {
	skipNonDarwin(t)
	const (
		psWithGhostty    = "/usr/bin/login\n/Applications/Ghostty.app/Contents/MacOS/ghostty\n"
		psWithoutGhostty = "/usr/bin/login\n-zsh\n"
	)
	for _, tc := range []struct {
		name        string
		discover    bool
		inject      bool
		ps          string
		psErr       error
		output      []byte
		runErr      error
		quit        bool
		listChanged bool
		wantOK      bool
		detached    bool
		want        string
	}{
		{name: "probe stopped", ps: psWithoutGhostty, output: []byte("false\n"), detached: true, want: "Ghostty is not running"},
		{name: "probe app list hides Ghostty", ps: psWithGhostty, output: []byte("false\n"), want: "cannot see Ghostty"},
		{name: "probe process table unreadable", psErr: errors.New("operation not permitted"), output: []byte("false\n"), want: "cannot see Ghostty"},
		{name: "inject stopped", inject: true, ps: psWithoutGhostty, detached: true, want: "Ghostty is not running"},
		{name: "inject process table unreadable", inject: true, psErr: errors.New("operation not permitted"), wantOK: true},
		{name: "probe missing terminal", output: []byte("no Ghostty terminal with id: TERMINAL-1"), runErr: errors.New("exit status 1"), detached: true, want: "no Ghostty terminal with id:"},
		{name: "probe process list unreadable", output: []byte("permission denied"), runErr: errors.New("exit status 1"), want: "permission denied"},
		{name: "probe quits before dispatch", output: []byte("true\n"), quit: true, want: "generation changed"},
		{name: "probe terminal list changes", output: []byte("ok\n"), listChanged: true, wantOK: true},
		{name: "discover stopped", discover: true, output: []byte("false\n"), want: "cannot see Ghostty"},
		{name: "discover process list unreadable", discover: true, output: []byte("permission denied"), runErr: errors.New("exit status 1"), want: "permission denied"},
		{name: "discover quits before dispatch", discover: true, output: []byte("true\n"), quit: true, want: "generation changed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runner := &ghosttyProcessRunner{output: tc.output, err: tc.runErr, quit: tc.quit, listChanged: tc.listChanged, ps: tc.ps, psErr: tc.psErr}
			adapter := Ghostty{Runner: runner}
			var err error
			switch {
			case tc.discover:
				_, err = adapter.Discover(context.Background())
			case tc.inject:
				err = adapter.Inject(context.Background(), "ghostty:terminal:terminal-1", "payload")
			default:
				err = adapter.Probe(context.Background(), "ghostty:terminal:terminal-1")
			}
			if tc.inject {
				var scripts []string
				for _, call := range runner.calls {
					if call.name == "osascript" {
						scripts = append(scripts, call.args[1])
					}
				}
				want := []string(nil)
				if tc.wantOK {
					want = []string{ghosttyInjectTextScript, ghosttyInjectSubmitScript}
				}
				if !slices.Equal(scripts, want) {
					t.Fatalf("inject ran %d scripts, want %d: error %v", len(scripts), len(want), err)
				}
			} else if runner.started {
				t.Fatalf("read started Ghostty: calls %#v", runner.calls)
			}
			if runner.incomplete {
				t.Fatalf("read used an incomplete terminal index walk: calls %#v", runner.calls)
			}
			if tc.wantOK {
				if err != nil {
					t.Fatalf("read error = %v, want complete successful lookup", err)
				}
				return
			}
			if got := errors.Is(err, ErrTargetNotFound); got != tc.detached {
				t.Fatalf("read error = %v, ErrTargetNotFound = %t, want %t", err, got, tc.detached)
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("read error = %v, want %q", err, tc.want)
			}
		})
	}
}

type ghosttyProcessRunner struct {
	output      []byte
	err         error
	quit        bool
	listChanged bool
	incomplete  bool
	started     bool
	calls       []commandCall
	ps          string
	psErr       error
}

func (f *ghosttyProcessRunner) Run(_ context.Context, name string, args ...string) ([]byte, error) {
	f.calls = append(f.calls, commandCall{name: name, args: append([]string{}, args...)})
	if name == "/bin/ps" {
		return []byte(f.ps), f.psErr
	}
	script := strings.Join(args, "\n")
	// macOS starts a stopped app for AppleScript by name, except a version
	// read, which AppleScript answers from the app bundle.
	if strings.Contains(script, `tell application "Ghostty"`) && !strings.Contains(script, "get version") {
		f.started = true
	}
	if f.listChanged && strings.Contains(script, "descriptorWithInt32") {
		f.incomplete = true
		return []byte("no Ghostty terminal with id: TERMINAL-1"), errors.New("exit status 1")
	}
	if f.quit && strings.Contains(script, "descriptorWithProcessIdentifier") {
		return []byte("Ghostty process generation changed"), errors.New("exit status 1")
	}
	if strings.Contains(script, "NSRunningApplication") || strings.Contains(script, "descriptorWithProcessIdentifier") {
		return f.output, f.err
	}
	return []byte("ok\n"), nil
}

func TestGhosttyInjectPassesTerminalIDAndPayloadAsArguments(t *testing.T) {
	skipNonDarwin(t)
	runner := &fakeCommandRunner{}
	payload := "AMQ [team-upgrader_v3]: message from claude\nline two"
	err := (Ghostty{Runner: runner}).Inject(context.Background(), "ghostty:terminal:terminal-1", payload)
	if err != nil {
		t.Fatalf("Inject() error = %v", err)
	}
	if len(runner.calls) != 2 {
		t.Fatalf("calls = %d, want text then enter", len(runner.calls))
	}
	textCall := runner.calls[0]
	if got := textCall.args[len(textCall.args)-2]; got != "TERMINAL-1" {
		t.Fatalf("target arg = %q, want terminal id", got)
	}
	if got := textCall.args[len(textCall.args)-1]; got != payload {
		t.Fatalf("payload arg = %q, want payload", got)
	}
	if !strings.Contains(textCall.args[1], "input text payload to targetTerminal") {
		t.Fatalf("text script does not use native Ghostty input: %q", textCall.args[1])
	}
	if strings.Contains(textCall.args[1], `send key "enter"`) {
		t.Fatalf("text script still sends enter: %q", textCall.args[1])
	}
	submitCall := runner.calls[1]
	if got := submitCall.args[len(submitCall.args)-1]; got != "TERMINAL-1" {
		t.Fatalf("submit target arg = %q, want terminal id", got)
	}
	if !strings.Contains(submitCall.args[1], `send key "enter" to targetTerminal`) {
		t.Fatalf("submit script does not send enter: %q", submitCall.args[1])
	}
	if strings.Contains(submitCall.args[1], "input text") {
		t.Fatalf("submit script still sends text: %q", submitCall.args[1])
	}
	for _, call := range runner.calls {
		for _, disallowed := range []string{"System Events", "the clipboard", "keystroke", "AXRaise", "activate"} {
			if strings.Contains(call.args[1], disallowed) {
				t.Fatalf("script still uses %q: %q", disallowed, call.args[1])
			}
		}
	}
}

func TestGhosttyInjectEnterFailureAfterTextIsUncertain(t *testing.T) {
	skipNonDarwin(t)
	runner := &fakeCommandRunner{results: []fakeCommandResult{
		{},
		{output: []byte("enter failed"), err: errors.New("exit status 1")},
	}}
	err := (Ghostty{Runner: runner}).Inject(context.Background(), "ghostty:terminal:terminal-1", "payload")
	if !errors.Is(err, ErrInjectUncertain) {
		t.Fatalf("Inject() error = %v, want ErrInjectUncertain", err)
	}
	if !strings.Contains(err.Error(), "enter failed") {
		t.Fatalf("Inject() error = %v, want command output", err)
	}
	if len(runner.calls) != 2 {
		t.Fatalf("calls = %d, want text then failed enter", len(runner.calls))
	}
	if !strings.Contains(runner.calls[0].args[1], "input text payload to targetTerminal") {
		t.Fatalf("first call is not text inject: %#v", runner.calls[0])
	}
	if !strings.Contains(runner.calls[1].args[1], `send key "enter" to targetTerminal`) {
		t.Fatalf("second call is not enter: %#v", runner.calls[1])
	}
}

func skipNonDarwin(t *testing.T) {
	t.Helper()
	if runtime.GOOS != "darwin" {
		t.Skip("Ghostty adapter uses macOS Accessibility")
	}
}
