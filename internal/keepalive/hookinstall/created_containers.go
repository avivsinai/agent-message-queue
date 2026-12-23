package hookinstall

import (
	"encoding/json"
	"os"
	"path/filepath"

	"github.com/avivsinai/agent-message-queue/internal/hookfile"
	"github.com/avivsinai/agent-message-queue/internal/keepalive/registry"
)

// CreatedContainers records which containers one install created in one
// config file, so uninstall can prune them after its removal. The witness
// type itself is hookfile.CreatedContainers; this file owns reading and
// writing the on-disk record in the keepalive home. The file holds one
// row per config path. A missing file, a missing row, and an unreadable
// record all read as created-nothing-known: uninstall then keeps every
// container, the pre-ic8t behavior. A wrong guess here would delete a
// user's container, so uncertainty keeps it.

// createdRecordPath is the record file in the keepalive home.
func createdRecordPath() (string, error) {
	home, err := registry.DefaultHome()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, "hook-containers.json"), nil
}

// readCreatedContainers reads the row for configPath. A missing record, a
// missing row, and an unreadable record all read as created-nothing-known
// with no error: a wrong guess here would delete a user's container, and
// uncertainty keeps it.
func readCreatedContainers(configPath string) (hookfile.CreatedContainers, error) {
	empty := hookfile.CreatedContainers{}
	path, err := createdRecordPath()
	if err != nil {
		return empty, err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return empty, nil
	}
	var rows map[string]hookfile.CreatedContainers
	if json.Unmarshal(data, &rows) != nil {
		return empty, nil
	}
	if row, ok := rows[configPath]; ok {
		return row, nil
	}
	return empty, nil
}

// recordCreatedContainers merges newly created containers into the row for
// configPath. An upgrade removes and re-adds the hook inside containers the
// first install created, so the new edit reports creating nothing; merging
// preserves the first install's witness. A write failure is not an install
// failure: the hook is installed, and uninstall keeps the containers.
func recordCreatedContainers(configPath string, created hookfile.CreatedContainers) {
	updateCreatedContainers(configPath, func(previous hookfile.CreatedContainers) (hookfile.CreatedContainers, bool) {
		created.Hooks = created.Hooks || previous.Hooks
		created.Event = created.Event || previous.Event
		return created, created.Hooks || created.Event
	})
}

// clearCreatedContainers drops the row for configPath after a successful
// uninstall; the file's containers are now whatever they were before.
func clearCreatedContainers(configPath string) {
	updateCreatedContainers(configPath, func(hookfile.CreatedContainers) (hookfile.CreatedContainers, bool) {
		return hookfile.CreatedContainers{}, false
	})
}

// updateCreatedContainers applies update to one row and atomically writes the
// record. keep=false drops the row. Failures are deliberately ignored: the
// safe fallback on a later uninstall is to keep empty containers.
func updateCreatedContainers(configPath string, update func(hookfile.CreatedContainers) (created hookfile.CreatedContainers, keep bool)) {
	path, err := createdRecordPath()
	if err != nil {
		return
	}
	rows := map[string]hookfile.CreatedContainers{}
	if data, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(data, &rows)
	}
	created, keep := update(rows[configPath])
	if keep {
		rows[configPath] = created
	} else {
		delete(rows, configPath)
	}
	data, err := json.Marshal(rows)
	if err != nil {
		return
	}
	_ = writeFileAtomic(path, data, 0o600)
}
