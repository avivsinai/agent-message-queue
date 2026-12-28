//go:build darwin || linux

package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/harness"
	"github.com/avivsinai/agent-message-queue/internal/terminalrelay"
)

const (
	agyStatusEnv         = "AGY_CLI_OSC7501"
	agyStatusMessagesEnv = "AGY_CLI_OSC7501_MESSAGES"
)

// osc7501Harness is how the relay reads one harness's OSC 7501 status.
type osc7501Harness struct {
	name string
	// holds are the blocked kinds that hold the doorbell.
	holds []string
	// turnHold holds the doorbell for a whole working turn too.
	turnHold bool
	// releases are the states that remove the marker.
	releases []string
}

var (
	// agy queues a doorbell typed during a turn and ignores the Enter-only
	// reminders, so its working turn holds too.
	agyStatus = osc7501Harness{name: harness.Agy, holds: []string{"permission", "auth"}, turnHold: true,
		releases: []string{"idle", "done"}}
	// Grok names all three blocked kinds. Without the status a Grok turn
	// gets the plain doorbell, so only an open prompt holds. Each report
	// replaces Grok's record, so any other state means no prompt is open.
	grokStatus = osc7501Harness{name: harness.Grok, holds: []string{"permission", "question", "auth"},
		releases: []string{"working", "idle", "done", "error", "clear"}}
)

// osc7501RelayPlan returns the harness whose terminal coop exec relays, or
// nil to run binaryPath directly with the plain doorbell. No agy or Grok
// hook reports an open permission or sign-in prompt: the only signal is the
// OSC 7501 status the harness writes to its terminal. A relayed harness runs
// on a pty whose output the relay reads, and the wake holds the doorbell
// while a prompt is open. The relay needs stdin to be a terminal. agy writes
// the status only when the person set AGY_CLI_OSC7501=on, so only then is it
// relayed. Grok writes it when its terminal answers the status query or the
// person turns it on, so it is always relayed: with no status the relay
// writes no marker and the doorbell stays plain. Claude Code and Codex keep
// their dialog hooks.
func osc7501RelayPlan(binaryPath string, env []string, stdinIsTerminal bool) *osc7501Harness {
	if !stdinIsTerminal {
		return nil
	}
	facts, _ := harness.ForExecutable(binaryPath)
	switch facts.Name {
	case harness.Agy:
		if value, _ := lookupEnv(env, agyStatusEnv); value == "on" {
			return &agyStatus
		}
	case harness.Grok:
		return &grokStatus
	}
	return nil
}

// agyRelayEnv is env for a relayed agy: brief status messages unless the
// person chose otherwise.
func agyRelayEnv(env []string) []string {
	if _, ok := lookupEnv(env, agyStatusMessagesEnv); !ok {
		env = setEnvVar(env, agyStatusMessagesEnv, "brief")
	}
	return env
}

func lookupEnv(env []string, key string) (string, bool) {
	prefix := key + "="
	for _, entry := range env {
		if value, ok := strings.CutPrefix(entry, prefix); ok {
			return value, true
		}
	}
	return "", false
}

// osc7501Sink keeps the wake dialog marker in step with a relayed harness's
// status. A blocked report of one of its hold kinds writes the marker with
// that kind. agy's working writes it too, with kind "working", so the
// doorbell waits for the end of the turn, as it does for Cursor; agy reports
// working once when a turn starts and again after a prompt is answered.
// The harness's release states remove it: done and idle for agy, and for
// Grok also working (the prompt was answered), error and clear. Only the
// program's own record counts: the parser drops a child's record, a clear
// with an id included. Another blocked kind changes nothing and is logged
// once, so a new kind is seen, never guessed. The sink removes only the
// exact marker it wrote: a marker another writer put in its place stays.
// coop exec creates a sink only when this launch's wake owns the agent's
// wake.
type osc7501Sink struct {
	harness  osc7501Harness
	agentDir *wakeAgentDir
	log      io.Writer
	open     string
	written  []byte
	logged   map[string]bool
}

