package main

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

func TestTeamResultPrintsDialogHookNotice(t *testing.T) {
	// Review finding: setup-to-Mission notice carry-through had no real CLI coverage.
	f, q, _, operations := realTeamRecoveryFixture(t)
	result := submitTeamCreate(t.Context(), f.store, f.env, f.state, q, operations, func(context.Context) bool { return true })
	if result.ID == "" || result.Indeterminate || len(result.DialogHooks) != 1 || result.DialogHooks[0].Harness != "claude" {
		t.Fatalf("team result = %+v", result)
	}
	var stdout bytes.Buffer
	if err := printTeamNewResult(&stdout, result); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stdout.String(), "Team "+result.Session+" launched") || !strings.Contains(stdout.String(), result.DialogHooks[0].Message) {
		t.Fatalf("team output = %q", stdout.String())
	}
}
