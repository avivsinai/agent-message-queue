package main

import (
	"context"
	"io"
	"testing"
)

func TestQuietFloorTicksUseHeldRoute(t *testing.T) {
	t.Parallel()
	run, _ := watchFixture(t)
	var routeCalls int
	run.env.Run = execRunner{amqExe: "/nonexistent-fixture", amqValidate: func(context.Context) error { routeCalls++; return nil }}
	floor := floorStep(run, "floor", []string{"lead"}, io.Discard)
	floor.pass(context.Background(), run.held, nil, false)
	if routeCalls != 0 {
		t.Fatalf("quiet floor revalidated the live AMQ route %d times", routeCalls)
	}
	floor.pass(context.Background(), run.held, nil, false)
	if routeCalls != 0 {
		t.Fatalf("second quiet floor started %d command validations", routeCalls)
	}
}

// A quiet floor's identity comes from the process's pinned session, not
// from another observable session in the same publication.
