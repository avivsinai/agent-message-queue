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
	// answersQuery makes the relay answer the harness's status query as its
	// terminal, instead of passing it to the outer terminal.
	answersQuery bool
	// children makes a child's record, such as a subagent's, hold and
	// release on its own. Without it a child's record is ignored.
	children bool
	// startupGuard names the harness in the launch's "dialog guard" line,
	// or is "" for the plain startup path.
	startupGuard string
	// env, when set, is the harness's environment behind the relay.
	env func([]string) []string
}

var (
	// agy queues a doorbell typed during a turn and ignores the Enter-only
	// reminders, so its working turn holds too.
	// The person turned agy's status on, so the launch says agy's guard.
	agyStatus = osc7501Harness{name: harness.Agy, holds: []string{"permission", "auth"}, turnHold: true,
		releases: []string{"idle", "done"}, startupGuard: harness.Agy, env: agyRelayEnv}
	// Grok names all three blocked kinds. Without the status a Grok turn
	// gets the plain doorbell, so only an open prompt holds. Each report
	// replaces its record, so any other state means that record's prompt
	// is closed. A subagent's prompt shows in the same terminal, so a
	// child's record holds too. Grok sends its status only after its
	// terminal answers the status query, and tmux and most terminals do
	// not, so the relay answers. Whether Grok reports depends on that
	// answer, so the launch keeps the plain startup path.
	grokStatus = osc7501Harness{name: harness.Grok, holds: []string{"permission", "question", "auth"},
		releases: []string{"working", "idle", "done", "error", "clear"}, answersQuery: true, children: true}
)

// osc7501QueryReply, followed by the query's terminator, answers the status
// query: the states and kinds the relay reads.
const osc7501QueryReply = "\x1b]7501;?:states=idle,working,done,blocked,error:kinds=permission,question,auth"

// osc7501RelayPlan returns the harness whose terminal coop exec relays, or
// nil to run binaryPath directly with the plain doorbell. No agy or Grok
// hook reports an open permission or sign-in prompt: the only signal is the
// OSC 7501 status the harness writes to its terminal. A relayed harness runs
// on a pty whose output the relay reads, and the wake holds the doorbell
// while a prompt is open. The relay needs stdin to be a terminal. agy writes
// the status only when the person set AGY_CLI_OSC7501=on, so only then is it
// relayed. Grok writes it once its terminal answers its status query, which
// the relay does, so Grok is always relayed: with no status the relay writes
// no marker and the doorbell stays plain. Claude Code and Codex keep their
// dialog hooks.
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
// Each blocked report writes the marker again, so the age the wake reads
// is the time since the last report. A harness's release state closes the
// record it names: done and idle for agy, and for Grok also working (the
// prompt was answered) and error. A clear closes the record and its
// children. The program's own idle, done or clear closes all: its turn
// ended. For Grok a child's record holds and releases on its own, and the
// marker stays while any record holds; agy's child records are ignored.
// Another blocked kind changes nothing and is logged once, so a new kind is
// seen, never guessed. The sink removes only the exact marker it wrote: a
// marker another writer put in its place stays. coop exec creates a sink
// only when this launch's wake owns the agent's wake.
type osc7501Sink struct {
	harness  osc7501Harness
	agentDir *wakeAgentDir
	log      io.Writer
	// holds maps each record that holds the doorbell ("" is the program's
	// own) to its blocked kind.
	holds   map[string]string
	written []byte
	logged  map[string]bool
}

func newOSC7501Sink(root, handle string, h osc7501Harness, log io.Writer) (*osc7501Sink, error) {
	agentDir, err := openExistingWakeAgentDir(root, handle)
	if err != nil {
		return nil, err
	}
	sink := &osc7501Sink{harness: h, agentDir: agentDir, log: log, holds: map[string]string{}, logged: map[string]bool{}}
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

func (s *osc7501Sink) onState(state, kind, id string) {
	if id != "" && !s.harness.children {
		return
	}
	switch {
	case state == "blocked":
		if !slices.Contains(s.harness.holds, kind) {
			if !s.logged[kind] && s.log != nil {
				s.logged[kind] = true
				_, _ = fmt.Fprintf(s.log, "amq coop exec: %s reports blocked kind %q; the doorbell hold does not change for it\n", s.harness.name, kind)
			}
			return
		}
		s.holds[id] = kind
		s.write(kind)
	case id == "" && state == "working" && s.harness.turnHold:
		// Written each time, so the marker's age is the time since agy last
		// reported the turn.
		s.write(agyWorkingKind)
	case slices.Contains(s.harness.releases, state):
		// The program's own idle, done or clear ends its turn, and with it
		// any child whose record was never closed.
		all := id == "" && (state == "idle" || state == "done" || state == "clear")
		for open := range s.holds {
			if all || open == id || state == "clear" && strings.HasPrefix(open, id+"/") {
				delete(s.holds, open)
			}
		}
		if len(s.holds) == 0 {
			s.clear()
		}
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
		s.written = raw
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
	s.written = nil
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
	code, err := terminalrelay.Run(binaryPath, argv, env, osc7501RelayOutput(sink, &mu, os.Stdout))
	mu.Lock()
	_ = sink.Close()
	mu.Unlock()
	if err != nil {
		return err
	}
	os.Exit(code)
	return nil
}

// osc7501RelayOutput is the relay's output side: it shows the harness's
// output on out and keeps sink in step with its status. For a harness that
// answers the status query it writes the reply to the harness's input,
// before the rest of that output goes out, and logs the first one.
func osc7501RelayOutput(sink *osc7501Sink, mu *sync.Mutex, out io.Writer) func(input io.Writer) io.Writer {
	return func(input io.Writer) io.Writer {
		parser := &osc7501Parser{onState: func(state, kind, id string) {
			mu.Lock()
			defer mu.Unlock()
			sink.onState(state, kind, id)
		}}
		if sink.harness.answersQuery {
			answered := false
			parser.onQuery = func(terminator string) {
				_, err := io.WriteString(input, osc7501QueryReply+terminator)
				switch {
				case sink.log == nil:
				case err != nil:
					_, _ = fmt.Fprintf(sink.log, "amq coop exec: cannot answer %s's status query: %v\n", sink.harness.name, err)
				case !answered:
					answered = true
					_, _ = fmt.Fprintf(sink.log, "amq coop exec: answered %s's status query\n", sink.harness.name)
				}
			}
		}
		return osc7501RelayWriter{parser: parser, out: out}
	}
}

type osc7501RelayWriter struct {
	parser *osc7501Parser
	out    io.Writer
}

func (w osc7501RelayWriter) Write(data []byte) (int, error) {
	_, err := w.out.Write(w.parser.feed(data))
	if err != nil {
		return 0, err
	}
	return len(data), nil
}

func runTerminalRelayHelper(args []string) error {
	os.Exit(terminalrelay.RunHelper(args))
	return nil
}
