package team

import (
	"fmt"
	"slices"
	"testing"
	"time"
)

const tick = 10000

func scalePool() (ScaleInput, []group, scaleState) {
	in := ScaleInput{Session: "alpha", Subject: "approved", Review: &reviewLoad{K: 6}, Headroom: map[string][]int64{"shared": {6, 12}}}
	old := scaleState{Subject: in.Subject, Last: tick - interval, Seats: map[string]seatClock{}}
	costs := map[string][]int64{}
	for i := 1; i <= 6; i++ {
		h := fmt.Sprintf("alpha-%d", i)
		in.Seats = append(in.Seats, worker{Handle: h, Account: "shared", Status: "idle", Free: 3})
		old.Seats[h] = seatClock{Changed: tick - dwell, Parked: true}
		costs[h] = []int64{1, 2}
	}
	for _, id := range []string{"a", "b", "a"} {
		in.Ready = append(in.Ready, readyTask{id, "build", costs})
	}
	return in, make([]group, 6), old
}

func TestScaleDistinctFundedTasks(t *testing.T) {
	for _, tc := range []struct {
		name string
		load reviewLoad
		week int64
		want int
	}{
		{"two tasks six seats", reviewLoad{K: 6}, 12, 2},
		{"committed builds", reviewLoad{K: 6, Q: 2, P: 3}, 12, 1},
		{"review floor full", reviewLoad{Q: 1, P: 1}, 12, 0},
		{"one shared weekly grant", reviewLoad{K: 6}, 3, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in, g, old := scalePool()
			in.Review = &tc.load
			in.Headroom["shared"][1] = tc.week
			p, _ := planScale(in, g, old, tick)
			if p.Groups[0].Desired != tc.want || p.Remaining["shared"][1] != tc.week-2*int64(tc.want) || in.Headroom["shared"][1] != tc.week {
				t.Fatalf("%+v", p)
			}
		})
	}
}

func TestScalePriorityAndUnion(t *testing.T) {
	in, g, old := scalePool()
	in.Seats[0].Reserve = true
	in.Seats[5].Pinned = true
	in.Seats[5].Status = "busy"
	in.Seats[5].Free = 1
	old.Seats["alpha-6"] = seatClock{Changed: tick - dwell}
	in.Seats[4].Status = "starting"
	in.Ready[1].Kind = "fix"
	p, _ := planScale(in, g, old, tick)
	if !slices.Equal(p.Seats[5].Tasks, []string{"b"}) || !slices.Equal(p.Seats[1].Tasks, []string{"a"}) || p.Groups[0].Desired != 3 {
		t.Fatalf("%+v", p)
	}
}

func TestScaleConfirmationDwellAndCooldown(t *testing.T) {
	in, g, old := scalePool()
	p, one := planScale(in, g, old, tick)
	if p.Seats[0].Action != "hold" || p.Seats[0].Confirmations != 1 {
		t.Fatal(p)
	}
	p, _ = planScale(in, g, one, tick+59)
	if p.Wait != 1 || p.Seats[0].Action != "hold" {
		t.Fatal(p)
	}
	p, _ = planScale(in, g, one, tick+120)
	if p.Seats[0].Action != "hold" || p.Seats[0].Confirmations != 1 {
		t.Fatal(p)
	}
	p, state := planScale(in, g, one, tick+60)
	if p.Seats[0].Action != "activate" || p.Seats[1].Action != "hold" {
		t.Fatal(p)
	}
	in.Seats[0].Status = "busy"
	in.Seats[0].Free = 0
	for i := int64(1); i <= 5; i++ {
		p, state = planScale(in, g, state, tick+60+i*60)
		if (p.Seats[1].Action == "activate") != (i == 5) {
			t.Fatalf("minute %d %+v", i, p)
		}
	}
	in.Ready = nil
	for i := int64(0); i <= 15; i++ {
		p, state = planScale(in, g, state, tick+420+i*60)
		if (p.Seats[1].Action == "park") != (i == 15) {
			t.Fatalf("minute %d %+v", i, p)
		}
	}
	in.Ready = []readyTask{{"a", "build", map[string][]int64{"alpha-2": {1, 2}}}}
	for i := int64(1); i <= 15; i++ {
		p, state = planScale(in, g, state, tick+1320+i*60)
		if (p.Seats[1].Action == "activate") != (i == 15) {
			t.Fatalf("minute %d %+v", i, p)
		}
	}
}

func TestScaleSafety(t *testing.T) {
	in, g, old := scalePool()
	for i, status := range []string{"busy", "dirty", "unmerged", "exited"} {
		in.Seats[i].Status = status
	}
	p, _ := planScale(in, g, old, tick)
	if p.Seats[0].Action != "drain" || p.Seats[1].Action != "hold" || p.Seats[2].Action != "hold" || p.Seats[3].Lifecycle != "retired" {
		t.Fatal(p)
	}
	record := Record{State: "open", Session: in.Session, SubjectDigest: in.Subject, Coders: []Seat{{Handle: "alpha-1"}}}
	if _, err := in.validate(record, "host", map[string]bool{"alpha-1": true, "alpha-2": true}); err == nil {
		t.Fatal("accepted unapproved coder")
	}
}

func TestScaleParkingBlocksNewCommitments(t *testing.T) {
	root, err := openQueueRoot(initializedRoot(t))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	in, g, old := scalePool()
	in.Observed = time.Unix(tick, 0)
	old.Observed = in.Observed.Add(-time.Minute)
	old.Seats["alpha-1"] = seatClock{Parked: true, Changed: tick - dwell, Healthy: 1}
	_, next := planScale(in, g, old, tick)
	if err := withScaleLock(root, func() error { return saveScale(root, next) }); err != nil {
		t.Fatal(err)
	}
	calls := 0
	commit := func() error { calls++; return nil }
	if err := WithEnabledSeat(root, "alpha-2", commit); err == nil || calls != 0 {
		t.Fatalf("parked: calls=%d err=%v", calls, err)
	}
	if err := WithEnabledSeat(root, "alpha-1", commit); err != nil || calls != 1 {
		t.Fatalf("activated: calls=%d err=%v", calls, err)
	}
}
