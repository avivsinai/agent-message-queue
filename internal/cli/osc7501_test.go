//go:build darwin || linux

package cli

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/harness"
)

// Bead agent-message-queue-vd4.4 (agy doorbell probe): the doorbell's Enter
// answered agy's "Run this command?" prompt. With AGY_CLI_OSC7501=on, which
// the person sets, agy reports the prompt as OSC 7501
// blocked:kind=permission; the relay holds the doorbell while it is open and
// passes agy's output through unchanged.
// field: agy doorbell parked while busy (2026-10-26): working removed the
// marker, so the wake spent its attempts on a busy agy and never rang at
// the end of the turn. working holds the doorbell until done or idle.
func TestAgyStatusHoldsTheDoorbellWhileAPromptOrTurnIsOpen(t *testing.T) {
	root := secureTempDirForTest(t)
	if err := fsq.EnsureAgentDirs(root, "agy"); err != nil {
		t.Fatal(err)
	}
	sink, err := newOSC7501Sink(root, "agy", agyStatus, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sink.Close() })
	parser := &osc7501Parser{onState: sink.onState}
	marker := filepath.Join(fsq.AgentBase(root, "agy"), wakeDialogFileName)

	// The steps run in order; kind is the marker kind after the step, ""
	// for no marker.
	steps := []struct {
		name   string
		chunks []string
		kind   string
	}{
		{"permission opens", []string{
			"Run this command?\x1b]0;agy\x07\x1b]7501;state=blocked:kind=perm",
			"ission:app=antigravity:msg=QQ==\x07 1. Yes",
		}, "permission"},
		{"working keeps", []string{"\x1b]7501;state=working:app=antigravity\x1b\\done"}, "working"},
		// agy reports working after each answered prompt, so a blocked
		// after it is a new prompt, not the turn.
		{"a second prompt opens", []string{"\x1b]7501;state=blocked:kind=permission:app=antigravity\x07"}, "permission"},
		{"working again keeps", []string{"\x1b]7501;state=working:app=antigravity\x07"}, "working"},
		{"done clears", []string{"\x1b]7501;state=done:app=antigravity\x07"}, ""},
		{"working opens", []string{"\x1b]7501;state=working:app=antigravity\x07"}, "working"},
		{"idle clears", []string{"\x1b]7501;state=idle:app=antigravity\x07"}, ""},
	}
	var shown, sent string
	for _, step := range steps {
		for _, chunk := range step.chunks {
			sent += chunk
			shown += string(parser.feed([]byte(chunk)))
		}
		raw, err := os.ReadFile(marker)
		switch {
		case step.kind == "" && !os.IsNotExist(err):
			t.Fatalf("%s: marker %q (%v), want none", step.name, raw, err)
		case step.kind != "" && err != nil:
			t.Fatalf("%s: no marker: %v", step.name, err)
		case step.kind != "":
			var got wakeDialogMarker
			if err := json.Unmarshal(raw, &got); err != nil || got.Kind != step.kind {
				t.Fatalf("%s: marker %q, want kind %q", step.name, raw, step.kind)
			}
		}
	}
	if shown != sent {
		t.Fatalf("shown %q, want agy's output %q", shown, sent)
	}
}

