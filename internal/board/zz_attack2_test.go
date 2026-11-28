package board

import (
	"testing"
	"time"
)

func TestAtk2(t *testing.T) {
	now := requestNow
	opt := `{"decision":{"options":[{"label":"Go"},{"label":"No"}]},"task_ref":"demo-9"}`
	for _, tc := range []struct {
		name  string
		owner Owner
		mut   func(s *Snapshot, key string)
		age   time.Duration
	}{
		{"unassigned, no question", Owner{Kind: OwnerNone}, nil, -1},
		{"human owner, no question", Owner{Kind: OwnerHuman, Display: "owner"}, nil, -1},
		{"expired question (30d) names task", Owner{}, nil, 30 * 24 * time.Hour},
		{"dismissed question names task", Owner{}, func(s *Snapshot, k string) { s.Dismissed[k] = true }, time.Hour},
		{"cancelled question names task", Owner{}, func(s *Snapshot, k string) { s.ActionCancelled[k] = true }, time.Hour},
		{"live question names task", Owner{}, nil, time.Hour},
	} {
		var s Snapshot
		if tc.age < 0 {
			s, _ = atkSnap(now, false, StateNeedsHuman, "decision", tc.owner)
		} else {
			s, _ = atkSnap(now, false, StateNeedsHuman, "decision", tc.owner, opt)
			for k, m := range s.Messages {
				m.Created = now.Add(-tc.age).Format(time.RFC3339Nano)
				s.Messages[k] = m
				if tc.mut != nil {
					tc.mut(&s, k)
				}
			}
		}
		m := s.Project(DefaultConfig(), now, "test")
		atkReport(t, tc.name, m, now)
	}
}
