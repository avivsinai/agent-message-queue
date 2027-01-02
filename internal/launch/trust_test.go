package launch

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func trustFixture(t *testing.T) (*TrustStore, string) {
	t.Helper()
	base := t.TempDir()
	project := filepath.Join(base, "project")
	state := filepath.Join(base, "state")
	if err := os.Mkdir(project, 0o700); err != nil {
		t.Fatal(err)
	}
	store, err := OpenTrustStore(state, project)
	if err != nil {
		t.Fatal(err)
	}
	return store, project
}

func testDigest(ch byte) string { return "sha256:" + strings.Repeat(string(ch), 64) }

func TestTrustRecordRoundTripAndSemanticInvalidation(t *testing.T) {
	store, _ := trustFixture(t)
	record := TrustRecord{
		SemanticDigest:    testDigest('a'),
		BypassArgs:        map[string][]string{"claude": {"--dangerously-skip-permissions"}},
		ArbitraryCommands: []ArbitraryCommandGrant{{Name: "operator-tool", Argv: []string{"/opt/tool", "run"}, Cwd: "/tmp"}},
	}
	if err := store.Replace(record); err != nil {
		t.Fatal(err)
	}
	got, trusted, err := store.LoadForDigest(record.SemanticDigest)
	if err != nil || !trusted {
		t.Fatalf("LoadForDigest = trusted %t, err %v", trusted, err)
	}
	if got.ProjectIdentity == "" || len(got.BypassArgs["claude"]) != 1 || len(got.ArbitraryCommands) != 1 {
		t.Fatalf("stored authority = %#v", got)
	}
	if info, err := os.Stat(store.Path()); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("trust record mode: info=%v err=%v", info, err)
	}

	stale, trusted, err := store.LoadForDigest(testDigest('b'))
	if err != nil || trusted {
		t.Fatalf("changed digest = trusted %t, err %v", trusted, err)
	}
	if len(stale.BypassArgs) != 0 || len(stale.ArbitraryCommands) != 0 {
		t.Fatalf("invalidated authority leaked: %#v", stale)
	}
}

func TestTrustStoreScopesExplicitBaseRoots(t *testing.T) {
	state := t.TempDir()
	project := t.TempDir()
	baseA := filepath.Join(project, ".agent-mail", "profile-a")
	baseB := filepath.Join(project, ".agent-mail", "profile-b")
	legacy, err := OpenTrustStore(state, project)
	if err != nil {
		t.Fatal(err)
	}
	omitted, err := OpenTrustStoreForBase(state, project, "")
	if err != nil {
		t.Fatal(err)
	}
	if legacy.Path() != omitted.Path() {
		t.Fatalf("omitted base_root changed legacy trust path: %s != %s", legacy.Path(), omitted.Path())
	}
	storeA, err := OpenTrustStoreForBase(state, project, baseA)
	if err != nil {
		t.Fatal(err)
	}
	storeB, err := OpenTrustStoreForBase(state, project, baseB)
	if err != nil {
		t.Fatal(err)
	}
	if storeA.Path() == storeB.Path() || storeA.Path() == legacy.Path() || storeB.Path() == legacy.Path() {
		t.Fatalf("explicit base trust stores alias: legacy=%s a=%s b=%s", legacy.Path(), storeA.Path(), storeB.Path())
	}
	digest := "sha256:" + strings.Repeat("a", 64)
	if err := storeA.Replace(TrustRecord{SemanticDigest: digest}); err != nil {
		t.Fatal(err)
	}
	if _, found, err := storeB.LoadForDigest(digest); err != nil || found {
		t.Fatalf("profile-b loaded profile-a trust: found=%v err=%v", found, err)
	}
}

