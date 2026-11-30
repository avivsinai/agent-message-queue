package launch

import (
	"context"
	"strings"
	"testing"
)

// TestGhosttyMissingSeatRefusalNamesSeatsAndCommand is the happy-path of the
// Ghostty recovery refusal. A bound window is present with one or more bound
// seats missing and no foreign terminals. The refusal names the missing
// seat(s) and the shell-quoted amq launch command; no backend mutation
// occurs on this path.
func TestGhosttyMissingSeatRefusalNamesSeatsAndCommand(t *testing.T) {
	backend, fake := newFakeGhosttyBackend(t)
	project := t.TempDir()
	root := tmuxTestRoot(t, "claude", "codex")
	plan := ghosttyTestPlan(project, "019c5a10-75d8-7eef-8db7-5ee77f70a100")
	created, err := backend.Create(CreateRequest{ProjectRoot: project, Session: "collab", Plan: plan, AMQPath: writeGhosttySleepAMQ(t), Root: root})
	if err != nil {
		t.Fatal(err)
	}
	// The second seat's terminal exited; the first survives.
	fake.windows[0].terminals = fake.windows[0].terminals[:1]
	before := fake.ops()
	remedy, ok := backend.missingSeatRemedy(context.Background(), created.Binding, project, "collab")
	if !ok {
		t.Fatal("expected remedy for missing bound seat")
	}
	if !strings.Contains(remedy, "missing seat(s) codex") {
		t.Fatalf("remedy does not name the missing seat: %q", remedy)
	}
	windowID, _, err := parseGhosttyWindowResource(created.Binding)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(remedy, windowID) {
		t.Fatalf("remedy does not name the open window: %q", remedy)
	}
	wantCmd := "cd " + shellQuote(project) + " && amq launch --session collab --launcher ghostty"
	if !strings.Contains(remedy, wantCmd) {
		t.Fatalf("remedy missing recovery command:\n  want substring: %s\n  got:            %s", wantCmd, remedy)
	}
	for _, op := range fake.ops()[len(before):] {
		if op[0] != "list-windows" && op[0] != "window-terminals" {
			t.Fatalf("remedy ran an unexpected backend op: %v", op)
		}
	}
}
