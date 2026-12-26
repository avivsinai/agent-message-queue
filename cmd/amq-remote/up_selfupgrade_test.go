package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"slices"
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
		{name: "armedReturnDoesNotSpendBudget", armed: true, procs: []fakeProc{{code: upRefreshExitCode}, {code: 1}, {code: 1}, {code: 1}}, maxRestarts: 2, wantExits: 4, wantCode: 1, wantError: true},
		{name: "unreadableHandoffConsumesOneBudget", record: "not JSON", maxRestarts: 1, wantExits: 2, wantCode: 1, wantError: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			stateDir, locator := t.TempDir(), ""
			if tc.record != "" {
				if err := os.WriteFile(filepath.Join(stateDir, ".selfupgrade.remote.json"), []byte(tc.record), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if tc.armed {
				// Real Controller, portable supervisor fixture: this locator differs
				// from the fresh armed record, so replacement returns without applying.
				locator = filepath.Join(stateDir, "amq-remote")
				if err := os.WriteFile(locator, []byte("the locator no longer holds the armed release"), 0o700); err != nil {
					t.Fatal(err)
				}
				candidate, err := selfupgrade.CaptureImageEvidence(locator, "99.0.0")
				if err != nil {
					t.Fatal(err)
				}
				armed := selfupgrade.RefusedCandidateFromEvidence(candidate)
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
				if err := os.WriteFile(locator, []byte("a different locator content now"), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			t.Setenv("HOME", t.TempDir())
			controller := selfupgrade.NewController(selfupgrade.Config{ProcessKey: "remote", RunningVersion: "1.0.0", Locator: locator, StateDir: stateDir})
			refresh := newRemoteRefresh(controller, nil)
			refresh.argv = os.Args
			refresh.now = func() time.Time { return time.Unix(1_700_000_001, 0) }
			cfg := upConfig{maxRestarts: tc.maxRestarts, backoffBase: time.Nanosecond, backoffMax: time.Nanosecond, serveArgs: []string{"serve"}, refresh: refresh}
			sp := &fakeSpawner{procs: []fakeProc{{code: upRefreshExitCode}, {code: upRefreshExitCode}}}
			if tc.procs != nil {
				sp.procs = append(sp.procs[:0:0], tc.procs...)
			}
			var stderr bytes.Buffer
			code, err := runUpLoop(context.Background(), cfg, sp, &stderr)
			if (tc.wantError && err == nil) || (!tc.wantError && err != nil) || code != tc.wantCode || sp.spawns != tc.wantExits {
				t.Fatalf("code=%d err=%v spawns=%d diagnostics=%q; want code=%d exits=%d error=%v", code, err, sp.spawns, stderr.String(), tc.wantCode, tc.wantExits, tc.wantError)
			}
			wantOrdinaryHandoffs := 2
			wantNoBudget := 0
			if tc.armed {
				// This replacement did not apply and is free; with max-restarts=2,
				// three ordinary failures demonstrate exactly two units were spent.
				// Charging the armed exit would stop one spawn earlier.
				wantOrdinaryHandoffs, wantNoBudget = 0, 1
				raw, err := os.ReadFile(filepath.Join(stateDir, ".selfupgrade.remote.json"))
				if err != nil {
					t.Fatal(err)
				}
				var ledger struct {
					Attempts []selfupgrade.Attempt         `json:"attempts"`
					Armed    *selfupgrade.RefusedCandidate `json:"armed"`
				}
				if err := json.Unmarshal(raw, &ledger); err != nil {
					t.Fatal(err)
				}
				if ledger.Armed != nil || len(ledger.Attempts) != 1 || ledger.Attempts[0].Status != selfupgrade.AttemptStatusAttempt {
					t.Fatalf("ledger = %s; want no armed state and the retained attempt record", raw)
				}
			}
			if strings.Count(stderr.String(), "no usable armed handoff") != wantOrdinaryHandoffs || strings.Count(stderr.String(), "without consuming its crash budget") != wantNoBudget {
				t.Fatalf("diagnostics = %q; want ordinary handoffs=%d no-budget=%d", stderr.String(), wantOrdinaryHandoffs, wantNoBudget)
			}
		})
	}
}

// The project folder can get another name while up runs, so the release that
// replaces up must not resolve a typed relative root again.
func TestReplacementGetsTheAbsoluteRoot(t *testing.T) {
	t.Chdir(t.TempDir())
	fs := flag.NewFlagSet("up", flag.ContinueOnError)
	c := addCommon(fs)
	defineServeFlags(fs, "remote")
	if err := fs.Parse([]string{"--root", "q/s1", "--me", "bot", "--fake=false"}); err != nil {
		t.Fatal(err)
	}
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	want := []string{os.Args[0], "up", "--fake=false", "--me=bot", "--root", filepath.Join(dir, "q", "s1")}
	if got := replacementArgs(fs, c.root); !slices.Equal(got, want) {
		t.Fatalf("replacement args = %q, want %q", got, want)
	}
}
