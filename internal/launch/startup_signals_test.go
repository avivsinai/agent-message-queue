package launch

import (
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestRemoveStartupSignalFiles(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	ticket := ExecutionTicket{Handle: "pi", LaunchNonce: testLaunchNonce, Provider: PiProvider,
		DynamicArgv: []DynamicArg{{Kind: DynamicArgPiStartupExtension}}}
	path, err := StartupSignalPath(ticket, DynamicArgPiStartupExtension)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("signal"), 0o600); err != nil {
		t.Fatal(err)
	}
	unrelated := filepath.Join(filepath.Dir(path), "unrelated")
	if err := os.WriteFile(unrelated, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := RemoveStartupSignalFiles(ticket); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("declared signal remains: %v", err)
	}
	if _, err := os.Stat(unrelated); err != nil {
		t.Fatalf("unrelated launch file removed: %v", err)
	}
	if err := RemoveStartupSignalFiles(ticket); err != nil {
		t.Fatalf("idempotent cleanup: %v", err)
	}
}

func startupSignalPlanFixture(t *testing.T, provider string) (AgentPlan, AgentPlan) {
	t.Helper()
	project, executable := testExecutable(t, provider)
	request := planRequest(project, provider)
	request.InitialInput = &InitialInputRequest{Kind: InitialInputArgument, Value: "bootstrap", SHA256: initialInputDigest("bootstrap")}
	var base AgentPlan
	var err error
	if provider == ClaudeProvider {
		base, err = NewClaudeAdapter(executable).PlanFresh(request)
	} else {
		base, err = NewPiAdapter(executable).PlanFresh(request)
	}
	if err != nil {
		t.Fatal(err)
	}
	if provider == PiProvider {
		signaled := base
		base.Argv = slices.Clone(signaled.Argv)
		base.DynamicArgv = nil
		if signaled.InitialInput != nil {
			initial := *signaled.InitialInput
			base.InitialInput = &initial
		}
		signalIndex := -1
		for _, dynamic := range signaled.DynamicArgv {
			if dynamic.Kind == DynamicArgPiStartupExtension {
				signalIndex = dynamic.Index
				break
			}
		}
		if signalIndex < 0 {
			t.Fatal("Pi writer has no startup signal slot")
		}
		base.Argv = append(append([]string(nil), base.Argv[:signalIndex-1]...), base.Argv[signalIndex+1:]...)
		if base.InitialInput != nil && base.InitialInput.ArgvIndex > signalIndex {
			base.InitialInput.ArgvIndex -= 2
		}
		for _, dynamic := range signaled.DynamicArgv {
			if dynamic.Kind == DynamicArgPiStartupExtension {
				continue
			}
			if dynamic.Index > signalIndex {
				dynamic.Index -= 2
			}
			base.DynamicArgv = append(base.DynamicArgv, dynamic)
		}
		return base, signaled
	}
	conversation := -1
	for _, dynamic := range base.DynamicArgv {
		if dynamic.Kind == DynamicArgConversationID {
			conversation = dynamic.Index
		}
	}
	if conversation < 2 {
		t.Fatalf("base %s plan has no conversation selector: %#v", provider, base)
	}
	insert := conversation - 1
	signaled := base
	signaled.Argv = append([]string(nil), base.Argv[:insert]...)
	kind, flag := DynamicArgClaudeStartupSettings, "--settings"
	if provider == PiProvider {
		kind, flag = DynamicArgPiStartupExtension, "--extension"
	}
	signaled.Argv = append(signaled.Argv, flag, StartupSignalPlaceholder)
	signaled.Argv = append(signaled.Argv, base.Argv[insert:]...)
	signaled.DynamicArgv = slices.Clone(base.DynamicArgv)
	for i := range signaled.DynamicArgv {
		if signaled.DynamicArgv[i].Index >= insert {
			signaled.DynamicArgv[i].Index += 2
		}
	}
	signaled.DynamicArgv = append(signaled.DynamicArgv, DynamicArg{Index: insert + 1, Kind: kind})
	if base.InitialInput != nil {
		initial := *base.InitialInput
		initial.ArgvIndex += 2
		signaled.InitialInput = &initial
	}
	return base, signaled
}

