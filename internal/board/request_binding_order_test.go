package board

import (
	"testing"
	"time"
)

// et74 review: one-pass task indexing must preserve digest-visible binding order.
func TestRequestBindingOrderAcrossUpgrade(t *testing.T) {
	m := requestMessage("review", "review_request", "work", "alice", []string{"bob"}, "s1", requestNow.Add(-time.Hour))
	m.Context = map[string]any{"task_ref": "demo-x1"}
	s := requestSnapshot(m)
	s.Tasks["demo-x1"] = Task{ID: "demo-x1", Attachments: []string{m.Key}, Fact: Item{State: StateDone}}
	r := s.RequestView(requestNow).Recent[0]
	if len(r.Tasks) != 2 || r.Tasks[0].Binding != "owner attachment" || r.Tasks[1].Binding != "context.task_ref" {
		t.Fatalf("projected bindings: %+v", r.Tasks)
	}
}
