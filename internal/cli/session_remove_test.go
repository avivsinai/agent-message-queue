//go:build darwin || linux

package cli

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/agentidentity"
	"github.com/avivsinai/agent-message-queue/internal/config"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/harnessidentity"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/presence"
	"github.com/avivsinai/agent-message-queue/internal/sessionguard"
	"github.com/avivsinai/agent-message-queue/internal/team"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

type sessionRemoveTestFixture struct {
	base    string
	root    string
	project string
}

func newSessionRemoveTestFixture(t *testing.T, name string, agents ...string) sessionRemoveTestFixture {
	t.Helper()
	project := isolateSessionProject(t)
	for _, name := range append(sessionguard.AgentSessionMarkers(), envMe, envRoot, envBaseRoot, envSession, envRootID, envBaseRootID, envGlobalRoot) {
		setOptionalEnv(t, name, "", false)
	}
	t.Chdir(project)
	base := filepath.Join(project, defaultCoopRoot)
	writeProjectAmqrc(t, project)
	if err := fsq.EnsureRootDirs(base); err != nil {
		t.Fatal(err)
	}
	if err := config.WriteConfig(filepath.Join(base, "meta", "config.json"), config.Config{Version: format.CurrentVersion, Agents: agents}, false); err != nil {
		t.Fatal(err)
	}
	out, err := captureEnvStdout(t, func() error {
		return runSessionCreate([]string{"--root", base, "--json", name})
	})
	if err != nil {
		t.Fatalf("create session: %v (%s)", err, out)
	}
	var created sessionCreateResult
	if err := json.Unmarshal([]byte(out), &created); err != nil {
		t.Fatal(err)
	}
	configureSendTestRoot(t, created.Path, agents...)
	return sessionRemoveTestFixture{base: base, root: created.Path, project: project}
}

