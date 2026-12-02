package main

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/board"
)

func TestOlderPublisherNotice(t *testing.T) {
	tests := []struct {
		name, publisher, reader string
		older                   bool
	}{
		{name: "older publisher", publisher: "0.200.0", reader: "0.201.0", older: true},
		{name: "same version", publisher: "0.201.0", reader: "0.201.0"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got := OlderPublisherNotice(test.publisher, test.reader)
			if test.older {
				want := "published by amq-board 0.200.0; this is 0.201.0. Restart the watch (amq-board sync --watch), or run amq-board service install again, to publish with 0.201.0."
				if got != want {
					t.Fatalf("notice = %q, want %q", got, want)
				}
				if strings.Count(got, "0.200.0") != 1 || strings.Count(got, "0.201.0") != 2 {
					t.Fatalf("notice has wrong versions: %q", got)
				}
				return
			}
			if got != "" {
				t.Fatalf("same-version notice = %q, want none", got)
			}
		})
	}
}

// An upgraded writer must replace old publisher metadata without turning the
// quiet pass into a perpetual publication loop.
func TestUpgradedWriterPublishesVersionDespiteUnchangedFacts(t *testing.T) {
	originalVersion := version
	version = "0.203.0"
	t.Cleanup(func() { version = originalVersion })
	run, _ := watchFixture(t)
	ctx := context.Background()
	old, err := run.pass(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// The actual published facts stay byte-identical; only this author's
	// metadata is that of an earlier binary.
	old.Input.Version = "0.200.0"
	old, err = run.store.CommitState(ctx, board.Acquisition{ProjectID: old.ProjectID, Input: old.Input, Usage: old.Usage, UsageState: old.UsageState})
	if err != nil {
		t.Fatal(err)
	}
	run.held = old
	republished, err := run.pass(ctx)
	if err != nil {
		t.Fatal(err)
	}
	assertPublisher := func(state board.Snapshot) {
		t.Helper()
		if state.Input.Version != version || OlderPublisherNotice(state.Input.Version, version) != "" {
			t.Fatalf("publisher = %q, want %q with no notice", state.Input.Version, version)
		}
	}
	assertPublisher(republished)
	var out bytes.Buffer
	if err := board.WriteTextWithNotice(&out, republished.ProjectSummary(board.DefaultConfig(), run.env.Now(), version, run.store.Freshness()), OlderPublisherNotice(republished.Input.Version, version)); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), "published by amq-board") {
		t.Fatalf("same-version text kept the notice: %q", out.String())
	}
	quiet, err := run.pass(ctx)
	if err != nil {
		t.Fatal(err)
	}
	assertPublisher(quiet)
	if quiet.Generation != republished.Generation {
		t.Fatalf("same-version quiet pass published again: %d -> %d", republished.Generation, quiet.Generation)
	}
}
