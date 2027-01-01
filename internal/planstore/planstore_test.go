package planstore

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/plan"
)

func TestReadRefusals(t *testing.T) {
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	writeRecord := func(t *testing.T, dir string, r record) {
		t.Helper()
		data, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, planFile), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name   string
		change func(t *testing.T, dir string, world plan.World)
		now    time.Time
		want   string // empty: the plan is returned
	}{
		{name: "stored plan", now: now.Add(40 * time.Second)},
		{name: "no plan", want: ErrNoPlan.Error(), change: func(t *testing.T, dir string, _ plan.World) {
			if err := os.RemoveAll(dir); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "future", now: now.Add(-time.Second), want: "from the future"},
		{name: "another project", want: "another project", change: func(t *testing.T, dir string, world plan.World) {
			world.Project = "v1:darwin:1:1"
			writeRecord(t, dir, record{Schema: planSchema, World: world, Plan: plan.Compute(world)})
		}},
		// Regression: dispatch plan --why labelled facts from snapshot 7 as snapshot 6.
		{name: "mixed snapshots", want: "plan is from snapshot 6", change: func(t *testing.T, dir string, world plan.World) {
			older := world
			older.Generation = 6
			computed := plan.Compute(older)
			root := filepath.Dir(filepath.Dir(dir))
			if err := Write(root, world, computed); err == nil {
				t.Error("Write accepted a plan from another snapshot")
			}
			if _, got, err := Read(root, world.Now); err != nil || got.Generation != world.Generation {
				t.Errorf("lost the previous plan: generation %d, %v", got.Generation, err)
			}
			writeRecord(t, dir, record{Schema: planSchema, World: world, Plan: computed})
		}},
		{name: "wrong schema", want: "plan schema 2, want 1", change: func(t *testing.T, dir string, world plan.World) {
			writeRecord(t, dir, record{Schema: planSchema + 1, World: world, Plan: plan.Compute(world)})
		}},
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

// Regression for independent review: an existing plan directory must retain
// the store's private permissions for both readers and the writer.
func TestNonPrivateDirectoryIsRefused(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX permission bits are not available")
	}
	root := t.TempDir()
	project, err := fsq.StableTreeIdentity(root)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	world := plan.World{Project: project, Generation: 7, Now: now}
	if err := Write(root, world, plan.Compute(world)); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, extensionsDir, planDir)
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := Write(root, world, plan.Compute(world)); err == nil || !strings.Contains(err.Error(), "mode is 0755, want 0700") {
		t.Fatalf("Write with a non-private directory = %v", err)
	}
	if _, _, err := Read(root, now); err == nil || !strings.Contains(err.Error(), "mode is 0755, want 0700") {
		t.Fatalf("Read with a non-private directory = %v", err)
	}
}
