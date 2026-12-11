package workspace

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestZapPostMergeManifestValidation(t *testing.T) {
	ctx := zapTestContext(t)
	repo := zapInitRepo(t)
	valid := func() *ZapWorktreeManifest {
		return &ZapWorktreeManifest{Version: 1, BundleRef: "refs/amq-zap/" + strings.Repeat("a", 32), Worktrees: []ZapWorktreeEntry{{
			ID: "123456789abc", Path: "wt", HeadOID: strings.Repeat("a", 40), IndexTree: strings.Repeat("b", 40), Branch: "feature",
		}}}
	}
	cases := []struct {
		name string
		edit func(*ZapWorktreeManifest)
		want string
	}{
		{"bad_branch", func(m *ZapWorktreeManifest) { m.Worktrees[0].Branch = "bad..branch" }, "invalid branch"},
		{"head_branch", func(m *ZapWorktreeManifest) { m.Worktrees[0].Branch = "HEAD" }, "invalid branch"},
		{"wrong_oid_width", func(m *ZapWorktreeManifest) { m.Worktrees[0].HeadOID = strings.Repeat("a", 64) }, "malformed head"},
		{"bad_mode", func(m *ZapWorktreeManifest) {
			m.Worktrees[0].Files = []ZapWorktreeFile{{Path: "f", Mode: "100600"}}
		}, "unsupported file mode"},
		{"case_collision", func(m *ZapWorktreeManifest) {
			m.Worktrees[0].Files = []ZapWorktreeFile{{Path: "untracked.txt", Mode: "100644"}, {Path: "Untracked.txt", Mode: "100644"}}
		}, "NAME_COLLISION"},
		{"unicode_collision", func(m *ZapWorktreeManifest) {
			m.Worktrees[0].Files = []ZapWorktreeFile{{Path: "é", Mode: "100644"}, {Path: "é", Mode: "100644"}}
		}, "NAME_COLLISION"},
		{"unpicked_path", func(m *ZapWorktreeManifest) { m.Worktrees[0].Path = "../outside" }, "UNSAFE_PATH"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			manifest := valid()
			tc.edit(manifest)
			if err := zapValidateManifest(ctx, repo, manifest); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("validation error = %v, want %s", err, tc.want)
			}
		})
	}
}

func TestZapPostMergeDestinationRefusesSymlinkParent(t *testing.T) {
	repo := zapInitRepo(t)
	outside := filepath.Join(t.TempDir(), "outside")
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(repo, "link")); err != nil {
		t.Fatal(err)
	}
	if err := zapRefuseSymlinkParents(repo, filepath.Join("link", "wt")); err == nil || !strings.Contains(err.Error(), "UNSAFE_PATH") {
		t.Fatalf("symlink parent error = %v", err)
	}
}

func TestZapPostMergePickedIDsNeedExplicitAt(t *testing.T) {
	picked := []ZapWorktreeEntry{{ID: "123456789abc", Path: "recorded"}}
	if err := zapValidatePickedPaths(picked, []string{"123456789abc"}, nil); err == nil || !strings.Contains(err.Error(), "requires --at") {
		t.Fatalf("missing placement error = %v", err)
	}
	if err := zapValidatePickedPaths(picked, nil, map[string]string{"abcdef123456": "other"}); err == nil || !strings.Contains(err.Error(), "not selected") {
		t.Fatalf("unknown placement error = %v", err)
	}
	if err := zapValidatePickedPaths(picked, nil, map[string]string{"123456789abc": "placed"}); err != nil {
		t.Fatalf("valid placement: %v", err)
	}
	folded := []ZapWorktreeEntry{{ID: "123456789abc", Path: "src"}, {ID: "abcdef123456", Path: "SRC"}}
	at := map[string]string{"123456789abc": "src", "abcdef123456": "SRC"}
	if err := zapValidatePickedPaths(folded, nil, at); err == nil || !strings.Contains(err.Error(), "NAME_COLLISION") {
		t.Fatalf("case-fold destination collision error = %v", err)
	}
}

func TestZapPostMergeOmitsAMQRootSubtrees(t *testing.T) {
	for _, path := range []string{".agent-mail/meta/config.json", "nested/meta/config.json", "nested/agents/worker/inbox/message", "nested/bridge/trusted/host/key", ".amqrc", "nested/.amq/launch.json"} {
		if !zapMembershipExcluded(path) {
			t.Errorf("%s was not omitted", path)
		}
	}
	for _, path := range []string{"docs/config.json", "bridge/identity", "ordinary/agents.md"} {
		if zapMembershipExcluded(path) {
			t.Errorf("unrelated path %s was omitted", path)
		}
	}
}
