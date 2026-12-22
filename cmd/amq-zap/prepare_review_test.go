//go:build darwin || linux

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
	"github.com/avivsinai/agent-message-queue/internal/zaptx"
	"github.com/avivsinai/agent-message-queue/internal/zapworktree"
)

func TestPrepareAnchorFallbackUsesValidatedCheckout(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	main := filepath.Join(base, "main")
	if _, err := zapTestGit("init", "-q", main); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(base, "invalid"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"-C", main, "config", "user.email", "zap@example.invalid"}, {"-C", main, "config", "user.name", "zap"}, {"-C", main, "commit", "--allow-empty", "-qm", "init"}, {"-C", main, "worktree", "add", "--detach", filepath.Join(base, "linked")}} {
		if _, err := zapTestGit(args...); err != nil {
			t.Fatal(err)
		}
	}
	checkout, common, err := resolveRepositoryAnchor(t.Context(), base, planRepository{ID: "app", Worktrees: []string{"invalid", "linked"}})
	if err != nil || checkout != filepath.Join(base, "linked") || common == "" {
		t.Fatalf("fallback checkout %q common %q: %v", checkout, common, err)
	}
	if err := zapworktree.ZapLinkedWorktreeIdentity(t.Context(), checkout, common); err != nil {
		t.Fatal(err)
	}
}

func TestPrepareFreshRefusesExistingDestinationBranch(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	repo := filepath.Join(base, "repo")
	if _, err := zapTestGit("init", "-q", repo); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"-C", repo, "config", "user.email", "zap@example.invalid"}, {"-C", repo, "config", "user.name", "zap"}, {"-C", repo, "commit", "--allow-empty", "-qm", "init"}, {"-C", repo, "branch", "incoming"}} {
		if _, err := zapTestGit(args...); err != nil {
			t.Fatal(err)
		}
	}
	head, err := zapTestGit("-C", repo, "rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	entry := zapworktree.ZapWorktreeEntry{Branch: "incoming", HeadOID: strings.Repeat("0", len(strings.TrimSpace(head)))}
	if err := zapworktree.ZapPrepareBranchTargets(t.Context(), repo, []zapworktree.ZapWorktreeEntry{entry}); err == nil || !strings.Contains(err.Error(), "BRANCH_CONFLICT") {
		t.Fatalf("existing destination branch accepted: %v", err)
	}
	if _, err := zapTestGit("-C", repo, "checkout", "-q", "incoming"); err != nil {
		t.Fatal(err)
	}
	if err := zapworktree.ZapPrepareBranchTargets(t.Context(), repo, []zapworktree.ZapWorktreeEntry{{Branch: "incoming", HeadOID: strings.TrimSpace(head)}}); err == nil || !strings.Contains(err.Error(), "BRANCH_CONFLICT") {
		t.Fatalf("checked-out destination branch accepted: %v", err)
	}
}

func TestPrepareReservedStagingIsNotPortable(t *testing.T) {
	slot := destinationSlot(t)
	if err := os.MkdirAll(filepath.Join(slot.Root, "meta/zap/00112233445566778899aabbccddeeff/stage/agents"), 0o700); err != nil {
		t.Fatal(err)
	}
	b, err := fsq.OpenDeliveryRoot(slot.Root, mustSnapshot(t, slot.Root))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = b.Close() }()
	manifest, err := familyManifest(b, zapgate.Marker{Env: slot.Env, Incarnation: slot.Incarnation}, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(manifest.Entries) != 0 {
		t.Fatalf("reserved staging leaked into portable entries: %+v", manifest.Entries)
	}
}

// Review found that a fresh session entry and a parked worktree could
// cross filesystems after grant. Only stat /dev to model a separate mount.
func TestPrepareRefusesCrossDeviceMovesBeforeGrant(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	mustOK(t, err)
	dev, err := deviceOf("/dev")
	mustOK(t, err)
	tmp, err := deviceOf(dir)
	mustOK(t, err)
	if dev == tmp {
		t.Skip("need a separate device for the rename check")
	}
	for name, plan := range map[string]*zaptx.Plan{
		"fresh session":   {Entries: []zaptx.PlanEntry{{Op: "place", Stage: "dev/null", Target: filepath.Join(strings.TrimPrefix(dir, "/"), "mail")}}},
		"parked worktree": {Worktrees: []zaptx.PlanWorktree{{Stage: "/", Target: "/dev", Displaced: filepath.Join(dir, "parked")}}},
	} {
		t.Run(name, func(t *testing.T) {
			want := "stage "
			if name == "parked worktree" {
				want = `target "/dev" and displaced parent "` + dir + `"`
			}
			if err := preparePlanParents("/", plan); err == nil || !strings.Contains(err.Error(), "STAGING_CROSS_DEVICE") || !strings.Contains(err.Error(), want) {
				t.Fatalf("cross-device move: %v", err)
			}
		})
	}
}
