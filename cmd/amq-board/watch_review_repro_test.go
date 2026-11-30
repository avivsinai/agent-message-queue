package main

import (
	"context"
	"io"
	"testing"
)

// x36b.19 W9 reproducer: timestamps from this call need no own clock.
func TestReviewQuietFloorTickDoesNotRevalidateAMQ(t *testing.T) {
	run, _ := watchFixture(t)
	var routeCalls int
	run.env.Run = execRunner{amqExe: "/nonexistent-fixture", amqValidate: func(context.Context) error { routeCalls++; return nil }}
	floor := floorStep(run, "floor", []string{"lead"}, io.Discard)
	floor.pass(context.Background(), run.held, nil)
	if routeCalls != 0 {
		t.Fatalf("quiet floor revalidated the live AMQ route %d times", routeCalls)
	}
	floor.pass(context.Background(), run.held, nil)
	if routeCalls != 0 {
		t.Fatalf("second quiet floor started %d command validations", routeCalls)
	}
}
