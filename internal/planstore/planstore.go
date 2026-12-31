// Package planstore keeps the last World and its Plan of one project in
// <base root>/extensions/plan/. The pair can be computed again at any time, so
// deleting it loses nothing.
package planstore

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/lock"
	"github.com/avivsinai/agent-message-queue/internal/plan"
)

const (
	extensionsDir = "extensions"
	planDir       = "plan"
	worldFile     = "world.json"
	planFile      = "plan.json"
	lockFile      = "store.lock"
)

// maxFileBytes bounds each file. A World with 100 open items and 10,000
// history rows is about 3 MB.
const maxFileBytes = 16 << 20

// clockSlack allows a pair that was published after the reader took its time.
const clockSlack = time.Minute

// ErrNoPlan means that no plan was stored for this project yet.
var ErrNoPlan = errors.New("no stored plan")

// Write replaces the stored pair. World and Plan must belong together and to
// the project of baseRoot: World.Project is fsq.StableTreeIdentity(baseRoot),
// the board's base_root_id. A generation older than the stored one is refused;
// the same generation is replaced. A stored pair that cannot be read or that
// belongs to another project does not stop the write.
func Write(baseRoot string, world plan.World, computed plan.Plan) error {
	project, err := fsq.StableTreeIdentity(baseRoot)
	if err != nil {
		return err
	}
	if err := checkPair(project, world, computed); err != nil {
		return err
	}
	worldData, err := encode(worldFile, world)
	if err != nil {
		return err
	}
	planData, err := encode(planFile, computed)
	if err != nil {
		return err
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
	held, err := dir.OpenLockFile(".", lockFile, 0o600)
	if err != nil {
		return err
	}
	defer func() { _ = held.Close() }()
	return fsq.WithExclusiveFileLock(held, func() error {
		var stored plan.Plan
		if decode(dir, planFile, &stored) == nil && fsq.SamePersistedTreeIdentity(stored.Project, project) && computed.Generation < stored.Generation {
			return fmt.Errorf("plan generation %d is older than the stored generation %d; if the board state was created again, remove %s",
				computed.Generation, stored.Generation, dir.Base())
		}
		if _, err := dir.WriteFileAtomic(".", worldFile, worldData, 0o600); err != nil {
			return err
		}
		_, err := dir.WriteFileAtomic(".", planFile, planData, 0o600)
		return err
	})
}

// Read returns the stored pair, or ErrNoPlan. It refuses a pair of another
// project, a pair that does not belong together, and one from after now. The
// caller decides from Plan.ComputedAt whether the pair is too old.
func Read(baseRoot string, now time.Time) (plan.World, plan.Plan, error) {
	world, computed, err := readPair(baseRoot)
	if errors.Is(err, fs.ErrNotExist) {
		err = ErrNoPlan
	}
	if err != nil {
		return plan.World{}, plan.Plan{}, err
	}
	project, err := fsq.StableTreeIdentity(baseRoot)
	if err != nil {
		return plan.World{}, plan.Plan{}, err
	}
	if err := checkPair(project, world, computed); err != nil {
		return plan.World{}, plan.Plan{}, err
	}
	if computed.ComputedAt.After(now.Add(clockSlack)) {
		return plan.World{}, plan.Plan{}, fmt.Errorf("the stored plan is from the future (%s)", computed.ComputedAt.Format(time.RFC3339))
	}
	return world, computed, nil
}

func readPair(baseRoot string) (world plan.World, computed plan.Plan, err error) {
	root, err := openRoot(baseRoot)
	if err != nil {
		return world, computed, err
	}
	defer func() { _ = root.Close() }()
	extensions, err := root.OpenDirectChild(extensionsDir)
	if err != nil {
		return world, computed, err
	}
	defer func() { _ = extensions.Close() }()
	dir, err := extensions.OpenDirectChild(planDir)
	if err != nil {
		return world, computed, err
	}
	defer func() { _ = dir.Close() }()
	// The writer replaces two files. Its lock keeps a reader from the middle.
	held, _, err := dir.OpenRegularNoFollow(lockFile)
	if err != nil {
		return world, computed, err
	}
	defer func() { _ = held.Close() }()
	if err := lock.LockShared(held); err != nil {
		return world, computed, err
	}
	defer func() { _ = lock.Unlock(held) }()
	if err := decode(dir, worldFile, &world); err != nil {
		return world, computed, err
	}
	err = decode(dir, planFile, &computed)
	return world, computed, err
}

func checkPair(project string, world plan.World, computed plan.Plan) error {
	for _, stored := range []string{world.Project, computed.Project} {
		if !fsq.SamePersistedTreeIdentity(stored, project) {
			return fmt.Errorf("the plan belongs to another project (%q, this one is %q)", stored, project)
		}
	}
	if world.Generation != computed.Generation || !world.Now.Equal(computed.ComputedAt) {
		return fmt.Errorf("the plan (generation %d) was not computed from this world (generation %d)", computed.Generation, world.Generation)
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

func encode(name string, value any) ([]byte, error) {
	data, err := json.Marshal(value)
	if err == nil && len(data) >= maxFileBytes {
		err = fmt.Errorf("%s is larger than %d bytes", name, maxFileBytes)
	}
	return append(data, '\n'), err
}

func decode(dir *fsq.DeliveryRoot, name string, value any) error {
	file, _, err := dir.OpenRegularNoFollow(name)
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }()
	data, err := io.ReadAll(io.LimitReader(file, maxFileBytes+1))
	if err != nil {
		return err
	}
	if len(data) > maxFileBytes {
		return fmt.Errorf("%s is larger than %d bytes", dir.DisplayPath(name), maxFileBytes)
	}
	if err := json.Unmarshal(data, value); err != nil {
		return fmt.Errorf("%s: %w", dir.DisplayPath(name), err)
	}
	return nil
}
