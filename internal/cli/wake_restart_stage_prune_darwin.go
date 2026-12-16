//go:build darwin

package cli

import (
	"os"
	"path/filepath"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/selfupgrade"
)

// wakeRestartStageRetention is longer than any restart: a stage is published
// and executed by the same call, so an older stage that no process runs is
// never used again.
const wakeRestartStageRetention = 24 * time.Hour

var wakeRestartStageProcessPaths = selfupgrade.SameUserProcessPaths

// pruneDarwinWakeRestartStages removes old stages that no process of this
// user runs, for every queue root and agent. It is best effort and never stops
// a restart. When a process cannot be inspected, every stage stays.
func pruneDarwinWakeRestartStages() {
	var old []string
	names := map[string]bool{}
	for _, find := range []func() (string, error){darwinWakeRestartStageRoot, darwinWakeRestartLegacyStageRoot} {
		root, err := find()
		if err != nil {
			continue
		}
		paths, _ := filepath.Glob(filepath.Join(root, "*", "*", "*", "*"))
		for _, path := range paths {
			if _, _, stable, err := stableDarwinWakeRestartStageParts(path); err != nil || !stable {
				continue
			}
			info, err := os.Lstat(path)
			if err != nil || !info.Mode().IsRegular() || time.Since(info.ModTime()) <= wakeRestartStageRetention {
				continue
			}
			old = append(old, path)
			name := filepath.Base(path)
			if len(name) > 16 {
				name = name[:16]
			}
			names[name] = true
		}
	}
	if len(old) == 0 {
		return
	}
	running, err := wakeRestartStageProcessPaths(names)
	if err != nil {
		return
	}
	for _, path := range old {
		// Publication uses O_EXCL, so an old copy cannot be between publication
		// and exec. The tiny residual exec/unlink window is accepted.
		if !running[path] && os.Remove(path) == nil {
			_ = os.Remove(filepath.Dir(path)) // the request directory, only when empty
		}
	}
}
