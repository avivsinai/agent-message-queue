package launch

import (
	"context"
	"errors"
	"strings"
	"testing"
)

const missingTmuxTestBinary = "amq-test-missing-tmux-binary"

func unavailableTmuxRequest(t *testing.T) ReconcileRequest {
	t.Helper()
	req := reconcileFixture(t, &reconcileBackend{name: LauncherTMux, inspect: InspectAbsent})
	req.Session = "demo"
	req.Launcher = LauncherTMux
	req.Preferences = []string{LauncherTMux, LauncherCommands}
	req.Backends = map[string]Backend{
		LauncherTMux:     NewTmuxBackend(missingTmuxTestBinary),
		LauncherCommands: Commands{},
	}
	return req
}

func saveUnavailableLauncherBinding(t *testing.T, req ReconcileRequest, launcher string) {
	t.Helper()
	lease, err := AcquireLease(req.Root, testLaunchNonce)
	if err != nil {
		t.Fatal(err)
	}
	binding := BindingRecord{
		Version: BindingVersion, Backend: launcher, HostIdentity: "host:test", InstanceIdentity: "instance:test",
		Profile: launcher + "/test/v1", LaunchNonce: testLaunchNonce,
		Resources: ResourceIdentitySet{Version: ResourceSetVersion, Resources: []ResourceIdentity{{Agent: "claude", OpaqueID: "resource:test"}}},
	}
	if err := WriteBinding(req.Root, lease, binding); err != nil {
		t.Fatal(err)
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
}

func reconcileUnavailableTmux(t *testing.T, req ReconcileRequest, dryRun bool) ReconcileResult {
	t.Helper()
	if dryRun {
		result := ReconcileResult{}
		if err := reconcileDryRunAdmission(req, LaunchJournal{}, false, testLaunchNonce, nil, &result); err != nil {
			t.Fatal(err)
		}
		return result
	}
	result, err := Reconcile(req)
	if err != nil {
		t.Fatal(err)
	}
	return result
}

// Regression: launcher_not_available hid the real Detect failure, repeated its
// reason in Detail, and offered commands even when the placement refused it.
func TestLauncherNotAvailableReportsOneRealRefusal(t *testing.T) {
	tests := []struct {
		name          string
		savedLauncher string
		mainPlacement bool
		wantRemedy    string
	}{
		{
			name:       "no saved layout",
			wantRemedy: "Correct the reason shown for tmux and run the command again, or run amq launch --session demo --launcher commands to print the commands that start the team.",
		},
		{
			name: "commands cannot print main placement", mainPlacement: true,
			wantRemedy: "Correct the reason shown for tmux and run the command again.",
		},
		{
			name: "saved launcher is the refused launcher", savedLauncher: LauncherTMux,
			wantRemedy: "Correct the reason shown for tmux and run the command again.",
		},
		{
			name: "explicit refusal differs from saved launcher", savedLauncher: LauncherGhostty,
			wantRemedy: "Correct the reason shown for tmux and run the command again, or run amq launch --session demo without --launcher to use the saved launcher ghostty.",
		},
	}
	for _, dryRun := range []bool{false, true} {
		runName := "real run"
		if dryRun {
			runName = "dry run"
		}
		t.Run(runName, func(t *testing.T) {
			for _, test := range tests {
				t.Run(test.name, func(t *testing.T) {
					req := unavailableTmuxRequest(t)
					if test.mainPlacement {
						req.Placement = &Placement{Layout: PlacementLayoutMain}
					}
					if test.savedLauncher != "" {
						saveUnavailableLauncherBinding(t, req, test.savedLauncher)
					}
					result := reconcileUnavailableTmux(t, req, dryRun)
					if result.Outcome != OutcomeActionRequired || result.Reason != "launcher_not_available" || result.AggregateCode != 6 {
						t.Fatalf("result = %#v", result)
					}
					wantEvidence := "tmux: tmux binary \"" + missingTmuxTestBinary + "\" is not on PATH:"
					if !strings.HasPrefix(result.Evidence, wantEvidence) || result.Detail != "" {
						t.Errorf("evidence = %q, detail = %q; want prefix %q and empty detail", result.Evidence, result.Detail, wantEvidence)
					}
					if result.Remedy != test.wantRemedy {
						t.Fatalf("remedy = %q, want %q", result.Remedy, test.wantRemedy)
					}
				})
			}
		})
	}
}

// Regression: early launcher probes returned Available=false without saying
// which executable, version, host identity, or IPC probe refused.
func TestLauncherDetectionExplainsEarlyRefusals(t *testing.T) {
	tests := []struct {
		name    string
		backend Backend
		want    string
	}{
		{
			name: "tmux version and range",
			backend: func() Backend {
				b := NewTmuxBackend("sh")
				b.run = func(context.Context, ...string) (string, error) { return "tmux 3.1", nil }
				return b
			}(),
			want: "tmux version \"tmux 3.1\" is outside >=3.2 <4.0",
		},
		{
			name: "tmux host identity",
			backend: func() Backend {
				b := NewTmuxBackend("sh")
				b.run = func(context.Context, ...string) (string, error) { return "tmux 3.5", nil }
				b.hostname = func() (string, error) { return "", nil }
				return b
			}(),
			want: "tmux host identity is unavailable",
		},
		{
			name: "ghostty app version",
			backend: func() Backend {
				b := NewGhosttyBackend()
				b.run = func(context.Context, ...string) (string, error) {
					return "", errors.New("osascript app-version: exit status 1: AppleScript refused")
				}
				return b
			}(),
			want: "osascript app-version: exit status 1: AppleScript refused",
		},
		{
			name: "ghostty host identity",
			backend: func() Backend {
				b := NewGhosttyBackend()
				b.run = func(context.Context, ...string) (string, error) { return "true 1.3.0", nil }
				b.hostname = func() (string, error) { return "", nil }
				return b
			}(),
			want: "ghostty host identity is unavailable",
		},
		{
			name: "cmux ping",
			backend: func() Backend {
				b := NewCmuxBackend("cmux")
				b.run = func(context.Context, ...string) (string, error) {
					return "", errors.New("cmux ping: exit status 1: socket refused")
				}
				return b
			}(),
			want: "cmux ping: exit status 1: socket refused",
		},
		{
			name: "cmux capabilities",
			backend: func() Backend {
				b := NewCmuxBackend("cmux")
				b.run = func(_ context.Context, args ...string) (string, error) {
					if len(args) == 2 && args[0] == "--json" && args[1] == "capabilities" {
						return "", errors.New("cmux --json capabilities: exit status 1: socket refused")
					}
					return `{"pong":true}`, nil
				}
				return b
			}(),
			want: "cmux --json capabilities: exit status 1: socket refused",
		},
		{
			name: "cmux version",
			backend: func() Backend {
				b := NewCmuxBackend("cmux")
				b.hostname = func() (string, error) { return "host:test", nil }
				b.run = func(_ context.Context, args ...string) (string, error) {
					switch args[0] {
					case "ping":
						return `{"pong":true}`, nil
					case "--json":
						return `{"socket_path":"/tmp/cmux-test.sock","version":2}`, nil
					default:
						return "", errors.New("cmux version: exit status 1: socket refused")
					}
				}
				return b
			}(),
			want: "cmux version: exit status 1: socket refused",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			detect := test.backend.Detect()
			if detect.Available || len(detect.Degradations) == 0 {
				t.Fatalf("Detect = %#v, want an explained refusal", detect)
			}
			for _, degradation := range detect.Degradations {
				if degradation.Reason != test.want {
					t.Fatalf("degradation = %#v, want reason %q", degradation, test.want)
				}
			}
		})
	}
}

// Apply has one failure string; it must retain the launcher reason now that
// launcher_not_available carries that fact only in Evidence.
func TestApplyLauncherFailureFallsBackToEvidence(t *testing.T) {
	_, root := harnessRoot(t)
	reconciled := ReconcileResult{
		AggregateCode: 6, Reason: "launcher_not_available",
		Evidence: "tmux: tmux binary is not on PATH",
	}
	result := ApplyResult{}
	var returnErr error
	reportExecutionOutcomes(context.Background(), &executionOutcomeReport{root: root, result: &reconciled}, &result, &returnErr)
	if returnErr != nil {
		t.Fatal(returnErr)
	}
	want := "launcher_not_available: tmux: tmux binary is not on PATH"
	if result.FailureDetail != want {
		t.Fatalf("failure detail = %q, want %q", result.FailureDetail, want)
	}
}