func TestSessionTrustReadsTheLegacyGrantUntilItsFirstConfirmation(t *testing.T) {
	legacy, project := trustFixture(t)
	old, current := testDigest('a'), testDigest('b')
	if err := legacy.Replace(TrustRecord{SemanticDigest: old}); err != nil {
		t.Fatal(err)
	}
	session, err := OpenSessionTrustStore(legacy.stateDir, project, "", filepath.Join(project, "group"))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok, err := session.LoadForDigest(old); err != nil || !ok {
		t.Fatalf("legacy grant unavailable: found=%v, err=%v", ok, err)
	}
	if err := session.Replace(TrustRecord{SemanticDigest: current}); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := session.LoadForDigest(old); err != nil || ok {
		t.Fatalf("superseded grant: found=%v, err=%v", ok, err)
	}
	if _, ok, err := legacy.LoadForDigest(old); err != nil || !ok {
		t.Fatalf("legacy grant changed: found=%v, err=%v", ok, err)
	}
}

// Review of #1979 found that a fresh session grant refused the resume carrying resume_input.
func TestSessionTrustCoversResumeInputAfterFreshLaunch(t *testing.T) {
	for _, withInitial := range []bool{false, true} {
		t.Run(map[bool]string{false: "resume only", true: "initial and resume"}[withInitial], func(t *testing.T) {
			project, provider := testExecutable(t, ClaudeProvider)
			_, root := harnessRoot(t)
			store, err := OpenTrustStore(t.TempDir(), project)
			if err != nil {
				t.Fatal(err)
			}
			sessionStore, err := OpenSessionTrustStore(store.stateDir, project, "", root.Base())
			if err != nil {
				t.Fatal(err)
			}
			seat := ProjectAgentConfig{Handle: "claude", Adapter: ClaudeProvider, Command: []string{provider}, ResumePolicy: ResumeEnabled,
				ResumeInput: &InitialInputRequest{Kind: InitialInputArgument, Value: "resume prompt", SHA256: initialInputDigest("resume prompt")}}
			if withInitial {
				seat.InitialInput = &InitialInputRequest{Kind: InitialInputArgument, Value: "initial prompt", SHA256: initialInputDigest("initial prompt")}
			}
			amqPath, amqIdentity, err := canonicalFile(provider)
			if err != nil {
				t.Fatal(err)
			}
			request := ReconcileRequest{ProjectRoot: project, Session: "collab", Root: root, AMQPath: provider,
				Config: ProjectConfig{Agents: []ProjectAgentConfig{seat}}, TrustDeclaration: true,
				AuthorizedAMQ: &PreparedExecutable{Path: amqPath, Identity: amqIdentity}}
			adapter := NewClaudeAdapter(provider)
			planRequest := planRequest(project, "claude")
			planRequest.AMQExecutable = provider
			planRequest.InitialInput, planRequest.ResumeInput = seat.InitialInput, seat.ResumeInput
			fresh, err := adapter.PlanFresh(planRequest)
			if err != nil {
				t.Fatal(err)
			}
			freshTrust, err := request.planTrust(Plan{Version: PlanVersion, Agents: []AgentPlan{fresh}})
			if err != nil {
				t.Fatal(err)
			}
			if err := sessionStore.Replace(TrustRecord{SemanticDigest: freshTrust.current}); err != nil {
				t.Fatal(err)
			}
			resumed, err := adapter.PlanResume(ResumeRequest{PlanRequest: planRequest, Conversation: ConversationIdentity{Provider: ClaudeProvider, ID: testConversationID}})
			if err != nil {
				t.Fatal(err)
			}
			// Review found that adding a mailbox revoked trust for unchanged seats.
			request.Config.External = []string{"observer"}
			resumeTrust, err := request.planTrust(Plan{Version: PlanVersion, Agents: []AgentPlan{resumed}})
			if err != nil {
				t.Fatalf("fresh session trust does not cover resume: %v", err)
			}
			// Normalization keeps the trust value, not the plan digest, stable across fresh and resume carriers.
			if freshTrust.current != resumeTrust.current {
				t.Fatalf("approved start and resume current digests differ: fresh=%s resume=%s", freshTrust.current, resumeTrust.current)
			}
			if _, ok, err := sessionStore.loadForDigests(resumeTrust.current, resumeTrust.exact); err != nil || !ok {
				t.Fatalf("resumed plan not trusted after fresh launch: ok=%t current=%s fresh=%s exact=%s", ok, resumeTrust.current, freshTrust.current, resumeTrust.exact)
			}
			resumed.InitialInput = &PlannedInitialInput{Kind: InitialInputArgument, SHA256: initialInputDigest("undeclared"), ArgvIndex: len(resumed.Argv) - 1}
			if _, err := request.planTrust(Plan{Version: PlanVersion, Agents: []AgentPlan{resumed}}); err == nil {
				t.Fatal("undeclared resume input passed session trust validation")
			}
		})
	}
}