func newOSC7501Sink(root, handle string, h osc7501Harness, log io.Writer) (*osc7501Sink, error) {
	agentDir, err := openExistingWakeAgentDir(root, handle)
	if err != nil {
		return nil, err
	}
	sink := &osc7501Sink{harness: h, agentDir: agentDir, log: log, logged: map[string]bool{}}
	// A marker left by an earlier relay of this seat (a crash) would hold
	// this session; this launch owns the agent's wake, so no other relay of
	// it runs. Any other marker stays.
	_ = agentDir.withFD(func(dirfd int) error {
		return removeWakeDialogMarkerIf(dirfd, agentDir, func(current []byte) bool {
			var marker wakeDialogMarker
			return json.Unmarshal(current, &marker) == nil && marker.Event == osc7501DialogEvent && marker.Harness == h.name
		})
	})
	return sink, nil
}

const (
	// osc7501DialogEvent marks a dialog marker a status relay wrote.
	osc7501DialogEvent = "OSC7501"
	// agyWorkingKind is the marker kind of a running agy turn.
	agyWorkingKind = "working"
)

// agyTurnMarker reports a marker of a running agy turn.
func agyTurnMarker(marker wakeDialogMarker) bool {
	return marker.Event == osc7501DialogEvent && marker.Harness == harness.Agy && marker.Kind == agyWorkingKind
}

func (s *osc7501Sink) onState(state, kind string) {
	switch {
	case state == "blocked":
		if !slices.Contains(s.harness.holds, kind) {
			if !s.logged[kind] && s.log != nil {
				s.logged[kind] = true
				_, _ = fmt.Fprintf(s.log, "amq coop exec: %s reports blocked kind %q; the doorbell hold does not change for it\n", s.harness.name, kind)
			}
			return
		}
		if s.open == kind {
			return
		}
		s.write(kind)
	case state == "working" && s.harness.turnHold:
		// Written each time, so the marker's age is the time since agy last
		// reported the turn.
		s.write(agyWorkingKind)
	case slices.Contains(s.harness.releases, state):
		s.clear()
	}
}

// write replaces the marker with one of kind.
func (s *osc7501Sink) write(kind string) {
	raw, err := json.Marshal(wakeDialogMarker{
		Schema: 1, Event: osc7501DialogEvent, Harness: s.harness.name, Kind: kind,
		OpenedAt: time.Now().UTC().Format(time.RFC3339Nano),
	})
	if err != nil {
		return
	}
	raw = append(raw, '\n')
	if s.agentDir.withFD(func(dirfd int) error {
		return replaceWakeDialogMarkerAt(dirfd, s.agentDir, raw)
	}) == nil {
		s.open, s.written = kind, raw
	}
}

// clear removes the marker only while it is still the one this sink wrote.
func (s *osc7501Sink) clear() {
	if s.written == nil {
		return
	}
	written := s.written
	_ = s.agentDir.withFD(func(dirfd int) error {
		return removeWakeDialogMarkerIf(dirfd, s.agentDir, func(current []byte) bool {
			return bytes.Equal(current, written)
		})
	})
	s.open, s.written = "", nil
}

func (s *osc7501Sink) Close() error {
	s.clear()
	return s.agentDir.Close()
}

// runOSC7501Relay runs the harness on a pty and relays the terminal both
// ways until it exits, then exits with its status (128+signal for a signal).
// coop exec keeps its pid, so the wake's owner binding and controlling
// terminal are unchanged: the wake types into the outer terminal, and the
// relay forwards every input byte to the harness. It returns only when the
// harness cannot start.
func runOSC7501Relay(binaryPath string, argv, env []string, sink *osc7501Sink) error {
	var mu sync.Mutex
	parser := &osc7501Parser{onState: func(state, kind string) {
		mu.Lock()
		defer mu.Unlock()
		sink.onState(state, kind)
	}}
	code, err := terminalrelay.Run(binaryPath, argv, env, osc7501RelayWriter{parser: parser})
	mu.Lock()
	_ = sink.Close()
	mu.Unlock()
	if err != nil {
		return err
	}
	os.Exit(code)
	return nil
}

type osc7501RelayWriter struct{ parser *osc7501Parser }

func (w osc7501RelayWriter) Write(data []byte) (int, error) {
	_, err := os.Stdout.Write(w.parser.feed(data))
	if err != nil {
		return 0, err
	}
	return len(data), nil
}

func runTerminalRelayHelper(args []string) error {
	os.Exit(terminalrelay.RunHelper(args))
	return nil
}
