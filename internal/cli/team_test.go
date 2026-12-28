package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/config"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/sessionguard"
	"github.com/avivsinai/agent-message-queue/internal/team"
)

func teamCLIFixture(t *testing.T, name, origin string) (string, team.Record) {
	t.Helper()
	base := t.TempDir()
	t.Setenv(envMe, reservedHumanHandle)
	// Declare authority before selecting a child session. A filesystem child
	// without a base pin is not a published session.
	t.Setenv(envBaseRoot, base)
	child := filepath.Join(base, name)
	for _, path := range []string{base, child} {
		if err := fsq.EnsureRootDirs(path); err != nil {
			t.Fatal(err)
		}
	}
	lead, coder := name+"-lead", name+"-1"
	if origin == team.OriginDeclared {
		lead, coder = "director", "writer"
	}
	if err := config.WriteConfig(filepath.Join(base, "meta", "config.json"), config.Config{Version: 1}, false); err != nil {
		t.Fatal(err)
	}
	if err := config.WriteConfig(filepath.Join(child, "meta", "config.json"), config.Config{Version: 1, Agents: []string{lead, coder}}, false); err != nil {
		t.Fatal(err)
	}
	repo := filepath.Join(filepath.Dir(base), "repository")
	if err := os.MkdirAll(repo, 0o700); err != nil {
		t.Fatal(err)
	}
	record := team.Record{
		Schema: team.SchemaVersion, Name: name, Session: name, Repo: repo, State: "open", Origin: origin,
		SubjectDigest: "sha256:" + strings.Repeat("b", 64), CreatedUTC: "2026-12-09T20:00:00Z",
		Lead:   team.Seat{Handle: lead, Program: "claude", Model: "Vendor/Model:Preview", Worktree: repo},
		Coders: []team.Seat{{Handle: coder, Program: "claude", Model: "coder-model", Worktree: repo}},
	}
	if origin == team.OriginDeclared {
		record.SubjectDigest = ""
	}
	declaration, err := team.NewRecord(record)
	if err != nil {
		t.Fatal(err)
	}
	if err := team.EnsureRecord(base, declaration); err != nil {
		t.Fatal(err)
	}
	return base, declaration
}

