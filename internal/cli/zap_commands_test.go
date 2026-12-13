//go:build unix

package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/instruction"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
)

// A closed queue must keep its exact entries and bytes until resume.
func TestQueueCommandsRespectPause(t *testing.T) {
	for _, tc := range []struct {
		name string
		run  func([]string) error
		args []string
	}{
		{"init", runInit, []string{"--root", "CHILD", "--agents", "alice"}},
		{"session", runSessionCreate, []string{"--root", "ROOT", "late"}},
		{"send", runSend, []string{"--root", "ROOT", "--me", "bob", "--to", "alice", "--body", "hello"}},
		{"instruction configure", runInstructionConfigure, []string{"--root", "ROOT", "--seat", "alice", "--harness", "pi", "--native-session", "sess", "--target-id", "target", "--instance", "instance", "--enable", "--json"}},
		{"read", runRead, []string{"--root", "ROOT", "--me", "bob", "--id", "ID"}},
		{"drain", runDrain, []string{"--root", "ROOT", "--me", "bob", "--for-turn"}},
		{"monitor", runMonitor, []string{"--root", "ROOT", "--me", "bob", "--timeout", "1s"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, _ := probeZapRoot(t)
			if err := runSend([]string{"--root", root, "--me", "alice", "--to", "bob", "--body", "original"}); err != nil {
				t.Fatal(err)
			}
			entries, err := os.ReadDir(fsq.AgentInboxNew(root, "bob"))
			if err != nil || len(entries) != 1 {
				t.Fatalf("seed: %v %v", entries, err)
			}
			for i, arg := range tc.args {
				switch arg {
				case "ROOT":
					tc.args[i] = root
				case "CHILD":
					tc.args[i] = filepath.Join(root, "late")
				case "ID":
					tc.args[i] = strings.TrimSuffix(entries[0].Name(), ".md")
				}
			}
			if err := zapgate.Pause(root); err != nil {
				t.Fatal(err)
			}
			before := snapshotTreeDigest(t, root)
			if err := tc.run(tc.args); err == nil || GetExitCode(err) != ExitActionRequired || !strings.Contains(err.Error(), "ZAP_GATE_CLOSED") {
				t.Fatalf("expected pause refusal: %v", err)
			}
			if before != snapshotTreeDigest(t, root) {
				t.Fatal("refusal changed queue")
			}
			if err := zapgate.Resume(root); err != nil {
				t.Fatal(err)
			}
			if err := tc.run(tc.args); err != nil {
				t.Fatal(err)
			}
			if before == snapshotTreeDigest(t, root) {
				t.Fatal("resumed command made no change")
			}
		})
	}
}

func TestInstructionNativeCaptureRespectsPause(t *testing.T) {
	root, _ := probeZapRoot(t)
	if err := runInstructionConfigure([]string{"--root", root, "--seat", "alice", "--harness", "pi", "--native-session", "sess", "--target-id", "target", "--instance", "instance", "--enable", "--json"}); err != nil {
		t.Fatal(err)
	}
	input := instruction.TerminalInput{Harness: "pi", Seat: "alice", NativeSession: "sess", TargetID: "target", Instance: "instance",
		EventID: "2026-01-02T03-04-05.006Z_pid123_abcd1234", Interactive: true, Words: "owner words", ObservedAt: time.Date(2026, 1, 2, 3, 4, 5, 6000, time.UTC)}
	wire, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	if err := zapgate.Pause(root); err != nil {
		t.Fatal(err)
	}
	before := snapshotTreeDigest(t, root)
	_, _ = captureOutput(t, func() error {
		err := runNativeInstructionCapture([]string{"--root", root}, bytes.NewReader(wire))
		if err == nil || GetExitCode(err) != ExitActionRequired || !strings.Contains(err.Error(), "ZAP_GATE_CLOSED") {
			t.Fatalf("expected pause refusal: %v", err)
		}
		return nil
	})
	if before != snapshotTreeDigest(t, root) {
		t.Fatal("paused capture changed the queue")
	}
	if err := zapgate.Resume(root); err != nil {
		t.Fatal(err)
	}
	_, _ = captureOutput(t, func() error {
		if err := runNativeInstructionCapture([]string{"--root", root}, bytes.NewReader(wire)); err != nil {
			t.Fatal(err)
		}
		return nil
	})
	if before == snapshotTreeDigest(t, root) {
		t.Fatal("resumed capture made no change")
	}
}

func TestQueueReadsRemainAvailableDuringPause(t *testing.T) {
	root, _ := probeZapRoot(t)
	args := []string{"--root", root, "--me", "alice", "--json"}
	for _, state := range []string{"open", "closed"} {
		if state == "closed" {
			if err := zapgate.Pause(root); err != nil {
				t.Fatal(err)
			}
		}
		before := snapshotTreeDigest(t, root)
		for name, run := range map[string]func([]string) error{"list": runList, "who": runWho, "thread list": runThreadList} {
			if err := run(args); err != nil {
				t.Fatalf("%s on %s: %v", name, state, err)
			}
		}
		if before != snapshotTreeDigest(t, root) {
			t.Fatalf("reads changed the %s queue", state)
		}
	}
}