// A ticket written by the next release must stay runnable by this release
// after a rollback, including when its optional signal file is absent.
func TestStartupSignalReadersAcceptFutureTickets(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("AppData", t.TempDir())
	for _, provider := range []string{ClaudeProvider, PiProvider} {
		t.Run(provider, func(t *testing.T) {
			_, plan := startupSignalPlanFixture(t, provider)
			if err := (Plan{Version: PlanVersion, Agents: []AgentPlan{plan}}).Validate(); err != nil {
				t.Fatalf("plan/Apply reader: %v", err)
			}
			fixture := newExecutionFixture(t)
			kind, flag := DynamicArgClaudeStartupSettings, "--settings"
			if provider == PiProvider {
				kind, flag = DynamicArgPiStartupExtension, "--extension"
			}
			ticket, err := NewExecutionTicket(ExecutionTicketRequest{
				Handle: provider, LaunchNonce: testLaunchNonce, Mode: AdapterModeMint,
				Provider: provider, ConversationID: testLaunchNonce,
				ProjectRoot: fixture.project, SessionRoot: fixture.session, Cwd: fixture.cwd,
				ProviderExecutable: fixture.provider, AMQExecutable: fixture.amq,
				TargetArgv:  []string{fixture.provider, "--model", "future", flag, StartupSignalPlaceholder, "--session-id", testLaunchNonce},
				DynamicArgv: []DynamicArg{{Index: 4, Kind: kind}, {Index: 6, Kind: DynamicArgConversationID}},
				TargetEnv:   map[string]string{"LANG": "C"},
			})
			if err != nil {
				t.Fatalf("managed-exec reader: %v", err)
			}
			lease, err := AcquireLease(fixture.root, testLaunchNonce)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = lease.Release() }()
			if err := lease.LockHandles(provider); err != nil {
				t.Fatal(err)
			}
			if err := WriteExecutionTicket(fixture.root, lease, ticket); err != nil {
				t.Fatal(err)
			}
			loaded, err := LoadExecutionTicket(fixture.root, provider)
			if err != nil {
				t.Fatalf("recovery/board reader: %v", err)
			}
			path, err := StartupSignalPath(loaded, kind)
			if err != nil {
				t.Fatal(err)
			}
			previousStderr := os.Stderr
			stderrReader, stderrWriter, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			os.Stderr = stderrWriter
			resolved, err := ResolveExecutionArgv(loaded, []string{"LANG=C"})
			os.Stderr = previousStderr
			_ = stderrWriter.Close()
			stderr, readErr := io.ReadAll(stderrReader)
			_ = stderrReader.Close()
			if readErr != nil {
				t.Fatal(readErr)
			}
			wantWithoutSignal := []string{fixture.provider, "--model", "future", "--session-id", testLaunchNonce}
			if err != nil || !reflect.DeepEqual(resolved, wantWithoutSignal) {
				t.Fatalf("missing signal resolved to %v, want %v, err=%v", resolved, wantWithoutSignal, err)
			}
			text := string(stderr)
			if strings.Count(text, "\n") != 1 || !strings.Contains(text, provider) || !strings.Contains(text, string(kind)) || !strings.Contains(text, path) {
				t.Fatalf("missing-file stderr = %q, want handle, kind, and path on one line", text)
			}
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte("launch-local"), 0o600); err != nil {
				t.Fatal(err)
			}
			resolved, err = ResolveExecutionArgv(loaded, []string{"LANG=C"})
			wantWithSignal := []string{fixture.provider, "--model", "future", flag, path, "--session-id", testLaunchNonce}
			if err != nil || !reflect.DeepEqual(resolved, wantWithSignal) {
				t.Fatalf("present signal resolved to %v, want %v, err=%v", resolved, wantWithSignal, err)
			}
			if err := os.Chmod(path, 0o620); err != nil {
				t.Fatal(err)
			}
			if _, err := ResolveExecutionArgv(loaded, []string{"LANG=C"}); err == nil || !strings.Contains(err.Error(), "startup_signal_file_unsafe") {
				t.Fatalf("group-writable signal error = %v, want typed refusal", err)
			}
			if err := os.Chmod(path, 0o600); err != nil {
				t.Fatal(err)
			}
			target := path + ".target"
			if err := os.WriteFile(target, []byte("launch-local"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, path); err != nil {
				t.Fatal(err)
			}
			if _, err := ResolveExecutionArgv(loaded, []string{"LANG=C"}); err == nil || !strings.Contains(err.Error(), "startup_signal_file_unsafe") {
				t.Fatalf("symlink signal error = %v, want typed refusal", err)
			}
			committed, err := committedConversationArgs(loaded)
			if err != nil || !reflect.DeepEqual(committed, []string{"--model", "future"}) {
				t.Fatalf("resume/seat-replace reader = %v, %v", committed, err)
			}
		})
	}
}

// AMQ-generated signal arguments must not invalidate an owner's approval
// of an unchanged provider declaration.
func TestStartupSignalTrustDigestMatchesPreSignalPlan(t *testing.T) {
	fixture := newExecutionFixture(t)
	for _, provider := range []string{ClaudeProvider, PiProvider} {
		t.Run(provider, func(t *testing.T) {
			base, signaled := startupSignalPlanFixture(t, provider)
			basePlan := Plan{Version: PlanVersion, Agents: []AgentPlan{base}}
			signaledPlan := Plan{Version: PlanVersion, Agents: []AgentPlan{signaled}}
			baseDigest, err := basePlan.SemanticDigest()
			if err != nil {
				t.Fatal(err)
			}
			signaledDigest, err := signaledPlan.SemanticDigest()
			if err != nil || signaledDigest != baseDigest {
				t.Fatalf("semantic digest = %q, want %q, err=%v", signaledDigest, baseDigest, err)
			}
			baseExact, err := ExecutionTrustDigestWithAuthority(basePlan, "collab", fixture.root, "")
			if err != nil {
				t.Fatal(err)
			}
			signaledExact, err := ExecutionTrustDigestWithAuthority(signaledPlan, "collab", fixture.root, "")
			if err != nil || signaledExact != baseExact {
				t.Fatalf("exact trust digest = %q, want %q, err=%v", signaledExact, baseExact, err)
			}
		})
	}
}
