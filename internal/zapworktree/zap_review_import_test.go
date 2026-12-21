package zapworktree

// Regression tests for agy's PR #2234 review: manifest-controlled Git
// fields, destination relationships, rollback cleanup, and linked roots.

import (
	"archive/tar"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReviewImportRejectsManifestControlledRefFields(t *testing.T) {
	ctx := zapTestContext(t)
	repo := zapInitRepo(t)
	head := zapHeadOID(t, repo)
	tree := zapIndexTree(t, repo)
	_ = tree
	artifact := filepath.Join(t.TempDir(), "source.tar")
	if _, err := ZapWorktreeExport(ctx, repo, []string{repo}, artifact); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name   string
		mutate func(*ZapWorktreeManifest)
	}{
		{"transaction", func(m *ZapWorktreeManifest) { m.BundleRef = "refs/amq-zap/not-hex!" }},
		{"worktree id", func(m *ZapWorktreeManifest) { m.Worktrees[0].ID = "bad/id" }},
		{"branch command", func(m *ZapWorktreeManifest) {
			m.Worktrees[0].Branch = "ok " + head + "\nupdate refs/heads/injected " + head + "\ndelete refs/heads/main\nupdate refs/heads/ok2"
		}},
		{"head command", func(m *ZapWorktreeManifest) { m.Worktrees[0].HeadOID = head + "\ndelete refs/heads/main" }},
		{"index command", func(m *ZapWorktreeManifest) { m.Worktrees[0].IndexTree = tree + "\ndelete refs/heads/main" }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			manifest := zapReadManifest(t, artifact)
			tt.mutate(manifest)
			crafted := filepath.Join(t.TempDir(), "crafted.tar")
			zapRewriteManifest(t, artifact, crafted, manifest)
			_, err := ZapWorktreeImport(ctx, repo, crafted, nil, map[string]string{manifest.Worktrees[0].ID: "restored-" + strings.ReplaceAll(tt.name, " ", "-")})
			if err == nil || !strings.Contains(err.Error(), "ARTIFACT_CORRUPT") {
				t.Fatalf("crafted manifest must refuse before mutation: %v", err)
			}
			if got := mustRevParse(ctx, repo, "refs/heads/injected"); got != "" {
				t.Fatalf("injected ref exists at %s", got)
			}
			if got := mustRevParse(ctx, repo, "refs/heads/ok"); got != "" {
				t.Fatalf("injected ok ref exists at %s", got)
			}
			if tt.name == "branch command" {
				if got := mustRevParse(ctx, repo, "refs/heads/main"); got != head {
					t.Fatalf("main changed to %q", got)
				}
			}
		})
	}
}

func zapRewriteManifest(t *testing.T, source, destination string, manifest *ZapWorktreeManifest) {
	t.Helper()
	in, err := os.Open(source)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = in.Close() }()
	out, err := os.Create(destination)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = out.Close() }()
	tr, tw := tar.NewReader(in), tar.NewWriter(out)
	for {
		header, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		raw, err := io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}
		if header.Name == "manifest.json" {
			raw, err = json.Marshal(manifest)
			if err != nil {
				t.Fatal(err)
			}
			header.Size = int64(len(raw))
		}
		if err := tw.WriteHeader(header); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(raw); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestReviewImportRejectsDuplicateAndNestedDestinations(t *testing.T) {
	ctx := zapTestContext(t)
	repo := zapInitRepo(t)
	first := zapAddWorktree(t, repo, "first")
	second := zapAddWorktree(t, repo, "second")
	artifact := filepath.Join(t.TempDir(), "two.tar")
	if _, err := ZapWorktreeExport(ctx, repo, []string{first, second}, artifact); err != nil {
		t.Fatal(err)
	}
	if _, err := runZapGit(ctx, repo, "worktree", "remove", "--force", first); err != nil {
		t.Fatal(err)
	}
	if _, err := runZapGit(ctx, repo, "worktree", "remove", "--force", second); err != nil {
		t.Fatal(err)
	}
	manifest := zapReadManifest(t, artifact)
	for _, tt := range []struct {
		name string
		at   map[string]string
	}{
		{"duplicate", map[string]string{manifest.Worktrees[0].ID: "same", manifest.Worktrees[1].ID: "same"}},
		{"nested", map[string]string{manifest.Worktrees[0].ID: "same", manifest.Worktrees[1].ID: "same/child"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := ZapWorktreeImport(ctx, repo, artifact, nil, tt.at); err == nil || !strings.Contains(err.Error(), "DEST_EXISTS") {
				t.Fatalf("overlapping destinations must refuse: %v", err)
			}
			if _, err := os.Stat(filepath.Join(repo, "same")); !os.IsNotExist(err) {
				t.Fatalf("refused import created the destination: %v", err)
			}
		})
	}
}

