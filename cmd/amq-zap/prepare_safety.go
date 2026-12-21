//go:build darwin || linux

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/zapworktree"
	"golang.org/x/sys/unix"
)

// requireFreeSpace refuses when the staged build would leave the destination
// volume with less than 10% headroom after accounting for the incoming bytes.
// The check runs after the staged build so it measures real free space.
func requireFreeSpace(dir string, beforeFree int64) error {
	afterFree, err := availableBytes(dir)
	if err != nil {
		return err
	}
	used := beforeFree - afterFree
	if used < 0 {
		used = 0
	}
	if afterFree < used/10 {
		return fmt.Errorf("STAGING_FAILED: insufficient free space: %d available, need 10%% of the %d-byte staged build as headroom", afterFree, used)
	}
	return nil
}

func availableBytes(dir string) (int64, error) {
	var fs syscall.Statfs_t
	if err := syscall.Statfs(dir, &fs); err != nil {
		return 0, fmt.Errorf("STAGING_FAILED: cannot stat the staging volume: %v", err)
	}
	return int64(fs.Bavail) * int64(fs.Bsize), nil
}

// requireSameDevice refuses when the move source and destination parent are
// on different filesystems; activation renames across them and would fail.
func requireSameDevice(source, parent, sourceLabel, parentLabel string) error {
	sourceDev, err := deviceOf(source)
	if err != nil {
		return err
	}
	targetDev, err := deviceOf(parent)
	if err != nil {
		return err
	}
	if sourceDev != targetDev {
		return fmt.Errorf("STAGING_CROSS_DEVICE: %s %q and %s parent %q are on different filesystems", sourceLabel, source, parentLabel, parent)
	}
	return nil
}

func deviceOf(path string) (uint64, error) {
	// The target may not exist yet; walk up to the nearest existing ancestor.
	p := path
	for {
		var st unix.Stat_t
		if err := unix.Stat(p, &st); err == nil {
			return uint64(st.Dev), nil
		} else if !os.IsNotExist(err) {
			return 0, fmt.Errorf("STAGING_FAILED: cannot stat %q: %v", p, err)
		}
		parent := filepath.Dir(p)
		if parent == p {
			return 0, fmt.Errorf("STAGING_FAILED: no existing ancestor for %q", path)
		}
		p = parent
	}
}

// syncStagedTree fsyncs every staged file and directory bottom-up.
func syncStagedTree(b *fsq.DeliveryRoot, stageRoot string) error {
	path := filepath.Join(b.Base(), stageRoot)
	if _, err := os.Lstat(path); err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	if err := zapworktree.ZapSyncTree(path); err != nil {
		return fmt.Errorf("STAGING_FAILED: sync staged tree: %v", err)
	}
	return nil
}
