package workspace

import "testing"

func TestRemovalStatusReason(t *testing.T) {
	tests := []struct {
		name   string
		status string
		want   string
	}{
		{"clean", "", ""},
		{"clean branch headers", "# branch.oid abc\n# branch.head main\n", ""},
		{"ignored", "!! .env\n", "ignored_files"},
		{"ignored v2", "! .env\n", "ignored_files"},
		{"dirty", " M tracked.txt\n", "dirty_or_untracked"},
		{"dirty before ignored", " M tracked.txt\n!! .env\n", "dirty_or_untracked"},
		{"ignored before dirty", "!! .env\n M tracked.txt\n", "dirty_or_untracked"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := removalStatusReason(test.status); got != test.want {
				t.Fatalf("reason = %q, want %q", got, test.want)
			}
		})
	}
}

func TestRemovalStatusHead(t *testing.T) {
	status := "# branch.oid 0123456789abcdef\n# branch.head main\n!! .env\n"
	if got := removalStatusHead(status); got != "0123456789abcdef" {
		t.Fatalf("head = %q", got)
	}
	if got := removalStatusHead("!! .env\n"); got != "" {
		t.Fatalf("missing head = %q", got)
	}
}

func TestHasHiddenWorktreeChanges(t *testing.T) {
	for _, test := range []struct {
		name  string
		files string
		want  bool
	}{
		{"ordinary", "H README.md\n", false},
		{"assume unchanged", "h README.md\n", true},
		{"skip worktree", "S README.md\n", true},
		{"ordinary after hidden", "h first\nH second\n", true},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := hasHiddenWorktreeChanges(test.files); got != test.want {
				t.Fatalf("hidden = %v, want %v", got, test.want)
			}
		})
	}
}