func TestReviewImportRejectsDuplicateBranches(t *testing.T) {
	ctx := zapTestContext(t)
	repo := zapInitRepo(t)
	artifact := filepath.Join(t.TempDir(), "source.tar")
	if _, err := ZapWorktreeExport(ctx, repo, []string{repo}, artifact); err != nil {
		t.Fatal(err)
	}
	manifest := zapReadManifest(t, artifact)
	manifest.Worktrees = append(manifest.Worktrees, manifest.Worktrees[0])
	manifest.Worktrees[0].ID = "abc123abc123"
	manifest.Worktrees[1].ID = "def456def456"
	manifest.Worktrees[0].Path, manifest.Worktrees[1].Path = "one", "two"
	crafted := filepath.Join(t.TempDir(), "crafted.tar")
	zapRewriteManifest(t, artifact, crafted, manifest)
	if _, err := ZapWorktreeImport(ctx, repo, crafted, nil, nil); err == nil || !strings.Contains(err.Error(), "BRANCH_CONFLICT") {
		t.Fatalf("duplicate selected branch must refuse: %v", err)
	}
}

func TestReviewImportRefusesLinkedWorktreeDestination(t *testing.T) {
	ctx := zapTestContext(t)
	repo := zapInitRepo(t)
	linked := zapAddWorktree(t, repo, "linked")
	artifact := filepath.Join(t.TempDir(), "one.tar")
	if _, err := ZapWorktreeExport(ctx, repo, []string{linked}, artifact); err != nil {
		t.Fatal(err)
	}
	if _, err := ZapWorktreeImport(ctx, linked, artifact, nil, nil); err == nil || !strings.Contains(err.Error(), "NOT_A_REPOSITORY") {
		t.Fatalf("linked destination must refuse NOT_A_REPOSITORY: %v", err)
	}
}

func TestReviewSuccessfulImportRemovesStaging(t *testing.T) {
	ctx := zapTestContext(t)
	repo := zapInitRepo(t)
	linked := zapAddWorktree(t, repo, "restorable")
	artifact := filepath.Join(t.TempDir(), "one.tar")
	if _, err := ZapWorktreeExport(ctx, repo, []string{linked}, artifact); err != nil {
		t.Fatal(err)
	}
	if _, err := runZapGit(ctx, repo, "worktree", "remove", "--force", linked); err != nil {
		t.Fatal(err)
	}
	if _, err := runZapGit(ctx, repo, "branch", "-D", "wt-restorable"); err != nil {
		t.Fatal(err)
	}
	manifest := zapReadManifest(t, artifact)
	result, err := ZapWorktreeImport(ctx, repo, artifact, []string{manifest.Worktrees[0].ID}, map[string]string{manifest.Worktrees[0].ID: "restored"})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Worktrees) != 1 || result.Worktrees[0].Path != "restored" {
		t.Fatalf("import result paths = %+v, want only restored", result.Worktrees)
	}
	entries, err := os.ReadDir(filepath.Join(repo, ".git"))
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), "amq-zap-stage-") {
			t.Fatalf("successful import leaked %s", entry.Name())
		}
	}
}
