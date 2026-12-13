//go:build darwin || linux

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/zapstate"
	"golang.org/x/sys/unix"
)

// requireFreeSpace refuses when the staged build would leave the destination
// volume with less than 10% headroom after accounting for the incoming bytes.
// The check runs after the staged build so it measures real free space.
func requireFreeSpace(dir string, stagedBytes int64) error {
	var fs syscall.Statfs_t
	if err := syscall.Statfs(dir, &fs); err != nil {
		return fmt.Errorf("STAGING_FAILED: cannot stat the staging volume: %v", err)
	}
	free := int64(fs.Bavail) * int64(fs.Bsize)
	// 10% headroom on the staged payload, not the whole volume.
	if stagedBytes > 0 && free < stagedBytes+stagedBytes/10 {
		return fmt.Errorf("DESTINATION_NOT_EMPTY: insufficient free space: %d available, need %d plus 10%% headroom", free, stagedBytes)
	}
	return nil
}

// requireSameDevice refuses when the stage directory and the target parent are
// on different filesystems; activation renames across them and would fail.
func requireSameDevice(stage, targetParent string) error {
	stageDev, err := deviceOf(stage)
	if err != nil {
		return err
	}
	targetDev, err := deviceOf(targetParent)
	if err != nil {
		return err
	}
	if stageDev != targetDev {
		return fmt.Errorf("STAGING_CROSS_DEVICE: stage %q and target parent %q are on different filesystems", stage, targetParent)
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

// syncStagedTree fsyncs every staged file's directory bottom-up so the staged
// generation survives a crash before the plan is written.
func syncStagedTree(b *fsq.DeliveryRoot, stageRoot string) error {
	if _, err := os.Lstat(filepath.Join(b.Base(), stageRoot)); err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	if err := b.SyncDirChain(stageRoot); err != nil {
		return fmt.Errorf("STAGING_FAILED: sync staged tree: %v", err)
	}
	return nil
}

// refuseUnsettledParked refuses when any parked mailbox has a non-empty
// inbox/tmp or receipts-pending leaf. Those hold in-flight state the seal did
// not capture; installing over them would silently drop it.
func refuseUnsettledParked(b *fsq.DeliveryRoot) error {
	return walkSlot(b, "", func(rel string, dir bool) error {
		if dir {
			return nil
		}
		clean := filepath.ToSlash(rel)
		if strings.Contains(clean, "/inbox/tmp/") || strings.Contains(clean, "/receipts-pending/") {
			return fmt.Errorf("UNSETTLED_STATE: parked %q holds in-flight state; settle it before transfer", clean)
		}
		return nil
	})
}

// stagedBytes sums the incoming entry lengths, the staged payload size used for
// the free-space headroom check.
func stagedBytes(parked, incoming *zapstate.Manifest) int64 {
	var total int64
	for _, e := range incoming.Entries {
		total += e.Length
	}
	return total
}