func deadSessionRemoveSeatHolder(t *testing.T) launch.HolderIdentity {
	t.Helper()
	holder := deadSeatHolderForTest(t)
	self, err := launch.HolderOf(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	holder.ProcessStart = self.ProcessStart
	if state, reason := launch.InspectHolder(holder); state != launch.LeaseStale {
		t.Fatalf("dead seat holder state = %s (%s)", state, reason)
	}
	return holder
}

func (f sessionRemoveTestFixture) publishExitedSeat(t *testing.T, handle, provider string) {
	t.Helper()
	holder := deadSessionRemoveSeatHolder(t)
	start, err := launch.ProcessStartUnix(holder)
	if err != nil {
		t.Fatal(err)
	}
	rootID, baseID := treeIdentityTokens(f.root, f.base)
	if err := harnessidentity.ExecPublish(harnessidentity.ExecRecord{
		Harness: provider, Holder: holder, StartUnix: start,
		Root: f.root, BaseRoot: f.base, Session: filepath.Base(f.root), Me: handle,
		RootID: rootID, BaseRootID: baseID,
	}); err != nil {
		t.Fatal(err)
	}
}

func (f sessionRemoveTestFixture) publishSeatIdentity(t *testing.T, handle, provider string) {
	t.Helper()
	identity, err := fsq.SnapshotDeliveryRoot(f.root)
	if err != nil {
		t.Fatal(err)
	}
	root, err := fsq.OpenDeliveryRoot(f.root, identity)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	if err := agentidentity.Publish(root, agentidentity.New(handle, provider, "", time.Now())); err != nil {
		t.Fatal(err)
	}
}

func (f sessionRemoveTestFixture) declareTeam(t *testing.T) {
	t.Helper()
	record, err := team.NewRecord(team.Record{
		Schema: team.SchemaVersion, Name: filepath.Base(f.root), Repo: f.project,
		Session: filepath.Base(f.root), State: "open", Origin: team.OriginDeclared,
		Lead:       team.Seat{Handle: "alpha", Program: "claude", Worktree: f.project},
		Coders:     []team.Seat{{Handle: "beta", Program: "codex", Model: "gpt", Worktree: f.project}},
		CreatedUTC: time.Now().UTC().Format(time.RFC3339),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := team.EnsureRecord(f.base, record); err != nil {
		t.Fatal(err)
	}
}

func callSessionRemove(args ...string) (string, error) {
	old := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		return "", err
	}
	os.Stdout = w
	runErr := runSession(append([]string{"remove"}, args...))
	os.Stdout = old
	_ = w.Close()
	data, readErr := io.ReadAll(r)
	_ = r.Close()
	return string(data), errors.Join(runErr, readErr)
}

type sessionRemoveTestResult struct {
	Schema           string `json:"schema"`
	Outcome          string `json:"outcome"`
	ArchivePath      string `json:"archive_path"`
	TeamRecord       string `json:"team_record"`
	UserUnread       int    `json:"user_unread"`
	LateUnread       int    `json:"late_unread"`
	LateOpenRequests int    `json:"late_open_requests"`
	Seats            []struct {
		Handle    string `json:"handle"`
		State     string `json:"state"`
		WakeState string `json:"wake_state"`
	} `json:"seats"`
	Withdrawals []struct {
		OpenerIDs []string `json:"opener_ids"`
		MessageID string   `json:"message_id"`
	} `json:"withdrawals"`
}

func decodeSessionRemoveResult(t *testing.T, raw string) sessionRemoveTestResult {
	t.Helper()
	var result sessionRemoveTestResult
	if err := json.Unmarshal([]byte(raw), &result); err != nil {
		t.Fatalf("decode session remove output: %v (%s)", err, raw)
	}
	return result
}

func TestSessionRemoveArchivesStoppedTeamAndWithdrawsRequests(t *testing.T) {
	fixture := newSessionRemoveTestFixture(t, "demo", "alpha", "beta")
	fixture.publishExitedSeat(t, "alpha", launch.ClaudeProvider)
	fixture.publishExitedSeat(t, "beta", launch.CodexProvider)
	fixture.declareTeam(t)
	question := runSendJSONForTest(t, "--root", fixture.root, "--me", "alpha", "--to", "user",
		"--kind", "question", "--thread", "p2p/alpha__user", "--subject", "Owner decision", "--body", "Choose", "--json")
	todo := runSendJSONForTest(t, "--root", fixture.root, "--me", "alpha", "--to", "beta",
		"--kind", "todo", "--thread", "p2p/alpha__beta", "--subject", "Peer work", "--body", "Work", "--json")
	if _, err := captureEnvStdout(t, func() error {
		return runDrain([]string{"--root", fixture.root, "--me", "beta", "--json"})
	}); err != nil {
		t.Fatal(err)
	}

	out, err := callSessionRemove("--root", fixture.base, "--json", "demo")
	if err != nil {
		t.Fatalf("session remove: %v (%s)", err, out)
	}
	result := decodeSessionRemoveResult(t, out)
	if result.Schema != "amq/session-remove/v1" || result.Outcome != "removed" || result.TeamRecord != "closed" {
		t.Fatalf("remove result = %+v", result)
	}
	if len(result.Seats) != 2 || len(result.Withdrawals) != 2 {
		t.Fatalf("seats/withdrawals = %+v/%+v", result.Seats, result.Withdrawals)
	}
	if _, err := os.Stat(fixture.root); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("active session still exists: %v", err)
	}
	for _, id := range []string{question["id"].(string), todo["id"].(string)} {
		matches, err := filepath.Glob(filepath.Join(result.ArchivePath, "agents", "*", "*", "*", id+".md"))
		if err != nil || len(matches) == 0 {
			t.Fatalf("message %s not preserved in archive: %v", id, err)
		}
	}
	_, reduced, err := thread.ScanObligations([]thread.ScanRoot{{Session: "demo", Root: result.ArchivePath}}, time.Time{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, obligation := range reduced.Obligations {
		if obligation.Open() {
			t.Errorf("request remains open: %+v", obligation)
		}
	}
	record, err := team.ReadRecord(fixture.base, "demo")
	if err != nil || record.State != "closed" {
		t.Fatalf("team record = %+v, %v", record, err)
	}
}

func TestSessionRemoveWithdrawsRequestsOlderThanDefaultWindow(t *testing.T) {
	fixture := newSessionRemoveTestFixture(t, "demo", "alpha")
	fixture.publishExitedSeat(t, "alpha", launch.ClaudeProvider)
	created := time.Now().UTC().Add(-30 * 24 * time.Hour)
	id, err := format.NewMessageID(created)
	if err != nil {
		t.Fatal(err)
	}
	opener := testOpener{id: id, from: "alpha", to: "user", kind: format.KindQuestion, subject: "Old decision", created: created.Format(time.RFC3339Nano)}
	writeSettleTestOpener(t, fixture.root, opener, "p2p/alpha__user")
	out, err := callSessionRemove("--root", fixture.base, "--json", "demo")
	if err != nil {
		t.Fatalf("old request removal: %v (%s)", err, out)
	}
	result := decodeSessionRemoveResult(t, out)
	if len(result.Withdrawals) != 1 || len(result.Withdrawals[0].OpenerIDs) != 1 || result.Withdrawals[0].OpenerIDs[0] != opener.id {
		t.Fatalf("old request withdrawal = %+v", result.Withdrawals)
	}
	_, reduced, err := thread.ScanObligations([]thread.ScanRoot{{Session: "demo", Root: result.ArchivePath}}, time.Time{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, obligation := range reduced.Obligations {
		if obligation.Open() {
			t.Errorf("old request remains open: %+v", obligation)
		}
	}
}

func TestSessionRemoveReleasedReaderClosesCurrentAndOldRequests(t *testing.T) {
	releasedAMQ := buildReleasedSessionRemoveAMQ(t)
	for _, tc := range []struct {
		name string
		old  bool
	}{
		{name: "current request"},
		{name: "request older than default window", old: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			agents := []string{"alpha"}
			if !tc.old {
				agents = append(agents, "beta")
			}
			fixture := newSessionRemoveTestFixture(t, "demo", agents...)
			fixture.publishExitedSeat(t, "alpha", launch.ClaudeProvider)
			var openerIDs []string
			if tc.old {
				created := time.Now().UTC().Add(-30 * 24 * time.Hour)
				id, err := format.NewMessageID(created)
				if err != nil {
					t.Fatal(err)
				}
				openerIDs = []string{id}
				writeSettleTestOpener(t, fixture.root, testOpener{
					id: id, from: "alpha", to: "user", kind: format.KindQuestion,
					subject: "Old decision", created: created.Format(time.RFC3339Nano),
				}, "p2p/alpha__user")
			} else {
				question := runSendJSONForTest(t, "--root", fixture.root, "--me", "alpha", "--to", "user",
					"--kind", "question", "--thread", "p2p/alpha__user", "--subject", "Owner decision", "--body", "Choose", "--json")
				openerIDs = []string{question["id"].(string)}
				fixture.publishExitedSeat(t, "beta", launch.CodexProvider)
				todo := runSendJSONForTest(t, "--root", fixture.root, "--me", "alpha", "--to", "beta",
					"--kind", "todo", "--thread", "p2p/alpha__beta", "--subject", "Peer work", "--body", "Work", "--json")
				openerIDs = append(openerIDs, todo["id"].(string))
				if _, err := captureEnvStdout(t, func() error {
					return runDrain([]string{"--root", fixture.root, "--me", "beta", "--json"})
				}); err != nil {
					t.Fatal(err)
				}
			}
			out, err := callSessionRemove("--root", fixture.base, "--json", "demo")
			if err != nil {
				t.Fatalf("session remove: %v (%s)", err, out)
			}
			archive := decodeSessionRemoveResult(t, out).ArchivePath
			command := exec.Command(releasedAMQ, "thread", "open", "--root", archive, "--me", "user", "--max-age", "0", "--json")
			command.Env = append(os.Environ(), "AMQ_NO_UPDATE_CHECK=1")
			raw, err := command.CombinedOutput()
			if err != nil {
				t.Fatalf("released thread open: %v (%s)", err, raw)
			}
			var opened threadOpenResult
			if err := json.Unmarshal(raw, &opened); err != nil {
				t.Fatalf("released thread open JSON: %v (%s)", err, raw)
			}
			if len(opened.Obligations) != 0 || len(opened.Coverage.Skipped) != 0 || len(opened.Coverage.UnresolvedLineage) != 0 || len(opened.Coverage.Ambiguous) != 0 {
				t.Fatalf("released reader did not cleanly close the archive: %+v", opened)
			}
			closed := map[string]bool{}
			for _, outcome := range opened.Coverage.ActionOutcomes {
				closed[outcome.OpenerID] = outcome.State == "closed"
			}
			for _, id := range openerIDs {
				if !closed[id] {
					t.Fatalf("released reader has no closed outcome for %s: %+v", id, opened.Coverage.ActionOutcomes)
				}
			}
		})
	}
}

func buildReleasedSessionRemoveAMQ(t *testing.T) string {
	t.Helper()
	repo, err := cliTestRepoRoot()
	if err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(t.TempDir(), "v0.290.0")
	if err := os.Mkdir(source, 0o700); err != nil {
		t.Fatal(err)
	}
	command := exec.Command("bash", "-o", "pipefail", "-c", `git -C "$1" archive v0.290.0 | tar -x -C "$2"`, "bash", repo, source)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("check out released reader: %v (%s)", err, output)
	}
	binary := filepath.Join(t.TempDir(), "amq-v0.290.0")
	buildTestAMQ(t, source, binary)
	return binary
}

func TestSessionRemoveSeatEvidenceStates(t *testing.T) {
	for _, tc := range []struct {
		name       string
		background bool
	}{
		{name: "running presence refuses"},
		{name: "background presence refuses", background: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := newSessionRemoveTestFixture(t, "demo", "alpha")
			state := "running"
			if tc.background {
				state = "idle"
			}
			if _, err := presence.SetHookActivity(fixture.root, "alpha", state, "session", &tc.background, true); err != nil {
				t.Fatal(err)
			}
			out, err := callSessionRemove("--root", fixture.base, "--json", "demo")
			if GetExitCode(err) != ExitActionRequired || !strings.Contains(err.Error(), "presence") {
				t.Fatalf("presence refusal = %v (%s)", err, out)
			}
			assertSessionRemoveRefusalUnchanged(t, fixture)
		})
	}
	// A harness killed before its Stop hook can leave running activity forever.
	t.Run("stale exec record overrides running presence", func(t *testing.T) {
		fixture := newSessionRemoveTestFixture(t, "demo", "alpha")
		fixture.publishExitedSeat(t, "alpha", launch.ClaudeProvider)
		if _, err := presence.SetHookActivity(fixture.root, "alpha", "running", "session", nil, true); err != nil {
			t.Fatal(err)
		}
		out, err := callSessionRemove("--root", fixture.base, "--json", "demo")
		if err != nil {
			t.Fatalf("exited seat with stale running presence: %v (%s)", err, out)
		}
		result := decodeSessionRemoveResult(t, out)
		if result.Outcome != "removed" || len(result.Seats) != 1 || result.Seats[0].State != "already_exited" {
			t.Fatalf("exited seat with stale running presence = %+v", result)
		}
	})
	t.Run("old running presence without exec record has no record", func(t *testing.T) {
		fixture := newSessionRemoveTestFixture(t, "demo", "alpha")
		activity, err := presence.SetHookActivity(fixture.root, "alpha", "running", "session", nil, true)
		if err != nil {
			t.Fatal(err)
		}
		activity.HookActivity.ObservedAt = time.Now().UTC().Add(-time.Hour).Format(time.RFC3339Nano)
		if err := presence.Write(fixture.root, activity); err != nil {
			t.Fatal(err)
		}
		out, err := callSessionRemove("--root", fixture.base, "--json", "demo")
		if err != nil {
			t.Fatalf("old running presence: %v (%s)", err, out)
		}
		result := decodeSessionRemoveResult(t, out)
		if result.Outcome != "removed" || len(result.Seats) != 1 || result.Seats[0].State != "no_record" {
			t.Fatalf("old running presence = %+v", result)
		}
	})
	t.Run("unverified exec process refuses", func(t *testing.T) {
		fixture := newSessionRemoveTestFixture(t, "demo", "alpha")
		holder, exit := startCloseStopSeat(t)
		defer exit()
		start, err := launch.ProcessStartUnix(holder)
		if err != nil {
			t.Fatal(err)
		}
		holder.BootID = "incomparable-boot-id"
		rootID, baseID := treeIdentityTokens(fixture.root, fixture.base)
		if err := harnessidentity.ExecPublish(harnessidentity.ExecRecord{
			Harness: launch.ClaudeProvider, Holder: holder, StartUnix: start,
			Root: fixture.root, BaseRoot: fixture.base, Session: "demo", Me: "alpha", RootID: rootID, BaseRootID: baseID,
		}); err != nil {
			t.Fatal(err)
		}
		out, err := callSessionRemove("--root", fixture.base, "--json", "demo")
		if GetExitCode(err) != ExitActionRequired || !strings.Contains(err.Error(), "not verified") {
			t.Fatalf("unverified process refusal = %v (%s)", err, out)
		}
		assertSessionRemoveRefusalUnchanged(t, fixture)
	})
	t.Run("never started declared seat has no record", func(t *testing.T) {
		fixture := newSessionRemoveTestFixture(t, "demo", "alpha")
		out, err := callSessionRemove("--root", fixture.base, "--json", "demo")
		if err != nil {
			t.Fatalf("never-started seat: %v (%s)", err, out)
		}
		result := decodeSessionRemoveResult(t, out)
		if result.Outcome != "removed" || len(result.Seats) != 1 || result.Seats[0].State != "no_record" {
			t.Fatalf("never-started result = %+v", result)
		}
	})
	t.Run("hand exited pi seat has no record", func(t *testing.T) {
		fixture := newSessionRemoveTestFixture(t, "demo", "alpha")
		fixture.publishSeatIdentity(t, "alpha", "pi")
		out, err := callSessionRemove("--root", fixture.base, "--json", "demo")
		if err != nil {
			t.Fatalf("hand-exited Pi seat: %v (%s)", err, out)
		}
		result := decodeSessionRemoveResult(t, out)
		if result.Outcome != "removed" || len(result.Seats) != 1 || result.Seats[0].State != "no_record" {
			t.Fatalf("hand-exited Pi result = %+v", result)
		}
	})
}

func TestSessionRemoveReportsDeliveryDuringArchive(t *testing.T) {
	fixture := newSessionRemoveTestFixture(t, "demo", "alpha")
	fixture.publishExitedSeat(t, "alpha", launch.ClaudeProvider)
	previous := beforeSessionRemoveArchive
	beforeSessionRemoveArchive = func() {
		for _, args := range [][]string{
			{"--root", fixture.root, "--me", "alpha", "--to", "alpha", "--kind", "status", "--notify", "passive", "--body", "late seat note", "--allow-self", "--json"},
			{"--root", fixture.root, "--me", "alpha", "--to", "user", "--kind", "question", "--body", "late owner question", "--json"},
		} {
			if _, err := captureEnvStdout(t, func() error { return runSend(args) }); err != nil {
				t.Error(err)
			}
		}
	}
	t.Cleanup(func() { beforeSessionRemoveArchive = previous })
	out, err := callSessionRemove("--root", fixture.base, "--json", "demo")
	if GetExitCode(err) != ExitActionRequired {
		t.Fatalf("late delivery = %v (%s)", err, out)
	}
	result := decodeSessionRemoveResult(t, out)
	if result.Outcome != "archived" || result.ArchivePath == "" || result.LateUnread != 2 || result.LateOpenRequests != 1 {
		t.Fatalf("late delivery result = %+v", result)
	}
	if _, err := os.Stat(result.ArchivePath); err != nil {
		t.Fatalf("archive was not preserved: %v", err)
	}
	if !strings.Contains(err.Error(), result.ArchivePath) || !strings.Contains(err.Error(), "2") || !strings.Contains(err.Error(), "1") {
		t.Fatalf("late delivery remedy lacks counts or archive: %v", err)
	}
}

func TestSessionRemoveDryRunDoesNotMutate(t *testing.T) {
	fixture := newSessionRemoveTestFixture(t, "demo", "alpha", "beta")
	fixture.publishExitedSeat(t, "alpha", launch.ClaudeProvider)
	fixture.publishExitedSeat(t, "beta", launch.CodexProvider)
	fixture.declareTeam(t)
	runSendJSONForTest(t, "--root", fixture.root, "--me", "alpha", "--to", "user", "--kind", "question", "--body", "keep open", "--json")
	out, err := callSessionRemove("demo", "--root", fixture.base, "--dry-run", "--json")
	if err != nil {
		t.Fatalf("dry-run: %v (%s)", err, out)
	}
	result := decodeSessionRemoveResult(t, out)
	if result.Outcome != "would_remove" || result.ArchivePath == "" || result.TeamRecord != "would_close" || len(result.Withdrawals) != 1 || result.Withdrawals[0].MessageID != "" {
		t.Fatalf("dry-run result = %+v", result)
	}
	assertSessionRemoveRefusalUnchanged(t, fixture)
	if _, err := os.Stat(result.ArchivePath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("dry-run created archive: %v", err)
	}
	record, err := team.ReadRecord(fixture.base, "demo")
	if err != nil || record.State != "open" {
		t.Fatalf("dry-run changed team record = %+v, %v", record, err)
	}
	plan, err := planSessionRemoveRequests(fixture.root, "demo")
	if err != nil || plan.count != 1 {
		t.Fatalf("dry-run changed open requests = %+v, %v", plan, err)
	}
}

func assertSessionRemoveRefusalUnchanged(t *testing.T, fixture sessionRemoveTestFixture) {
	t.Helper()
	if _, err := os.Stat(fixture.root); err != nil {
		t.Fatalf("refusal moved the active root: %v", err)
	}
	matches, err := filepath.Glob(filepath.Join(fixture.root, "agents", "*", "*", "*", "*.md"))
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range matches {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(raw), thread.SettledThrough) {
			t.Fatalf("refusal wrote a withdrawal marker: %s", path)
		}
	}
}

func TestSessionRemoveRefusesUnsafeState(t *testing.T) {
	t.Run("unread seat mail", func(t *testing.T) {
		fixture := newSessionRemoveTestFixture(t, "demo", "alpha", "beta")
		runSendJSONForTest(t, "--root", fixture.root, "--me", "beta", "--to", "alpha", "--kind", "todo", "--body", "wait", "--json")
		out, err := callSessionRemove("--root", fixture.base, "--json", "demo")
		if GetExitCode(err) != ExitActionRequired || !strings.Contains(err.Error(), "unread") {
			t.Fatalf("unread refusal = %v (%s)", err, out)
		}
		assertSessionRemoveRefusalUnchanged(t, fixture)
	})
	t.Run("managed launch", func(t *testing.T) {
		fixture := newSessionRemoveTestFixture(t, "demo", "alpha")
		identity, err := fsq.SnapshotDeliveryRoot(fixture.root)
		if err != nil {
			t.Fatal(err)
		}
		root, err := fsq.OpenDeliveryRoot(fixture.root, identity)
		if err != nil {
			t.Fatal(err)
		}
		lease, err := launch.AcquireLease(root, "")
		if err != nil {
			t.Fatal(err)
		}
		binding := launch.BindingRecord{Version: 1, Backend: launch.LauncherTMux, HostIdentity: "host", InstanceIdentity: "instance", Profile: "tmux", LaunchNonce: "019c5a10-75d8-7eef-8db7-5ee77f70eaa5", Resources: launch.ResourceIdentitySet{Version: 1, Resources: []launch.ResourceIdentity{{Agent: "alpha", OpaqueID: "tmux:v1:pane:%1"}}}}
		if err := launch.WriteBinding(root, lease, binding); err != nil {
			t.Fatal(err)
		}
		if err := lease.Release(); err != nil {
			t.Fatal(err)
		}
		_ = root.Close()
		out, err := callSessionRemove("--root", fixture.base, "--json", "demo")
		if GetExitCode(err) != ExitActionRequired || !strings.Contains(err.Error(), "amq launch close --session demo") {
			t.Fatalf("managed refusal = %v (%s)", err, out)
		}
		assertSessionRemoveRefusalUnchanged(t, fixture)
	})
	t.Run("agent caller", func(t *testing.T) {
		fixture := newSessionRemoveTestFixture(t, "demo", "alpha")
		t.Setenv(envMe, "alpha")
		t.Setenv("AMQ_MANAGED_SESSION", "1")
		out, err := callSessionRemove("--root", fixture.base, "--json", "demo")
		if GetExitCode(err) != ExitContextMismatch {
			t.Fatalf("agent refusal = %v (%s)", err, out)
		}
		assertSessionRemoveRefusalUnchanged(t, fixture)
	})
	t.Run("cross session request", func(t *testing.T) {
		fixture := newSessionRemoveTestFixture(t, "demo", "alpha")
		if _, err := provisionCoopSession(fixture.base, "other", []string{"bob"}, "", ""); err != nil {
			t.Fatal(err)
		}
		configureSendTestRoot(t, filepath.Join(fixture.base, "other"), "bob")
		runSendJSONForTest(t, "--root", fixture.base, "--from-session", "demo", "--me", "alpha", "--session", "other", "--to", "bob", "--kind", "question", "--body", "wait", "--json")
		out, err := callSessionRemove("--root", fixture.base, "--json", "demo")
		if GetExitCode(err) != ExitActionRequired || !strings.Contains(err.Error(), "cross-session") {
			t.Fatalf("cross-session refusal = %v (%s)", err, out)
		}
		assertSessionRemoveRefusalUnchanged(t, fixture)
	})
}

func TestSessionRemoveRetriesAfterArchiveFailure(t *testing.T) {
	fixture := newSessionRemoveTestFixture(t, "demo", "alpha", "beta")
	fixture.publishExitedSeat(t, "alpha", launch.ClaudeProvider)
	fixture.publishExitedSeat(t, "beta", launch.CodexProvider)
	runSendJSONForTest(t, "--root", fixture.root, "--me", "alpha", "--to", "beta", "--kind", "todo", "--body", "work", "--json")
	if _, err := captureEnvStdout(t, func() error {
		return runDrain([]string{"--root", fixture.root, "--me", "beta", "--json"})
	}); err != nil {
		t.Fatal(err)
	}
	blocked := filepath.Join(fixture.base, "meta", "session-archive")
	if err := os.WriteFile(blocked, []byte("preserve"), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := callSessionRemove("--root", fixture.base, "--json", "demo")
	if GetExitCode(err) != ExitActionRequired {
		t.Fatalf("archive failure = %v (%s)", err, out)
	}
	if _, err := os.Stat(fixture.root); err != nil {
		t.Fatalf("archive failure moved active root: %v", err)
	}
	entries, err := os.ReadDir(fsq.AgentInboxNew(fixture.root, "beta"))
	if err != nil || len(entries) == 0 {
		t.Fatalf("withdrawal was not staged for retry: %v", err)
	}
	if err := os.Remove(blocked); err != nil {
		t.Fatal(err)
	}
	out, err = callSessionRemove("--root", fixture.base, "--json", "demo")
	if err != nil {
		t.Fatalf("retry with own withdrawal markers: %v (%s)", err, out)
	}
	if result := decodeSessionRemoveResult(t, out); result.Outcome != "removed" {
		t.Fatalf("retry result = %+v", result)
	}
}

func TestSessionRemoveStopsIdlePi(t *testing.T) {
	fixture := newSessionRemoveTestFixture(t, "demo", "alpha")
	fixture.publishSeatIdentity(t, "alpha", "pi")
	holder, exit := startCloseStopSeat(t)
	sessionID, err := getWakeProcessSID(holder.PID)
	if err != nil {
		t.Fatal(err)
	}
	owner := wakeOwner{PID: holder.PID, ProcessStart: holder.ProcessStart, BootID: holder.BootID, SessionID: sessionID}
	writeOwnerBoundWakeForTest(t, fixture.root, "alpha", "0123456789abcdef0123456789abcdef", owner, 61616)
	writePiBridgeLiveness(t, fixture.root, "alpha", holder.PID)
	asked := 0
	stubStopPiSeat(t, func(string) string {
		asked++
		exit()
		return ""
	})

	out, err := callSessionRemove("--root", fixture.base, "--dry-run", "--json", "demo")
	if err != nil {
		t.Fatalf("pi dry-run: %v (%s)", err, out)
	}
	preview := decodeSessionRemoveResult(t, out)
	if preview.Seats[0].State != "would_stop" || asked != 0 {
		t.Fatalf("pi preview = %+v, asked=%d", preview, asked)
	}
	out, err = callSessionRemove("--root", fixture.base, "--json", "demo")
	if err != nil {
		t.Fatalf("pi stop: %v (%s)", err, out)
	}
	result := decodeSessionRemoveResult(t, out)
	if result.Outcome != "removed" || result.Seats[0].State != "stopped" || result.Seats[0].WakeState != "recovered" || asked != 1 {
		t.Fatalf("pi result = %+v, asked=%d", result, asked)
	}
}

func TestSessionRemoveReportsDeclarationFailureAfterArchive(t *testing.T) {
	fixture := newSessionRemoveTestFixture(t, "demo", "alpha", "beta")
	fixture.declareTeam(t)
	fixture.publishSeatIdentity(t, "alpha", "pi")
	holder, exit := startCloseStopSeat(t)
	sessionID, err := getWakeProcessSID(holder.PID)
	if err != nil {
		t.Fatal(err)
	}
	owner := wakeOwner{PID: holder.PID, ProcessStart: holder.ProcessStart, BootID: holder.BootID, SessionID: sessionID}
	writeOwnerBoundWakeForTest(t, fixture.root, "alpha", "0123456789abcdef0123456789abcdef", owner, 61616)
	writePiBridgeLiveness(t, fixture.root, "alpha", holder.PID)
	stubStopPiSeat(t, func(string) string {
		exit()
		path := filepath.Join(fixture.base, "extensions", "amq-team", "teams", "demo.json")
		if err := os.WriteFile(path, []byte("{\n"), 0o600); err != nil {
			t.Errorf("damage declaration after preflight: %v", err)
		}
		return ""
	})
	out, err := callSessionRemove("--root", fixture.base, "--json", "demo")
	if GetExitCode(err) != ExitActionRequired || !strings.Contains(out, "team_record_close_failed") || !strings.Contains(out, "amq team close demo") {
		t.Fatalf("declaration failure = %v (%s)", err, out)
	}
	result := decodeSessionRemoveResult(t, out)
	if result.Outcome != "archived" {
		t.Fatalf("declaration failure outcome = %+v", result)
	}
	if _, err := os.Stat(result.ArchivePath); err != nil {
		t.Fatalf("archive was not preserved: %v", err)
	}
	if _, err := os.Stat(fixture.root); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("active root returned after archive: %v", err)
	}
}

func TestSessionRemovePartialPiStopRetry(t *testing.T) {
	fixture := newSessionRemoveTestFixture(t, "demo", "alpha", "beta")
	holders := map[string]launch.HolderIdentity{}
	exits := map[string]func(){}
	for _, handle := range []string{"alpha", "beta"} {
		fixture.publishSeatIdentity(t, handle, "pi")
		holder, exit := startCloseStopSeat(t)
		holders[handle], exits[handle] = holder, exit
		sessionID, err := getWakeProcessSID(holder.PID)
		if err != nil {
			t.Fatal(err)
		}
		owner := wakeOwner{PID: holder.PID, ProcessStart: holder.ProcessStart, BootID: holder.BootID, SessionID: sessionID}
		writeOwnerBoundWakeForTest(t, fixture.root, handle, "0123456789abcdef0123456789abcdef", owner, 61616)
		writePiBridgeLiveness(t, fixture.root, handle, holder.PID)
	}
	busy := true
	stubStopPiSeat(t, func(handle string) string {
		if handle == "beta" && busy {
			return "seat_busy_in_turn"
		}
		exits[handle]()
		return ""
	})
	out, err := callSessionRemove("--root", fixture.base, "--json", "demo")
	if GetExitCode(err) != ExitActionRequired || !strings.Contains(out, "seat_busy_in_turn") {
		t.Fatalf("partial stop = %v (%s)", err, out)
	}
	result := decodeSessionRemoveResult(t, out)
	if result.Seats[0].State != "stopped" || result.Seats[1].State != "still_running" {
		t.Fatalf("partial states = %+v", result.Seats)
	}
	if _, err := os.Stat(fixture.root); err != nil {
		t.Fatalf("partial stop archived root: %v", err)
	}
	busy = false
	out, err = callSessionRemove("--root", fixture.base, "--json", "demo")
	if err != nil {
		t.Fatalf("retry partial stop: %v (%s)", err, out)
	}
	if result := decodeSessionRemoveResult(t, out); result.Outcome != "removed" {
		t.Fatalf("retry result = %+v", result)
	}
}

func TestSessionRemoveRealProcessRefusalThenRetry(t *testing.T) {
	fixture := newSessionRemoveTestFixture(t, "demo", "alpha")
	holder, exit := startCloseStopSeat(t)
	start, err := launch.ProcessStartUnix(holder)
	if err != nil {
		t.Fatal(err)
	}
	rootID, baseID := treeIdentityTokens(fixture.root, fixture.base)
	if err := harnessidentity.ExecPublish(harnessidentity.ExecRecord{
		Harness: launch.ClaudeProvider, Holder: holder, StartUnix: start,
		Root: fixture.root, BaseRoot: fixture.base, Session: "demo", Me: "alpha", RootID: rootID, BaseRootID: baseID,
	}); err != nil {
		t.Fatal(err)
	}
	identity, err := fsq.SnapshotDeliveryRoot(fixture.root)
	if err != nil {
		t.Fatal(err)
	}
	root, err := fsq.OpenDeliveryRoot(fixture.root, identity)
	if err != nil {
		t.Fatal(err)
	}
	if err := agentidentity.Publish(root, agentidentity.New("alpha", "claude", "", time.Now())); err != nil {
		t.Fatal(err)
	}
	_ = root.Close()

	out, err := callSessionRemove("--root", fixture.base, "--json", "demo")
	want := "Seat alpha (claude) is still running. Exit it in its terminal, then run amq session remove demo again."
	if GetExitCode(err) != ExitActionRequired || !strings.Contains(err.Error(), want) || !strings.Contains(out, want) {
		t.Fatalf("live refusal = %v (%s), want %q", err, out, want)
	}
	if state, _ := launch.InspectHolder(holder); state != launch.LeaseValid {
		t.Fatalf("refusal stopped child: %v", state)
	}
	assertSessionRemoveRefusalUnchanged(t, fixture)
	exit()
	out, err = callSessionRemove("--root", fixture.base, "--json", "demo")
	if err != nil {
		t.Fatalf("retry after process exit: %v (%s)", err, out)
	}
	result := decodeSessionRemoveResult(t, out)
	if result.Outcome != "removed" || len(result.Seats) != 1 || result.Seats[0].State != "already_exited" {
		t.Fatalf("retry result = %+v", result)
	}
}

func TestSessionRemoveArchiveSyncFailureNamesTeamClose(t *testing.T) {
	fixture := newSessionRemoveTestFixture(t, "demo", "alpha", "beta")
	fixture.publishExitedSeat(t, "alpha", launch.ClaudeProvider)
	fixture.publishExitedSeat(t, "beta", launch.CodexProvider)
	fixture.declareTeam(t)
	previous := afterSessionRemoveRename
	var restoreSync func()
	afterSessionRemoveRename = func() {
		restoreSync = fsq.SetPackageSyncDirFaultForTest(func(string) error { return errors.New("sync refused") })
	}
	t.Cleanup(func() {
		afterSessionRemoveRename = previous
		if restoreSync != nil {
			restoreSync()
		}
	})
	out, err := callSessionRemove("--root", fixture.base, "--json", "demo")
	if GetExitCode(err) != ExitActionRequired || !strings.Contains(out, "archive_sync_failed") || !strings.Contains(err.Error(), "amq team close demo") {
		t.Fatalf("archive sync failure = %v (%s)", err, out)
	}
	result := decodeSessionRemoveResult(t, out)
	if result.Outcome != "archived" || result.ArchivePath == "" {
		t.Fatalf("archive sync result = %+v", result)
	}
	if _, err := os.Stat(result.ArchivePath); err != nil {
		t.Fatalf("archive was not preserved: %v", err)
	}
}

func TestSessionRemoveReportsPublishedAndFailedWithdrawals(t *testing.T) {
	fixture := newSessionRemoveTestFixture(t, "demo", "alpha", "beta")
	fixture.publishExitedSeat(t, "alpha", launch.ClaudeProvider)
	runSendJSONForTest(t, "--root", fixture.root, "--me", "alpha", "--to", "beta", "--kind", "todo", "--body", "peer", "--json")
	question := runSendJSONForTest(t, "--root", fixture.root, "--me", "alpha", "--to", "user", "--kind", "question", "--body", "owner", "--json")
	if _, err := captureEnvStdout(t, func() error {
		return runDrain([]string{"--root", fixture.root, "--me", "beta", "--json"})
	}); err != nil {
		t.Fatal(err)
	}
	previous := beforeThreadSettleReplyLock
	calls := 0
	beforeThreadSettleReplyLock = func() {
		calls++
		if calls == 2 {
			dir := fsq.AgentInboxNew(fixture.root, "user")
			if err := os.RemoveAll(dir); err != nil {
				t.Error(err)
			}
			if err := os.WriteFile(dir, []byte("blocked"), 0o600); err != nil {
				t.Error(err)
			}
		}
	}
	t.Cleanup(func() { beforeThreadSettleReplyLock = previous })
	out, err := callSessionRemove("--root", fixture.base, "--json", "demo")
	if GetExitCode(err) != ExitActionRequired {
		t.Fatalf("withdrawal failure = %v (%s)", err, out)
	}
	result := decodeSessionRemoveResult(t, out)
	if len(result.Withdrawals) != 2 || result.Withdrawals[0].MessageID == "" || result.Withdrawals[1].MessageID != "" ||
		len(result.Withdrawals[1].OpenerIDs) != 1 || result.Withdrawals[1].OpenerIDs[0] != question["id"].(string) {
		t.Fatalf("withdrawal failure result = %+v", result.Withdrawals)
	}
	if _, err := os.Stat(fixture.root); err != nil {
		t.Fatalf("withdrawal failure archived root: %v", err)
	}
}

func TestSessionRemoveNamesSeatForTicketlessLiveProcess(t *testing.T) {
	fixture := newSessionRemoveTestFixture(t, "demo", "alpha")
	holder, exit := startCloseStopSeat(t)
	defer exit()
	start, err := launch.ProcessStartUnix(holder)
	if err != nil {
		t.Fatal(err)
	}
	rootID, baseID := treeIdentityTokens(fixture.root, fixture.base)
	if err := harnessidentity.ExecPublish(harnessidentity.ExecRecord{
		Harness: launch.ClaudeProvider, Holder: holder, StartUnix: start,
		Root: fixture.root, BaseRoot: fixture.base, Session: "demo", Me: "alpha", RootID: rootID, BaseRootID: baseID,
	}); err != nil {
		t.Fatal(err)
	}
	fixture.publishExitedSeat(t, "alpha", launch.ClaudeProvider)
	out, err := callSessionRemove("--root", fixture.base, "--json", "demo")
	want := "Seat alpha is still running but has no matching launch execution ticket. Exit it in its terminal, then run amq session remove demo again."
	if GetExitCode(err) != ExitActionRequired || !strings.Contains(err.Error(), want) || !strings.Contains(out, want) {
		t.Fatalf("ticketless live refusal = %v (%s)", err, out)
	}
	assertSessionRemoveRefusalUnchanged(t, fixture)
}

func TestSessionRemoveReportsUserUnread(t *testing.T) {
	fixture := newSessionRemoveTestFixture(t, "demo", "alpha")
	fixture.publishExitedSeat(t, "alpha", launch.ClaudeProvider)
	runSendJSONForTest(t, "--root", fixture.root, "--me", "alpha", "--to", "user", "--kind", "question", "--body", "unread", "--json")
	out, err := callSessionRemove("--root", fixture.base, "--dry-run", "demo")
	if err != nil || !strings.Contains(out, "user unread 1") {
		t.Fatalf("text user unread = %v (%s)", err, out)
	}
	out, err = callSessionRemove("--root", fixture.base, "--json", "demo")
	if err != nil {
		t.Fatalf("JSON user unread: %v (%s)", err, out)
	}
	result := decodeSessionRemoveResult(t, out)
	if result.Outcome != "removed" || result.UserUnread != 1 {
		t.Fatalf("JSON user unread result = %+v", result)
	}
}
