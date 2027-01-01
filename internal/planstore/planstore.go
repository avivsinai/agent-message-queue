// Package planstore keeps the last World and its Plan of one project as one
// value in <base root>/extensions/plan/plan.json. It can be computed again at
// any time, so deleting it loses nothing.
package planstore

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/plan"
)

const (
	extensionsDir = "extensions"
	planDir       = "plan"
	planFile      = "plan.json"
	planSchema    = 1
)

// maxFileBytes bounds the file. A World with 100 open items and 10,000
// history rows is about 3 MB.
const maxFileBytes = 16 << 20

// ErrNoPlan means that no plan was stored for this project yet.
var ErrNoPlan = errors.New("no stored plan")

type record struct {
	Schema int        `json:"schema"`
	World  plan.World `json:"world"`
	Plan   plan.Plan  `json:"plan"`
}

func (r *record) checkSnapshot() error {
	switch {
	case r.Plan.Project != r.World.Project:
		return errors.New("the plan and its facts belong to different projects")
	case r.Plan.Generation != r.World.Generation:
		return fmt.Errorf("the plan is from snapshot %d but its facts are from snapshot %d", r.Plan.Generation, r.World.Generation)
	case !r.Plan.ComputedAt.Equal(r.World.Now):
		return errors.New("the plan and its facts have different timestamps")
	}
	return nil
}

// Write replaces the stored value in one rename. World must belong to the
// project of baseRoot: World.Project is fsq.StableTreeIdentity(baseRoot), the
// board's base_root_id. A generation older than the stored one is refused; the
// same generation is replaced. A stored value that cannot be read or that
// belongs to another project does not stop the write.
//
// One process writes: the board's background sync, which holds the board's
// watch lock for its whole life. Write takes no lock of its own.
func Write(baseRoot string, world plan.World, computed plan.Plan) error {
	project, err := fsq.StableTreeIdentity(baseRoot)
	if err != nil {
		return err
	}
	if err := checkProject(project, world); err != nil {
		return err
	}
	next := record{Schema: planSchema, World: world, Plan: computed}
	if err := next.checkSnapshot(); err != nil {
		return err
	}
	data, err := json.Marshal(next)
	if err != nil {
		return err
	}
	if len(data) > maxFileBytes {
		return fmt.Errorf("the plan and its facts are larger than %d bytes", maxFileBytes)
	}
	root, err := openRoot(baseRoot)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	extensions, err := root.OpenOrCreateDirectChild(extensionsDir, 0o700)
	if err != nil {
		return err
	}
	defer func() { _ = extensions.Close() }()
	dir, err := extensions.OpenOrCreateDirectChild(planDir, 0o700)
	if err != nil {
		return err
	}
	defer func() { _ = dir.Close() }()
	if err := requirePrivateDirectory(dir); err != nil {
		return err
	}
	if stored, err := decode(dir); err == nil && checkProject(project, stored.World) == nil && world.Generation < stored.World.Generation {
		return fmt.Errorf("plan generation %d is older than the stored generation %d; if the board state was created again, remove %s",
			world.Generation, stored.World.Generation, dir.DisplayPath(planFile))
	}
	_, err = dir.WriteFileAtomic(".", planFile, data, 0o600)
	return err
}

// Read returns the stored World and its Plan, or ErrNoPlan. It refuses those of
// another project and those from after now. The caller decides from
// Plan.ComputedAt whether they are too old.
func Read(baseRoot string, now time.Time) (plan.World, plan.Plan, error) {
	stored, err := read(baseRoot, now)
	if errors.Is(err, fs.ErrNotExist) {
		err = ErrNoPlan
	}
	return stored.World, stored.Plan, err
}

// Remove deletes the stored plan file for baseRoot if present. A missing file
// or plan directory is not an error.
func Remove(baseRoot string) error {
	root, err := openRoot(baseRoot)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	extensions, err := root.OpenDirectChild(extensionsDir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	defer func() { _ = extensions.Close() }()
	dir, err := extensions.OpenDirectChild(planDir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	defer func() { _ = dir.Close() }()
	if err := requirePrivateDirectory(dir); err != nil {
		return err
	}
	if err := dir.Remove(planFile); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

func read(baseRoot string, now time.Time) (record, error) {
	project, err := fsq.StableTreeIdentity(baseRoot)
	if err != nil {
		return record{}, err
	}
	root, err := openRoot(baseRoot)
	if err != nil {
		return record{}, err
	}
	defer func() { _ = root.Close() }()
	extensions, err := root.OpenDirectChild(extensionsDir)
	if err != nil {
		return record{}, err
	}
	defer func() { _ = extensions.Close() }()
	dir, err := extensions.OpenDirectChild(planDir)
	if err != nil {
		return record{}, err
	}
	defer func() { _ = dir.Close() }()
	if err := requirePrivateDirectory(dir); err != nil {
		return record{}, err
	}
	stored, err := decode(dir)
	if err != nil {
		return record{}, err
	}
	if err := checkProject(project, stored.World); err != nil {
		return record{}, err
	}
	if stored.Plan.ComputedAt.After(now) {
		return record{}, fmt.Errorf("the stored plan is from the future (%s)", stored.Plan.ComputedAt.Format(time.RFC3339))
	}
	return stored, nil
}

func requirePrivateDirectory(dir *fsq.DeliveryRoot) error {
	info := dir.FileInfo()
	if info == nil {
		return fmt.Errorf("plan directory identity is unavailable")
	}
	if mode := info.Mode().Perm(); mode != 0o700 {
		return fmt.Errorf("plan directory mode is %04o, want 0700", mode)
	}
	return nil
}

func checkProject(project string, world plan.World) error {
	if !fsq.SamePersistedTreeIdentity(world.Project, project) {
		return fmt.Errorf("the plan belongs to another project (%q, this one is %q)", world.Project, project)
	}
	return nil
}

func openRoot(baseRoot string) (*fsq.DeliveryRoot, error) {
	identity, err := fsq.SnapshotDeliveryRoot(baseRoot)
	if err != nil {
		return nil, err
	}
	return fsq.OpenDeliveryRoot(baseRoot, identity)
}

func decode(dir *fsq.DeliveryRoot) (stored record, err error) {
	file, _, err := dir.OpenRegularNoFollow(planFile)
	if err != nil {
		return stored, err
	}
	defer func() { _ = file.Close() }()
	data, err := io.ReadAll(io.LimitReader(file, maxFileBytes+1))
	if err != nil {
		return stored, err
	}
	if len(data) > maxFileBytes {
		return stored, fmt.Errorf("%s is larger than %d bytes", dir.DisplayPath(planFile), maxFileBytes)
	}
	if err := json.Unmarshal(data, &stored); err != nil {
		return stored, fmt.Errorf("%s: %w", dir.DisplayPath(planFile), err)
	}
	if stored.Schema != planSchema {
		return stored, fmt.Errorf("%s has plan schema %d, want %d", dir.DisplayPath(planFile), stored.Schema, planSchema)
	}
	return stored, stored.checkSnapshot()
}
