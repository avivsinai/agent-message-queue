package launch

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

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
	f.req.ReloadConfig = func() (ProjectConfig, error) { return cfg, nil }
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
		go f.ackReplacement(v.handle, pane, nonce, 2147483645)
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
	f.req.DryRun = true
	if got := ReplaceSeat(f.req); got.Reason != "untrusted_config_digest" || got.DeclarationReplaced {
		t.Fatalf("untrusted dry-run result = %+v", got)
	}
	if got, _ := os.ReadFile(path); !bytes.Equal(got, data) {
		t.Fatalf("dry-run wrote declaration: %s", got)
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
func TestReplaceSeatModelSwapIndeterminatePreservesDispatchedDeclaration(t *testing.T) {
	f := newSeatReplaceFixture(t, []string{"lead", "coder"}, "coder")
	path := filepath.Join(t.TempDir(), "launch.json")
	data := []byte(`{"schema":1,"agents":[{"handle":"lead","command":["claude"]},{"handle":"coder","command":["claude","--model","old"]}]}`)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	f.req.DeclarationPath, f.req.Model = path, "new-model"
	f.req.Config.Agents[1].Command = []string{ClaudeProvider, "--model", "old"}
	f.req.CheckSeatRuntime = func(ticket ExecutionTicket, state SeatRuntimeState) (string, error) {
		if state == SeatReplacement {
			return "seat_replace_unconfirmed", errors.New("runtime unconfirmed")
		}
		return "wake/" + ticket.LaunchNonce, nil
	}
	result := ReplaceSeat(f.req)
	if result.ExitCode != 6 || result.Reason != "seat_replace_unconfirmed" || !result.DeclarationReplaced || result.SeatGeneration == "" {
		t.Fatalf("post-dispatch declaration = %+v", result)
	}
	if got, _ := os.ReadFile(path); !bytes.Contains(got, []byte(`new-model`)) {
		t.Fatalf("progressed declaration wrongly rolled back: %s", got)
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
