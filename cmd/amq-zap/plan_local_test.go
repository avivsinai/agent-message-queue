//go:build darwin || linux

package main

import (
	"crypto/ed25519"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/bridge"
	"github.com/avivsinai/agent-message-queue/internal/bridge/xferv3"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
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
	put(t, filepath.Join(dir, ".amq", "zap.json"), []byte(`{"version":1,"env":"demo","root":".agent-mail","sessions":[],"repositories":[{"id":"app","worktrees":["."]}],"seats":["builder"],"tracker":{"kind":"none","remote":""}}`))
	for _, args := range [][]string{
		{"init", "-q"}, {"add", ".amq/zap.json"},
		{"-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-qm", "declare scope"},
	} {
		if out, err := zapTestGit(append([]string{"-C", dir}, args...)...); err != nil {
			t.Fatalf("initialize scope: %v %s", err, out)
		}
	}
	host := planPeer(t, root)
	mustOK(t, zapgate.SlotAdd(root, filepath.Join(dir, "control"), "demo", "local"))
	before := tree(t, dir)
	gate, marker, err := zapgate.Status(root)
	mustOK(t, err)
	scope, err := loadPlanScope(t.Context(), dir, "demo", root)
	mustOK(t, err)
	report := planReport{Scope: scope, Source: gate, Peer: host}
	mustOK(t, report.inspectQueue(marker))
	// Review found that planning accepted the main checkout, which cannot move.
	if err := report.inspectGit(t.Context(), dir, t.TempDir()); err == nil || err.Error() != "UNSUPPORTED_LAYOUT: . is the main checkout of app; zap moves linked worktrees only" {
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
