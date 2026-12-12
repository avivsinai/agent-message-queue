package claude

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/lock"
)

func TestGateDecisionLogFailureDoesNotChangeAsk(t *testing.T) {
	home, cwd := t.TempDir(), t.TempDir()
	enableGateForTest(t, home)
	if err := os.Mkdir(filepath.Join(home, ".amq", "gate-decisions.jsonl"), 0o700); err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	if code := RunGateHook(home, strings.NewReader(gatePayload(cwd, "gh pr merge 42")), &output); code != 0 {
		t.Fatalf("exit = %d, want 0", code)
	}
	_, decision, _ := gateResponse(t, output.String())
	if decision != "ask" {
		t.Fatalf("log failure changed decision to %q", decision)
	}
}

func TestGateDecisionLogFailureKeepsAllow(t *testing.T) {
	for _, enabled := range []bool{true, false} {
		t.Run(fmt.Sprintf("policy_enabled_%v", enabled), func(t *testing.T) {
			home, cwd := t.TempDir(), t.TempDir()
			enableGateForTest(t, home)
			if !enabled {
				if err := os.WriteFile(filepath.Join(home, ".amq", "one-way-actions.json"), []byte(`{"enabled":false}`), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.Mkdir(filepath.Join(home, ".amq", "gate-decisions.jsonl"), 0o700); err != nil {
				t.Fatal(err)
			}
			var output bytes.Buffer
			if code := RunGateHook(home, strings.NewReader(gatePayload(cwd, "make test")), &output); code != 0 || output.Len() != 0 {
				t.Fatalf("allow changed by log failure: code=%d output=%q", code, output.String())
			}
		})
	}
}

func TestGateHookHeldLogLockKeepsDecisions(t *testing.T) {
	for _, test := range []struct {
		command, decision string
	}{
		{command: "make test", decision: "allow"},
		{command: "gh pr merge 42", decision: "ask"},
	} {
		t.Run(test.decision, func(t *testing.T) {
			home, cwd := t.TempDir(), t.TempDir()
			enableGateForTest(t, home)
			release, ok, err := lock.TryExclusive(filepath.Join(home, ".amq", "gate-decisions.jsonl.lock"))
			if err != nil || !ok {
				t.Fatalf("fixture lock: ok=%v err=%v", ok, err)
			}
			type outcome struct {
				code   int
				output string
			}
			done := make(chan outcome, 1)
			go func() {
				var output bytes.Buffer
				code := RunGateHook(home, strings.NewReader(gatePayload(cwd, test.command)), &output)
				done <- outcome{code: code, output: output.String()}
			}()
			var got outcome
			select {
			case got = <-done:
				release()
			case <-time.After(3 * time.Second):
				release()
				t.Fatal("hook stayed blocked behind the held log lock")
			}
			if got.code != 0 {
				t.Fatalf("exit = %d, output = %q", got.code, got.output)
			}
			if test.decision == "allow" {
				if got.output != "" {
					t.Fatalf("ordinary allow output = %q", got.output)
				}
			} else if _, decision, _ := gateResponse(t, got.output); decision != test.decision {
				t.Fatalf("decision = %q, want %q", decision, test.decision)
			}
			if _, err := os.Stat(filepath.Join(home, ".amq", "gate-decisions.jsonl")); !os.IsNotExist(err) {
				t.Fatalf("timed-out log attempt added a record: %v", err)
			}
		})
	}
}

func TestGateHookConcurrentAppendsStayWhole(t *testing.T) {
	home, cwd := t.TempDir(), t.TempDir()
	enableGateForTest(t, home)
	const calls = 16
	var wg sync.WaitGroup
	errs := make(chan error, calls)
	outputs := make(chan string, calls)
	for i := 0; i < calls; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var output bytes.Buffer
			if code := RunGateHook(home, strings.NewReader(gatePayload(cwd, "gh pr merge 42")), &output); code != 0 {
				errs <- fmt.Errorf("exit = %d", code)
				return
			}
			outputs <- output.String()
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	close(outputs)
	for output := range outputs {
		_, decision, _ := gateResponse(t, output)
		if decision != "ask" {
			t.Fatalf("decision = %q", decision)
		}
	}
	if records := gateDecisionsForTest(t, home); len(records) != calls {
		t.Fatalf("concurrent log records = %d, want %d", len(records), calls)
	}
}
