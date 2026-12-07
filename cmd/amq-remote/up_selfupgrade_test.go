package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/selfupgrade"
)

func TestUpRefreshHandoffBudget(t *testing.T) {
	tests := []struct {
		name        string
		record      string
		armed       bool
		procs       []fakeProc
		maxRestarts int
		wantExits   int
		wantCode    int
		wantError   bool
	}{
		{name: "noArmConsumesOneBudget", maxRestarts: 1, wantExits: 2, wantCode: 1, wantError: true},
		{name: "conclusiveRefusalSkipsBudgetThenRestarts", armed: true, procs: []fakeProc{{code: upRefreshExitCode}, {code: 1}, {code: 1}, {code: 1}}, maxRestarts: 2, wantExits: 4, wantCode: 1, wantError: true},
		{name: "unreadableHandoffConsumesOneBudget", record: "not JSON", maxRestarts: 1, wantExits: 2, wantCode: 1, wantError: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			stateDir, locator := t.TempDir(), ""
			wantRecorded := selfupgrade.RefusedCandidate{}
			if tc.record != "" {
				if err := os.WriteFile(filepath.Join(stateDir, ".selfupgrade.remote.json"), []byte(tc.record), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if tc.armed {
				locator = writeUpSupervisionRefusedImage(t, stateDir)
				candidate, err := selfupgrade.CaptureImageEvidence(locator, "99.0.0")
				if err != nil {
					t.Fatal(err)
				}
				armed := selfupgrade.RefusedCandidateFromEvidence(candidate)
				wantRecorded = armed
				body, err := json.Marshal(struct {
					Schema   int                           `json:"schema"`
					Attempts []selfupgrade.Attempt         `json:"attempts"`
					Armed    *selfupgrade.RefusedCandidate `json:"armed"`
				}{1, []selfupgrade.Attempt{selfupgrade.NewAttempt(candidate, time.Unix(1_700_000_000, 0))}, &armed})
				if err != nil {
					t.Fatal(err)
				}
				if _, err := fsq.WriteStateFile(filepath.Dir(stateDir), filepath.Join(filepath.Base(stateDir), ".selfupgrade.remote.json"), body, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			t.Setenv("HOME", t.TempDir())
			controller := selfupgrade.NewController(selfupgrade.Config{ProcessKey: "remote", RunningVersion: "1.0.0", Locator: locator, StateDir: stateDir})
			refresh := newRemoteRefresh(controller, nil)
			refresh.now = func() time.Time { return time.Unix(1_700_000_001, 0) }
			cfg := upConfig{maxRestarts: tc.maxRestarts, backoffBase: time.Nanosecond, backoffMax: time.Nanosecond, serveArgs: []string{"serve"}, refresh: refresh}
			sp := &fakeSpawner{procs: []fakeProc{{code: upRefreshExitCode}, {code: upRefreshExitCode}}}
			if tc.procs != nil {
				sp.procs = append(sp.procs[:0:0], tc.procs...)
				if runtime.GOOS == "linux" {
					sp.procs[0].onWait = func() { prepareUpVerificationRefusal(t, locator) }
				}
			}
			var stderr bytes.Buffer
			code, err := runUpLoop(context.Background(), cfg, sp, &stderr)
			if (tc.wantError && err == nil) || (!tc.wantError && err != nil) || code != tc.wantCode || sp.spawns != tc.wantExits {
				t.Fatalf("code=%d err=%v spawns=%d diagnostics=%q; want code=%d exits=%d error=%v", code, err, sp.spawns, stderr.String(), tc.wantCode, tc.wantExits, tc.wantError)
			}
			wantOrdinaryHandoffs := 2
			wantNoBudget := 0
			if tc.armed {
				// The refused exit is free; with max-restarts=2, the three later
				// ordinary failures demonstrate exactly two units were spent.
				// Charging the armed exit would stop one spawn earlier.
				wantOrdinaryHandoffs, wantNoBudget = 0, 1
				raw, err := os.ReadFile(filepath.Join(stateDir, ".selfupgrade.remote.json"))
				if err != nil {
					t.Fatal(err)
				}
				var ledger struct {
					Attempts []selfupgrade.Attempt          `json:"attempts"`
					Armed    *selfupgrade.RefusedCandidate  `json:"armed"`
					Refused  []selfupgrade.RefusedCandidate `json:"refused_candidates"`
				}
				if err := json.Unmarshal(raw, &ledger); err != nil {
					t.Fatal(err)
				}
				if ledger.Armed != nil || len(ledger.Attempts) != 1 || len(ledger.Refused) != 1 || ledger.Refused[0] != wantRecorded {
					t.Fatalf("durable refusal ledger = %s; want one attempt, no armed state, and the selected refusal", raw)
				}
			}
			if strings.Count(stderr.String(), "no usable armed handoff") != wantOrdinaryHandoffs || strings.Count(stderr.String(), "without consuming its crash budget") != wantNoBudget {
				t.Fatalf("diagnostics = %q; want ordinary handoffs=%d no-budget=%d", stderr.String(), wantOrdinaryHandoffs, wantNoBudget)
			}
		})
	}
}

func writeUpSupervisionRefusedImage(t *testing.T, dir string) string {
	t.Helper()
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("this verification refusal fixture requires darwin or linux")
	}
	// This boundary needs real build metadata and executable-format
	// verification, not evidence for an invalid image rejected at readCandidate.
	source := filepath.Join(dir, "candidate.go")
	if err := os.WriteFile(source, []byte("package main\nfunc main() {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	candidate := filepath.Join(dir, "amq-remote")
	if testGoCompiler == "" {
		t.Fatal("the verification-boundary fixture requires the compiler that ran this test")
	}
	command := exec.Command(testGoCompiler, "build", "-mod=mod", "-ldflags=-X main.version=99.0.0", "-o", candidate, source)
	command.Dir = dir
	command.Env = append(os.Environ(), "GOWORK=off", "GOTOOLCHAIN=local", "GOMAXPROCS=3")
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("build verification fixture: %v\n%s", err, output)
	}
	if runtime.GOOS == "darwin" {
		prepareUpVerificationRefusal(t, candidate)
	}
	return candidate
}

func prepareUpVerificationRefusal(t *testing.T, candidate string) {
	t.Helper()
	if runtime.GOOS == "linux" {
		// A readable but non-executable ELF reaches syscall.Exec over its open
		// fd, which refuses with EACCES. The fixture is never run as a child.
		if err := os.Chmod(candidate, 0o600); err != nil {
			t.Fatal(err)
		}
		return
	}
	file, err := os.OpenFile(candidate, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = file.Close() }()
	// Change a byte covered by the signature, without changing its length.
	// Darwin verification refuses without executing this fixture.
	info, err := file.Stat()
	if err != nil || info.Size() < 2 {
		t.Fatalf("verification fixture stat: size=%d err=%v", info.Size(), err)
	}
	offset := info.Size() / 2
	var byteAtOffset [1]byte
	if _, err := file.ReadAt(byteAtOffset[:], offset); err != nil {
		t.Fatal(err)
	}
	byteAtOffset[0] ^= 0xff
	if _, err := file.WriteAt(byteAtOffset[:], offset); err != nil {
		t.Fatal(err)
	}
	if err := file.Sync(); err != nil {
		t.Fatal(err)
	}
}
