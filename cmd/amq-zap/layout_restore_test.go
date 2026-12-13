package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/config"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/team"
)

// Zap Z7: activation tells the owner how to recreate the declared layout on
// the destination without copying a terminal identity.
func TestLayoutRestoreAdviceUsesDeclaredSessionAndProject(t *testing.T) {
	base := filepath.Join(t.TempDir(), ".agent-mail")
	if err := fsq.EnsureRootDirs(base); err != nil {
		t.Fatal(err)
	}
	if err := config.WriteConfig(filepath.Join(base, "meta", "config.json"), config.Config{Version: 1}, false); err != nil {
		t.Fatal(err)
	}
	rootPath := filepath.Join(base, "session7")
	if err := fsq.EnsureRootDirs(rootPath); err != nil {
		t.Fatal(err)
	}
	project := filepath.Join(t.TempDir(), "repo")
	if err := os.Mkdir(project, 0o700); err != nil {
		t.Fatal(err)
	}
	record := team.Record{
		Schema: team.SchemaVersion, Name: "session7", Repo: project, Session: "session7", State: "open",
		SubjectDigest: "sha256:" + strings.Repeat("a", 64),
		Lead:          team.Seat{Handle: "session7-lead", Program: "claude", Model: "claude-example", Worktree: project},
		Coders:        []team.Seat{}, CreatedUTC: "2026-12-09T20:00:00Z",
	}
	if err := team.EnsureRecord(base, record); err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	if err := printLayoutRestoreAdvice(rootPath, &output); err != nil {
		t.Fatal(err)
	}
	want := "layout_restore_command=cd '" + project + "' && amq launch --session 'session7' --restore\n"
	if output.String() != want {
		t.Fatalf("advice = %q, want %q", output.String(), want)
	}
}
