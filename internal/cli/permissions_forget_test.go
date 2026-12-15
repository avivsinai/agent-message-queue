package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/amqhome"
	"github.com/avivsinai/agent-message-queue/internal/gateconfig"
	"github.com/avivsinai/agent-message-queue/internal/permlearn"
	"github.com/avivsinai/agent-message-queue/internal/remote/claude"
)

func permissionAutoAllowFixture(t *testing.T, added bool, verified ...bool) (string, permlearn.PatternState, string) {
	t.Helper()
	applied := true
	if len(verified) > 0 {
		applied = verified[0]
	}
	home := permissionTestHome(t)
	event := permissionTestEvent(t)
	rule, err := permlearn.AutoAllowRule(event)
	if err != nil {
		t.Fatal(err)
	}
	question := &permlearn.Question{ID: "2026-12-13T12-00-00.000Z_pid1_abcd1234", Thread: "permlearn/test", From: "native",
		Digest: strings.Repeat("a", 64), Created: permissionTestTime(), PublishedAt: permissionTestTime(), AutoAllowRule: rule,
		SettingsPath: claude.SettingsPath(home)}
	permissionRecordEvent(t, home, event)
	store := permissionOpenStore(t, home)
	state, err := store.Show(permlearn.Key(event))
	if err != nil {
		t.Fatal(err)
	}
	root, err := gateconfig.OpenNativeRoot(amqhome.Under(home))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	state.Question, state.Published, state.Status = question, true, permlearn.Decided
	state.Decision = &permlearn.Decision{Key: state.Key, Kind: permlearn.KindAllow, At: permissionTestTime().Add(time.Second),
		AutoAllowRule: rule, RuleAdded: added, Applied: applied, Proof: permlearn.OwnerProof{
			Channel: "buzz", QuestionID: question.ID, QuestionDigest: question.Digest, OptionLabel: permlearn.LabelAllow,
			AnswerMessageID: "2026-12-13T12-01-00.000Z_pid2_abcd1235", EventID: strings.Repeat("b", 64),
		}}
	data, err := json.Marshal(map[string]any{"version": 1, "records": map[string]permlearn.PatternState{string(state.Key): state}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := root.WriteFileAtomic("extensions/permlearn", "state.json", data, 0o600); err != nil {
		t.Fatal(err)
	}
	return home, state, rule
}

func TestPermissionsForgetRemovesOnlyOwnedExactRule(t *testing.T) {
	home, record, rule := permissionAutoAllowFixture(t, true)
	lookalike := rule + " Owner edit."
	settings := claude.SettingsPath(home)
	if err := os.MkdirAll(filepath.Dir(settings), 0o700); err != nil {
		t.Fatal(err)
	}
	original := `{"model":"keep","autoMode":{"allow":["$defaults",` + strconvQuoteCLI(lookalike) + `,` + strconvQuoteCLI(rule) + `],"soft_deny":["keep"]}}`
	if err := os.WriteFile(settings, []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := captureStdout(t, func() error { return runPermissions([]string{"forget", string(record.Key)}) })
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "Removed") {
		t.Fatalf("forget output = %q", out)
	}
	data, _ := os.ReadFile(settings)
	if !strings.Contains(string(data), lookalike) || strings.Contains(string(data), strconvQuoteCLI(rule)) || !strings.Contains(string(data), `"model":"keep"`) {
		t.Fatalf("forget removed the wrong content: %s", data)
	}
	store := permissionOpenStore(t, home)
	defer func() { _ = store.Close() }()
	after, err := store.Show(record.Key)
	if err != nil || after.Decision.Applied || after.Decision.RuleWritePending || !after.Decision.AutoAllowForgotten {
		t.Fatalf("forgotten decision = %+v, %v", after.Decision, err)
	}
}

func TestPermissionsForgetLeavesPreexistingRule(t *testing.T) {
	home, record, rule := permissionAutoAllowFixture(t, false)
	settings := claude.SettingsPath(home)
	if err := os.MkdirAll(filepath.Dir(settings), 0o700); err != nil {
		t.Fatal(err)
	}
	original := `{"autoMode":{"allow":[` + strconvQuoteCLI(rule) + `]}}`
	if err := os.WriteFile(settings, []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := captureStdout(t, func() error { return runPermissions([]string{"forget", string(record.Key)}) })
	if err != nil || !strings.Contains(out, "left unchanged") {
		t.Fatalf("forget = %q, %v", out, err)
	}
	data, _ := os.ReadFile(settings)
	if string(data) != original {
		t.Fatalf("pre-existing rule changed: %s", data)
	}
}

func TestPermissionsForgetBeforeApplyRecordsTombstone(t *testing.T) {
	home, record, _ := permissionAutoAllowFixture(t, false, false)
	out, err := captureStdout(t, func() error { return runPermissions([]string{"forget", string(record.Key)}) })
	if err != nil || !strings.Contains(out, "wrote no settings rule") {
		t.Fatalf("forget before apply = %q, %v", out, err)
	}
	store := permissionOpenStore(t, home)
	after, err := store.Show(record.Key)
	if err != nil || !after.Decision.AutoAllowForgotten || after.Decision.Applied {
		t.Fatalf("forget before apply state = %+v, %v", after.Decision, err)
	}
}

func TestPermissionsForgetInvalidSettingsRefuses(t *testing.T) {
	home, record, _ := permissionAutoAllowFixture(t, true)
	settings := claude.SettingsPath(home)
	if err := os.MkdirAll(filepath.Dir(settings), 0o700); err != nil {
		t.Fatal(err)
	}
	invalid := []byte(`{"autoMode":`)
	if err := os.WriteFile(settings, invalid, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := captureStdout(t, func() error { return runPermissions([]string{"forget", string(record.Key)}) }); err == nil {
		t.Fatal("forget accepted invalid settings")
	}
	data, _ := os.ReadFile(settings)
	if string(data) != string(invalid) {
		t.Fatal("invalid settings changed")
	}
	store := permissionOpenStore(t, home)
	defer func() { _ = store.Close() }()
	after, err := store.Show(record.Key)
	if err != nil || !after.Decision.Applied {
		t.Fatalf("failed forget changed state: %+v, %v", after.Decision, err)
	}
}

func TestPermissionsShowVerifiesRuleWithClassifyAllShell(t *testing.T) {
	home, record, rule := permissionAutoAllowFixture(t, true)
	settings := claude.SettingsPath(home)
	if err := os.MkdirAll(filepath.Dir(settings), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(settings, []byte(`{"autoMode":{"classifyAllShell":true,"allow":[`+strconvQuoteCLI(rule)+`]}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := captureStdout(t, func() error { return runPermissions([]string{"show", string(record.Key)}) })
	if err != nil || !strings.Contains(out, "exact rule verified") || strings.Contains(out, "suspended") {
		t.Fatalf("show = %q, %v", out, err)
	}
}

func TestPermissionsForgetUsesQuestionSettingsPath(t *testing.T) {
	home, record, rule := permissionAutoAllowFixture(t, true)
	serviceSettings := claude.SettingsPath(home)
	if err := os.MkdirAll(filepath.Dir(serviceSettings), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(serviceSettings, []byte(`{"autoMode":{"allow":[`+strconvQuoteCLI(rule)+`]}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(home, "other-config")
	if err := os.MkdirAll(config, 0o700); err != nil {
		t.Fatal(err)
	}
	other := []byte(`{"model":"mine"}`)
	if err := os.WriteFile(filepath.Join(config, "settings.json"), other, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CLAUDE_CONFIG_DIR", config)
	out, err := captureStdout(t, func() error { return runPermissions([]string{"show", string(record.Key)}) })
	if err != nil || !strings.Contains(out, "exact rule verified") {
		t.Fatalf("stored-path show = %q, %v", out, err)
	}
	out, err = captureStdout(t, func() error { return runPermissions([]string{"forget", string(record.Key)}) })
	if err != nil || !strings.Contains(out, "Removed") {
		t.Fatalf("stored-path forget = %q, %v", out, err)
	}
	data, _ := os.ReadFile(serviceSettings)
	otherAfter, _ := os.ReadFile(filepath.Join(config, "settings.json"))
	if strings.Contains(string(data), rule) || string(otherAfter) != string(other) {
		t.Fatalf("wrong settings changed: service=%s other=%s", data, otherAfter)
	}
}

func TestPermissionsForgetAfterOwnerEditDoesNotClaimRemoval(t *testing.T) {
	home, record, rule := permissionAutoAllowFixture(t, true)
	settings := claude.SettingsPath(home)
	if err := os.MkdirAll(filepath.Dir(settings), 0o700); err != nil {
		t.Fatal(err)
	}
	original := []byte(`{"autoMode":{"allow":[` + strconvQuoteCLI(rule+" Owner tightened this.") + `]}}`)
	if err := os.WriteFile(settings, original, 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := captureStdout(t, func() error { return runPermissions([]string{"forget", string(record.Key)}) })
	if err != nil || strings.Contains(out, "Removed") || !strings.Contains(out, "not present") {
		t.Fatalf("edited forget = %q, %v", out, err)
	}
	data, _ := os.ReadFile(settings)
	if string(data) != string(original) {
		t.Fatal("owner-edited rule changed")
	}
}

func TestPermissionsForgetMissingConfigDirectory(t *testing.T) {
	home, record, _ := permissionAutoAllowFixture(t, true)
	if err := os.RemoveAll(filepath.Dir(claude.SettingsPath(home))); err != nil {
		t.Fatal(err)
	}
	out, err := captureStdout(t, func() error { return runPermissions([]string{"forget", string(record.Key)}) })
	if err != nil || strings.Contains(out, "Removed") || !strings.Contains(out, "not present") {
		t.Fatalf("missing-directory forget = %q, %v", out, err)
	}
	store := permissionOpenStore(t, home)
	after, err := store.Show(record.Key)
	if err != nil || !after.Decision.AutoAllowForgotten {
		t.Fatalf("missing-directory tombstone = %+v, %v", after.Decision, err)
	}
}

func permissionAddSharedDecision(t *testing.T, home string, record permlearn.PatternState) permlearn.PatternState {
	t.Helper()
	event := permissionTestEvent(t)
	event.ProjectID = strings.Repeat("f", 64)
	permissionRecordEvent(t, home, event)
	store := permissionOpenStore(t, home)
	second, err := store.Show(permlearn.Key(event))
	if err != nil {
		t.Fatal(err)
	}
	question := *record.Question
	question.ID = "2026-12-13T12-00-00.000Z_pid3_abcd1236"
	question.Thread += "-shared"
	question.Digest = strings.Repeat("c", 64)
	decision := *record.Decision
	decision.Key = second.Key
	decision.RuleAdded = false
	decision.Proof.QuestionID = question.ID
	decision.Proof.QuestionDigest = question.Digest
	decision.Proof.AnswerMessageID = "2026-12-13T12-01-00.000Z_pid4_abcd1237"
	decision.Proof.EventID = strings.Repeat("d", 64)
	second.Question, second.Decision, second.Published, second.Status = &question, &decision, true, permlearn.Decided
	root, err := gateconfig.OpenNativeRoot(amqhome.Under(home))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	data, err := root.ReadFile("extensions/permlearn/state.json")
	if err != nil {
		t.Fatal(err)
	}
	var state struct {
		Records map[string]permlearn.PatternState `json:"records"`
	}
	if err := json.Unmarshal(data, &state); err != nil {
		t.Fatal(err)
	}
	state.Records[string(second.Key)] = second
	out, err := json.Marshal(map[string]any{"version": 1, "records": state.Records})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := root.WriteFileAtomic("extensions/permlearn", "state.json", out, 0o600); err != nil {
		t.Fatal(err)
	}
	return second
}

func TestPermissionsForgetSharedRuleRemovesOnlyLastReference(t *testing.T) {
	home, first, rule := permissionAutoAllowFixture(t, true)
	second := permissionAddSharedDecision(t, home, first)
	settings := claude.SettingsPath(home)
	if err := os.MkdirAll(filepath.Dir(settings), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(settings, []byte(`{"autoMode":{"allow":[`+strconvQuoteCLI(rule)+`]}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := captureStdout(t, func() error { return runPermissions([]string{"forget", string(first.Key)}) })
	if err != nil || !strings.Contains(out, "kept for another project") || strings.Contains(out, "Removed") {
		t.Fatalf("first shared forget = %q, %v", out, err)
	}
	out, err = captureStdout(t, func() error { return runPermissions([]string{"forget", string(second.Key)}) })
	if err != nil || !strings.Contains(out, "Removed") {
		t.Fatalf("last shared forget = %q, %v", out, err)
	}
	status, err := claude.VerifyAutoAllow(settings, rule)
	if err != nil || status.Present {
		t.Fatalf("shared rule after last forget = %+v, %v", status, err)
	}
}

func TestPermissionsResetPrintsRemainingRules(t *testing.T) {
	home, _, rule := permissionAutoAllowFixture(t, true)
	settings := claude.SettingsPath(home)
	if err := os.MkdirAll(filepath.Dir(settings), 0o700); err != nil {
		t.Fatal(err)
	}
	original := []byte(`{"autoMode":{"allow":[` + strconvQuoteCLI(rule) + `]}}`)
	if err := os.WriteFile(settings, original, 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := captureStdout(t, func() error { return runPermissions([]string{"reset"}) })
	if err != nil || !strings.Contains(out, "remove them by hand") || !strings.Contains(out, settings) || !strings.Contains(out, rule) {
		t.Fatalf("reset output = %q, %v", out, err)
	}
	data, _ := os.ReadFile(settings)
	if string(data) != string(original) {
		t.Fatal("reset changed settings")
	}
}

func strconvQuoteCLI(text string) string {
	data, _ := json.Marshal(text)
	return string(data)
}
