package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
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
		maxRestarts int
		wantExits   int
		wantCode    int
		wantError   bool
	}{
		{name: "noArmConsumesOneBudget", maxRestarts: 1, wantExits: 2, wantCode: 1, wantError: true},
		{name: "conclusiveRefusalSkipsBudgetThenRestarts", armed: true, maxRestarts: 1, wantExits: 2, wantCode: 0},
		{name: "unreadableHandoffConsumesOneBudget", record: "not JSON", maxRestarts: 1, wantExits: 2, wantCode: 0},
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
				locator = writeUpSupervisionRefusedImage(t, stateDir)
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
			}
			t.Setenv("HOME", t.TempDir())
			controller := selfupgrade.NewController(selfupgrade.Config{ProcessKey: "remote", RunningVersion: "1.0.0", Locator: locator, StateDir: stateDir})
			refresh := newRemoteRefresh(controller, nil)
			refresh.now = func() time.Time { return time.Unix(1_700_000_001, 0) }
			cfg := upConfig{maxRestarts: tc.maxRestarts, backoffBase: time.Nanosecond, backoffMax: time.Nanosecond, serveArgs: []string{"serve"}, refresh: refresh}
			sp := &fakeSpawner{procs: []fakeProc{{code: upRefreshExitCode}, {code: 0}}}
			if tc.wantError {
				sp.procs = []fakeProc{{code: upRefreshExitCode}, {code: upRefreshExitCode}}
			}
			var stderr bytes.Buffer
			code, err := runUpLoop(context.Background(), cfg, sp, &stderr)
			if tc.wantError {
				if err == nil || code != tc.wantCode || sp.spawns != tc.wantExits || strings.Count(stderr.String(), "no usable armed handoff") != 2 || strings.Contains(stderr.String(), "installed release replacement did not apply") {
					t.Fatalf("code=%d err=%v spawns=%d want ordinary crash budget", code, err, sp.spawns)
				}
				return
			}
			if err != nil || code != tc.wantCode || sp.spawns != tc.wantExits {
				t.Fatalf("code=%d err=%v spawns=%d diagnostics=%q want valid replacement/ordinary exit then clean stop", code, err, sp.spawns, stderr.String())
			}
			if !tc.armed && strings.Count(stderr.String(), "no usable armed handoff") != 1 {
				t.Fatalf("unreadable handoff did not follow ordinary classification: %q", stderr.String())
			}
			if tc.armed && (strings.Count(stderr.String(), "installed release replacement did not apply; restarting the original supervisor without consuming its crash budget") != 1) {
				t.Fatalf("replacement did not take its no-budget restart path: %q", stderr.String())
			}
		})
	}
}

func writeUpSupervisionRefusedImage(t *testing.T, dir string) string {
	t.Helper()
	// A real Controller handoff, but a non-executable candidate: Replace's
	// verification returns without performing an exec or spawning a child.
	candidate := filepath.Join(dir, "amq-remote")
	if err := os.WriteFile(candidate, []byte("unsigned candidate"), 0o700); err != nil {
		t.Fatal(err)
	}
	return candidate
}
