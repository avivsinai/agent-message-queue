//go:build darwin || linux

package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/agentidentity"
	"github.com/avivsinai/agent-message-queue/internal/config"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/harnessidentity"
	"github.com/avivsinai/agent-message-queue/internal/instruction"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/lock"
	"github.com/avivsinai/agent-message-queue/internal/presence"
	"github.com/avivsinai/agent-message-queue/internal/sessionguard"
	"github.com/avivsinai/agent-message-queue/internal/team"
	"github.com/avivsinai/agent-message-queue/internal/thread"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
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

// publishExitedSeat records a seat process as its harness does, from the
// running process, then ends that process.
func (f sessionRemoveTestFixture) publishExitedSeat(t *testing.T, handle, provider string) {
	t.Helper()
	holder, exit := startCloseStopSeat(t)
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
	exit()
	if state, reason := launch.InspectHolder(holder); state != launch.LeaseStale {
		t.Fatalf("exited seat holder state = %s (%s)", state, reason)
	}
}

func (f sessionRemoveTestFixture) publishSeatIdentity(t *testing.T, handle, provider string) {
	t.Helper()
	f.publishSeatIdentityAt(t, handle, provider, time.Now())
}

func (f sessionRemoveTestFixture) publishSeatIdentityAt(t *testing.T, handle, provider string, observed time.Time) {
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
	if err := agentidentity.Publish(root, agentidentity.New(handle, provider, "", observed)); err != nil {
		t.Fatal(err)
	}
}

// dateExecRecordsForTest sets the file time of every exec record in the test
// HOME, as a coarse file clock would date it.
func dateExecRecordsForTest(t *testing.T, at time.Time) {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(os.Getenv("HOME"), ".amq", "exec-records", "records", "*.json"))
	if err != nil || len(paths) == 0 {
		t.Fatalf("exec records = %v, %v", paths, err)
	}
	for _, path := range paths {
		if err := os.Chtimes(path, at, at); err != nil {
			t.Fatal(err)
		}
	}
}

