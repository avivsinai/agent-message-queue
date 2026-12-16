package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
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
	settingsPath := claude.SettingsPath(home)
	if err := os.MkdirAll(filepath.Dir(settingsPath), 0o700); err != nil {
		t.Fatal(err)
	}
	settings := []byte("{}")
	if applied {
		settings, err = json.Marshal(map[string]any{"autoMode": map[string]any{"allow": []string{rule}}})
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(settingsPath, settings, 0o600); err != nil {
		t.Fatal(err)
	}
	question := &permlearn.Question{ID: "2026-12-13T12-00-00.000Z_pid1_abcd1234", Thread: "permlearn/test", From: "native",
		Digest: strings.Repeat("a", 64), Created: permissionTestTime(), PublishedAt: permissionTestTime(), AutoAllowRule: rule,
		SettingsPath: settingsPath}
	identity, err := permlearn.AutoAllowSettingsIdentity(question.SettingsPath)
	if err != nil {
		t.Fatal(err)
	}
	question.SettingsIdentity = &identity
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
	state.Decision = &permlearn.Decision{Key: state.Key, Kind: permlearn.KindWrite, At: permissionTestTime().Add(time.Second),
		AutoAllowRule: rule, RuleAdded: added, Applied: applied, SettingsIdentity: &identity, Proof: permlearn.OwnerProof{
			Channel: "buzz", QuestionID: question.ID, QuestionDigest: question.Digest, OptionLabel: permlearn.WriteDecisionLabel(),
			AnswerMessageID: "2026-12-13T12-01-00.000Z_pid2_abcd1235", EventID: strings.Repeat("b", 64),
		}}
	data, err := json.Marshal(map[string]any{"version": 1, "records": map[string]permlearn.PatternState{string(state.Key): state}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := root.WriteFileAtomic("extensions/permlearn", "state.json", data, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(state.Question.SettingsPath), 0o700); err != nil {
		t.Fatal(err)
	}
	registry, err := permlearn.OpenSettingsRuleRegistry(state.Question.SettingsPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = registry.Close() }()
	reference := permlearn.SettingsRuleReference(root, state.Key)
	if err := registry.BeginSettingsRuleWrite(state.Question.SettingsPath, rule, reference, false); err != nil {
		t.Fatal(err)
	}
	if err := registry.FinishSettingsRuleWrite(state.Question.SettingsPath, rule, reference, added); err != nil {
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
	out, err := captureStdout(t, func() error { return runPermissionsForget([]string{string(record.Key)}) })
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
	out, err := captureStdout(t, func() error { return runPermissionsForget([]string{string(record.Key)}) })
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
	out, err := captureStdout(t, func() error { return runPermissionsForget([]string{string(record.Key)}) })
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
	if _, err := captureStdout(t, func() error { return runPermissionsForget([]string{string(record.Key)}) }); err == nil {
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
	out, err = captureStdout(t, func() error { return runPermissionsForget([]string{string(record.Key)}) })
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
	out, err := captureStdout(t, func() error { return runPermissionsForget([]string{string(record.Key)}) })
	if err != nil || strings.Contains(out, "Removed") || !strings.Contains(out, "not present") {
		t.Fatalf("edited forget = %q, %v", out, err)
	}
	data, _ := os.ReadFile(settings)
	if string(data) != string(original) {
		t.Fatal("owner-edited rule changed")
	}
}

func TestPermissionsForgetMissingConfigDirectoryFailsClosed(t *testing.T) {
	home, record, _ := permissionAutoAllowFixture(t, true)
	if err := os.RemoveAll(filepath.Dir(claude.SettingsPath(home))); err != nil {
		t.Fatal(err)
	}
	out, err := captureStdout(t, func() error { return runPermissionsForget([]string{string(record.Key)}) })
	if err == nil || out != "" {
		t.Fatalf("missing-directory forget = %q, %v", out, err)
	}
	store := permissionOpenStore(t, home)
	after, err := store.Show(record.Key)
	if err != nil || after.Decision.AutoAllowForgotten {
		t.Fatalf("uncertain missing-directory state = %+v, %v", after.Decision, err)
	}
	out, err = captureStdout(t, func() error { return runPermissions([]string{"reset"}) })
	if err != nil || !strings.Contains(out, "auto-mode settings directory is unavailable") || strings.Contains(out, "Remove the uncertain rules by hand") {
		t.Fatalf("reset missing-directory report = %q, %v", out, err)
	}
}

func TestPermissionsResetReportsInvalidJSON(t *testing.T) {
	home, record, _ := permissionAutoAllowFixture(t, true)
	settings := claude.SettingsPath(home)
	if err := os.WriteFile(settings, []byte(`{"autoMode":`), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := captureStdout(t, func() error { return runPermissions([]string{"reset"}) })
	if err != nil || !strings.Contains(out, "Forget could not run") || !strings.Contains(out, "settings contain invalid JSON") || strings.Contains(out, "Remove the uncertain rules by hand") {
		t.Fatalf("reset invalid-JSON report = %q, %v", out, err)
	}
	after, err := permissionOpenStore(t, home).Show(record.Key)
	if err != nil || after.Decision.AutoAllowForgotten {
		t.Fatalf("failed forget changed the decision: %+v, %v", after.Decision, err)
	}
}

func TestPermissionsForgetAfterExternalReplacementRetiresAbsentRule(t *testing.T) {
	home, record, _ := permissionAutoAllowFixture(t, true)
	path := record.Question.SettingsPath
	save := func(data []byte) {
		temporary := filepath.Join(filepath.Dir(path), "settings.json.tmp")
		if err := os.WriteFile(temporary, data, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(temporary, path); err != nil {
			t.Fatal(err)
		}
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	save(data)
	if _, err := permissionsForget(permissionOpenStore(t, home), record.Key); err == nil {
		t.Fatal("a replacement file with the rule still present inherited ownership")
	}
	save([]byte(`{"autoMode":{"allow":[]}}`))
	out, err := captureStdout(t, func() error { return runPermissionsForget([]string{string(record.Key)}) })
	if err != nil || !strings.Contains(out, "not present") {
		t.Fatalf("absent-rule reconciliation = %q, %v", out, err)
	}
	store := permissionOpenStore(t, home)
	after, err := store.Show(record.Key)
	if err != nil || !after.Decision.AutoAllowForgotten {
		t.Fatalf("absent-rule forget was not recorded: %+v, %v", after.Decision, err)
	}
	if _, err := os.Stat(permlearn.SettingsRuleRegistryPath(path)); !os.IsNotExist(err) {
		t.Fatalf("retired absent rule kept its sidecar: %v", err)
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
	registry, err := permlearn.OpenSettingsRuleRegistry(question.SettingsPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = registry.Close() }()
	reference := permlearn.SettingsRuleReference(root, second.Key)
	if err := registry.BeginSettingsRuleWrite(question.SettingsPath, decision.AutoAllowRule, reference, false); err != nil {
		t.Fatal(err)
	}
	if err := registry.FinishSettingsRuleWrite(question.SettingsPath, decision.AutoAllowRule, reference, false); err != nil {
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
	out, err := captureStdout(t, func() error { return runPermissionsForget([]string{string(first.Key)}) })
	if err != nil || !strings.Contains(out, "kept for another project") || strings.Contains(out, "Removed") {
		t.Fatalf("first shared forget = %q, %v", out, err)
	}
	out, err = captureStdout(t, func() error { return runPermissionsForget([]string{string(second.Key)}) })
	if err != nil || !strings.Contains(out, "Removed") {
		t.Fatalf("last shared forget = %q, %v", out, err)
	}
	status, err := claude.VerifyAutoAllowAt(settings, "", nil, rule)
	if err != nil || status.Present {
		t.Fatalf("shared rule after last forget = %+v, %v", status, err)
	}
}

func TestPermissionsAgentCannotForgetDecidedRule(t *testing.T) {
	home, record, rule := permissionAutoAllowFixture(t, true)
	path := record.Question.SettingsPath
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	original := []byte(`{"autoMode":{"allow":[` + strconvQuoteCLI(rule) + `]}}`)
	if err := os.WriteFile(path, original, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AM_ME", "agent")
	err := runPermissionsForget([]string{string(record.Key)})
	after, _ := os.ReadFile(path)
	state, _ := permissionOpenStore(t, home).Show(record.Key)
	if err == nil || string(after) != string(original) || state.Decision.AutoAllowForgotten {
		t.Fatalf("agent forget: err=%v settingsChanged=%v tombstone=%v", err, string(after) != string(original), state.Decision.AutoAllowForgotten)
	}
}

func TestPermissionsConcurrentSharedForget(t *testing.T) {
	for i := 0; i < 3; i++ {
		home, first, rule := permissionAutoAllowFixture(t, true)
		second := permissionAddSharedDecision(t, home, first)
		path := first.Question.SettingsPath
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(`{"autoMode":{"allow":["$defaults",`+strconvQuoteCLI(rule)+`]}}`), 0o600); err != nil {
			t.Fatal(err)
		}
		registry, err := permlearn.OpenSettingsRuleRegistry(path)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = registry.Close() }()
		var wg sync.WaitGroup
		removed := make([]bool, 2)
		errs := make([]error, 2)
		for n, key := range []permlearn.PatternKey{first.Key, second.Key} {
			wg.Add(1)
			go func(n int, key permlearn.PatternKey) {
				defer wg.Done()
				store := permissionOpenStore(t, home)
				reference := store.SettingsRuleReferenceForStore(key)
				removed[n], errs[n] = claude.CommitAutoAllowForgetAt(path, "", nil, rule, func() (bool, error) {
					remove, _, err := registry.SettingsRuleForgetAction(path, rule, reference)
					return remove, err
				}, func() error {
					if err := registry.CommitSettingsRuleForget(path, rule, reference); err != nil {
						return err
					}
					return store.ForgetAutoAllow(key, rule)
				})

			}(n, key)
		}
		wg.Wait()
		status, err := claude.VerifyAutoAllowAt(path, "", nil, rule)
		a, _ := permissionOpenStore(t, home).Show(first.Key)
		b, _ := permissionOpenStore(t, home).Show(second.Key)
		if errs[0] != nil || errs[1] != nil || err != nil || status.Present || removed[0] == removed[1] ||
			!a.Decision.AutoAllowForgotten || !b.Decision.AutoAllowForgotten {
			t.Fatalf("iteration %d: removed=%v errors=%v present=%v", i, removed, errs, status.Present)
		}
	}
}

func TestPermissionsSharedRuleAliasedPath(t *testing.T) {
	home, first, rule := permissionAutoAllowFixture(t, true)
	real := filepath.Dir(first.Question.SettingsPath)
	if err := os.MkdirAll(real, 0o700); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(home, "alias-config")
	if err := os.Symlink(real, alias); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	second := permissionAddSharedDecision(t, home, first)
	if err := os.WriteFile(first.Question.SettingsPath, []byte(`{"autoMode":{"allow":[`+strconvQuoteCLI(rule)+`]}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	root, err := gateconfig.OpenNativeRoot(amqhome.Under(home))
	if err != nil {
		t.Fatal(err)
	}
	data, _ := root.ReadFile("extensions/permlearn/state.json")
	var state map[string]any
	if err := json.Unmarshal(data, &state); err != nil {
		t.Fatal(err)
	}
	state["records"].(map[string]any)[string(second.Key)].(map[string]any)["question"].(map[string]any)["settings_path"] = filepath.Join(alias, "settings.json")
	data, err = json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := root.WriteFileAtomic("extensions/permlearn", "state.json", data, 0o600); err != nil {
		t.Fatal(err)
	}
	_ = root.Close()
	out, err := captureStdout(t, func() error { return runPermissionsForget([]string{string(first.Key)}) })
	if err != nil || !strings.Contains(out, "kept for another project") {
		t.Fatalf("aliased shared forget = %q, %v", out, err)
	}
	if status, _ := claude.VerifyAutoAllowAt(first.Question.SettingsPath, "", nil, rule); !status.Present {
		t.Fatal("rule used through an aliased settings path was removed")
	}
}

func TestPermissionsForgetPreservesUncertainOwnership(t *testing.T) {
	_, record, rule := permissionAutoAllowFixture(t, true)
	path := record.Question.SettingsPath
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	original := []byte(`{"autoMode":{"allow":[` + strconvQuoteCLI(rule) + `]}}`)
	if err := os.WriteFile(path, original, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(permlearn.SettingsRuleRegistryPath(path)); err != nil {
		t.Fatal(err)
	}
	out, err := captureStdout(t, func() error { return runPermissionsForget([]string{string(record.Key)}) })
	if err != nil || strings.Contains(out, "Removed") {
		t.Fatalf("uncertain forget = %q, %v", out, err)
	}
	data, _ := os.ReadFile(path)
	if string(data) != string(original) {
		t.Fatal("uncertain ownership authorized deletion")
	}
}

func TestPermissionsResetKeepsUncertainRuleForManualCleanup(t *testing.T) {
	home, record, rule := permissionAutoAllowFixture(t, true)
	settings := claude.SettingsPath(home)
	if err := os.MkdirAll(filepath.Dir(settings), 0o700); err != nil {
		t.Fatal(err)
	}
	original := []byte(`{"autoMode":{"allow":[` + strconvQuoteCLI(rule) + `]}}`)
	if err := os.WriteFile(settings, original, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(permlearn.SettingsRuleRegistryPath(settings)); err != nil {
		t.Fatal(err)
	}
	out, err := captureStdout(t, func() error { return runPermissions([]string{"reset"}) })
	if err != nil || !strings.Contains(out, "Manual cleanup") || !strings.Contains(out, settings) || !strings.Contains(out, rule) {
		t.Fatalf("reset output = %q, %v", out, err)
	}
	data, _ := os.ReadFile(settings)
	if string(data) != string(original) {
		t.Fatal("reset changed settings")
	}
	store := permissionOpenStore(t, home)
	after, err := store.Show(record.Key)
	if err != nil || after.Decision == nil || after.Decision.AutoAllowForgotten {
		t.Fatalf("uncertain reset record = %+v, %v", after.Decision, err)
	}
	if err := os.WriteFile(settings, []byte(`{"autoMode":{"allow":[]}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err = captureStdout(t, func() error { return runPermissions([]string{"reset"}) })
	if err != nil || strings.Contains(out, "Manual cleanup") {
		t.Fatalf("reset after in-place removal = %q, %v", out, err)
	}
	if _, err := store.Show(record.Key); err == nil {
		t.Fatal("in-place manual removal did not retire the uncertain record")
	}
}

func TestPermissionsShowAndResetVerifyLinkedFinalTarget(t *testing.T) {
	home, record, rule := permissionAutoAllowFixture(t, true)
	final := filepath.Join(home, "dot", "claude.json")
	if err := os.MkdirAll(filepath.Dir(final), 0o700); err != nil {
		t.Fatal(err)
	}
	original := []byte(`{"autoMode":{"allow":[` + strconvQuoteCLI(rule) + `]}}`)
	if err := os.WriteFile(final, original, 0o600); err != nil {
		t.Fatal(err)
	}
	link := claude.SettingsPath(home)
	if err := os.MkdirAll(filepath.Dir(link), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(link); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if err := os.Symlink(final, link); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("symlink unavailable: %v", err)
		}
		t.Fatalf("create settings symlink: %v", err)
	}
	root, err := gateconfig.OpenNativeRoot(amqhome.Under(home))
	if err != nil {
		t.Fatal(err)
	}
	data, err := root.ReadFile("extensions/permlearn/state.json")
	if err != nil {
		t.Fatal(err)
	}
	var state map[string]any
	if err := json.Unmarshal(data, &state); err != nil {
		t.Fatal(err)
	}
	question := state["records"].(map[string]any)[string(record.Key)].(map[string]any)["question"].(map[string]any)
	question["settings_path"], question["settings_via"] = final, link
	identity, err := permlearn.AutoAllowSettingsIdentity(final)
	if err != nil {
		t.Fatal(err)
	}
	question["settings_identity"] = identity
	state["records"].(map[string]any)[string(record.Key)].(map[string]any)["decision"].(map[string]any)["settings_identity"] = identity
	data, err = json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := root.WriteFileAtomic("extensions/permlearn", "state.json", data, 0o600); err != nil {
		t.Fatal(err)
	}
	_ = root.Close()
	out, err := captureStdout(t, func() error { return runPermissions([]string{"show", string(record.Key)}) })
	if err != nil || !strings.Contains(out, "exact rule verified") {
		t.Fatalf("linked-target show = %q, %v", out, err)
	}
	out, err = captureStdout(t, func() error { return runPermissions([]string{"reset"}) })
	if err != nil || !strings.Contains(out, final) || !strings.Contains(out, rule) || strings.Contains(out, "Could not verify") {
		t.Fatalf("linked-target reset = %q, %v", out, err)
	}
	data, err = os.ReadFile(final)
	if err != nil || !bytes.Equal(data, original) {
		t.Fatalf("reset changed linked target: %q, %v", data, err)
	}
}

func TestResetKeepingPreservesLateRuleOwner(t *testing.T) {
	home, record, _ := permissionAutoAllowFixture(t, true)
	store := permissionOpenStore(t, home)
	if _, err := store.ResetKeeping(map[permlearn.PatternKey]bool{}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Show(record.Key); err != nil {
		t.Fatalf("late rule owner was dropped while its sidecar reference survived: %v", err)
	}
}

func TestPermissionsResetReconcilesSharedRule(t *testing.T) {
	homeOne, first, rule := permissionAutoAllowFixture(t, true)
	shared := first.Question.SettingsPath
	homeTwo, second, _ := permissionAutoAllowFixture(t, true)
	oldSettings := second.Question.SettingsPath
	rootTwo, err := gateconfig.OpenNativeRoot(amqhome.Under(homeTwo))
	if err != nil {
		t.Fatal(err)
	}
	data, err := rootTwo.ReadFile("extensions/permlearn/state.json")
	if err != nil {
		t.Fatal(err)
	}
	var state map[string]any
	if err := json.Unmarshal(data, &state); err != nil {
		t.Fatal(err)
	}
	question := state["records"].(map[string]any)[string(second.Key)].(map[string]any)["question"].(map[string]any)
	question["settings_path"] = shared
	sharedIdentity, err := permlearn.AutoAllowSettingsIdentity(shared)
	if err != nil {
		t.Fatal(err)
	}
	question["settings_identity"] = sharedIdentity
	state["records"].(map[string]any)[string(second.Key)].(map[string]any)["decision"].(map[string]any)["settings_identity"] = sharedIdentity
	data, err = json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rootTwo.WriteFileAtomic("extensions/permlearn", "state.json", data, 0o600); err != nil {
		t.Fatal(err)
	}
	secondReference := permlearn.SettingsRuleReference(rootTwo, second.Key)
	_ = rootTwo.Close()
	if err := os.Remove(permlearn.SettingsRuleRegistryPath(oldSettings)); err != nil {
		t.Fatal(err)
	}
	registry, err := permlearn.OpenSettingsRuleRegistry(shared)
	if err != nil {
		t.Fatal(err)
	}
	if err := registry.BeginSettingsRuleWrite(shared, rule, secondReference, false); err != nil {
		t.Fatal(err)
	}
	if err := registry.FinishSettingsRuleWrite(shared, rule, secondReference, false); err != nil {
		t.Fatal(err)
	}
	_ = registry.Close()
	if err := os.WriteFile(shared, []byte(`{"autoMode":{"allow":[`+strconvQuoteCLI(rule)+`]}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", homeOne)
	out, err := captureStdout(t, func() error { return runPermissions([]string{"reset"}) })
	if err != nil || !strings.Contains(out, "Rule kept for another project") {
		t.Fatalf("shared reset = %q, %v", out, err)
	}
	status, err := claude.VerifyAutoAllowAt(shared, "", nil, rule)
	if err != nil || !status.Present {
		t.Fatalf("shared reset removed rule: %+v, %v", status, err)
	}
	t.Setenv("HOME", homeTwo)
	out, err = captureStdout(t, func() error { return runPermissionsForget([]string{string(second.Key)}) })
	if err != nil || !strings.Contains(out, "Removed auto-mode rule") {
		t.Fatalf("last shared forget = %q, %v", out, err)
	}
	status, err = claude.VerifyAutoAllowAt(shared, "", nil, rule)
	if err != nil || status.Present {
		t.Fatalf("last shared forget retained rule: %+v, %v", status, err)
	}
	sidecar, err := os.ReadFile(permlearn.SettingsRuleRegistryPath(shared))
	if err != nil || !bytes.Contains(sidecar, []byte("replacements")) || bytes.Contains(sidecar, []byte(rule)) {
		t.Fatalf("shared rule or identity transitions were lost: %s, %v", sidecar, err)
	}
}

func TestPermissionsSharedSettingsAcrossHomes(t *testing.T) {
	homeOne, homeTwo := t.TempDir(), t.TempDir()
	config := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", config)
	settings := filepath.Join(config, "settings.json")
	rule := "Running Bash with exactly `go test` in project `/work/project` is allowed: the owner approved this exact action."
	if _, err := claude.EnsureAutoAllowAt(settings, "", nil, rule, nil); err != nil {
		t.Fatal(err)
	}
	for _, home := range []string{homeOne, homeTwo} {
		if err := os.MkdirAll(amqhome.Under(home), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	first, err := permlearn.OpenSettingsRuleRegistry(settings)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = first.Close() }()
	second, err := permlearn.OpenSettingsRuleRegistry(settings)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = second.Close() }()
	firstRef, secondRef := "first-home", "second-home"
	if err := first.BeginSettingsRuleWrite(settings, rule, firstRef, false); err != nil {
		t.Fatal(err)
	}
	if err := first.FinishSettingsRuleWrite(settings, rule, firstRef, true); err != nil {
		t.Fatal(err)
	}
	if err := second.BeginSettingsRuleWrite(settings, rule, secondRef, false); err != nil {
		t.Fatal(err)
	}
	if err := second.FinishSettingsRuleWrite(settings, rule, secondRef, false); err != nil {
		t.Fatal(err)
	}
	forget := func(registry *permlearn.SettingsRuleRegistry, reference string) (bool, error) {
		return claude.CommitAutoAllowForgetAt(settings, "", nil, rule, func() (bool, error) {
			remove, _, err := registry.SettingsRuleForgetAction(settings, rule, reference)
			return remove, err
		}, func() error { return registry.CommitSettingsRuleForget(settings, rule, reference) })

	}
	removed, err := forget(first, firstRef)
	if err != nil || removed {
		t.Fatalf("first cross-HOME forget = %t, %v", removed, err)
	}
	status, err := claude.VerifyAutoAllowAt(settings, "", nil, rule)
	if err != nil || !status.Present {
		t.Fatalf("first forget removed shared rule: %+v, %v", status, err)
	}
	removed, err = forget(second, secondRef)
	if err != nil || !removed {
		t.Fatalf("last cross-HOME forget = %t, %v", removed, err)
	}
	status, err = claude.VerifyAutoAllowAt(settings, "", nil, rule)
	if err != nil || status.Present {
		t.Fatalf("last forget retained rule: %+v, %v", status, err)
	}
	sidecar, err := os.ReadFile(filepath.Join(config, ".amq-permission-rules.json"))
	if err != nil || !bytes.Contains(sidecar, []byte("replacements")) || bytes.Contains(sidecar, []byte(rule)) {
		t.Fatalf("cross-HOME rule or identity transitions were lost: %s, %v", sidecar, err)
	}
}

func strconvQuoteCLI(text string) string {
	data, _ := json.Marshal(text)
	return string(data)
}
