//go:build windows

package workspace

import "testing"

func TestWorktreeDeclarationAcceptsSlashSeparatedLocalPath(t *testing.T) {
	if _, err := validateWorktreeDeclaration(&WorktreeDeclaration{Path: ".worktrees/coder"}); err != nil {
		t.Fatalf("slash-separated local declaration was refused: %v", err)
	}
}
