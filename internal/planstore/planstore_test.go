package planstore

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/plan"
)

func TestReadRefusals(t *testing.T) {
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	replaceWorld := func(change func(*plan.World)) func(*testing.T, string, plan.World) {
		return func(t *testing.T, dir string, world plan.World) {
			change(&world)
			data, err := json.Marshal(world)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, worldFile), data, 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, tc := range []struct {
		name   string
		change func(t *testing.T, dir string, world plan.World)
		now    time.Time
		want   string // empty: the pair is returned
	}{
		{name: "stored pair", now: now.Add(40 * time.Second)},
		{name: "no plan", want: ErrNoPlan.Error(), change: func(t *testing.T, dir string, _ plan.World) {
			if err := os.RemoveAll(dir); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "future", now: now.Add(-time.Hour), want: "from the future"},
		{name: "another project", want: "another project", change: replaceWorld(func(w *plan.World) { w.Project = "v1:darwin:1:1" })},
		{name: "another generation", want: "was not computed from this world", change: replaceWorld(func(w *plan.World) { w.Generation++ })},
		{name: "another reading of one generation", want: "was not computed from this world", change: replaceWorld(func(w *plan.World) { w.Now = w.Now.Add(time.Second) })},
		{name: "too large", want: "larger than", change: func(t *testing.T, dir string, _ plan.World) {
			if err := os.Truncate(filepath.Join(dir, planFile), maxFileBytes+1); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "symlink", want: "must not be a symlink", change: func(t *testing.T, dir string, _ plan.World) {
			path := filepath.Join(dir, planFile)
			if err := os.Rename(path, path+".real"); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(planFile+".real", path); err != nil {
				t.Skipf("symlinks are not available: %v", err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			project, err := fsq.StableTreeIdentity(root)
			if err != nil {
				t.Fatal(err)
			}
			world := plan.World{Project: project, Generation: 7, Now: now}
			if err := Write(root, world, plan.Compute(world)); err != nil {
				t.Fatal(err)
			}
			if tc.change != nil {
				tc.change(t, filepath.Join(root, extensionsDir, planDir), world)
			}
			if tc.now.IsZero() {
				tc.now = now
			}
			_, got, err := Read(root, tc.now)
			if tc.want == "" {
				if err != nil || got.Generation != 7 {
					t.Fatalf("Read = generation %d, %v", got.Generation, err)
				}
				older := world
				older.Generation = 6
				if err := Write(root, older, plan.Compute(older)); err == nil || !strings.Contains(err.Error(), "older than the stored generation 7") {
					t.Fatalf("an older generation replaced the plan: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Read error = %v, want %q", err, tc.want)
			}
			if errors.Is(err, ErrNoPlan) != (tc.name == "no plan") {
				t.Fatalf("ErrNoPlan reported for %v", err)
			}
		})
	}
}
