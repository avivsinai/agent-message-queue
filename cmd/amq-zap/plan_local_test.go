//go:build darwin || linux

package main

import (
	"context"
	"crypto/ed25519"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/bridge"
	"github.com/avivsinai/agent-message-queue/internal/bridge/xferv3"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
	"github.com/avivsinai/agent-message-queue/internal/zapslot"
	"github.com/avivsinai/agent-message-queue/internal/zapstate"
)

// Offline export needs a paused queue. Planning must inspect the open
// family without changing the queue, gate, or workspace declaration.
func TestPlanInspectsOpenFamilyWithoutWrites(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	mustOK(t, err)
	root := filepath.Join(dir, ".agent-mail")
	mustOK(t, fsq.EnsureRootDirs(root))
	mustOK(t, fsq.EnsureAgentDirs(root, "builder"))
	put(t, filepath.Join(dir, ".amq", "zap.json"), []byte(`{"version":1,"env":"demo","root":".agent-mail","sessions":[],"repositories":[{"id":"app","anchor":".","worktrees":["trees/build"]}],"seats":["builder"],"tracker":{"kind":"none","remote":""}}`))
	for _, args := range [][]string{
		{"init", "-q"}, {"add", ".amq/zap.json"},
		{"-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-qm", "declare scope"},
		{"worktree", "add", "-b", "build", filepath.Join(dir, "trees", "build")},
	} {
		if out, err := zapTestGit(append([]string{"-C", dir}, args...)...); err != nil {
			t.Fatalf("initialize scope: %v %s", err, out)
		}
	}
	host := planPeer(t, root)
	mustOK(t, zapgate.SlotAdd(root, filepath.Join(dir, "control"), "demo", "local"))
	put(t, filepath.Join(root, "meta", "display-aliases.json"), displayAliasBytes())
	put(t, filepath.Join(root, "meta", "display-aliases.lock"), nil)
	put(t, filepath.Join(root, "extensions", "remote", "refusals.json"), []byte("[]"))
	before := tree(t, dir)
	gate, marker, err := zapgate.Status(root)
	mustOK(t, err)
	scope, err := loadPlanScope(t.Context(), dir, "demo", root)
	mustOK(t, err)
	report := planReport{Scope: scope, Source: gate, Peer: host}
	mustOK(t, report.inspectQueue(marker))
	if !report.RemoteStays {
		t.Fatal("plan does not say that AMQ Remote stays on this computer")
	}
	mustOK(t, report.inspectGit(t.Context(), dir, marker.Control))
	report.Scope.Repositories = []planRepository{{ID: "app", Worktrees: []string{"."}}}
	// Review found that planning accepted the main checkout, which cannot move.
	if err := report.inspectGit(t.Context(), dir, marker.Control); err == nil || err.Error() != "UNSUPPORTED_LAYOUT: . is the main checkout of app; zap moves linked worktrees only" {
		t.Fatalf("selected main checkout: %v", err)
	}
	waivers := map[zapstate.Handoff]bool{{Root: "base", Seat: "builder"}: true}
	for call := 0; call < 2; call++ {
		handoffs, err := planHandoffs(root, report.roots, waivers)
		mustOK(t, err)
		if len(handoffs) != 1 || !handoffs[0].Waived || len(waivers) != 1 {
			t.Fatalf("call %d: handoffs=%v waivers=%v", call, handoffs, waivers)
		}
	}
	if report.Source.State != zapgate.StateOpen || !reflect.DeepEqual(before, tree(t, dir)) {
		t.Fatal("plan did not preserve the open family")
	}
}

