package workspace

import "testing"

func TestRemovalStatusReason(t *testing.T) {
	tests := []struct {
		name   string
		status string
		want   string
	}{
		{"clean", "", ""},
		{"ignored", "!! .env\n", "ignored_files"},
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
