package cli

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestTeamBoardCompanionAtRequiresSibling(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX executable fixture")
	}
	dir := t.TempDir()
	amq := filepath.Join(dir, "amq")
	if err := os.WriteFile(amq, []byte("fake"), 0o700); err != nil {
		t.Fatal(err)
	}
	other := t.TempDir()
	t.Setenv("PATH", other)
	if err := os.WriteFile(filepath.Join(other, "amq-board"), []byte("not a sibling"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := teamBoardCompanionAt(amq); err == nil {
		t.Fatal("PATH fallback was accepted")
	}
	board := filepath.Join(dir, "amq-board")
	if err := os.WriteFile(board, []byte("fake"), 0o700); err != nil {
		t.Fatal(err)
	}
	path, err := teamBoardCompanionAt(amq)
	if err != nil || path != board {
		t.Fatalf("companion path = %q, err=%v", path, err)
	}
}

func TestTeamBoardCompanionVersionMustMatch(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX executable fixture")
	}
	previous := cliVersion
	cliVersion = "v1.2.3"
	t.Cleanup(func() { cliVersion = previous })
	board := filepath.Join(t.TempDir(), "amq-board")
	if err := os.WriteFile(board, []byte("#!/bin/sh\nprintf '%s\\n' '1.2.3'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := validateTeamBoardCompanionVersion(context.Background(), board); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(board, []byte("#!/bin/sh\nprintf '%s\\n' '1.2.4'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := validateTeamBoardCompanionVersion(context.Background(), board); err == nil {
		t.Fatal("mismatched companion version was accepted")
	}
}

// From an agent session amq passes team new on only when the arguments are
// surely a plain preview; amq-board parses them again. The test binary has no
// amq-board next to it, so a call that passes on stops at that check.
func TestTeamNewAgentSessionPassesOnlyAPlainPreview(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("team new is not supported on Windows")
	}
	t.Setenv(envMe, "coder")
	refusal := ContextMismatchError("team new: %v", guardOwnerProofWrite("", reservedHumanHandle)).Error()
	for _, test := range []struct {
		args   []string
		passes bool
	}{
		{[]string{"--dry-run"}, true},
		{[]string{"-plan"}, true},
		{[]string{"--dry-run", "--repo=alpha", "--name=beta", "--mission=Read the code."}, true},
		{[]string{"-plan", "-dry-run", "-consultant=codex", "--launcher=tmux"}, true},
		{[]string{}, false},
		{[]string{"--repo=alpha"}, false},
		{[]string{"--dry-run", "--repo", "alpha"}, false},
		{[]string{"--dry-run", "stray"}, false},
		{[]string{"--dry-run", "a=b"}, false},
		{[]string{"--dry-run", "--mission", "--plan"}, false},
		{[]string{"--dry-run", "--", "--yes"}, false},
		{[]string{"--dry-run", "-"}, false},
		{[]string{"--dry-run", "---repo=alpha"}, false},
		{[]string{"--dry-run", "--=alpha"}, false},
		{[]string{"--dry-run", "--mission=-"}, false},
		{[]string{"--dry-run", "-mission=-"}, false},
		{[]string{"--dry-run=true"}, false},
		{[]string{"--dry-run=false"}, false},
		{[]string{"--plan=1"}, false},
		{[]string{"--dry-run", "--yes"}, false},
		{[]string{"--dry-run", "--yes=true"}, false},
		{[]string{"--dry-run", "--trust=sha256:1"}, false},
		{[]string{"--dry-run", "--action-id=A-1"}, false},
		{[]string{"--dry-run", "-choice=a=b"}, false},
		{[]string{"--dry-run", "--help"}, false},
		{[]string{"--dry-run", "--help=1"}, false},
		{[]string{"--dry-run", "-h=1"}, false},
	} {
		t.Run(strings.Join(test.args, " "), func(t *testing.T) {
			err := runTeamBoardCompanion("new", test.args)
			want := refusal
			if test.passes {
				want = "amq-board must be installed next to amq for team new; PATH fallback is not accepted"
			}
			if err == nil || err.Error() != want {
				t.Fatalf("err = %v, want %q", err, want)
			}
		})
	}
	// team defaults keeps the refusal for every call.
	if err := runTeamBoardCompanion("defaults", []string{"--dry-run"}); err == nil || err.Error() != "team defaults: "+guardOwnerProofWrite("", reservedHumanHandle).Error() {
		t.Fatalf("team defaults err = %v", err)
	}
}
