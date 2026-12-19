//go:build unix

package launch

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Prepare and Apply pin the admitted hook template. A hook-path failure
// does not block the launch.
func TestPrepareApplyRealClaudeAdapterKeepsHookPlanStable(t *testing.T) {
	for _, test := range []struct {
		name               string
		amq                func(*testing.T) string
		liveVersion        string
		wantHooks          bool
		wantVersionWarning bool
	}{
		{name: "admitted template", wantHooks: true, amq: fakeHomebrewAMQ},
		{name: "older live Claude warns", liveVersion: "2.1.50 (Claude Code)", wantHooks: true, wantVersionWarning: true, amq: fakeHomebrewAMQ},
		{name: "hook path failure still applies", amq: func(t *testing.T) string {
			dir, err := os.MkdirTemp(os.TempDir(), "amq-seat-status-")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.RemoveAll(dir) })
			path := filepath.Join(dir, "amq")
			writeExec(t, path, "#!/bin/sh\nexit 0\n")
			return path
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			request, dependencies, _, _ := committedRunnableApplyFixture(t)
			executable := request.Prepare.Participants[0].Executable
			adapter := NewClaudeAdapter(executable)
			liveVersion := test.liveVersion
			if liveVersion == "" {
				liveVersion = "2.1.78 (Claude Code)"
			}
			adapter.probe = fakeCommandProbe{path: executable, outputs: map[string]string{
				"--version": liveVersion,
				"--help":    "--session-id <uuid> --resume [value]",
			}}
			dependencies.AdapterFor = func(string, string) HarnessAdapter { return adapter }
			request.Prepare.AMQExecutable = test.amq(t)
			request.Prepare.SeatStatusWarning = true
			request.Prepare.Participants[0].EnvOverlay = map[string]string{"AMQ_SEAT_STATUS": "1"}
			dependencies.AMQPath = request.Prepare.AMQExecutable
			prepared, err := Prepare(context.Background(), request.Prepare, dependencies.PrepareDependencies)
			if err != nil {
				t.Fatal(err)
			}
			if test.wantHooks {
				argv := strings.Join(prepared.Participants[0].Command.Argv, "\n")
				if !strings.Contains(argv, "UserPromptSubmit") || !strings.Contains(argv, "Notification") || !strings.Contains(argv, "StopFailure") {
					t.Fatalf("Prepare omitted admitted hook events: %q", argv)
				}
			}
			request.SubjectDigest = prepared.SubjectDigest
			request.Decisions = nil
			for _, action := range prepared.RequiredActions {
				request.Decisions = append(request.Decisions, ApplyDecision{ActionID: action.ActionID, Choice: "trust_exact_subject"})
			}
			children := attachApplyChildAcknowledgement(t, dependencies.Backends["test"].(*reconcileBackend), true)
			result, err := Apply(context.Background(), request, dependencies)
			children.Wait()
			if err != nil {
				t.Fatal(err)
			}
			if result.Outcome != ApplyOutcomeApplied {
				t.Fatalf("real Claude Prepare/Apply = %#v", result)
			}
			if len(result.Observations) != 1 || strings.Contains(result.Observations[0].Warning, "reports no status") != test.wantVersionWarning {
				t.Fatalf("Apply observations = %#v, want version warning %t", result.Observations, test.wantVersionWarning)
			}
		})
	}
}
