//go:build darwin || linux

package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/harness"
	"github.com/avivsinai/agent-message-queue/internal/launch"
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

const (
	// osc7501MaxField bounds a record's id and kind: a record with a longer
	// one is ignored.
	osc7501MaxField = 128
	// osc7501MaxHolds bounds the records that hold at once. With that many
	// the doorbell already waits, so a further record changes nothing.
	osc7501MaxHolds = 256
	// osc7501MaxLoggedKinds bounds the unknown blocked kinds logged per
	// launch.
	osc7501MaxLoggedKinds = 4
)

// osc7501RelayPlan returns the harness whose terminal coop exec relays, or
// nil to run binaryPath directly with the plain doorbell. No agy or Grok
// hook reports an open permission or sign-in prompt: the only signal is the
// OSC 7501 status the harness writes to its terminal. A relayed harness runs
// on a pty whose output the relay reads, and the wake holds the doorbell
// while a prompt is open. The relay needs stdin to be a terminal. agy writes
// the status only when the person set AGY_CLI_OSC7501=on, so only then is it
// relayed. Grok writes it once its terminal answers its status query, which
// the relay does, so Grok is relayed whenever stdout and stderr are
// terminals too: with no status the relay writes no marker and the doorbell
// stays plain. A Grok whose output goes to a file or a pipe starts directly,
// so that output stays Grok's own. Claude Code and Codex keep their dialog
// hooks.
func osc7501RelayPlan(binaryPath string, env []string, stdinIsTerminal, outputIsTerminal bool) *osc7501Harness {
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
		if outputIsTerminal {
			return &grokStatus
		}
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
// children. The program's own idle, done, error or clear closes all: its
// turn ended. For Grok a child's record holds and releases on its own, and
// the marker stays while any record holds. agy's child records are ignored.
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
	host    *launch.HolderIdentity // this relay: the wake ends a killed relay's marker
	// answersEnded closes when the status answer goroutine has returned.
	answersEnded chan struct{}
}

func newOSC7501Sink(root, handle string, h osc7501Harness, log io.Writer) (*osc7501Sink, error) {
	agentDir, err := openExistingWakeAgentDir(root, handle)
	if err != nil {
		return nil, err
	}
	sink := &osc7501Sink{harness: h, agentDir: agentDir, log: log, holds: map[string]string{}, logged: map[string]bool{}}
	if self, err := launch.HolderOf(os.Getpid()); err == nil {
		sink.host = &self
	}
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
	if id != "" && !s.harness.children || len(id) > osc7501MaxField || len(kind) > osc7501MaxField {
		return
	}
	switch {
	case state == "blocked":
		if !slices.Contains(s.harness.holds, kind) {
			if !s.logged[kind] && len(s.logged) < osc7501MaxLoggedKinds && s.log != nil {
				s.logged[kind] = true
				_, _ = fmt.Fprintf(s.log, "amq coop exec: %s reports blocked kind %q; the doorbell hold does not change for it\n", s.harness.name, kind)
			}
			return
		}
		// The same prompt reported again renews the marker's time only, so
		// the wake does not read it as a new prompt.
		if s.holds[id] == kind && s.renew() {
			return
		}
		if _, open := s.holds[id]; !open && len(s.holds) >= osc7501MaxHolds {
			return
		}
		s.holds[id] = kind
		s.write(kind)
	case id == "" && state == "working" && s.harness.turnHold:
		// agy reports working once its prompt is answered, so a later
		// blocked is a new prompt. Written each time, so the marker's age is
		// the time since agy last reported the turn.
		delete(s.holds, id)
		s.write(agyWorkingKind)
	case slices.Contains(s.harness.releases, state):
		// Any release of the program's own record but working ends its
		// turn, and with it any child whose record was never closed.
		all := id == "" && state != "working"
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
		OpenedAt: time.Now().UTC().Format(time.RFC3339Nano), Host: s.host,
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

// renew sets the marker's time to now while it is still the one this sink
// wrote, and reports whether it did. The marker's bytes stay the same.
func (s *osc7501Sink) renew() bool {
	if s.written == nil {
		return false
	}
	touched := false
	_ = s.agentDir.withFD(func(dirfd int) error {
		var err error
		touched, err = touchWakeDialogMarkerIf(dirfd, s.agentDir, s.written)
		return err
	})
	return touched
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
	done := make(chan struct{})
	code, err := terminalrelay.Run(binaryPath, argv, env, osc7501RelayOutput(sink, &mu, os.Stdout, done))
	close(done)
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
// answers the status query, one goroutine writes the answers to the
// harness's input, so a harness that does not read its input cannot stop
// its own output. One answer waits while another is written; a further one
// is dropped. The goroutine ends when done closes.
func osc7501RelayOutput(sink *osc7501Sink, mu *sync.Mutex, out io.Writer, done <-chan struct{}) func(input io.Writer) io.Writer {
	return func(input io.Writer) io.Writer {
		parser := &osc7501Parser{onState: func(state, kind, id string) {
			mu.Lock()
			defer mu.Unlock()
			sink.onState(state, kind, id)
		}}
		if sink.harness.answersQuery {
			answers := make(chan string, 1)
			sink.answersEnded = make(chan struct{})
			go writeOSC7501Answers(sink, mu, input, answers, done)
			dropped := false
			parser.onQuery = func(terminator string) {
				select {
				case answers <- osc7501QueryReply + terminator:
				default:
					if !dropped {
						dropped = true
						sink.logf(mu, "amq coop exec: dropped an answer to %s's status query; an earlier answer is not read yet\n", sink.harness.name)
					}
				}
			}
		}
		return osc7501RelayWriter{parser: parser, out: out}
	}
}

// writeOSC7501Answers writes each answer to the harness's input until done
// closes. It logs the first answer and the first failure, and closes
// sink.answersEnded when it returns.
func writeOSC7501Answers(sink *osc7501Sink, mu *sync.Mutex, input io.Writer, answers <-chan string, done <-chan struct{}) {
	defer close(sink.answersEnded)
	answered, failed := false, false
	for {
		select {
		case <-done:
			return
		case answer := <-answers:
			_, err := io.WriteString(input, answer)
			// A closed input means the relay is ending.
			if errors.Is(err, os.ErrClosed) {
				return
			}
			select {
			case <-done:
				return
			default:
			}
			switch {
			case err != nil && !failed:
				failed = true
				sink.logf(mu, "amq coop exec: cannot answer %s's status query: %v\n", sink.harness.name, err)
			case err == nil && !answered:
				answered = true
				sink.logf(mu, "amq coop exec: answered %s's status query\n", sink.harness.name)
			}
		}
	}
}

// logf writes one line to the wake log, under mu.
func (s *osc7501Sink) logf(mu *sync.Mutex, format string, args ...any) {
	mu.Lock()
	defer mu.Unlock()
	if s.log != nil {
		_, _ = fmt.Fprintf(s.log, format, args...)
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

// EndOutput shows the bytes the parser still holds once the harness's
// output ends, such as a sequence it never finished. With none held it
// writes nothing: a write to a terminal that hung up fails, and the seat
// must still exit with the harness's code.
func (w osc7501RelayWriter) EndOutput() error {
	held := w.parser.end()
	if len(held) == 0 {
		return nil
	}
	_, err := w.out.Write(held)
	return err
}

func runTerminalRelayHelper(args []string) error {
	os.Exit(terminalrelay.RunHelper(args))
	return nil
}
