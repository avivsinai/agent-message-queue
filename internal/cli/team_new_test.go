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
	const (
		pass = iota
		refuse
		hint
	)
	for _, test := range []struct {
		args    []string
		outcome int
	}{
		{[]string{"--dry-run"}, pass},
		{[]string{"-plan"}, pass},
		{[]string{"--dry-run", "--repo=alpha", "--name=beta", "--mission=Read the code."}, pass},
		{[]string{"-plan", "-dry-run", "-consultant=codex", "--launcher=tmux"}, pass},
		{[]string{}, refuse},
		{[]string{"--repo=alpha"}, refuse},
		{[]string{"--dry-run", "--repo", "alpha"}, hint},
		{[]string{"--dry-run", "stray"}, hint},
		{[]string{"--dry-run", "a=b"}, hint},
		{[]string{"--dry-run", "--mission", "--plan"}, hint},
		{[]string{"--dry-run", "--", "--yes"}, hint},
		{[]string{"--dry-run", "-"}, hint},
		{[]string{"--dry-run", "---repo=alpha"}, hint},
		{[]string{"--dry-run", "--=alpha"}, hint},
		{[]string{"--dry-run", "--mission=-"}, hint},
		{[]string{"--dry-run", "-mission=-"}, hint},
		{[]string{"--dry-run=true"}, hint},
		{[]string{"--dry-run=false"}, hint},
		{[]string{"--plan=1"}, hint},
		{[]string{"--dry-run", "--yes"}, hint},
		{[]string{"--dry-run", "--yes=true"}, hint},
		{[]string{"--dry-run", "--trust=sha256:1"}, hint},
		{[]string{"--dry-run", "--action-id=A-1"}, hint},
		{[]string{"--dry-run", "-choice=a=b"}, hint},
		{[]string{"--dry-run", "--help"}, hint},
		{[]string{"--dry-run", "--help=1"}, hint},
		{[]string{"--dry-run", "-h=1"}, hint},
	} {
		t.Run(strings.Join(test.args, " "), func(t *testing.T) {
			err := runTeamBoardCompanion("new", test.args)
			want := refusal
			switch test.outcome {
			case pass:
				want = "amq-board must be installed next to amq for team new; PATH fallback is not accepted"
			case hint:
				// Review finding: PR 3046 review found that a preview with a
				// separate value got only the owner refusal, so the agent
				// learned that no preview was possible.
				want += "; an agent session may run a plain preview with every value as --NAME=VALUE"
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
