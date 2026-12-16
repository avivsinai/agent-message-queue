package launch

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
)

const (
	staleIdleTerminal       = "019C5A10-75D8-7EEF-8DB7-000000000101"
	staleBusyTerminal       = "019C5A10-75D8-7EEF-8DB7-000000000102"
	staleUnreadableTerminal = "019C5A10-75D8-7EEF-8DB7-000000000103"
)

func staleTerminalBackend(t *testing.T) (*GhosttyBackend, *fakeGhostty) {
	t.Helper()
	backend, fake := newFakeGhosttyBackend(t)
	fake.windows = []fakeGhosttyWindow{{
		id:        "restored-window",
		terminals: []string{staleIdleTerminal, staleBusyTerminal, staleUnreadableTerminal},
	}}
	backend.run = func(ctx context.Context, args ...string) (string, error) {
		switch args[0] {
		case "terminal-tty":
			switch args[1] {
			case staleIdleTerminal:
				return "/dev/ttys005", nil
			case staleBusyTerminal:
				return "/dev/ttys006", nil
			default:
				return "", errors.New("terminal tty unreadable")
			}
		case "terminal-processes":
			if args[1] == "ttys005" {
				return "9999 1 9999 9999 -/bin/zsh\n", nil
			}
			return "700 1 700 700 -zsh\n701 700 700 700 /bin/sleep\n", nil
		}
		return fake.run(ctx, args...)
	}
	return backend, fake
}

func TestIdleTerminalsListsOnlyIdlePresentCandidates(t *testing.T) {
	backend, fake := staleTerminalBackend(t)
	got, err := backend.IdleTerminals(context.Background(), []string{staleIdleTerminal, staleBusyTerminal, "019C5A10-75D8-7EEF-8DB7-000000000199"})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{staleIdleTerminal}; !reflect.DeepEqual(got, want) {
		t.Fatalf("IdleTerminals() = %v, want %v", got, want)
	}
	for _, op := range fake.ops() {
		if op[0] == "close-terminal" || op[0] == "close-window" {
			t.Fatalf("read-only scan closed a terminal: %v", op)
		}
	}
}

func TestIdleTerminalsReportsUnreadableCandidate(t *testing.T) {
	backend, _ := staleTerminalBackend(t)
	_, err := backend.IdleTerminals(context.Background(), []string{staleUnreadableTerminal})
	if err == nil || !strings.Contains(err.Error(), staleUnreadableTerminal) {
		t.Fatalf("IdleTerminals() error = %v, want terminal id", err)
	}
}
