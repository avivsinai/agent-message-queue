package claude

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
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