// PR2580 review: team list must inspect a different pinned base with a
// warning, while the normal records in the seat's own base stay silent.
func TestTeamListWarnsOnlyOnPinnedBaseMismatch(t *testing.T) {
	top := t.TempDir()
	pinnedParent := filepath.Join(top, "home")
	otherParent := filepath.Join(top, "other")
	for _, parent := range []string{pinnedParent, otherParent} {
		if err := os.Mkdir(parent, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("TMPDIR", pinnedParent)
	pinnedBase, _ := teamCLIFixture(t, "home", team.OriginDeclared)
	pinnedRoot := filepath.Join(pinnedBase, "session1")
	if err := fsq.EnsureAgentDirs(pinnedRoot, "worker"); err != nil {
		t.Fatal(err)
	}
	configureSendTestRoot(t, pinnedRoot, "worker")
	t.Setenv("TMPDIR", otherParent)
	otherBase, _ := teamCLIFixture(t, "other", team.OriginDeclared)
	for _, base := range []string{pinnedBase, otherBase} {
		if err := os.WriteFile(filepath.Join(base, ".amqrc"), []byte(`{"root":"."}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv(envRoot, pinnedRoot)
	t.Setenv(envBaseRoot, pinnedBase)
	t.Setenv(envSession, "session1")
	t.Setenv(envMe, "worker")
	rootID, baseID := treeIdentityTokens(pinnedRoot, pinnedBase)
	if rootID == "" || baseID == "" {
		t.Fatal("missing test root identity")
	}
	t.Setenv(envRootID, rootID)
	t.Setenv(envBaseRootID, baseID)

	differentChild := filepath.Join(pinnedBase, "different")
	if err := fsq.EnsureRootDirs(differentChild); err != nil {
		t.Fatal(err)
	}
	if err := config.WriteConfig(filepath.Join(differentChild, "meta", "config.json"), config.Config{Version: 1}, false); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name, root, record, pinned string
		wantWarning                bool
	}{
		{name: "different pinned base", root: otherBase, record: "other", pinned: pinnedBase, wantWarning: true},
		{name: "explicit pinned child", root: pinnedRoot, record: "home"},
		// Defect hunt of #2659: the own-base allowance must not hide a
		// different explicit child of the pinned base.
		{name: "different explicit child", root: differentChild, record: "home", pinned: pinnedRoot, wantWarning: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			stdout, stderr, err := captureEnvOutput(t, func() error {
				return Run([]string{"--no-update-check", "team", "list", "--root", test.root, "--json"}, "test")
			})
			if err != nil {
				t.Fatalf("team list inspection failed: %v", err)
			}
			if !strings.Contains(stdout, `"name": "`+test.record+`"`) {
				t.Fatalf("team list omitted the target record: %s", stdout)
			}
			if test.wantWarning {
				if !strings.Contains(stderr, "warning: session context mismatch") ||
					!strings.Contains(stderr, test.root) || !strings.Contains(stderr, test.pinned) {
					t.Fatalf("team list did not warn about actual and pinned roots: %s", stderr)
				}
			} else if stderr != "" {
				t.Fatalf("team list warned in the pinned seat: %s", stderr)
			}
		})
	}
}

func TestTeamCloseUsesTheOwnerRouteAndKeepsHistory(t *testing.T) {
	base, declaration := teamCLIFixture(t, "alpha", team.OriginDeclared)
	before, err := team.ReadAll(base)
	if err != nil || len(before.Teams) != 1 {
		t.Fatalf("initial declaration = %+v, error=%v", before, err)
	}
	t.Setenv(envRoot, base)
	out, err := captureStdout(t, func() error { return runTeamClose([]string{"--me", reservedHumanHandle, "--json", "alpha"}) })
	if err != nil {
		t.Fatal(err)
	}
	var result map[string]any
	if err := json.Unmarshal([]byte(out), &result); err != nil {
		t.Fatal(err)
	}
	for field, want := range map[string]any{
		"schema": "amq/team-record/v1", "action": "closed", "session": "alpha", "origin": team.OriginDeclared, "state": "closed", "created_utc": declaration.CreatedUTC,
	} {
		if result[field] != want {
			t.Errorf("close result[%s] = %v, want %v", field, result[field], want)
		}
	}
	if result["closed_utc"] == "" {
		t.Fatal("close has no closure timestamp")
	}
	listing, err := team.ReadAll(base)
	if err != nil || len(listing.Teams) != 1 {
		t.Fatalf("records = %+v, error=%v", listing, err)
	}
	for i, pair := range [][2]team.Seat{{before.Teams[0].Lead, listing.Teams[0].Lead}, {before.Teams[0].Coders[0], listing.Teams[0].Coders[0]}} {
		if pair[0].Program != pair[1].Program || pair[0].Model != pair[1].Model || len(pair[1].Models) != 1 || pair[1].Models[0].Since != declaration.CreatedUTC || pair[1].Models[0].Model != pair[0].Model {
			t.Errorf("seat %d history changed: before=%+v after=%+v", i, pair[0], pair[1])
		}
	}
}

func TestTeamCloseWithMissingSessionFolder(t *testing.T) {
	base, _ := teamCLIFixture(t, "alpha", team.OriginDeclared)
	t.Setenv(envRoot, base)
	if err := os.Rename(filepath.Join(base, "alpha"), filepath.Join(base, "alpha-gone")); err != nil {
		t.Fatal(err)
	}
	out, err := captureStdout(t, func() error { return runTeamClose([]string{"--me", reservedHumanHandle, "alpha"}) })
	if err != nil || !strings.Contains(out, "Closed alpha") {
		t.Fatalf("close with missing session folder = %q, %v", out, err)
	}
	record, err := team.ReadRecord(base, "alpha")
	if err != nil || record.State != "closed" {
		t.Fatalf("stored close = %+v, %v", record, err)
	}
}

func TestTeamCloseRefusesLaunchedRecordsAndAgentShells(t *testing.T) {
	base, _ := teamCLIFixture(t, "alpha", team.OriginLaunched)
	t.Setenv(envRoot, base)
	path := filepath.Join(base, "extensions", "amq-team", "teams", "alpha.json")
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := runTeamClose([]string{"--me", reservedHumanHandle, "alpha"}); err == nil || err.Error() != "this team was launched; to end it, run "+newWakeRemedy("amq", "launch", "close", "--root", filepath.Join(base, "alpha"), "--stop").String()+" and then "+newWakeRemedy("amq", "session", "remove", "--root", base, "alpha").String() {
		t.Fatalf("launched close error = %v", err)
	}
	for _, test := range []struct {
		name, me, marker string
		asOwner          bool
		emptyActor       bool
	}{
		{name: "agent mailbox", me: "worker"},
		{name: "explicit owner override", me: "worker", asOwner: true},
		{name: "empty actor override", me: "worker", emptyActor: true},
		{name: "agent harness marker", me: reservedHumanHandle, marker: "native-session"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Setenv(envMe, test.me)
			if test.marker != "" {
				t.Setenv(sessionguard.ClaudeSessionEnv, test.marker)
			}
			args := []string{"alpha"}
			if test.asOwner {
				args = []string{"--me", reservedHumanHandle, "alpha"}
			}
			if test.emptyActor {
				args = []string{"--me", "", "alpha"}
			}
			err := runTeamClose(args)
			if exitCode := GetExitCode(err); exitCode != ExitContextMismatch || !strings.Contains(err.Error(), "amq team close") {
				t.Fatalf("guard error = %v, exit=%d", err, exitCode)
			}
			after, err := os.ReadFile(path)
			if err != nil || !bytes.Equal(before, after) {
				t.Fatalf("%s modified the launched record: %v", test.name, err)
			}
		})
	}
	// Review of agent-message-queue-lo9s: for an ended launched team the command
	// said that it closed the record of a declared team.
	if _, err := team.CloseRemovedRecord(base, "alpha"); err != nil {
		t.Fatal(err)
	}
	out, err := captureStdout(t, func() error { return runTeamClose([]string{"--me", reservedHumanHandle, "alpha"}) })
	if err != nil || out != "Team alpha has already ended.\n" {
		t.Fatalf("close of an ended team = %q, %v", out, err)
	}
}

func TestTeamOpenReopensDeclaredAndPreservesReservation(t *testing.T) {
	base, declaration := teamCLIFixture(t, "alpha", team.OriginDeclared)
	t.Setenv(envRoot, base)
	if err := runTeamClose([]string{"alpha"}); err != nil {
		t.Fatal(err)
	}
	reservationPath := filepath.Join(base, launch.DeclaredReservationPath("alpha"))
	reservation, err := os.ReadFile(reservationPath)
	if err != nil {
		t.Fatal(err)
	}
	locks, err := filepath.Glob(filepath.Join(base, "meta", "launch", "create-*.lock"))
	if err != nil || len(locks) != 1 {
		t.Fatalf("creation locks = %v, %v", locks, err)
	}
	lockBytes, err := os.ReadFile(locks[0])
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := captureStdout(t, func() error { return runTeam([]string{"open", "--json", "alpha"}) })
	if err != nil {
		t.Fatal(err)
	}
	var result map[string]any
	if err := json.Unmarshal([]byte(stdout), &result); err != nil {
		t.Fatal(err)
	}
	for field, want := range map[string]any{
		"schema": "amq/team-record/v1", "action": "opened", "session": "alpha", "origin": team.OriginDeclared, "state": "open", "created_utc": declaration.CreatedUTC, "closed_utc": "",
	} {
		if result[field] != want {
			t.Errorf("open result[%s] = %v, want %v", field, result[field], want)
		}
	}
	stored, err := team.ReadRecord(base, "alpha")
	if err != nil || stored.State != "open" || stored.ClosedUTC != "" {
		t.Fatalf("opened record = %+v, %v", stored, err)
	}
	afterReservation, err := os.ReadFile(reservationPath)
	if err != nil || !bytes.Equal(reservation, afterReservation) {
		t.Fatalf("declared open changed the reservation: %v", err)
	}
	afterLock, err := os.ReadFile(locks[0])
	if err != nil || !bytes.Equal(lockBytes, afterLock) {
		t.Fatalf("declared open changed the creation lock: %v", err)
	}
}

func TestTeamSessionOwnerRouteSelection(t *testing.T) {
	base, _ := teamCLIFixture(t, "alpha", team.OriginLaunched)
	t.Setenv(envRoot, base)
	if err := runTeamClose([]string{"--root", base, "alpha"}); GetExitCode(err) != ExitUsage {
		t.Fatalf("--root and session should conflict: %v", err)
	}
	if err := runTeam([]string{"unknown"}); err == nil || !strings.Contains(err.Error(), "unknown") {
		t.Fatalf("unknown team action = %v", err)
	}
	if output, err := captureStdout(t, func() error { return runTeam([]string{"--help"}) }); err != nil || !strings.Contains(output, "close") {
		t.Fatalf("team help = %q, error=%v", output, err)
	}
}

// The guide link in amq team --help names a file in this repository, so a
// moved or renamed guide breaks the build, not the reader.
func TestTeamHelpLinksAnExistingGuide(t *testing.T) {
	stdout, _ := captureOutput(t, func() error { return runTeam([]string{"--help"}) })
	_, link, found := strings.Cut(stdout, "Guide: https://github.com/avivsinai/agent-message-queue/blob/main/")
	if !found {
		t.Fatalf("amq team --help names no guide:\n%s", stdout)
	}
	path, _, _ := strings.Cut(link, "\n")
	root, err := cliTestRepoRoot()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(path))); err != nil {
		t.Fatalf("amq team --help links %s: %v", path, err)
	}
}
