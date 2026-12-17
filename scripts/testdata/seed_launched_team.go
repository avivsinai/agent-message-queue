package main

import (
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/team"
)

// Seed the record that amq-board creates after a managed team launch. The live
// verification script uses this only in its scratch queue.
func main() {
	if len(os.Args) != 5 {
		fmt.Fprintln(os.Stderr, "usage: go run ./scripts/testdata/seed_launched_team.go BASE SESSION PROJECT MODEL")
		os.Exit(2)
	}
	base, session, project, model := os.Args[1], os.Args[2], os.Args[3], os.Args[4]
	record := team.Record{
		Schema: team.SchemaVersion, Name: session, Repo: project, Session: session,
		State: "open", Origin: team.OriginLaunched, SubjectDigest: "sha256:" + strings.Repeat("0", 64),
		Lead:       team.Seat{Handle: session + "-lead", Program: "claude", Model: model, Worktree: project},
		Coders:     []team.Seat{{Handle: session + "-1", Program: "claude", Model: model, Worktree: project}},
		CreatedUTC: time.Now().UTC().Format(time.RFC3339),
	}
	if err := team.EnsureRecord(base, record); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
