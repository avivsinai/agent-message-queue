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
		"schema": "amq/team-lifecycle/v1", "action": "closed", "session": "alpha", "origin": team.OriginDeclared, "state": "closed", "created_utc": declaration.CreatedUTC,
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

func TestTeamCloseRefusesAgentShells(t *testing.T) {
	base, _ := teamCLIFixture(t, "alpha", team.OriginDeclared)
	t.Setenv(envRoot, base)
	path := filepath.Join(base, "extensions", "amq-team", "teams", "alpha.json")
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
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
		"schema": "amq/team-lifecycle/v1", "action": "opened", "session": "alpha", "origin": team.OriginDeclared, "state": "open", "created_utc": declaration.CreatedUTC, "closed_utc": "",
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
	base, _ := teamCLIFixture(t, "alpha", team.OriginDeclared)
	t.Setenv(envRoot, base)
	if err := runTeamClose([]string{"--root", base, "alpha"}); GetExitCode(err) != ExitUsage {
		t.Fatalf("--root with NAME should be a usage error: %v", err)
	}
	// Only --root selects the base: no AM_ROOT and no project in the
	// working directory to fall back to.
	t.Setenv(envRoot, "")
	if err := os.Unsetenv(envRoot); err != nil {
		t.Fatal(err)
	}
	t.Chdir(t.TempDir())
	other := filepath.Join(base, "beta")
	if err := fsq.EnsureRootDirs(other); err != nil {
		t.Fatal(err)
	}
	if err := config.WriteConfig(filepath.Join(other, "meta", "config.json"), config.Config{Version: 1, Agents: []string{"beta-lead"}}, false); err != nil {
		t.Fatal(err)
	}
	if err := runTeamClose([]string{"--root", other, "alpha"}); GetExitCode(err) != ExitUsage {
		t.Fatalf("another session's explicit root was not refused: %v", err)
	}
	t.Setenv(envRoot, base)
	if err := runTeamClose([]string{"alpha"}); err != nil {
		t.Fatalf("close through the pinned base was refused: %v", err)
	}
	if stored, err := team.ReadRecord(base, "alpha"); err != nil || stored.State != "closed" {
		t.Fatalf("closed record = %+v, %v", stored, err)
	}
	if err := runTeam([]string{"unknown"}); err == nil || !strings.Contains(err.Error(), "unknown") {
		t.Fatalf("unknown team action = %v", err)
	}
	if output, err := captureStdout(t, func() error { return runTeam([]string{"--help"}) }); err != nil || !strings.Contains(output, "close") {
		t.Fatalf("team help = %q, error=%v", output, err)
	}
}
