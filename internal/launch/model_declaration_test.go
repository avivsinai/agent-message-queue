//go:build darwin || linux

package launch

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

func TestModelDeclarationSwapPreservesUnrelatedBytesAndMode(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "launch.json")
	data := []byte(`{

  "schema": 1,
  "agents": [
    { "handle": "claude", "command": ["claude", "--model", "old"] },
    { "handle": "codex", "command": ["codex", "--model", "unchanged"] }
  ]
}`)
	if err := os.WriteFile(path, data, 0o640); err != nil {
		t.Fatal(err)
	}
	cfg, err := ParseProjectConfig(path, []byte(`{"schema":1,"agents":[{"handle":"claude","command":["claude","--model","old"]},{"handle":"codex","command":["codex","--model","unchanged"]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	edit, updated, err := PlanModelDeclaration(path, "claude", "new", cfg, false)
	if err != nil {
		t.Fatal(err)
	}
	if !edit.Written || edit.Path != path {
		t.Fatalf("edit = %+v, want one edit at declaration path", edit)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	want := bytes.Replace(data, []byte(`["claude", "--model", "old"]`), []byte(`["claude","--model","new"]`), 1)
	if !bytes.Equal(got, want) {
		t.Fatalf("declaration changed outside command\ngot:  %s\nwant: %s", got, want)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o640 {
		t.Fatalf("mode = %o, want 640", info.Mode().Perm())
	}
	agent, _ := findDeclaredAgent(updated, "claude")
	if got := declaredModelValue(agent.Command); got != "new" {
		t.Fatalf("updated model = %q, want new", got)
	}
	if err := RollbackModelDeclaration(edit, nil); err != nil {
		t.Fatal(err)
	}
	rolledBack, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(rolledBack, data) {
		t.Fatalf("rollback lost configuration bytes: %s", rolledBack)
	}
}

func TestModelDeclarationSwapDryRunAndUnsupportedProvider(t *testing.T) {
	path := filepath.Join(t.TempDir(), "launch.json")
	data := []byte(`{"schema":1,"agents":[{"handle":"claude","command":["claude","--model","old"]}]}`)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := ParseProjectConfig(path, data)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := PlanModelDeclaration(path, "claude", "new", cfg, true); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(path); !bytes.Equal(got, data) {
		t.Fatal("dry run modified declaration")
	}
	cfg.Agents[0].Command[0] = "unknown-provider"
	if _, _, err := PlanModelDeclaration(path, "claude", "new", cfg, false); err == nil {
		t.Fatal("unmanaged provider swap succeeded")
	}
	if got, _ := os.ReadFile(path); !bytes.Equal(got, data) {
		t.Fatal("unsupported provider modified declaration")
	}
}

func TestModelDeclarationRollbackPreservesConcurrentWriter(t *testing.T) {
	path := filepath.Join(t.TempDir(), "launch.json")
	data := []byte(`{"schema":1,"agents":[{"handle":"claude","command":["claude","--model","old"]}]}`)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := ParseProjectConfig(path, data)
	if err != nil {
		t.Fatal(err)
	}
	edit, _, err := PlanModelDeclaration(path, "claude", "new", cfg, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := RollbackModelDeclaration(edit, nil); err == nil {
		t.Fatal("rollback overwrote a concurrent writer")
	}
}

func TestReplaceSeatModelSwapWritesDeclarationAndRetainsAcknowledgedEdit(t *testing.T) {
	f := newSeatReplaceFixture(t, []string{"lead", "coder"}, "coder")
	path := filepath.Join(t.TempDir(), "launch.json")
	data := []byte(`{"schema":1,"agents":[
		{"handle":"lead","command":["claude","--model","old"]},
		{"handle":"coder","command":["claude","--model","old"]}
	]}`)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := ParseProjectConfig(path, data)
	if err != nil {
		t.Fatal(err)
	}
	edit, updated, err := PlanModelDeclaration(path, "coder", "new-model", cfg, true)
	if err != nil {
		t.Fatal(err)
	}
	f.req.Config = updated
	f.req.DeclarationPath, f.req.Model, f.req.ModelEdit = path, "new-model", &edit
	var original ProjectConfig
	if err := json.Unmarshal(data, &original); err != nil {
		t.Fatal(err)
	}
	f.req.ReloadConfig = func() (ProjectConfig, error) { return ParseProjectConfig(path, data) }
	f.onRespawn = func(pane, nonce string) string {
		ticket, err := LoadExecutionTicket(f.req.Root, f.req.Handle)
		if err != nil {
			t.Error(err)
			return "refused"
		}
		if !slices.Contains(ticket.TargetArgv, "new-model") {
			t.Errorf("dispatched argv lacks new model: %q", ticket.TargetArgv)
			return "refused"
		}
		v := f.panes[pane]
		v.generation, v.dead, v.deadTime, v.panePID = nonce, false, "", 2147483645
		f.startAcknowledgement(v.handle, pane, nonce, 2147483645)
		return "dispatched"
	}
	result := ReplaceSeat(f.req)
	if result.ExitCode != 0 || result.Outcome != "replaced" || !result.DeclarationReplaced || result.DeclarationPath != path {
		t.Fatalf("model replacement = %+v remedy=%s", result, seatRemedy(result))
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Count(got, []byte(`"new-model"`)) != 1 || !bytes.Contains(got, []byte("\"handle\":\"lead\",\"command\":[\"claude\",\"--model\",\"old\"]")) {
		t.Fatalf("declaration changed outside target command: %s", got)
	}
}

func TestReplaceSeatModelSwapDryRun(t *testing.T) {
	f := newSeatReplaceFixture(t, []string{"lead", "coder"}, "coder")
	path := filepath.Join(t.TempDir(), "launch.json")
	data := []byte(`{"schema":1,"agents":[{"handle":"lead","command":["claude"]},{"handle":"coder","command":["claude","--model","old"]}]}`)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	f.req.DeclarationPath, f.req.Model = path, "new-model"
	f.req.Config.Agents[1].Command = []string{ClaudeProvider, "--model", "old"}
	f.req.ReloadConfig = func() (ProjectConfig, error) { return ParseProjectConfig(path, data) }
	f.req.DryRun = true
	if got := ReplaceSeat(f.req); got.Reason != "untrusted_config_digest" || got.DeclarationReplaced {
		t.Fatalf("untrusted dry-run result = %+v", got)
	}
	if got, _ := os.ReadFile(path); !bytes.Equal(got, data) {
		t.Fatalf("dry-run wrote declaration: %s", got)
	}
}

// PR #2818 review: a trusted declaration must allow a model-only replacement
// without an interactive prompt, and must trust the replacement declaration.
func TestReplaceSeatModelOnlyTrustsCurrentDeclarationWithoutPrompt(t *testing.T) {
	f := newSeatReplaceFixture(t, []string{"lead", "coder"}, "coder")
	path := filepath.Join(t.TempDir(), "launch.json")
	data := []byte(`{"schema":1,"agents":[{"handle":"lead","command":["claude"]},{"handle":"coder","command":["claude","--model","old"],"resume_policy":"resume"}]}`)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	f.req.Config = mustParseProjectConfig(t, path)
	f.req.DeclarationPath, f.req.Model = path, "new-model"
	f.req.ReloadConfig = func() (ProjectConfig, error) { return ParseProjectConfig(path, data) }
	_, _, currentDigest, _, _, err := buildSeatReplaceFreshPlan(f.req, f.req.Config, f.req.AMQPath, testConversationID)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.req.TrustStore.Replace(TrustRecord{SemanticDigest: currentDigest}); err != nil {
		t.Fatal(err)
	}
	f.req.ConfirmTrust = nil
	f.req.KeepConversation, f.req.Stop = true, true
	f.req.PlanStopSeats = func(request StopSeatsRequest) (StopSeatPlan, string, string, error) {
		request.Targets[0].StopState = "already_exited"
		return removeStopSeatPlan{apply: func([]LayoutCloseTarget, func() error) (string, string, error) { return "", "", nil }}, "", "", nil
	}
	result := ReplaceSeat(f.req)
	if result.ExitCode != 0 || result.Outcome != "replaced" || !result.DeclarationReplaced {
		t.Fatalf("trusted model-only replacement = %+v remedy=%s", result, seatRemedy(result))
	}
	if _, trusted, err := f.req.TrustStore.LoadForDigest(result.TrustDigest); err != nil || !trusted {
		t.Fatalf("replacement trust record: trusted=%t err=%v", trusted, err)
	}
}

// PR #2818 review: a change outside --model must keep the trust refusal and
// must run before any stop.
func TestReplaceSeatNonModelChangeKeepsTrustRefusalBeforeStop(t *testing.T) {
	f := newSeatReplaceFixture(t, []string{"lead", "coder"}, "coder")
	path := filepath.Join(t.TempDir(), "launch.json")
	data := []byte(`{"schema":1,"agents":[{"handle":"lead","command":["claude"]},{"handle":"coder","command":["claude","--model","old"]}]}`)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	f.req.Config = mustParseProjectConfig(t, path)
	f.req.DeclarationPath, f.req.Model = path, "new-model"
	_, _, currentDigest, _, _, err := buildSeatReplaceFreshPlan(f.req, f.req.Config, f.req.AMQPath, testConversationID)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.req.TrustStore.Replace(TrustRecord{SemanticDigest: currentDigest}); err != nil {
		t.Fatal(err)
	}
	changedData := bytes.Replace(data, []byte(`["claude","--model","old"]`), []byte(`["claude","--model","old","--verbose"]`), 1)
	if err := os.WriteFile(path, changedData, 0o600); err != nil {
		t.Fatal(err)
	}
	f.req.Config = mustParseProjectConfig(t, path)
	f.req.ReloadConfig = func() (ProjectConfig, error) { return ParseProjectConfig(path, changedData) }
	f.req.ConfirmTrust = nil
	f.req.Stop = true
	stopPlanned := false
	f.req.PlanStopSeats = func(StopSeatsRequest) (StopSeatPlan, string, string, error) {
		stopPlanned = true
		return nil, "", "", errors.New("untrusted replacement must not plan a stop")
	}
	result := ReplaceSeat(f.req)
	if result.ExitCode != 6 || result.Reason != "untrusted_config_digest" || stopPlanned || len(f.respawned) != 0 {
		t.Fatalf("non-model trust refusal = %+v stopPlanned=%t respawned=%v", result, stopPlanned, f.respawned)
	}
	if got, _ := os.ReadFile(path); !bytes.Equal(got, changedData) {
		t.Fatalf("trust refusal changed declaration: %s", got)
	}
}

// A refusal after trust approval must preserve both the current declaration
// and its trust record, whether approval was inherited or confirmed.
func TestReplaceSeatRefusalAfterTrustApprovalKeepsCurrentTrust(t *testing.T) {
	for _, tc := range []struct {
		name      string
		confirmed bool
	}{
		{name: "model-only inheritance"},
		{name: "terminal confirmation", confirmed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newSeatReplaceFixture(t, []string{"lead", "coder"}, "coder")
			path := filepath.Join(t.TempDir(), "launch.json")
			data := []byte(`{"schema":1,"agents":[{"handle":"lead","command":["claude"]},{"handle":"coder","command":["claude","--model","old"],"resume_policy":"resume"}]}`)
			if err := os.WriteFile(path, data, 0o600); err != nil {
				t.Fatal(err)
			}
			f.req.Config = mustParseProjectConfig(t, path)
			f.req.DeclarationPath, f.req.Model = path, "new-model"
			f.req.ReloadConfig = func() (ProjectConfig, error) { return ParseProjectConfig(path, data) }
			_, _, currentDigest, _, _, err := buildSeatReplaceFreshPlan(f.req, f.req.Config, f.req.AMQPath, testConversationID)
			if err != nil {
				t.Fatal(err)
			}
			trustedDigest := currentDigest
			if tc.confirmed {
				trustedDigest = testDigest('a')
			}
			if err := f.req.TrustStore.Replace(TrustRecord{SemanticDigest: trustedDigest}); err != nil {
				t.Fatal(err)
			}
			before, err := os.ReadFile(f.req.TrustStore.Path())
			if err != nil {
				t.Fatal(err)
			}
			confirmations := 0
			f.req.ConfirmTrust = nil
			if tc.confirmed {
				f.req.ConfirmTrust = func(Plan, string) (bool, error) {
					confirmations++
					return true, nil
				}
			}
			f.req.CheckSeatRuntime = func(ExecutionTicket, SeatRuntimeState) (string, error) {
				return "wake_active_or_unverified", errors.New("seat wake is active")
			}
			result := ReplaceSeat(f.req)
			if result.ExitCode != 6 || result.Reason != "wake_active_or_unverified" || len(f.respawned) != 0 {
				t.Fatalf("post-approval refusal = %+v respawned=%v", result, f.respawned)
			}
			if tc.confirmed && confirmations != 1 {
				t.Fatalf("trust confirmations = %d, want 1", confirmations)
			}
			if _, trusted, err := f.req.TrustStore.LoadForDigest(trustedDigest); err != nil || !trusted {
				t.Fatalf("current trust after refusal: trusted=%t err=%v", trusted, err)
			}
			after, err := os.ReadFile(f.req.TrustStore.Path())
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(after, before) {
				t.Fatalf("trust record changed after refusal\nbefore: %s\nafter:  %s", before, after)
			}
			if got, _ := os.ReadFile(path); !bytes.Equal(got, data) {
				t.Fatalf("refusal changed declaration: %s", got)
			}
		})
	}
}

// Regression (review of the board trust confirmation): a board team declares
// resume_policy "fresh", so its model change stopped at
// keep_conversation_identity_unverified and never asked for trust. The fixture
// has the fields of a declaration that the board writes, except the coder's
// worktree, which needs a Git repository.
func TestReplaceSeatConfirmedTrustDigestReplaces(t *testing.T) {
	f := newSeatReplaceFixture(t, []string{"lead", "coder"}, "coder")
	path := filepath.Join(t.TempDir(), "launch.json")
	data := []byte(`{
  "recover_exited_seats": true,
  "schema": 1,
  "default_session": "collab",
  "named": true,
  "agents": [
    {"handle": "lead", "command": ["claude", "--model", "old"], "named": true, "resume_policy": "fresh"},
    {"handle": "coder", "command": ["claude", "--model", "old"], "named": true, "resume_policy": "fresh"}
  ],
  "layout": {"type": "main"}
}`)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	f.req.Config = mustParseProjectConfig(t, path)
	f.req.DeclarationPath, f.req.Model = path, "new-model"
	f.req.ReloadConfig = func() (ProjectConfig, error) { return ParseProjectConfig(path, data) }
	f.req.KeepConversation, f.req.Stop = true, true
	f.req.PlanStopSeats = func(request StopSeatsRequest) (StopSeatPlan, string, string, error) {
		request.Targets[0].StopState = "already_exited"
		return removeStopSeatPlan{apply: func([]LayoutCloseTarget, func() error) (string, string, error) { return "", "", nil }}, "", "", nil
	}
	f.req.ConfirmTrust = nil
	refused := ReplaceSeat(f.req)
	if refused.Reason != "untrusted_config_digest" || refused.TrustPlan == "" || len(f.respawned) != 0 {
		t.Fatalf("refusal = %+v remedy=%s respawned=%v", refused, seatRemedy(refused), f.respawned)
	}
	for _, want := range []string{"  schema: 1\n", `default_session: "collab"`, "  named: true\n", `lead: resume_policy "fresh", named true`, `coder: resume_policy "fresh", named true`} {
		if !strings.Contains(refused.TrustPlan, want) {
			t.Fatalf("trust text lacks %q:\n%s", want, refused.TrustPlan)
		}
	}
	if strings.Contains(refused.TrustPlan, `"resume_policy": "resume"`) {
		t.Fatalf("the plan contradicts the declared policy:\n%s", refused.TrustPlan)
	}
	f.req.Config = mustParseProjectConfig(t, path)
	f.req.ConfirmTrust = func(_ Plan, digest string) (bool, error) { return digest == refused.TrustDigest, nil }
	result := ReplaceSeat(f.req)
	if result.ExitCode != 0 || result.Outcome != "replaced" || result.TrustPlan != "" || len(f.respawned) != 1 {
		t.Fatalf("confirmed replacement = %+v remedy=%s", result, seatRemedy(result))
	}
	if result.Target.ConversationDisposition != string(DispositionResumed) {
		t.Fatalf("conversation = %q, want resumed", result.Target.ConversationDisposition)
	}
	// The next normal launch reads an unchanged policy that is already trusted.
	launched := f.req
	launched.Config, launched.KeepConversation = mustParseProjectConfig(t, path), false
	plan, _, digest, _, _, err := buildSeatReplaceFreshPlan(launched, launched.Config, f.req.AMQPath, testConversationID)
	if err != nil || digest != refused.TrustDigest || plan.Agents[1].ResumePolicy != ResumeFresh {
		t.Fatalf("next plan = %+v digest=%s err=%v, want the trusted fresh declaration %s", plan, digest, err, refused.TrustDigest)
	}
}

// PR #2818 review: a declaration match does not prove that the running ticket
// uses the requested model. Replace that seat, then refuse a further stop only
// when its live, acknowledged ticket confirms the requested model.
func TestReplaceSeatModelAlreadyAppliedDoesNotStop(t *testing.T) {
	f := newSeatReplaceFixture(t, []string{"lead", "coder"}, "coder")
	path := filepath.Join(t.TempDir(), "launch.json")
	data := []byte(`{"schema":1,"agents":[{"handle":"lead","command":["claude"]},{"handle":"coder","command":["claude","--model","new-model"],"resume_policy":"resume"}]}`)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	f.req.DeclarationPath, f.req.Model = path, "new-model"
	f.req.Config = mustParseProjectConfig(t, path)
	f.req.ReloadConfig = func() (ProjectConfig, error) { return ParseProjectConfig(path, data) }
	f.req.KeepConversation, f.req.Stop = true, true
	f.req.PlanStopSeats = func(request StopSeatsRequest) (StopSeatPlan, string, string, error) {
		request.Targets[0].StopState = "already_exited"
		return removeStopSeatPlan{apply: func([]LayoutCloseTarget, func() error) (string, string, error) { return "", "", nil }}, "", "", nil
	}
	result := ReplaceSeat(f.req)
	if result.ExitCode != 0 || result.Outcome != "replaced" || len(f.respawned) != 1 {
		t.Fatalf("replacement with an older running ticket = %+v, respawned = %v", result, f.respawned)
	}
	f.req.PlanStopSeats = func(StopSeatsRequest) (StopSeatPlan, string, string, error) {
		return nil, "", "", errors.New("an applied model must not plan a stop")
	}
	result = ReplaceSeat(f.req)
	if result.ExitCode != 6 || result.Reason != "model_already_applied" || result.SeatGeneration == "" || len(f.respawned) != 1 {
		t.Fatalf("confirmed running model = %+v, respawned = %v", result, f.respawned)
	}
}

// PR #2818 review: an unresolved replacement must resume before the requested
// model is compared with the running seat.
func TestReplaceSeatUnconfirmedModelRerunResumes(t *testing.T) {
	f := newSeatReplaceFixture(t, []string{"lead", "coder"}, "coder")
	path := filepath.Join(t.TempDir(), "launch.json")
	data := []byte(`{"schema":1,"agents":[{"handle":"lead","command":["claude"]},{"handle":"coder","command":["claude","--model","old"]}]}`)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	f.req.DeclarationPath, f.req.Model = path, "new-model"
	f.req.Config = mustParseProjectConfig(t, path)
	f.req.ReloadConfig = func() (ProjectConfig, error) { return ParseProjectConfig(path, data) }
	f.backend.healthTimeout, f.backend.healthPoll = 20*time.Millisecond, time.Millisecond
	f.onRespawn = func(pane, nonce string) string {
		v := f.panes[pane]
		v.generation, v.dead, v.deadTime, v.panePID = nonce, false, "", 2147483645
		return "dispatched"
	}
	first := ReplaceSeat(f.req)
	if first.ExitCode != 6 || first.Reason != "seat_replace_unconfirmed" || first.SeatGeneration == "" {
		t.Fatalf("first replacement = %+v", first)
	}
	f.ackReplacement("coder", "%11", first.SeatGeneration, 2147483645)
	f.req.Config = mustParseProjectConfig(t, path)
	f.backend.healthTimeout = time.Second
	second := ReplaceSeat(f.req)
	if second.ExitCode != 0 || second.Outcome != "replaced" || second.SeatGeneration != first.SeatGeneration || len(f.respawned) != 1 {
		t.Fatalf("resumed replacement = %+v remedy=%s respawned=%v", second, seatRemedy(second), f.respawned)
	}
}

func TestReplaceSeatModelSwapRefusalRestoresDeclaration(t *testing.T) {
	f := newSeatReplaceFixture(t, []string{"lead", "coder"}, "coder")
	path := filepath.Join(t.TempDir(), "launch.json")
	data := []byte(`{"schema":1,"agents":[
		{"handle":"lead","command":["claude","--model","old"]},
		{"handle":"coder","command":["claude","--model","old"]}
	]}`)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	f.req.DeclarationPath, f.req.Model = path, "new-model"
	f.req.Config.Agents[1].Command = []string{ClaudeProvider, "--model", "old"}
	f.req.CheckTargetVacant = func(*fsq.DeliveryRoot, string) (string, error) {
		return "seat_live_or_unverified", errors.New("seat is live")
	}
	result := ReplaceSeat(f.req)
	if result.ExitCode != 6 || result.Reason != "seat_live_or_unverified" {
		t.Fatalf("live refusal = %+v, want seat_live_or_unverified", result)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, data) {
		t.Fatalf("refusal left staged model declaration: %s", got)
	}
}

// Transaction regressions (codex-lead review of 869b40ca): do not undo the
// selected declaration once the replacement has already been dispatched.
func TestReplaceSeatModelSwapUsesRoleReloadCandidate(t *testing.T) {
	f := newSeatReplaceFixture(t, []string{"lead", "coder"}, "coder")
	dir := t.TempDir()
	roles := filepath.Join(dir, ".amq", "roles")
	if err := os.MkdirAll(roles, 0o700); err != nil {
		t.Fatal(err)
	}
	role := filepath.Join(roles, "claude.json")
	roleData := []byte(`{"schema":1,"adapter":"claude","command":["claude","--model","old"],"resume_policy":"resume"}`)
	if err := os.WriteFile(role, roleData, 0o600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, ".amq", "launch.json")
	data := []byte(`{"schema":1,"agents":[{"handle":"lead","role":"claude"},{"handle":"coder","role":"claude"}]}`)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	f.req.DeclarationPath, f.req.Model = path, "new-model"
	f.req.Config = mustParseProjectConfig(t, path)
	f.req.ReloadConfig = func() (ProjectConfig, error) {
		data, err := os.ReadFile(path)
		if err != nil {
			return ProjectConfig{}, err
		}
		return ParseProjectConfig(path, data)
	}
	f.onRespawn = func(pane, nonce string) string {
		ticket, err := LoadExecutionTicket(f.req.Root, f.req.Handle)
		if err != nil || !slices.Contains(ticket.TargetArgv, "new-model") {
			t.Errorf("role model launch = %+v, %v", ticket, err)
		}
		v := f.panes[pane]
		v.generation, v.dead, v.deadTime, v.panePID = nonce, false, "", 2147483645
		f.startAcknowledgement(v.handle, pane, nonce, 2147483645)
		return "dispatched"
	}
	res := ReplaceSeat(f.req)
	if res.ExitCode != 0 || res.DeclarationPath != role || !res.DeclarationReplaced {
		t.Fatalf("role model replacement = %+v remedy=%s", res, seatRemedy(res))
	}
	if got, _ := os.ReadFile(role); !bytes.Contains(got, []byte("new-model")) {
		t.Fatalf("role declaration = %s", got)
	}
	if got, _ := os.ReadFile(path); !bytes.Equal(got, data) {
		t.Fatalf("project declaration changed: %s", got)
	}
}

func TestReplaceSeatModelSwapRestoresPreDispatchCmuxRefusal(t *testing.T) {
	f := newCmuxSeatFixture(t, []string{"lead", "coder"}, "coder", true)
	path := filepath.Join(t.TempDir(), "launch.json")
	data := []byte(`{"schema":1,"agents":[{"handle":"lead","command":["claude"]},{"handle":"coder","command":["claude","--model","old"]}]}`)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	f.replace.DeclarationPath, f.replace.Model = path, "new-model"
	f.replace.ReloadConfig = func() (ProjectConfig, error) {
		data, err := os.ReadFile(path)
		if err != nil {
			return ProjectConfig{}, err
		}
		return ParseProjectConfig(path, data)
	}
	f.replace.Config = mustParseProjectConfig(t, path)
	f.replace.CheckTargetVacant = func(_ *fsq.DeliveryRoot, _ string) (string, error) {
		return "layout_changed", errors.New("cmux layout changed before dispatch")
	}
	result := ReplaceSeat(f.replace)
	if result.ExitCode != 6 || result.Reason != "layout_changed" {
		t.Fatalf("pre-dispatch refusal = %+v", result)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, data) {
		t.Fatalf("pre-dispatch declaration not restored: %s", got)
	}
}

func TestReplaceSeatModelSwapIndeterminatePreservesDispatchedDeclaration(t *testing.T) {
	var f *seatReplaceFixture
	ok := t.Run("acknowledgement", func(t *testing.T) {
		f = newSeatReplaceFixture(t, []string{"lead", "coder"}, "coder")
		f.ackDelay, f.ackDone, f.ackAfterCleanup = make(chan struct{}), make(chan struct{}), make(chan struct{})
		f.backend.healthTimeout, f.backend.healthPoll = 50*time.Millisecond, time.Millisecond
		path := filepath.Join(t.TempDir(), "launch.json")
		data := []byte(`{"schema":1,"agents":[{"handle":"lead","command":["claude"]},{"handle":"coder","command":["claude","--model","old"]}]}`)
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
		f.req.DeclarationPath, f.req.Model = path, "new-model"
		f.req.Config = mustParseProjectConfig(t, path)
		f.req.CheckSeatRuntime = func(ticket ExecutionTicket, state SeatRuntimeState) (string, error) {
			if state == SeatReplacement {
				return "seat_replace_unconfirmed", errors.New("runtime unconfirmed")
			}
			return "wake/" + ticket.LaunchNonce, nil
		}
		f.req.ReloadConfig = func() (ProjectConfig, error) { return ParseProjectConfig(path, data) }
		result := ReplaceSeat(f.req)
		if result.ExitCode != 6 || result.Reason != "seat_replace_unconfirmed" || !result.DeclarationReplaced || result.SeatGeneration == "" {
			t.Fatalf("post-dispatch declaration = %+v", result)
		}
		if got, _ := os.ReadFile(path); !bytes.Contains(got, []byte(`new-model`)) {
			t.Fatalf("progressed declaration wrongly rolled back: %s", got)
		}
	})
	if !ok {
		return
	}
	f.releaseAcknowledgement()
	select {
	case <-f.ackDone:
	case <-time.After(time.Second):
		t.Fatal("replace-seat acknowledgement writer did not finish")
	}
	select {
	case <-f.ackAfterCleanup:
		t.Fatal("replace-seat acknowledgement writer ran after TempDir cleanup")
	default:
	}
}

func TestModelDeclarationRewritesRoleAndPreservesOtherBytes(t *testing.T) {
	dir := t.TempDir()
	role := filepath.Join(dir, "claude.json")
	original := []byte(`{
  "schema":1, "adapter": "claude",
  "command" : [
    "claude", "--model", "old-model"
  ]
}`)
	if err := os.WriteFile(role, original, 0o640); err != nil {
		t.Fatal(err)
	}
	handle := "coder"
	cfg := ProjectConfig{Agents: []ProjectAgentConfig{{Handle: handle, Role: "claude", RoleFile: role, Command: []string{"claude", "--model", "old-model"}}}}
	edit, updated, err := PlanModelDeclaration("unused", handle, "new-model", cfg, false)
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(role)
	if err != nil {
		t.Fatal(err)
	}
	expected := []byte(`{
  "schema":1, "adapter": "claude",
  "command" : ["claude","--model","new-model"]
}`)
	if !bytes.Equal(got, expected) || !edit.Role || updated.Agents[0].Command[2] != "new-model" {
		t.Fatalf("role command replacement = %s, edit %+v", got, edit)
	}
}

func TestModelDeclarationConvertsEqualsValueForPi(t *testing.T) {
	original := []byte(`{"schema":1,"agents":[{"handle":"pi","command":["pi","--model=provider/old-model"]}]}`)
	path := filepath.Join(t.TempDir(), "launch.json")
	if err := os.WriteFile(path, original, 0o600); err != nil {
		t.Fatal(err)
	}
	handle := "pi"
	cfg := ProjectConfig{Agents: []ProjectAgentConfig{{Handle: handle, Command: []string{"pi", "--model=provider/old-model"}}}}
	_, _, err := PlanModelDeclaration(path, handle, "provider/new-model", cfg, false)
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(got, []byte(`"--model","provider/new-model"`)) {
		t.Fatalf("inline model was not converted: %s", got)
	}
}

func TestModelDeclarationReplacesMixedFlagsAndRefusesArgumentTerminator(t *testing.T) {
	for _, tt := range []struct {
		command, want []string
		fail          bool
	}{
		{command: []string{"claude"}, want: []string{"claude", "--model", "new"}},
		{command: []string{"claude", "--model=old", "--model", "last"}, want: []string{"claude", "--model", "new", "--model", "new"}},
		{command: []string{"claude", "--", "--model", "old"}, fail: true},
	} {
		got, err := modelDeclarationCommand(tt.command, "new")
		if (err != nil) != tt.fail {
			t.Errorf("modelDeclarationCommand(%q) = %q, %v", tt.command, got, err)
			continue
		}
		if !tt.fail && !slices.Equal(got, tt.want) {
			t.Errorf("modelDeclarationCommand(%q) = %q, want %q", tt.command, got, tt.want)
		}
	}
}

func TestWriteApprovedModelDeclarationRequiresOriginalConfigAndBytes(t *testing.T) {
	path := filepath.Join(t.TempDir(), "launch.json")
	original := []byte(`{"schema":1,"agents":[{"handle":"coder","command":["claude","--model","old"]}]}`)
	if err := os.WriteFile(path, original, 0o600); err != nil {
		t.Fatal(err)
	}
	reload := func() (ProjectConfig, error) { return ParseProjectConfig(path, original) }
	cfg, err := reload()
	if err != nil {
		t.Fatal(err)
	}
	edit, updated, err := PlanModelDeclaration(path, "coder", "new", cfg, true)
	if err != nil {
		t.Fatal(err)
	}
	changed, err := ParseProjectConfig(path, original)
	if err != nil {
		t.Fatal(err)
	}
	changed.Agents[0].Command[2] = "concurrent"
	if _, _, err := writeApprovedModelDeclaration(edit, changed, "nonce"); err == nil {
		t.Fatal("changed original command accepted")
	}
	different := append([]byte(nil), original...)
	different[len(different)-2] = ' '
	if err := os.WriteFile(path, different, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := writeApprovedModelDeclaration(edit, cfg, "nonce"); err == nil {
		t.Fatal("changed original bytes accepted")
	}
	if got, _ := os.ReadFile(path); !bytes.Equal(got, different) {
		t.Fatalf("refusal overwrote concurrent writer: %s", got)
	}
	if err := os.WriteFile(path, original, 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err = reload()
	if err != nil {
		t.Fatal(err)
	}
	actual, _, err := writeApprovedModelDeclaration(edit, cfg, "nonce")
	if err != nil || !actual.Written || actual.LaunchNonce != "nonce" {
		t.Fatalf("approved write = %+v, %v", actual, err)
	}
	if got, _ := os.ReadFile(path); !bytes.Contains(got, []byte(`"new"`)) {
		t.Fatalf("model not persisted: %s", got)
	}
	if !slices.Equal(updated.Agents[0].Command, edit.Command) {
		t.Fatalf("selected command = %q", updated.Agents[0].Command)
	}
}
