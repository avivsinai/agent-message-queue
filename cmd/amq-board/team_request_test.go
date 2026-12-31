package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/exitcode"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

func TestTeamRequesterUsesThePinnedSessionRoute(t *testing.T) {
	base := filepath.Join(t.TempDir(), "base")
	root := filepath.Join(base, "ops")
	for _, dir := range []string{base, root} {
		if err := fsq.EnsureRootDirs(dir); err != nil {
			t.Fatal(err)
		}
	}
	identity, err := fsq.StableTreeIdentity(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("AM_ME", "coordinator")
	t.Setenv("AM_SESSION", "ops")
	t.Setenv("AM_ROOT", root)
	t.Setenv("AM_ROOT_ID", identity)
	requester, err := teamRequesterFromEnv(board.Store{BaseRoot: base})
	if err != nil {
		t.Fatal(err)
	}
	if requester.Handle != "coordinator" || requester.Session != "ops" || requester.Root != root || requester.RootID != identity {
		t.Fatalf("wrong requester: %+v", requester)
	}
	t.Setenv("AM_ROOT_ID", "not-the-root")
	if _, err := teamRequesterFromEnv(board.Store{BaseRoot: base}); err == nil {
		t.Fatal("a mismatched root identity was accepted")
	}
}

func TestTeamNewAgentRequestSavesPlanAndReusesIt(t *testing.T) {
	fixture := newTeamNewCommandFixture(t, "claude", "codex")
	host, err := boardHostID(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(fixture.store.Dir); err != nil {
		t.Fatal(err)
	}
	if fixture.store, err = board.NewStore(fixture.base, fixture.store.BaseRootID, host); err != nil {
		t.Fatal(err)
	}
	if err := fixture.store.Init(t.Context()); err != nil {
		t.Fatal(err)
	}
	initialized, err := fixture.store.Read()
	if err != nil {
		t.Fatal(err)
	}
	if err := fixture.store.Commit(t.Context(), board.Acquisition{ProjectID: initialized.ProjectID, Input: fixture.state.Input}); err != nil {
		t.Fatal(err)
	}
	requesterRoot := filepath.Join(fixture.base, "ops")
	if err := fsq.EnsureRootDirs(requesterRoot); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AM_ROOT", requesterRoot)
	t.Setenv("AM_BASE_ROOT", fixture.base)
	t.Setenv("AM_SESSION", "ops")
	t.Setenv("AM_ME", "coordinator")
	for name, path := range map[string]string{"AM_ROOT_ID": requesterRoot, "AM_BASE_ROOT_ID": fixture.base} {
		identity, err := fsq.StableTreeIdentity(path)
		if err != nil {
			t.Fatal(err)
		}
		t.Setenv(name, identity)
	}
	t.Chdir(filepath.Dir(fixture.base))
	// The board of the fixture is up to date, so the sync before the plan is a
	// stub.
	request := func() (int, string, string) {
		hooks := quietTeamNewHooks(t)
		hooks.now = time.Now
		var stdout bytes.Buffer
		options := teamNewOptions{repo: "alpha", name: "alpha", mission: "Read the code.", coders: -1, request: true,
			explicit: map[string]bool{"request": true, "repo": true, "name": true, "mission": true}, agentNotice: "Agent request: no trust token."}
		var err error
		_, stderr := captureTestOutput(t, func() {
			err = runTeamNewWithHooks(options, strings.NewReader(""), &stdout, resolveTeamNewPreviewContext(true), hooks)
		})
		if err != nil {
			return exitcode.GetExitCode(err), stdout.String(), stderr + err.Error()
		}
		return 0, stdout.String(), stderr
	}
	code, stdout, stderr := request()
	if code != 0 || !strings.Contains(stdout, "Team: alpha\n") || !strings.Contains(stdout, "Team request A-") ||
		!strings.Contains(stdout, " saved; expires ") || !strings.Contains(stdout, "No team was created.") || strings.Contains(stdout, "Trust token:") {
		t.Fatalf("request: exit %d\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
	}
	actionID := strings.Fields(strings.Split(stdout, "Team request ")[1])[0]
	record, found, err := fixture.store.ReadOwnerAction(actionID)
	if err != nil || !found || record.TeamRequest == nil || record.Terminal || record.State != board.OwnerActionPending {
		t.Fatalf("saved request: %+v found=%v err=%v", record, found, err)
	}
	if record.TeamRequest.Requester.Handle != "coordinator" || record.TeamRequest.Requester.Session != "ops" ||
		record.TeamRequest.Request.Name != "alpha" || record.TeamRequest.Request.Mission != "Read the code." ||
		!strings.HasPrefix(record.TeamRequest.PlanDigest, "sha256:") || time.Until(record.TeamRequest.ExpiresAt) > thread.DefaultObligationMaxAge+time.Hour {
		t.Fatalf("request metadata: %+v", record.TeamRequest)
	}
	var plan teamCreatePlan
	if err := json.Unmarshal(record.Payload, &plan); err != nil || plan.Request.Name != "alpha" || plan.Request.Mission != "" || plan.Repository.Name != "alpha" {
		t.Fatalf("private plan: %+v err=%v", plan, err)
	}
	if record.TeamRequest.TrustToken == "" || plan.TrustToken != record.TeamRequest.TrustToken {
		t.Fatalf("agent request lost its private trust token: request=%q plan=%q", record.TeamRequest.TrustToken, plan.TrustToken)
	}
	if strings.Contains(stdout, record.TeamRequest.TrustToken) || strings.Contains(stderr, record.TeamRequest.TrustToken) {
		t.Fatal("the private request trust token reached agent-facing output")
	}
	if _, err := os.Stat(filepath.Join(fixture.base, "alpha")); !os.IsNotExist(err) {
		t.Fatalf("request created a team session: %v", err)
	}
	code, repeated, stderr := request()
	if code != 0 || !strings.Contains(repeated, "Team request "+actionID+" already open; expires ") {
		t.Fatalf("repeat: exit %d\nstdout:\n%s\nstderr:\n%s", code, repeated, stderr)
	}
	entries, err := os.ReadDir(filepath.Join(fixture.store.Dir, "owner-actions"))
	if err != nil || len(entries) != 1 {
		t.Fatalf("repeat made another request: entries=%v err=%v", entries, err)
	}
	t.Setenv("AM_ME", "other")
	code, stdout, _ = runTeamCaptured(t, "new", "--withdraw", actionID)
	if code != exitActionRequired || stdout != "" {
		t.Fatalf("another requester withdrew the request: exit %d stdout=%q", code, stdout)
	}
	t.Setenv("AM_ME", "coordinator")
	code, stdout, stderr = runTeamCaptured(t, "new", "--withdraw", actionID)
	if code != 0 || !strings.Contains(stdout, "Team request "+actionID+" withdrawn. No team was created.") {
		t.Fatalf("withdraw: exit %d stdout=%q stderr=%q", code, stdout, stderr)
	}
	code, stdout, _ = runTeamCaptured(t, "new", "--withdraw", actionID)
	if code != 0 || !strings.Contains(stdout, "Team request "+actionID+" already withdrawn.") {
		t.Fatalf("repeat withdrawal: exit %d stdout=%q", code, stdout)
	}
	code, stdout, _ = request()
	if code != 0 || !strings.Contains(stdout, " saved; expires ") || strings.Contains(stdout, "Team request "+actionID+" saved") {
		t.Fatalf("new request after withdrawal: exit %d stdout=%q", code, stdout)
	}
	code, stdout, _ = runTeamCaptured(t, "new", "--request", "--plan", "--repo=alpha")
	if code != exitUsage || stdout != "" {
		t.Fatalf("request/plan combination: exit %d stdout=%q", code, stdout)
	}
}
