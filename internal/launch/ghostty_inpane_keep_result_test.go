package launch

import (
	"reflect"
	"testing"
)

// Recovery preserves the ordinary kept result rows for other seats. recovering one seat must preserve an existing join's kept peers.
func TestGhosttyInPaneRecoveryRetainsOnLiveKeepJoin(t *testing.T) {
	f := newGhosttyRecoveryFixture(t, "first", "neighbor")
	f.request.OnLive = map[string]string{"first": OnLiveKeep, "neighbor": OnLiveKeep}
	f.markSeatProcessExited(t, "first")
	f.useIdleShell(t, "399327 1 399327 9999\n9999 399327 9999 9999\n")
	before := f.binding(t)
	got, err := Reconcile(f.request)
	if err != nil || got.AggregateCode != 0 || got.Outcome != OutcomeRecovered {
		t.Fatalf("recovery/refusal unexpected: %+v %v", got, err)
	}
	if len(f.dispatched) != 1 {
		t.Fatalf("wrong dispatch: %v", f.dispatched)
	}
	if !reflect.DeepEqual(f.binding(t), before) {
		t.Fatal("binding changed")
	}
	handles := make(map[string]bool)
	for _, row := range got.Agents {
		handles[row.Handle] = true
	}
	if !handles["first"] || !handles["neighbor"] {
		t.Fatalf("ordinary kept join participant lost on present-seat recovery: %+v", got.Agents)
	}
}
