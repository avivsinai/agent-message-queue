package budget

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

const login = "0123456789abcdef0123456789abcdef"

func fixture(t *testing.T) (*fsq.DeliveryRoot, policy) {
	t.Helper()
	root := t.TempDir()
	p := policy{Seats: []string{"one", "two", "three", "four"}, Short: rule{60, .5, 1, 1}, Long: rule{60, .5, .25, .5}}
	data, err := json.Marshal(map[string]policy{login: p})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fsq.WriteStateFile(root, config, data, 0600); err != nil {
		t.Fatal(err)
	}
	identity, err := fsq.SnapshotDeliveryRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	fs, err := fsq.OpenDeliveryRoot(root, identity)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = fs.Close() })
	return fs, p
}

func readings(now time.Time, short, long float64) map[string]Limit {
	return map[string]Limit{"5h": {&short, now, now.Add(5 * time.Hour)}, "7d": {&long, now, now.Add(7 * 24 * time.Hour)}}
}

func TestFourSeatsShareLastQuantum(t *testing.T) {
	fs, p := fixture(t)
	now := time.Now().UTC()
	if err := Publish(fs, 1, now, map[string]map[string]Limit{login: readings(now, 58.5, 50)}); err != nil {
		t.Fatal(err)
	}
	results := make(chan error, 4)
	for _, seat := range p.Seats {
		go func() { _, err := Reserve(fs, seat, false, func() map[string]time.Time { return nil }); results <- err }()
	}
	var grants int
	for range p.Seats {
		if err := <-results; err == nil {
			grants++
		} else if !strings.Contains(err.Error(), "5h target=60 used=58.5 guard=0.5 reserved=1 headroom=0 credit=0 reserve=1 reset=") {
			t.Fatal(err)
		}
	}
	if grants != 1 {
		t.Fatalf("grants=%d", grants)
	}
	info, err := os.Stat(filepath.Join(fs.Base(), dir, login+".json"))
	if err != nil || info.Mode().Perm()&0077 != 0 {
		t.Fatalf("ledger %v: %v", info, err)
	}
}

func TestBothWindowsAndSpreadCredit(t *testing.T) {
	fs, p := fixture(t)
	now := time.Unix(1700000000, 0).UTC()
	run := func(id string, limits map[string]Limit) error {
		t.Helper()
		if err := Publish(fs, 1, now, map[string]map[string]Limit{login: limits}); err != nil {
			t.Fatal(err)
		}
		return reserve(fs, login, p, id, false, nil, now)
	}
	if err := run("weekly", readings(now, 50, 59.4)); err == nil || !strings.Contains(err.Error(), "7d target=60 used=59.4 guard=0.5 reserved=0 headroom=0.1 credit=0.1 reserve=0.25 reset=") {
		t.Fatal(err)
	}
	now = now.Add(time.Second)
	limits := readings(now, 55.5, 55)
	for _, id := range []string{"a", "b"} {
		if err := run(id, limits); err != nil {
			t.Fatal(err)
		}
	}
	p.Mode = "spread"
	if err := run("c", limits); err != nil {
		t.Fatal(err)
	}
	if err := run("d", limits); err == nil || !strings.Contains(err.Error(), "reserved=3 headroom=1 credit=0 reserve=1") {
		t.Fatal(err)
	}
	// Before c: H-C = 2-1. After c: 1-0. Only 60s of 120s refill.
	now = now.Add(120 * time.Second)
	if err := run("d", limits); err == nil || !strings.Contains(err.Error(), "headroom=1 credit=0.003355704697986577") {
		t.Fatal(err)
	}
}

func TestUnconfirmedWorkSurvivesTicksAndResets(t *testing.T) {
	fs, p := fixture(t)
	start := time.Unix(1700000000, 0).UTC()
	for i, elapsed := range []time.Duration{0, time.Minute, 5 * time.Hour, 7 * 24 * time.Hour} {
		now := start.Add(elapsed)
		limits := readings(now, 58.5, 50)
		if i == 1 {
			limits["5h"] = readings(start, 59, 50)["5h"]
		}
		if i == 1 || i == 2 {
			limits["7d"] = Limit{new(50.0), now, start.Add(7 * 24 * time.Hour)}
		}
		if err := Publish(fs, uint64(i+1), now, map[string]map[string]Limit{login: limits}); err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			if err := reserve(fs, login, p, "active", false, nil, now); err != nil {
				t.Fatal(err)
			}
			if err := reserve(fs, login, p, "done", true, nil, now); err != nil {
				t.Fatal(err)
			}
			continue
		}
		err := reserve(fs, login, p, "new", false, map[string]time.Time{"done": start.Add(time.Second)}, now)
		if err == nil || !strings.Contains(err.Error(), "headroom=0") {
			t.Fatal(err)
		}
		var s ledger
		if err := read(fs, dir+"/"+login+".json", &s); err != nil {
			t.Fatal(err)
		}
		want := [][2]float64{{}, {1, .25}, {0, .25}, {}}[i]
		if s.Holds["active"].Amount != [2]float64{1, .25} || s.Holds["done"].Amount != want {
			t.Fatal(s)
		}
	}
}

func TestBudgetNeedsFreshUsage(t *testing.T) {
	fs, p := fixture(t)
	now := time.Unix(1700000000, 0).UTC()
	for i, age := range []time.Duration{0, 16 * time.Minute, -time.Second} {
		if i > 0 {
			if err := Publish(fs, uint64(i), now, map[string]map[string]Limit{login: readings(now.Add(-age), 0, 0)}); err != nil {
				t.Fatal(err)
			}
		}
		if err := reserve(fs, login, p, "a", false, nil, now); err == nil || !strings.Contains(err.Error(), "refresh board usage") {
			t.Fatal(err)
		}
	}
}