// #1190 review: the relay deleted .wake.dialog unconditionally when it
// started, on idle and on exit, so it could remove a live owner's
// permission hold or a marker that replaced its own. It removes only the
// exact marker it wrote.
func TestAgyRelayKeepsMarkersItDidNotWrite(t *testing.T) {
	root := secureTempDirForTest(t)
	if err := fsq.EnsureAgentDirs(root, "agy"); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(fsq.AgentBase(root, "agy"), wakeDialogFileName)
	foreign := []byte(`{"schema":1,"event":"PermissionRequest","opened_at":"x"}` + "\n")
	if err := os.WriteFile(marker, foreign, 0o600); err != nil {
		t.Fatal(err)
	}
	sink, err := newOSC7501Sink(root, "agy", agyStatus, nil)
	if err != nil {
		t.Fatal(err)
	}
	sink.onState("idle", "", "")
	if got, _ := os.ReadFile(marker); string(got) != string(foreign) {
		t.Fatalf("marker after relay start and idle = %q, want the foreign one", got)
	}
	sink.onState("blocked", "permission", "")
	if err := os.WriteFile(marker, foreign, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := sink.Close(); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(marker); string(got) != string(foreign) {
		t.Fatalf("marker after relay exit = %q, want the one that replaced the relay's", got)
	}
}

// coop exec relays the terminal of agy (only with its status on) and of
// Grok. Claude Code and Codex keep their dialog hooks, even though Codex
// writes the status unasked. The plan also sets the launch: agy says its
// guard at startup and gets brief status messages. Grok keeps the plain
// startup line and its environment, because whether it reports depends on
// the relay's answer.
func TestOSC7501RelayIsForAgyAndGrokOnly(t *testing.T) {
	on := []string{"AGY_CLI_OSC7501=on"}
	brief := append(slices.Clone(on), "AGY_CLI_OSC7501_MESSAGES=brief")
	for _, tc := range []struct {
		name, binary     string
		env              []string
		stdin, outputTTY bool
		want, guard      string
		wantEnv          []string
	}{
		{"grok", "/opt/bin/grok", nil, true, true, harness.Grok, "", nil},
		{"grok without a terminal", "/opt/bin/grok", nil, false, true, "", "", nil},
		// grok -p hello > out.txt: Grok's output stays its own.
		{"grok with its output redirected", "/opt/bin/grok", nil, true, false, "", "", nil},
		{"agy with its status on", "/opt/bin/agy", on, true, true, harness.Agy, harness.Agy, brief},
		{"agy with its output redirected", "/opt/bin/agy", on, true, false, harness.Agy, harness.Agy, brief},
		{"agy without it", "/opt/bin/agy", nil, true, true, "", "", nil},
		{"codex", "/opt/bin/codex", on, true, true, "", "", nil},
		{"claude", "/opt/bin/claude", on, true, true, "", "", nil},
		{"cursor", "/opt/bin/agent", on, true, true, "", "", nil},
		{"pi", "/opt/bin/pi", on, true, true, "", "", nil},
	} {
		relay := osc7501RelayPlan(tc.binary, tc.env, tc.stdin, tc.outputTTY)
		got, guard, env := "", "", tc.env
		if relay != nil {
			got, guard = relay.name, relay.startupGuard
			if relay.env != nil {
				env = relay.env(slices.Clone(tc.env))
			}
		}
		if tc.wantEnv == nil {
			tc.wantEnv = tc.env
		}
		if got != tc.want || guard != tc.guard || !slices.Equal(env, tc.wantEnv) {
			t.Errorf("%s: relay %q, startup guard %q, env %q; want %q, %q, %q", tc.name, got, guard, env, tc.want, tc.guard, tc.wantEnv)
		}
	}
}

// A relay that starts removes a marker an earlier relay of the same
// harness left, for example after a crash, so it cannot hold the new
// session. A marker another writer wrote stays.
func TestRelayStartRemovesALeftoverMarkerOfItsHarness(t *testing.T) {
	for _, tc := range []struct {
		name, harness, marker string
		removed               bool
	}{
		{"grok", harness.Grok, `{"schema":1,"event":"OSC7501","harness":"grok","kind":"permission","opened_at":"x"}`, true},
		{"agy", harness.Agy, `{"schema":1,"event":"OSC7501","harness":"agy","kind":"working","opened_at":"x"}`, true},
		{"grok keeps a hook marker", harness.Grok, `{"schema":1,"event":"PermissionRequest","opened_at":"x"}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := secureTempDirForTest(t)
			if err := fsq.EnsureAgentDirs(root, "seat"); err != nil {
				t.Fatal(err)
			}
			marker := filepath.Join(fsq.AgentBase(root, "seat"), wakeDialogFileName)
			if err := os.WriteFile(marker, []byte(tc.marker+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			relay := &grokStatus
			if tc.harness == harness.Agy {
				relay = &agyStatus
			}
			sink, err := newOSC7501Sink(root, "seat", *relay, nil)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = sink.Close() })
			if _, err := os.Stat(marker); os.IsNotExist(err) != tc.removed {
				t.Fatalf("marker removed = %v, want %v", os.IsNotExist(err), tc.removed)
			}
		})
	}
}

// relayWake is a wake whose doorbell the relay of binary's seat guards, as
// coop exec plans it. feed passes the harness's output through the relay's
// output side and returns what the relay shows. replies is what the relay
// wrote to the harness's input.
func relayWake(t *testing.T, binary string, env []string) (h *wakeHoldHarness, feed func(string) string, replies *syncBuffer) {
	t.Helper()
	h = newWakeHoldHarness(t, wakeHoldPolicy{})
	// The relay dates its marker with the real clock.
	h.now = time.Now()
	relay := osc7501RelayPlan(binary, env, true, true)
	if relay == nil {
		t.Fatalf("no relay for %s", binary)
	}
	agentDir, err := openWakeAgentDir(h.root, "codex")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = agentDir.Close() })
	h.cfg.dialogSource = wakeDialogSourceInDir(agentDir, relay.name)
	h.cfg.dialogHoldReason = wakeDialogHoldReasonInDir(agentDir)
	sink, err := newOSC7501Sink(h.root, "codex", *relay, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sink.Close() })
	done := make(chan struct{})
	t.Cleanup(func() { close(done) })
	var shown bytes.Buffer
	replies = new(syncBuffer)
	out := osc7501RelayOutput(sink, new(sync.Mutex), &shown, done)(replies)
	return h, func(data string) string {
		shown.Reset()
		if _, err := out.Write([]byte(data)); err != nil {
			t.Fatal(err)
		}
		return shown.String()
	}, replies
}

func grokRelayWake(t *testing.T) (*wakeHoldHarness, func(string) string) {
	h, feed, _ := relayWake(t, "/opt/bin/grok", nil)
	return h, feed
}

type relayStep struct {
	name, out string
	held      bool
}

// runRelaySteps feeds each step's output through the relay. The output must
// pass unchanged, and mail must ring after the step only when the step
// leaves no prompt open.
func runRelaySteps(t *testing.T, h *wakeHoldHarness, feed func(string) string, steps []relayStep) {
	t.Helper()
	waiting := false
	for i, step := range steps {
		if shown := feed(step.out); shown != step.out {
			t.Fatalf("%s: shown %q, want the harness's output %q", step.name, shown, step.out)
		}
		if !waiting {
			h.send(fmt.Sprintf("m%d", i), format.PriorityNormal)
		}
		h.advance(wakeDialogRecheck)
		h.scan(h.cfg)
		if got, want := h.rings(), map[bool]int{true: 0, false: 1}[step.held]; got != want {
			t.Fatalf("%s: doorbells = %d, want %d", step.name, got, want)
		}
		if waiting = step.held; !waiting {
			h.drain()
		}
	}
}

// Grok reports an open permission, question or sign-in prompt only as an
// OSC 7501 blocked status. The doorbell waits while one is open and rings
// once Grok reports working, done, idle, error or clear. A child's record
// (with an id), a clear of it included, does not close the prompt, and the
// fields may come in any order. Grok's output passes through unchanged.
func TestGrokStatusHoldsTheDoorbellUntilThePromptCloses(t *testing.T) {
	h, feed := grokRelayWake(t)
	b64 := base64.StdEncoding.EncodeToString
	runRelaySteps(t, h, feed, []relayStep{
		{"permission opens", "Run make test?\x1b]7501;state=blocked:kind=permission:app=grok-build:msg=" + b64([]byte("approve Bash: make test")) + "\x07 1. Yes", true},
		{"answered", "\x1b]7501;state=working:app=grok-build:msg=" + b64([]byte("Responding")) + "\x1b\\", false},
		{"question opens", "\x1b]7501;app=grok-build:kind=question:state=blocked\x07", true},
		{"a child finishes", "\x1b]7501;state=done:id=task-1:app=grok-build\x07", true},
		{"done", "\x1b]7501;state=done:app=grok-build\x07", false},
		{"sign-in opens", "\x1b]7501;state=blocked:kind=auth:app=grok-build\x07", true},
		{"a child is cleared", "\x1b]7501;state=clear:id=task-1\x07", true},
		{"clear", "\x1b]7501;state=clear\x07", false},
		{"permission opens again", "\x1b]7501;state=blocked:kind=permission:app=grok-build\x07", true},
		{"error", "\x1b]7501;state=error:app=grok-build\x07", false},
		{"sign-in opens again", "\x1b]7501;state=blocked:kind=auth:app=grok-build\x07", true},
		{"idle", "\x1b]7501;state=idle:app=grok-build\x07", false},
	})
}

// A Grok that sends no status, even after the relay answers its status
// query, keeps the plain doorbell: its other output passes through, no
// marker is written, and mail rings at once.
func TestGrokWithoutTheStatusKeepsThePlainDoorbell(t *testing.T) {
	h, feed := grokRelayWake(t)
	out := "\x1b]0;grok\x07Grok ready\r\n> "
	if shown := feed("\x1b]7501;?\x1b\\" + out); shown != out {
		t.Fatalf("shown %q, want %q", shown, out)
	}
	marker := filepath.Join(fsq.AgentBase(h.root, "codex"), wakeDialogFileName)
	if raw, err := os.ReadFile(marker); !os.IsNotExist(err) {
		t.Fatalf("marker %q (%v), want none", raw, err)
	}
	h.send("a", format.PriorityNormal)
	h.scan(h.cfg)
	if got := h.rings(); got != 1 {
		t.Fatalf("doorbells = %d, want 1", got)
	}
}

// relayOutputFor is the relay's output side for the harness coop exec plans
// for binary, with what it shows, what it writes to the harness's input, and
// its log.
func relayOutputFor(t *testing.T, binary string, env []string) (w func([]byte), shown *bytes.Buffer, input, log *syncBuffer) {
	t.Helper()
	relay := osc7501RelayPlan(binary, env, true, true)
	if relay == nil {
		t.Fatalf("no relay for %s", binary)
	}
	root := secureTempDirForTest(t)
	if err := fsq.EnsureAgentDirs(root, relay.name); err != nil {
		t.Fatal(err)
	}
	shown, input, log = new(bytes.Buffer), new(syncBuffer), new(syncBuffer)
	sink, err := newOSC7501Sink(root, relay.name, *relay, log)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sink.Close() })
	done := make(chan struct{})
	t.Cleanup(func() { close(done) })
	out := osc7501RelayOutput(sink, new(sync.Mutex), shown, done)(input)
	return func(data []byte) {
		if n, err := out.Write(data); err != nil || n != len(data) {
			t.Fatalf("write = %d, %v", n, err)
		}
	}, shown, input, log
}

// Grok sends its status only after its terminal answers the status query
// (OSC 7501 ; ?), and tmux and most terminals do not answer it. The relay
// answers as Grok's terminal, once per query and with the query's own
// terminator, and does not pass the query on, so an outer terminal cannot
// answer a second time.
func TestGrokRelayAnswersTheStatusQuery(t *testing.T) {
	const reply = "\x1b]7501;?:states=idle,working,done,blocked,error:kinds=permission,question,auth"
	for _, tc := range []struct {
		name   string
		chunks []string
		// want is what the relay has written to Grok's input after each
		// chunk.
		want []string
	}{
		{"ESC \\ query", []string{"a\x1b]7501;?\x1b\\b"}, []string{reply + "\x1b\\"}},
		{"query split across two writes", []string{"a\x1b]7501;", "?\x1b\\b"}, []string{"", reply + "\x1b\\"}},
		{"BEL query", []string{"a\x1b]7501;?\x07b"}, []string{reply + "\x07"}},
		{"two queries", []string{"a\x1b]7501;?\x07", "\x1b]7501;?\x07b"}, []string{reply + "\x07", reply + "\x07" + reply + "\x07"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			write, shown, input, log := relayOutputFor(t, "/opt/bin/grok", nil)
			for i, chunk := range tc.chunks {
				write([]byte(chunk))
				eventually(t, "the answers so far", func() bool { return input.String() == tc.want[i] })
			}
			if shown.String() != "ab" {
				t.Fatalf("shown %q, want \"ab\"", shown)
			}
			eventually(t, "one answer line", func() bool { return strings.Count(log.String(), "answered grok's status query") == 1 })
		})
	}
}

// agy's status is turned on by AGY_CLI_OSC7501=on, so its relay does not
// answer the query: the query reaches the outer terminal byte for byte.
func TestAgyRelayPassesTheStatusQueryOn(t *testing.T) {
	write, shown, input, _ := relayOutputFor(t, "/opt/bin/agy", []string{"AGY_CLI_OSC7501=on"})
	out := "a\x1b]7501;?\x1b\\b\x1b]7501;?\x07"
	write([]byte(out))
	if shown.String() != out || input.Len() != 0 {
		t.Fatalf("shown %q, reply %q; want agy's output unchanged and no reply", shown, input)
	}
}

// A subagent's prompt shows in Grok's own terminal, so its blocked record
// (one with an id) holds the doorbell too, also while Grok's own record
// says working. A later record of that id, or a clear of it or of a
// parent, releases it, and so does the end of Grok's own turn (idle, done
// or error), for a subagent whose record Grok never closed. The doorbell
// waits while any record holds.
func TestGrokSubagentPromptHoldsTheDoorbell(t *testing.T) {
	h, feed := grokRelayWake(t)
	runRelaySteps(t, h, feed, []relayStep{
		{"Grok works", "\x1b]7501;state=working\x07", false},
		{"a subagent asks permission", "\x1b]7501;state=blocked:kind=permission:id=task-1\x07", true},
		{"Grok reports working again", "\x1b]7501;state=working\x07", true},
		{"another subagent finishes", "\x1b]7501;state=done:id=task-2\x07", true},
		{"the prompt is answered", "\x1b]7501;id=task-1:state=working\x07", false},
		{"a nested subagent asks", "\x1b]7501;state=blocked:kind=question:id=task-1/a\x07", true},
		{"a subagent with a longer id asks", "\x1b]7501;state=blocked:kind=permission:id=task-10\x07", true},
		{"task-1 is cleared with its children", "\x1b]7501;state=clear:id=task-1\x07", true},
		{"task-10 ends", "\x1b]7501;state=done:id=task-10\x07", false},
		{"Grok and a subagent both ask", "\x1b]7501;state=blocked:kind=permission\x07\x1b]7501;state=blocked:kind=auth:id=task-3\x07", true},
		{"Grok's prompt is answered", "\x1b]7501;state=working\x07", true},
		{"the subagent's prompt is answered", "\x1b]7501;state=idle:id=task-3\x07", false},
		{"a subagent asks again", "\x1b]7501;state=blocked:kind=permission:id=task-4\x07", true},
		{"Grok is done and never closed it", "\x1b]7501;state=done\x07", false},
		{"another subagent asks", "\x1b]7501;state=blocked:kind=question:id=task-5/a\x07", true},
		{"Grok is idle and never closed it", "\x1b]7501;state=idle\x07", false},
		{"a subagent asks after that", "\x1b]7501;state=blocked:kind=auth:id=task-7\x07", true},
		{"Grok fails with an error and never closed it", "\x1b]7501;state=error\x07", false},
		{"a subagent asks once more", "\x1b]7501;state=blocked:kind=permission:id=task-6\x07", true},
		{"clear", "\x1b]7501;state=clear\x07", false},
	})
}

// agy's relay reads only agy's own record, as before Grok's child records
// were read: a child's record neither holds nor releases.
func TestAgyRelayIgnoresChildRecords(t *testing.T) {
	h, feed, _ := relayWake(t, "/opt/bin/agy", []string{"AGY_CLI_OSC7501=on"})
	runRelaySteps(t, h, feed, []relayStep{
		{"a child asks", "\x1b]7501;state=blocked:kind=permission:id=task-1\x07", false},
		{"agy asks", "\x1b]7501;state=blocked:kind=permission\x07", true},
		{"a child finishes", "\x1b]7501;state=done:id=task-1\x07", true},
		{"agy is idle", "\x1b]7501;state=idle\x07", false},
	})
}

// After 10 minutes the wake reads a relay marker as closed. A harness that
// reports the same prompt again renews the marker, so the hold lasts while
// the reports come. Before, only the first report of a kind wrote it, so a
// prompt open 10 minutes got the doorbell.
func TestARepeatedPromptReportRenewsTheHold(t *testing.T) {
	for _, tc := range []struct {
		name, binary string
		env          []string
	}{
		{"grok", "/opt/bin/grok", nil},
		{"agy", "/opt/bin/agy", []string{"AGY_CLI_OSC7501=on"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, feed, _ := relayWake(t, tc.binary, tc.env)
			blocked := "\x1b]7501;state=blocked:kind=permission\x07"
			marker := filepath.Join(fsq.AgentBase(h.root, "codex"), wakeDialogFileName)
			// The wake reads a marker's age from its file time.
			age := func() {
				t.Helper()
				opened := h.now.Add(-wakeDialogQuietHold - time.Minute)
				if err := os.Chtimes(marker, opened, opened); err != nil {
					t.Fatal(err)
				}
			}
			feed(blocked)
			age()
			runRelaySteps(t, h, feed, []relayStep{
				{"the same prompt is reported again", blocked, true},
			})
			age()
			h.advance(wakeDialogRecheck)
			h.scan(h.cfg)
			if h.rings() != 1 {
				t.Fatal("a marker 11 minutes old still held the doorbell")
			}
		})
	}
}

// A DCS string, such as tmux's passthrough wrapper (ESC P tmux; ... ESC \,
// each inner ESC doubled), and SOS, PM and APC strings belong to the outer
// terminal, also right after an unfinished status sequence.
// The relay passes them byte for byte, also one byte per write, answers no
// query inside them and reads no status there. After the string ends, it
// answers Grok's own query again.
func TestGrokRelayPassesStringSequencesUnread(t *testing.T) {
	const query = "\x1b]7501;?\x07"
	const reply = "\x1b]7501;?:states=idle,working,done,blocked,error:kinds=permission,question,auth\x07"
	for _, tc := range []struct{ name, out string }{
		{"tmux passthrough", "\x1bPtmux;\x1b\x1b]7501;?\x1b\x1b\\\x1b\x1b]7501;state=blocked:kind=permission\x07\x1b\\"},
		{"APC string", "\x1b_Gq=2;\x1b]7501;state=blocked:kind=auth\x07\x1b\\"},
		{"SOS string", "\x1bXa\x1b]7501;state=blocked:kind=auth\x07\x1b\\"},
		{"PM string", "\x1b^a\x1b]7501;?\x07\x1b\\"},
		{"tmux passthrough after an unfinished status", "\x1b]7501;state=x\x1bPtmux;\x1b\x1b]7501;?\x07\x1b\\"},
	} {
		for _, split := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, one byte per write %v", tc.name, split), func(t *testing.T) {
				h, feed, replies := relayWake(t, "/opt/bin/grok", nil)
				shown := ""
				if split {
					for i := range len(tc.out) {
						shown += feed(tc.out[i : i+1])
					}
				} else {
					shown = feed(tc.out)
				}
				if shown != tc.out || replies.Len() != 0 {
					t.Fatalf("shown %q, replies %q; want the string unchanged and no reply", shown, replies)
				}
				h.send("a", format.PriorityNormal)
				h.advance(wakeDialogRecheck)
				h.scan(h.cfg)
				if h.rings() != 1 {
					t.Fatal("a status inside the string held the doorbell")
				}
				if shown := feed(query); shown != "" {
					t.Fatalf("after the string: shown %q, want Grok's query taken", shown)
				}
				eventually(t, "Grok's query answered", func() bool { return replies.String() == reply })
			})
		}
	}
}

// CAN and SUB cancel a string, as they do in a terminal, so a status or
// query after them is Grok's own again.
func TestGrokRelayReadsAgainAfterACancelledString(t *testing.T) {
	const reply = "\x1b]7501;?:states=idle,working,done,blocked,error:kinds=permission,question,auth\x07"
	for _, cancel := range []string{"\x18", "\x1a"} {
		h, feed, replies := relayWake(t, "/opt/bin/grok", nil)
		status := "\x1b]7501;state=blocked:kind=permission\x07"
		if shown := feed("\x1bPq#0" + cancel + "\x1b]7501;?\x07" + status); shown != "\x1bPq#0"+cancel+status {
			t.Fatalf("shown %q, want all but the query", shown)
		}
		eventually(t, "the query after the cancel answered", func() bool { return replies.String() == reply })
		h.send("a", format.PriorityNormal)
		h.advance(wakeDialogRecheck)
		h.scan(h.cfg)
		if h.rings() != 0 {
			t.Fatal("the prompt after the cancel did not hold the doorbell")
		}
	}
}

// syncBuffer is a buffer the relay's answer goroutine and the test share.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func (s *syncBuffer) Len() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Len()
}

// eventually fails the test when cond does not hold within 2 seconds.
func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for deadline := time.Now().Add(2 * time.Second); !cond(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}

// A harness may report one open prompt again and again. The marker's bytes,
// and so its opened_at, stay the same, and the wake shows one held notice:
// only the file time moves, so the 10-minute age counts from the last
// report. Before, each report wrote a new opened_at, and the wake read a new
// prompt each time.
func TestARepeatedReportOfOnePromptKeepsItsMarker(t *testing.T) {
	for _, tc := range []struct {
		name, binary string
		env          []string
	}{
		{"grok", "/opt/bin/grok", nil},
		{"agy", "/opt/bin/agy", []string{"AGY_CLI_OSC7501=on"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, feed, _ := relayWake(t, tc.binary, tc.env)
			notices := 0
			h.cfg.settings.heldNotice = true
			h.cfg.desktopNotify = func(string, string) error { notices++; return nil }
			marker := filepath.Join(fsq.AgentBase(h.root, "codex"), wakeDialogFileName)
			openedAt := func() string {
				t.Helper()
				raw, err := os.ReadFile(marker)
				var m wakeDialogMarker
				if err != nil || json.Unmarshal(raw, &m) != nil {
					t.Fatalf("marker %q, %v", raw, err)
				}
				return m.OpenedAt
			}
			blocked := "\x1b]7501;state=blocked:kind=permission\x07"
			feed(blocked)
			first := openedAt()
			h.send("a", format.PriorityNormal)
			for i := range 10 {
				if i > 0 {
					feed(blocked)
				}
				h.advance(wakeDialogRecheck)
				h.scan(h.cfg)
			}
			if h.rings() != 0 || notices != 1 || openedAt() != first {
				t.Fatalf("doorbells %d, held notices %d, opened_at %q; want 0, 1 and %q", h.rings(), notices, openedAt(), first)
			}
			// Another writer's marker is not renewed: the next report
			// writes the relay's own marker over it.
			other := `{"schema":1,"event":"OSC7501","harness":"` + tc.name + `","kind":"permission","opened_at":"2000-01-01T00:00:00Z"}` + "\n"
			if err := os.WriteFile(marker, []byte(other), 0o600); err != nil {
				t.Fatal(err)
			}
			feed(blocked)
			if got := openedAt(); got == "2000-01-01T00:00:00Z" {
				t.Fatalf("opened_at %q: the report renewed a marker the relay did not write", got)
			}
		})
	}
}

// blockedInput is a harness input that takes nothing until release closes,
// like a pseudo-terminal whose program does not read its input.
type blockedInput struct {
	writing chan struct{}
	release chan struct{}
}

func (b *blockedInput) Write(p []byte) (int, error) {
	select {
	case b.writing <- struct{}{}:
	default:
	}
	<-b.release
	return 0, io.ErrClosedPipe
}

// The relay answers on its own goroutine, so a harness that does not read
// its input cannot stop its own output: a second query and more text still
// reach the outer terminal while the first answer waits, and answers beyond
// one waiting are dropped and logged once. When the relay ends, the
// goroutine stops, also while it waits on a write.
func TestGrokRelayOutputDoesNotWaitForItsAnswers(t *testing.T) {
	relay := osc7501RelayPlan("/opt/bin/grok", nil, true, true)
	root := secureTempDirForTest(t)
	if err := fsq.EnsureAgentDirs(root, "grok"); err != nil {
		t.Fatal(err)
	}
	log := new(syncBuffer)
	sink, err := newOSC7501Sink(root, "grok", *relay, log)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sink.Close() })
	input := &blockedInput{writing: make(chan struct{}, 1), release: make(chan struct{})}
	done := make(chan struct{})
	var shown syncBuffer
	out := osc7501RelayOutput(sink, new(sync.Mutex), &shown, done)(input)
	query := "\x1b]7501;?\x07"
	wrote := make(chan struct{})
	go func() {
		defer close(wrote)
		_, _ = out.Write([]byte("a" + query))
		<-input.writing
		for _, chunk := range []string{query + "more text", query + query + " end"} {
			_, _ = out.Write([]byte(chunk))
		}
	}()
	select {
	case <-wrote:
	case <-time.After(2 * time.Second):
		close(input.release)
		t.Fatal("the relay's output waited for an answer Grok does not read")
	}
	if shown.String() != "amore text end" {
		t.Fatalf("shown %q, want all text without the queries", shown.String())
	}
	eventually(t, "one dropped-answer log line", func() bool {
		return strings.Count(log.String(), "dropped an answer to grok's status query") == 1
	})
	close(done)
	close(input.release)
	waitAnswersEnded(t, sink)
	if strings.Contains(log.String(), "cannot answer") {
		t.Fatalf("log %q: a write that failed after the relay ended was logged", log.String())
	}
}

// A record's id and kind are bounded, so a long or endless stream of
// records cannot grow the relay's memory or its log: an id or kind over 128
// bytes is ignored, at most 256 records hold at once, and at most 4 unknown
// blocked kinds are logged per launch.
func TestOSC7501SinkBoundsItsRecords(t *testing.T) {
	root := secureTempDirForTest(t)
	if err := fsq.EnsureAgentDirs(root, "grok"); err != nil {
		t.Fatal(err)
	}
	log := new(syncBuffer)
	sink, err := newOSC7501Sink(root, "grok", grokStatus, log)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sink.Close() })
	sink.onState("blocked", "permission", strings.Repeat("a", 129))
	sink.onState("blocked", strings.Repeat("k", 129), "")
	if len(sink.holds) != 0 || log.Len() != 0 {
		t.Fatalf("holds %d, log %q after over-long fields; want none", len(sink.holds), log.String())
	}
	sink.onState("blocked", "permission", strings.Repeat("a", 128))
	if len(sink.holds) != 1 {
		t.Fatalf("holds = %d after a 128-byte id, want 1", len(sink.holds))
	}
	sink.onState("done", "", strings.Repeat("a", 128))
	// Each new record writes the marker, so the first 254 are set directly.
	for i := range 254 {
		sink.holds[fmt.Sprintf("task-%d", i)] = "permission"
	}
	for i := 254; i < 260; i++ {
		sink.onState("blocked", "permission", fmt.Sprintf("task-%d", i))
	}
	if len(sink.holds) != 256 {
		t.Fatalf("holds = %d, want 256", len(sink.holds))
	}
	for i := range 10 {
		sink.onState("blocked", fmt.Sprintf("new-kind-%d", i), "")
	}
	if got := strings.Count(log.String(), "reports blocked kind"); got != 4 {
		t.Fatalf("logged %d unknown kinds, want 4", got)
	}
}

// failingInput is a harness input whose every write fails with err.
type failingInput struct {
	err   error
	calls chan struct{}
}

func (f failingInput) Write([]byte) (int, error) {
	f.calls <- struct{}{}
	return 0, &os.PathError{Op: "write", Path: "/dev/ptmx", Err: f.err}
}

// When Grok exits, the relay closes its input before the relay ends. An
// answer still waiting then fails with a closed file, and that is the
// normal end, not a failure for the log. Any other write error is a real
// failure: it is logged, once.
func TestGrokRelayLogsAFailedAnswerUnlessItsInputClosed(t *testing.T) {
	for _, tc := range []struct {
		name  string
		err   error
		lines int
	}{
		{"input closed at exit", os.ErrClosed, 0},
		{"input error", syscall.EIO, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			relay := osc7501RelayPlan("/opt/bin/grok", nil, true, true)
			root := secureTempDirForTest(t)
			if err := fsq.EnsureAgentDirs(root, "grok"); err != nil {
				t.Fatal(err)
			}
			log := new(syncBuffer)
			sink, err := newOSC7501Sink(root, "grok", *relay, log)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = sink.Close() })
			done := make(chan struct{})
			t.Cleanup(func() { close(done) })
			input := failingInput{err: tc.err, calls: make(chan struct{}, 1)}
			out := osc7501RelayOutput(sink, new(sync.Mutex), io.Discard, done)(input)
			if _, err := out.Write([]byte("\x1b]7501;?\x07")); err != nil {
				t.Fatal(err)
			}
			select {
			case <-input.calls:
			case <-time.After(2 * time.Second):
				t.Fatal("the answer was not written")
			}
			const line = "amq coop exec: cannot answer grok's status query: write /dev/ptmx: "
			if tc.lines > 0 {
				eventually(t, "the failure line", func() bool { return strings.Count(log.String(), line) == tc.lines })
				return
			}
			// A closed input ends the answer goroutine, with no log line.
			waitAnswersEnded(t, sink)
			if strings.Contains(log.String(), line) {
				t.Fatalf("log %q: a closed input was logged as a failure", log.String())
			}
		})
	}
}

// waitAnswersEnded fails the test when the relay's answer goroutine has not
// returned within 2 seconds.
func waitAnswersEnded(t *testing.T, sink *osc7501Sink) {
	t.Helper()
	select {
	case <-sink.answersEnded:
	case <-time.After(2 * time.Second):
		t.Fatal("the answer goroutine did not end")
	}
}

// CAN and SUB cancel a status sequence, as they do in a terminal: it passes
// through unread, and the text after it shows in the same write. A prompt
// such as "Password: " after a cancelled sequence must show, because the
// program waits for a key.
func TestGrokRelayShowsTheTextAfterACancelledStatus(t *testing.T) {
	for _, step := range []relayStep{
		{"CAN in a query", "\x1b]7501;?\x18Password: ", false},
		{"SUB in a query", "\x1b]7501;?\x1aPassword: ", false},
		{"CAN in a status", "\x1b]7501;state=blocked:kind=permission\x18Password: ", false},
		{"SUB in a status", "\x1b]7501;state=blocked:kind=permission\x1aPassword: ", false},
		{"CAN right after the ESC of a terminator", "\x1b]7501;state=blocked:kind=permission\x1b\x18Password: ", false},
	} {
		t.Run(step.name, func(t *testing.T) {
			// The cancelled sequence is neither a status nor a query, so
			// nothing is answered.
			states, queries := 0, 0
			parser := &osc7501Parser{
				onState: func(string, string, string) { states++ },
				onQuery: func(string) { queries++ },
			}
			if shown := string(parser.feed([]byte(step.out))); shown != step.out || states+queries != 0 {
				t.Fatalf("shown %q with %d statuses and %d answers; want it all unread", shown, states, queries)
			}
			h, feed, _ := relayWake(t, "/opt/bin/grok", nil)
			runRelaySteps(t, h, feed, []relayStep{step})
		})
	}
}

// When Grok's output ends inside a sequence, the relay shows the bytes it
// still holds, so nothing Grok wrote is lost.
func TestGrokRelayShowsHeldBytesWhenTheOutputEnds(t *testing.T) {
	relay := osc7501RelayPlan("/opt/bin/grok", nil, true, true)
	root := secureTempDirForTest(t)
	if err := fsq.EnsureAgentDirs(root, "grok"); err != nil {
		t.Fatal(err)
	}
	sink, err := newOSC7501Sink(root, "grok", *relay, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sink.Close() })
	done := make(chan struct{})
	t.Cleanup(func() { close(done) })
	var shown bytes.Buffer
	out := osc7501RelayOutput(sink, new(sync.Mutex), &shown, done)(io.Discard)
	data := "bye\x1b]7501;state=blo"
	if _, err := out.Write([]byte(data)); err != nil {
		t.Fatal(err)
	}
	if shown.String() != "bye" {
		t.Fatalf("shown %q before the end, want \"bye\"", shown.String())
	}
	ender, ok := out.(interface{ EndOutput() error })
	if !ok {
		t.Fatal("the relay's output side cannot show what it holds when the output ends")
	}
	if err := ender.EndOutput(); err != nil || shown.String() != data {
		t.Fatalf("shown %q, %v at the end; want %q", shown.String(), err, data)
	}
}

// hungUp is an outer terminal that hung up: every write fails.
type hungUp struct{ writes int }

func (h *hungUp) Write([]byte) (int, error) {
	h.writes++
	return 0, syscall.EIO
}

// When the outer terminal hangs up and Grok then exits with nothing held,
// the end of the output writes nothing and reports no error, so the seat
// exits with Grok's own code. A write there fails with EIO, and the relay
// would report that instead.
func TestGrokRelayEndsQuietlyOnAHungUpTerminal(t *testing.T) {
	relay := osc7501RelayPlan("/opt/bin/grok", nil, true, true)
	root := secureTempDirForTest(t)
	if err := fsq.EnsureAgentDirs(root, "grok"); err != nil {
		t.Fatal(err)
	}
	sink, err := newOSC7501Sink(root, "grok", *relay, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sink.Close() })
	done := make(chan struct{})
	t.Cleanup(func() { close(done) })
	outer := &hungUp{}
	out := osc7501RelayOutput(sink, new(sync.Mutex), outer, done)(io.Discard)
	ender, ok := out.(interface{ EndOutput() error })
	if !ok {
		t.Fatal("the relay's output side has no end")
	}
	if err := ender.EndOutput(); err != nil || outer.writes != 0 {
		t.Fatalf("end of output = %v after %d writes; want no error and no write", err, outer.writes)
	}
}