func TestTrustLoadFailsClosed(t *testing.T) {
	store, _ := trustFixture(t)
	if err := os.MkdirAll(filepath.Dir(store.Path()), 0o700); err != nil {
		t.Fatal(err)
	}
	tests := []struct{ name, data, want string }{
		{"malformed", `{`, "decode trust record"},
		{"downgrade", `{"version":0}`, "unsupported trust record version 0"},
		{"unknown field", `{"version":1,"project_identity":"x","semantic_digest":"` + testDigest('d') + `","extra":true}`, "unknown field"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if err := os.WriteFile(store.Path(), []byte(test.data), 0o600); err != nil {
				t.Fatal(err)
			}
			_, trusted, err := store.LoadForDigest(testDigest('d'))
			if trusted || err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("LoadForDigest = trusted %t, err %v, want %q", trusted, err, test.want)
			}
		})
	}

	valid := TrustRecord{Version: TrustVersion, ProjectIdentity: "another-project", SemanticDigest: testDigest('e')}
	data, err := json.Marshal(valid)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(store.Path(), data, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, trusted, err := store.LoadForDigest(valid.SemanticDigest); trusted || err == nil || !strings.Contains(err.Error(), "different project") {
		t.Fatalf("cross-project record = trusted %t, err %v", trusted, err)
	}

	if err := os.Chmod(store.Path(), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, trusted, err := store.LoadForDigest(valid.SemanticDigest); trusted || err == nil || !strings.Contains(err.Error(), "permissions") {
		t.Fatalf("permissive record = trusted %t, err %v", trusted, err)
	}
}

func TestTrustStoreRejectsInWorktreeState(t *testing.T) {
	project := t.TempDir()
	_, err := OpenTrustStore(filepath.Join(project, ".amq", "state"), project)
	if err == nil || !strings.Contains(err.Error(), "outside") {
		t.Fatalf("OpenTrustStore error = %v, want outside-worktree refusal", err)
	}
	alias := filepath.Join(t.TempDir(), "state-alias")
	if err := os.Symlink(project, alias); err != nil {
		t.Fatal(err)
	}
	_, err = OpenTrustStore(filepath.Join(alias, ".amq", "state"), project)
	if err == nil || !strings.Contains(err.Error(), "outside") {
		t.Fatalf("aliased OpenTrustStore error = %v, want outside-worktree refusal", err)
	}
}

func TestTrustLoadRejectsSymlinkRecord(t *testing.T) {
	store, _ := trustFixture(t)
	if err := os.MkdirAll(filepath.Dir(store.Path()), 0o700); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "trust.json")
	data := `{"version":1,"project_identity":"x","semantic_digest":"` + testDigest('f') + `"}`
	if err := os.WriteFile(outside, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, store.Path()); err != nil {
		t.Fatal(err)
	}
	if _, trusted, err := store.LoadForDigest(testDigest('f')); trusted || err == nil {
		t.Fatalf("symlink record = trusted %t, err %v", trusted, err)
	}
}

