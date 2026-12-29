package adapter

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/launch"
)

type CommandRunner interface {
	Run(ctx context.Context, name string, args ...string) ([]byte, error)
}

type ExecRunner struct{}

func (ExecRunner) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	return exec.CommandContext(ctx, name, args...).CombinedOutput()
}

type Ghostty struct {
	Runner CommandRunner
}

const ghosttyTerminalTargetPrefix = "ghostty:terminal:"

func (Ghostty) Name() string {
	return "ghostty"
}

// Capability declares the full-strength TTY seat on delivery and session:
// the adapter submits the payload (text + Enter) into an exact existing
// terminal surface with no human in the loop. Activation is None because
// Inject types into a pinned terminal id WITHOUT raising/focusing it
// (`activate`/`AXRaise` are banned in adapter scripts); it does not claim to
// bring the surface to the foreground.
func (Ghostty) Capability() Capability {
	return Capability{
		Activation:    ActivationNone,
		Delivery:      DeliverySubmitted,
		Session:       SessionExistingExact,
		RequiresHuman: false,
	}
}

func (Ghostty) NormalizeTarget(target string) (string, error) {
	id, err := parseGhosttyTerminalTarget(target)
	if err != nil {
		return "", err
	}
	return ghosttyTerminalTargetPrefix + id, nil
}

func (g Ghostty) Discover(ctx context.Context) (string, error) {
	if err := requireDarwin(); err != nil {
		return "", err
	}
	out, err := g.runner().Run(ctx, "osascript", "-l", "JavaScript", "-e", ghosttyReadScript, "discover")
	if err != nil {
		return "", fmt.Errorf("discover Ghostty terminal: %w: %s", err, strings.TrimSpace(string(out)))
	}
	id := strings.TrimSpace(string(out))
	if id == "false" {
		return "", errors.New("discover Ghostty terminal: AMQ cannot see Ghostty in the list of running apps")
	}
	if id == "" {
		return "", errors.New("discover Ghostty terminal: empty terminal id")
	}
	return g.NormalizeTarget(ghosttyTerminalTargetPrefix + id)
}

func (g Ghostty) Probe(ctx context.Context, target string) error {
	if err := requireDarwin(); err != nil {
		return err
	}
	id, err := parseGhosttyTerminalTarget(target)
	if err != nil {
		return err
	}
	out, err := g.runner().Run(ctx, "osascript", "-l", "JavaScript", "-e", ghosttyReadScript, "probe", id)
	if err != nil {
		if strings.Contains(string(out), "no Ghostty terminal with id:") {
			return fmt.Errorf("%w: probe Ghostty target %q: %v: %s", ErrTargetNotFound, target, err, strings.TrimSpace(string(out)))
		}
		return fmt.Errorf("probe Ghostty target %q: %w: %s", target, err, strings.TrimSpace(string(out)))
	}
	if strings.TrimSpace(string(out)) == "false" {
		if g.absenceProven(ctx) {
			return fmt.Errorf("%w: Ghostty is not running", ErrTargetNotFound)
		}
		return fmt.Errorf("probe Ghostty target %q: AMQ cannot see Ghostty in the list of running apps, so the terminal state is unknown", target)
	}
	return nil
}

func (g Ghostty) Inject(ctx context.Context, target string, payload string) error {
	if err := requireDarwin(); err != nil {
		return err
	}
	id, err := parseGhosttyTerminalTarget(target)
	if err != nil {
		return err
	}
	// A script that asks for Ghostty by name starts it. Refuse only on proof,
	// so delivery is no stricter when the state is unknown.
	if g.absenceProven(ctx) {
		return fmt.Errorf("%w: inject into Ghostty target %q: Ghostty is not running", ErrTargetNotFound, target)
	}
	payload = sanitizePayloadForSubmit(payload)
	out, err := g.runner().Run(ctx, "osascript", "-e", ghosttyInjectTextScript, id, payload)
	if err != nil {
		return fmt.Errorf("inject text into Ghostty target %q: %w: %s", target, err, strings.TrimSpace(string(out)))
	}
	out, err = g.runner().Run(ctx, "osascript", "-e", ghosttyInjectSubmitScript, id)
	if err != nil {
		return fmt.Errorf("%w: submit Ghostty target %q: %v: %s", ErrInjectUncertain, target, err, strings.TrimSpace(string(out)))
	}
	return nil
}

// absenceProven reports whether the kernel process table shows that no Ghostty
// process runs. The list of running apps cannot prove it: macOS can return an
// empty list without an error when it blocks the lookup. A failed or blank
// process listing is not proof.
func (g Ghostty) absenceProven(ctx context.Context) bool {
	out, err := g.runner().Run(ctx, "/bin/ps", "-xo", "comm=")
	if err != nil || strings.TrimSpace(string(out)) == "" {
		return false
	}
	for _, line := range strings.Split(string(out), "\n") {
		if strings.EqualFold(filepath.Base(strings.TrimSpace(line)), "ghostty") {
			return false
		}
	}
	return true
}

func (g Ghostty) runner() CommandRunner {
	if g.Runner != nil {
		return g.Runner
	}
	return ExecRunner{}
}

func requireDarwin() error {
	if runtime.GOOS != "darwin" {
		return fmt.Errorf("ghostty adapter requires macOS, got %s", runtime.GOOS)
	}
	return nil
}

func parseGhosttyTerminalTarget(target string) (string, error) {
	target = strings.TrimSpace(target)
	if target == "" {
		return "", errors.New("ghostty adapter target is required")
	}
	id, ok := strings.CutPrefix(target, ghosttyTerminalTargetPrefix)
	if !ok {
		return "", fmt.Errorf("unsupported Ghostty target %q; reattach required: run reattach --adapter ghostty to register a terminal-id target", target)
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return "", errors.New("ghostty terminal target is missing an id")
	}
	return strings.ToUpper(id), nil
}

func sanitizePayloadForSubmit(payload string) string {
	return strings.TrimRight(payload, "\r\n")
}

// Launch owns the process lookup and generation rule for all Ghostty reads.
const ghosttyReadScript = launch.GhosttyProcessScript

const ghosttyInjectTextScript = `
on run argv
	set targetID to item 1 of argv
	set payload to item 2 of argv
	tell application "Ghostty"
		set matches to terminals whose id is targetID
		set matchCount to count of matches
		if matchCount is 0 then error "no Ghostty terminal with id: " & targetID
		if matchCount is greater than 1 then error "ambiguous Ghostty terminal id: " & targetID
		set targetTerminal to item 1 of matches
		input text payload to targetTerminal
	end tell
end run
`

const ghosttyInjectSubmitScript = `
on run argv
	set targetID to item 1 of argv
	tell application "Ghostty"
		set matches to terminals whose id is targetID
		set matchCount to count of matches
		if matchCount is 0 then error "no Ghostty terminal with id: " & targetID
		if matchCount is greater than 1 then error "ambiguous Ghostty terminal id: " & targetID
		set targetTerminal to item 1 of matches
		send key "enter" to targetTerminal
	end tell
end run
`
