package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/board"
)

// Fleet regression: a transient ReadFailed AMQ pass omitted named sessions
// while retaining their roster, falsely closing a validated directory watch.
func TestPartialAMQReadRetainsValidatedWatchAndFullReconciliation(t *testing.T) {
	t.Parallel()
	var opened atomic.Int32
	s, state := newWatchFixture(t, &opened)
	state.BaseRootID = "root-id"
	sessionRoot := filepath.Join(state.BaseRoot, "session1")
	for _, dir := range []string{"inbox/new", "inbox/cur", "outbox/sent", "receipts"} {
		if err := os.MkdirAll(filepath.Join(sessionRoot, "agents", "worker", dir), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	state.Input.Results = []board.NamedResult{{Name: "amq", Result: board.Result{
		AMQ:    &board.AMQContext{Sessions: []board.SessionInfo{{Path: state.BaseRoot}, {Name: "session1", Path: sessionRoot}}},
		Roster: []board.RosterEntry{{Session: "session1", Handle: "worker", ValidHandle: true}},
	}}}
	root := boardContext{BaseRoot: state.BaseRoot, Root: state.BaseRoot, RootID: "root-id", BaseRootID: "root-id"}
	s.root = func() (boardContext, error) { return root, nil }
	if err := s.rebuild(state); err != nil {
		t.Fatal(err)
	}
	watcher := s.watcher
	partial := state
	partial.Input.Results = []board.NamedResult{{Name: "amq", Result: board.Result{
		ReadFailed: true, AMQ: &board.AMQContext{},
	}}}
	if err := s.rebuild(partial); err != nil {
		t.Fatalf("partial read retained membership but scheduled minute fallback: %v", err)
	}
	if opened.Load() != 1 || s.watcher != watcher {
		t.Fatalf("partial read reopened the watch: opened=%d", opened.Load())
	}
	if !s.nextPass.IsZero() {
		t.Fatalf("partial membership requested a fallback pass at %v", s.nextPass)
	}
}

// Fleet regression: session-list output can omit a session whose roster
// remains in the publication. That is incomplete membership, not an invalid
// mailbox, and must not discard the already validated watch.
func TestPartialAMQReadMissingRosterSessionRetainsValidatedWatch(t *testing.T) {
	t.Parallel()
	s, state := newWatchFixture(t, nil)
	state.BaseRootID = "root-id"
	root := boardContext{BaseRoot: state.BaseRoot, Root: state.BaseRoot, RootID: "root-id", BaseRootID: "root-id"}
	s.root = func() (boardContext, error) { return root, nil }
	state.Input.Results = []board.NamedResult{{Name: "amq", Result: board.Result{
		AMQ:    &board.AMQContext{BaseRoot: state.BaseRoot, Sessions: []board.SessionInfo{{Path: state.BaseRoot}}},
		Roster: []board.RosterEntry{{Handle: "lead", ValidHandle: true}},
	}}}
	if err := s.rebuild(state); err != nil {
		t.Fatal(err)
	}
	watcher := s.watcher
	partial := state
	partial.Input.Results = []board.NamedResult{{Name: "amq", Result: board.Result{
		AMQ:    &board.AMQContext{BaseRoot: state.BaseRoot, Sessions: []board.SessionInfo{{Path: state.BaseRoot}}},
		Roster: []board.RosterEntry{{Session: "new-session", Handle: "worker", ValidHandle: true}},
	}}}
	if err := s.rebuild(partial); err != nil {
		t.Fatalf("missing roster session scheduled fallback: %v", err)
	}
	if s.watcher != watcher || !s.nextPass.IsZero() {
		t.Fatalf("incomplete membership replaced watch or requested fallback: %v", s.nextPass)
	}
}

func TestPartialAMQReadColdStartAndIdentityMismatchFailClosed(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name string
		root boardContext
	}{
		{name: "cold start", root: boardContext{BaseRoot: "root", Root: "root", RootID: "root-id", BaseRootID: "root-id"}},
		{name: "identity mismatch", root: boardContext{BaseRoot: "root", Root: "root", RootID: "other", BaseRootID: "other"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			s, state := newWatchFixture(t, nil)
			state.BaseRootID = "root-id"
			state.Input.Results = []board.NamedResult{{Name: "amq", Result: board.Result{ReadFailed: true, AMQ: &board.AMQContext{}, Roster: []board.RosterEntry{{Handle: "worker", ValidHandle: true}}}}}
			if test.name == "cold start" {
				test.root.BaseRoot, test.root.Root = state.BaseRoot, state.BaseRoot
			} else {
				valid := state
				valid.Input.Results = append([]board.NamedResult(nil), state.Input.Results...)
				valid.Input.Results[0].Result.ReadFailed = false
				valid.Input.Results[0].Result.AMQ.Sessions = []board.SessionInfo{{Path: state.BaseRoot}}
				s.root = func() (boardContext, error) {
					return boardContext{BaseRoot: state.BaseRoot, Root: state.BaseRoot, RootID: "root-id", BaseRootID: "root-id"}, nil
				}
				if err := s.rebuild(valid); err != nil {
					t.Fatal(err)
				}
				test.root.BaseRoot, test.root.Root = state.BaseRoot, state.BaseRoot
			}
			s.root = func() (boardContext, error) { return test.root, nil }
			if err := s.rebuild(state); err == nil {
				t.Fatal("uncertain membership retained a watch")
			}
			if s.watcher != nil || s.validated != nil {
				t.Fatal("failed partial membership retained watcher or validation")
			}
		})
	}
}

func TestWatchFailureLogEndsWithNewline(t *testing.T) {
	t.Parallel()
	var log strings.Builder
	s := &eventScheduler{log: func(format string, args ...any) { fmt.Fprintf(&log, format, args...) }}
	s.failCause("partial membership")
	if !strings.HasSuffix(log.String(), "\n") {
		t.Fatalf("watch failure lacks newline: %q", log.String())
	}
}

func TestCompleteAMQReadStillRefusesNonCanonicalSession(t *testing.T) {
	t.Parallel()
	s, state := newWatchFixture(t, nil)
	state.BaseRootID = "root-id"
	s.root = func() (boardContext, error) {
		return boardContext{BaseRoot: state.BaseRoot, Root: state.BaseRoot, RootID: "root-id", BaseRootID: "root-id"}, nil
	}
	state.Input.Results = []board.NamedResult{{Name: "amq", Result: board.Result{
		AMQ: &board.AMQContext{Sessions: []board.SessionInfo{{Name: "external", Path: filepath.Join(state.BaseRoot, "..", "external")}}},
	}}}
	if err := s.rebuild(state); err == nil || !strings.Contains(err.Error(), "non-canonical") {
		t.Fatalf("non-canonical session accepted: %v", err)
	}
}

func TestPartialAMQReadCannotReopenAfterWatchClosure(t *testing.T) {
	t.Parallel()
	s, state := newWatchFixture(t, nil)
	state.BaseRootID = "root-id"
	s.root = func() (boardContext, error) {
		return boardContext{BaseRoot: state.BaseRoot, Root: state.BaseRoot, RootID: "root-id", BaseRootID: "root-id"}, nil
	}
	state.Input.Results = []board.NamedResult{{Name: "amq", Result: board.Result{AMQ: &board.AMQContext{Sessions: []board.SessionInfo{{Path: state.BaseRoot}}}}}}
	if err := s.rebuild(state); err != nil {
		t.Fatal(err)
	}
	s.closeWatch()
	state.Input.Results[0].Result.ReadFailed = true
	s.lastCause = "existing uncertainty"
	if err := s.rebuild(state); err == nil {
		t.Fatal("closed watcher reopened from cached partial paths")
	}
	if s.watcher != nil || s.validated != nil || s.lastCause != "existing uncertainty" {
		t.Fatalf("partial closure state changed: watcher=%v validated=%v cause=%q", s.watcher != nil, s.validated != nil, s.lastCause)
	}
}