// addPeerProject provisions the project "peer" with session demo and seat bob,
// and joins it to this project as peers. It returns the peer session root.
func (f sessionRemoveTestFixture) addPeerProject(t *testing.T) string {
	t.Helper()
	peerBase := filepath.Join(t.TempDir(), "peer", ".agent-mail")
	if err := provisionCoopBaseAndSession(peerBase, "demo", []string{"bob"}); err != nil {
		t.Fatal(err)
	}
	for _, config := range []struct{ dir, project, peer, base string }{
		{filepath.Dir(f.base), "source", "peer", peerBase},
		{filepath.Dir(peerBase), "peer", "source", f.base},
	} {
		data, err := json.Marshal(map[string]any{"root": ".agent-mail", "project": config.project, "peers": map[string]string{config.peer: config.base}})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(config.dir, ".amqrc"), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	resetAmqrcCache()
	t.Cleanup(resetAmqrcCache)
	return filepath.Join(peerBase, "demo")
}

func (f sessionRemoveTestFixture) declareTeam(t *testing.T) {
	t.Helper()
	f.recordTeam(t, team.OriginDeclared)
}

func (f sessionRemoveTestFixture) recordTeam(t *testing.T, origin string) {
	t.Helper()
	name := filepath.Base(f.root)
	record := team.Record{
		Schema: team.SchemaVersion, Name: name, Repo: f.project,
		Session: name, State: "open", Origin: origin,
		Lead:       team.Seat{Handle: "alpha", Program: "claude", Worktree: f.project},
		Coders:     []team.Seat{{Handle: "beta", Program: "codex", Model: "gpt", Worktree: f.project}},
		CreatedUTC: time.Now().UTC().Format(time.RFC3339),
	}
	if origin == team.OriginLaunched {
		record.SubjectDigest = "sha256:" + strings.Repeat("a", 64)
		record.Lead.Handle, record.Lead.Model = name+"-lead", "claude-example"
		record.Coders[0].Handle, record.Coders[0].Worktree = name+"-1", filepath.Join(f.project, ".worktrees", name+"-coder-1")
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
	BlockedSeat      string `json:"blocked_seat"`
	ArchivePath      string `json:"archive_path"`
	TeamRecord       string `json:"team_record"`
	UserUnread       int    `json:"user_unread"`
	LateUnread       int    `json:"late_unread"`
	LateOpenRequests int    `json:"late_open_requests"`
	DeadLetters      int    `json:"dead_letters"`
	ArmedFollowUps   int    `json:"armed_follow_ups"`
	Remedy           string `json:"remedy"`
	Seats            []struct {
		Handle           string `json:"handle"`
		State            string `json:"state"`
		Evidence         string `json:"evidence"`
		WakeState        string `json:"wake_state"`
		NeedConfirmation bool   `json:"need_confirmation"`
		OwnerConfirmed   bool   `json:"owner_confirmed"`
	} `json:"seats"`
	Withdrawals []struct {
		OpenerIDs []string `json:"opener_ids"`
		MessageID string   `json:"message_id"`
	} `json:"withdrawals"`
	LateMail []struct {
		ID   string `json:"id"`
		From string `json:"from"`
		To   string `json:"to"`
	} `json:"late_mail"`
}

func decodeSessionRemoveResult(t *testing.T, raw string) sessionRemoveTestResult {
	t.Helper()
	var result sessionRemoveTestResult
	if err := json.Unmarshal([]byte(raw), &result); err != nil {
		t.Fatalf("decode session remove output: %v (%s)", err, raw)
	}
	return result
}

// agent-message-queue-lo9s: the removal left the record of a launched team open,
// and no command could close it.
func TestSessionRemoveArchivesStoppedTeamAndWithdrawsRequests(t *testing.T) {
	for _, origin := range []string{team.OriginDeclared, team.OriginLaunched} {
		t.Run(origin, func(t *testing.T) {
			fixture := newSessionRemoveTestFixture(t, "demo", "alpha", "beta")
			fixture.publishExitedSeat(t, "alpha", launch.ClaudeProvider)
			fixture.publishExitedSeat(t, "beta", launch.CodexProvider)
			fixture.recordTeam(t, origin)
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
		})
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
		if result.Outcome != "removed" || len(result.Seats) != 1 || result.Seats[0].State != "exited" {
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
		out, err := callSessionRemove("--root", fixture.base, "--confirm-exited", "alpha", "--json", "demo")
		if err != nil {
			t.Fatalf("old running presence: %v (%s)", err, out)
		}
		result := decodeSessionRemoveResult(t, out)
		if result.Outcome != "removed" || len(result.Seats) != 1 || result.Seats[0].State != "unknown" {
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
		if GetExitCode(err) != ExitActionRequired || !strings.Contains(err.Error(), "unverified") {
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
		if result.Outcome != "removed" || len(result.Seats) != 1 || result.Seats[0].State != "never_started" {
			t.Fatalf("never-started result = %+v", result)
		}
	})
}

func TestSessionRemoveSeatStates(t *testing.T) {
	t.Run("never started", func(t *testing.T) {
		fixture := newSessionRemoveTestFixture(t, "demo", "alpha")
		out, err := callSessionRemove("demo", "--root", fixture.base, "--dry-run", "--json")
		if err != nil {
			t.Fatalf("never-started dry run: %v (%s)", err, out)
		}
		result := decodeSessionRemoveResult(t, out)
		if len(result.Seats) != 1 || result.Seats[0].State != "never_started" {
			t.Fatalf("never-started seat = %+v", result.Seats)
		}
	})
	t.Run("exited", func(t *testing.T) {
		fixture := newSessionRemoveTestFixture(t, "demo", "alpha")
		fixture.publishExitedSeat(t, "alpha", launch.ClaudeProvider)
		out, err := callSessionRemove("demo", "--root", fixture.base, "--dry-run", "--json")
		if err != nil {
			t.Fatalf("exited dry run: %v (%s)", err, out)
		}
		result := decodeSessionRemoveResult(t, out)
		if len(result.Seats) != 1 || result.Seats[0].State != "exited" {
			t.Fatalf("exited seat = %+v", result.Seats)
		}
	})
	t.Run("exited after the normal launch order", func(t *testing.T) {
		// coop exec writes identity.json just before the exec record. A coarse
		// file clock can date the record up to 1 s before that identity.
		fixture := newSessionRemoveTestFixture(t, "demo", "alpha")
		observed := time.Now()
		fixture.publishSeatIdentityAt(t, "alpha", launch.ClaudeProvider, observed)
		fixture.publishExitedSeat(t, "alpha", launch.ClaudeProvider)
		dateExecRecordsForTest(t, observed.Add(-500*time.Millisecond))
		out, err := callSessionRemove("demo", "--root", fixture.base, "--dry-run", "--json")
		result := decodeSessionRemoveResult(t, out)
		if err != nil || len(result.Seats) != 1 || result.Seats[0].State != "exited" {
			t.Fatalf("exited seat after a normal launch = %+v, err %v", result.Seats, err)
		}
	})
	t.Run("live", func(t *testing.T) {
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
		out, err := callSessionRemove("demo", "--root", fixture.base, "--dry-run", "--json")
		result := decodeSessionRemoveResult(t, out)
		if GetExitCode(err) != ExitActionRequired || len(result.Seats) != 1 || result.Seats[0].State != "live" || result.BlockedSeat != "alpha" {
			t.Fatalf("live seat = %+v, blocked %q, err %v", result.Seats, result.BlockedSeat, err)
		}
	})
	t.Run("live wake with a process owner", func(t *testing.T) {
		// Review finding: a running wake whose lock names a process owner
		// reported wake_state stale.
		fixture := newSessionRemoveTestFixture(t, "demo", "alpha")
		holder, exit := startCloseStopSeat(t)
		defer exit()
		sessionID, err := getWakeProcessSID(holder.PID)
		if err != nil {
			t.Fatal(err)
		}
		owner := wakeOwner{PID: holder.PID, ProcessStart: holder.ProcessStart, BootID: holder.BootID, SessionID: sessionID}
		const wakePID = 61616
		writeOwnerBoundWakeForTest(t, fixture.root, "alpha", "0123456789abcdef0123456789abcdef", owner, wakePID)
		stubInspectWakeProcess(t, func(pid int) wakeProcessInfo {
			if pid != wakePID {
				return wakeProcessInfo{PID: pid}
			}
			return wakeProcessInfo{PID: pid, Running: true, StartToken: "1700000000.000000002", BootID: owner.BootID,
				Executable: "/opt/homebrew/bin/amq", Args: []string{"/opt/homebrew/bin/amq", "wake", "--root", fixture.root, "--me", "alpha"}}
		})
		out, err := callSessionRemove("demo", "--root", fixture.base, "--dry-run", "--json")
		result := decodeSessionRemoveResult(t, out)
		if GetExitCode(err) != ExitActionRequired || len(result.Seats) != 1 || result.Seats[0].State != "live" || result.Seats[0].WakeState != "live" {
			t.Fatalf("live wake seat = %+v, err %v", result.Seats, err)
		}
	})
	// Review finding: a seat that ran Pi, Grok or another command without an
	// exec record, or that runs another harness after an older Claude record,
	// read never_started or exited and was archived while it ran.
	for _, tc := range []struct {
		name  string
		start func(*testing.T, sessionRemoveTestFixture)
	}{
		{name: "seat with only presence.json", start: func(t *testing.T, f sessionRemoveTestFixture) {
			if err := presence.Touch(f.root, "alpha"); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "pi seat without wake", start: func(t *testing.T, f sessionRemoveTestFixture) {
			f.publishSeatIdentity(t, "alpha", "pi")
		}},
		{name: "pi after exited claude", start: func(t *testing.T, f sessionRemoveTestFixture) {
			f.publishExitedSeat(t, "alpha", launch.ClaudeProvider)
			f.publishSeatIdentity(t, "alpha", "pi")
		}},
		{name: "claude started again after exited claude", start: func(t *testing.T, f sessionRemoveTestFixture) {
			f.publishExitedSeat(t, "alpha", launch.ClaudeProvider)
			observed := time.Now()
			f.publishSeatIdentityAt(t, "alpha", launch.ClaudeProvider, observed)
			dateExecRecordsForTest(t, observed.Add(-2*time.Second))
		}},
		{name: "seat started again after its wake was killed", start: func(t *testing.T, f sessionRemoveTestFixture) {
			// Review finding: PR #2944 review: a wake lock left by a killed
			// wake proved an exit while a newer seat ran without a wake.
			holder, exit := startCloseStopSeat(t)
			sessionID, err := getWakeProcessSID(holder.PID)
			if err != nil {
				t.Fatal(err)
			}
			owner := wakeOwner{PID: holder.PID, ProcessStart: holder.ProcessStart, BootID: holder.BootID, SessionID: sessionID}
			writeOwnerBoundWakeForTest(t, f.root, "alpha", "0123456789abcdef0123456789abcdef", owner, 61616)
			exit()
			f.publishSeatIdentity(t, "alpha", "pi")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := newSessionRemoveTestFixture(t, "demo", "alpha")
			tc.start(t, fixture)
			out, err := callSessionRemove("demo", "--root", fixture.base, "--dry-run", "--json")
			result := decodeSessionRemoveResult(t, out)
			if err != nil || len(result.Seats) != 1 || result.Seats[0].State != "unknown" || !result.Seats[0].NeedConfirmation {
				t.Fatalf("%s seat = %+v, err %v", tc.name, result.Seats, err)
			}
		})
	}
	t.Run("unknown old presence", func(t *testing.T) {
		fixture := newSessionRemoveTestFixture(t, "demo", "alpha")
		activity, err := presence.SetHookActivity(fixture.root, "alpha", "running", "session", nil, true)
		if err != nil {
			t.Fatal(err)
		}
		activity.HookActivity.ObservedAt = time.Now().UTC().Add(-24 * time.Hour).Format(time.RFC3339Nano)
		if err := presence.Write(fixture.root, activity); err != nil {
			t.Fatal(err)
		}
		out, err := callSessionRemove("demo", "--root", fixture.base, "--dry-run", "--json")
		result := decodeSessionRemoveResult(t, out)
		if err != nil || len(result.Seats) != 1 || result.Seats[0].State != "unknown" || !result.Seats[0].NeedConfirmation {
			t.Fatalf("unknown seat = %+v, err %v", result.Seats, err)
		}
	})
}

func TestSessionRemoveDryRunMarksUnknownSeatsAfterALiveSeat(t *testing.T) {
	fixture := newSessionRemoveTestFixture(t, "demo", "alpha", "beta")
	if _, err := presence.SetHookActivity(fixture.root, "alpha", "running", "session", nil, true); err != nil {
		t.Fatal(err)
	}
	fixture.publishSeatIdentity(t, "beta", "pi")
	// Review finding: PR #2944 review: the check stopped at the first live
	// seat, so a later unknown seat had no need_confirmation in a dry run.
	out, err := callSessionRemove("demo", "--root", fixture.base, "--dry-run", "--json")
	result := decodeSessionRemoveResult(t, out)
	if GetExitCode(err) != ExitActionRequired || !strings.Contains(out, `"seat_live"`) || result.BlockedSeat != "alpha" || len(result.Seats) != 2 ||
		result.Seats[1].Handle != "beta" || result.Seats[1].State != "unknown" || !result.Seats[1].NeedConfirmation {
		t.Fatalf("dry run with a live and an unknown seat = %v (%s)", err, out)
	}
	// A real removal refuses for the live seat before the unconfirmed one.
	out, err = callSessionRemove("demo", "--root", fixture.base, "--json")
	if GetExitCode(err) != ExitActionRequired || !strings.Contains(out, `"seat_live"`) || decodeSessionRemoveResult(t, out).BlockedSeat != "alpha" {
		t.Fatalf("removal with a live and an unknown seat = %v (%s)", err, out)
	}
}

func TestSessionRemoveDryRunMarksUnknownSeatsAfterAStaleConfirmation(t *testing.T) {
	fixture := newSessionRemoveTestFixture(t, "demo", "alpha", "beta")
	fixture.publishExitedSeat(t, "alpha", launch.ClaudeProvider)
	fixture.publishSeatIdentity(t, "beta", "pi")
	// Review finding: PR #2944 review: the check stopped at the first seat
	// whose confirmation was no longer valid, so a later unknown seat had no
	// need_confirmation in a dry run.
	out, err := callSessionRemove("demo", "--root", fixture.base, "--confirm-exited", "alpha", "--dry-run", "--json")
	result := decodeSessionRemoveResult(t, out)
	if GetExitCode(err) != ExitActionRequired || !strings.Contains(out, `"session_changed"`) || result.BlockedSeat != "alpha" || len(result.Seats) != 2 ||
		result.Seats[1].Handle != "beta" || result.Seats[1].State != "unknown" || !result.Seats[1].NeedConfirmation {
		t.Fatalf("dry run with a stale confirmation and an unknown seat = %v (%s)", err, out)
	}
}

func TestSessionRemoveConfirmExited(t *testing.T) {
	fixture := newSessionRemoveTestFixture(t, "demo", "alpha", "beta")
	otherProject := t.TempDir()
	writeProjectAmqrc(t, otherProject)
	otherBase := filepath.Join(otherProject, defaultCoopRoot)
	if err := provisionCoopBaseAndSession(otherBase, "demo", []string{"alpha", "beta"}); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(otherBase, "demo")
	for _, root := range []string{fixture.root, other} {
		for _, handle := range []string{"alpha", "beta"} {
			activity, err := presence.SetHookActivity(root, handle, "running", "session", nil, true)
			if err != nil {
				t.Fatal(err)
			}
			activity.HookActivity.ObservedAt = time.Now().UTC().Add(-time.Hour).Format(time.RFC3339Nano)
			if err := presence.Write(root, activity); err != nil {
				t.Fatal(err)
			}
		}
	}
	out, err := callSessionRemove("demo", "--root", fixture.base, "--json")
	_, printed, found := strings.Cut(fmt.Sprint(err), "Confirm the named seats with: amq session remove ")
	if GetExitCode(err) != ExitActionRequired || !found {
		t.Fatalf("unconfirmed refusal = %v (%s)", err, out)
	}
	out, err = callSessionRemove("demo", "--root", fixture.base, "--dry-run")
	if err != nil || !strings.Contains(out, "0 owner-confirmed, 2 need confirmation [alpha,beta]") {
		t.Fatalf("unconfirmed text dry run = %v (%s)", err, out)
	}
	out, err = callSessionRemove("demo", "--root", fixture.base, "--confirm-exited", "alpha,beta", "--dry-run", "--json")
	if err != nil {
		t.Fatalf("confirmed dry run: %v (%s)", err, out)
	}
	result := decodeSessionRemoveResult(t, out)
	for _, seat := range result.Seats {
		if seat.State != "unknown" || !seat.OwnerConfirmed || seat.NeedConfirmation {
			t.Fatalf("confirmed seat = %+v", seat)
		}
	}
	// Review finding (agent-message-queue-5tct): the printed command had no
	// root. Pasted in another project, it archived the session of that project.
	t.Chdir(otherProject)
	resetAmqrcCache()
	t.Cleanup(resetAmqrcCache)
	out, err = callSessionRemove(append(strings.Fields(printed), "--json")...)
	if _, statErr := os.Stat(other); statErr != nil {
		t.Fatalf("the printed command %q removed the session of another project: %v", printed, statErr)
	}
	if err != nil {
		t.Fatalf("confirmed removal: %v (%s)", err, out)
	}
	result = decodeSessionRemoveResult(t, out)
	if result.Outcome != "removed" {
		t.Fatalf("confirmed removal outcome = %+v", result)
	}
}

func TestSessionRemoveReportsDeliveryDuringArchive(t *testing.T) {
	fixture := newSessionRemoveTestFixture(t, "demo", "alpha")
	fixture.publishExitedSeat(t, "alpha", launch.ClaudeProvider)
	other, err := provisionCoopSession(fixture.base, "other", []string{"bob"}, "", "")
	if err != nil {
		t.Fatal(err)
	}
	configureSendTestRoot(t, other, "bob")
	previous := beforeSessionRemoveArchive
	late := map[string]string{}
	beforeSessionRemoveArchive = func() {
		for _, args := range [][]string{
			{"--root", fixture.root, "--me", "alpha", "--to", "alpha", "--kind", "status", "--notify", "passive", "--body", "late seat note", "--allow-self", "--json"},
			{"--root", fixture.root, "--me", "alpha", "--to", "user", "--kind", "question", "--body", "late owner question", "--json"},
			// A late request between this session and another one counts
			// from either side: here this session owes it.
			{"--root", fixture.base, "--me", "bob", "--to", "alpha", "--from-session", "other", "--session", "demo", "--kind", "todo", "--notify", "passive", "--body", "late todo from another session", "--json"},
		} {
			late[runSendJSONForTest(t, args...)["id"].(string)] = args[3] + " to " + args[5]
		}
		// Here this session asked it. Its copy is in the other session.
		runSendJSONForTest(t, "--root", fixture.base, "--me", "alpha", "--from-session", "demo", "--session", "other", "--to", "bob", "--kind", "question", "--notify", "passive", "--body", "late question to another session", "--json")
	}
	t.Cleanup(func() { beforeSessionRemoveArchive = previous })
	out, err := callSessionRemove("--root", fixture.base, "--json", "demo")
	if GetExitCode(err) != ExitActionRequired {
		t.Fatalf("late delivery = %v (%s)", err, out)
	}
	result := decodeSessionRemoveResult(t, out)
	if result.Outcome != "archived" || result.ArchivePath == "" || result.LateUnread != 3 || result.LateOpenRequests != 3 {
		t.Fatalf("late delivery result = %+v", result)
	}
	if _, err := os.Stat(result.ArchivePath); err != nil {
		t.Fatalf("archive was not preserved: %v", err)
	}
	if !strings.Contains(err.Error(), result.ArchivePath) || !strings.Contains(err.Error(), "3 open requests") {
		t.Fatalf("late delivery remedy lacks counts or archive: %v", err)
	}
	if len(result.LateMail) != len(late) {
		t.Fatalf("late mail = %+v, want %v", result.LateMail, late)
	}
	for _, mail := range result.LateMail {
		if late[mail.ID] != mail.From+" to "+mail.To || !strings.Contains(err.Error(), mail.ID+" from "+late[mail.ID]) {
			t.Fatalf("late mail %+v is not named in %v", mail, err)
		}
	}
}

func TestSessionRemoveRefusesMailDuringRemoval(t *testing.T) {
	fixture := newSessionRemoveTestFixture(t, "demo", "alpha", "beta")
	fixture.publishExitedSeat(t, "alpha", launch.ClaudeProvider)
	fixture.publishExitedSeat(t, "beta", launch.CodexProvider)
	runSendJSONForTest(t, "--root", fixture.root, "--me", "alpha", "--to", "user", "--kind", "question", "--body", "withdraw me", "--json")
	// A message reaches a seat while removal publishes the withdrawal of the
	// question into the user inbox.
	inbox := filepath.Join("demo", "agents", "user", "inbox", "new")
	sent := false
	restore := fsq.SetPackageSyncDirFaultForTest(func(dir string) error {
		if !sent && strings.HasSuffix(dir, inbox) {
			sent = true
			runSendJSONForTest(t, "--root", fixture.root, "--me", "beta", "--to", "alpha", "--kind", "status", "--notify", "passive", "--body", "late", "--json")
		}
		return nil
	})
	defer restore()
	drain := "Run " + newWakeRemedy("amq", "drain", "--root", fixture.root, "--me", "alpha", "--for-turn").String() +
		" before you run " + newWakeRemedy("amq", "session", "remove", "--root", fixture.base, "demo").String() + " again."
	out, err := callSessionRemove("--root", fixture.base, "--json", "demo")
	result := decodeSessionRemoveResult(t, out)
	if GetExitCode(err) != ExitActionRequired || !strings.Contains(out, "seat_unread_mail") || !strings.Contains(err.Error(), drain) ||
		!strings.Contains(result.Remedy, drain) || result.BlockedSeat != "alpha" {
		t.Fatalf("mail during removal = %v (%s), want %s", err, out, drain)
	}
	if _, err := os.Stat(fixture.root); err != nil {
		t.Fatalf("session was archived: %v", err)
	}
}

func TestSessionRemovePausedGatePublishesNoWithdrawal(t *testing.T) {
	fixture := newSessionRemoveTestFixture(t, "demo", "alpha")
	fixture.publishExitedSeat(t, "alpha", launch.ClaudeProvider)
	runSendJSONForTest(t, "--root", fixture.root, "--me", "alpha", "--to", "user", "--kind", "question", "--body", "keep", "--json")
	if err := zapgate.SlotAdd(fixture.base, t.TempDir(), "e", "i"); err != nil {
		t.Fatal(err)
	}
	if err := zapgate.Pause(fixture.base); err != nil {
		t.Fatal(err)
	}
	for _, dryRun := range []bool{true, false} {
		args := []string{"--root", fixture.base, "--json"}
		if dryRun {
			args = append(args, "--dry-run")
		}
		args = append(args, "demo")
		out, err := callSessionRemove(args...)
		if err == nil || len(decodeSessionRemoveResult(t, out).Withdrawals) != 0 {
			t.Fatalf("paused removal dry=%v = %v (%s)", dryRun, err, out)
		}
	}
	entries, err := os.ReadDir(fsq.AgentInboxNew(fixture.root, "user"))
	if err != nil || len(entries) != 1 {
		t.Fatalf("paused removal changed owner inbox: entries=%d, %v", len(entries), err)
	}
}

func TestSessionRemoveCountsRetainedState(t *testing.T) {
	fixture := newSessionRemoveTestFixture(t, "demo", "alpha", "beta")
	fixture.publishExitedSeat(t, "alpha", launch.ClaudeProvider)
	fixture.publishExitedSeat(t, "beta", launch.CodexProvider)
	runSendJSONForTest(t, "--root", fixture.root, "--me", "alpha", "--to", "beta", "--kind", "status", "--notify", "passive", "--follow-up", "1h", "--body", "remember", "--json")
	if _, err := captureEnvStdout(t, func() error {
		return runDrain([]string{"--root", fixture.root, "--me", "beta", "--json"})
	}); err != nil {
		t.Fatal(err)
	}
	dead := runSendJSONForTest(t, "--root", fixture.root, "--me", "beta", "--to", "alpha", "--kind", "status", "--notify", "passive", "--body", "retained", "--json")["id"].(string)
	if _, err := fsq.MoveToDLQ(openDeliveryRootForCLITest(t, fixture.root), "alpha", dead+".md", dead, "parse_error", "retained"); err != nil {
		t.Fatal(err)
	}
	out, err := callSessionRemove("--root", fixture.base, "--dry-run", "demo")
	if err != nil || !strings.Contains(out, "dead letters 1; armed follow-ups 1;") {
		t.Fatalf("retained state text dry run = %v (%s)", err, out)
	}
	out, err = callSessionRemove("--root", fixture.base, "--json", "demo")
	if err != nil {
		t.Fatalf("retained state removal: %v (%s)", err, out)
	}
	result := decodeSessionRemoveResult(t, out)
	if result.DeadLetters != 1 || result.ArmedFollowUps != 1 {
		t.Fatalf("retained counts = %+v", result)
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
	plan, err := planSessionRemoveRequestsAcross([]thread.ScanRoot{{Session: "demo", Root: fixture.root}}, fixture.base, "demo")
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

func TestSessionRemoveMissingNameShowsExample(t *testing.T) {
	for _, args := range [][]string{nil, {"--json"}} {
		out, err := callSessionRemove(args...)
		if GetExitCode(err) != ExitUsage || !strings.Contains(err.Error(), "usage: amq session remove feature-x") {
			t.Fatalf("missing name %v = %v (%s)", args, err, out)
		}
	}
}

func TestSessionRemoveHelpPromisesNoStop(t *testing.T) {
	// Review finding: the help said that removal stops seats, but it never
	// stops a harness.
	session := findCommand("session")
	help := strings.Join(session.LongDescription, " ")
	for _, child := range session.Children {
		help += " " + child.Summary
	}
	if strings.Contains(help, "stops idle coop seats") || strings.Contains(help, "Stop seats and archive") || !strings.Contains(help, "after every seat has exited") {
		t.Fatalf("session help = %q", help)
	}
}

func TestSessionRemoveRefusesUnsafeState(t *testing.T) {
	t.Run("unread seat mail", func(t *testing.T) {
		fixture := newSessionRemoveTestFixture(t, "demo", "alpha", "beta")
		runSendJSONForTest(t, "--root", fixture.root, "--me", "beta", "--to", "alpha", "--kind", "todo", "--body", "wait", "--json")
		drain := "Run " + newWakeRemedy("amq", "drain", "--root", fixture.root, "--me", "alpha", "--for-turn").String() +
			" before you run " + newWakeRemedy("amq", "session", "remove", "--root", fixture.base, "demo").String() + " again."
		out, err := callSessionRemove("--root", fixture.base, "demo")
		if GetExitCode(err) != ExitActionRequired || !strings.Contains(err.Error(), drain) {
			t.Fatalf("unread refusal = %v (%s), want %s", err, out, drain)
		}
		out, err = callSessionRemove("--root", fixture.base, "--json", "demo")
		if GetExitCode(err) != ExitActionRequired || !strings.Contains(decodeSessionRemoveResult(t, out).Remedy, drain) {
			t.Fatalf("unread JSON refusal = %v (%s), want %s", err, out, drain)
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
		if GetExitCode(err) != ExitActionRequired || !strings.Contains(err.Error(), "Run "+newWakeRemedy("amq", "launch", "close", "--root", fixture.root, "--stop").String()+" and then retry.") {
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
		fixture.publishExitedSeat(t, "alpha", launch.ClaudeProvider)
		other := filepath.Join(fixture.base, "other")
		if _, err := provisionCoopSession(fixture.base, "other", []string{"bob"}, "", ""); err != nil {
			t.Fatal(err)
		}
		configureSendTestRoot(t, other, "bob")
		id := runSendJSONForTest(t, "--root", fixture.base, "--from-session", "demo", "--me", "alpha", "--session", "other", "--to", "bob", "--kind", "question", "--body", "wait", "--json")["id"].(string)
		out, err := callSessionRemove("--root", fixture.base, "--json", "demo")
		closeWith := "amq reply --root " + shellQuoteArg(other) + " --me bob --id " + shellQuoteArg(id) + " --kind answer --body @<file>"
		if GetExitCode(err) != ExitActionRequired || !strings.Contains(err.Error(), closeWith) {
			t.Fatalf("cross-session refusal = %v (%s), want %s", err, out, closeWith)
		}
		assertSessionRemoveRefusalUnchanged(t, fixture)
		if _, err := captureEnvStdout(t, func() error {
			return runReply([]string{"--root", other, "--me", "bob", "--id", id, "--kind", "answer", "--body", "done", "--json"})
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := captureEnvStdout(t, func() error {
			return runDrain([]string{"--root", fixture.root, "--me", "alpha", "--json"})
		}); err != nil {
			t.Fatal(err)
		}
		if out, err := callSessionRemove("--root", fixture.base, "--json", "demo"); err != nil {
			t.Fatalf("removal after the drained answer: %v (%s)", err, out)
		}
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
	if err != nil || len(entries) != 0 {
		t.Fatalf("archive preflight published a withdrawal: entries=%d, %v", len(entries), err)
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

func TestSessionRemoveRecoversRenameBeforeDeclarationClose(t *testing.T) {
	for _, origin := range []string{team.OriginDeclared, team.OriginLaunched} {
		t.Run(origin, func(t *testing.T) {
			fixture := newSessionRemoveTestFixture(t, "demo", "alpha")
			fixture.recordTeam(t, origin)
			previous := afterSessionRemoveRename
			afterSessionRemoveRename = func() { panic("crash before declaration close") }
			func() {
				defer func() { _ = recover() }()
				result := &sessionRemoveResult{Schema: sessionRemoveSchema, TeamRecord: "absent"}
				_ = runSessionRemoveOperation(result, &commonFlags{Root: fixture.base}, "demo", "")
			}()
			afterSessionRemoveRename = previous
			entries, err := os.ReadDir(filepath.Join(fixture.base, "meta", "session-archive", "demo"))
			if err != nil || len(entries) != 1 {
				t.Fatalf("crash archive = %+v, %v", entries, err)
			}
			out, err := callSessionRemove("--root", fixture.base, "--json", "--dry-run", "demo")
			if planned := decodeSessionRemoveResult(t, out); err != nil || planned.TeamRecord != "would_close" {
				t.Fatalf("recovery dry run = %+v, %v", planned, err)
			}
			out, err = callSessionRemove("--root", fixture.base, "--json", "demo")
			if err != nil {
				t.Fatalf("recover archived session: %v (%s)", err, out)
			}
			recovered := decodeSessionRemoveResult(t, out)
			if recovered.Outcome != "removed" || recovered.TeamRecord != "closed" || filepath.Base(recovered.ArchivePath) != entries[0].Name() {
				t.Fatalf("recovery result = %+v", recovered)
			}
			declaration, err := team.ReadRecord(fixture.base, "demo")
			if err != nil || declaration.State != "closed" {
				t.Fatalf("recovered declaration = %+v, %v", declaration, err)
			}
		})
	}
}

func TestSessionRemoveConcurrentRetrySharesArchive(t *testing.T) {
	fixture := newSessionRemoveTestFixture(t, "demo", "alpha")
	fixture.declareTeam(t)
	entered, release := make(chan struct{}), make(chan struct{})
	previous := afterSessionRemoveRename
	afterSessionRemoveRename = func() {
		close(entered)
		<-release
	}
	defer func() { afterSessionRemoveRename = previous }()
	results := []*sessionRemoveResult{{Schema: sessionRemoveSchema, TeamRecord: "absent"}, {Schema: sessionRemoveSchema, TeamRecord: "absent"}}
	errs := make([]error, 2)
	done := make(chan int, 2)
	go func() {
		errs[0] = runSessionRemoveOperation(results[0], &commonFlags{Root: fixture.base}, "demo", "")
		done <- 0
	}()
	<-entered
	go func() {
		errs[1] = runSessionRemoveOperation(results[1], &commonFlags{Root: fixture.base}, "demo", "")
		done <- 1
	}()
	close(release)
	<-done
	<-done
	for i := range results {
		if errs[i] != nil || results[i].Outcome != "removed" || results[i].ArchivePath != results[0].ArchivePath || results[i].TeamRecord != "closed" {
			t.Fatalf("concurrent result %d = %+v, %v", i, results[i], errs[i])
		}
	}
}

func TestSessionRemoveReportsDeclarationFailureAfterArchive(t *testing.T) {
	fixture := newSessionRemoveTestFixture(t, "demo", "alpha", "beta")
	fixture.declareTeam(t)
	fixture.publishExitedSeat(t, "alpha", launch.ClaudeProvider)
	fixture.publishExitedSeat(t, "beta", launch.CodexProvider)
	previous := afterSessionRemoveRename
	afterSessionRemoveRename = func() {
		path := filepath.Join(fixture.base, "extensions", "amq-team", "teams", "demo.json")
		if err := os.WriteFile(path, []byte("{\n"), 0o600); err != nil {
			t.Errorf("damage declaration after preflight: %v", err)
		}
	}
	t.Cleanup(func() { afterSessionRemoveRename = previous })
	out, err := callSessionRemove("--root", fixture.base, "--json", "demo")
	if GetExitCode(err) != ExitActionRequired || !strings.Contains(out, "team_record_close_failed") || !strings.Contains(out, newWakeRemedy("amq", "team", "close", "--root", fixture.base, "demo").String()) {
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

func TestSessionRemoveRechecksOwnerConfirmation(t *testing.T) {
	for _, tc := range []struct {
		name, reason, evidence string
		change                 func(*testing.T, sessionRemoveTestFixture)
	}{
		{name: "seat live again", reason: "seat_live", evidence: "presence", change: func(t *testing.T, f sessionRemoveTestFixture) {
			if _, err := presence.SetHookActivity(f.root, "alpha", "running", "session", nil, true); err != nil {
				t.Error(err)
			}
		}},
		{name: "seat exit proven", reason: "session_changed", evidence: "exited, not unknown", change: func(t *testing.T, f sessionRemoveTestFixture) {
			f.publishExitedSeat(t, "alpha", launch.ClaudeProvider)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := newSessionRemoveTestFixture(t, "demo", "alpha")
			fixture.publishSeatIdentity(t, "alpha", launch.ClaudeProvider)
			activity, err := presence.SetHookActivity(fixture.root, "alpha", "running", "session", nil, true)
			if err != nil {
				t.Fatal(err)
			}
			activity.HookActivity.ObservedAt = time.Now().UTC().Add(-time.Hour).Format(time.RFC3339Nano)
			if err := presence.Write(fixture.root, activity); err != nil {
				t.Fatal(err)
			}
			runSendJSONForTest(t, "--root", fixture.root, "--me", "alpha", "--to", "user", "--kind", "question", "--body", "withdraw me", "--json")
			previous := beforeSessionRemoveRecheck
			beforeSessionRemoveRecheck = func() { tc.change(t, fixture) }
			t.Cleanup(func() { beforeSessionRemoveRecheck = previous })
			out, err := callSessionRemove("--root", fixture.base, "--confirm-exited", "alpha", "--json", "demo")
			if GetExitCode(err) != ExitActionRequired || !strings.Contains(out, tc.reason) || !strings.Contains(out, tc.evidence) {
				t.Fatalf("recheck refusal = %v (%s)", err, out)
			}
			if result := decodeSessionRemoveResult(t, out); len(result.Withdrawals) != 1 || result.Withdrawals[0].MessageID == "" {
				t.Fatalf("recheck refusal withdrawals = %+v", result.Withdrawals)
			}
			if !strings.Contains(err.Error(), "The published withdrawals stay; a retry does not publish them again.") {
				t.Fatalf("recheck refusal does not say the withdrawals stay: %v", err)
			}
		})
	}
}

func TestSessionRemoveRefusesSymlinkedArchiveParent(t *testing.T) {
	fixture := newSessionRemoveTestFixture(t, "demo", "alpha")
	fixture.publishExitedSeat(t, "alpha", launch.ClaudeProvider)
	runSendJSONForTest(t, "--root", fixture.root, "--me", "alpha", "--to", "user", "--kind", "question", "--body", "keep open", "--json")
	elsewhere := t.TempDir()
	if err := os.Symlink(elsewhere, filepath.Join(fixture.base, "meta", "session-archive")); err != nil {
		t.Fatal(err)
	}
	for _, dryRun := range []bool{true, false} {
		args := []string{"--root", fixture.base, "--json", "demo"}
		if dryRun {
			args = append(args, "--dry-run")
		}
		out, err := callSessionRemove(args...)
		if GetExitCode(err) != ExitActionRequired || !strings.Contains(out, "archive_parent_unavailable") || len(decodeSessionRemoveResult(t, out).Withdrawals) != 0 {
			t.Fatalf("symlinked archive parent dry=%v = %v (%s)", dryRun, err, out)
		}
		assertSessionRemoveRefusalUnchanged(t, fixture)
	}
	if entries, err := os.ReadDir(elsewhere); err != nil || len(entries) != 0 {
		t.Fatalf("symlink target changed: %d entries, %v", len(entries), err)
	}
}

func TestSendIntoSessionMovedToArchiveReportsArchive(t *testing.T) {
	fixture := newSessionRemoveTestFixture(t, "demo", "alpha")
	other := filepath.Join(fixture.base, "other")
	if _, err := provisionCoopSession(fixture.base, "other", []string{"bob"}, "", ""); err != nil {
		t.Fatal(err)
	}
	configureSendTestRoot(t, other, "bob")
	archive := filepath.Join(fixture.base, "meta", "session-archive", "demo", "20261225T000000.000000000Z")
	if err := os.MkdirAll(filepath.Dir(archive), 0o700); err != nil {
		t.Fatal(err)
	}
	// The session moves into its archive right after the message is published
	// into its inbox, as a concurrent amq session remove can do.
	inbox := filepath.Join("demo", "agents", "alpha", "inbox", "new")
	moved := false
	restore := fsq.SetPackageSyncDirFaultForTest(func(dir string) error {
		if entries, _ := os.ReadDir(dir); !moved && strings.HasSuffix(dir, inbox) && len(entries) != 0 {
			moved = true
			return os.Rename(fixture.root, archive)
		}
		return nil
	})
	defer restore()
	_, err := captureEnvStdout(t, func() error {
		return runSend([]string{"--root", fixture.base, "--from-session", "other", "--me", "bob", "--session", "demo", "--to", "alpha", "--kind", "question", "--follow-up", "1h", "--body", "late", "--json"})
	})
	var archived *instruction.DeliveredToArchiveError
	if !errors.As(err, &archived) || GetExitCode(err) != ExitActionRequired || !strings.HasSuffix(archived.ArchivePath, filepath.Join("session-archive", "demo", filepath.Base(archive))) {
		t.Fatalf("send into archived session = %v", err)
	}
	if _, err := os.Stat(filepath.Join(archive, "agents", "alpha", "inbox", "new", archived.MessageID+".md")); err != nil {
		t.Fatalf("message is not in the archive: %v", err)
	}
	if entries, err := os.ReadDir(fsq.AgentFollowUps(other, "bob")); len(entries) != 0 {
		t.Fatalf("follow-up armed for a message in the archive: %d, %v", len(entries), err)
	}
}

func TestSendFromSessionMovedToArchiveReportsDelivery(t *testing.T) {
	fixture := newSessionRemoveTestFixture(t, "demo", "alpha")
	other := filepath.Join(fixture.base, "other")
	if _, err := provisionCoopSession(fixture.base, "other", []string{"bob"}, "", ""); err != nil {
		t.Fatal(err)
	}
	configureSendTestRoot(t, other, "bob")
	archive := filepath.Join(fixture.base, "meta", "session-archive", "other", "20261226T000000.000000000Z")
	if err := os.MkdirAll(filepath.Dir(archive), 0o700); err != nil {
		t.Fatal(err)
	}
	// Review finding: PR #2944 review point 7: when the session of the sender
	// moved to its archive during a send, the send said that the message was
	// in the archive, though it was in the live inbox of the receiver.
	inbox := filepath.Join("demo", "agents", "alpha", "inbox", "new")
	moved := false
	restore := fsq.SetPackageSyncDirFaultForTest(func(dir string) error {
		if entries, _ := os.ReadDir(dir); !moved && strings.HasSuffix(dir, inbox) && len(entries) != 0 {
			moved = true
			return os.Rename(other, archive)
		}
		return nil
	})
	defer restore()
	out, err := captureEnvStdout(t, func() error {
		return runSend([]string{"--root", fixture.base, "--from-session", "other", "--me", "bob", "--session", "demo", "--to", "alpha", "--kind", "status", "--notify", "passive", "--body", "delivered", "--json"})
	})
	var sent struct {
		ID string `json:"id"`
	}
	if err != nil || !moved || json.Unmarshal([]byte(out), &sent) != nil {
		t.Fatalf("send from a session moved to its archive = %v, moved %v (%s)", err, moved, out)
	}
	if _, err := os.Stat(filepath.Join(fixture.root, "agents", "alpha", "inbox", "new", sent.ID+".md")); err != nil {
		t.Fatalf("message is not in the live inbox: %v", err)
	}
}

func TestSessionRemovePiWithoutWakeRefuses(t *testing.T) {
	for _, tc := range []struct {
		name     string
		evidence string
		live     bool
	}{
		{name: "live bridge", evidence: "pi_bridge_live", live: true},
		{name: "live process not ready bridge", evidence: "pi_bridge_not_ready"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := newSessionRemoveTestFixture(t, "demo", "alpha")
			holder, exit := startCloseStopSeat(t)
			defer exit()
			if tc.live {
				writePiBridgeLivenessFile(t, fixture.root, "alpha", holder.PID, "4e357c5d-876b-453b-b521-cce00a49c6ad", 11, true, time.Now().Add(time.Hour))
			} else {
				writePiBridgeLiveness(t, fixture.root, "alpha", holder.PID)
			}
			out, err := callSessionRemove("--root", fixture.base, "--json", "demo")
			if GetExitCode(err) != ExitActionRequired || !strings.Contains(out, tc.evidence) {
				t.Fatalf("Pi refusal = %v (%s)", err, out)
			}
			assertSessionRemoveRefusalUnchanged(t, fixture)
		})
	}
}

func TestInboxBatchReportsRootMovedIntoArchive(t *testing.T) {
	for _, path := range []string{"drain", "drain for turn", "peek"} {
		t.Run(path, func(t *testing.T) {
			fixture := newSessionRemoveTestFixture(t, "demo", "alpha", "beta")
			id := runSendJSONForTest(t, "--root", fixture.root, "--me", "beta", "--to", "alpha", "--kind", "status", "--notify", "wake", "--body", "batch body", "--json")["id"].(string)
			archive := filepath.Join(fixture.base, "meta", "session-archive", "demo", "20261225T000000.000000000Z")
			if err := os.MkdirAll(filepath.Dir(archive), 0o700); err != nil {
				t.Fatal(err)
			}
			deliveryRoot := openDeliveryRootForCLITest(t, fixture.root)
			// The session moves into its archive during the batch, as a
			// concurrent amq session remove can do.
			moved := false
			move := func() error {
				if moved {
					return nil
				}
				moved = true
				return os.Rename(fixture.root, archive)
			}
			var items []inboxItem
			var err error
			switch path {
			case "drain":
				items, err = drainInboxItemsWithClaimHook(deliveryRoot, fixture.root, "alpha", true, 0, &headerValidator{}, func(string) error { return move() })
			case "drain for turn":
				deliveryRoot.SetSyncDirFaultForTest(func(dir string) error {
					if filepath.ToSlash(dir) == "agents/alpha/inbox/cur" {
						return move()
					}
					return nil
				})
				items, _, err = drainForTurnItems(deliveryRoot, fixture.root, "alpha", 0, &headerValidator{})
			case "peek":
				items, err = collectInboxItems(deliveryRoot, "alpha", true, 0, &headerValidator{}, move)
			}
			var archived *instruction.DeliveredToArchiveError
			if !moved || len(items) != 1 || !errors.As(err, &archived) || archived.MessageID != id || archived.ArchivePath != archive {
				t.Fatalf("%s batch in archive: moved %v, %d items, %#v, %v", path, moved, len(items), archived, err)
			}
			if GetExitCode(err) != ExitActionRequired {
				t.Fatalf("%s batch in archive exit = %d", path, GetExitCode(err))
			}
		})
	}
}

func TestSessionRemoveJoinedHarnessRefuses(t *testing.T) {
	for _, tc := range []struct {
		harness         string
		linked, damaged bool
	}{
		{harness: launch.ClaudeProvider}, {harness: launch.CodexProvider},
		{harness: launch.ClaudeProvider, linked: true}, {harness: launch.CodexProvider, linked: true},
		{harness: launch.ClaudeProvider, damaged: true}, {harness: launch.CodexProvider, damaged: true},
	} {
		harness := tc.harness
		t.Run(fmt.Sprintf("%s linked=%v damaged=%v", harness, tc.linked, tc.damaged), func(t *testing.T) {
			fixture := newSessionRemoveTestFixture(t, "demo", "alpha")
			base := fixture.base
			if tc.linked {
				// A join made through another spelling of the same base folder
				// must still mark the seat live.
				base = filepath.Join(t.TempDir(), "linked-base")
				if err := os.Symlink(fixture.base, base); err != nil {
					t.Fatal(err)
				}
			}
			root := filepath.Join(base, "demo")
			rootID, baseID := treeIdentityTokens(root, base)
			home, err := os.UserHomeDir()
			if err != nil {
				t.Fatal(err)
			}
			recordPath := filepath.Join(home, ".amq", "codex-threads", "threads", "bbbbbbbb-bbbb-bbbb-bbbb-bbbbbbbbbbbb.json")
			if harness == launch.ClaudeProvider {
				session := "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa"
				recordPath = filepath.Join(home, ".amq", "claude-sessions", "sessions", session+".json")
				identity := harnessidentity.Identity{Root: root, BaseRoot: base, Session: "demo", Me: "alpha", RootID: rootID, BaseRootID: baseID}
				if _, err := harnessidentity.ClaudeBind(harnessidentity.ClaudeRecord{ClaudeSession: session, ConfigDir: filepath.Join(home, ".claude"), Identity: identity}, func(harnessidentity.ClaudeRecord) bool { return true }); err != nil {
					t.Fatal(err)
				}
				claudeSessionRecord(t, os.Getpid(), session)
			} else {
				record := harnessidentity.CodexRecord{Thread: "bbbbbbbb-bbbb-bbbb-bbbb-bbbbbbbbbbbb", CodexHome: filepath.Join(home, ".codex"), Root: root, BaseRoot: base, Session: "demo", Me: "alpha", RootID: rootID, BaseRootID: baseID}
				if _, err := harnessidentity.CodexBind(record, func(harnessidentity.CodexRecord) bool { return true }); err != nil {
					t.Fatal(err)
				}
				holdCodexThread(t, record.CodexHome, record.Thread)
			}
			want := harness + "_join"
			if tc.damaged {
				// A join record that cannot be read may still hold the seat.
				want = "join_unverified"
				if err := os.WriteFile(recordPath, []byte("{"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			out, err := callSessionRemove("--root", fixture.base, "--json", "demo")
			if GetExitCode(err) != ExitActionRequired || !strings.Contains(out, want) {
				t.Fatalf("joined refusal = %v (%s)", err, out)
			}
			// No seat exit repairs the record: the whole removal names it and
			// the next step.
			if tc.damaged && (decodeSessionRemoveResult(t, out).BlockedSeat != "" || !strings.Contains(err.Error(), recordPath) ||
				!strings.Contains(err.Error(), "If no running session uses it, repair or move it, then retry.")) {
				t.Fatalf("damaged join record refusal = %v (%s)", err, out)
			}
			assertSessionRemoveRefusalUnchanged(t, fixture)
		})
	}
}

// raiseRecordSchema gives a store record a schema this amq does not know: the
// record still decodes, and only its check fails.
func raiseRecordSchema(t *testing.T, path string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var record map[string]any
	if err := json.Unmarshal(data, &record); err != nil {
		t.Fatal(err)
	}
	record["schema"] = 99
	if data, err = json.Marshal(record); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestSessionRemoveRefusesJoinRecordOfNewerSchema(t *testing.T) {
	for _, harness := range []string{launch.ClaudeProvider, launch.CodexProvider} {
		t.Run(harness, func(t *testing.T) {
			fixture := newSessionRemoveTestFixture(t, "demo", "alpha")
			fixture.publishExitedSeat(t, "alpha", launch.ClaudeProvider)
			home, err := os.UserHomeDir()
			if err != nil {
				t.Fatal(err)
			}
			// A join record of another project that this amq cannot check: it
			// decodes, but its schema is newer, so it may hold any seat on this
			// computer.
			otherBase := filepath.Join(t.TempDir(), ".agent-mail")
			otherRoot := filepath.Join(otherBase, "demo")
			if err := fsq.EnsureRootDirs(otherRoot); err != nil {
				t.Fatal(err)
			}
			rootID, baseID := treeIdentityTokens(otherRoot, otherBase)
			var recordPath string
			if harness == launch.ClaudeProvider {
				session := "cccccccc-cccc-cccc-cccc-cccccccccccc"
				identity := harnessidentity.Identity{Root: otherRoot, BaseRoot: otherBase, Session: "demo", Me: "alpha", RootID: rootID, BaseRootID: baseID}
				if _, err := harnessidentity.ClaudeBind(harnessidentity.ClaudeRecord{ClaudeSession: session, ConfigDir: filepath.Join(home, ".claude"), Identity: identity}, func(harnessidentity.ClaudeRecord) bool { return true }); err != nil {
					t.Fatal(err)
				}
				recordPath = filepath.Join(home, ".amq", "claude-sessions", "sessions", session+".json")
			} else {
				record := harnessidentity.CodexRecord{Thread: "dddddddd-dddd-dddd-dddd-dddddddddddd", CodexHome: filepath.Join(home, ".codex"), Root: otherRoot, BaseRoot: otherBase, Session: "demo", Me: "alpha", RootID: rootID, BaseRootID: baseID}
				if _, err := harnessidentity.CodexBind(record, func(harnessidentity.CodexRecord) bool { return true }); err != nil {
					t.Fatal(err)
				}
				recordPath = filepath.Join(home, ".amq", "codex-threads", "threads", record.Thread+".json")
			}
			raiseRecordSchema(t, recordPath)
			out, err := callSessionRemove("--root", fixture.base, "--json", "demo")
			if GetExitCode(err) != ExitActionRequired || !strings.Contains(out, "join_unverified") || !strings.Contains(err.Error(), recordPath) ||
				!strings.Contains(err.Error(), "Inspect it first") {
				t.Fatalf("newer %s record refusal = %v (%s)", harness, err, out)
			}
			assertSessionRemoveRefusalUnchanged(t, fixture)
		})
	}
}

func TestSessionRemoveRefusesDamagedExecRecord(t *testing.T) {
	for _, damage := range []string{"unreadable", "newer schema", "another key"} {
		t.Run(damage, func(t *testing.T) {
			fixture := newSessionRemoveTestFixture(t, "demo", "alpha")
			fixture.publishExitedSeat(t, "alpha", launch.ClaudeProvider)
			home, err := os.UserHomeDir()
			if err != nil {
				t.Fatal(err)
			}
			records, err := filepath.Glob(filepath.Join(home, ".amq", "exec-records", "records", "*.json"))
			if err != nil || len(records) != 1 {
				t.Fatalf("exec records = %v, %v", records, err)
			}
			// A process record that cannot be read may name a live seat.
			recordPath := records[0]
			switch damage {
			case "newer schema":
				raiseRecordSchema(t, recordPath)
			case "another key":
				recordPath = filepath.Join(filepath.Dir(recordPath), "0123456789abcdef0123456789abcdef.json")
				if err := os.Rename(records[0], recordPath); err != nil {
					t.Fatal(err)
				}
			default:
				if err := os.WriteFile(recordPath, []byte("{"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			out, err := callSessionRemove("--root", fixture.base, "--json", "demo")
			if GetExitCode(err) != ExitActionRequired || !strings.Contains(out, "runtime_unverified") || !strings.Contains(err.Error(), recordPath) ||
				!strings.Contains(err.Error(), "Inspect it first") || !strings.Contains(err.Error(), "repair or move it, then retry.") {
				t.Fatalf("damaged exec record refusal = %v (%s)", err, out)
			}
			assertSessionRemoveRefusalUnchanged(t, fixture)
		})
	}
}

func TestSessionRemoveStaleResumeOwnerLockIsExited(t *testing.T) {
	fixture := newSessionRemoveTestFixture(t, "demo", "alpha")
	holder, exit := startCloseStopSeat(t)
	sessionID, err := getWakeProcessSID(holder.PID)
	if err != nil {
		t.Fatal(err)
	}
	owner := wakeOwner{PID: holder.PID, ProcessStart: holder.ProcessStart, BootID: holder.BootID, SessionID: sessionID}
	writeOwnerBoundWakeForTest(t, fixture.root, "alpha", "0123456789abcdef0123456789abcdef", owner, 61616)
	exit()
	out, err := callSessionRemove("--root", fixture.base, "--json", "demo")
	if err != nil {
		t.Fatalf("stale resume owner: %v (%s)", err, out)
	}
	result := decodeSessionRemoveResult(t, out)
	if result.Seats[0].State != "exited" || result.Seats[0].Evidence != "wake_process" {
		t.Fatalf("stale resume owner result = %+v", result.Seats)
	}
}

func TestSessionRemoveRefusesSessionCompanions(t *testing.T) {
	for _, tc := range []struct {
		name string
		path string
	}{
		{name: "remote", path: filepath.Join("extensions", "remote", "v1", "owner.lock")},
		{name: "bridge", path: filepath.Join("bridge", "up.pid")},
		{name: "chat watch", path: filepath.Join("extensions", "chat-watch", "run.lock")},
		{name: "acp", path: filepath.Join("agents", "alpha", "extensions", "acp-host", "host.lock")},
		{name: "user acp", path: filepath.Join("agents", "user", "extensions", "acp-host", "host.lock")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := newSessionRemoveTestFixture(t, "demo", "alpha")
			if err := os.MkdirAll(filepath.Dir(filepath.Join(fixture.root, tc.path)), 0o700); err != nil {
				t.Fatal(err)
			}
			release, held, err := lock.TryExclusive(filepath.Join(fixture.root, tc.path))
			if err != nil || !held {
				t.Fatalf("hold companion: held=%v, %v", held, err)
			}
			defer release()
			out, err := callSessionRemove("--root", fixture.base, "--json", "demo")
			if GetExitCode(err) != ExitActionRequired || !strings.Contains(out, "companion_live") || !strings.Contains(out, tc.path) {
				t.Fatalf("companion refusal = %v (%s)", err, out)
			}
			assertSessionRemoveRefusalUnchanged(t, fixture)
		})
	}
}

func TestSessionRemoveAllowsSiblingCompanion(t *testing.T) {
	fixture := newSessionRemoveTestFixture(t, "demo", "alpha")
	if _, err := provisionCoopSession(fixture.base, "other", []string{"beta"}, "", ""); err != nil {
		t.Fatal(err)
	}
	lockPath := filepath.Join(fixture.base, "other", "extensions", "remote", "v1", "owner.lock")
	if err := os.MkdirAll(filepath.Dir(lockPath), 0o700); err != nil {
		t.Fatal(err)
	}
	release, held, err := lock.TryExclusive(lockPath)
	if err != nil || !held {
		t.Fatalf("hold sibling companion: held=%v, %v", held, err)
	}
	defer release()
	out, err := callSessionRemove("--root", fixture.base, "--json", "demo")
	if err != nil {
		t.Fatalf("sibling companion blocked removal: %v (%s)", err, out)
	}
}

func TestSessionRemoveRefusesUserWake(t *testing.T) {
	fixture := newSessionRemoveTestFixture(t, "demo", "alpha")
	holder, exit := startCloseStopSeat(t)
	defer exit()
	sessionID, err := getWakeProcessSID(holder.PID)
	if err != nil {
		t.Fatal(err)
	}
	owner := wakeOwner{PID: holder.PID, ProcessStart: holder.ProcessStart, BootID: holder.BootID, SessionID: sessionID}
	writeOwnerBoundWakeForTest(t, fixture.root, "user", "0123456789abcdef0123456789abcdef", owner, 61616)
	out, err := callSessionRemove("--root", fixture.base, "--json", "demo")
	if GetExitCode(err) != ExitActionRequired || !strings.Contains(out, "user_wake_live") {
		t.Fatalf("user wake refusal = %v (%s)", err, out)
	}
	assertSessionRemoveRefusalUnchanged(t, fixture)
}

func TestSessionRemoveChecksSiblingRequests(t *testing.T) {
	for _, answered := range []bool{false, true} {
		t.Run(fmt.Sprintf("answered=%v", answered), func(t *testing.T) {
			fixture := newSessionRemoveTestFixture(t, "demo", "alpha")
			fixture.publishExitedSeat(t, "alpha", launch.ClaudeProvider)
			if _, err := provisionCoopSession(fixture.base, "other", []string{"bob"}, "", ""); err != nil {
				t.Fatal(err)
			}
			configureSendTestRoot(t, filepath.Join(fixture.base, "other"), "bob")
			question := runSendJSONForTest(t, "--root", fixture.base, "--from-session", "other", "--me", "bob", "--session", "demo", "--to", "alpha", "--kind", "question", "--body", "wait", "--json")
			if answered {
				if _, err := captureEnvStdout(t, func() error {
					return runReply([]string{"--root", fixture.root, "--me", "alpha", "--id", question["id"].(string), "--kind", "answer", "--body", "done", "--json"})
				}); err != nil {
					t.Fatal(err)
				}
				for _, target := range []struct{ root, me string }{{fixture.root, "alpha"}, {filepath.Join(fixture.base, "other"), "bob"}} {
					if _, err := captureEnvStdout(t, func() error {
						return runDrain([]string{"--root", target.root, "--me", target.me, "--json"})
					}); err != nil {
						t.Fatal(err)
					}
				}
			}
			out, err := callSessionRemove("--root", fixture.base, "--json", "demo")
			if !answered {
				if GetExitCode(err) != ExitActionRequired || !strings.Contains(out, "cross_session_request") {
					t.Fatalf("open sibling request = %v (%s)", err, out)
				}
				assertSessionRemoveRefusalUnchanged(t, fixture)
			} else if err != nil {
				t.Fatalf("answered sibling request blocked removal: %v (%s)", err, out)
			}
		})
	}
}

func TestSessionRemoveIgnoresOpenRequestOfAnotherSession(t *testing.T) {
	fixture := newSessionRemoveTestFixture(t, "demo", "alpha")
	fixture.publishExitedSeat(t, "alpha", launch.ClaudeProvider)
	other, err := provisionCoopSession(fixture.base, "other", []string{"bob", "carol"}, "", "")
	if err != nil {
		t.Fatal(err)
	}
	configureSendTestRoot(t, other, "bob", "carol")
	// Review finding: PR #2944 review point 5: the scan after the archive
	// counted the open request of another session as late activity, so a
	// good removal ended with exit 6 late_delivery.
	runSendJSONForTest(t, "--root", other, "--me", "bob", "--to", "carol", "--kind", "todo", "--body", "their work", "--json")
	out, err := callSessionRemove("--root", fixture.base, "--json", "demo")
	if err != nil || decodeSessionRemoveResult(t, out).Outcome != "removed" {
		t.Fatalf("removal beside another session's open request = %v (%s)", err, out)
	}
}

func TestSessionRemoveRefusesWhenASiblingMessageCannotBeRead(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads a file without read permission")
	}
	fixture := newSessionRemoveTestFixture(t, "demo", "alpha")
	fixture.publishExitedSeat(t, "alpha", launch.ClaudeProvider)
	other, err := provisionCoopSession(fixture.base, "other", []string{"bob", "carol"}, "", "")
	if err != nil {
		t.Fatal(err)
	}
	configureSendTestRoot(t, other, "bob", "carol")
	id := runSendJSONForTest(t, "--root", other, "--me", "bob", "--to", "carol", "--kind", "status", "--notify", "passive", "--body", "theirs", "--json")["id"].(string)
	// A message of another session that cannot be read may name this session.
	for _, path := range []string{
		filepath.Join(other, "agents", "bob", "outbox", "sent", id+".md"),
		filepath.Join(other, "agents", "carol", "inbox", "new", id+".md"),
	} {
		if err := os.Chmod(path, 0); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(path, 0o600) })
	}
	out, err := callSessionRemove("--root", fixture.base, "--json", "demo")
	if GetExitCode(err) != ExitActionRequired || !strings.Contains(out, "requests_unverified") || !strings.Contains(err.Error(), id) {
		t.Fatalf("removal beside an unreadable sibling message = %v (%s)", err, out)
	}
}

// removedSessionWithReferencedMail provisions session old with carol and dave,
// lets carol send dave a local status, calls send with carol and that status
// ID while the status still exists, and then removes old. Messages sent by
// send that refer to the status then have a missing reference.
func (f sessionRemoveTestFixture) removedSessionWithReferencedMail(t *testing.T, send func(old, local string)) {
	t.Helper()
	old, err := provisionCoopSession(f.base, "old", []string{"carol", "dave"}, "", "")
	if err != nil {
		t.Fatal(err)
	}
	configureSendTestRoot(t, old, "carol", "dave")
	local := runSendJSONForTest(t, "--root", old, "--me", "carol", "--to", "dave", "--kind", "status", "--notify", "passive", "--body", "local", "--json")["id"].(string)
	send(old, local)
	for _, me := range []string{"carol", "dave"} {
		if _, err := captureEnvStdout(t, func() error { return runDrain([]string{"--root", old, "--me", me, "--json"}) }); err != nil {
			t.Fatal(err)
		}
	}
	if out, err := callSessionRemove("--root", f.base, "--confirm-exited", "carol,dave", "--json", "old"); err != nil {
		t.Fatalf("remove session old: %v (%s)", err, out)
	}
}

func TestSessionRemoveIgnoresMissingReferencesThatChangeNoRequest(t *testing.T) {
	fixture := newSessionRemoveTestFixture(t, "demo", "alpha")
	fixture.publishExitedSeat(t, "alpha", launch.ClaudeProvider)
	other, err := provisionCoopSession(fixture.base, "other", []string{"bob"}, "", "")
	if err != nil {
		t.Fatal(err)
	}
	configureSendTestRoot(t, other, "bob")
	// Review finding: PR #2944 review point 6: one missing reference in any
	// session blocked every removal. Here an answered question in session
	// other and a status in this session refer to a message of a removed
	// session; neither can change a request of this session.
	fixture.removedSessionWithReferencedMail(t, func(old, local string) {
		question := runSendJSONForTest(t, "--root", fixture.base, "--from-session", "old", "--me", "carol", "--session", "other", "--to", "bob", "--refs", local, "--kind", "question", "--body", "wait", "--json")["id"].(string)
		if _, err := captureEnvStdout(t, func() error {
			return runReply([]string{"--root", other, "--me", "bob", "--id", question, "--kind", "answer", "--body", "done", "--json"})
		}); err != nil {
			t.Fatal(err)
		}
		runSendJSONForTest(t, "--root", fixture.base, "--from-session", "old", "--me", "carol", "--session", "demo", "--to", "alpha", "--refs", local, "--kind", "status", "--notify", "passive", "--body", "context", "--json")
		for _, target := range []struct{ root, me string }{{other, "bob"}, {fixture.root, "alpha"}} {
			if _, err := captureEnvStdout(t, func() error { return runDrain([]string{"--root", target.root, "--me", target.me, "--json"}) }); err != nil {
				t.Fatal(err)
			}
		}
	})
	if out, err := callSessionRemove("--root", fixture.base, "--json", "demo"); err != nil || decodeSessionRemoveResult(t, out).Outcome != "removed" {
		t.Fatalf("removal beside missing references = %v (%s)", err, out)
	}
}

func TestSessionRemoveNamesTheMissingReferenceOfItsRequest(t *testing.T) {
	fixture := newSessionRemoveTestFixture(t, "demo", "alpha")
	fixture.publishExitedSeat(t, "alpha", launch.ClaudeProvider)
	var question, missing string
	fixture.removedSessionWithReferencedMail(t, func(old, local string) {
		missing = local
		question = runSendJSONForTest(t, "--root", fixture.base, "--from-session", "old", "--me", "carol", "--session", "demo", "--to", "alpha", "--refs", local, "--kind", "question", "--body", "wait", "--json")["id"].(string)
		if _, err := captureEnvStdout(t, func() error {
			return runReply([]string{"--root", fixture.root, "--me", "alpha", "--id", question, "--kind", "answer", "--body", "done", "--json"})
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := captureEnvStdout(t, func() error { return runDrain([]string{"--root", fixture.root, "--me", "alpha", "--json"}) }); err != nil {
			t.Fatal(err)
		}
	})
	// Review finding: PR #2944 review point 6: the refusal named no message.
	// A question to this session whose lineage is lost can be an open request.
	out, err := callSessionRemove("--root", fixture.base, "--json", "demo")
	if GetExitCode(err) != ExitActionRequired || !strings.Contains(out, "requests_unverified") ||
		!strings.Contains(err.Error(), question) || !strings.Contains(err.Error(), `session "old"`) || !strings.Contains(err.Error(), missing) ||
		!strings.Contains(err.Error(), filepath.Join(fixture.root, "agents", "alpha", "inbox", "cur", question+".md")) || !strings.Contains(err.Error(), "Restore the missing message when a session archive holds it, or move that file out of the queue when it needs no more work, then run "+newWakeRemedy("amq", "session", "remove", "--root", fixture.base, "demo").String()+" again.") ||
		!strings.Contains(err.Error(), "Run amq thread open --root "+shellQuoteArg(fixture.root)+" --max-age 0 to inspect it.") {
		t.Fatalf("refusal for a lost lineage = %v (%s)", err, out)
	}
	assertSessionRemoveRefusalUnchanged(t, fixture)
	inspect, err := captureEnvStdout(t, func() error { return runThreadOpen([]string{"--root", fixture.root, "--max-age", "0"}) })
	if err != nil || !strings.Contains(inspect, "unresolved: "+question+" from carol refers to missing "+missing) {
		t.Fatalf("printed inspect command = %v (%s)", err, inspect)
	}
}

func TestSessionRemoveNamesTheLostLineageOfItsQuestionWithoutACopy(t *testing.T) {
	fixture := newSessionRemoveTestFixture(t, "demo", "alpha")
	fixture.publishExitedSeat(t, "alpha", launch.ClaudeProvider)
	other, err := provisionCoopSession(fixture.base, "other", []string{"bob"}, "", "")
	if err != nil {
		t.Fatal(err)
	}
	configureSendTestRoot(t, other, "bob")
	var question string
	fixture.removedSessionWithReferencedMail(t, func(old, local string) {
		question = runSendJSONForTest(t, "--root", fixture.base, "--from-session", "demo", "--me", "alpha", "--session", "other", "--to", "bob", "--refs", local, "--kind", "question", "--notify", "passive", "--body", "wait", "--json")["id"].(string)
	})
	// History cleanup removes the copy of the question in this session. Its
	// reply address still names this session.
	if _, err := captureEnvStdout(t, func() error {
		return runCleanup([]string{"--history-max-size", "1B", "--root", fixture.root, "--yes"})
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(fixture.root, "agents", "alpha", "outbox", "sent", question+".md")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("sent copy after cleanup: %v", err)
	}
	out, err := callSessionRemove("--root", fixture.base, "--json", "demo")
	if GetExitCode(err) != ExitActionRequired || !strings.Contains(out, "requests_unverified") || !strings.Contains(err.Error(), question) ||
		!strings.Contains(err.Error(), "Run amq thread open --root "+shellQuoteArg(other)+" --max-age 0 to inspect it.") {
		t.Fatalf("refusal for a lost lineage without a copy here = %v (%s)", err, out)
	}
}

func TestSessionRemoveAmbiguousEffectRefusesOnlyInTheSession(t *testing.T) {
	for _, tc := range []struct {
		name, session string
		seats         []string
		refuses       bool
	}{
		{name: "another session", session: "other", seats: []string{"alpha"}},
		{name: "this session", session: "demo", seats: []string{"bob", "carol"}, refuses: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := newSessionRemoveTestFixture(t, "demo", tc.seats...)
			for _, handle := range tc.seats {
				fixture.publishExitedSeat(t, handle, launch.ClaudeProvider)
			}
			root := fixture.root
			if tc.session != "demo" {
				var err error
				if root, err = provisionCoopSession(fixture.base, tc.session, []string{"bob", "carol"}, "", ""); err != nil {
					t.Fatal(err)
				}
				configureSendTestRoot(t, root, "bob", "carol")
			}
			// Two todos on one thread, then a done status without refs: the
			// status can close either todo.
			for _, body := range []string{"first", "second"} {
				runSendJSONForTest(t, "--root", root, "--me", "bob", "--to", "carol", "--kind", "todo", "--notify", "passive", "--body", body, "--json")
			}
			done := runSendJSONForTest(t, "--root", root, "--me", "carol", "--to", "bob", "--kind", "status", "--labels", "done", "--notify", "passive", "--body", "done", "--json")["id"].(string)
			for _, me := range []string{"bob", "carol"} {
				if _, err := captureEnvStdout(t, func() error { return runDrain([]string{"--root", root, "--me", me, "--json"}) }); err != nil {
					t.Fatal(err)
				}
			}
			out, err := callSessionRemove("--root", fixture.base, "--json", "demo")
			refused := GetExitCode(err) == ExitActionRequired && strings.Contains(out, "requests_unverified") && strings.Contains(err.Error(), done+` in session "`+tc.session+`" has an ambiguous effect`)
			if refused != tc.refuses || !tc.refuses && (err != nil || decodeSessionRemoveResult(t, out).Outcome != "removed") {
				t.Fatalf("removal with an ambiguous message in session %s = %v (%s)", tc.session, err, out)
			}
		})
	}
}

func TestSessionRemoveCrossProjectQuestionClosesInTheAskingSession(t *testing.T) {
	for _, closer := range []string{"answer", "withdrawal", "answer to a nudge"} {
		t.Run(closer, func(t *testing.T) {
			fixture := newSessionRemoveTestFixture(t, "demo", "alpha")
			fixture.publishExitedSeat(t, "alpha", launch.ClaudeProvider)
			peerRoot := fixture.addPeerProject(t)
			// Review finding: a question to another project refused the removal
			// for ever and named a reply that cannot help. Its receiver is
			// outside the roots that removal scans, so only the answer or the
			// withdrawal in this session closes it.
			id := runSendJSONForTest(t, "--root", fixture.root, "--me", "alpha", "--to", "bob", "--project", "peer", "--kind", "question", "--body", "wait", "--json")["id"].(string)
			out, err := callSessionRemove("--root", fixture.base, "--json", "demo")
			if GetExitCode(err) != ExitActionRequired || !strings.Contains(out, "cross_session_request") ||
				!strings.Contains(err.Error(), "AMQ cannot read there whether it is closed") || strings.Contains(err.Error(), "amq reply") {
				t.Fatalf("cross-project request refusal = %v (%s)", err, out)
			}
			assertSessionRemoveRefusalUnchanged(t, fixture)
			if closer == "withdrawal" {
				runSendJSONForTest(t, "--root", fixture.root, "--me", "alpha", "--to", "bob", "--project", "peer", "--refs", id, "--kind", "status", "--notify", "passive", "--labels", "withdrawn", "--body", "not needed", "--json")
			} else {
				if closer == "answer to a nudge" {
					id = runSendJSONForTest(t, "--root", fixture.root, "--me", "alpha", "--to", "bob", "--project", "peer", "--refs", id, "--kind", "status", "--notify", "wake", "--body", "still open", "--json")["id"].(string)
					if out, err := callSessionRemove("--root", fixture.base, "--json", "demo"); GetExitCode(err) != ExitActionRequired || !strings.Contains(out, "cross_session_request") {
						t.Fatalf("removal after the nudge alone = %v (%s)", err, out)
					}
				}
				if _, err := captureEnvStdout(t, func() error {
					return runReply([]string{"--root", peerRoot, "--me", "bob", "--id", id, "--kind", "answer", "--body", "done", "--json"})
				}); err != nil {
					t.Fatal(err)
				}
				if _, err := captureEnvStdout(t, func() error {
					return runDrain([]string{"--root", fixture.root, "--me", "alpha", "--json"})
				}); err != nil {
					t.Fatal(err)
				}
			}
			if out, err := callSessionRemove("--root", fixture.base, "--json", "demo"); err != nil {
				t.Fatalf("removal after the %s: %v (%s)", closer, err, out)
			}
		})
	}
}

func TestSessionRemoveLocalSeatWithTheRoutedHandleDoesNotCloseTheRequest(t *testing.T) {
	for _, closer := range []string{"answer", "withdrawal", "answer to the question itself"} {
		t.Run(closer, func(t *testing.T) {
			fixture := newSessionRemoveTestFixture(t, "demo", "alpha", "bob")
			fixture.publishExitedSeat(t, "alpha", launch.ClaudeProvider)
			peerRoot := fixture.addPeerProject(t)
			// The local seat bob is not the receiver bob of the other project:
			// its answer to a follow-up or to the question itself, or a
			// withdrawal sent to it, leaves the question to the other project open.
			question := runSendJSONForTest(t, "--root", fixture.root, "--me", "alpha", "--to", "bob", "--project", "peer", "--kind", "question", "--body", "wait", "--json")["id"].(string)
			switch closer {
			case "answer to the question itself":
				runSendJSONForTest(t, "--root", fixture.root, "--me", "bob", "--to", "alpha", "--refs", question, "--kind", "answer", "--body", "not mine", "--json")
			case "withdrawal":
				local := runSendJSONForTest(t, "--root", fixture.root, "--me", "alpha", "--to", "bob", "--refs", question, "--kind", "question", "--body", "local", "--json")["id"].(string)
				runSendJSONForTest(t, "--root", fixture.root, "--me", "alpha", "--to", "bob", "--refs", local, "--kind", "status", "--notify", "passive", "--labels", "withdrawn", "--body", "not needed", "--json")
			default:
				local := runSendJSONForTest(t, "--root", fixture.root, "--me", "alpha", "--to", "bob", "--refs", question, "--kind", "question", "--body", "local", "--json")["id"].(string)
				if _, err := captureEnvStdout(t, func() error {
					return runReply([]string{"--root", fixture.root, "--me", "bob", "--id", local, "--kind", "answer", "--body", "local answer", "--json"})
				}); err != nil {
					t.Fatal(err)
				}
			}
			drain := func(root, me string) {
				if _, err := captureEnvStdout(t, func() error {
					return runDrain([]string{"--root", root, "--me", me, "--json"})
				}); err != nil {
					t.Fatal(err)
				}
			}
			drain(fixture.root, "alpha")
			drain(fixture.root, "bob")
			out, err := callSessionRemove("--root", fixture.base, "--confirm-exited", "bob", "--json", "demo")
			if GetExitCode(err) != ExitActionRequired || !strings.Contains(out, "cross_session_request") || !strings.Contains(err.Error(), question) {
				t.Fatalf("removal after the local %s = %v (%s)", closer, err, out)
			}
			assertSessionRemoveRefusalUnchanged(t, fixture)
			if _, err := captureEnvStdout(t, func() error {
				return runReply([]string{"--root", peerRoot, "--me", "bob", "--id", question, "--kind", "answer", "--body", "done", "--json"})
			}); err != nil {
				t.Fatal(err)
			}
			drain(fixture.root, "alpha")
			if out, err := callSessionRemove("--root", fixture.base, "--confirm-exited", "bob", "--json", "demo"); err != nil {
				t.Fatalf("removal after the answer from the other project: %v (%s)", err, out)
			}
		})
	}
}

func TestSessionRemoveAnsweredQuestionToRemovedSibling(t *testing.T) {
	fixture := newSessionRemoveTestFixture(t, "demo", "alpha")
	fixture.publishExitedSeat(t, "alpha", launch.ClaudeProvider)
	other := filepath.Join(fixture.base, "other")
	if _, err := provisionCoopSession(fixture.base, "other", []string{"bob"}, "", ""); err != nil {
		t.Fatal(err)
	}
	configureSendTestRoot(t, other, "bob")
	// Review finding: after the answered sibling was removed, the question
	// refused the removal of the asking session for ever.
	id := runSendJSONForTest(t, "--root", fixture.base, "--from-session", "demo", "--me", "alpha", "--session", "other", "--to", "bob", "--kind", "question", "--body", "wait", "--json")["id"].(string)
	if _, err := captureEnvStdout(t, func() error {
		return runReply([]string{"--root", other, "--me", "bob", "--id", id, "--kind", "answer", "--body", "done", "--json"})
	}); err != nil {
		t.Fatal(err)
	}
	for _, target := range []struct{ root, me string }{{fixture.root, "alpha"}, {other, "bob"}} {
		if _, err := captureEnvStdout(t, func() error {
			return runDrain([]string{"--root", target.root, "--me", target.me, "--json"})
		}); err != nil {
			t.Fatal(err)
		}
	}
	if out, err := callSessionRemove("--root", fixture.base, "--confirm-exited", "bob", "--json", "other"); err != nil {
		t.Fatalf("remove the answered sibling: %v (%s)", err, out)
	}
	if out, err := callSessionRemove("--root", fixture.base, "--json", "demo"); err != nil {
		t.Fatalf("removal after the sibling was removed: %v (%s)", err, out)
	}
}

func TestSessionRemoveRefusesOpenDispatch(t *testing.T) {
	fixture := newSessionRemoveTestFixture(t, "demo", "alpha")
	dispatchResult(t, fixture.root, dispatchTool, "assign", "work-1", "--me", "user", "--to", "alpha", "--body", "Build", "--tracker", "none")
	out, err := callSessionRemove("--root", fixture.base, "--json", "demo")
	remedy := decodeSessionRemoveResult(t, out).Remedy
	if GetExitCode(err) != ExitActionRequired || !strings.Contains(out, "open_dispatch") || !strings.Contains(remedy, "amq dispatch finish work-1 --root ") {
		t.Fatalf("dispatch refusal = %v (%s)", err, out)
	}
	assertSessionRemoveRefusalUnchanged(t, fixture)
	// Review finding: the printed finish command named no root, so it failed
	// from the owner terminal with "no retained assignment".
	_, command, _ := strings.Cut(remedy, "with: ")
	args := splitShellWordsForTest(t, command)
	if len(args) < 3 || args[0] != "amq" || args[1] != "dispatch" {
		t.Fatalf("printed command = %q", command)
	}
	// The printed finish command auto-detects bd. Its detached metrics
	// writer can race cleanup of the test home (b1rv).
	t.Setenv("PATH", t.TempDir())
	if _, err := captureEnvStdout(t, func() error { return runDispatch(args[2:]) }); err != nil {
		t.Fatalf("printed command %q: %v", command, err)
	}
	if _, err := captureEnvStdout(t, func() error {
		return runDrain([]string{"--root", fixture.root, "--me", "alpha", "--json"})
	}); err != nil {
		t.Fatal(err)
	}
	if out, err := callSessionRemove("--root", fixture.base, "--confirm-exited", "alpha", "--json", "demo"); err != nil {
		t.Fatalf("removal after the printed finish: %v (%s)", err, out)
	}
}

// splitShellWordsForTest splits a printed command line whose arguments are
// plain words or single-quoted words without embedded quotes.
func splitShellWordsForTest(t *testing.T, line string) []string {
	t.Helper()
	var words []string
	var word strings.Builder
	inWord, quoted := false, false
	for _, r := range line {
		switch {
		case r == '\'':
			quoted, inWord = !quoted, true
		case r == ' ' && !quoted:
			if inWord {
				words = append(words, word.String())
			}
			word.Reset()
			inWord = false
		default:
			word.WriteRune(r)
			inWord = true
		}
	}
	if quoted {
		t.Fatalf("unterminated quote in %q", line)
	}
	if inWord {
		words = append(words, word.String())
	}
	return words
}

func TestSessionRemoveRealProcessRefusalThenRetry(t *testing.T) {
	fixture := newSessionRemoveTestFixture(t, "demo", "alpha")
	holder, exit := startCloseStopSeat(t)
	start, err := launch.ProcessStartUnix(holder)
	if err != nil {
		t.Fatal(err)
	}
	// coop exec writes identity.json before the exec record.
	fixture.publishSeatIdentity(t, "alpha", launch.ClaudeProvider)
	rootID, baseID := treeIdentityTokens(fixture.root, fixture.base)
	if err := harnessidentity.ExecPublish(harnessidentity.ExecRecord{
		Harness: launch.ClaudeProvider, Holder: holder, StartUnix: start,
		Root: fixture.root, BaseRoot: fixture.base, Session: "demo", Me: "alpha", RootID: rootID, BaseRootID: baseID,
	}); err != nil {
		t.Fatal(err)
	}

	out, err := callSessionRemove("--root", fixture.base, "--json", "demo")
	want := "Seat alpha is live (exec_record). Exit it in its terminal, then run " + newWakeRemedy("amq", "session", "remove", "--root", fixture.base, "demo").String() + " again."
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
	if result.Outcome != "removed" || len(result.Seats) != 1 || result.Seats[0].State != "exited" {
		t.Fatalf("retry result = %+v", result)
	}
}

func TestSessionRemoveArchiveSyncFailureNamesTeamClose(t *testing.T) {
	for _, origin := range []string{team.OriginDeclared, team.OriginLaunched} {
		t.Run(origin, func(t *testing.T) {
			fixture := newSessionRemoveTestFixture(t, "demo", "alpha", "beta")
			want := "Run " + newWakeRemedy("amq", "team", "close", "--root", fixture.base, "demo").String() + " to close its declaration."
			if origin == team.OriginLaunched {
				want = "Run " + newWakeRemedy("amq", "session", "remove", "--root", fixture.base, "demo").String() + " to close its team record."
			}
			fixture.publishExitedSeat(t, "alpha", launch.ClaudeProvider)
			fixture.publishExitedSeat(t, "beta", launch.CodexProvider)
			fixture.recordTeam(t, origin)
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
			if GetExitCode(err) != ExitActionRequired || !strings.Contains(out, "archive_sync_failed") || !strings.Contains(err.Error(), want) {
				t.Fatalf("archive sync failure = %v (%s)", err, out)
			}
			result := decodeSessionRemoveResult(t, out)
			if result.Outcome != "archived" || result.ArchivePath == "" {
				t.Fatalf("archive sync result = %+v", result)
			}
			if _, err := os.Stat(result.ArchivePath); err != nil {
				t.Fatalf("archive was not preserved: %v", err)
			}
		})
	}
}

func TestSessionRemoveReportsPublishedAndFailedWithdrawals(t *testing.T) {
	fixture := newSessionRemoveTestFixture(t, "demo", "alpha", "beta")
	fixture.publishExitedSeat(t, "alpha", launch.ClaudeProvider)
	fixture.publishExitedSeat(t, "beta", launch.CodexProvider)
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
	retry := "Fix that, then run " + newWakeRemedy("amq", "session", "remove", "--root", fixture.base, "demo").String() + " again."
	result := decodeSessionRemoveResult(t, out)
	if GetExitCode(err) != ExitActionRequired || !strings.Contains(out, "withdrawal_failed") || !strings.Contains(err.Error(), retry) ||
		!strings.Contains(result.Remedy, retry) {
		t.Fatalf("withdrawal failure = %v (%s)", err, out)
	}
	if len(result.Withdrawals) != 2 || result.Withdrawals[0].MessageID == "" || result.Withdrawals[1].MessageID != "" ||
		len(result.Withdrawals[1].OpenerIDs) != 1 || result.Withdrawals[1].OpenerIDs[0] != question["id"].(string) {
		t.Fatalf("withdrawal failure result = %+v", result.Withdrawals)
	}
	if _, err := os.Stat(fixture.root); err != nil {
		t.Fatalf("withdrawal failure archived root: %v", err)
	}
	blocked := fsq.AgentInboxNew(fixture.root, "user")
	if err := os.Remove(blocked); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(blocked, 0o700); err != nil {
		t.Fatal(err)
	}
	out, err = callSessionRemove("--root", fixture.base, "--json", "demo")
	if err != nil {
		t.Fatalf("retry failed withdrawal: %v (%s)", err, out)
	}
	if got := len(decodeSessionRemoveResult(t, out).Withdrawals); got != 1 {
		t.Fatalf("retry repeated a completed withdrawal group: %d groups", got)
	}
}

func TestSessionRemoveRefusesRequestOpenedDuringWithdrawal(t *testing.T) {
	fixture := newSessionRemoveTestFixture(t, "demo", "alpha", "beta")
	fixture.publishExitedSeat(t, "alpha", launch.ClaudeProvider)
	fixture.publishExitedSeat(t, "beta", launch.CodexProvider)
	runSendJSONForTest(t, "--root", fixture.root, "--me", "alpha", "--to", "user", "--kind", "question", "--body", "withdraw me", "--json")
	// A peer request opens while removal withdraws the requests it planned.
	previous := beforeThreadSettleReplyLock
	beforeThreadSettleReplyLock = func() {
		beforeThreadSettleReplyLock = previous
		runSendJSONForTest(t, "--root", fixture.root, "--me", "alpha", "--to", "beta", "--kind", "todo", "--body", "late peer work", "--json")
	}
	t.Cleanup(func() { beforeThreadSettleReplyLock = previous })
	retry := "Run " + newWakeRemedy("amq", "session", "remove", "--root", fixture.base, "demo").String() + " again."
	out, err := callSessionRemove("--root", fixture.base, "--json", "demo")
	result := decodeSessionRemoveResult(t, out)
	if GetExitCode(err) != ExitActionRequired || !strings.Contains(out, "withdrawal_incomplete") || !strings.Contains(err.Error(), retry) ||
		!strings.Contains(result.Remedy, retry) {
		t.Fatalf("request opened during withdrawal = %v (%s)", err, out)
	}
	if _, err := os.Stat(fixture.root); err != nil {
		t.Fatalf("session was archived: %v", err)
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
	want := "Seat alpha is live (exec_record). Exit it in its terminal, then run " + newWakeRemedy("amq", "session", "remove", "--root", fixture.base, "demo").String() + " again."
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
	// Review finding: PR #2944 review: a dry run said that it withdrew the
	// requests, but it withdraws nothing.
	if err != nil || !strings.Contains(out, "user unread 1") || !strings.Contains(out, "; would withdraw 1 requests in 1 groups;") {
		t.Fatalf("text user unread = %v (%s)", err, out)
	}
	out, err = callSessionRemove("--root", fixture.base, "--dry-run", "--json", "demo")
	if err != nil || decodeSessionRemoveResult(t, out).UserUnread != 1 {
		t.Fatalf("JSON user unread = %v (%s)", err, out)
	}
	out, err = callSessionRemove("--root", fixture.base, "demo")
	if err != nil || !strings.Contains(out, `Removed session "demo"`) || !strings.Contains(out, "; withdrew 1 requests in 1 groups; user unread 1;") {
		t.Fatalf("text removal = %v (%s)", err, out)
	}
}
