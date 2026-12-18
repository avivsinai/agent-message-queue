//go:build unix

package launch

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
)

// Prepare and Apply share the base hook template. A hook-path failure
// produces a visible warning without blocking the launch.
func TestPrepareApplyRealClaudeAdapterKeepsHookPlanStable(t *testing.T) {
	for _, test := range []struct {
		name        string
		amq         func(*testing.T) string
		wantWarning bool
	}{
		{name: "base template", amq: func(*testing.T) string { return "/usr/bin/true" }},
		{name: "hook path failure warns and applies", wantWarning: true, amq: func(t *testing.T) string {
			path := filepath.Join(t.TempDir(), "amq")
			writeExec(t, path, "#!/bin/sh\nexit 0\n")
			return path
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			request, dependencies, _ := committedRunnableApplyFixture(t)
			executable := request.Prepare.Participants[0].Executable
			adapter := NewClaudeAdapter(executable)
			adapter.probe = fakeCommandProbe{path: executable, outputs: map[string]string{
				"--version": "2.1.78 (Claude Code)",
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
			if len(prepared.Observations) != 1 || (prepared.Observations[0].Warning != "") != test.wantWarning {
				t.Fatalf("prepared observations = %#v, want warning %t", prepared.Observations, test.wantWarning)
			}
			if !test.wantWarning {
				argv := strings.Join(prepared.Participants[0].Command.Argv, "\n")
				if !strings.Contains(argv, "UserPromptSubmit") || strings.Contains(argv, "Notification") {
					t.Fatalf("Prepare did not use the base hook template: %q", argv)
				}
			}
			request.SubjectDigest = prepared.SubjectDigest
			request.Decisions = nil
			for _, action := range prepared.RequiredActions {
				request.Decisions = append(request.Decisions, ApplyDecision{ActionID: action.ActionID, Choice: "trust_exact_subject"})
			}
			result, err := Apply(context.Background(), request, dependencies)
			if err != nil {
				t.Fatal(err)
			}
			if result.Outcome != ApplyOutcomeApplied {
				t.Fatalf("real Claude Prepare/Apply = %#v", result)
			}
			if len(result.Observations) != 1 || (result.Observations[0].Warning != "") != test.wantWarning {
				t.Fatalf("applied observations = %#v, want warning %t", result.Observations, test.wantWarning)
			}
		})
	}
}

func TestReconcileReportsSeatStatusWarningPerSeat(t *testing.T) {
	request := twoClaudeSeats(t)
	request.AMQPath = filepath.Join(t.TempDir(), "amq")
	writeExec(t, request.AMQPath, "#!/bin/sh\nexit 0\n")
	result, err := Reconcile(request)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Agents) != 2 {
		t.Fatalf("agents = %#v", result.Agents)
	}
	for _, agent := range result.Agents {
		if !strings.Contains(agent.Warning, "seat status disabled") {
			t.Fatalf("seat %s warning = %q", agent.Handle, agent.Warning)
		}
	}
}