// Issue #1020: a fresh machine keeps launch trust under ~/.amq/state, and a
// machine with a legacy launch dir keeps trusting the plans granted there.
func TestDefaultLaunchStateDirPrefersLegacyLaunchElseAMQHome(t *testing.T) {
	base := t.TempDir()
	home := filepath.Join(base, "home")
	xdg := filepath.Join(base, "xdg")
	project := filepath.Join(base, "project")
	for _, dir := range []string{home, project} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_STATE_HOME", xdg)
	grant := TrustRecord{SemanticDigest: testDigest('a')}

	fresh, err := DefaultLaunchStateDir()
	if err != nil {
		t.Fatal(err)
	}
	store, err := OpenTrustStore(fresh, project)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Replace(grant); err != nil {
		t.Fatal(err)
	}
	wantPrefix, err := filepath.EvalSymlinks(filepath.Join(home, ".amq", "state", "launch"))
	if err != nil {
		t.Fatalf("fresh trust is not under ~/.amq/state/launch: %v (path %s)", err, store.Path())
	}
	if !strings.HasPrefix(store.Path(), wantPrefix+string(filepath.Separator)) {
		t.Fatalf("fresh trust path = %s, want under %s", store.Path(), wantPrefix)
	}

	legacyStore, err := OpenTrustStore(filepath.Join(xdg, "amq"), project)
	if err != nil {
		t.Fatal(err)
	}
	if err := legacyStore.Replace(grant); err != nil {
		t.Fatal(err)
	}
	legacy, err := DefaultLaunchStateDir()
	if err != nil {
		t.Fatal(err)
	}
	store, err = OpenTrustStore(legacy, project)
	if err != nil {
		t.Fatal(err)
	}
	if store.Path() != legacyStore.Path() {
		t.Fatalf("trust path with a legacy launch dir = %s, want %s", store.Path(), legacyStore.Path())
	}
	if _, trusted, err := store.LoadForDigest(grant.SemanticDigest); err != nil || !trusted {
		t.Fatalf("legacy grant: trusted %t, err %v", trusted, err)
	}
}

// Review of #1049: with a legacy store, Replace must not fail because HOME
// is a file (the HOME=/dev/null sandbox pattern), as it did not before.
func TestReplaceInLegacyStoreIgnoresUnusableHome(t *testing.T) {
	base := t.TempDir()
	project := filepath.Join(base, "project")
	if err := os.Mkdir(project, 0o700); err != nil {
		t.Fatal(err)
	}
	homeFile := filepath.Join(base, "home-file")
	if err := os.WriteFile(homeFile, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", homeFile)
	t.Setenv("USERPROFILE", homeFile)
	store, err := OpenTrustStore(filepath.Join(base, "xdg", "amq"), project)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Replace(TrustRecord{SemanticDigest: testDigest('a')}); err != nil {
		t.Fatalf("Replace in a legacy store with HOME a file: %v", err)
	}
}

// rebootDevices makes every physical identity launch persists read as it
// does after a macOS reboot: the same file IDs on renumbered devices.
func rebootDevices(t *testing.T) {
	t.Helper()
	tree, info, file := stableTreeIdentity, stableTreeIdentityInfo, stableFileIdentityInfo
	t.Cleanup(func() { stableTreeIdentity, stableTreeIdentityInfo, stableFileIdentityInfo = tree, info, file })
	stableTreeIdentity = func(path string) (string, error) { token, err := tree(path); return renumberedDevice(token), err }
	stableTreeIdentityInfo = func(i os.FileInfo) (string, error) { token, err := info(i); return renumberedDevice(token), err }
	stableFileIdentityInfo = func(i os.FileInfo) (string, error) { token, err := file(i); return renumberedDevice(token), err }
}

// Field regression (2026-11-09): after a macOS update reboot the project
// kept its path and inode but got another st_dev, and launch asked for trust
// again because the trust folder is named by the project identity.
func TestTrustRecordSurvivesReboot(t *testing.T) {
	store, project := trustFixture(t)
	record := TrustRecord{SemanticDigest: testDigest('a')}
	if err := store.Replace(record); err != nil {
		t.Fatal(err)
	}
	rebootDevices(t)
	rebooted, err := OpenTrustStore(store.stateDir, project)
	if err != nil {
		t.Fatal(err)
	}
	if _, trusted, err := rebooted.LoadForDigest(record.SemanticDigest); err != nil || !trusted {
		t.Fatalf("trust after reboot: trusted %t, err %v", trusted, err)
	}
}