// A plan refused the buzz mailbox that AMQ Remote made, and the text did not
// say what to change (agent-message-queue-q1a3). Review of that change found that
// a refused session was not named.
func TestPlanMembershipRefusalNamesTheEntry(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	mustOK(t, err)
	root := filepath.Join(dir, "root")
	mustOK(t, fsq.EnsureRootDirs(root))
	mustOK(t, fsq.EnsureAgentDirs(root, "builder"))
	put(t, filepath.Join(root, "meta", "config.json"), []byte(`{"version":1,"created_utc":"2026-12-01T00:00:00Z","agents":["builder","remote"]}`))
	child := filepath.Join(root, "work")
	mustOK(t, fsq.EnsureRootDirs(child))
	mustOK(t, fsq.EnsureAgentDirs(child, "buzz"))
	host := planPeer(t, root)
	mustOK(t, zapgate.SlotAdd(root, filepath.Join(dir, "control"), "demo", "local"))
	gate, marker, err := zapgate.Status(root)
	mustOK(t, err)
	for _, tc := range []struct {
		name     string
		sessions []string
		seats    []string
		want     string
	}{
		{name: "session", sessions: []string{}, want: `MEMBERSHIP: undeclared session "work": add "work" to "sessions" in .amq/zap.json and commit the file, also when the session is not used`},
		{name: "declared session without a queue", sessions: []string{"work", "old"}, want: `MEMBERSHIP: declared session "old" is not in the queue: remove "old" from "sessions" in .amq/zap.json and commit the file`},
		{name: "mailbox of a session", seats: []string{"builder", "remote"}, want: `MEMBERSHIP: undeclared mailbox "buzz": add "buzz" to "seats" in .amq/zap.json and commit the file, also when the seat is not used; if no agent uses this mailbox, also give plan and push --no-handoff session/work:buzz`},
		{name: "roster seat", seats: []string{"builder", "buzz"}, want: `MEMBERSHIP: undeclared roster seat "remote": add "remote" to "seats" in .amq/zap.json and commit the file, also when the seat is not used`},
		{name: "declared seat without a mailbox", seats: []string{"builder", "buzz", "remote", "old"}, want: `MEMBERSHIP: declared seat "old" is not in the queue: remove "old" from "seats" in .amq/zap.json and commit the file`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.sessions == nil {
				tc.sessions = []string{"work"}
			}
			report := planReport{Scope: planScope{Sessions: tc.sessions, Seats: tc.seats}, Source: gate, Peer: host}
			if err := nameWaiver(report.inspectQueue(marker)); err == nil || err.Error() != tc.want {
				t.Fatalf("got  %v\nwant %s", err, tc.want)
			}
		})
	}
	// Review of #2984: the second check, after a push closed the queue, lost the
	// option for an unused mailbox.
	t.Run("mailbox that arrived before a push closed the queue", func(t *testing.T) {
		t.Setenv("HOME", t.TempDir())
		src := resumeFixture(t, zapslot.Slot{Incarnation: strings.Repeat("b", 32)}, "fenced")
		mustOK(t, os.MkdirAll(filepath.Join(src.slot.Root, "agents", "buzz", "inbox", "new"), 0700))
		err := src.exchange(t.Context(), nil, nil)
		if !errors.Is(err, errAbortPending) || !strings.Contains(err.Error(), "; if no agent uses this mailbox, also give plan and push --no-handoff buzz\n") {
			t.Fatalf("push: %v", err)
		}
	})
}

func TestPlanScopeDestinationAllowsFreshTargets(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "root")
	mustOK(t, os.MkdirAll(root, 0o700))
	put(t, filepath.Join(dir, ".amq", "zap.json"), []byte(`{"version":1,"env":"demo","root":"root","sessions":[],"repositories":[{"id":"app","worktrees":["fresh"]}],"seats":[],"tracker":{"kind":"none","remote":""}}`))
	for _, args := range [][]string{{"init", "-q"}, {"add", ".amq/zap.json"}, {"-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-qm", "declare scope"}} {
		if out, err := zapTestGit(append([]string{"-C", dir}, args...)...); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	scope, err := loadPlanScopeMode(context.Background(), dir, "demo", root, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(scope.Repositories) != 1 || scope.Repositories[0].ID != "app" {
		t.Fatalf("scope = %+v", scope)
	}
	if _, err := loadPlanScope(context.Background(), dir, "demo", root); err == nil {
		t.Fatal("source scope accepted a missing selected worktree")
	}
}

func TestPlanScopeRefusesMainWorktreeSelection(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "root")
	mustOK(t, os.MkdirAll(root, 0o700))
	put(t, filepath.Join(dir, ".amq", "zap.json"), []byte(`{"version":1,"env":"demo","root":"root","sessions":[],"repositories":[{"id":"app","anchor":".","worktrees":["."]}],"seats":[],"tracker":{"kind":"none","remote":""}}`))
	for _, args := range [][]string{{"init", "-q"}, {"add", ".amq/zap.json"}, {"-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-qm", "declare scope"}} {
		if out, err := zapTestGit(append([]string{"-C", dir}, args...)...); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	_, err := loadPlanScopeMode(context.Background(), dir, "demo", root, false)
	if err == nil || !strings.Contains(err.Error(), "zap moves linked worktrees only") {
		t.Fatalf("main selection error = %v", err)
	}
}

func planPeer(t *testing.T, root string) string {
	t.Helper()
	local, err := bridge.GenerateHostKey("local")
	mustOK(t, err)
	mustOK(t, bridge.WriteIdentity(root, local))
	put(t, bridge.HostIDPath(root), []byte("source\n"))
	other, err := bridge.GenerateHostKey("remote")
	mustOK(t, err)
	mustOK(t, bridge.WriteTrusted(root, "destination", other.Private.Public().(ed25519.PublicKey), other.Generation))
	host, err := xferv3.ParseHost("destination")
	mustOK(t, err)
	key, err := xferv3.StaticFromSeed(other.Private.Seed())
	mustOK(t, err)
	peer, err := xferv3.NewPeer(host, nil, key.Public())
	mustOK(t, err)
	mustOK(t, xferv3.StorePeer(root, peer))
	return host.String()
}
